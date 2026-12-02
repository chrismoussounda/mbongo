# mbongo (Node SDK)

An MTN MoMo client for Node that runs the same code against three targets:

| mode | calls | currency |
| --- | --- | --- |
| `mock` | [Mbongo](https://github.com/chrismoussounda/mbongo), the MTN and Airtel mock (your URL) | XAF, or EUR for a `sandbox` API user |
| `sandbox` | MTN's sandbox, `https://sandbox.momodeveloper.mtn.com`, environment `sandbox` | EUR |
| `live` | MTN Congo, `https://momoapi.momo.africa`, environment `mtncongo` | XAF |

Only the options change between modes. An app built on the mock goes live with new keys, not a new integration.
Airtel Money Congo comes next, in the same package.

Node 20 or later. No runtime dependencies. ESM and CommonJS, with types.

```sh
npm install mbongo
```

## Quick start

```ts
import { Mtn } from "mbongo";

const mtn = new Mtn({
  mode: "mock",                      // "sandbox" or "live" later
  baseUrl: "http://localhost:8080",  // mock mode only
  collection: {
    subscriptionKey: process.env.MTN_COLLECTION_KEY!,
    apiUser: process.env.MTN_API_USER!,
    apiKey: process.env.MTN_API_KEY!,
  },
  callbackUrl: "https://example.com/momo/callback",
});

const { referenceId } = await mtn.collection.requestToPay({
  amount: 1500,
  phone: "242061234567",
  externalId: "order-42",
});
// Save referenceId with the order before anything else.

const status = await mtn.collection.waitFor(referenceId); // or wait for your callback
if (status.status === "SUCCESSFUL") {
  // deliver
} else if (status.status === "FAILED") {
  console.log(status.reason); // APPROVAL_REJECTED, EXPIRED, NOT_ENOUGH_FUNDS...
}
```

`requestToPay` resolves once MTN has accepted the request (HTTP 202), not once the customer has paid. The customer
approves on their phone; follow the payment with `getStatus`, `waitFor` or your callback.

### Options

| option | default |
| --- | --- |
| `mode` | required: `"mock"`, `"sandbox"` or `"live"` |
| `baseUrl` | required in mock mode; MTN's URL for the mode otherwise |
| `targetEnvironment` | `sandbox` in sandbox mode, `mtncongo` otherwise; in mock mode, the one the API user was made with |
| `currency` | `EUR` for the `sandbox` environment, `XAF` otherwise |
| `collection`, `disbursement` | `{ subscriptionKey, apiUser, apiKey }` for each product you use |
| `callbackUrl` | sent as `X-Callback-Url`; its host must be the API user's `providerCallbackHost` |
| `timeoutMs` | 30000 per call |
| `fetch` | `globalThis.fetch` |

### Calls

Collection (asking customers to pay):

- `requestToPay({ amount, phone, externalId, currency?, payerMessage?, payeeNote?, referenceId?, callbackUrl? })`
- `getStatus(referenceId)`, `waitFor(referenceId, { timeoutMs?, intervalMs? })`
- `getBalance()`, `isActive(phone)` (MTN's sandbox environment does not answer it)

Disbursement (payouts; nobody approves them):

- `transfer(input)`, `deposit(input)`: same input as `requestToPay`, `phone` is the payee
- `refund({ amount, referenceIdToRefund, externalId, ... })`: pays back a successful request to pay
- `getStatus(kind, referenceId)`, `waitFor(kind, referenceId)` with `kind` `"transfer"`, `"deposit"` or `"refund"`
- `getBalance()`

Tokens are asked for you, kept until a minute before they expire, and asked again once if MTN refuses one.

## Retries: keep the reference

A request to pay or a payout can reach MTN even when its answer does not reach you. Sending it again under a
new reference can charge or pay twice. The SDK makes a UUID v4 `referenceId` for each call unless you give one:

- `MtnNoAnswerError` (timeout or network error) or an `MtnError` with `outcomeUnknown` (a 5xx): ask
  `getStatus` with the same `referenceId`. If MTN does not know it (404), send again **with the same
  `referenceId`**, never a new one. If that gets the same error again, stop: MTN refused the call. It answers
  some refusals with a 500, such as `INVALID_CURRENCY`.
- `MtnDuplicateError` (409): the reference was used before, so the payment exists. Ask its status.
- Any other `MtnError` (4xx): MTN refused the call. `status`, `code` and `body` say why.

`externalId` is your own id. MTN does not refuse a repeat of it, so it does not protect you against double payments.

## Callbacks

MTN sends the callback as a PUT to the `callbackUrl` of the call. The body may not hold the reference, so put it
in the URL. MTN does not sign callbacks: anyone can send one, so confirm with `getStatus` before delivering:

```ts
import { randomUUID } from "node:crypto";
import { parseMtnCallback } from "mbongo";

const referenceId = randomUUID(); // save it with the order before the call
await mtn.collection.requestToPay({
  amount: 1500, phone: "242061234567", externalId: "order-42", referenceId,
  callbackUrl: `https://example.com/momo/callback/${referenceId}`,
});

app.put("/momo/callback/:ref", express.json(), async (req, res) => {
  res.sendStatus(200);
  const cb = parseMtnCallback(req.body, req.params.ref);
  const confirmed = await mtn.collection.getStatus(cb.referenceId);
  // act on confirmed.status, once per referenceId
});
```

Callbacks can arrive late, twice or not at all, so keep polling for payments still pending.

## Testing with Mbongo: `mbongo/testing`

`mbongo/testing` drives Mbongo itself: keys, customer wallets, the customer's answer, faults and the report of
your integration's mistakes. It works in mock mode only. Start Mbongo with an admin token:

```sh
docker run --rm -p 8080:8080 -e MBONGO_ADMIN_TOKEN=dev-admin ghcr.io/chrismoussounda/mbongo:latest
```

```ts
import { Mtn } from "mbongo";
import { Mbongo } from "mbongo/testing";

const mb = new Mbongo({ url: "http://localhost:8080", token: "dev-admin" });

const keys = await mb.mtn.createKeys("collection", { providerCallbackHost: "localhost" });
await mb.createCustomer({ operator: "mtn", phone: "242061234567", currency: "XAF", balance: 50_000 });
await mb.report.startRun({ operator: "mtn", client: keys.apiUser });

const mtn = new Mtn({ mode: "mock", baseUrl: mb.url, collection: keys });
const { referenceId } = await mtn.collection.requestToPay({ amount: 1500, phone: "242061234567", externalId: "o-1" });

await mb.mtn.approve(keys.apiUser, referenceId);   // the customer approves; or mb.mtn.refuse(...)
await mtn.collection.waitFor(referenceId);           // SUCCESSFUL

// Throws a ReportError listing your integration's mistakes, such as a payment whose
// status was never asked or a retry under a new reference.
await mb.report.expectClean({ operator: "mtn", client: keys.apiUser });
```

Faults make Mbongo fail the way MTN does, so you can test your retries:

```ts
// The next request to pay is made, but its answer is lost: requestToPay throws MtnNoAnswerError.
await mb.faults.add({ operator: "mtn", fault: "answer_lost", client: keys.apiUser, operation: "requesttopay" });
```

Faults: `answer_lost`, `error_after_money`, `slow`, `rate_limited`, `maintenance`, `token_revoked`, `stuck`,
`ambiguous`, `callback_never`, `callback_twice`, `callback_late`, `callback_before_answer`, described in
[docs/faults.md](https://github.com/chrismoussounda/mbongo/blob/main/docs/faults.md). The full admin API is in
[docs/openapi.json](https://github.com/chrismoussounda/mbongo/blob/main/docs/openapi.json).

## Going to sandbox, then live

1. `mode: "sandbox"`, with the keys from [MTN's developer portal](https://momodeveloper.mtn.com) (an API user
   made through `/v1_0/apiuser`). Amounts are in EUR. Test numbers: `46733123450` fails with
   `INTERNAL_PROCESSING_ERROR`, `46733123451` `APPROVAL_REJECTED`, `46733123452` `EXPIRED`, `46733123454` stays
   `CREATED`, other numbers stay `PENDING`. The sandbox does not answer `isActive`, and sometimes not
   `getBalance` (500 or 503).
2. `mode: "live"`, with the keys MTN Congo gives you. Nothing else changes.

## Develop

```sh
npm ci
npm run typecheck
npm run build
npm test   # unit tests; set MBONGO_URL and MBONGO_ADMIN_TOKEN to run the tests against a running Mbongo too
```

## License

MIT
