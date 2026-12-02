import { field, type Answer } from "./http.js";

/** An answer from MTN that is not a success. `code` is MTN's own code when it sent one. */
export class MtnError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly body: unknown;

  constructor(answer: Answer, what: string) {
    const code = codeOf(answer.body);
    const message = stringOf(field(answer.body, "message")) ?? answer.text.slice(0, 200);
    super(`${what}: HTTP ${answer.status}${code ? ` ${code}` : ""}${message ? `: ${message}` : ""}`);
    this.name = "MtnError";
    this.status = answer.status;
    this.code = code;
    this.body = answer.body;
  }

  /**
   * True when the call may have reached MTN and must not be sent again under a new reference: a 5xx,
   * or no answer at all (see {@link MtnNoAnswerError}). Ask the status with the same reference instead.
   */
  get outcomeUnknown(): boolean {
    return this.status >= 500;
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
