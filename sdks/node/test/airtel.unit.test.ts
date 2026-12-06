import { createHmac, generateKeyPairSync, privateDecrypt, constants } from "node:crypto";
import { describe, expect, it, vi } from "vitest";
import {
  Airtel, AirtelDuplicateError, AirtelError, AirtelNoAnswerError, airtelNumber, parseAirtelCallback,
} from "../src/index.js";
import { rawTransaction } from "../src/airtel.js";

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
const env = (data: unknown, code: string, success = true, message = "SUCCESS") =>
  json(200, { data, status: { code: "200", message, result_code: "ESB000010", response_code: code, success } });
const token = json(200, { access_token: "t1", expires_in: "180", token_type: "bearer" });
const creds = { clientId: "id", clientSecret: "secret" };
const airtel = (fetch: typeof globalThis.fetch, extra: object = {}) =>
  new Airtel({ mode: "mock", baseUrl: "http://m", ...creds, fetch, ...extra });

describe("modes and numbers", () => {
  it("picks Airtel's URL for each mode, CG and XAF by default", () => {
    expect(new Airtel({ mode: "sandbox", ...creds })).toMatchObject({
      baseUrl: "https://openapiuat.airtel.cg", country: "CG", currency: "XAF" });
    expect(new Airtel({ mode: "live", ...creds }).baseUrl).toBe("https://openapi.airtel.cg");
    expect(new Airtel({ mode: "mock", baseUrl: "http://localhost:8080/", ...creds }).baseUrl).toBe("http://localhost:8080");
  });

  it("refuses mock mode without a URL, and unknown modes", () => {
    expect(() => new Airtel({ mode: "mock", ...creds })).toThrow(/baseUrl/);
    expect(() => new Airtel({ mode: "prod" as never, ...creds })).toThrow(/unknown mode/);
  });

  it("sends national numbers, without 242", () => {
    expect(airtelNumber("+242 05 123 4567")).toBe("051234567");
    expect(airtelNumber("242051234567")).toBe("051234567");
    expect(airtelNumber("051234567")).toBe("051234567");
  });
});

describe("collection", () => {
  it("asks a token, then sends the prompt with Airtel's headers and body", async () => {
    const { fetch, seen } = fake([token, env({ transaction: { id: "o1", status: "SUCCESS" } }, "DP00800001006")]);
    const r = await airtel(fetch).collect({ amount: "1500", phone: "242051234567", reference: "order 1", id: "o1" });
    expect(r).toEqual({ id: "o1" });
    expect(seen[0]).toMatchObject({ method: "POST", url: "http://m/auth/oauth2/token" });
    expect(JSON.parse(seen[0]!.body!)).toEqual({ client_id: "id", client_secret: "secret", grant_type: "client_credentials" });
    expect(seen[1]).toMatchObject({ method: "POST", url: "http://m/merchant/v1/payments/" });
    expect(seen[1]!.headers).toMatchObject({ Authorization: "Bearer t1", "X-Country": "CG", "X-Currency": "XAF" });
    expect(JSON.parse(seen[1]!.body!)).toEqual({
      reference: "order 1",
      subscriber: { country: "CG", currency: "XAF", msisdn: "051234567" },
      transaction: { amount: 1500, country: "CG", currency: "XAF", id: "o1" },
    });
  });

  it("refuses an amount that is not a number before calling", async () => {
    const { fetch, seen } = fake([]);
    await expect(airtel(fetch).collect({ amount: "12a", phone: "0", reference: "r" })).rejects.toThrow(/amount/);
    await expect(airtel(fetch).collect({ amount: " ", phone: "0", reference: "r" })).rejects.toThrow(/amount/);
    expect(seen).toHaveLength(0);
  });

  it("makes a UUID when no id is given, and keeps the token for the next call", async () => {
    const accepted = env({ transaction: { status: "SUCCESS" } }, "DP00800001006");
    const { fetch, seen } = fake([token, accepted, accepted]);
    const a = airtel(fetch);
    const { id } = await a.collect({ amount: 1, phone: "051234567", reference: "r" });
    await a.collect({ amount: 1, phone: "051234567", reference: "r" });
    expect(id).toMatch(/^[0-9a-f-]{36}$/);
    expect(seen.filter((s) => s.url.endsWith("/token"))).toHaveLength(1);
  });

  it("keeps a token three minutes when its life is not a positive number", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      for (const expires of ["Infinity", "-Infinity", "-5", "0", "NaN", "soon", null]) {
        const balance = env({ balance: "1", currency: "XAF" }, "DP02100000001");
        const { fetch, seen } = fake([json(200, { access_token: "t1", expires_in: expires }), balance, balance,
          token, balance]);
        const a = airtel(fetch);
        await a.getBalance();
        await a.getBalance();
        vi.setSystemTime(Date.now() + 121_000);
        await a.getBalance();
        expect(seen.filter((s) => s.url.endsWith("/token"))).toHaveLength(2);
      }
    } finally {
      vi.useRealTimers();
    }
  });

  it("asks a new token once when Airtel says the token is no longer good", async () => {
    const { fetch, seen } = fake([token, json(401, { error: "invalid_token" }), token,
      env({ transaction: { status: "SUCCESS" } }, "DP00800001006")]);
    await airtel(fetch).collect({ amount: 1, phone: "051234567", reference: "r" });
    expect(seen.map((s) => s.url.replace("http://m", ""))).toEqual(
      ["/auth/oauth2/token", "/merchant/v1/payments/", "/auth/oauth2/token", "/merchant/v1/payments/"]);
  });

  it("throws Airtel's code on a refusal sent as HTTP 200", async () => {
    const { fetch } = fake([token, env({}, "DP00800001010", false, "Invalid mobile number")]);
    const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelError);
    expect(err).toMatchObject({ status: 200, code: "DP00800001010", outcomeUnknown: false });
  });

  it("says the outcome is unknown on a 5xx, an ambiguous code or no answer", async () => {
    let { fetch } = fake([token, json(502, {})]);
    expect(await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: AirtelError) => e.outcomeUnknown))
      .toBe(true);
    ({ fetch } = fake([token, env({}, "DP00800001000", false)]));
    expect(await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: AirtelError) => e.outcomeUnknown))
      .toBe(true);
    ({ fetch } = fake([token, () => new TypeError("fetch failed")]));
    const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r", id: "x" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelNoAnswerError);
    expect(err).toMatchObject({ id: "x", outcomeUnknown: true });
  });
});

describe("status", () => {
  it("reads the enquiry, even when the envelope says success false", async () => {
    const { fetch, seen } = fake([token, env({ transaction: { id: "o1", status: "TS", airtel_money_id: "MP1",
      message: "success" } }, "DP00800001001", false)]);
    expect(await airtel(fetch).getPayment("o 1")).toEqual(
      { id: "o1", status: "TS", airtelMoneyId: "MP1", message: "success", code: "DP00800001001" });
    expect(seen[1]).toMatchObject({ method: "GET", url: "http://m/standard/v1/payments/o%201" });
  });

  it("reads numeric ids as text", async () => {
    const { fetch } = fake([token, env({ transaction: { id: 42, status: "TS", airtel_money_id: 7001 } }, "DP00800001001"),
      env({ id: 43, status: "SUCCESS" }, "DP01000001001")]);
    const a = airtel(fetch);
    expect(await a.getPayment("42")).toMatchObject({ id: "42", airtelMoneyId: "7001" });
    expect(await a.cashOut({ amount: 1, phone: "0", reference: "r", id: "43" })).toMatchObject({ id: "43" });
  });

  it("keeps its own id when Airtel's is a number too big to read exactly", async () => {
    const { fetch } = fake([token, env({ transaction: { id: 2 ** 60, status: "TS" } }, "DP00800001001")]);
    expect((await airtel(fetch).getPayment("o1")).id).toBe("o1");
  });

  it("throws on an unknown id", async () => {
    const { fetch } = fake([token, env({}, "DP00800001025", false, "Transaction Not Found")]);
    await expect(airtel(fetch).getPayment("nope")).rejects.toMatchObject({ code: "DP00800001025" });
  });

  it("waits through TIP, TA and a lost answer, until a final status", async () => {
    const st = (s: string) => env({ transaction: { id: "o1", status: s } }, "DP00800001006");
    const { fetch } = fake([token, st("TIP"), json(503, {}), () => new TypeError("fetch failed"), st("TA"), st("TF")]);
    const s = await airtel(fetch).waitForPayment("o1", { intervalMs: 1, timeoutMs: 5_000 });
    expect(s.status).toBe("TF");
  });

  it("gives back the last status when the time is up, and stops on a real refusal", async () => {
    const st = env({ transaction: { id: "o1", status: "TIP" } }, "DP00800001006");
    let { fetch } = fake([token, st]);
    expect((await airtel(fetch).waitForPayment("o1", { intervalMs: 50, timeoutMs: 10 })).status).toBe("TIP");
    ({ fetch } = fake([token, json(400, { status: { response_code: "ROUTER003", success: false } })]));
    await expect(airtel(fetch).waitForPayment("o1", { intervalMs: 1, timeoutMs: 5_000 }))
      .rejects.toMatchObject({ status: 400, code: "ROUTER003" });
  });
});

describe("refund, balance", () => {
  it("refunds by airtel_money_id", async () => {
    const { fetch, seen } = fake([token, env({ transaction: { airtel_money_id: "MP2", status: "SUCCESS" } }, "DP00800001001")]);
    expect(await airtel(fetch).refund("MP1")).toMatchObject({ id: "MP2", airtelMoneyId: "MP2", status: "TS" });
    expect(JSON.parse(seen[1]!.body!)).toEqual({ transaction: { airtel_money_id: "MP1" } });
  });

  it("reads the balance with Airtel's thousands commas", async () => {
    const { fetch } = fake([token, env({ balance: "37,600.00", currency: "XAF", account_status: "Active" }, "DP02100000001")]);
    expect(await airtel(fetch).getBalance()).toEqual(
      { balance: "37,600.00", amount: 37600, currency: "XAF", accountStatus: "Active" });
  });

  it("refuses a balance that is not a finite number", async () => {
    for (const balance of ["NaN", "Infinity", "-Infinity", "lots", " "]) {
      const { fetch } = fake([token, env({ balance, currency: "XAF" }, "DP02100000001")]);
      await expect(airtel(fetch).getBalance()).rejects.toMatchObject({ name: "AirtelError", outcomeUnknown: false });
    }
  });
});

describe("disbursement", () => {
  const { publicKey, privateKey } = generateKeyPairSync("rsa", { modulusLength: 1024 });
  const b64 = publicKey.export({ format: "der", type: "spki" }).toString("base64");
  const paid = env({ transaction: { reference_id: "1", airtel_money_id: "MP3", id: "d1", status: "TS" } }, "DP00900001001");

  it("fetches Airtel's key once and sends the PIN encrypted with it", async () => {
    const keyAnswer = env({ key_id: 1, key: b64, valid_upto: "01-01-2099 00:00:00" }, "DP02010001001");
    const { fetch, seen } = fake([token, keyAnswer, paid, paid]);
    const a = airtel(fetch, { pin: "1234" });
    const s = await a.disburse({ amount: 500, phone: "242041234567", reference: "pay", id: "d1" });
    await a.disburse({ amount: 500, phone: "041234567", reference: "pay", id: "d2" });
    expect(s).toMatchObject({ id: "d1", status: "TS", airtelMoneyId: "MP3" });
    expect(seen.filter((x) => x.url.endsWith("/v1/rsa/encryption-keys"))).toHaveLength(1);
    const body = JSON.parse(seen[2]!.body!);
    expect(body).toMatchObject({ payee: { msisdn: "041234567" }, reference: "pay", transaction: { amount: 500, id: "d1" } });
    const pin = privateDecrypt({ key: privateKey, padding: constants.RSA_PKCS1_PADDING }, Buffer.from(body.pin, "base64"));
    expect(pin.toString()).toBe("1234");
  });

  it("uses the portal's key when given, and needs a PIN", async () => {
    const { fetch, seen } = fake([token, paid]);
    await airtel(fetch, { pin: "1234", publicKey: b64 }).disburse({ amount: 1, phone: "041234567", reference: "r" });
    expect(seen).toHaveLength(2);
    await expect(airtel(fetch).disburse({ amount: 1, phone: "0", reference: "r" })).rejects.toThrow(/pin/);
  });

  it("sees a reused id as a duplicate", async () => {
    const { fetch } = fake([token, env({}, "DP00900001011", false, "Transaction with similar information already exists")]);
    const err = await airtel(fetch, { pin: "1", publicKey: b64 }).disburse({ amount: 1, phone: "0", reference: "r" })
      .catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelDuplicateError);
  });

  it("fetches the key again once when Airtel says the PIN was encrypted with another key", async () => {
    const other = generateKeyPairSync("rsa", { modulusLength: 1024 });
    const otherB64 = other.publicKey.export({ format: "der", type: "spki" }).toString("base64");
    const keyOf = (k: string) => env({ key_id: 1, key: k, valid_upto: "01-01-2099 00:00:00" }, "DP02010001001");
    const wrongKey = json(200, { data: {}, status: { code: "200", message: "Incorrect Encrypted Pin",
      result_code: "ROUTER116", response_code: "ROUTER116", success: false } });
    const { fetch, seen } = fake([token, keyOf(otherB64), wrongKey, keyOf(b64), paid]);
    expect((await airtel(fetch, { pin: "1234" }).disburse({ amount: 1, phone: "0", reference: "r", id: "d1" })).status)
      .toBe("TS");
    const sends = seen.filter((x) => x.url.endsWith("/disbursements/"));
    expect(sends.map((x) => JSON.parse(x.body!).transaction.id)).toEqual(["d1", "d1"]);
    const pin = privateDecrypt({ key: privateKey, padding: constants.RSA_PKCS1_PADDING },
      Buffer.from(JSON.parse(sends[1]!.body!).pin, "base64"));
    expect(pin.toString()).toBe("1234");
  });

  it("does not send again on ROUTER116 with the portal's key, or twice", async () => {
    const wrongKey = json(200, { data: {}, status: { code: "200", message: "Incorrect Encrypted Pin",
      result_code: "ROUTER116", response_code: "ROUTER116", success: false } });
    const given = fake([token, wrongKey]);
    await expect(airtel(given.fetch, { pin: "1", publicKey: b64 }).disburse({ amount: 1, phone: "0", reference: "r" }))
      .rejects.toMatchObject({ code: "ROUTER116" });
    expect(given.seen).toHaveLength(2);
    const keyAnswer = env({ key_id: 1, key: b64, valid_upto: "01-01-2099 00:00:00" }, "DP02010001001");
    const fetched = fake([token, keyAnswer, wrongKey, keyAnswer, wrongKey]);
    await expect(airtel(fetched.fetch, { pin: "1" }).disburse({ amount: 1, phone: "0", reference: "r" }))
      .rejects.toMatchObject({ code: "ROUTER116" });
    expect(fetched.seen).toHaveLength(5);
  });

  it("reads valid_upto as Congo time, so a key Airtel gives for 30 more minutes UTC is fetched again", async () => {
    const t = new Date(Date.now() + 30 * 60_000);
    const p = (n: number) => String(n).padStart(2, "0");
    const upto = `${p(t.getUTCDate())}-${p(t.getUTCMonth() + 1)}-${t.getUTCFullYear()} `
      + `${p(t.getUTCHours())}:${p(t.getUTCMinutes())}:${p(t.getUTCSeconds())}`;
    const keyAnswer = env({ key_id: 1, key: b64, valid_upto: upto }, "DP02010001001");
    const { fetch, seen } = fake([token, keyAnswer, paid, keyAnswer, paid]);
    const a = airtel(fetch, { pin: "1234" });
    await a.disburse({ amount: 1, phone: "0", reference: "r" });
    await a.disburse({ amount: 1, phone: "0", reference: "r" });
    expect(seen.filter((x) => x.url.endsWith("/v1/rsa/encryption-keys"))).toHaveLength(2);
  });
});

describe("lost answers", () => {
  it("lets a token failure through as it is: the payment was never sent", async () => {
    const { fetch, seen } = fake([() => new TypeError("fetch failed")]);
    const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(TypeError);
    expect(err).not.toBeInstanceOf(AirtelNoAnswerError);
    expect(seen).toHaveLength(1);
  });

  it("does not tell a refund with no answer to ask a status that does not exist", async () => {
    const { fetch } = fake([token, () => new TypeError("fetch failed")]);
    const err = await airtel(fetch).refund("MP1").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelNoAnswerError);
    expect(err).toMatchObject({ id: "MP1", message: expect.stringMatching(/no refund status call.*balance/) });
  });

  it("takes 00242 off numbers too", () => {
    expect(airtelNumber("00242 05 123 4567")).toBe("051234567");
    expect(airtelNumber("+242051234567")).toBe("051234567");
  });

  it("refuses a phone with no digits before any call", async () => {
    expect(() => airtelNumber(" + ")).toThrow(/no digits/);
    const { fetch, seen } = fake([]);
    const a = airtel(fetch, { pin: "1234" });
    const input = { amount: 1, phone: "", reference: "r" };
    for (const call of [a.collect(input), a.disburse(input), a.cashIn(input), a.cashOut(input), a.getUser("-")]) {
      await expect(call).rejects.toThrow(/no digits/);
    }
    expect(seen).toHaveLength(0);
  });
});

describe("cash-in, cash-out, user", () => {
  const { publicKey, privateKey } = generateKeyPairSync("rsa", { modulusLength: 1024 });
  const b64 = publicKey.export({ format: "der", type: "spki" }).toString("base64");

  it("cash-in sends the encrypted PIN and a string amount, and reads SUCCESS as TS", async () => {
    const { fetch, seen } = fake([token, env({ message: "Transaction Successfull", status: "SUCCESS",
      transaction: { airtel_money_id: "MP1", id: "c1" } }, "DP01000001001")]);
    const s = await airtel(fetch, { pin: "1234", publicKey: b64 })
      .cashIn({ amount: 2500, phone: "242051234567", reference: "pay 1", id: "c1" });
    expect(s).toMatchObject({ id: "c1", status: "TS", airtelMoneyId: "MP1", code: "DP01000001001" });
    expect(seen[1]).toMatchObject({ method: "POST", url: "http://m/standard/v1/cashin/" });
    const body = JSON.parse(seen[1]!.body!);
    expect(body).toMatchObject({ subscriber: { msisdn: "051234567" }, reference: "pay 1",
      transaction: { amount: "2500", id: "c1" } });
    expect(privateDecrypt({ key: privateKey, padding: constants.RSA_PKCS1_PADDING },
      Buffer.from(body.pin, "base64")).toString()).toBe("1234");
  });

  it("cash-in needs the PIN before calling", async () => {
    const { fetch, seen } = fake([]);
    await expect(airtel(fetch).cashIn({ amount: 1, phone: "0", reference: "r" })).rejects.toThrow(/pin/);
    expect(seen).toHaveLength(0);
  });

  it("cash-out sends no PIN and reads data.{id, status}", async () => {
    const { fetch, seen } = fake([token, env({ id: "c2", status: "SUCCESS" }, "DP01000001001")]);
    const s = await airtel(fetch).cashOut({ amount: "700", phone: "051234567", reference: "r", id: "c2" });
    expect(s).toMatchObject({ id: "c2", status: "TS" });
    expect(seen[1]!.url).toBe("http://m/standard/v1/cashout/");
    expect(JSON.parse(seen[1]!.body!)).toEqual({ subscriber: { msisdn: "051234567" }, reference: "r",
      transaction: { amount: "700", id: "c2" } });
  });

  it("writes the cash amount with all its digits, never an exponent", async () => {
    const cases: Array<[number | string, string]> = [
      [0.0000001, "0.0000001"], [1.5e-7, "0.00000015"], ["1e-7", "0.0000001"], [0.00001, "0.00001"],
      [1e21, "1000000000000000000000"], [1.25e22, "12500000000000000000000"], [-1e-7, "-0.0000001"], [700.5, "700.5"],
    ];
    for (const [amount, sent] of cases) {
      const { fetch, seen } = fake([token, env({ id: "c4", status: "SUCCESS" }, "DP01000001001")]);
      await airtel(fetch).cashOut({ amount, phone: "051234567", reference: "r", id: "c4" });
      expect(JSON.parse(seen[1]!.body!).transaction.amount).toBe(sent);
    }
  });

  it("keeps a status still in progress as Airtel gives it", async () => {
    const { fetch } = fake([token, env({ id: "c3", status: "TIP" }, "DP01000001006")]);
    expect(await airtel(fetch).cashOut({ amount: 1, phone: "0", reference: "r", id: "c3" }))
      .toMatchObject({ id: "c3", status: "TIP" });
  });

  it("throws Airtel's code for a refused cash-out, and a duplicate for a reused id", async () => {
    const { fetch } = fake([token, env({ id: "c4", status: "FAILED" }, "DP01000001007", false, "Insufficient Funds"),
      env({}, "DP01000001011", false)]);
    const a = airtel(fetch);
    const err = await a.cashOut({ amount: 1, phone: "0", reference: "r", id: "c4" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelError);
    expect(err).toMatchObject({ code: "DP01000001007", outcomeUnknown: false });
    await expect(a.cashOut({ amount: 1, phone: "0", reference: "r", id: "c4" }))
      .rejects.toBeInstanceOf(AirtelDuplicateError);
  });

  it("reads a user by national number", async () => {
    const { fetch, seen } = fake([token, env({ first_name: "A", last_name: "B", grade: "SUBS", is_barred: false,
      is_pin_set: true, msisdn: "051234567", registration: { status: "SUBS" } }, "DP02000001001")]);
    expect(await airtel(fetch).getUser("+242 05 123 4567")).toEqual({ msisdn: "051234567", firstName: "A",
      lastName: "B", grade: "SUBS", isBarred: false, isPinSet: true, registrationStatus: "SUBS" });
    expect(seen[1]).toMatchObject({ method: "GET", url: "http://m/standard/v1/users/051234567" });
  });

  it("throws for an unknown user", async () => {
    const { fetch } = fake([token, env({}, "", false, "User not found")]);
    await expect(airtel(fetch).getUser("059999999")).rejects.toThrow(/^user: HTTP 200.*User not found/);
  });

  it("reads the user when success is false beside real data", async () => {
    const { fetch } = fake([token, env({ first_name: "A", msisdn: "051234567" }, "DP02000001001", false)]);
    expect(await airtel(fetch).getUser("051234567")).toMatchObject({ msisdn: "051234567", firstName: "A" });
  });

  it("cash-in fetches the key again once on ROUTER116, with the same id", async () => {
    const other = generateKeyPairSync("rsa", { modulusLength: 1024 });
    const otherB64 = other.publicKey.export({ format: "der", type: "spki" }).toString("base64");
    const keyOf = (k: string) => env({ key_id: 1, key: k, valid_upto: "01-01-2099 00:00:00" }, "DP02010001001");
    const wrongKey = json(200, { data: {}, status: { code: "200", message: "Incorrect Encrypted Pin",
      result_code: "ROUTER116", response_code: "ROUTER116", success: false } });
    const ok = env({ status: "SUCCESS", transaction: { airtel_money_id: "MP2", id: "c5" } }, "DP01000001001");
    const { fetch, seen } = fake([token, keyOf(otherB64), wrongKey, keyOf(b64), ok]);
    expect((await airtel(fetch, { pin: "1234" }).cashIn({ amount: 1, phone: "0", reference: "r", id: "c5" })).status)
      .toBe("TS");
    expect(seen.filter((x) => x.url.endsWith("/cashin/")).map((x) => JSON.parse(x.body!).transaction.id))
      .toEqual(["c5", "c5"]);
  });
});

describe("callbacks", () => {
  const tx = { id: "o1", message: "Paid XAF 1,000 to A&B", status_code: "TS", airtel_money_id: "MP1" };

  it("reads the body, as an object or a string", () => {
    expect(parseAirtelCallback({ transaction: tx })).toEqual(
      { id: "o1", status: "TS", airtelMoneyId: "MP1", message: "Paid XAF 1,000 to A&B" });
    expect(parseAirtelCallback(JSON.stringify({ transaction: tx })).id).toBe("o1");
    expect(() => parseAirtelCallback({ hello: 1 })).toThrow(/not an Airtel callback/);
  });

  it("reads a callback whose ids are numbers", () => {
    const numeric = { id: 42, status_code: "TF", airtel_money_id: 7001 };
    expect(parseAirtelCallback({ transaction: numeric })).toMatchObject({ id: "42", status: "TF", airtelMoneyId: "7001" });
    const hash = createHmac("sha256", "k").update(JSON.stringify(numeric)).digest("base64");
    expect(parseAirtelCallback(JSON.stringify({ transaction: numeric, hash }), "k").id).toBe("42");
    expect(() => parseAirtelCallback({ transaction: { ...numeric, id: true } })).toThrow(/not an Airtel callback/);
  });

  it("checks the hash with the callback key, in both JSON spellings", () => {
    const sign = (s: string) => createHmac("sha256", "k").update(s).digest("base64");
    const plain = sign(JSON.stringify(tx));
    const goStyle = sign(JSON.stringify(tx).replace("&", "\\u0026"));
    expect(parseAirtelCallback({ transaction: tx, hash: plain }, "k").status).toBe("TS");
    expect(parseAirtelCallback({ transaction: tx, hash: goStyle }, "k").status).toBe("TS");
    expect(() => parseAirtelCallback({ transaction: tx, hash: plain }, "other")).toThrow(/hash/);
    expect(() => parseAirtelCallback({ transaction: tx }, "k")).toThrow(/hash/);
  });

  it("refuses to skip the check when the body has a hash but the key is missing or empty", () => {
    const hash = createHmac("sha256", "k").update(JSON.stringify(tx)).digest("base64");
    expect(() => parseAirtelCallback({ transaction: tx, hash }, undefined)).toThrow(/give the callback key/);
    expect(() => parseAirtelCallback({ transaction: tx, hash }, "")).toThrow(/key is empty/);
    expect(() => parseAirtelCallback({ transaction: tx }, "")).toThrow(/key is empty/);
  });

  it("checks the hash on the bytes sent when given the body as text", () => {
    const sent = '{ "id": "o1", "amount": 1500.00, "status_code": "TS", "airtel_money_id": "MP1", "note": "a\\/b}" }';
    const hash = createHmac("sha256", "k").update(sent).digest("base64");
    const body = `{"transaction" : ${sent},\n "hash": "${hash}"}`;
    expect(rawTransaction(body)).toBe(sent);
    expect(parseAirtelCallback(body, "k")).toMatchObject({ id: "o1", status: "TS" });
    expect(() => parseAirtelCallback(JSON.parse(body), "k")).toThrow(/hash/);
    expect(rawTransaction('{"a": {"transaction": 1}, "transaction": "x"}')).toBe('"x"');
  });
});

describe("review of the Airtel client", () => {
  const { publicKey } = generateKeyPairSync("rsa", { modulusLength: 1024 });
  const b64 = publicKey.export({ format: "der", type: "spki" }).toString("base64");

  it("refuses a callback with two transaction fields, whose hash covers only one", () => {
    const signed = '{"id":"mine","status_code":"TS","airtel_money_id":"MP1"}';
    const hash = createHmac("sha256", "k").update(signed).digest("base64");
    const body = `{"transaction":${signed},"transaction":{"id":"victim","status_code":"TS"},"hash":"${hash}"}`;
    expect(() => parseAirtelCallback(body, "k")).toThrow(/two transaction/);
  });

  it("sees a second transaction key written with escapes", () => {
    const signed = '{"id":"mine","status_code":"TS"}';
    const hash = createHmac("sha256", "k").update(signed).digest("base64");
    const body = `{"transaction":${signed},"\\u0074ransaction":{"id":"victim","status_code":"TS"},"hash":"${hash}"}`;
    expect(JSON.parse(body).transaction.id).toBe("victim");
    expect(() => parseAirtelCallback(body, "k")).toThrow(/two transaction/);
  });

  it("takes only a key named transaction, not a value", () => {
    expect(rawTransaction('{"kind":"transaction","transaction":{"amount":1500.00}}')).toBe('{"amount":1500.00}');
  });

  it("never gives back undefined when the time runs out after a lost answer", async () => {
    // The clock moves 10 ms a call: 20 timeouts cover every place the deadline can fall.
    for (let timeoutMs = 15; timeoutMs < 35; timeoutMs++) {
      let t = 0;
      const now = vi.spyOn(Date, "now").mockImplementation(() => (t += 10));
      const { fetch } = fake([token, ...Array.from({ length: 50 }, () => () => new TypeError("fetch failed"))]);
      try {
        await expect(airtel(fetch).waitForPayment("o1", { intervalMs: 1, timeoutMs })).rejects.toBeInstanceOf(TypeError);
      } finally {
        now.mockRestore();
      }
    }
  });

  it("reads the balance and the key when success is false beside real data", async () => {
    let { fetch } = fake([token, env({ balance: "10.00", currency: "XAF" }, "DP02100000001", false)]);
    expect((await airtel(fetch).getBalance()).amount).toBe(10);
    const paid = env({ transaction: { id: "d1", status: "TS" } }, "DP00900001001");
    ({ fetch } = fake([token, env({ key: b64, valid_upto: "01-01-2099 00:00:00" }, "DP02010001001", false), paid]));
    expect((await airtel(fetch, { pin: "1" }).disburse({ amount: 1, phone: "0", reference: "r", id: "d1" })).status)
      .toBe("TS");
  });

  it("lets a token failure after a 401 through as it is: the payment was never made", async () => {
    const { fetch } = fake([token, json(401, {}), () => new TypeError("fetch failed")]);
    const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(TypeError);
    expect(err).not.toBeInstanceOf(AirtelNoAnswerError);
  });

  it("names no operation when the PIN is missing", async () => {
    const { fetch } = fake([]);
    await expect(airtel(fetch).disburse({ amount: 1, phone: "0", reference: "r" })).rejects.toThrow(/^this call needs the app's pin$/);
  });

  it("says the outcome is unknown when a 200 answer can't be read", async () => {
    for (const answer of [() => new Response("<html>gateway", { status: 200 }), json(200, {}), json(200)]) {
      const { fetch } = fake([token, answer]);
      const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
      expect(err).toBeInstanceOf(AirtelError);
      expect(err).toMatchObject({ status: 200, outcomeUnknown: true });
    }
  });

  it("does not call a token failure an unknown outcome: the payment was never sent", async () => {
    const { fetch, seen } = fake([json(503, {})]);
    const err = await airtel(fetch).collect({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelError);
    expect(err).toMatchObject({ status: 503, outcomeUnknown: false });
    expect(seen).toHaveLength(1);
  });

  it("keeps waiting through a token failure", async () => {
    const st = env({ transaction: { id: "o1", status: "TS" } }, "DP00800001001");
    const { fetch } = fake([json(503, {}), token, st]);
    expect((await airtel(fetch).waitForPayment("o1", { intervalMs: 1, timeoutMs: 5_000 })).status).toBe("TS");
  });

  it("reads a disbursement's SUCCESS with a ...001 code as TS, like the other calls", async () => {
    const { fetch } = fake([token, env({ transaction: { id: "d1", status: "SUCCESS" } }, "DP00900001001")]);
    expect((await airtel(fetch, { pin: "1", publicKey: b64 }).disburse({ amount: 1, phone: "0", reference: "r", id: "d1" }))
      .status).toBe("TS");
  });

  it("does not call a failed lookup an unknown outcome: it moves no money", async () => {
    const notFound = json(200, { data: {}, status: { code: "200", message: "User not found", result_code: "", success: false } });
    let { fetch } = fake([token, notFound]);
    expect(await airtel(fetch).getUser("069999999").catch((e: unknown) => e))
      .toMatchObject({ status: 200, outcomeUnknown: false, message: expect.stringMatching(/User not found/) });
    ({ fetch } = fake([token, json(503, {})]));
    expect(await airtel(fetch).getBalance().catch((e: unknown) => e)).toMatchObject({ status: 503, outcomeUnknown: false });
  });

  it("does not call a failed key fetch an unknown outcome: the payout was never sent", async () => {
    const { fetch, seen } = fake([token, json(503, {})]);
    const err = await airtel(fetch, { pin: "1" }).disburse({ amount: 1, phone: "0", reference: "r" }).catch((e: unknown) => e);
    expect(err).toMatchObject({ status: 503, outcomeUnknown: false });
    expect(seen).toHaveLength(2);
  });
});
