import { beforeAll, describe, expect, it } from "vitest";
import { Mtn, MtnDuplicateError, MtnError, MtnNoAnswerError } from "../src/index.js";
import { Mbongo, ReportError } from "../src/testing.js";

// Runs against a real Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary).
const url = process.env.MBONGO_URL;
const token = process.env.MBONGO_ADMIN_TOKEN;
const live = url && token ? describe : describe.skip;

let n = Math.floor(Math.random() * 9_000_000);
const phone = () => `24206${String(n++).padStart(7, "0")}`;

live("MTN against Mbongo", () => {
  const mb = new Mbongo({ url: url ?? "", token: token ?? "" });

  async function client(opts: { payouts?: boolean } = {}) {
    const partner = `p${Date.now()}${n++}`;
    const collection = await mb.mtn.createKeys("collection", { partner, providerCallbackHost: "localhost" });
    const disbursement = opts.payouts ? await mb.mtn.createKeys("disbursement", { partner }) : undefined;
    await mb.report.startRun({ operator: "mtn", client: collection.apiUser });
    if (disbursement) await mb.report.startRun({ operator: "mtn", client: disbursement.apiUser });
    const mtn = new Mtn({ mode: "mock", baseUrl: url!, collection, disbursement, timeoutMs: 3_000 });
    return { mtn, collection, disbursement };
  }

  async function payer(balance = 50_000) {
    const p = phone();
    await mb.createCustomer({ operator: "mtn", phone: p, currency: "XAF", balance });
    return p;
  }

  beforeAll(async () => {
    await mb.faults.clear();
  });

  it("gets paid once the payer approves, and the report finds nothing wrong", async () => {
    const { mtn, collection } = await client();
    const p = await payer();
    const { referenceId } = await mtn.collection.requestToPay({ amount: 1500, phone: p, externalId: "order-1" });
    expect((await mtn.collection.getStatus(referenceId)).status).toBe("PENDING");

    await mb.mtn.approve(collection.apiUser, referenceId);
    const s = await mtn.collection.waitFor(referenceId, { intervalMs: 100, timeoutMs: 5_000 });
    expect(s).toMatchObject({ referenceId, status: "SUCCESSFUL", amount: "1500", currency: "XAF", externalId: "order-1" });
    expect(s.financialTransactionId).toBeTruthy();

    await mb.report.expectClean({ operator: "mtn", client: collection.apiUser, warnings: true });
  });

  it("sees a refusal as FAILED with MTN's reason", async () => {
    const { mtn, collection } = await client();
    const p = await payer();
    const { referenceId } = await mtn.collection.requestToPay({ amount: 100, phone: p, externalId: "order-2" });
    await mb.mtn.refuse(collection.apiUser, referenceId);
    expect(await mtn.collection.getStatus(referenceId)).toMatchObject({ status: "FAILED", reason: "APPROVAL_REJECTED" });
  });

  it("answers balance and account holder checks", async () => {
    const { mtn } = await client();
    const p = await payer();
    expect(await mtn.collection.isActive(p)).toBe(true);
    expect(await mtn.collection.getBalance()).toMatchObject({ currency: "XAF" });
  });

  it("checks account holders with the disbursement keys too, and refuses other account types", async () => {
    const { mtn } = await client({ payouts: true });
    const p = await payer();
    expect(await mtn.disbursement.isActive(p)).toBe(true);
    expect(await mtn.disbursement.isActive("242069999999")).toBe(false);
    await expect(mtn.collection.isActive("a@b.cg", "email")).rejects.toMatchObject({ status: 400, code: "VALIDATION_ERROR" });
  });

  it("makes a sandbox API user and key with the subscription key, then gets a token with them", async () => {
    const { subscriptionKey } = await mb.mtn.createSubscription("collection");
    const mtn = new Mtn({ mode: "mock", baseUrl: url!, targetEnvironment: "sandbox", timeoutMs: 3_000 });
    const { apiUser } = await mtn.createApiUser({ subscriptionKey, providerCallbackHost: "example.com" });
    const { apiKey } = await mtn.createApiKey(subscriptionKey, apiUser);
    expect(await mtn.getApiUser(subscriptionKey, apiUser))
      .toEqual({ providerCallbackHost: "example.com", targetEnvironment: "sandbox" });
    await expect(mtn.createApiUser({ subscriptionKey, providerCallbackHost: "example.com", referenceId: apiUser }))
      .rejects.toBeInstanceOf(MtnDuplicateError);
    await expect(mtn.getApiUser("wrong-key", apiUser)).rejects.toBeInstanceOf(MtnError);

    const paid = new Mtn({ mode: "mock", baseUrl: url!, targetEnvironment: "sandbox", timeoutMs: 3_000,
      collection: { subscriptionKey, apiUser, apiKey } });
    expect(await paid.collection.getBalance()).toMatchObject({ currency: "EUR" });
  });

  it("pays out and refunds", async () => {
    const { mtn, collection, disbursement } = await client({ payouts: true });
    const p = await payer();
    await mb.mtn.fund(disbursement!.apiUser, 100_000);

    const t = await mtn.disbursement.transfer({ amount: 2000, phone: p, externalId: "payout-1" });
    expect((await mtn.disbursement.waitFor("transfer", t.referenceId, { intervalMs: 100, timeoutMs: 5_000 })).status)
      .toBe("SUCCESSFUL");

    const pay = await mtn.collection.requestToPay({ amount: 3000, phone: p, externalId: "order-3" });
    await mb.mtn.approve(collection.apiUser, pay.referenceId);
    expect((await mtn.collection.getStatus(pay.referenceId)).status).toBe("SUCCESSFUL");
    const r = await mtn.disbursement.refund({ amount: 3000, referenceIdToRefund: pay.referenceId, externalId: "refund-1" });
    expect((await mtn.disbursement.waitFor("refund", r.referenceId, { intervalMs: 100, timeoutMs: 5_000 })).status)
      .toBe("SUCCESSFUL");
  });

  it("gets a new token by itself when MTN revokes the one it has", async () => {
    const { mtn, collection } = await client();
    const p = await payer();
    await mtn.collection.requestToPay({ amount: 100, phone: p, externalId: "warm-up" });
    await mb.faults.add({ operator: "mtn", client: collection.apiUser, operation: "requesttopay", fault: "token_revoked" });
    const { referenceId } = await mtn.collection.requestToPay({ amount: 100, phone: p, externalId: "order-4" });
    expect((await mtn.collection.getStatus(referenceId)).status).toBe("PENDING");
  });

  it("recovers a lost answer with the same reference, as the report wants", async () => {
    const { mtn, collection } = await client();
    const p = await payer();
    await mb.faults.add({ operator: "mtn", client: collection.apiUser, operation: "requesttopay", fault: "answer_lost" });

    const err = await mtn.collection.requestToPay({ amount: 700, phone: p, externalId: "order-5" }).catch((e) => e);
    expect(err).toBeInstanceOf(MtnNoAnswerError);
    // The request was saved before the connection dropped: its status says so, and no second one is sent.
    const s = await mtn.collection.getStatus((err as MtnNoAnswerError).referenceId);
    expect(s).toMatchObject({ status: "PENDING", externalId: "order-5" });

    await mb.mtn.approve(collection.apiUser, s.referenceId);
    expect((await mtn.collection.getStatus(s.referenceId)).status).toBe("SUCCESSFUL");
    await mb.report.expectClean({ operator: "mtn", client: collection.apiUser });
  });

  it("is caught by the report when an app sends a lost payment again under a new reference", async () => {
    const { mtn, collection } = await client();
    const p = await payer();
    await mb.faults.add({ operator: "mtn", client: collection.apiUser, operation: "requesttopay", fault: "answer_lost" });
    await mtn.collection.requestToPay({ amount: 700, phone: p, externalId: "order-6" }).catch(() => undefined);
    const again = await mtn.collection.requestToPay({ amount: 700, phone: p, externalId: "order-6" });
    await mtn.collection.getStatus(again.referenceId);

    const err = await mb.report.expectClean({ operator: "mtn", client: collection.apiUser }).catch((e) => e);
    expect(err).toBeInstanceOf(ReportError);
    expect((err as ReportError).report.clients[0]!.findings.map((f) => f.check)).toContain("lost_answer_new_reference");
  });

  it("reports MTN's own error for a payment Mbongo refuses", async () => {
    const { mtn } = await client();
    const p = await payer();
    const err = await mtn.collection.requestToPay({ amount: 100, phone: p, externalId: "x", currency: "USD" })
      .catch((e) => e);
    expect(err).toBeInstanceOf(MtnError);
    expect(err).toMatchObject({ status: 500, code: "INVALID_CURRENCY" });
  });
});
