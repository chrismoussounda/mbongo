import { constants, createHmac, createPublicKey, publicEncrypt, randomUUID, timingSafeEqual } from "node:crypto";
import { AirtelDuplicateError, AirtelError, AirtelNoAnswerError } from "./errors.js";
import { field, send, trimSlash, type Answer, type Fetch, type Mode } from "./http.js";

export const AIRTEL_SANDBOX_URL = "https://openapiuat.airtel.cg";
export const AIRTEL_LIVE_URL = "https://openapi.airtel.cg";

export interface AirtelOptions {
  mode: Mode;
  /** Required in mock mode (Mbongo's URL); defaults to Airtel's URL for the mode otherwise. */
  baseUrl?: string;
  clientId: string;
  clientSecret: string;
  /** The app's 4-digit PIN, needed for disbursements. The SDK encrypts it; it is never sent in clear. */
  pin?: string;
  /** Airtel's RSA public key in Base64, as the portal shows it. Fetched from Airtel when not given. */
  publicKey?: string;
  country?: string;
  currency?: string;
  timeoutMs?: number;
  fetch?: Fetch;
}

/** TIP in progress, TS paid, TF failed, TE expired, TA ambiguous (ask again later). */
export type AirtelStatusValue = "TIP" | "TS" | "TF" | "TE" | "TA" | (string & {});

export interface AirtelStatus {
  /** Your transaction id. */
  id: string;
  status: AirtelStatusValue;
  /** Airtel's id, only once paid (TS). Needed to refund. */
  airtelMoneyId?: string;
  message?: string;
  /** Airtel's response code, such as DP00800001001. */
  code?: string;
}

export interface CollectInput {
  amount: number | string;
  /** The Airtel Congo number: 242 and spaces are taken off, so 242 05 123 4567 becomes 051234567. */
  phone: string;
  /** Your order reference, shown to the payer. */
  reference: string;
  /** Your unique transaction id. Give the same one to retry a call whose answer was lost; a new UUID otherwise. */
  id?: string;
}

export interface AirtelBalance {
  /** As Airtel writes it: "37,600.00". */
  balance: string;
  amount: number;
  currency: string;
  accountStatus?: string;
}

export interface AirtelUser {
  msisdn: string;
  firstName?: string;
  lastName?: string;
  /** Such as SUBS. */
  grade?: string;
  isBarred?: boolean;
  isPinSet?: boolean;
  registrationStatus?: string;
}

export interface AirtelWaitOptions {
  /** 5 minutes by default: the approval window. */
  timeoutMs?: number;
  intervalMs?: number;
}

export interface AirtelCallback {
  id: string;
  status: "TS" | "TF";
  airtelMoneyId?: string;
  message?: string;
}

const FINAL = new Set(["TS", "TF", "TE"]);

const SUCCESS_CODES = new Set([
  "DP00800001001", "DP00800001006", "DP00900001001", "DP00900001006", "DP01000001001", "DP01000001006",
]);

/** Takes off spaces, signs and the 242 or 00242 country code: Airtel Congo wants the national number. */
export function airtelNumber(phone: string): string {
  const digits = phone.replace(/\D/g, "");
  if (digits === "") throw new Error(`phone has no digits: ${JSON.stringify(phone)}`);
  if (digits.length === 14 && digits.startsWith("00242")) return digits.slice(5);
  return digits.length === 12 && digits.startsWith("242") ? digits.slice(3) : digits;
}

function amountOf(v: number | string): number {
  const n = typeof v === "number" ? v : Number(v.trim() || NaN);
  if (!Number.isFinite(n)) throw new Error(`amount is not a number: ${String(v)}`);
  return n;
}

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

function idOf(v: unknown): string | undefined {
  return Number.isSafeInteger(v) ? String(v) : str(v);
}

function data(a: Answer): Record<string, unknown> {
  const d = field(a.body, "data");
  return d !== null && typeof d === "object" ? (d as Record<string, unknown>) : {};
}

// Token failures inside a call: the request was never made, so create lets them through as they are.
const notSent = new WeakSet<object>();

function succeeded(a: Answer): boolean {
  if (a.status !== 200) return false;
  const st = field(a.body, "status");
  return field(st, "success") === true || SUCCESS_CODES.has(String(field(st, "response_code")));
}

// Refunds and the cash pages answer SUCCESS, and disbursements may: with a ...001 code it means paid, as TS
// does elsewhere.
function paidStatus(raw: string, code: string | undefined): string {
  return raw === "SUCCESS" && code?.endsWith("001") ? "TS" : raw;
}

function toStatus(id: string, a: Answer): AirtelStatus {
  const tx = field(data(a), "transaction");
  return {
    id: idOf(field(tx, "id")) ?? id,
    status: String(field(tx, "status") ?? field(tx, "status_code") ?? ""),
    airtelMoneyId: idOf(field(tx, "airtel_money_id")),
    message: str(field(tx, "message")) ?? str(field(field(a.body, "status"), "message")),
    code: str(field(field(a.body, "status"), "response_code")),
  };
}

/**
 * Airtel Money Congo. The same code runs against Mbongo (`mock`), Airtel's staging (`sandbox`) and
 * production (`live`): only the options change.
 */
export class Airtel {
  readonly mode: Mode;
  readonly baseUrl: string;
  readonly country: string;
  readonly currency: string;
  private readonly opts: AirtelOptions;
  private readonly fetcher: Fetch;
  private readonly timeoutMs: number;
  private token: { value: string; expiresAt: number } | undefined;
  private pendingToken: Promise<string> | undefined;
  private key: { value: string; expiresAt: number } | undefined;

  constructor(opts: AirtelOptions) {
    if (!["mock", "sandbox", "live"].includes(opts.mode)) throw new Error(`unknown mode ${String(opts.mode)}`);
    if (opts.mode === "mock" && !opts.baseUrl) throw new Error("mock mode needs baseUrl: your Mbongo URL");
    this.mode = opts.mode;
    this.opts = opts;
    this.baseUrl = trimSlash(opts.baseUrl ?? (opts.mode === "sandbox" ? AIRTEL_SANDBOX_URL : AIRTEL_LIVE_URL));
    this.country = opts.country ?? "CG";
    this.currency = opts.currency ?? "XAF";
    this.fetcher = opts.fetch ?? globalThis.fetch;
    this.timeoutMs = opts.timeoutMs ?? 30_000;
  }

  private raw(method: string, path: string, headers: Record<string, string>, body?: unknown): Promise<Answer> {
    return send(this.fetcher, this.baseUrl + path, { method, headers, body }, this.timeoutMs);
  }

  private freshToken(): Promise<string> {
    if (this.token && Date.now() < this.token.expiresAt) return Promise.resolve(this.token.value);
    this.pendingToken ??= this.askToken().finally(() => {
      this.pendingToken = undefined;
    });
    return this.pendingToken;
  }

  private async askToken(): Promise<string> {
    const a = await this.raw("POST", "/auth/oauth2/token", {}, {
      client_id: this.opts.clientId, client_secret: this.opts.clientSecret, grant_type: "client_credentials",
    });
    const value = field(a.body, "access_token");
    if (a.status !== 200 || typeof value !== "string") throw new AirtelError(a, "token", true);
    // expires_in comes as a string, "180" in the docs: renew a third of the life early, at most a minute.
    const seconds = Number(field(a.body, "expires_in"));
    const life = (Number.isFinite(seconds) && seconds > 0 ? seconds : 180) * 1000;
    this.token = { value, expiresAt: Date.now() + life - Math.min(60_000, life / 3) };
    return value;
  }

  /** Calls with a token, and asks a new one once if Airtel says the token is no longer good. */
  private async call(method: string, path: string, body?: unknown): Promise<Answer> {
    for (let attempt = 0; ; attempt++) {
      const token = await this.freshToken().catch((err: unknown) => {
        if (err !== null && typeof err === "object") notSent.add(err);
        throw err;
      });
      const a = await this.raw(method, path, {
        Authorization: `Bearer ${token}`, "X-Country": this.country, "X-Currency": this.currency,
      }, body);
      if (a.status !== 401 || attempt > 0) return a;
      this.token = undefined;
    }
  }

  private async create(what: string, path: string, id: string, body: unknown, advice?: string): Promise<Answer> {
    // A token that can't be had means the payment was never sent: let that error through as it is.
    await this.freshToken();
    let a: Answer;
    try {
      a = await this.call("POST", path, body);
    } catch (err) {
      if (err instanceof AirtelError || (err !== null && typeof err === "object" && notSent.has(err))) throw err;
      throw new AirtelNoAnswerError(id, err, advice);
    }
    if (succeeded(a)) return a;
    if (AirtelDuplicateError.matches(a)) throw new AirtelDuplicateError(a, what);
    throw new AirtelError(a, what);
  }

  private async status(path: string, id: string, what: string): Promise<AirtelStatus> {
    const a = await this.call("GET", `${path}/${encodeURIComponent(id)}`);
    const s = toStatus(id, a);
    // The docs' enquiry examples say success false beside a real status: the status decides.
    if (a.status !== 200 || s.status === "") throw new AirtelError(a, what);
    return s;
  }

  private async waitFor(get: () => Promise<AirtelStatus>, opts: AirtelWaitOptions): Promise<AirtelStatus> {
    const deadline = Date.now() + (opts.timeoutMs ?? 5 * 60_000);
    const interval = opts.intervalMs ?? 5_000;
    let last: AirtelStatus | undefined;
    let failure: unknown;
    for (;;) {
      try {
        last = await get();
        if (FINAL.has(last.status)) return last;
      } catch (err) {
        // A lost or 5xx answer says nothing about the payment: ask again rather than call it failed.
        const again = !(err instanceof AirtelError) || err.outcomeUnknown || err.status >= 500 || err.status === 408
          || err.status === 429;
        if (!again) throw err;
        failure = err;
      }
      if (Date.now() + interval > deadline) {
        if (last) return last;
        throw failure;
      }
      await new Promise((r) => setTimeout(r, interval));
    }
  }

  /**
   * Sends the USSD prompt asking the customer to pay. Resolves once Airtel has taken the request, not once
   * paid: follow it with {@link getPayment}, {@link waitForPayment} or your callback. On
   * {@link AirtelNoAnswerError} or an error whose `outcomeUnknown` is true, ask the status of the same id.
   */
  async collect(input: CollectInput): Promise<{ id: string }> {
    const id = input.id ?? randomUUID();
    await this.create("collection", "/merchant/v1/payments/", id, {
      reference: input.reference,
      subscriber: { country: this.country, currency: this.currency, msisdn: airtelNumber(input.phone) },
      transaction: { amount: amountOf(input.amount), country: this.country, currency: this.currency, id },
    });
    return { id };
  }

  /** The status of a collection, by your transaction id. */
  getPayment(id: string): Promise<AirtelStatus> {
    return this.status("/standard/v1/payments", id, "payment status");
  }

  /**
   * Asks the status until TS, TF or TE, or the time is up (then the last status, TIP or TA). A lost or
   * 5xx answer on the way is asked again, never taken as a failure.
   */
  waitForPayment(id: string, opts: AirtelWaitOptions = {}): Promise<AirtelStatus> {
    return this.waitFor(() => this.getPayment(id), opts);
  }

  /**
   * Pays a successful collection back in full, by its airtelMoneyId. Airtel has no refund status call: on
   * {@link AirtelNoAnswerError}, check your balance before sending it again.
   */
  async refund(airtelMoneyId: string): Promise<AirtelStatus> {
    const a = await this.create("refund", "/standard/v1/payments/refund", airtelMoneyId,
      { transaction: { airtel_money_id: airtelMoneyId } },
      "there is no refund status call: check your balance before sending it again");
    const s = toStatus(airtelMoneyId, a);
    return { ...s, id: s.airtelMoneyId ?? airtelMoneyId, status: paidStatus(s.status, s.code) };
  }

  /** Pays a customer from the app's wallet. Needs the PIN. Nobody approves it. */
  async disburse(input: CollectInput): Promise<AirtelStatus> {
    const id = input.id ?? randomUUID();
    const msisdn = airtelNumber(input.phone);
    const a = await this.withPin((pin) => this.create("disbursement", "/standard/v1/disbursements/", id, {
      payee: { msisdn },
      reference: input.reference,
      pin,
      transaction: { amount: amountOf(input.amount), id },
    }));
    const s = toStatus(id, a);
    return { ...s, status: paidStatus(s.status, s.code) };
  }

  getDisbursement(id: string): Promise<AirtelStatus> {
    return this.status("/standard/v1/disbursements", id, "disbursement status");
  }

  waitForDisbursement(id: string, opts: AirtelWaitOptions = {}): Promise<AirtelStatus> {
    return this.waitFor(() => this.getDisbursement(id), opts);
  }

  /**
   * Pays a customer from the app's wallet through cash-in. Needs the PIN. Its status is asked with
   * {@link getPayment}, like a collection's.
   */
  async cashIn(input: CollectInput): Promise<AirtelStatus> {
    const id = input.id ?? randomUUID();
    const msisdn = airtelNumber(input.phone);
    return cashStatus(id, await this.withPin((pin) =>
      this.create("cash-in", "/standard/v1/cashin/", id, cashBody(id, input, msisdn, pin))));
  }

  /**
   * Takes the money from the customer's wallet through cash-out, with no prompt documented. Its status is
   * asked with {@link getPayment}, like a collection's.
   */
  async cashOut(input: CollectInput): Promise<AirtelStatus> {
    const id = input.id ?? randomUUID();
    return cashStatus(id, await this.create("cash-out", "/standard/v1/cashout/", id,
      cashBody(id, input, airtelNumber(input.phone))));
  }

  /** Who holds the number (KYC): names, grade, whether barred. An unknown number throws {@link AirtelError}. */
  async getUser(phone: string): Promise<AirtelUser> {
    const msisdn = airtelNumber(phone);
    const a = await this.call("GET", `/standard/v1/users/${encodeURIComponent(msisdn)}`);
    const d = data(a);
    // As for the status enquiries, the docs' examples may say success false beside real data: the data decides.
    const found = field(field(a.body, "status"), "success") === true || str(field(d, "msisdn")) !== undefined;
    if (a.status !== 200 || !found) throw new AirtelError(a, "user", true);
    const bool = (v: unknown) => (typeof v === "boolean" ? v : undefined);
    return {
      msisdn: str(field(d, "msisdn")) ?? msisdn,
      firstName: str(field(d, "first_name")),
      lastName: str(field(d, "last_name")),
      grade: str(field(d, "grade")),
      isBarred: bool(field(d, "is_barred")),
      isPinSet: bool(field(d, "is_pin_set")),
      registrationStatus: str(field(field(d, "registration"), "status")),
    };
  }

  async getBalance(): Promise<AirtelBalance> {
    const a = await this.call("GET", "/standard/v1/users/balance");
    const d = data(a);
    const balance = str(field(d, "balance"));
    const amount = Number(balance?.replace(/,/g, "").trim() || NaN);
    // As for the enquiries, the data decides, not the success flag.
    if (a.status !== 200 || balance === undefined || !Number.isFinite(amount)) {
      throw new AirtelError(a, "balance", true);
    }
    return {
      balance,
      amount,
      currency: str(field(d, "currency")) ?? this.currency,
      accountStatus: str(field(d, "account_status")),
    };
  }

  private async publicKey(): Promise<string> {
    if (this.opts.publicKey) return this.opts.publicKey;
    if (this.key && Date.now() < this.key.expiresAt) return this.key.value;
    const a = await this.call("GET", "/v1/rsa/encryption-keys");
    const d = data(a);
    const value = str(field(d, "key"));
    // As for the enquiries, the data decides, not the success flag.
    if (a.status !== 200 || value === undefined) throw new AirtelError(a, "encryption key", true);
    this.key = { value, expiresAt: Math.min(validUpto(str(field(d, "valid_upto"))), Date.now() + 24 * 3600_000) };
    return value;
  }

  /**
   * Sends with the encrypted PIN. If Airtel says the PIN was encrypted with another key (ROUTER116) and the key
   * came from Airtel, it may have changed early: fetch it again and send once more. The PIN is checked before
   * the payment is made, so the same id is safe to send again.
   */
  private async withPin<T>(send: (pin: string) => Promise<T>): Promise<T> {
    try {
      return await send(await this.encryptedPin());
    } catch (err) {
      if (this.opts.publicKey || !(err instanceof AirtelError) || err.code !== "ROUTER116") throw err;
      this.key = undefined;
      return send(await this.encryptedPin());
    }
  }

  private async encryptedPin(): Promise<string> {
    if (!this.opts.pin) throw new Error("this call needs the app's pin");
    const key = await this.publicKey();
    const publicKey = createPublicKey({ key: Buffer.from(key, "base64"), format: "der", type: "spki" });
    return publicEncrypt({ key: publicKey, padding: constants.RSA_PKCS1_PADDING }, Buffer.from(this.opts.pin))
      .toString("base64");
  }
}

function plainNumber(n: number): string {
  const m = String(n).match(/^(-?)(\d)(?:\.(\d+))?e([+-]\d+)$/);
  if (!m) return String(n);
  const [, sign, first, rest = "", exp] = m;
  const digits = first! + rest;
  const point = 1 + Number(exp);
  return point <= 0 ? `${sign}0.${"0".repeat(-point)}${digits}` : sign + digits.padEnd(point, "0");
}

// The cash pages write the amount as a string, unlike collections and disbursements.
function cashBody(id: string, input: CollectInput, msisdn: string, pin?: string): Record<string, unknown> {
  return {
    subscriber: { msisdn },
    reference: input.reference,
    ...(pin === undefined ? {} : { pin }),
    transaction: { amount: plainNumber(amountOf(input.amount)), id },
  };
}

// Cash-out answers data.{id, status}, cash-in data.{status, message, transaction}: SUCCESS once paid.
function cashStatus(id: string, a: Answer): AirtelStatus {
  const d = data(a);
  const tx = field(d, "transaction");
  const raw = String(field(d, "status") ?? field(tx, "status") ?? "");
  const code = str(field(field(a.body, "status"), "response_code"));
  return {
    id: idOf(field(tx, "id")) ?? idOf(field(d, "id")) ?? id,
    status: paidStatus(raw, code),
    airtelMoneyId: idOf(field(tx, "airtel_money_id")),
    message: str(field(d, "message")) ?? str(field(field(a.body, "status"), "message")),
    code,
  };
}

/**
 * "dd-MM-yyyy HH:mm:ss" as the docs write valid_upto, without a zone: read as Congo time (UTC+1), the earlier
 * of the two readings if it is in fact UTC. Now when it can't be read.
 */
function validUpto(s: string | undefined): number {
  const m = s?.match(/^(\d{2})-(\d{2})-(\d{4}) (\d{2}):(\d{2}):(\d{2})$/);
  if (!m) return Date.now();
  const [, d, mo, y, h, mi, se] = m.map(Number);
  return Date.UTC(y!, mo! - 1, d!, h!, mi!, se!) - 3600_000;
}

/**
 * The `transaction` value of a JSON object as it was written, so the hash covers the bytes Airtel sent.
 * Throws on a second `transaction` key: JSON.parse keeps the last, so a hash on the first would vouch for
 * data it never covered.
 */
export function rawTransaction(text: string): string | undefined {
  let depth = 0;
  let found: string | undefined;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === '"') {
      const end = stringEnd(text, i);
      let j = end + 1;
      while (/\s/.test(text[j] ?? "")) j++;
      // Keys are compared decoded, as JSON.parse reads them: "\u0074ransaction" is a transaction key too.
      if (depth === 1 && text[j] === ":" && keyName(text.slice(i, end + 1)) === "transaction") {
        if (found !== undefined) throw new Error("the callback has two transaction fields");
        j++;
        while (/\s/.test(text[j] ?? "")) j++;
        const vEnd = valueEnd(text, j);
        found = text.slice(j, vEnd + 1);
        i = vEnd;
        continue;
      }
      i = end;
    } else if (c === "{" || c === "[") depth++;
    else if (c === "}" || c === "]") depth--;
  }
  return found;
}

function keyName(quoted: string): string | undefined {
  try {
    return JSON.parse(quoted) as string;
  } catch {
    return undefined;
  }
}

function stringEnd(text: string, start: number): number {
  let i = start + 1;
  while (i < text.length && text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
  return i;
}

function valueEnd(text: string, start: number): number {
  if (text[start] === '"') return stringEnd(text, start);
  if (text[start] !== "{" && text[start] !== "[") {
    let i = start;
    while (i + 1 < text.length && !/[,}\]\s]/.test(text[i + 1]!)) i++;
    return i;
  }
  let depth = 0;
  for (let i = start; i < text.length; i++) {
    const c = text[i];
    if (c === '"') i = stringEnd(text, i);
    else if (c === "{" || c === "[") depth++;
    else if ((c === "}" || c === "]") && --depth === 0) return i;
  }
  return text.length - 1;
}

function hashes(key: string, tx: unknown, sent: string | undefined): Buffer[] {
  const plain = JSON.stringify(tx);
  // Go-built senders escape <, > and & in JSON; hash both spellings when the bytes sent are not at hand.
  const escaped = plain.replace(/[<>&]/g, (c) => `\\u00${c.charCodeAt(0).toString(16)}`);
  const tries = sent === undefined ? [plain, escaped] : [sent, plain, escaped];
  return [...new Set(tries)].map((s) => createHmac("sha256", key).update(s).digest());
}

/**
 * Reads an Airtel callback. With `callbackKey` (set in the app's settings), the body's `hash` must match:
 * HMAC-SHA256 of the transaction object, in Base64 (the docs don't say which bytes; this follows Mbongo).
 * Give the body as the text received, so the hash is checked on the bytes Airtel sent. A body with a `hash`
 * needs the key: an empty or missing key throws rather than skip the check. Without a key and a hash,
 * anyone can send a callback: confirm with getPayment before you deliver anything.
 */
export function parseAirtelCallback(body: unknown, callbackKey?: string): AirtelCallback {
  const raw = typeof body === "string" ? (JSON.parse(body) as unknown) : body;
  const tx = field(raw, "transaction");
  const status = field(tx, "status_code");
  const id = idOf(field(tx, "id"));
  if ((status !== "TS" && status !== "TF") || id === undefined) throw new Error("not an Airtel callback");
  if (callbackKey === "") throw new Error("the callback key is empty");
  if (callbackKey === undefined && field(raw, "hash") !== undefined) {
    throw new Error("the callback has a hash: give the callback key to check it");
  }
  if (callbackKey !== undefined) {
    const got = Buffer.from(String(field(raw, "hash") ?? ""), "base64");
    const sent = typeof body === "string" ? rawTransaction(body) : undefined;
    if (!hashes(callbackKey, tx, sent).some((h) => h.length === got.length && timingSafeEqual(h, got))) {
      throw new Error("Airtel callback hash does not match");
    }
  }
  return { id, status, airtelMoneyId: idOf(field(tx, "airtel_money_id")), message: str(field(tx, "message")) };
}
