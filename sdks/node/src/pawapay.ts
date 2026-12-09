import { createHash, randomUUID, verify } from "node:crypto";
import { PawapayDuplicateError, PawapayError, PawapayNoAnswerError } from "./errors.js";
import { field, lostAnswer, send, trimSlash, type Answer, type Fetch, type Mode } from "./http.js";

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

/**
 * COMPLETED and FAILED are final. ACCEPTED, ENQUEUED, PROCESSING and IN_RECONCILIATION are not: ask again later.
 * ENQUEUED waits for the operator to open again; {@link Pawapay.failEnqueuedPayout} can end it. NOT_FOUND: pawaPay
 * has none with this id, so it was never made; send it again with the same id.
 */
export type PawapayPayoutStatusValue =
  | "ACCEPTED" | "ENQUEUED" | "PROCESSING" | "IN_RECONCILIATION" | "COMPLETED" | "FAILED" | "NOT_FOUND" | (string & {});

export interface PawapayAccount {
  type: string;
  accountDetails: { phoneNumber: string; provider: PawapayProvider };
}

export interface PawapayPayout {
  payoutId: string;
  status: PawapayPayoutStatusValue;
  amount?: string;
  currency?: string;
  country?: string;
  recipient?: PawapayAccount;
  customerMessage?: string;
  clientReferenceId?: string;
  providerTransactionId?: string;
  created?: string;
  /** Only when FAILED: RECIPIENT_NOT_FOUND, PAWAPAY_WALLET_OUT_OF_FUNDS, MANUALLY_CANCELLED... */
  failureReason?: PawapayFailureReason;
  metadata?: Record<string, unknown>;
}

/** A refund is paid to the deposit's payer, who is its `recipient`. */
export interface PawapayRefund extends Omit<PawapayPayout, "payoutId"> {
  refundId: string;
}

export interface PawapayPayoutInput {
  amount: number | string;
  /** The recipient's number, with the country code: 242061234567. A Congo number without it gets 242 in front. */
  phone: string;
  /** Guessed from a Congo number when not given: 06 is MTN_MOMO_COG, 04 and 05 are AIRTEL_COG. */
  provider?: PawapayProvider;
  currency?: string;
  /** Give the same one to retry a call whose answer was lost; a new UUID v4 otherwise. Save it first. */
  payoutId?: string;
  clientReferenceId?: string;
  /** Shown to the recipient: 4 to 22 letters, digits and spaces. */
  customerMessage?: string;
  metadata?: Array<Record<string, string | boolean>>;
}

export interface PawapayRefundInput {
  depositId: string;
  /** All of it or a part; refunds of one deposit may not add up to more than it. */
  amount: number | string;
  currency?: string;
  /** Give the same one to retry a call whose answer was lost; a new UUID v4 otherwise. Save it first. */
  refundId?: string;
  clientReferenceId?: string;
  metadata?: Array<Record<string, string | boolean>>;
}

export interface PawapayBulkResult {
  payoutId: string;
  /** Empty when pawaPay gave none, as for an UNKNOWN_ERROR. */
  status: "ACCEPTED" | "REJECTED" | "DUPLICATE_IGNORED" | (string & {});
  created?: string;
  failureReason?: PawapayFailureReason;
  /**
   * True when this payout may exist: pawaPay gave no status or failed with UNKNOWN_ERROR. Ask its status, or send
   * it again with the same payoutId; never a new one.
   */
  outcomeUnknown: boolean;
}

/** `provider` is empty for a country-wide wallet. */
export interface PawapayWalletBalance {
  country: string;
  balance: string;
  currency: string;
  provider?: string;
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
  /**
   * The URL this callback was sent to, when it is not the client's callbackUrl: payout and refund callbacks have
   * their own URLs in pawaPay's dashboard. The signature covers its host and path.
   */
  callbackUrl?: string;
}

const FINAL = new Set(["COMPLETED", "FAILED"]);

interface Kind {
  path: string;
  idKey: string;
  label: string;
}

const DEPOSIT: Kind = { path: "deposits", idKey: "depositId", label: "deposit" };
const PAYOUT: Kind = { path: "payouts", idKey: "payoutId", label: "payout" };
const REFUND: Kind = { path: "refunds", idKey: "refundId", label: "refund" };
const KEYS_TTL_MS = 60 * 60_000;
const KEYS_REFETCH_MS = 60_000;
const SKEW_S = 5;

/** The number as pawaPay wants it: digits only, with the country code. A 9-digit Congo number gets 242. */
export function pawapayNumber(phone: string): string {
  const digits = digitsOf(phone);
  return digits.length === 9 && digits.startsWith("0") ? `242${digits}` : digits;
}

function digitsOf(phone: string): string {
  const digits = phone.replace(/\D/g, "");
  if (digits === "") throw new Error(`phone has no digits: ${JSON.stringify(phone)}`);
  return digits.startsWith("00") ? digits.slice(2) : digits;
}

function account(phone: string, given: PawapayProvider | undefined) {
  // A 9-digit number starting with 0 is local in other pawaPay countries too: 242 only for Congo.
  const phoneNumber = given === undefined || given.endsWith("_COG") ? pawapayNumber(phone) : digitsOf(phone);
  const provider = given ?? congoProvider(phoneNumber);
  if (!provider) throw new Error(`no provider given, and ${phoneNumber} is not an MTN or Airtel Congo number`);
  return { type: "MMO", accountDetails: { phoneNumber, provider } };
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

// pawaPay's amount shape: no sign, no exponent, no leading zero, at most 4 decimals.
const AMOUNT = /^(0|[1-9][0-9]{0,17})(\.[0-9]{1,4})?$/;

/**
 * Trailing zero decimals are dropped: pawaPay writes amounts as "1500.00" but refuses any decimal for an
 * operator that has none (XAF), so an amount read from a deposit can be sent back as it is.
 */
function amountOf(v: number | string): string {
  const s = typeof v === "number" ? String(v) : v.trim();
  if (!AMOUNT.test(s) || Number(s) <= 0) throw new Error(`amount is not a plain positive amount: ${String(v)}`);
  return s.includes(".") ? s.replace(/\.?0+$/, "") : s;
}

/**
 * pawaPay (merchant API v2): deposits from mobile money wallets, payouts to them and refunds of deposits. The
 * same code runs against pawaPay's sandbox (`sandbox`), production (`live`) and Mbongo's mock (`mock`, your
 * Mbongo URL): only the options change.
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
    const body: Record<string, unknown> = {
      depositId,
      amount: amountOf(input.amount),
      currency: input.currency ?? this.currency,
      payer: account(input.phone, input.provider),
    };
    if (input.clientReferenceId !== undefined) body["clientReferenceId"] = input.clientReferenceId;
    if (input.customerMessage !== undefined) body["customerMessage"] = input.customerMessage;
    if (input.metadata !== undefined) body["metadata"] = input.metadata;
    if (input.preAuthorisationCode !== undefined) body["preAuthorisationCode"] = input.preAuthorisationCode;

    const created = await this.initiate(DEPOSIT, depositId, body);
    return created ? { depositId, created } : { depositId };
  }

  /** The deposit as pawaPay has it. A depositId pawaPay never got comes back with status NOT_FOUND. */
  getDeposit(depositId: string): Promise<PawapayDeposit> {
    return this.find<PawapayDeposit>(DEPOSIT, depositId);
  }

  /**
   * Asks the status until COMPLETED or FAILED, or the time is up (then the last status). A lost answer, a
   * 5xx or a 429 says nothing about the deposit: it asks again rather than throw.
   */
  waitForDeposit(depositId: string, opts: PawapayWaitOptions = {}): Promise<PawapayDeposit> {
    return this.waitFor(() => this.getDeposit(depositId), opts);
  }

  /** Asks pawaPay to send the callback of a final deposit again (one made in the last 90 days). */
  resendDepositCallback(depositId: string): Promise<void> {
    return this.act(DEPOSIT, "resend-callback", depositId, "resend callback");
  }

  /**
   * Sends money from your pawaPay wallet to a mobile money account. pawaPay sets the amount aside at once and
   * takes its fee on completion. Resolves once ACCEPTED, not once paid: follow it with {@link getPayout},
   * {@link waitForPayout} or your callback. Errors as for {@link deposit}: a REJECTED payout throws
   * {@link PawapayError}, a reused payoutId {@link PawapayDuplicateError}; on {@link PawapayNoAnswerError} or
   * `outcomeUnknown`, ask its status or send it again with the same payoutId.
   */
  async payout(input: PawapayPayoutInput): Promise<{ payoutId: string; created?: string }> {
    const payoutId = input.payoutId ?? randomUUID();
    const created = await this.initiate(PAYOUT, payoutId, this.payoutBody(input, payoutId));
    return created ? { payoutId, created } : { payoutId };
  }

  /**
   * Sends several payouts in one call. pawaPay answers each on its own, in the same order: one REJECTED does not
   * stop the others, so read every result. Throws only when the call as a whole fails. A result whose
   * `outcomeUnknown` is true may have been paid: ask its status, or send it again with the same payoutId.
   */
  async payouts(inputs: PawapayPayoutInput[]): Promise<PawapayBulkResult[]> {
    if (inputs.length === 0) throw new Error("payouts needs at least one payout");
    const bodies = inputs.map((input) => this.payoutBody(input, input.payoutId ?? randomUUID()));
    const ids = bodies.map((b) => b["payoutId"] as string);
    let a: Answer;
    try {
      a = await this.raw("POST", "/v2/payouts/bulk", bodies);
    } catch (err) {
      throw new PawapayNoAnswerError(ids, err);
    }
    if (a.status !== 200 || !Array.isArray(a.body)) throw new PawapayError(a, "bulk payout", ids);
    return (a.body as unknown[]).map((r, i) => {
      const status = str(field(r, "status"));
      const code = str(field(field(r, "failureReason"), "failureCode"));
      return {
        ...(r as Omit<PawapayBulkResult, "payoutId" | "status" | "outcomeUnknown">),
        payoutId: str(field(r, "payoutId")) ?? ids[i] ?? "",
        status: status ?? "",
        outcomeUnknown: status === undefined || code === "UNKNOWN_ERROR",
      };
    });
  }

  /** A payoutId pawaPay never got comes back with status NOT_FOUND. */
  getPayout(payoutId: string): Promise<PawapayPayout> {
    return this.find<PawapayPayout>(PAYOUT, payoutId);
  }

  /** As {@link waitForDeposit}, for a payout. ENQUEUED is not final: it may wait long past the timeout. */
  waitForPayout(payoutId: string, opts: PawapayWaitOptions = {}): Promise<PawapayPayout> {
    return this.waitFor(() => this.getPayout(payoutId), opts);
  }

  resendPayoutCallback(payoutId: string): Promise<void> {
    return this.act(PAYOUT, "resend-callback", payoutId, "resend callback");
  }

  /** Ends an ENQUEUED payout as FAILED (MANUALLY_CANCELLED); the money set aside comes back to the wallet. */
  failEnqueuedPayout(payoutId: string): Promise<void> {
    return this.act(PAYOUT, "fail-enqueued", payoutId, "fail enqueued");
  }

  /**
   * Pays a COMPLETED deposit back to its payer, in whole or in part. Answers and errors as {@link payout}.
   */
  async refund(input: PawapayRefundInput): Promise<{ refundId: string; created?: string }> {
    const refundId = input.refundId ?? randomUUID();
    const body: Record<string, unknown> = {
      refundId,
      depositId: input.depositId,
      amount: amountOf(input.amount),
      currency: input.currency ?? this.currency,
    };
    if (input.clientReferenceId !== undefined) body["clientReferenceId"] = input.clientReferenceId;
    if (input.metadata !== undefined) body["metadata"] = input.metadata;
    const created = await this.initiate(REFUND, refundId, body);
    return created ? { refundId, created } : { refundId };
  }

  /** A refundId pawaPay never got comes back with status NOT_FOUND. */
  getRefund(refundId: string): Promise<PawapayRefund> {
    return this.find<PawapayRefund>(REFUND, refundId);
  }

  waitForRefund(refundId: string, opts: PawapayWaitOptions = {}): Promise<PawapayRefund> {
    return this.waitFor(() => this.getRefund(refundId), opts);
  }

  resendRefundCallback(refundId: string): Promise<void> {
    return this.act(REFUND, "resend-callback", refundId, "resend callback");
  }

  failEnqueuedRefund(refundId: string): Promise<void> {
    return this.act(REFUND, "fail-enqueued", refundId, "fail enqueued");
  }

  /** Less the payouts and refunds still running, which pawaPay sets aside when it accepts them. */
  async walletBalances(filter: { country?: string } = {}): Promise<PawapayWalletBalance[]> {
    const qs = filter.country ? `?${new URLSearchParams({ country: filter.country }).toString()}` : "";
    const a = await this.raw("GET", `/v2/wallet-balances${qs}`);
    const balances = field(a.body, "balances");
    if (a.status !== 200 || !Array.isArray(balances)) throw new PawapayError(a, "wallet balances");
    return balances as PawapayWalletBalance[];
  }

  private payoutBody(input: PawapayPayoutInput, payoutId: string): Record<string, unknown> {
    const body: Record<string, unknown> = {
      payoutId,
      amount: amountOf(input.amount),
      currency: input.currency ?? this.currency,
      recipient: account(input.phone, input.provider),
    };
    if (input.clientReferenceId !== undefined) body["clientReferenceId"] = input.clientReferenceId;
    if (input.customerMessage !== undefined) body["customerMessage"] = input.customerMessage;
    if (input.metadata !== undefined) body["metadata"] = input.metadata;
    return body;
  }

  private async initiate(kind: Kind, id: string, body: unknown): Promise<string | undefined> {
    let a: Answer;
    try {
      a = await this.raw("POST", `/v2/${kind.path}`, body);
    } catch (err) {
      throw new PawapayNoAnswerError(id, err);
    }
    const status = field(a.body, "status");
    if (a.status === 200 && status === "ACCEPTED") return str(field(a.body, "created"));
    if (a.status === 200 && status === "DUPLICATE_IGNORED") throw new PawapayDuplicateError(a, kind.label, id);
    throw new PawapayError(a, kind.label, id);
  }

  private async find<T>(kind: Kind, id: string): Promise<T> {
    const a = await this.raw("GET", `/v2/${kind.path}/${encodeURIComponent(id)}`);
    const found = field(a.body, "status");
    if (a.status === 200 && found === "NOT_FOUND") return { [kind.idKey]: id, status: "NOT_FOUND" } as T;
    const data = field(a.body, "data");
    if (a.status !== 200 || found !== "FOUND" || typeof field(data, "status") !== "string") {
      throw new PawapayError(a, `${kind.label} status`);
    }
    return { ...(data as object), [kind.idKey]: str(field(data, kind.idKey)) ?? id } as T;
  }

  private async act(kind: Kind, action: string, id: string, what: string): Promise<void> {
    const a = await this.raw("POST", `/v2/${kind.path}/${action}/${encodeURIComponent(id)}`);
    if (a.status !== 200 || field(a.body, "status") !== "ACCEPTED") throw new PawapayError(a, `${kind.label} ${what}`);
  }

  private async waitFor<T extends { status: string }>(get: () => Promise<T>, opts: PawapayWaitOptions): Promise<T> {
    const deadline = Date.now() + (opts.timeoutMs ?? 5 * 60_000);
    const interval = opts.intervalMs ?? 5_000;
    let last: T | undefined;
    let failure: unknown;
    for (;;) {
      try {
        last = await get();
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
    const callbackUrl = req.callbackUrl ?? this.callbackUrl;
    if (!callbackUrl) throw new Error("verifyCallback needs the callbackUrl option: the URL set in pawaPay's dashboard");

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

    const url = new URL(callbackUrl);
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
    const base = Buffer.from(lines.join("\n"));
    // pawaPay signs in DER; 64 bytes may also be the raw r||s form (or a DER one with short r and s).
    const encodings = sigBytes.length === 64 ? (["der", "ieee-p1363"] as const) : (["der"] as const);
    for (const dsaEncoding of encodings) {
      try {
        if (verify("sha256", base, { key, dsaEncoding }, sigBytes)) return true;
      } catch {
        // A malformed DER blob: try the next form.
      }
    }
    return false;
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
  return parseCallback<PawapayDeposit>(body, DEPOSIT);
}

/** Check the signature first, then confirm with getPayout. */
export function parsePawapayPayoutCallback(body: unknown): PawapayPayout {
  return parseCallback<PawapayPayout>(body, PAYOUT);
}

/** Check the signature first, then confirm with getRefund. */
export function parsePawapayRefundCallback(body: unknown): PawapayRefund {
  return parseCallback<PawapayRefund>(body, REFUND);
}

function parseCallback<T>(body: unknown, kind: Kind): T {
  const raw = typeof body === "string" ? (JSON.parse(body) as unknown) : body;
  const id = str(field(raw, kind.idKey));
  const status = str(field(raw, "status"));
  // A refund's callback may name its deposit too: only its own id makes it one of this kind.
  const other = [DEPOSIT, PAYOUT, REFUND].find((k) => k !== kind && k !== DEPOSIT && str(field(raw, k.idKey)));
  if (!id || !status || other) throw new Error(`not a pawaPay ${kind.label} callback: no ${kind.idKey} or status`);
  return { ...(raw as object), [kind.idKey]: id, status } as T;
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
