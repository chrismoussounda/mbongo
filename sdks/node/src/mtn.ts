import { randomUUID } from "node:crypto";
import { MtnDuplicateError, MtnError, MtnNoAnswerError } from "./errors.js";
import { field, lostAnswer, send, trimSlash, type Answer, type Fetch, type Mode } from "./http.js";

export const MTN_SANDBOX_URL = "https://sandbox.momodeveloper.mtn.com";
export const MTN_LIVE_URL = "https://momoapi.momo.africa";

export interface MtnProductKeys {
  subscriptionKey: string;
  apiUser: string;
  apiKey: string;
}

export interface MtnOptions {
  mode: Mode;
  /** Required in mock mode (Mbongo's URL); defaults to MTN's URL for the mode otherwise. */
  baseUrl?: string;
  /** `sandbox` in sandbox mode, `mtncongo` otherwise. In mock mode, the one the API user was made with. */
  targetEnvironment?: string;
  /** EUR for the sandbox environment, XAF otherwise. */
  currency?: string;
  collection?: MtnProductKeys;
  disbursement?: MtnProductKeys;
  /** Sent as X-Callback-Url when a call does not give its own. Its host must be the API user's providerCallbackHost. */
  callbackUrl?: string;
  timeoutMs?: number;
  fetch?: Fetch;
}

/** CREATED: MTN's sandbox answers it for a request not yet pending (46733123454 keeps it). */
export type MtnStatusValue = "CREATED" | "PENDING" | "SUCCESSFUL" | "FAILED";

export interface MtnParty {
  partyIdType: string;
  partyId: string;
}

export interface MtnStatus {
  referenceId: string;
  status: MtnStatusValue;
  amount: string;
  currency: string;
  externalId?: string;
  payer?: MtnParty;
  payee?: MtnParty;
  payerMessage?: string;
  payeeNote?: string;
  financialTransactionId?: string;
  /** Only when FAILED, such as APPROVAL_REJECTED, EXPIRED or NOT_ENOUGH_FUNDS. */
  reason?: string;
}

export interface MtnBalance {
  availableBalance: string;
  currency: string;
}

export interface PaymentInput {
  amount: number | string;
  /** The number as MTN wants it, with the country code: 242061234567. */
  phone: string;
  /** Your order id. MTN does not refuse a repeat, so two payments for one order are possible. */
  externalId: string;
  currency?: string;
  payerMessage?: string;
  payeeNote?: string;
  /** Give the same one to retry a call whose answer was lost; a new UUID v4 otherwise. */
  referenceId?: string;
  callbackUrl?: string;
}

export interface RefundInput {
  amount: number | string;
  /** The referenceId of the successful request to pay to refund. */
  referenceIdToRefund: string;
  externalId: string;
  currency?: string;
  payerMessage?: string;
  payeeNote?: string;
  referenceId?: string;
  callbackUrl?: string;
}

export interface WaitOptions {
  /** 5 minutes by default: MTN's approval window. */
  timeoutMs?: number;
  intervalMs?: number;
}

/** How the account holder is named, as MTN's accountHolderIdType says. */
export type MtnAccountType = "msisdn" | "email" | "party_code";

export interface MtnApiUser {
  providerCallbackHost: string;
  targetEnvironment: string;
}

type Product = "collection" | "disbursement";
export type PayoutKind = "transfer" | "deposit" | "refund";

const RENEW_BEFORE_MS = 60_000;

class Product_ {
  private token: { value: string; expiresAt: number } | undefined;
  private pending: Promise<string> | undefined;

  constructor(
    private readonly mtn: Mtn,
    private readonly product: Product,
    private readonly keys: MtnProductKeys,
  ) {}

  private async freshToken(): Promise<string> {
    const now = Date.now();
    if (this.token && now < this.token.expiresAt) return this.token.value;
    this.pending ??= this.askToken().finally(() => {
      this.pending = undefined;
    });
    return this.pending;
  }

  private async askToken(): Promise<string> {
    const basic = Buffer.from(`${this.keys.apiUser}:${this.keys.apiKey}`).toString("base64");
    const a = await this.mtn.raw("POST", `/${this.product}/token/`, {
      Authorization: `Basic ${basic}`,
      "Ocp-Apim-Subscription-Key": this.keys.subscriptionKey,
    });
    const value = field(a.body, "access_token");
    if (a.status !== 200 || typeof value !== "string") throw new MtnError(a, `${this.product} token`, true);
    const seconds = Number(field(a.body, "expires_in")) || 3600;
    this.token = { value, expiresAt: Date.now() + Math.max(0, seconds * 1000 - RENEW_BEFORE_MS) };
    return value;
  }

  /** Calls with a token, and asks a new one once if MTN says the token is no longer good. */
  async call(method: string, path: string, extra: Record<string, string> = {}, body?: unknown,
    referenceId?: string): Promise<Answer> {
    for (let attempt = 0; ; attempt++) {
      const token = await this.freshToken();
      let a: Answer;
      try {
        a = await this.mtn.raw(method, path, {
          Authorization: `Bearer ${token}`,
          "Ocp-Apim-Subscription-Key": this.keys.subscriptionKey,
          "X-Target-Environment": this.mtn.targetEnvironment,
          ...extra,
        }, body);
      } catch (err) {
        if (referenceId === undefined) throw err;
        throw new MtnNoAnswerError(referenceId, err);
      }
      if (a.status !== 401 || attempt > 0 || field(a.body, "statusCode") === 401) return a;
      this.token = undefined;
    }
  }

  async create(kind: string, path: string, body: Record<string, unknown>, referenceId: string | undefined,
    callbackUrl: string | undefined): Promise<{ referenceId: string }> {
    const ref = referenceId ?? randomUUID();
    const headers: Record<string, string> = { "X-Reference-Id": ref };
    const cb = callbackUrl ?? this.mtn.callbackUrl;
    if (cb) headers["X-Callback-Url"] = cb;
    const a = await this.call("POST", path, headers, body, ref);
    if (a.status === 202) return { referenceId: ref };
    if (a.status === 409) throw new MtnDuplicateError(a, kind);
    throw new MtnError(a, kind);
  }

  async status(path: string, referenceId: string, what: string): Promise<MtnStatus> {
    const a = await this.call("GET", `${path}/${encodeURIComponent(referenceId)}`);
    if (a.status !== 200) throw new MtnError(a, what);
    if (!isStatus(field(a.body, "status"))) throw new MtnError(a, `${what}, no known status`);
    return { ...(a.body as Omit<MtnStatus, "referenceId">), referenceId };
  }

  async balance(): Promise<MtnBalance> {
    const a = await this.call("GET", `/${this.product}/v1_0/account/balance`);
    if (a.status !== 200) throw new MtnError(a, `${this.product} balance`);
    return a.body as MtnBalance;
  }

  async isActive(id: string, type: MtnAccountType): Promise<boolean> {
    const a = await this.call("GET",
      `/${this.product}/v1_0/accountholder/${encodeURIComponent(type)}/${encodeURIComponent(id)}/active`);
    if (a.status !== 200) throw new MtnError(a, "account holder");
    return field(a.body, "result") === true;
  }

  async waitFor(get: () => Promise<MtnStatus>, opts: WaitOptions = {}): Promise<MtnStatus> {
    const deadline = Date.now() + (opts.timeoutMs ?? 5 * 60_000);
    const interval = opts.intervalMs ?? 5_000;
    let last: MtnStatus | undefined;
    let failure: unknown;
    for (;;) {
      try {
        last = await get();
        if (last.status === "SUCCESSFUL" || last.status === "FAILED") return last;
      } catch (err) {
        // These say nothing about the payment: ask again rather than call it failed.
        const again = err instanceof MtnError
          ? err.status >= 500 || err.status === 408 || err.status === 429 || err.status === 200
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
}

/** Collections: asking customers to pay. */
export class MtnCollection {
  private readonly p: Product_;

  constructor(private readonly mtn: Mtn, keys: MtnProductKeys) {
    this.p = new Product_(mtn, "collection", keys);
  }

  /**
   * Asks the customer to pay. Resolves once MTN has taken the request (202), not once paid: follow it with
   * {@link getStatus}, {@link waitFor} or your callback. On {@link MtnNoAnswerError} or a 5xx, ask the status
   * with the same referenceId, or send again with it; never under a new one.
   */
  requestToPay(input: PaymentInput): Promise<{ referenceId: string }> {
    return this.p.create("request to pay", "/collection/v1_0/requesttopay", {
      amount: String(input.amount),
      currency: input.currency ?? this.mtn.currency,
      externalId: input.externalId,
      payer: { partyIdType: "MSISDN", partyId: input.phone },
      payerMessage: input.payerMessage ?? "",
      payeeNote: input.payeeNote ?? "",
    }, input.referenceId, input.callbackUrl);
  }

  getStatus(referenceId: string): Promise<MtnStatus> {
    return this.p.status("/collection/v1_0/requesttopay", referenceId, "request to pay status");
  }

  /**
   * Asks the status until SUCCESSFUL or FAILED, or the time is up (then the last status, still PENDING or
   * CREATED). A lost, 5xx, 408 or 429 answer, or one with no status to read, is asked again; it throws only if
   * no status came by then.
   */
  waitFor(referenceId: string, opts?: WaitOptions): Promise<MtnStatus> {
    return this.p.waitFor(() => this.getStatus(referenceId), opts);
  }

  getBalance(): Promise<MtnBalance> {
    return this.p.balance();
  }

  /**
   * Whether the account holder is active: a number by default (242061234567), or an email or party code.
   * Not answered by MTN's sandbox environment; Mbongo answers numbers only.
   */
  isActive(id: string, type: MtnAccountType = "msisdn"): Promise<boolean> {
    return this.p.isActive(id, type);
  }
}

/** Payouts: transfers, deposits and refunds. Nobody approves them. */
export class MtnDisbursement {
  private readonly p: Product_;

  constructor(private readonly mtn: Mtn, keys: MtnProductKeys) {
    this.p = new Product_(mtn, "disbursement", keys);
  }

  private payout(kind: PayoutKind, input: PaymentInput): Promise<{ referenceId: string }> {
    return this.p.create(kind, `/disbursement/v1_0/${kind}`, {
      amount: String(input.amount),
      currency: input.currency ?? this.mtn.currency,
      externalId: input.externalId,
      payee: { partyIdType: "MSISDN", partyId: input.phone },
      payerMessage: input.payerMessage ?? "",
      payeeNote: input.payeeNote ?? "",
    }, input.referenceId, input.callbackUrl);
  }

  transfer(input: PaymentInput): Promise<{ referenceId: string }> {
    return this.payout("transfer", input);
  }

  deposit(input: PaymentInput): Promise<{ referenceId: string }> {
    return this.payout("deposit", input);
  }

  /** Pays back a successful request to pay, to its payer. Needs a disbursement subscription of the same partner. */
  refund(input: RefundInput): Promise<{ referenceId: string }> {
    return this.p.create("refund", "/disbursement/v1_0/refund", {
      amount: String(input.amount),
      currency: input.currency ?? this.mtn.currency,
      externalId: input.externalId,
      payerMessage: input.payerMessage ?? "",
      payeeNote: input.payeeNote ?? "",
      referenceIdToRefund: input.referenceIdToRefund,
    }, input.referenceId, input.callbackUrl);
  }

  getStatus(kind: PayoutKind, referenceId: string): Promise<MtnStatus> {
    return this.p.status(`/disbursement/v1_0/${kind}`, referenceId, `${kind} status`);
  }

  waitFor(kind: PayoutKind, referenceId: string, opts?: WaitOptions): Promise<MtnStatus> {
    return this.p.waitFor(() => this.getStatus(kind, referenceId), opts);
  }

  getBalance(): Promise<MtnBalance> {
    return this.p.balance();
  }

  /** As {@link MtnCollection.isActive}, with the disbursement keys. */
  isActive(id: string, type: MtnAccountType = "msisdn"): Promise<boolean> {
    return this.p.isActive(id, type);
  }
}

/**
 * MTN MoMo. The same code runs against Mbongo (`mock`), MTN's sandbox (`sandbox`) and MTN Congo (`live`):
 * only the options change.
 */
export class Mtn {
  readonly mode: Mode;
  readonly baseUrl: string;
  readonly targetEnvironment: string;
  readonly currency: string;
  readonly callbackUrl: string | undefined;
  private readonly fetcher: Fetch;
  private readonly timeoutMs: number;
  private readonly _collection: MtnCollection | undefined;
  private readonly _disbursement: MtnDisbursement | undefined;

  constructor(opts: MtnOptions) {
    this.mode = opts.mode;
    if (opts.mode === "mock" && !opts.baseUrl) throw new Error("mock mode needs baseUrl: your Mbongo URL");
    if (!["mock", "sandbox", "live"].includes(opts.mode)) throw new Error(`unknown mode ${String(opts.mode)}`);
    this.baseUrl = trimSlash(opts.baseUrl ?? (opts.mode === "sandbox" ? MTN_SANDBOX_URL : MTN_LIVE_URL));
    this.targetEnvironment = opts.targetEnvironment ?? (opts.mode === "sandbox" ? "sandbox" : "mtncongo");
    this.currency = opts.currency ?? (this.targetEnvironment === "sandbox" ? "EUR" : "XAF");
    this.callbackUrl = opts.callbackUrl;
    this.fetcher = opts.fetch ?? globalThis.fetch;
    this.timeoutMs = opts.timeoutMs ?? 30_000;
    this._collection = opts.collection && new MtnCollection(this, opts.collection);
    this._disbursement = opts.disbursement && new MtnDisbursement(this, opts.disbursement);
  }

  get collection(): MtnCollection {
    if (!this._collection) throw new Error("no collection keys given");
    return this._collection;
  }

  get disbursement(): MtnDisbursement {
    if (!this._disbursement) throw new Error("no disbursement keys given");
    return this._disbursement;
  }

  /**
   * Makes an API user under a subscription key (MTN's sandbox, and Mbongo's sandbox environment; in
   * production MTN's partner portal makes them). Follow it with {@link createApiKey}. On
   * {@link MtnNoAnswerError}, its `referenceId` is the API user: ask {@link getApiUser} before making another.
   */
  async createApiUser(input: { subscriptionKey: string; providerCallbackHost: string; referenceId?: string }):
    Promise<{ apiUser: string }> {
    const apiUser = input.referenceId ?? randomUUID();
    let a: Answer;
    try {
      a = await this.raw("POST", "/v1_0/apiuser", {
        "Ocp-Apim-Subscription-Key": input.subscriptionKey, "X-Reference-Id": apiUser,
      }, { providerCallbackHost: input.providerCallbackHost });
    } catch (err) {
      throw new MtnNoAnswerError(apiUser, err);
    }
    if (a.status === 409) throw new MtnDuplicateError(a, "API user");
    if (a.status !== 201) throw new MtnError(a, "API user");
    return { apiUser };
  }

  /** A new API key for a sandbox API user. */
  async createApiKey(subscriptionKey: string, apiUser: string): Promise<{ apiKey: string }> {
    const a = await this.raw("POST", `/v1_0/apiuser/${encodeURIComponent(apiUser)}/apikey`,
      { "Ocp-Apim-Subscription-Key": subscriptionKey });
    const apiKey = field(a.body, "apiKey");
    if (a.status !== 201 || typeof apiKey !== "string") throw new MtnError(a, "API key");
    return { apiKey };
  }

  async getApiUser(subscriptionKey: string, apiUser: string): Promise<MtnApiUser> {
    const a = await this.raw("GET", `/v1_0/apiuser/${encodeURIComponent(apiUser)}`,
      { "Ocp-Apim-Subscription-Key": subscriptionKey });
    if (a.status !== 200) throw new MtnError(a, "API user");
    return a.body as MtnApiUser;
  }

  /** @internal */
  raw(method: string, path: string, headers: Record<string, string>, body?: unknown): Promise<Answer> {
    return send(this.fetcher, this.baseUrl + path, { method, headers, body }, this.timeoutMs);
  }
}

/**
 * Reads an MTN callback body. MTN does not sign callbacks, so anyone can send one: confirm with getStatus
 * before you deliver anything. The body may not hold the reference: give the one you put in your callback URL.
 */
export function parseMtnCallback(body: unknown, referenceId?: string): MtnStatus {
  const raw = typeof body === "string" ? (JSON.parse(body) as unknown) : body;
  if (!isStatus(field(raw, "status"))) throw new Error("not an MTN callback: no status");
  return { ...(raw as Omit<MtnStatus, "referenceId">), referenceId: referenceId ?? String(field(raw, "referenceId") ?? "") };
}

function isStatus(v: unknown): v is MtnStatusValue {
  return v === "CREATED" || v === "PENDING" || v === "SUCCESSFUL" || v === "FAILED";
}
