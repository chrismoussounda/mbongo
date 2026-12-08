import { describe, expect, it } from "vitest";
import { Mtn, MtnDuplicateError, MtnError, MtnNoAnswerError, parseMtnCallback } from "../src/index.js";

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
const token = json(200, { access_token: "t1", token_type: "access_token", expires_in: 3600 });
const keys = { subscriptionKey: "sub", apiUser: "user", apiKey: "key" };

describe("modes", () => {
  it("picks MTN's URL, environment and currency for each mode", () => {
    expect(new Mtn({ mode: "sandbox" })).toMatchObject({
      baseUrl: "https://sandbox.momodeveloper.mtn.com", targetEnvironment: "sandbox", currency: "EUR" });
    expect(new Mtn({ mode: "live" })).toMatchObject({
      baseUrl: "https://momoapi.momo.africa", targetEnvironment: "mtncongo", currency: "XAF" });
    expect(new Mtn({ mode: "mock", baseUrl: "http://localhost:8080/" })).toMatchObject({
      baseUrl: "http://localhost:8080", targetEnvironment: "mtncongo", currency: "XAF" });
    expect(new Mtn({ mode: "mock", baseUrl: "http://m", targetEnvironment: "sandbox" }).currency).toBe("EUR");
  });

  it("refuses mock mode without a URL, and unknown modes", () => {
    expect(() => new Mtn({ mode: "mock" })).toThrow(/baseUrl/);
    expect(() => new Mtn({ mode: "prod" as never })).toThrow(/unknown mode/);
  });

  it("says which product has no keys", () => {
    expect(() => new Mtn({ mode: "sandbox" }).collection).toThrow(/collection/);
    expect(() => new Mtn({ mode: "sandbox", collection: keys }).disbursement).toThrow(/disbursement/);
  });
});

describe("requestToPay", () => {
  it("asks a token, then sends the payment with MTN's headers and body", async () => {
    const f = fake([token, json(202)]);
    const mtn = new Mtn({ mode: "live", collection: keys, callbackUrl: "https://acme.example/cb", fetch: f.fetch });
    const { referenceId } = await mtn.collection.requestToPay({ amount: 1500, phone: "242061234567", externalId: "o1" });

    expect(referenceId).toMatch(/^[0-9a-f-]{36}$/);
    const [t, p] = f.seen;
    expect(t).toMatchObject({ method: "POST", url: "https://momoapi.momo.africa/collection/token/", body: "" });
    expect(t!.headers.Authorization).toBe(`Basic ${Buffer.from("user:key").toString("base64")}`);
    expect(t!.headers["Ocp-Apim-Subscription-Key"]).toBe("sub");
    expect(p!.url).toBe("https://momoapi.momo.africa/collection/v1_0/requesttopay");
    expect(p!.headers).toMatchObject({ Authorization: "Bearer t1", "X-Reference-Id": referenceId,
      "X-Target-Environment": "mtncongo", "X-Callback-Url": "https://acme.example/cb", "Ocp-Apim-Subscription-Key": "sub" });
    expect(JSON.parse(p!.body!)).toEqual({ amount: "1500", currency: "XAF", externalId: "o1",
      payer: { partyIdType: "MSISDN", partyId: "242061234567" }, payerMessage: "", payeeNote: "" });
  });

  it("keeps the token for later calls", async () => {
    const f = fake([token, json(202), json(202)]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" });
    await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "b" });
    expect(f.seen.filter((s) => s.url.endsWith("/token/"))).toHaveLength(1);
  });

  it("asks one new token when MTN says the token is no longer good", async () => {
    const f = fake([token, json(401, { code: "INVALID_TOKEN" }), json(200, { access_token: "t2", expires_in: 3600 }), json(202)]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a", referenceId: "r1" });
    expect(f.seen[3]!.headers.Authorization).toBe("Bearer t2");
    expect(f.seen[3]!.headers["X-Reference-Id"]).toBe("r1");
  });

  it("does not ask a new token for a wrong subscription key", async () => {
    const f = fake([token, json(401, { statusCode: 401, message: "Access denied" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    await expect(mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" })).rejects.toBeInstanceOf(MtnError);
    expect(f.seen).toHaveLength(2);
  });

  it("reports a reused reference as a duplicate, not a failure to retry", async () => {
    const f = fake([token, json(409, { code: "RESOURCE_ALREADY_EXIST", message: "Duplicated reference id" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    const err = await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" }).catch((e) => e);
    expect(err).toBeInstanceOf(MtnDuplicateError);
    expect(err).toMatchObject({ status: 409, code: "RESOURCE_ALREADY_EXIST", outcomeUnknown: false });
  });

  it("hands back the reference when no answer came, so the app asks its status", async () => {
    const f = fake([token, () => new TypeError("fetch failed")]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    const err = await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a", referenceId: "r9" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(MtnNoAnswerError);
    expect(err).toMatchObject({ referenceId: "r9", outcomeUnknown: true });
  });

  it("marks a 5xx as an unknown outcome", async () => {
    const f = fake([token, json(500, { code: "INTERNAL_PROCESSING_ERROR", message: "x" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    const err = await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" }).catch((e) => e);
    expect(err).toMatchObject({ status: 500, code: "INTERNAL_PROCESSING_ERROR", outcomeUnknown: true });
  });

  it("reports a refused token with MTN's error", async () => {
    const f = fake([json(500, { error: "login_failed" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    const err = await mtn.collection.getStatus("r").catch((e) => e);
    expect(err).toBeInstanceOf(MtnError);
    expect(err).toMatchObject({ status: 500, code: "login_failed" });
  });

  it("keeps a failed token call apart from a lost payment: nothing was sent", async () => {
    const f = fake([json(500, { error: "login_failed" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    const refused = await mtn.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" }).catch((e) => e);
    expect(refused).toBeInstanceOf(MtnError);
    expect(refused).toMatchObject({ status: 500, outcomeUnknown: false });

    const g = fake([() => new TypeError("fetch failed")]);
    const lost = new Mtn({ mode: "sandbox", collection: keys, fetch: g.fetch });
    const err = await lost.collection.requestToPay({ amount: 1, phone: "1", externalId: "a" }).catch((e) => e);
    expect(err).toBeInstanceOf(TypeError);
    expect(err).not.toBeInstanceOf(MtnNoAnswerError);
  });
});

describe("status", () => {
  it("adds the reference to MTN's status body", async () => {
    const f = fake([token, json(200, { amount: "100", currency: "XAF", status: "FAILED", reason: "APPROVAL_REJECTED" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    expect(await mtn.collection.getStatus("r1")).toEqual({ referenceId: "r1", amount: "100", currency: "XAF",
      status: "FAILED", reason: "APPROVAL_REJECTED" });
    expect(f.seen[1]!.url).toMatch(/\/collection\/v1_0\/requesttopay\/r1$/);
  });

  it("refuses a 200 without a known status", async () => {
    const f = fake([token, json(200, { amount: "1", currency: "XAF" }), json(200, { status: "DONE" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    await expect(mtn.collection.getStatus("r")).rejects.toThrow(/no known status/);
    await expect(mtn.collection.getStatus("r")).rejects.toMatchObject({ status: 200, outcomeUnknown: false });
  });

  it("waits while pending, and stops at the deadline", async () => {
    const pending = json(200, { status: "PENDING", amount: "1", currency: "XAF" });
    const f = fake([token, pending, json(200, { status: "SUCCESSFUL", amount: "1", currency: "XAF" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    expect((await mtn.collection.waitFor("r", { intervalMs: 1 })).status).toBe("SUCCESSFUL");

    const g = fake([token, pending]);
    const late = new Mtn({ mode: "sandbox", collection: keys, fetch: g.fetch });
    expect((await late.collection.waitFor("r", { intervalMs: 50, timeoutMs: 10 })).status).toBe("PENDING");
  });

  it("keeps waiting through 5xx, 408, 429, lost and unreadable answers, but not a 4xx or a bug", async () => {
    const f = fake([token, json(500, { code: "INTERNAL_PROCESSING_ERROR" }), json(408), json(429),
      () => new TypeError("fetch failed"), () => new Response("<html>", { status: 200 }),
      json(200, { status: "SUCCESSFUL", amount: "1", currency: "XAF" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    expect((await mtn.collection.waitFor("r", { intervalMs: 1 })).status).toBe("SUCCESSFUL");

    const g = fake([token, json(404, { code: "RESOURCE_NOT_FOUND" })]);
    const missing = new Mtn({ mode: "sandbox", collection: keys, fetch: g.fetch });
    await expect(missing.collection.waitFor("r", { intervalMs: 1 })).rejects.toMatchObject({ status: 404 });

    const b = fake([token, () => new Error("proxy auth required")]);
    const broken = new Mtn({ mode: "sandbox", collection: keys, fetch: b.fetch });
    await expect(broken.collection.waitFor("r", { intervalMs: 1 })).rejects.toThrow("proxy auth required");

    const pending = json(200, { status: "PENDING", amount: "1", currency: "XAF" });
    const h = fake([token, pending, json(503)]);
    const late = new Mtn({ mode: "sandbox", collection: keys, fetch: h.fetch });
    expect((await late.collection.waitFor("r", { intervalMs: 30, timeoutMs: 40 })).status).toBe("PENDING");

    const k = fake([token, json(503)]);
    const down = new Mtn({ mode: "sandbox", collection: keys, fetch: k.fetch });
    await expect(down.collection.waitFor("r", { intervalMs: 50, timeoutMs: 10 })).rejects.toMatchObject({ status: 503 });
  });

  it("keeps waiting on CREATED, which MTN's sandbox answers for a request not yet pending", async () => {
    const created = json(200, { status: "CREATED", amount: "1", currency: "EUR" });
    const f = fake([token, created, created, json(200, { status: "FAILED", reason: "EXPIRED", amount: "1", currency: "EUR" })]);
    const mtn = new Mtn({ mode: "sandbox", collection: keys, fetch: f.fetch });
    expect(await mtn.collection.waitFor("r", { intervalMs: 1 })).toMatchObject({ status: "FAILED", reason: "EXPIRED" });
  });
});

describe("payouts", () => {
  it("sends transfers and deposits to the payee, refunds by reference", async () => {
    const f = fake([token, json(202), json(202), json(202)]);
    const mtn = new Mtn({ mode: "live", disbursement: keys, fetch: f.fetch });
    await mtn.disbursement.transfer({ amount: 5, phone: "242061234567", externalId: "p1" });
    await mtn.disbursement.deposit({ amount: 5, phone: "242061234567", externalId: "p2" });
    await mtn.disbursement.refund({ amount: 5, referenceIdToRefund: "r0", externalId: "p3" });
    expect(f.seen[0]!.url).toMatch(/\/disbursement\/token\/$/);
    expect(f.seen.slice(1).map((s) => s.url.split("/v1_0/")[1])).toEqual(["transfer", "deposit", "refund"]);
    expect(JSON.parse(f.seen[1]!.body!).payee).toEqual({ partyIdType: "MSISDN", partyId: "242061234567" });
    const refund = JSON.parse(f.seen[3]!.body!);
    expect(refund.referenceIdToRefund).toBe("r0");
    expect(refund.payee).toBeUndefined();
  });
});

describe("account holders", () => {
  it("asks with either product's keys, a number by default or another account type", async () => {
    const f = fake([token, json(200, { result: true }), token, json(200, { result: false })]);
    const mtn = new Mtn({ mode: "live", collection: keys, disbursement: keys, fetch: f.fetch });
    expect(await mtn.collection.isActive("242061234567")).toBe(true);
    expect(await mtn.disbursement.isActive("a@b.cg", "email")).toBe(false);
    expect(f.seen[1]!.url).toBe("https://momoapi.momo.africa/collection/v1_0/accountholder/msisdn/242061234567/active");
    expect(f.seen[3]!.url).toBe("https://momoapi.momo.africa/disbursement/v1_0/accountholder/email/a%40b.cg/active");
  });

  it("throws MTN's error when the check is refused", async () => {
    const f = fake([token, json(500, { code: "NOT_ALLOWED_TARGET_ENVIRONMENT", message: "no" })]);
    const mtn = new Mtn({ mode: "sandbox", disbursement: keys, fetch: f.fetch });
    await expect(mtn.disbursement.isActive("46733123450"))
      .rejects.toMatchObject({ status: 500, code: "NOT_ALLOWED_TARGET_ENVIRONMENT" });
  });
});

describe("sandbox API users", () => {
  it("makes an API user, its key, and reads it, with the subscription key only", async () => {
    const f = fake([json(201), json(201, { apiKey: "k1" }),
      json(200, { providerCallbackHost: "example.com", targetEnvironment: "sandbox" })]);
    const mtn = new Mtn({ mode: "sandbox", fetch: f.fetch });
    const base = "https://sandbox.momodeveloper.mtn.com/v1_0/apiuser";
    const { apiUser } = await mtn.createApiUser({ subscriptionKey: "sub", providerCallbackHost: "example.com" });
    expect(apiUser).toMatch(/^[0-9a-f-]{36}$/);
    expect(await mtn.createApiKey("sub", apiUser)).toEqual({ apiKey: "k1" });
    expect(await mtn.getApiUser("sub", apiUser))
      .toEqual({ providerCallbackHost: "example.com", targetEnvironment: "sandbox" });
    expect(f.seen[0]).toMatchObject({ method: "POST", url: base });
    expect(f.seen[0]!.headers).toMatchObject({ "Ocp-Apim-Subscription-Key": "sub", "X-Reference-Id": apiUser });
    expect(f.seen[0]!.headers.Authorization).toBeUndefined();
    expect(JSON.parse(f.seen[0]!.body!)).toEqual({ providerCallbackHost: "example.com" });
    expect(f.seen[1]).toMatchObject({ method: "POST", url: `${base}/${apiUser}/apikey` });
    expect(f.seen[1]!.headers).toMatchObject({ "Ocp-Apim-Subscription-Key": "sub" });
    expect(f.seen[2]).toMatchObject({ method: "GET", url: `${base}/${apiUser}` });
  });

  it("reports a reused reference as a duplicate, and other refusals as MtnError", async () => {
    const f = fake([json(409, { code: "RESOURCE_ALREADY_EXIST", message: "dup" }),
      json(404, { code: "RESOURCE_NOT_FOUND" })]);
    const mtn = new Mtn({ mode: "sandbox", fetch: f.fetch });
    await expect(mtn.createApiUser({ subscriptionKey: "s", providerCallbackHost: "h", referenceId: "u1" }))
      .rejects.toBeInstanceOf(MtnDuplicateError);
    await expect(mtn.createApiKey("s", "u1")).rejects.toMatchObject({ status: 404, code: "RESOURCE_NOT_FOUND" });
  });

  it("hands back the API user when the answer is lost, so it can be asked", async () => {
    const f = fake([() => new TypeError("fetch failed")]);
    const err = await new Mtn({ mode: "sandbox", fetch: f.fetch })
      .createApiUser({ subscriptionKey: "s", providerCallbackHost: "h" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(MtnNoAnswerError);
    expect((err as MtnNoAnswerError).referenceId).toBe(f.seen[0]!.headers["X-Reference-Id"]);
  });
});

describe("parseMtnCallback", () => {
  it("reads a callback body and refuses anything else", () => {
    expect(parseMtnCallback('{"status":"SUCCESSFUL","amount":"1","currency":"XAF"}', "r1"))
      .toMatchObject({ referenceId: "r1", status: "SUCCESSFUL" });
    expect(() => parseMtnCallback({ hello: 1 })).toThrow(/not an MTN callback/);
  });
});
