import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { Airtel, AirtelError, AirtelNoAnswerError, parseAirtelCallback } from "../src/index.js";
import { Mbongo } from "../src/testing.js";

// Runs against a real Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary).
const url = process.env.MBONGO_URL;
const token = process.env.MBONGO_ADMIN_TOKEN;
const live = url && token ? describe : describe.skip;

let n = Math.floor(Math.random() * 9_000_000);
const phone = () => `05${String(n++).padStart(7, "0")}`;
const fast = { intervalMs: 100, timeoutMs: 5_000 };

live("Airtel against Mbongo", () => {
  const mb = new Mbongo({ url: url ?? "", token: token ?? "" });
  const callbacks: string[] = [];
  let server: Server;
  let callbackUrl = "";

  async function client(opts: { callbackKey?: string; pin?: string } = {}) {
    const app = await mb.airtel.createApp({ name: `sdk ${n++}`, callbackUrl, callbackKey: opts.callbackKey, pin: opts.pin });
    await mb.report.startRun({ operator: "airtel", client: app.clientId });
    const airtel = new Airtel({ mode: "mock", baseUrl: url!, clientId: app.clientId, clientSecret: app.clientSecret,
      pin: app.pin, timeoutMs: 3_000 });
    return { airtel, app };
  }

  async function payer(balance = 50_000) {
    const p = phone();
    await mb.createCustomer({ operator: "airtel", phone: p, currency: "XAF", balance });
    return p;
  }

  beforeAll(async () => {
    await mb.faults.clear();
    server = createServer((req, res) => {
      let body = "";
      req.on("data", (c: Buffer) => (body += c.toString()));
      req.on("end", () => {
        callbacks.push(body);
        res.end();
      });
    });
    await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
    callbackUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}/airtel`;
  });

  afterAll(() => new Promise<void>((r) => server.close(() => r())));

  it("gets paid once the payer approves, with a signed callback, and the report finds nothing wrong", async () => {
    const { airtel, app } = await client({ callbackKey: "secret-key" });
    const p = await payer();
    const { id } = await airtel.collect({ amount: 1500, phone: `+242 ${p}`, reference: "order 1" });
    expect((await airtel.getPayment(id)).status).toBe("TIP");

    await mb.airtel.approve(app.clientId, id);
    const s = await airtel.waitForPayment(id, fast);
    expect(s).toMatchObject({ id, status: "TS" });
    expect(s.airtelMoneyId).toMatch(/^MP/);

    const deadline = Date.now() + 5_000;
    let cb: string | undefined;
    while (!(cb = callbacks.find((c) => c.includes(id))) && Date.now() < deadline) await new Promise((r) => setTimeout(r, 50));
    expect(parseAirtelCallback(cb, "secret-key")).toMatchObject({ id, status: "TS", airtelMoneyId: s.airtelMoneyId });
    expect(() => parseAirtelCallback(cb, "wrong-key")).toThrow(/hash/);

    await mb.report.expectClean({ operator: "airtel", client: app.clientId, warnings: true });
  });

  it("sees a refusal as TF", async () => {
    const { airtel, app } = await client();
    const p = await payer();
    const { id } = await airtel.collect({ amount: 100, phone: p, reference: "order 2" });
    await mb.airtel.refuse(app.clientId, id);
    expect((await airtel.waitForPayment(id, fast)).status).toBe("TF");
  });

  it("throws Airtel's code for an unknown number", async () => {
    const { airtel } = await client();
    const err = await airtel.collect({ amount: 100, phone: "0699999999", reference: "x" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelError);
    expect(err).toMatchObject({ code: "DP00800001010", outcomeUnknown: false });
  });

  it("refunds a paid collection, pays out with the encrypted PIN, and reads the balance", async () => {
    const { airtel, app } = await client({ pin: "4321" });
    const p = await payer();
    await mb.airtel.fund(app.clientId, 100_000);

    const { id } = await airtel.collect({ amount: 3000, phone: p, reference: "order 3" });
    await mb.airtel.approve(app.clientId, id);
    const paid = await airtel.waitForPayment(id, fast);
    expect((await airtel.refund(paid.airtelMoneyId!)).status).toBe("TS");

    const d = await airtel.disburse({ amount: 2000, phone: p, reference: "payout 1" });
    expect(d.status).toBe("TS");
    expect((await airtel.waitForDisbursement(d.id, fast)).status).toBe("TS");
    expect(await airtel.getBalance()).toMatchObject({ currency: "XAF", amount: 98_000 });
  });

  it("pays a customer by cash-in, takes from one by cash-out, and reads who holds a number", async () => {
    const { airtel, app } = await client({ pin: "4321" });
    const p = await payer(10_000);
    await mb.airtel.fund(app.clientId, 20_000);

    const cin = await airtel.cashIn({ amount: 5000, phone: `242${p}`, reference: "cash 1" });
    expect(cin).toMatchObject({ status: "TS", code: "DP01000001001" });
    expect(cin.airtelMoneyId).toMatch(/^MP/);
    expect(await airtel.getPayment(cin.id)).toMatchObject({ status: "TS", airtelMoneyId: cin.airtelMoneyId });

    const cout = await airtel.cashOut({ amount: 12_000, phone: p, reference: "cash 2" });
    expect(cout).toMatchObject({ status: "TS", code: "DP01000001001" });
    expect((await airtel.waitForPayment(cout.id, fast)).status).toBe("TS");
    expect(await airtel.getBalance()).toMatchObject({ amount: 27_000 });

    const short = await airtel.cashOut({ amount: 5000, phone: p, reference: "cash 3" }).catch((e: unknown) => e);
    expect(short).toBeInstanceOf(AirtelError);
    expect(short).toMatchObject({ code: "DP01000001007", outcomeUnknown: false });

    expect(await airtel.getUser(`+242 ${p}`)).toMatchObject({ msisdn: p, isBarred: false, registrationStatus: "SUBS" });
    await expect(airtel.getUser("0699999999")).rejects.toThrow(/User not found/);
    await mb.report.expectClean({ operator: "airtel", client: app.clientId });
  });

  it("refuses a payout with the wrong PIN", async () => {
    const { app } = await client({ pin: "4321" });
    const wrong = new Airtel({ mode: "mock", baseUrl: url!, clientId: app.clientId, clientSecret: app.clientSecret,
      pin: "0000" });
    await expect(wrong.disburse({ amount: 1, phone: await payer(), reference: "r" }))
      .rejects.toMatchObject({ code: "ROUTER115" });
  });

  it("gets a new token by itself when Airtel revokes the one it has", async () => {
    const { airtel, app } = await client();
    const p = await payer();
    await airtel.getBalance();
    await mb.faults.add({ operator: "airtel", client: app.clientId, operation: "collection", fault: "token_revoked" });
    const { id } = await airtel.collect({ amount: 100, phone: p, reference: "order 4" });
    expect((await airtel.getPayment(id)).status).toBe("TIP");
  });

  it("recovers a lost answer with the same id, and waits through an ambiguous status", async () => {
    const { airtel, app } = await client();
    const p = await payer();
    await mb.faults.add({ operator: "airtel", client: app.clientId, operation: "collection", fault: "answer_lost" });
    const err = await airtel.collect({ amount: 700, phone: p, reference: "order 5" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(AirtelNoAnswerError);
    const id = (err as AirtelNoAnswerError).id;
    expect((await airtel.getPayment(id)).status).toBe("TIP");
    await mb.airtel.approve(app.clientId, id);
    expect((await airtel.waitForPayment(id, fast)).status).toBe("TS");

    await mb.faults.add({ operator: "airtel", client: app.clientId, operation: "collection", fault: "ambiguous",
      delaySeconds: 1 });
    const amb = await airtel.collect({ amount: 100, phone: p, reference: "order 6" });
    await mb.airtel.approve(app.clientId, amb.id);
    expect((await airtel.getPayment(amb.id)).status).toBe("TA");
    expect((await airtel.waitForPayment(amb.id, fast)).status).toBe("TS");

    await mb.report.expectClean({ operator: "airtel", client: app.clientId });
  });
});
