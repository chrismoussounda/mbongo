import { field, type Answer } from "./http.js";

/** An answer from MTN that is not a success. `code` is MTN's own code when it sent one. */
export class MtnError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly body: unknown;
  private readonly neverSent: boolean;

  constructor(answer: Answer, what: string, neverSent = false) {
    const code = codeOf(answer.body);
    const message = stringOf(field(answer.body, "message")) ?? answer.text.slice(0, 200);
    super(`${what}: HTTP ${answer.status}${code ? ` ${code}` : ""}${message ? `: ${message}` : ""}`);
    this.name = "MtnError";
    this.status = answer.status;
    this.code = code;
    this.body = answer.body;
    this.neverSent = neverSent;
  }

  /**
   * True when the call may have reached MTN and must not be sent again under a new reference: a 5xx, except
   * from the token call, which comes before anything is sent. Ask the status with the same reference instead.
   */
  get outcomeUnknown(): boolean {
    return !this.neverSent && this.status >= 500;
  }
}

/** The reference was used before: the payment exists. Ask its status instead of sending it again. */
export class MtnDuplicateError extends MtnError {
  constructor(answer: Answer, what: string) {
    super(answer, what);
    this.name = "MtnDuplicateError";
  }
}

/** No answer came back (timeout or network error). The payment may exist: ask its status. */
export class MtnNoAnswerError extends Error {
  readonly referenceId: string;

  constructor(referenceId: string, cause: unknown) {
    super(`no answer from MTN for ${referenceId}; ask its status before trying again`, { cause });
    this.name = "MtnNoAnswerError";
    this.referenceId = referenceId;
  }

  get outcomeUnknown(): boolean {
    return true;
  }
}

function codeOf(body: unknown): string | undefined {
  return stringOf(field(body, "code")) ?? stringOf(field(body, "error"));
}

function stringOf(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

/** An answer from Airtel that is not a success. `code` is Airtel's response code (DP…, ROUTER…) when it sent one. */
export class AirtelError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly body: unknown;
  private readonly neverSent: boolean;

  /** `neverSent`: no payment went out, such as a failed token, key fetch or lookup. */
  constructor(answer: Answer, what: string, neverSent = false) {
    const st = field(answer.body, "status");
    const code = stringOf(field(st, "response_code")) ?? stringOf(field(st, "result_code"))
      ?? stringOf(field(answer.body, "error"));
    const message = stringOf(field(st, "message")) ?? stringOf(field(answer.body, "error_description"))
      ?? answer.text.slice(0, 200);
    super(`${what}: HTTP ${answer.status}${code ? ` ${code}` : ""}${message ? `: ${message}` : ""}`);
    this.name = "AirtelError";
    this.status = answer.status;
    this.code = code;
    this.body = answer.body;
    this.neverSent = neverSent;
  }

  /**
   * True when the call may have gone through: a 5xx or 408, an ambiguous code (DP…00), ROUTER117
   * (timeout), or an HTTP 200 with no code to read. Ask the status with the same id instead of sending it
   * under a new one.
   */
  get outcomeUnknown(): boolean {
    if (this.neverSent) return false;
    const c = this.code ?? "";
    return this.status >= 500 || this.status === 408 || /^DP\d{9}00$/.test(c) || c === "ROUTER117"
      || (this.status === 200 && c === "");
  }
}

/**
 * The transaction id was used before (code …011 of disbursements, cash-in and cash-out): the payment exists.
 * Ask its status. Airtel's docs give no such code for collections: a reused collection id comes back as a
 * plain AirtelError, so ask getPayment for that id before anything else.
 */
export class AirtelDuplicateError extends AirtelError {
  constructor(answer: Answer, what: string) {
    super(answer, what);
    this.name = "AirtelDuplicateError";
  }

  static matches(answer: Answer): boolean {
    return /^DP0(09|10)00001011$/.test(String(field(field(answer.body, "status"), "response_code")));
  }
}

/** No answer came back (timeout or network error). The payment may exist: ask its status. */
export class AirtelNoAnswerError extends Error {
  readonly id: string;

  constructor(id: string, cause: unknown, advice = "ask its status before trying again") {
    super(`no answer from Airtel for ${id}; ${advice}`, { cause });
    this.name = "AirtelNoAnswerError";
    this.id = id;
  }

  get outcomeUnknown(): boolean {
    return true;
  }
}

/** An answer from pawaPay that is not a success. `code` is pawaPay's failureCode when it sent one. */
export class PawapayError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly body: unknown;

  constructor(answer: Answer, what: string) {
    const reason = field(answer.body, "failureReason");
    const code = stringOf(field(reason, "failureCode"));
    const message = stringOf(field(reason, "failureMessage")) ?? answer.text.slice(0, 200);
    super(`${what}: HTTP ${answer.status}${code ? ` ${code}` : ""}${message ? `: ${message}` : ""}`);
    this.name = "PawapayError";
    this.status = answer.status;
    this.code = code;
    this.body = answer.body;
  }

  /**
   * True when the deposit may exist: a 5xx (pawaPay's UNKNOWN_ERROR) or an answer with no status to read. Ask
   * its status, or send it again with the same depositId (pawaPay ignores a duplicate); never under a new one.
   */
  get outcomeUnknown(): boolean {
    return this.status >= 500 || this.code === "UNKNOWN_ERROR"
      || (this.status === 200 && field(this.body, "status") === undefined);
  }
}

/** pawaPay already has a deposit with this depositId (DUPLICATE_IGNORED): it was not sent twice. Ask its status. */
export class PawapayDuplicateError extends PawapayError {
  constructor(answer: Answer, what: string) {
    super(answer, what);
    this.name = "PawapayDuplicateError";
  }
}

/** No answer came back (timeout or network error). The deposit may exist: ask its status, or send it again with the same depositId. */
export class PawapayNoAnswerError extends Error {
  readonly depositId: string;

  constructor(depositId: string, cause: unknown) {
    super(`no answer from pawaPay for ${depositId}; ask its status or send it again with the same depositId`, { cause });
    this.name = "PawapayNoAnswerError";
    this.depositId = depositId;
  }

  get outcomeUnknown(): boolean {
    return true;
  }
}
