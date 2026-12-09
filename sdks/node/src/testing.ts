import { field, send, trimSlash, type Answer, type Fetch } from "./http.js";
export type { Answer, Fetch } from "./http.js";

/** Mbongo's own API (docs/openapi.json): keys, wallets, the payer's answer, faults and the report. Mock mode only. */

export type Operator = "mtn" | "airtel" | "pawapay";

export type Fault =
  | "answer_lost" | "error_after_money" | "slow" | "rate_limited" | "maintenance" | "token_revoked" | "stuck"
  | "ambiguous" | "callback_never" | "callback_twice" | "callback_late" | "callback_before_answer";

export interface MbongoOptions {
  /** Mbongo's URL, such as http://localhost:8080. */
  url: string;
  /** MBONGO_ADMIN_TOKEN, or a workspace token on the demo. */
  token: string;
  fetch?: Fetch;
  timeoutMs?: number;
}

export interface PawapayAccount {
  id: string;
  token: string;
  name: string;
  callbackUrl: string;
  signedCallbacks: boolean;
  autoApprove: boolean;
  off: boolean;
}

export interface FaultRuleInput {
  operator: Operator;
  fault: Fault;
  client?: string;
  operation?: string;
  phone?: string;
  /** 1 by default; 0 keeps the rule until removed. */
  times?: number;
  delaySeconds?: number;
}

export interface FaultRule extends FaultRuleInput {
  id: number;
  times: number;
}

export interface Run {
  id: number;
  startedAt: string;
  operator?: Operator;
  client?: string;
}

export interface Finding {
  check: string;
  group: string;
  severity: "error" | "warning";
  reference?: string;
  message: string;
  calls?: number[];
}

export interface ClientReport {
  run: number;
  operator: Operator;
  client: string;
  name?: string;
  calls: number;
  callbacks: number;
  errors: number;
  warnings: number;
  findings: Finding[];
}

export interface Report {
  run: Run;
  errors: number;
  warnings: number;
  clients: ClientReport[];
  limits: string[];
}

export interface Scope {
  operator?: Operator;
  client?: string;
}

export class MbongoAdminError extends Error {
  readonly status: number;
  readonly body: unknown;

  constructor(a: Answer, what: string) {
    const msg = field(a.body, "error");
    super(`${what}: HTTP ${a.status}${typeof msg === "string" ? `: ${msg}` : ""}`);
    this.name = "MbongoAdminError";
    this.status = a.status;
    this.body = a.body;
  }
}

/** The report found mistakes. `report` holds them. */
export class ReportError extends Error {
  readonly report: Report;

  constructor(report: Report, findings: Finding[]) {
    super(`Mbongo's report found ${report.errors} error(s) and ${report.warnings} warning(s):\n` +
      findings.map((f) => `  ${f.severity} ${f.check}${f.reference ? ` (${f.reference})` : ""}: ${f.message}`).join("\n"));
    this.name = "ReportError";
    this.report = report;
  }
}

export class Mbongo {
  readonly url: string;
  private readonly token: string;
  private readonly fetcher: Fetch;
  private readonly timeoutMs: number;

  constructor(opts: MbongoOptions) {
    this.url = trimSlash(opts.url);
    this.token = opts.token;
    this.fetcher = opts.fetch ?? globalThis.fetch;
    this.timeoutMs = opts.timeoutMs ?? 30_000;
  }

  private async call<T>(method: string, path: string, want: number, what: string, body?: unknown): Promise<T> {
    const a = await send(this.fetcher, this.url + path, {
      method, headers: { Authorization: `Bearer ${this.token}` }, body,
    }, this.timeoutMs);
    if (a.status !== want) throw new MbongoAdminError(a, what);
    return a.body as T;
  }

  readonly mtn = {
    /** Admin token only. */
    createSubscription: (product: "collection" | "disbursement", partner?: string) =>
      this.call<{ subscriptionKey: string }>("POST", "/_mbongo/mtn/subscriptions", 201, "MTN subscription",
        { product, partner }),
    /** Admin token only. */
    createApiUser: (input: { subscriptionKey: string; targetEnvironment: "sandbox" | "mtncongo";
      providerCallbackHost?: string; autoApprove?: boolean }) =>
      this.call<{ apiUser: string; apiKey: string }>("POST", "/_mbongo/mtn/api-users", 201, "MTN API user", input),
    /**
     * A subscription and an API user in one go: the keys {@link Mtn} takes for one product. Admin token only.
     */
    createKeys: async (product: "collection" | "disbursement", input: {
      targetEnvironment?: "sandbox" | "mtncongo"; providerCallbackHost?: string; autoApprove?: boolean; partner?: string;
    } = {}) => {
      const { subscriptionKey } = await this.mtn.createSubscription(product, input.partner);
      const { apiUser, apiKey } = await this.mtn.createApiUser({
        subscriptionKey, targetEnvironment: input.targetEnvironment ?? "mtncongo",
        providerCallbackHost: input.providerCallbackHost, autoApprove: input.autoApprove,
      });
      return { subscriptionKey, apiUser, apiKey };
    },
    fund: (apiUser: string, amount: number | string) =>
      this.call<{ balance: string; currency: string }>("POST", `/_mbongo/mtn/${enc(apiUser)}/fund`, 200, "MTN fund",
        { amount: String(amount) }),
    approve: (apiUser: string, referenceId: string) =>
      this.call<void>("POST", `/_mbongo/mtn/${enc(apiUser)}/requests/${enc(referenceId)}/approve`, 204, "MTN approve"),
    refuse: (apiUser: string, referenceId: string) =>
      this.call<void>("POST", `/_mbongo/mtn/${enc(apiUser)}/requests/${enc(referenceId)}/refuse`, 204, "MTN refuse"),
  };

  readonly airtel = {
    /** Admin token only. */
    createApp: (input: { name: string; callbackUrl?: string; callbackKey?: string; pin?: string; autoApprove?: boolean }) =>
      this.call<{ clientId: string; clientSecret: string; pin: string }>("POST", "/_mbongo/airtel/apps", 201,
        "Airtel app", input),
    fund: (clientId: string, amount: number | string) =>
      this.call<{ balance: string; currency: string }>("POST", `/_mbongo/airtel/${enc(clientId)}/fund`, 200,
        "Airtel fund", { amount: String(amount) }),
    approve: (clientId: string, transactionId: string) =>
      this.call<void>("POST", `/_mbongo/airtel/${enc(clientId)}/payments/${enc(transactionId)}/approve`, 204,
        "Airtel approve"),
    refuse: (clientId: string, transactionId: string) =>
      this.call<void>("POST", `/_mbongo/airtel/${enc(clientId)}/payments/${enc(transactionId)}/refuse`, 204,
        "Airtel refuse"),
  };

  readonly pawapay = {
    /** A merchant account: its `token` is the API token {@link Pawapay} takes. Admin token only. */
    createAccount: (input: { name: string; callbackUrl?: string; signedCallbacks?: boolean; autoApprove?: boolean }) =>
      this.call<PawapayAccount>("POST", "/_mbongo/pawapay/accounts", 201, "pawaPay account", input),
    /** Admin token only. */
    updateAccount: (account: string, input: { signedCallbacks?: boolean; autoApprove?: boolean; off?: boolean }) =>
      this.call<PawapayAccount>("PATCH", `/_mbongo/pawapay/accounts/${enc(account)}`, 200, "pawaPay account", input),
    fund: (account: string, provider: string, amount: number | string) =>
      this.call<{ provider: string; balance: string; currency: string }>("POST", `/_mbongo/pawapay/${enc(account)}/fund`,
        200, "pawaPay fund", { provider, amount: String(amount) }),
    approve: (account: string, depositId: string) =>
      this.call<void>("POST", `/_mbongo/pawapay/${enc(account)}/deposits/${enc(depositId)}/approve`, 204,
        "pawaPay approve"),
    refuse: (account: string, depositId: string) =>
      this.call<void>("POST", `/_mbongo/pawapay/${enc(account)}/deposits/${enc(depositId)}/refuse`, 204,
        "pawaPay refuse"),
  };

  /** Opens a payer's wallet, with its phone. Admin token only. */
  createCustomer(input: { operator: "mtn" | "airtel"; phone: string; currency: "XAF" | "XOF" | "EUR";
    balance?: number | string; sameDeviceAs?: string }) {
    return this.call<{ operator: Operator; phone: string; currency: string; balance: string; sameDeviceAs?: string }>(
      "POST", "/_mbongo/customers", 201, "customer",
      { ...input, balance: input.balance === undefined ? undefined : String(input.balance) });
  }

  readonly faults = {
    add: (rule: FaultRuleInput) => this.call<FaultRule>("POST", "/_mbongo/rules", 201, "fault rule", rule),
    list: () => this.call<FaultRule[]>("GET", "/_mbongo/rules", 200, "fault rules"),
    remove: (id: number) => this.call<void>("DELETE", `/_mbongo/rules/${id}`, 204, "remove fault rule"),
    /** Every rule; with a workspace token, its own. */
    clear: () => this.call<void>("DELETE", "/_mbongo/rules", 204, "clear fault rules"),
  };

  readonly report = {
    /** Later calls are reported apart from earlier ones. Without a client, for everyone (admin token only). */
    startRun: (scope: Scope = {}) => this.call<Run>("POST", "/_mbongo/report/runs", 201, "report run", scope),
    runs: (scope: Scope = {}) => this.call<Run[]>("GET", `/_mbongo/report/runs${query(scope)}`, 200, "report runs"),
    get: (scope: Scope & { run?: number } = {}) =>
      this.call<Report>("GET", `/_mbongo/report${query(scope)}`, 200, "report"),
    /**
     * Throws a {@link ReportError} listing the findings when the report has errors, or warnings too with
     * `{ warnings: true }`. Returns the report otherwise.
     */
    expectClean: async (scope: Scope & { run?: number; warnings?: boolean } = {}) => {
      const { warnings, ...rest } = scope;
      const r = await this.report.get(rest);
      const bad = r.clients.flatMap((c) => c.findings).filter((f) => f.severity === "error" || warnings);
      if (bad.length > 0) throw new ReportError(r, bad);
      return r;
    },
  };

  /** A link to one number's payment prompts, for /_mbongo/embed.js on your page. */
  phoneLink(input: { operator: "mtn" | "airtel"; number: string; origin: string }) {
    return this.call<{ url: string; origin: string; expiresAt: string }>("POST", "/_mbongo/phone-links", 201,
      "phone link", input);
  }
}

function enc(s: string): string {
  return encodeURIComponent(s);
}

function query(scope: object): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(scope)) if (v !== undefined && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s ? `?${s}` : "";
}
