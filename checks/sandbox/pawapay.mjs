// Runs the Node SDK's pawaPay client against pawaPay's sandbox and fails on any answer the SDK does not expect:
// deposits, payouts, refunds and wallet balances. Payouts and refunds are paid from the sandbox wallet.
//
// Needs PAWAPAY_API_TOKEN (a sandbox token), or PAWAPAY_SANDBOX_ENV naming a file that holds it. The token is
// never printed. Build the SDK first: npm run build in sdks/node. Run: node checks/sandbox/pawapay.mjs
//
// Callbacks too, with PAWAPAY_CALLBACK_URL: the public URL set as the deposit callback URL in pawaPay's
// dashboard (a tunnel such as `cloudflared tunnel --url http://localhost:8787`), forwarding to a server this
// script starts on PAWAPAY_CALLBACK_PORT (8787). It then checks every final deposit gets a callback the SDK reads,
// with a good signature when signed callbacks are on, and that resendDepositCallback sends one again. Payout and
// refund callbacks are not checked here: they have their own URLs in the dashboard.
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import {
  parsePawapayCallback, Pawapay, PawapayDuplicateError, PawapayError,
} from "../../sdks/node/dist/index.js";

function token() {
  if (process.env.PAWAPAY_API_TOKEN) return process.env.PAWAPAY_API_TOKEN;
  const file = process.env.PAWAPAY_SANDBOX_ENV;
  if (!file) throw new Error("set PAWAPAY_API_TOKEN or PAWAPAY_SANDBOX_ENV");
  const m = /^PAWAPAY_API_TOKEN=(.+)$/m.exec(readFileSync(file, "utf8"));
  if (!m) throw new Error(`no PAWAPAY_API_TOKEN in ${file}`);
  return m[1].trim().replace(/^"|"$/g, "");
}

const callbackUrl = process.env.PAWAPAY_CALLBACK_URL;
const p = new Pawapay({ mode: "sandbox", apiToken: token(), callbackUrl });

// depositId -> callbacks received, each as the SDK reads it.
const callbacks = new Map();
let server;
if (callbackUrl) {
  server = createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", async () => {
      res.writeHead(200).end();
      const rawBody = Buffer.concat(chunks);
      const seen = { path: req.url, headers: Object.keys(req.headers).sort().join(",") };
      try {
        seen.verified = await p.verifyCallback({ method: req.method, headers: req.headers, rawBody });
        seen.deposit = parsePawapayCallback(rawBody.toString());
      } catch (err) {
        seen.error = err instanceof Error ? err.message : String(err);
      }
      const id = seen.deposit?.depositId ?? "?";
      callbacks.set(id, [...(callbacks.get(id) ?? []), seen]);
    });
  });
  await new Promise((r) => server.listen(Number(process.env.PAWAPAY_CALLBACK_PORT ?? 8787), r));
}
async function callbackFor(depositId, count = 1, timeoutMs = 90_000) {
  const end = Date.now() + timeoutMs;
  while (Date.now() < end) {
    const got = callbacks.get(depositId) ?? [];
    if (got.length >= count) return got[count - 1];
    await new Promise((r) => setTimeout(r, 1_000));
  }
  throw new Error(`no callback #${count} for ${depositId} in ${timeoutMs / 1000} s`);
}
let signedCallbacks = false;
const results = [];
async function check(name, fn) {
  try {
    const detail = await fn();
    results.push([true, name, detail ?? ""]);
  } catch (err) {
    results.push([false, name, err instanceof Error ? err.message : String(err)]);
  }
}
function expect(cond, what) {
  if (!cond) throw new Error(what);
}

const AMOUNT = process.env.PAWAPAY_AMOUNT ?? "100";
const CASES = [
  ["242063456789", "COMPLETED", undefined],
  ["242063456029", "FAILED", "PAYER_NOT_FOUND"],
  ["242063456039", "FAILED", "PAYMENT_NOT_APPROVED"],
  ["242063456049", "FAILED", "INSUFFICIENT_BALANCE"],
  ["242063456069", "FAILED", "UNSPECIFIED_FAILURE"],
  ["242053456789", "COMPLETED", undefined],
  ["242053456039", "FAILED", "PAYMENT_NOT_APPROVED"],
  ["242053456049", "FAILED", "INSUFFICIENT_BALANCE"],
  ["242053456069", "FAILED", "UNSPECIFIED_FAILURE"],
];

await check("active-conf COG DEPOSIT", async () => {
  const conf = await p.activeConf({ country: "COG", operationType: "DEPOSIT" });
  signedCallbacks = conf.signatureConfiguration?.signedCallbacks === true;
  const cog = conf.countries?.find((c) => c.country === "COG");
  expect(cog, "no COG in active-conf");
  return (cog.providers ?? []).map((pr) => {
    const dep = pr.currencies?.find((c) => c.currency === "XAF")?.operationTypes?.DEPOSIT ?? {};
    expect(dep.minAmount !== undefined && dep.maxAmount !== undefined, `no minAmount/maxAmount for ${pr.provider}`);
    return `${pr.provider} ${dep.status} min=${dep.minAmount} max=${dep.maxAmount} decimals=${dep.decimalsInAmount}`;
  }).join("; ");
});

for (const [phone, want] of [["+242 06 345 6789", "MTN_MOMO_COG"], ["242 05 345 6789", "AIRTEL_COG"]]) {
  await check(`predict-provider ${phone}`, async () => {
    const r = await p.predictProvider(phone);
    expect(r.provider === want, `got ${r.provider}`);
    return `${r.provider} ${r.phoneNumber}`;
  });
}

await check("NOT_FOUND for an unknown depositId", async () => {
  const d = await p.getDeposit(randomUUID());
  expect(d.status === "NOT_FOUND", `got ${d.status}`);
});

const finals = [];
await Promise.all(CASES.map(([phone, want, code]) => check(`${phone} -> ${want}${code ? ` ${code}` : ""}`, async () => {
  const { depositId } = await p.deposit({ amount: AMOUNT, phone, clientReferenceId: "mbongo-check" });
  const d = await p.waitForDeposit(depositId, { timeoutMs: 120_000, intervalMs: 3_000 });
  expect(d.status === want, `got ${d.status} ${d.failureReason?.failureCode ?? ""}`);
  if (code) expect(d.failureReason?.failureCode === code, `got ${d.failureReason?.failureCode}`);
  expect(d.clientReferenceId === "mbongo-check", `clientReferenceId came back as ${d.clientReferenceId}`);
  finals.push(d);
  return depositId;
})));

await check("customerMessage and metadata come back", async () => {
  const { depositId } = await p.deposit({ amount: AMOUNT, phone: "242063456789", customerMessage: "Mbongo check 42",
    metadata: [{ orderId: "o-42" }, { email: "payer@example.com", isPII: true }] });
  const d = await p.waitForDeposit(depositId, { timeoutMs: 120_000, intervalMs: 3_000 });
  expect(d.customerMessage === "Mbongo check 42", `customerMessage came back as ${d.customerMessage}`);
  expect(JSON.stringify(d.metadata ?? {}).includes("o-42"), `metadata came back as ${JSON.stringify(d.metadata)}`);
  return `metadata ${JSON.stringify(d.metadata)}`;
});

await check("customerMessage too short -> refused, not unknown", async () => {
  const err = await p.deposit({ amount: AMOUNT, phone: "242063456789", customerMessage: "ab" }).catch((e) => e);
  expect(err instanceof PawapayError && !err.outcomeUnknown, `got ${err}`);
  return `${err.status} ${err.code}`;
});

if (callbackUrl) {
  await Promise.all(finals.map((d) => check(`callback ${d.status} ${d.depositId}`, async () => {
    const cb = await callbackFor(d.depositId);
    expect(!cb.error, cb.error);
    expect(cb.deposit.status === d.status, `callback says ${cb.deposit.status}`);
    expect(cb.deposit.failureReason?.failureCode === d.failureReason?.failureCode,
      `callback failure ${cb.deposit.failureReason?.failureCode}`);
    expect(cb.verified === (signedCallbacks ? true : null), `verifyCallback gave ${cb.verified}, signedCallbacks ${signedCallbacks}, headers ${cb.headers}`);
    return `verified=${cb.verified} path=${cb.path}`;
  })));

  await check("resendDepositCallback sends it again", async () => {
    const d = finals.find((x) => x.status === "COMPLETED");
    expect(d, "no completed deposit to resend");
    await p.resendDepositCallback(d.depositId);
    const cb = await callbackFor(d.depositId, 2);
    expect(cb.deposit?.status === "COMPLETED" && cb.verified === (signedCallbacks ? true : null),
      `got ${JSON.stringify({ status: cb.deposit?.status, verified: cb.verified, error: cb.error })}`);
  });

  await check("resendDepositCallback of an unknown deposit -> refused", async () => {
    const err = await p.resendDepositCallback(randomUUID()).catch((e) => e);
    expect(err instanceof PawapayError, `got ${err}`);
    return `${err.status} ${err.code}`;
  });

  await check("every callback received is one the SDK reads", async () => {
    const strays = [...callbacks.keys()].filter((id) => id === "?");
    expect(strays.length === 0, `${strays.length} callbacks the SDK could not read: ${JSON.stringify(callbacks.get("?"))}`);
  });
}

await check("242063456129 stays not final", async () => {
  const { depositId } = await p.deposit({ amount: AMOUNT, phone: "242063456129" });
  const d = await p.waitForDeposit(depositId, { timeoutMs: 20_000, intervalMs: 3_000 });
  expect(d.status !== "COMPLETED" && d.status !== "FAILED", `got ${d.status}`);
  return d.status;
});

await check("same depositId twice -> DUPLICATE_IGNORED", async () => {
  const depositId = randomUUID();
  await p.deposit({ depositId, amount: AMOUNT, phone: "242063456789" });
  const err = await p.deposit({ depositId, amount: AMOUNT, phone: "242063456789" }).catch((e) => e);
  expect(err instanceof PawapayDuplicateError, `got ${err}`);
});

await check("amount over the limit -> REJECTED AMOUNT_OUT_OF_BOUNDS", async () => {
  const err = await p.deposit({ amount: "100000000", phone: "242063456789" }).catch((e) => e);
  expect(err instanceof PawapayError && !err.outcomeUnknown && err.code === "AMOUNT_OUT_OF_BOUNDS", `got ${err}`);
  return `${err.status} ${err.code}`;
});

await check("wallet balance for COG in XAF", async () => {
  const b = await p.walletBalances({ country: "COG" });
  expect(b.length > 0 && b.every((x) => x.country === "COG"), `got ${JSON.stringify(b)}`);
  expect(b.some((x) => x.currency === "XAF"), `no XAF wallet in ${JSON.stringify(b)}`);
  return b.map((x) => `${x.balance} ${x.currency} provider=${JSON.stringify(x.provider)}`).join("; ");
});

const PAYOUT_CASES = [
  ["242063456789", "COMPLETED", undefined],
  ["242053456789", "COMPLETED", undefined],
  ["242063456089", "FAILED", "RECIPIENT_NOT_FOUND"],
  ["242053456119", "FAILED", "UNSPECIFIED_FAILURE"],
];
const payouts = [];
await Promise.all(PAYOUT_CASES.map(([phone, want, code]) => check(`payout ${phone} -> ${want}${code ? ` ${code}` : ""}`, async () => {
  const { payoutId } = await p.payout({ amount: AMOUNT, phone, clientReferenceId: "mbongo-check" });
  const o = await p.waitForPayout(payoutId, { timeoutMs: 120_000, intervalMs: 3_000 });
  expect(o.status === want, `got ${o.status} ${o.failureReason?.failureCode ?? ""}`);
  if (code) expect(o.failureReason?.failureCode === code, `got ${o.failureReason?.failureCode}`);
  expect(o.clientReferenceId === "mbongo-check", `clientReferenceId came back as ${o.clientReferenceId}`);
  payouts.push(o);
  return payoutId;
})));

await check("NOT_FOUND for an unknown payoutId and refundId", async () => {
  const o = await p.getPayout(randomUUID());
  const r = await p.getRefund(randomUUID());
  expect(o.status === "NOT_FOUND" && r.status === "NOT_FOUND", `got ${o.status} ${r.status}`);
});

await check("same payoutId twice -> DUPLICATE_IGNORED", async () => {
  const payoutId = randomUUID();
  await p.payout({ payoutId, amount: AMOUNT, phone: "242063456789" });
  const err = await p.payout({ payoutId, amount: AMOUNT, phone: "242063456789" }).catch((e) => e);
  expect(err instanceof PawapayDuplicateError, `got ${err}`);
});

await check("bulk payout answers each item, in order", async () => {
  const r = await p.payouts([{ amount: AMOUNT, phone: "242063456789" },
    { amount: AMOUNT, phone: "242063456789", customerMessage: "ab" }]);
  expect(r.length === 2 && r[0].status === "ACCEPTED" && r[1].status === "REJECTED",
    `got ${JSON.stringify(r.map((x) => x.status))}`);
  return `${r[0].status}, ${r[1].status} ${r[1].failureReason?.failureCode}`;
});

await check("payout: resend callback of a final one, fail-enqueued refused", async () => {
  const o = payouts.find((x) => x.status === "COMPLETED");
  expect(o, "no completed payout");
  await p.resendPayoutCallback(o.payoutId);
  const err = await p.failEnqueuedPayout(o.payoutId).catch((e) => e);
  expect(err instanceof PawapayError && err.code === "INVALID_STATE", `got ${err}`);
  return `${err.status} ${err.code}`;
});

await check("refund part of a completed deposit, then more than is left -> INVALID_AMOUNT", async () => {
  const d = finals.find((x) => x.status === "COMPLETED");
  expect(d, "no completed deposit");
  const part = String(Math.max(1, Math.floor(Number(d.amount) / 2)));
  const { refundId } = await p.refund({ depositId: d.depositId, amount: part, clientReferenceId: "mbongo-check" });
  const r = await p.waitForRefund(refundId, { timeoutMs: 120_000, intervalMs: 3_000 });
  expect(r.status === "COMPLETED", `got ${r.status} ${r.failureReason?.failureCode ?? ""}`);
  await p.resendRefundCallback(refundId);
  const failed = await p.failEnqueuedRefund(refundId).catch((e) => e);
  expect(failed instanceof PawapayError && failed.code === "INVALID_STATE", `fail-enqueued gave ${failed}`);
  const err = await p.refund({ depositId: d.depositId, amount: d.amount }).catch((e) => e);
  expect(err instanceof PawapayError && !err.outcomeUnknown && err.code === "INVALID_AMOUNT", `got ${err}`);
  return `${part} of ${d.amount}: ${r.status}; then ${err.code}`;
});

await check("refund of an unknown deposit -> DEPOSIT_NOT_FOUND", async () => {
  const err = await p.refund({ depositId: randomUUID(), amount: AMOUNT }).catch((e) => e);
  expect(err instanceof PawapayError && err.code === "DEPOSIT_NOT_FOUND", `got ${err}`);
});

await check("bad token -> 401/403", async () => {
  const bad = new Pawapay({ mode: "sandbox", apiToken: "not-a-token" });
  const err = await bad.getDeposit(randomUUID()).catch((e) => e);
  expect(err instanceof PawapayError && (err.status === 401 || err.status === 403), `got ${err}`);
  return `${err.status} ${err.code}`;
});

server?.close();
for (const [ok, name, detail] of results) console.log(`${ok ? "ok  " : "FAIL"} ${name}${detail ? `: ${detail}` : ""}`);
const failed = results.filter((r) => !r[0]).length;
console.log(`${results.length - failed}/${results.length} passed${callbackUrl ? "" : " (no callbacks: PAWAPAY_CALLBACK_URL not set)"}; signedCallbacks=${signedCallbacks}`);
process.exit(failed ? 1 : 0);
