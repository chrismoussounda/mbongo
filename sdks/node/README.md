# mbongo (Node SDK)

MTN MoMo, Airtel Money Congo and pawaPay clients for Node that run the same code against three targets:

| mode | MTN | Airtel | pawaPay |
| --- | --- | --- | --- |
| `mock` | [Mbongo](https://github.com/chrismoussounda/mbongo), the MTN, Airtel and pawaPay mock (your URL); XAF, or EUR for a `sandbox` API user | Mbongo (your URL) | Mbongo (your URL), with an account made through its admin API |
| `sandbox` | `https://sandbox.momodeveloper.mtn.com`, environment `sandbox`, EUR | Airtel's staging, `https://openapiuat.airtel.cg` | `https://api.sandbox.pawapay.io` |
| `live` | MTN Congo, `https://momoapi.momo.africa`, environment `mtncongo`, XAF | `https://openapi.airtel.cg` | `https://api.pawapay.io` |

Only the options change between modes. An app built on the mock goes live with new keys, not a new integration.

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
- `getStatus(referenceId)`, `waitFor(referenceId, { timeoutMs?, intervalMs? })`: `waitFor` keeps asking through
  `PENDING`, `CREATED` and lost, 5xx, 408, 429 or unreadable answers, until a final status or the time is up
- `getBalance()`, `isActive(id, type?)`: whether the account holder is active; `type` is `"msisdn"` (the default,
  `242061234567`), `"email"` or `"party_code"`. MTN's sandbox environment does not answer it; Mbongo answers numbers only

Disbursement (payouts; nobody approves them):

- `transfer(input)`, `deposit(input)`: same input as `requestToPay`, `phone` is the payee
- `refund({ amount, referenceIdToRefund, externalId, ... })`: pays back a successful request to pay
- `getStatus(kind, referenceId)`, `waitFor(kind, referenceId, { timeoutMs?, intervalMs? })` (asks again as for
  collection) with `kind` `"transfer"`, `"deposit"` or `"refund"`
- `getBalance()`, `isActive(id, type?)` as for collection

Tokens are asked for you, kept until a minute before they expire, and asked again once if MTN refuses one. A
failed token call comes before anything is sent: its `MtnError` never has `outcomeUnknown`, and a token call
with no answer throws fetch's own error (`TypeError`, `TimeoutError`), not `MtnNoAnswerError`.

Sandbox API users (MTN's sandbox, or Mbongo's `sandbox` environment; in production MTN's partner portal makes
them), with a subscription key only:

```ts
const mtn = new Mtn({ mode: "sandbox" });
const { apiUser } = await mtn.createApiUser({ subscriptionKey, providerCallbackHost: "example.com" });
const { apiKey } = await mtn.createApiKey(subscriptionKey, apiUser);
await mtn.getApiUser(subscriptionKey, apiUser); // { providerCallbackHost, targetEnvironment }
```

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
  try {
    const cb = parseMtnCallback(req.body, req.params.ref); // throws on a body that is not a callback
    const confirmed = await mtn.collection.getStatus(cb.referenceId);
    // act on confirmed.status, once per referenceId
  } catch (err) {
    console.warn("MTN callback refused", err); // the status poll still catches the payment
  }
});
```

Callbacks can arrive late, twice or not at all, so keep polling for payments still pending.

## Airtel Money Congo

```ts
import { Airtel } from "mbongo";

const airtel = new Airtel({
  mode: "mock",                      // "sandbox" or "live" later
  baseUrl: "http://localhost:8080",  // mock mode only
  clientId: process.env.AIRTEL_CLIENT_ID!,
  clientSecret: process.env.AIRTEL_CLIENT_SECRET!,
  pin: process.env.AIRTEL_PIN,       // only for disbursements and cash-in
});

const { id } = await airtel.collect({ amount: 1500, phone: "051234567", reference: "order 42" });
// Save id with the order before anything else.

const s = await airtel.waitForPayment(id); // or wait for your callback
if (s.status === "TS") {
  // deliver; keep s.airtelMoneyId to refund
}
```

`collect` sends the USSD prompt and resolves once Airtel has taken it, not once paid. Statuses: `TIP` in
progress, `TS` paid, `TF` failed, `TE` expired, `TA` ambiguous. `TA` is not a failure: ask again later.
`waitForPayment` keeps asking through `TIP`, `TA` and lost or 5xx answers, until a final status or the time is up.

| option | default |
| --- | --- |
| `mode`, `baseUrl`, `timeoutMs`, `fetch` | as for MTN |
| `clientId`, `clientSecret` | required: the app's keys |
| `pin` | the app's PIN, for disbursements and cash-in; encrypted before it is sent |
| `publicKey` | Airtel's RSA key in Base64, as the portal shows it; asked from Airtel when not given |
| `country`, `currency` | `CG`, `XAF` |

Calls: `collect`, `getPayment(id)`, `waitForPayment(id, { timeoutMs?, intervalMs? })`, `refund(airtelMoneyId)`
(full amount, once), `disburse({ amount, phone, reference, id? })` (resolves to the status, like `cashIn`;
give its `id` to `getDisbursement`), `getDisbursement(id)`,
`waitForDisbursement(id)`, `getBalance()`, `getUser(phone)` (KYC: names, grade, `isBarred`, `registrationStatus`;
an unknown number throws `AirtelError`). Numbers are sent national, without 242 or 00242: `+242 05 123 4567` becomes
`051234567` (`airtelNumber`); a number with no digits throws before any call. Tokens last three minutes; they are
renewed for you.

`cashIn({ amount, phone, reference, id? })` pays the customer from the app's wallet (needs the PIN);
`cashOut(...)`, same input, takes from the customer's wallet with no prompt documented. Both answer with the
status: `TS` once Airtel's code says paid, otherwise the status as Airtel gives it. Ask it later with
`getPayment(id)`, like a collection's. A short customer throws `AirtelError` with code `DP01000001007`.

Retries work as for MTN, with your transaction `id` in place of the reference: on `AirtelNoAnswerError` or an
`AirtelError` with `outcomeUnknown` (5xx, 408, an ambiguous `…00` code, `ROUTER117`, a 200 with no code), ask
the status of the same `id`. `AirtelDuplicateError` means the id was used before (disbursements, cash-in, cash-out). Airtel's docs give
no duplicate code for collections: a reused collection id comes back as a plain `AirtelError`, so ask
`getPayment` for that id before anything else. Refusals come as HTTP 200 with Airtel's code in `code`, such as
`DP00800001010` (unknown number) or `ROUTER115` (wrong PIN). On `ROUTER116` (PIN encrypted with another key),
the SDK fetches Airtel's key again and sends once more with the same id, unless you gave `publicKey`.

Refunds have no status call. On `AirtelNoAnswerError` from `refund`, check your balance before sending it again:
Mbongo refuses a second refund of one payment, but Airtel's docs don't say whether Airtel does.

Airtel posts callbacks to the one URL set in the app's settings. With a callback key there, check the `hash`.
Give the body as the text received, so the hash is checked on the bytes Airtel sent:

```ts
import { parseAirtelCallback } from "mbongo";

app.post("/airtel/callback", express.text({ type: "*/*" }), async (req, res) => {
  res.sendStatus(200);
  try {
    // Throws if the hash is wrong, or if the body has a hash and the key is missing or empty.
    const cb = parseAirtelCallback(req.body, process.env.AIRTEL_CALLBACK_KEY);
    const confirmed = await airtel.getPayment(cb.id);
    // act on confirmed.status, once per id
  } catch (err) {
    console.warn("Airtel callback refused", err); // the status poll still catches the payment
  }
});
```

Airtel's docs don't say which bytes the hash covers; the SDK follows Mbongo (the `transaction` object). Without a
key and a hash, anyone can send a callback: confirm with `getPayment` before delivering.

## pawaPay

`Pawapay` calls pawaPay's merchant API v2: one API token for MTN and Airtel Congo (and pawaPay's other
countries), for deposits, payouts and refunds.

| mode | URL |
| --- | --- |
| `mock` | Mbongo (your URL), with the token of an account made through its admin API |
| `sandbox` | `https://api.sandbox.pawapay.io`, with a sandbox token |
| `live` | `https://api.pawapay.io`, with a live token |

```ts
import { Pawapay, parsePawapayCallback } from "mbongo";

const pawapay = new Pawapay({
  mode: "sandbox",
  apiToken: process.env.PAWAPAY_API_TOKEN!,
  callbackUrl: "https://example.com/pawapay/callback", // the one set in pawaPay's dashboard
});

const depositId = crypto.randomUUID(); // save it with the order first
await pawapay.deposit({ depositId, amount: 1500, phone: "061234567", clientReferenceId: "order-42" });

const d = await pawapay.waitForDeposit(depositId); // or wait for your callback
if (d.status === "COMPLETED") {
  // deliver
} else if (d.status === "FAILED") {
  console.log(d.failureReason?.failureCode); // PAYMENT_NOT_APPROVED, INSUFFICIENT_BALANCE, PAYER_NOT_FOUND...
}
```

- `deposit({ amount, phone, provider?, currency?, depositId?, clientReferenceId?, customerMessage?, metadata?,
  preAuthorisationCode? })`: resolves once pawaPay has `ACCEPTED` it. `amount` is a plain positive amount
  (`1500`, `"1500"`; no sign, no exponent, at most 4 decimals; trailing zeros are dropped, so `"1500.00"` read
  from a deposit is sent as `"1500"`). `phone` gets `242` in front when it is a
  9-digit Congo number. Without `provider`, `06` numbers go to `MTN_MOMO_COG` and `04`/`05` numbers to
  `AIRTEL_COG`; give it for any other number (`predictProvider` can find it). `customerMessage` is 4 to 22
  letters, digits and spaces.
- `getDeposit(depositId)`: `ACCEPTED`, `PROCESSING`, `IN_RECONCILIATION`, then `COMPLETED` or `FAILED`.
  `NOT_FOUND` means pawaPay never got it.
- `waitForDeposit(depositId, { timeoutMs?, intervalMs? })`, `resendDepositCallback(depositId)`,
  `predictProvider(phone)`, `activeConf({ country?, operationType? })`: the operators open on your account, with
  their limits.

Payouts and refunds are paid from your pawaPay wallet: pawaPay sets the amount aside when it accepts one, and
takes its fee once it completes.

```ts
const payoutId = crypto.randomUUID(); // save it first, as for a deposit
await pawapay.payout({ payoutId, amount: 5000, phone: "051234567", clientReferenceId: "withdrawal-7" });
const o = await pawapay.waitForPayout(payoutId); // COMPLETED, or FAILED with failureReason

const { refundId } = await pawapay.refund({ depositId, amount: d.amount! }); // all of it, or a part
await pawapay.waitForRefund(refundId);

const [cog] = await pawapay.walletBalances({ country: "COG" }); // { country, balance, currency, provider: "" }
```

- `payout({ amount, phone, provider?, currency?, payoutId?, clientReferenceId?, customerMessage?, metadata? })`:
  the same rules as `deposit`. `getPayout(payoutId)`: `ACCEPTED`, `ENQUEUED` (the operator is closed for now),
  `PROCESSING`, `IN_RECONCILIATION`, then `COMPLETED` or `FAILED` (`RECIPIENT_NOT_FOUND`,
  `PAWAPAY_WALLET_OUT_OF_FUNDS`, `MANUALLY_CANCELLED`...). `waitForPayout`, `resendPayoutCallback`, and
  `failEnqueuedPayout(payoutId)`, which ends an `ENQUEUED` payout as `FAILED` and gives the money back.
- `payouts([...])` sends a list of payouts in one call and gives one result each, in order: `ACCEPTED`,
  `REJECTED` with its `failureReason`, or `DUPLICATE_IGNORED`. One refused item does not stop the others. A
  result whose `outcomeUnknown` is true (no status, or `UNKNOWN_ERROR`) may have been paid: ask its status, or send
  it again with the same `payoutId`.
- `refund({ depositId, amount, currency?, refundId?, clientReferenceId?, metadata? })` pays a `COMPLETED` deposit
  back to its payer; refunds of one deposit cannot add up to more than it (`INVALID_AMOUNT`). `getRefund`,
  `waitForRefund`, `resendRefundCallback`, `failEnqueuedRefund`, as for payouts.
- `walletBalances({ country? })`: one wallet per country, less the payouts and refunds still running.

Errors: `REJECTED` throws `PawapayError` with pawaPay's `code` (`INVALID_PHONE_NUMBER`, `AMOUNT_OUT_OF_BOUNDS`...).
A reused `depositId` throws `PawapayDuplicateError`: nothing was sent twice. A lost answer throws
`PawapayNoAnswerError` (its `id`; `ids` for a bulk payout), and a 500 is a `PawapayError` whose `outcomeUnknown`
is true, with the same `id` and `ids`: the deposit, payout or refund may exist. Ask its status, or send it again with the same id; pawaPay
ignores the duplicate. Never use a new one. The same goes for `payoutId` and `refundId`.

Callbacks: turn on signed callbacks in pawaPay's dashboard, then check each one with the body as received:

```ts
app.post("/pawapay/callback", express.raw({ type: "*/*" }), async (req, res) => {
  res.sendStatus(200); // pawaPay retries for 25 minutes until it gets a 200
  try {
    const ok = await pawapay.verifyCallback({ method: req.method, headers: req.headers, rawBody: req.body });
    if (ok !== true) return; // false: bad signature; null: not signed
    const cb = parsePawapayCallback(req.body.toString());
    const confirmed = await pawapay.getDeposit(cb.depositId);
    // act on confirmed.status, once per depositId
  } catch (err) {
    console.warn("pawaPay callback refused", err); // the status poll still catches the deposit
  }
});
```

Payout and refund callbacks have their own URLs in pawaPay's dashboard: check them with
`verifyCallback({ ..., callbackUrl })`, giving the URL that callback was sent to, read them with
`parsePawapayPayoutCallback` and `parsePawapayRefundCallback`, and confirm with `getPayout` or `getRefund`.

`verifyCallback` reads pawaPay's public keys from `/v2/public-key/http` and keeps them an hour. A good signature
says pawaPay sent the callback, not that it is about your deposit: confirm with `getDeposit`.

Sandbox numbers (Congo): `242063456789` (MTN) and `242053456789` (Airtel) complete; `…039` fail with
`PAYMENT_NOT_APPROVED`, `…049` `INSUFFICIENT_BALANCE`, `…069` `UNSPECIFIED_FAILURE`, `…129` stay
`IN_RECONCILIATION`; MTN `242063456029` fails with `PAYER_NOT_FOUND`. Payouts to `…789` complete, `…089` fail
with `RECIPIENT_NOT_FOUND`, `…119` with `UNSPECIFIED_FAILURE`, `…129` stay `IN_RECONCILIATION`. Sandbox limits (XAF, no decimals): MTN 1 to
1,000,000, Airtel 10 to 1,500,000; above them pawaPay refuses with `AMOUNT_OUT_OF_BOUNDS`. A bad token answers 401
`AUTHENTICATION_ERROR`. Checked against pawaPay's sandbox with `checks/sandbox/pawapay.mjs`, except signed
callbacks (checked against RFC 9421 and pawaPay's docs only) and payout and refund callbacks.

## Testing with Mbongo: `mbongo/testing`

`mbongo/testing` drives Mbongo itself: keys, customer wallets, the customer's answer, faults and the report of
your integration's mistakes. It works in mock mode only. Start Mbongo with an admin token:

```sh
docker run --rm -p 8080:8080 -e MBONGO_ADMIN_TOKEN=dev-admin ghcr.io/chrismoussounda/mbongo:latest
```

```ts
import { Airtel, Mtn } from "mbongo";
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

For Airtel, the same with an app:

```ts
const app = await mb.airtel.createApp({ name: "my app", callbackUrl: "http://localhost:3000/airtel/callback" });
await mb.createCustomer({ operator: "airtel", phone: "051234567", currency: "XAF", balance: 50_000 });
const airtel = new Airtel({ mode: "mock", baseUrl: mb.url, ...app });
const { id } = await airtel.collect({ amount: 1500, phone: "051234567", reference: "o-1" });
await mb.airtel.approve(app.clientId, id);           // or mb.airtel.refuse(...)
```

Payouts, cash-in and refunds pay from the app's own wallet, which starts empty in Mbongo: fund it first (with
MTN and Airtel, the account is topped up outside the API). An MTN refund finds the payment only when the
disbursement keys were made with the same `partner` as the collection keys:

```ts
const keys = await mb.mtn.createKeys("collection", { partner: "shop" });
const payoutKeys = await mb.mtn.createKeys("disbursement", { partner: "shop" });
await mb.mtn.fund(payoutKeys.apiUser, 100_000);
await mb.airtel.fund(app.clientId, 100_000);

const mtn = new Mtn({ mode: "mock", baseUrl: mb.url, collection: keys, disbursement: payoutKeys });
// referenceId: a successful request to pay
await mtn.disbursement.refund({ amount: 1500, referenceIdToRefund: referenceId, externalId: "refund-1" });
```

For pawaPay, an account; its wallet starts empty too:

```ts
const account = await mb.pawapay.createAccount({ name: "Acme", callbackUrl: "http://localhost:3000/pawapay/callback" });
await mb.pawapay.fund(account.id, "MTN_MOMO_COG", 100_000);
const pawapay = new Pawapay({ mode: "mock", baseUrl: mb.url, apiToken: account.token });
const { depositId } = await pawapay.deposit({ amount: 1500, phone: "061234567" });
await mb.pawapay.approve(account.id, depositId);   // or mb.pawapay.refuse(...)
```

Faults make Mbongo fail the way MTN, Airtel and pawaPay do, so you can test your retries:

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
   `INTERNAL_PROCESSING_ERROR`, `46733123451` `APPROVAL_REJECTED`, `46733123452` `EXPIRED`, `46733123453` stays
   `PENDING`, `46733123454` stays `CREATED`, `56733123453` succeeds. Other numbers fail with other reasons, such
   as `46733123459` `INVALID_CALLBACK_URL_HOST`. The sandbox does not answer `isActive`, and sometimes not
   `getBalance` (500 or 503).
2. `mode: "live"`, with the keys MTN Congo gives you. Nothing else changes.

For Airtel, `mode: "sandbox"` calls Airtel's staging with the app's staging keys, and `mode: "live"` production.
Not yet checked against Airtel's staging: only against Mbongo and Airtel's docs.

## Develop

```sh
npm ci
npm run typecheck
npm run build
npm test   # unit tests; set MBONGO_URL and MBONGO_ADMIN_TOKEN to run the tests against a running Mbongo too
```

## Changes

Each version's changes are in [CHANGELOG.md](https://github.com/chrismoussounda/mbongo/blob/main/sdks/node/CHANGELOG.md),
also in the package.

## License

MIT
