import { randomUUID } from "node:crypto";
import { createServer, type IncomingHttpHeaders, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  Pawapay, PawapayDuplicateError, PawapayError, parsePawapayCallback, parsePawapayPayoutCallback,
  parsePawapayRefundCallback,
} from "../src/index.js";
import { Mbongo } from "../src/testing.js";

// Runs against a real Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary).
const url = process.env.MBONGO_URL;
const token = process.env.MBONGO_ADMIN_TOKEN;
const live = url && token ? describe : describe.skip;

const fast = { intervalMs: 100, timeoutMs: 5_000 };

interface Received {
  headers: IncomingHttpHeaders;
  rawBody: Buffer;
}

live("Pawapay against Mbongo", () => {
  const callbacks: Received[] = [];
  let server: Server;
  let callbackUrl = "";

  const mbongo = new Mbongo({ url: url ?? "", token: token ?? "" });

  async function client(signedCallbacks = true) {
    const account = await mbongo.pawapay.createAccount({ name: "Acme Shop", callbackUrl, signedCallbacks });
    const pawapay = new Pawapay({ mode: "mock", baseUrl: url!, apiToken: account.token, callbackUrl, timeoutMs: 3_000 });
    return { pawapay, account };
  }

  async function callbackFor(id: string): Promise<Received> {
    const end = Date.now() + 5_000;
    while (Date.now() < end) {
      const got = callbacks.find((c) => {
        const body = JSON.parse(c.rawBody.toString()) as Record<string, unknown>;
        return (body["refundId"] ?? body["payoutId"] ?? body["depositId"]) === id;
      });
      if (got) return got;
      await new Promise((r) => setTimeout(r, 50));
    }
    throw new Error(`no callback for ${id}`);
  }

  beforeAll(async () => {
    server = createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on("data", (c: Buffer) => chunks.push(c));
      req.on("end", () => {
        callbacks.push({ headers: req.headers, rawBody: Buffer.concat(chunks) });
        res.end();
      });
    });
    await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
    callbackUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}/pawapay/callback`;
  });

  afterAll(() => new Promise<void>((r) => server.close(() => r())));

  it("completes a sandbox test number, with a callback whose signature verifies", async () => {
    const { pawapay } = await client();
    const { depositId } = await pawapay.deposit({ amount: "100", phone: "242063456789", clientReferenceId: "order 1" });
    const d = await pawapay.waitForDeposit(depositId, fast);
    expect(d).toMatchObject({ depositId, status: "COMPLETED", clientReferenceId: "order 1" });

    const cb = await callbackFor(depositId);
    expect(await pawapay.verifyCallback({ method: "POST", headers: cb.headers, rawBody: cb.rawBody })).toBe(true);
    expect(parsePawapayCallback(cb.rawBody.toString())).toMatchObject({ depositId, status: "COMPLETED" });
  });

  it("gives a test number's failure code", async () => {
    const { pawapay } = await client(false);
    const { depositId } = await pawapay.deposit({ amount: "100", phone: "242053456049" });
    const d = await pawapay.waitForDeposit(depositId, fast);
    expect(d).toMatchObject({ status: "FAILED", failureReason: { failureCode: "INSUFFICIENT_BALANCE" } });
    const cb = await callbackFor(depositId);
    expect(await pawapay.verifyCallback({ method: "POST", headers: cb.headers, rawBody: cb.rawBody })).toBeNull();
  });

  it("waits for the payer, then completes once Mbongo approves for them", async () => {
    const { pawapay, account } = await client();
    const phone = `24206${String(Math.floor(Math.random() * 9_000_000)).padStart(7, "0")}`;
    await mbongo.createCustomer({ operator: "mtn", phone, currency: "XAF", balance: 50_000 });
    const { depositId } = await pawapay.deposit({ amount: "1500", phone });
    expect((await pawapay.getDeposit(depositId)).status).toBe("PROCESSING");

    await mbongo.pawapay.approve(account.id, depositId);
    expect(await pawapay.waitForDeposit(depositId, fast)).toMatchObject({ status: "COMPLETED", amount: "1500.00" });
  });

  it("refuses a reused depositId, a bad amount and a bad token", async () => {
    const { pawapay } = await client();
    const depositId = randomUUID();
    await pawapay.deposit({ depositId, amount: "100", phone: "242063456789" });
    await expect(pawapay.deposit({ depositId, amount: "100", phone: "242063456789" })).rejects.toBeInstanceOf(
      PawapayDuplicateError,
    );
    await expect(pawapay.deposit({ amount: "100000000", phone: "242063456789" })).rejects.toMatchObject({
      code: "AMOUNT_OUT_OF_BOUNDS",
      outcomeUnknown: false,
    });
    const bad = new Pawapay({ mode: "mock", baseUrl: url!, apiToken: "not-a-token" });
    const err = await bad.getDeposit(randomUUID()).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PawapayError);
    expect((err as PawapayError).status).toBe(401);
  });

  it("predicts the provider and reads the active configuration", async () => {
    const { pawapay } = await client();
    expect(await pawapay.predictProvider("+242 05 345 6789")).toMatchObject({ provider: "AIRTEL_COG" });
    const conf = await pawapay.activeConf({ country: "COG", operationType: "DEPOSIT" });
    expect(conf.countries?.find((c) => c.country === "COG")?.providers?.map((p) => p.provider).sort()).toEqual([
      "AIRTEL_COG",
      "MTN_MOMO_COG",
    ]);
  });

  it("pays out from the funded wallet, with a signed callback, and takes the fee on completion", async () => {
    const { pawapay, account } = await client();
    await mbongo.pawapay.fund(account.id, "MTN_MOMO_COG", 10_000);
    expect(await pawapay.walletBalances({ country: "COG" })).toMatchObject([{ country: "COG", currency: "XAF" }]);
    const before = Number((await pawapay.walletBalances())[0]?.balance);

    const { payoutId } = await pawapay.payout({ amount: 1000, phone: "242063456789", clientReferenceId: "w-1" });
    expect(await pawapay.waitForPayout(payoutId, fast)).toMatchObject({ payoutId, status: "COMPLETED",
      amount: "1000.00", clientReferenceId: "w-1", recipient: { accountDetails: { provider: "MTN_MOMO_COG" } } });
    expect(Number((await pawapay.walletBalances())[0]?.balance)).toBe(before - 1010);

    const cb = await callbackFor(payoutId);
    expect(await pawapay.verifyCallback({ method: "POST", headers: cb.headers, rawBody: cb.rawBody })).toBe(true);
    expect(parsePawapayPayoutCallback(cb.rawBody.toString())).toMatchObject({ payoutId, status: "COMPLETED" });
    await pawapay.resendPayoutCallback(payoutId);
  });

  it("gives a payout test number's failure, and sends a bulk payout item by item", async () => {
    const { pawapay, account } = await client(false);
    await mbongo.pawapay.fund(account.id, "MTN_MOMO_COG", 10_000);
    const results = await pawapay.payouts([
      { amount: 100, phone: "242063456089" },
      { amount: 100, phone: "242063456789" },
      { amount: 100, phone: "242063456789", customerMessage: "no" },
    ]);
    expect(results.map((r) => r.status)).toEqual(["ACCEPTED", "ACCEPTED", "REJECTED"]);
    expect(results[2]?.failureReason?.failureCode).toBe("INVALID_PARAMETER");
    expect(await pawapay.waitForPayout(results[0]!.payoutId, fast)).toMatchObject({ status: "FAILED",
      failureReason: { failureCode: "RECIPIENT_NOT_FOUND" } });
    expect((await pawapay.waitForPayout(results[1]!.payoutId, fast)).status).toBe("COMPLETED");
    expect((await pawapay.getPayout(results[2]!.payoutId)).status).toBe("NOT_FOUND");
  });

  it("fails a payout left ENQUEUED", async () => {
    const { pawapay, account } = await client(false);
    await mbongo.pawapay.fund(account.id, "AIRTEL_COG", 10_000);
    const rule = await mbongo.faults.add({ operator: "pawapay", fault: "stuck", client: account.id, operation: "payout" });
    try {
      const { payoutId } = await pawapay.payout({ amount: 500, phone: "242053456789" });
      expect((await pawapay.getPayout(payoutId)).status).toBe("ENQUEUED");
      await pawapay.failEnqueuedPayout(payoutId);
      expect(await pawapay.waitForPayout(payoutId, fast)).toMatchObject({ status: "FAILED",
        failureReason: { failureCode: "MANUALLY_CANCELLED" } });
      await expect(pawapay.failEnqueuedPayout(payoutId)).rejects.toMatchObject({ code: "INVALID_STATE" });
    } finally {
      await mbongo.faults.remove(rule.id).catch(() => undefined);
    }
  });

  it("refunds part of a completed deposit, and no more than it", async () => {
    const { pawapay, account } = await client();
    await mbongo.pawapay.fund(account.id, "MTN_MOMO_COG", 10_000);
    const { depositId } = await pawapay.deposit({ amount: "1000", phone: "242063456789" });
    expect((await pawapay.waitForDeposit(depositId, fast)).status).toBe("COMPLETED");

    const { refundId } = await pawapay.refund({ depositId, amount: 400, clientReferenceId: "r-1" });
    expect(await pawapay.waitForRefund(refundId, fast)).toMatchObject({ refundId, status: "COMPLETED",
      amount: "400.00" });
    const cb = await callbackFor(refundId);
    expect(await pawapay.verifyCallback({ method: "POST", headers: cb.headers, rawBody: cb.rawBody })).toBe(true);
    expect(parsePawapayRefundCallback(cb.rawBody.toString())).toMatchObject({ refundId, status: "COMPLETED" });
    await pawapay.resendRefundCallback(refundId);

    await expect(pawapay.refund({ depositId, amount: 700 })).rejects.toMatchObject({ code: "INVALID_AMOUNT" });
    await expect(pawapay.failEnqueuedRefund(refundId)).rejects.toMatchObject({ code: "INVALID_STATE" });
  });
});
