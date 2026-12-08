import { randomUUID } from "node:crypto";
import { createServer, type IncomingHttpHeaders, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { Pawapay, PawapayDuplicateError, PawapayError, parsePawapayCallback } from "../src/index.js";

// Runs against a real Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary).
const url = process.env.MBONGO_URL;
const token = process.env.MBONGO_ADMIN_TOKEN;
const live = url && token ? describe : describe.skip;

const fast = { intervalMs: 100, timeoutMs: 5_000 };

interface Received {
  headers: IncomingHttpHeaders;
  rawBody: Buffer;
}

async function admin(method: string, path: string, body?: unknown): Promise<Response> {
  const res = await fetch(`${url}${path}`, {
    method,
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${await res.text()}`);
  return res;
}

live("Pawapay against Mbongo", () => {
  const callbacks: Received[] = [];
  let server: Server;
  let callbackUrl = "";

  async function client(signedCallbacks = true) {
    const res = await admin("POST", "/_mbongo/pawapay/accounts", { name: "Acme Shop", callbackUrl, signedCallbacks });
    const account = (await res.json()) as { id: string; token: string };
    const pawapay = new Pawapay({ mode: "mock", baseUrl: url!, apiToken: account.token, callbackUrl, timeoutMs: 3_000 });
    return { pawapay, account };
  }

  async function callbackFor(depositId: string): Promise<Received> {
    const end = Date.now() + 5_000;
    while (Date.now() < end) {
      const got = callbacks.find((c) => parsePawapayCallback(c.rawBody.toString()).depositId === depositId);
      if (got) return got;
      await new Promise((r) => setTimeout(r, 50));
    }
    throw new Error(`no callback for ${depositId}`);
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
    await admin("POST", "/_mbongo/customers", { operator: "mtn", phone, currency: "XAF", balance: "50000" });
    const { depositId } = await pawapay.deposit({ amount: "1500", phone });
    expect((await pawapay.getDeposit(depositId)).status).toBe("PROCESSING");

    await admin("POST", `/_mbongo/pawapay/${account.id}/deposits/${depositId}/approve`);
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
});
