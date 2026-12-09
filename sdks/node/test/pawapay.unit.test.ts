import { createHash, generateKeyPairSync, sign } from "node:crypto";
import { describe, expect, it } from "vitest";
import {
  congoProvider, parsePawapayCallback, parsePawapayPayoutCallback, parsePawapayRefundCallback, Pawapay,
  PawapayDuplicateError, PawapayError, PawapayNoAnswerError, pawapayNumber,
} from "../src/index.js";

interface Seen {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: string | undefined;
}

function fake(answers: Array<(s: Seen) => Response | Error>) {
  const seen: Seen[] = [];
  const fetch = (async (url: string, init: RequestInit) => {
    const s: Seen = { method: init.method ?? "GET", url, headers: init.headers as Record<string, string>,
      body: init.body as string | undefined };
    seen.push(s);
    const next = answers.shift();
    if (!next) throw new Error(`unexpected call ${s.method} ${url}`);
    const a = next(s);
    if (a instanceof Error) throw a;
    return a;
  }) as typeof globalThis.fetch;
  return { fetch, seen };
}

const json = (status: number, body?: unknown) =>
  () => new Response(body === undefined ? null : JSON.stringify(body), { status });
const client = (f: ReturnType<typeof fake>, extra: Partial<ConstructorParameters<typeof Pawapay>[0]> = {}) =>
  new Pawapay({ mode: "sandbox", apiToken: "tok", fetch: f.fetch, ...extra });
const ID = "8917c345-4791-4285-a416-62f24b6982db";

describe("modes", () => {
  it("picks pawaPay's URL for each mode", () => {
    expect(new Pawapay({ mode: "sandbox", apiToken: "t" }).baseUrl).toBe("https://api.sandbox.pawapay.io");
    expect(new Pawapay({ mode: "live", apiToken: "t" }).baseUrl).toBe("https://api.pawapay.io");
    expect(new Pawapay({ mode: "mock", apiToken: "t", baseUrl: "http://localhost:8080/" }))
      .toMatchObject({ baseUrl: "http://localhost:8080", currency: "XAF" });
  });

  it("refuses mock mode without a URL, unknown modes and no token", () => {
    expect(() => new Pawapay({ mode: "mock", apiToken: "t" })).toThrow(/baseUrl/);
    expect(() => new Pawapay({ mode: "prod" as never, apiToken: "t" })).toThrow(/unknown mode/);
    expect(() => new Pawapay({ mode: "live", apiToken: "" })).toThrow(/apiToken/);
  });
});

describe("numbers", () => {
  it("writes numbers with 242 and digits only", () => {
    expect(pawapayNumber("06 123 45 67")).toBe("242061234567");
    expect(pawapayNumber("+242 06 123 4567")).toBe("242061234567");
    expect(pawapayNumber("00242061234567")).toBe("242061234567");
    expect(pawapayNumber("260763456789")).toBe("260763456789");
    expect(() => pawapayNumber("abc")).toThrow(/no digits/);
  });

  it("guesses the Congo operator from the prefix", () => {
    expect(congoProvider("061234567")).toBe("MTN_MOMO_COG");
    expect(congoProvider("242051234567")).toBe("AIRTEL_COG");
    expect(congoProvider("242041234567")).toBe("AIRTEL_COG");
    expect(congoProvider("242221234567")).toBeUndefined();
    expect(congoProvider("260763456789")).toBeUndefined();
  });
});

describe("deposit", () => {
  it("sends the deposit with the token, the number and the guessed operator", async () => {
    const f = fake([json(200, { depositId: ID, status: "ACCEPTED", created: "2026-12-08T10:00:00Z" })]);
    const r = await client(f).deposit({ amount: 1500, phone: "061234567", depositId: ID, clientReferenceId: "o-42",
      customerMessage: "Order 42", metadata: [{ orderId: "o-42" }] });

    expect(r).toEqual({ depositId: ID, created: "2026-12-08T10:00:00Z" });
    const s = f.seen[0]!;
    expect(s.method).toBe("POST");
    expect(s.url).toBe("https://api.sandbox.pawapay.io/v2/deposits");
    expect(s.headers["Authorization"]).toBe("Bearer tok");
    expect(JSON.parse(s.body!)).toEqual({
      depositId: ID, amount: "1500", currency: "XAF",
      payer: { type: "MMO", accountDetails: { phoneNumber: "242061234567", provider: "MTN_MOMO_COG" } },
      clientReferenceId: "o-42", customerMessage: "Order 42", metadata: [{ orderId: "o-42" }],
    });
  });

  it("makes a UUID when none is given, and keeps the operator given", async () => {
    const f = fake([json(200, { status: "ACCEPTED" })]);
    const { depositId } = await client(f).deposit({ amount: "100", phone: "242061234567", provider: "AIRTEL_COG" });
    expect(depositId).toMatch(/^[0-9a-f-]{36}$/);
    expect(JSON.parse(f.seen[0]!.body!).payer.accountDetails.provider).toBe("AIRTEL_COG");
  });

  it("puts 242 in front only for a Congo provider", async () => {
    const f = fake([json(200, { status: "ACCEPTED" }), json(200, { status: "ACCEPTED" }),
      json(200, { status: "ACCEPTED" })]);
    const p = client(f);
    await p.payout({ amount: 1, phone: "076123456", provider: "ORANGE_SLE" });
    await p.deposit({ amount: 1, phone: "+232 76 123 456", provider: "ORANGE_SLE" });
    await p.deposit({ amount: 1, phone: "051234567", provider: "AIRTEL_COG" });
    expect(JSON.parse(f.seen[0]!.body!).recipient.accountDetails.phoneNumber).toBe("076123456");
    expect(JSON.parse(f.seen[1]!.body!).payer.accountDetails.phoneNumber).toBe("23276123456");
    expect(JSON.parse(f.seen[2]!.body!).payer.accountDetails.phoneNumber).toBe("242051234567");
  });

  it("refuses a number it cannot place, and a bad amount, before calling", async () => {
    const f = fake([]);
    await expect(client(f).deposit({ amount: 1, phone: "260763456789" })).rejects.toThrow(/no provider/);
    for (const amount of ["x", "1e3", "-5", "0", "0.00", "100.", "1.23456", "0x10", "01", 0.1 + 0.2, -100, 1e21, ""]) {
      await expect(client(f).deposit({ amount, phone: "061234567" })).rejects.toThrow(/amount/);
    }
    expect(f.seen).toHaveLength(0);
    const g = fake([json(200, { status: "ACCEPTED" })]);
    await client(g).deposit({ amount: 1500.5, phone: "061234567" });
    expect(JSON.parse(g.seen[0]!.body!).amount).toBe("1500.5");
  });

  it("throws REJECTED with pawaPay's code, not as an unknown outcome", async () => {
    const f = fake([json(200, { depositId: ID, status: "REJECTED",
      failureReason: { failureCode: "INVALID_PHONE_NUMBER", failureMessage: "bad number" } })]);
    const err = await client(f).deposit({ amount: 1, phone: "061234567" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PawapayError);
    expect(err).toMatchObject({ status: 200, code: "INVALID_PHONE_NUMBER", outcomeUnknown: false });
  });

  it("throws a 400 and a 401 as known failures", async () => {
    const f = fake([
      json(400, { status: "REJECTED", failureReason: { failureCode: "INVALID_PARAMETER" } }),
      json(401, { status: "REJECTED", failureReason: { failureCode: "AUTHENTICATION_ERROR" } }),
    ]);
    const p = client(f);
    await expect(p.deposit({ amount: 1, phone: "061234567" })).rejects.toMatchObject({ code: "INVALID_PARAMETER",
      outcomeUnknown: false });
    await expect(p.deposit({ amount: 1, phone: "061234567" })).rejects.toMatchObject({ status: 401,
      outcomeUnknown: false });
  });

  it("throws DUPLICATE_IGNORED as a duplicate", async () => {
    const f = fake([json(200, { depositId: ID, status: "DUPLICATE_IGNORED" })]);
    await expect(client(f).deposit({ amount: 1, phone: "061234567", depositId: ID }))
      .rejects.toBeInstanceOf(PawapayDuplicateError);
  });

  it("calls a 500, a 200 without status and a lost answer unknown outcomes", async () => {
    const f = fake([
      json(500, { depositId: ID, failureReason: { failureCode: "UNKNOWN_ERROR" } }),
      json(200, {}),
      () => new TypeError("fetch failed"),
    ]);
    const p = client(f);
    await expect(p.deposit({ amount: 1, phone: "061234567", depositId: ID }))
      .rejects.toMatchObject({ code: "UNKNOWN_ERROR", outcomeUnknown: true, id: ID, ids: [ID] });
    await expect(p.deposit({ amount: 1, phone: "061234567", depositId: ID }))
      .rejects.toMatchObject({ outcomeUnknown: true });
    const lost = await p.deposit({ amount: 1, phone: "061234567", depositId: ID }).catch((e: unknown) => e);
    expect(lost).toBeInstanceOf(PawapayNoAnswerError);
    expect(lost).toMatchObject({ id: ID, ids: [ID], outcomeUnknown: true });
  });
});

describe("getDeposit and waitForDeposit", () => {
  const found = (status: string, extra: object = {}) =>
    json(200, { status: "FOUND", data: { depositId: ID, status, amount: "1500", currency: "XAF", ...extra } });

  it("reads a found deposit, and NOT_FOUND as a status", async () => {
    const f = fake([found("FAILED", { failureReason: { failureCode: "INSUFFICIENT_BALANCE" } }),
      json(200, { status: "NOT_FOUND" })]);
    const p = client(f);
    expect(await p.getDeposit(ID)).toMatchObject({ depositId: ID, status: "FAILED",
      failureReason: { failureCode: "INSUFFICIENT_BALANCE" } });
    expect(f.seen[0]!.url).toBe(`https://api.sandbox.pawapay.io/v2/deposits/${ID}`);
    expect(await p.getDeposit(ID)).toEqual({ depositId: ID, status: "NOT_FOUND" });
  });

  it("refuses an answer it cannot read", async () => {
    const f = fake([json(200, { status: "FOUND", data: {} }), json(403, { failureReason: {
      failureCode: "AUTHORISATION_ERROR" } })]);
    const p = client(f);
    await expect(p.getDeposit(ID)).rejects.toBeInstanceOf(PawapayError);
    await expect(p.getDeposit(ID)).rejects.toMatchObject({ code: "AUTHORISATION_ERROR" });
  });

  it("keeps asking through non-final statuses, 5xx, 429 and lost answers", async () => {
    const f = fake([found("ACCEPTED"), json(500, {}), json(429, {}), () => new TypeError("fetch failed"),
      json(200, { status: "NOT_FOUND" }), found("PROCESSING"), found("COMPLETED")]);
    const d = await client(f).waitForDeposit(ID, { intervalMs: 1, timeoutMs: 5_000 });
    expect(d.status).toBe("COMPLETED");
    expect(f.seen).toHaveLength(7);
  });

  it("throws at once an error that is not a lost answer", async () => {
    const f = fake([() => new RangeError("bug in a custom fetch")]);
    await expect(client(f).waitForDeposit(ID, { intervalMs: 1, timeoutMs: 5_000 })).rejects.toThrow(/bug/);
    expect(f.seen).toHaveLength(1);
    const timeout = new Error("timed out");
    timeout.name = "TimeoutError";
    const g = fake([() => timeout, found("COMPLETED")]);
    expect((await client(g).waitForDeposit(ID, { intervalMs: 1, timeoutMs: 5_000 })).status).toBe("COMPLETED");
  });

  it("stops on a 4xx that will not change, and returns the last status when time is up", async () => {
    const f = fake([json(401, { failureReason: { failureCode: "AUTHENTICATION_ERROR" } })]);
    await expect(client(f).waitForDeposit(ID, { intervalMs: 1 })).rejects.toMatchObject({ status: 401 });
    const g = fake([found("PROCESSING")]);
    expect((await client(g).waitForDeposit(ID, { intervalMs: 10, timeoutMs: 5 })).status).toBe("PROCESSING");
  });
});

describe("other calls", () => {
  it("resends a callback", async () => {
    const f = fake([json(200, { depositId: ID, status: "ACCEPTED" }),
      json(200, { depositId: ID, status: "REJECTED", failureReason: { failureCode: "INVALID_STATE" } })]);
    const p = client(f);
    await p.resendDepositCallback(ID);
    expect(f.seen[0]).toMatchObject({ method: "POST",
      url: `https://api.sandbox.pawapay.io/v2/deposits/resend-callback/${ID}` });
    await expect(p.resendDepositCallback(ID)).rejects.toMatchObject({ code: "INVALID_STATE" });
  });

  it("predicts a provider and reads the active configuration", async () => {
    const f = fake([json(200, { country: "COG", provider: "MTN_MOMO_COG", phoneNumber: "242061234567" }),
      json(200, { countries: [{ country: "COG", providers: [{ provider: "AIRTEL_COG" }] }] })]);
    const p = client(f);
    expect(await p.predictProvider("+242 06 123 4567")).toMatchObject({ provider: "MTN_MOMO_COG" });
    expect(JSON.parse(f.seen[0]!.body!)).toEqual({ phoneNumber: "+242 06 123 4567" });
    const conf = await p.activeConf({ country: "COG", operationType: "DEPOSIT" });
    expect(conf.countries?.[0]?.providers?.[0]?.provider).toBe("AIRTEL_COG");
    expect(f.seen[1]!.url).toBe("https://api.sandbox.pawapay.io/v2/active-conf?country=COG&operationType=DEPOSIT");
  });

  it("reads a callback body", () => {
    const body = JSON.stringify({ depositId: ID, status: "COMPLETED", amount: "1500", providerTransactionId: "p1" });
    expect(parsePawapayCallback(body)).toMatchObject({ depositId: ID, status: "COMPLETED", providerTransactionId: "p1" });
    expect(() => parsePawapayCallback({ status: "COMPLETED" })).toThrow(/not a pawaPay/);
  });
});

describe("payouts and refunds", () => {
  const ID2 = "0c0b7e8e-61c5-4b55-a3d8-2c8f4d4a3b61";
  const ID3 = "5e1f4a2b-9c3d-4e6f-8a7b-1c2d3e4f5a6b";

  it("sends a payout to a Congo number, with its provider guessed", async () => {
    const f = fake([json(200, { payoutId: ID, status: "ACCEPTED", created: "2026-12-09T10:00:00Z" })]);
    const r = await client(f).payout({ payoutId: ID, amount: 1500, phone: "05 123 45 67", clientReferenceId: "w-1",
      customerMessage: "Gains semaine" });
    expect(r).toEqual({ payoutId: ID, created: "2026-12-09T10:00:00Z" });
    expect(f.seen[0]).toMatchObject({ method: "POST", url: "https://api.sandbox.pawapay.io/v2/payouts" });
    expect(JSON.parse(f.seen[0]!.body!)).toEqual({ payoutId: ID, amount: "1500", currency: "XAF",
      recipient: { type: "MMO", accountDetails: { phoneNumber: "242051234567", provider: "AIRTEL_COG" } },
      clientReferenceId: "w-1", customerMessage: "Gains semaine" });
  });

  it("throws on REJECTED, a duplicate and a lost answer, naming the payoutId", async () => {
    const f = fake([json(200, { payoutId: ID, status: "REJECTED", failureReason: { failureCode: "AMOUNT_OUT_OF_BOUNDS" } }),
      json(200, { payoutId: ID, status: "DUPLICATE_IGNORED" }), () => new TypeError("fetch failed")]);
    const p = client(f);
    await expect(p.payout({ payoutId: ID, amount: 1, phone: "061234567" }))
      .rejects.toMatchObject({ name: "PawapayError", code: "AMOUNT_OUT_OF_BOUNDS", id: ID, ids: [ID] });
    await expect(p.payout({ payoutId: ID, amount: 1, phone: "061234567" })).rejects.toBeInstanceOf(PawapayDuplicateError);
    await expect(p.payout({ payoutId: ID, amount: 1, phone: "061234567" }))
      .rejects.toMatchObject({ name: "PawapayNoAnswerError", id: ID });
    await expect(p.payout({ amount: 1, phone: "071234567" })).rejects.toThrow(/no provider/);
  });

  it("sends a bulk payout and gives each result in order", async () => {
    const f = fake([json(200, [{ payoutId: ID, status: "ACCEPTED", created: "c" },
      { payoutId: ID2, status: "REJECTED", failureReason: { failureCode: "INVALID_PHONE_NUMBER" } },
      { payoutId: ID3, failureReason: { failureCode: "UNKNOWN_ERROR" } }])]);
    const r = await client(f).payouts([{ payoutId: ID, amount: 10, phone: "061234567" },
      { payoutId: ID2, amount: "20.50", phone: "241011234567", provider: "AIRTEL_GAB", currency: "XAF" },
      { payoutId: ID3, amount: 5, phone: "061234567" }]);
    expect(r).toEqual([{ payoutId: ID, status: "ACCEPTED", created: "c", outcomeUnknown: false },
      { payoutId: ID2, status: "REJECTED", failureReason: { failureCode: "INVALID_PHONE_NUMBER" }, outcomeUnknown: false },
      { payoutId: ID3, status: "", failureReason: { failureCode: "UNKNOWN_ERROR" }, outcomeUnknown: true }]);
    expect(f.seen[0]!.url).toBe("https://api.sandbox.pawapay.io/v2/payouts/bulk");
    const sent = JSON.parse(f.seen[0]!.body!) as Array<Record<string, unknown>>;
    expect(sent.map((b) => b["payoutId"])).toEqual([ID, ID2, ID3]);
    expect(sent[1]).toMatchObject({ amount: "20.5", recipient: { accountDetails: { provider: "AIRTEL_GAB" } } });
  });

  it("throws on a bulk call that fails whole, and lists every id when the answer is lost", async () => {
    const f = fake([json(500, { failureReason: { failureCode: "UNKNOWN_ERROR" } }), () => new TypeError("fetch failed")]);
    const p = client(f);
    await expect(p.payouts([{ payoutId: ID, amount: 1, phone: "061234567" }, { payoutId: ID2, amount: 1,
      phone: "061234567" }])).rejects.toMatchObject({ name: "PawapayError", outcomeUnknown: true, id: ID, ids: [ID, ID2] });
    await expect(p.payouts([{ payoutId: ID, amount: 1, phone: "061234567" }, { payoutId: ID2, amount: 1,
      phone: "061234567" }])).rejects.toMatchObject({ name: "PawapayNoAnswerError", ids: [ID, ID2] });
  });

  it("refuses an empty bulk payout without calling pawaPay", async () => {
    const f = fake([]);
    await expect(client(f).payouts([])).rejects.toThrow(/at least one payout/);
    expect(f.seen).toHaveLength(0);
  });

  it("reads a payout and waits through ENQUEUED", async () => {
    const found = (status: string) => json(200, { status: "FOUND", data: { payoutId: ID, status } });
    const f = fake([json(200, { status: "NOT_FOUND" }), found("ENQUEUED"), found("PROCESSING"), found("COMPLETED")]);
    const p = client(f);
    expect(await p.getPayout(ID)).toEqual({ payoutId: ID, status: "NOT_FOUND" });
    expect(f.seen[0]!.url).toBe(`https://api.sandbox.pawapay.io/v2/payouts/${ID}`);
    expect((await p.waitForPayout(ID, { intervalMs: 1, timeoutMs: 5_000 })).status).toBe("COMPLETED");
  });

  it("refunds a deposit and reads the refund", async () => {
    const f = fake([json(200, { refundId: ID2, status: "ACCEPTED" }),
      json(200, { status: "FOUND", data: { refundId: ID2, status: "FAILED", failureReason: {
        failureCode: "DEPOSIT_NOT_COMPLETED" } } }),
      json(200, { status: "FOUND", data: { refundId: ID2, status: "COMPLETED" } })]);
    const p = client(f);
    expect(await p.refund({ refundId: ID2, depositId: ID, amount: "500.00", clientReferenceId: "r-1" }))
      .toEqual({ refundId: ID2 });
    expect(JSON.parse(f.seen[0]!.body!)).toEqual({ refundId: ID2, depositId: ID, amount: "500", currency: "XAF",
      clientReferenceId: "r-1" });
    expect(f.seen[0]!.url).toBe("https://api.sandbox.pawapay.io/v2/refunds");
    expect(await p.getRefund(ID2)).toMatchObject({ refundId: ID2, status: "FAILED" });
    expect((await p.waitForRefund(ID2, { intervalMs: 1 })).status).toBe("COMPLETED");
  });

  it("resends callbacks and fails enqueued payouts and refunds", async () => {
    const ok = json(200, { status: "ACCEPTED" });
    const f = fake([ok, ok, ok, ok, json(200, { status: "REJECTED", failureReason: { failureCode: "INVALID_STATE" } })]);
    const p = client(f);
    await p.resendPayoutCallback(ID);
    await p.failEnqueuedPayout(ID);
    await p.resendRefundCallback(ID2);
    await p.failEnqueuedRefund(ID2);
    await expect(p.failEnqueuedPayout(ID)).rejects.toMatchObject({ code: "INVALID_STATE" });
    expect(f.seen.map((s) => s.url.replace("https://api.sandbox.pawapay.io", ""))).toEqual([
      `/v2/payouts/resend-callback/${ID}`, `/v2/payouts/fail-enqueued/${ID}`,
      `/v2/refunds/resend-callback/${ID2}`, `/v2/refunds/fail-enqueued/${ID2}`, `/v2/payouts/fail-enqueued/${ID}`]);
  });

  it("reads the wallet balances", async () => {
    const list = [{ country: "COG", balance: "1000.00", currency: "XAF", provider: "" }];
    const f = fake([json(200, { balances: list }), json(200, {})]);
    const p = client(f);
    expect(await p.walletBalances({ country: "COG" })).toEqual(list);
    expect(f.seen[0]!.url).toBe("https://api.sandbox.pawapay.io/v2/wallet-balances?country=COG");
    await expect(p.walletBalances()).rejects.toBeInstanceOf(PawapayError);
  });

  it("reads payout and refund callbacks, and tells them apart", () => {
    const payout = { payoutId: ID, status: "COMPLETED", amount: "10.00" };
    const refund = { refundId: ID2, status: "FAILED", depositId: ID };
    expect(parsePawapayPayoutCallback(JSON.stringify(payout))).toMatchObject(payout);
    expect(parsePawapayRefundCallback(refund)).toMatchObject(refund);
    expect(() => parsePawapayPayoutCallback(refund)).toThrow(/not a pawaPay payout/);
    expect(() => parsePawapayRefundCallback(payout)).toThrow(/not a pawaPay refund/);
    expect(() => parsePawapayCallback(payout)).toThrow(/not a pawaPay deposit/);
    expect(() => parsePawapayCallback(refund)).toThrow(/not a pawaPay deposit/);
  });
});

describe("verifyCallback", () => {
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const pem = publicKey.export({ type: "spki", format: "pem" }).toString();
  const keyId = "HTTP_EC_P256_KEY:1";
  const callbackUrl = "https://shop.example/pawapay/callback";
  const body = JSON.stringify({ depositId: ID, status: "COMPLETED" });

  function signed(opts: { encoding?: "der" | "ieee-p1363"; body?: string; expires?: number | null;
    components?: string[] } = {}) {
    const date = "2026-12-08T10:00:00.000000000Z";
    const digest = `sha-512=:${createHash("sha512").update(body).digest("base64")}:`;
    const headers: Record<string, string> = {
      "Content-Type": "application/json", "Content-Digest": digest, "Signature-Date": date,
    };
    const components = opts.components ?? ["@method", "@authority", "@path", "signature-date", "content-digest",
      "content-type"];
    const expires = opts.expires === undefined ? Math.floor(Date.now() / 1000) + 60 : opts.expires;
    const params = `(${components.map((c) => `"${c}"`).join(" ")});alg="ecdsa-p256-sha256";keyid="${keyId}";`
      + (expires === null ? `created=${Math.floor(Date.now() / 1000)}` : `created=${expires - 60};expires=${expires}`);
    const url = new URL(callbackUrl);
    const values: Record<string, string> = { "@method": "POST", "@authority": url.host, "@path": url.pathname,
      "signature-date": date, "content-digest": digest, "content-type": "application/json" };
    const base = [...components.map((c) => `"${c}": ${values[c]}`), `"@signature-params": ${params}`].join("\n");
    const sig = sign("sha256", Buffer.from(base), { key: privateKey, dsaEncoding: opts.encoding ?? "der" });
    headers["Signature-Input"] = `sig-pp=${params}`;
    headers["Signature"] = `sig-pp=:${sig.toString("base64")}:`;
    return { method: "POST", headers, rawBody: opts.body ?? body };
  }

  const withKeys = () => fake([json(200, [{ id: keyId, key: pem }])]);

  it("accepts pawaPay's DER signature and a raw one, fetching the key once", async () => {
    const f = withKeys();
    const p = client(f, { callbackUrl });
    expect(await p.verifyCallback(signed())).toBe(true);
    expect(await p.verifyCallback(signed({ encoding: "ieee-p1363" }))).toBe(true);
    expect(await p.verifyCallback({ ...signed(), headers: new Headers(signed().headers) })).toBe(true);
    expect(f.seen).toHaveLength(1);
    expect(f.seen[0]!.url).toBe("https://api.sandbox.pawapay.io/v2/public-key/http");
  });

  it("returns null for an unsigned callback, false for a changed body, an old one or one not covering the digest", async () => {
    const p = client(withKeys(), { callbackUrl });
    expect(await p.verifyCallback({ headers: { "content-type": "application/json" }, rawBody: body })).toBeNull();
    expect(await p.verifyCallback(signed({ body: body.replace("COMPLETED", "FAILED") }))).toBe(false);
    expect(await p.verifyCallback(signed({ expires: Math.floor(Date.now() / 1000) - 60 }))).toBe(false);
    expect(await p.verifyCallback(signed({ expires: null }))).toBe(false);
    expect(await p.verifyCallback(signed({ components: ["@method", "@path"] }))).toBe(false);
    const other = signed();
    const bytes = Buffer.from(/:(.+):$/.exec(other.headers["Signature"]!)![1]!, "base64");
    bytes.writeUInt8(bytes.readUInt8(bytes.length - 1) ^ 1, bytes.length - 1);
    other.headers["Signature"] = `sig-pp=:${bytes.toString("base64")}:`;
    expect(await p.verifyCallback(other)).toBe(false);
  });

  it("checks the path of the callback URL it was given, the client's or the callback's own", async () => {
    const p = client(withKeys(), { callbackUrl: "https://shop.example/other" });
    expect(await p.verifyCallback(signed())).toBe(false);
    expect(await p.verifyCallback({ ...signed(), callbackUrl })).toBe(true);
  });

  it("fetches the keys at most once a minute, failed or not, and once for callbacks at the same time", async () => {
    const f = fake([json(503, {})]);
    const p = client(f, { callbackUrl });
    expect(await p.verifyCallback(signed())).toBe(false);
    expect(await p.verifyCallback(signed())).toBe(false);
    expect(f.seen).toHaveLength(1);
    const g = fake([json(200, [{ id: keyId, key: pem }])]);
    const q = client(g, { callbackUrl });
    expect(await Promise.all([q.verifyCallback(signed()), q.verifyCallback(signed())])).toEqual([true, true]);
    expect(g.seen).toHaveLength(1);
  });

  it("returns false for an unknown key id, and needs the callback URL", async () => {
    const p = client(fake([json(200, [{ id: "OTHER", key: pem }])]), { callbackUrl });
    expect(await p.verifyCallback(signed())).toBe(false);
    await expect(client(fake([])).verifyCallback(signed())).rejects.toThrow(/callbackUrl/);
  });
});
