export type Fetch = typeof globalThis.fetch;

export type Mode = "mock" | "sandbox" | "live";

export interface Answer {
  status: number;
  body: unknown;
  text: string;
}

export async function send(
  fetcher: Fetch,
  url: string,
  init: { method: string; headers?: Record<string, string>; body?: unknown },
  timeoutMs: number,
): Promise<Answer> {
  const headers: Record<string, string> = { Accept: "application/json", ...init.headers };
  let body: string | undefined;
  if (init.body !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(init.body);
  } else if (init.method === "POST") {
    // MTN answers 411 Length Required to a POST without a body.
    body = "";
  }
  const res = await fetcher(url, { method: init.method, headers, body, signal: AbortSignal.timeout(timeoutMs) });
  const text = await res.text();
  let parsed: unknown = undefined;
  if (text.trim() !== "") {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = undefined;
    }
  }
  return { status: res.status, body: parsed, text };
}

export function trimSlash(url: string): string {
  return url.replace(/\/+$/, "");
}

export function field(body: unknown, key: string): unknown {
  return body !== null && typeof body === "object" ? (body as Record<string, unknown>)[key] : undefined;
}

/** fetch failed (network) or the call timed out: the answer was lost, not refused. */
export function lostAnswer(err: unknown): boolean {
  const name = err instanceof Error ? err.name : "";
  return err instanceof TypeError || name === "TimeoutError" || name === "AbortError";
}
