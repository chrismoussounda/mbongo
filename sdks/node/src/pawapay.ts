import { createHash, randomUUID, verify } from "node:crypto";
import { PawapayDuplicateError, PawapayError, PawapayNoAnswerError } from "./errors.js";
import { field, send, trimSlash, type Answer, type Fetch, type Mode } from "./http.js";

export const PAWAPAY_SANDBOX_URL = "https://api.sandbox.pawapay.io";
export const PAWAPAY_LIVE_URL = "https://api.pawapay.io";

export interface PawapayOptions {
  mode: Mode;
  /** Required in mock mode (Mbongo's URL); defaults to pawaPay's URL for the mode otherwise. */
  baseUrl?: string;
  /** The API token made in pawaPay's dashboard. Sandbox and live tokens differ. */
  apiToken: string;
  /** XAF by default. */
  currency?: string;
  /**
   * The callback URL set in pawaPay's dashboard. Needed to check signed callbacks: their signature covers
   * this URL's host and path, not the ones your server sees behind a proxy.
   */
  callbackUrl?: string;
  timeoutMs?: number;
  fetch?: Fetch;
}

/** pawaPay's operator code, such as MTN_MOMO_COG or AIRTEL_COG. */
export type PawapayProvider = "MTN_MOMO_COG" | "AIRTEL_COG" | (string & {});

/**
 * COMPLETED and FAILED are final. ACCEPTED, PROCESSING and IN_RECONCILIATION are not: ask again later.
 * NOT_FOUND: pawaPay has no deposit with this id, so it was never made; send it again with the same depositId.
 */
export type PawapayDepositStatusValue =
  | "ACCEPTED" | "PROCESSING" | "IN_RECONCILIATION" | "COMPLETED" | "FAILED" | "NOT_FOUND" | (string & {});

export interface PawapayFailureReason {
  /** Such as PAYMENT_NOT_APPROVED, INSUFFICIENT_BALANCE, PAYER_NOT_FOUND, PAYER_LIMIT_REACHED. */
  failureCode: string;
  failureMessage?: string;
}

export interface PawapayDeposit {
  depositId: string;
  status: PawapayDepositStatusValue;
  amount?: string;
  currency?: string;
  country?: string;
  payer?: { type: string; accountDetails: { phoneNumber: string; provider: PawapayProvider } };
  customerMessage?: string;
  clientReferenceId?: string;
  /** The operator's own id, once there is one. */
  providerTransactionId?: string;
  created?: string;
  /** Only when FAILED. */
  failureReason?: PawapayFailureReason;
  metadata?: Record<string, unknown>;
}

export interface PawapayDepositInput {
  amount: number | string;
  /** With the country code: 242061234567. A Congo number without it (061234567) gets 242 in front. */
  phone: string;
  /** Guessed from a Congo number when not given: 06 is MTN_MOMO_COG, 04 and 05 are AIRTEL_COG. */
  provider?: PawapayProvider;
  currency?: string;
  /** Give the same one to retry a call whose answer was lost; a new UUID v4 otherwise. Save it first. */
  depositId?: string;
  /** Your order id, sent back in the status and the callback. */
  clientReferenceId?: string;
  /** Shown to the payer: 4 to 22 letters, digits and spaces. Your company name when not given. */
  customerMessage?: string;
  /** Up to 10 items of one key each, such as `{ orderId: "o-42" }`; add `isPII: true` to an item holding personal data. */
  metadata?: Array<Record<string, string | boolean>>;
  /** Only for operators that need an OTP from the payer first. */
  preAuthorisationCode?: string;
}

export interface PawapayWaitOptions {
  /** 5 minutes by default. */
  timeoutMs?: number;
  intervalMs?: number;
}

export interface PawapayPrediction {
  country: string;
  provider: PawapayProvider;
  /** The number cleaned as pawaPay wants it. */
  phoneNumber: string;
}

/** What /v2/active-conf answers, loosely typed: pawaPay adds fields over time. */
export interface PawapayActiveConf {
  companyName?: string;
  signatureConfiguration?: { signedRequestsOnly?: boolean; signedCallbacks?: boolean };
  countries?: Array<{
    country: string;
    prefix?: string;
    providers?: Array<{
      provider: PawapayProvider;
      displayName?: string;
      logo?: string;
      nameDisplayedToCustomer?: string;
      currencies?: Array<{
        currency: string;
        /** Keyed by DEPOSIT, PAYOUT, REFUND...; each has `status` (OPERATIONAL, DELAYED, CLOSED), minAmount, maxAmount and decimalsInAmount. */
        operationTypes?: Record<string, Record<string, unknown>>;
      }>;
    }>;
  }>;
}

export interface PawapayCallbackRequest {
  /** POST by default. */
  method?: string;
  headers: Headers | Record<string, string | string[] | undefined>;
  /** The body exactly as received: its digest is checked on these bytes. */
  rawBody: string | Uint8Array;
}

const FINAL = new Set(["COMPLETED", "FAILED"]);
const KEYS_TTL_MS = 60 * 60_000;
const KEYS_REFETCH_MS = 60_000;
const SKEW_S = 5;

/** The number as pawaPay wants it: digits only, with the country code. A 9-digit Congo number gets 242. */
export function pawapayNumber(phone: string): string {
  let digits = phone.replace(/\D/g, "");
  if (digits === "") throw new Error(`phone has no digits: ${JSON.stringify(phone)}`);
  if (digits.startsWith("00")) digits = digits.slice(2);
  return digits.length === 9 && digits.startsWith("0") ? `242${digits}` : digits;
}

/** MTN_MOMO_COG for 06, AIRTEL_COG for 04 and 05; undefined for any other number. */
export function congoProvider(phone: string): PawapayProvider | undefined {
  const n = pawapayNumber(phone);
  if (n.length !== 12 || !n.startsWith("242")) return undefined;
  const prefix = n.slice(3, 5);
  if (prefix === "06") return "MTN_MOMO_COG";
  if (prefix === "04" || prefix === "05") return "AIRTEL_COG";
  return undefined;
}

function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

// pawaPay's amount pattern: no sign, no exponent, no leading zero, at most 3 decimals.
const AMOUNT = /^(0|[1-9][0-9]{0,17})(\.[0-9]{0,3}[1-9])?$/;

function amountOf(v: number | string): string {
  const s = typeof v === "number" ? String(v) : v.trim();
  if (!AMOUNT.test(s) || Number(s) <= 0) throw new Error(`amount is not a plain positive amount: ${String(v)}`);
  return s;
}

/** fetch failed (network) or the call timed out: the answer was lost, not refused. */
function lostAnswer(err: unknown): boolean {
  const name = err instanceof Error ? err.name : "";
  return err instanceof TypeError || name === "TimeoutError" || name === "AbortError";
}

/**
 * pawaPay (merchant API v2), deposits from mobile money wallets. The same code runs against pawaPay's sandbox
 * (`sandbox`) and production (`live`): only the options change. `mock` takes your URL, but Mbongo does not
 * mock pawaPay yet: its calls answer 404 there.
 */
export class Pawapay {
  readonly mode: Mode;
  readonly baseUrl: string;
  readonly currency: string;
  readonly callbackUrl: string | undefined;
  private readonly apiToken: string;
  private readonly fetcher: Fetch;
  private readonly timeoutMs: number;
  private keys: { at: number; byId: Map<string, string> } | undefined;
  private keysTriedAt = 0;
  private keysPending: Promise<void> | undefined;

  constructor(opts: PawapayOptions) {
    if (!["mock", "sandbox", "live"].includes(opts.mode)) throw new Error(`unknown mode ${String(opts.mode)}`);
    if (opts.mode === "mock" && !opts.baseUrl) throw new Error("mock mode needs baseUrl: your Mbongo URL");
    if (!opts.apiToken) throw new Error("apiToken is required");
    this.mode = opts.mode;
    this.baseUrl = trimSlash(opts.baseUrl ?? (opts.mode === "sandbox" ? PAWAPAY_SANDBOX_URL : PAWAPAY_LIVE_URL));
    this.currency = opts.currency ?? "XAF";
    this.callbackUrl = opts.callbackUrl;
    this.apiToken = opts.apiToken;
    this.fetcher = opts.fetch ?? globalThis.fetch;
    this.timeoutMs = opts.timeoutMs ?? 30_000;
  }

  /**
   * Asks the payer to approve a deposit on their phone. Resolves once pawaPay has ACCEPTED it, not once paid:
   * follow it with {@link getDeposit}, {@link waitForDeposit} or your callback. Throws {@link PawapayError} when
   * pawaPay REJECTED it (`code` says why), {@link PawapayDuplicateError} when the depositId was used before. On
   * {@link PawapayNoAnswerError} or an error whose `outcomeUnknown` is true, ask the status of the same
   * depositId, or send it again with it: pawaPay ignores a duplicate.
   */
  async deposit(input: PawapayDepositInput): Promise<{ depositId: string; created?: string }> {
    const depositId = input.depositId ?? randomUUID();
    const phoneNumber = pawapayNumber(input.phone);
    const provider = input.provider ?? congoProvider(phoneNumber);
    if (!provider) throw new Error(`no provider given, and ${phoneNumber} is not an MTN or Airtel Congo number`);
    const body: Record<string, unknown> = {
      depositId,
      amount: amountOf(input.amount),
      currency: input.currency ?? this.currency,
      payer: { type: "MMO", accountDetails: { phoneNumber, provider } },
    };
    if (input.clientReferenceId !== undefined) body["clientReferenceId"] = input.clientReferenceId;
    if (input.customerMessage !== undefined) body["customerMessage"] = input.customerMessage;
    if (input.metadata !== undefined) body["metadata"] = input.metadata;
    if (input.preAuthorisationCode !== undefined) body["preAuthorisationCode"] = input.preAuthorisationCode;

    let a: Answer;
    try {
      a = await this.raw("POST", "/v2/deposits", body);
    } catch (err) {
      throw new PawapayNoAnswerError(depositId, err);
    }
    const status = field(a.body, "status");
    if (a.status === 200 && status === "ACCEPTED") {
      const created = str(field(a.body, "created"));
      return created ? { depositId, created } : { depositId };
    }
    if (a.status === 200 && status === "DUPLICATE_IGNORED") throw new PawapayDuplicateError(a, "deposit");
    throw new PawapayError(a, "deposit");
  }

  /** The deposit as pawaPay has it. A depositId pawaPay never got comes back with status NOT_FOUND. */
  async getDeposit(depositId: string): Promise<PawapayDeposit> {
    const a = await this.raw("GET", `/v2/deposits/${encodeURIComponent(depositId)}`);
    const found = field(a.body, "status");
    if (a.status === 200 && found === "NOT_FOUND") return { depositId, status: "NOT_FOUND" };
    const data = field(a.body, "data");
    if (a.status !== 200 || found !== "FOUND" || typeof field(data, "status") !== "string") {
      throw new PawapayError(a, "deposit status");
    }
    return { ...(data as Omit<PawapayDeposit, "depositId">), depositId: str(field(data, "depositId")) ?? depositId };
  }

  /**
   * Asks the status until COMPLETED or FAILED, or the time is up (then the last status). A lost answer, a
   * 5xx or a 429 says nothing about the deposit: it asks again rather than throw.
   */
  async waitForDeposit(depositId: string, opts: PawapayWaitOptions = {}): Promise<PawapayDeposit> {
    const deadline = Date.now() + (opts.timeoutMs ?? 5 * 60_000);
    const interval = opts.intervalMs ?? 5_000;
    let last: PawapayDeposit | undefined;
    let failure: unknown;
    for (;;) {
      try {
        last = await this.getDeposit(depositId);
        if (FINAL.has(last.status)) return last;
      } catch (err) {
        const again = err instanceof PawapayError
          ? err.outcomeUnknown || err.status === 408 || err.status === 429
          : lostAnswer(err);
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

  /** Asks pawaPay to send the callback of a final deposit again (one made in the last 90 days). */
  async resendDepositCallback(depositId: string): Promise<void> {
    const a = await this.raw("POST", `/v2/deposits/resend-callback/${encodeURIComponent(depositId)}`);
    if (a.status !== 200 || field(a.body, "status") !== "ACCEPTED") throw new PawapayError(a, "resend callback");
  }

  /** Which operator a number belongs to, as pawaPay guesses it; any country. */
  async predictProvider(phone: string): Promise<PawapayPrediction> {
    const a = await this.raw("POST", "/v2/predict-provider", { phoneNumber: phone });
    if (a.status !== 200 || typeof field(a.body, "provider") !== "string") {
      throw new PawapayError(a, "predict provider");
    }
    return a.body as PawapayPrediction;
  }

  /** The operators open on the account, with their limits and status. Filter by country (COG) and operation (DEPOSIT). */
  async activeConf(filter: { country?: string; operationType?: string } = {}): Promise<PawapayActiveConf> {
    const q = new URLSearchParams();
    if (filter.country) q.set("country", filter.country);
    if (filter.operationType) q.set("operationType", filter.operationType);
    const qs = q.toString();
    const a = await this.raw("GET", `/v2/active-conf${qs ? `?${qs}` : ""}`);
    if (a.status !== 200) throw new PawapayError(a, "active configuration");
    return a.body as PawapayActiveConf;
  }

  /**
   * Checks a signed callback (RFC 9421, ECDSA P-256 with SHA-256, body digest SHA-512). True when the signature
   * is pawaPay's, false when it is wrong, expired, has no expiry or cannot be checked, null when the callback
   * is not signed. Throws when the client has no callbackUrl: a setup mistake, not a bad callback.
   * Signed callbacks are turned on in pawaPay's dashboard; until then every callback comes back null.
   * A good signature says pawaPay sent it, not that the deposit is yours or paid: read it with getDeposit.
   */
  async verifyCallback(req: PawapayCallbackRequest): Promise<boolean | null> {
    const header = headerReader(req.headers);
    const signature = header("signature");
    const input = header("signature-input");
    if (signature === undefined && input === undefined) return null;
    if (!signature || !input) return false;
    if (!this.callbackUrl) throw new Error("verifyCallback needs the callbackUrl option: the URL set in pawaPay's dashboard");

    const body = typeof req.rawBody === "string" ? Buffer.from(req.rawBody) : Buffer.from(req.rawBody);
    const digestHeader = header("content-digest");
    const digest = digestHeader && /^\s*sha-512=/i.test(digestHeader) ? byteSequence(digestHeader.trim()) : undefined;
    const expected = createHash("sha512").update(body).digest();
    if (!digest || !digest.equals(expected)) return false;

    const eq = input.indexOf("=");
    if (eq < 1) return false;
    const label = input.slice(0, eq).trim();
    const params = input.slice(eq + 1).trim();
    const list = /^\(([^)]*)\)(.*)$/.exec(params);
    if (!list) return false;
    const components = [...(list[1] ?? "").matchAll(/"([^"]+)"/g)].map((m) => m[1] ?? "");
    if (!components.includes("content-digest")) return false;
    const attrs = new Map<string, string>();
    for (const part of (list[2] ?? "").split(";")) {
      const at = part.indexOf("=");
      if (at > 0) attrs.set(part.slice(0, at).trim(), part.slice(at + 1).trim().replace(/^"|"$/g, ""));
    }
    if (attrs.get("alg") !== "ecdsa-p256-sha256") return false;
    const expires = Number(attrs.get("expires"));
    // pawaPay always sets expires (created + 60 s); without it an old callback could be sent again forever.
    if (!Number.isFinite(expires) || Date.now() / 1000 > expires + SKEW_S) return false;
    const keyId = attrs.get("keyid");
    if (!keyId) return false;

    const sig = signature.split(",").map((s) => s.trim()).find((s) => s.startsWith(`${label}=`));
    const sigBytes = sig ? byteSequence(sig.slice(label.length + 1)) : undefined;
    if (!sigBytes) return false;

    const url = new URL(this.callbackUrl);
    const lines: string[] = [];
    for (const name of components) {
      let value: string | undefined;
      if (name === "@method") value = (req.method ?? "POST").toUpperCase();
      else if (name === "@authority") value = url.host;
      else if (name === "@path") value = url.pathname;
      else if (name === "@query") value = url.search || "?";
      else if (name.startsWith("@")) return false;
      else value = header(name)?.trim();
      if (value === undefined) return false;
      lines.push(`"${name}": ${value}`);
    }
    lines.push(`"@signature-params": ${params}`);

    const key = await this.publicKey(keyId);
    if (!key) return false;
    try {
      // pawaPay signs in DER; 64 bytes is the raw r||s form, accepted too.
      return verify("sha256", Buffer.from(lines.join("\n")),
        { key, dsaEncoding: sigBytes.length === 64 ? "ieee-p1363" : "der" }, sigBytes);
    } catch {
      return false;
    }
  }

  private async publicKey(keyId: string): Promise<string | undefined> {
    const known = this.keys?.byId.get(keyId);
    if (known && this.keys && Date.now() - this.keys.at < KEYS_TTL_MS) return known;
    // At most one fetch a minute, failed or not, and one at a time: unknown key ids must not flood pawaPay.
    if (Date.now() - this.keysTriedAt >= KEYS_REFETCH_MS) {
      this.keysTriedAt = Date.now();
      this.keysPending ??= this.fetchKeys().finally(() => {
        this.keysPending = undefined;
      });
    }
    if (this.keysPending) await this.keysPending;
    return this.keys?.byId.get(keyId) ?? known;
  }

  private async fetchKeys(): Promise<void> {
    let a: Answer;
    try {
      a = await this.raw("GET", "/v2/public-key/http");
    } catch {
      return;
    }
    if (a.status !== 200 || !Array.isArray(a.body)) return;
    const byId = new Map<string, string>();
    for (const k of a.body as unknown[]) {
      const id = str(field(k, "id"));
      const pem = str(field(k, "key"));
      if (id && pem) byId.set(id, pem);
    }
    this.keys = { at: Date.now(), byId };
  }

  /** @internal */
  raw(method: string, path: string, body?: unknown): Promise<Answer> {
    return send(this.fetcher, this.baseUrl + path,
      { method, headers: { Authorization: `Bearer ${this.apiToken}` }, body }, this.timeoutMs);
  }
}

/**
 * Reads a pawaPay deposit callback body. Check its signature first with {@link Pawapay.verifyCallback} when
 * signed callbacks are on; either way, confirm with getDeposit before you deliver anything.
 */
export function parsePawapayCallback(body: unknown): PawapayDeposit {
  const raw = typeof body === "string" ? (JSON.parse(body) as unknown) : body;
  const depositId = str(field(raw, "depositId"));
  const status = str(field(raw, "status"));
  if (!depositId || !status) throw new Error("not a pawaPay deposit callback: no depositId or status");
  return { ...(raw as Omit<PawapayDeposit, "depositId" | "status">), depositId, status };
}

function headerReader(h: PawapayCallbackRequest["headers"]): (name: string) => string | undefined {
  if (typeof (h as Headers).get === "function") {
    return (name) => (h as Headers).get(name) ?? undefined;
  }
  const lower = new Map<string, string>();
  for (const [k, v] of Object.entries(h)) {
    if (v !== undefined) lower.set(k.toLowerCase(), Array.isArray(v) ? v.join(", ") : v);
  }
  return (name) => lower.get(name);
}

/** The bytes of a structured-field byte sequence `:base64:`, after an optional `key=`. */
function byteSequence(v: string): Buffer | undefined {
  const m = /^(?:[^=:]+=)?:([A-Za-z0-9+/=]+):$/.exec(v.trim());
  return m?.[1] ? Buffer.from(m[1], "base64") : undefined;
}
