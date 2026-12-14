# Changelog

Versions follow [Semantic Versioning](https://semver.org). Each one has a
[GitHub release](https://github.com/chrismoussounda/mbongo/releases). 1.0.0 comes once step 9
(end-to-end checks, demo, write-up) is done.

## 0.15.0 (2026-12-14)

- pawaPay callbacks are retried as pawaPay does: until the endpoint answers 200, up to 8 attempts over about
  25 minutes (see [docs/pawapay.md](docs/pawapay.md#callbacks)). The report's `callback_failing` finding for
  pawaPay is a warning while retries go on or once one got through, an error when a payment got no 200 in
  8 attempts or 25 minutes.

## 0.14.0 (2026-12-09)

- **Breaking:** MTN calls answer like MTN's sandbox on malformed input (see [docs/mtn.md](docs/mtn.md)). A
  reference or API user id must be a lower-case UUID: a payment or API user saved with an upper-case id before
  this version answers 400 on its status and lookup calls, so create it again.
- pawaPay (merchant API v2) for deposits from MTN and Airtel Congo wallets: create an account with
  `POST /_mbongo/pawapay/accounts`, then call `/v2/deposits`, the status, resend-callback, active-conf,
  predict-provider and public-key routes with its token. Answers copy pawaPay's sandbox, test numbers included;
  callbacks can be signed (RFC 9421); the payer approves on the same phone page; fault rules and the report
  take `pawapay`. See [docs/pawapay.md](docs/pawapay.md).
- pawaPay payouts and refunds: `/v2/payouts` (with bulk), `/v2/refunds`, their status, resend-callback and
  fail-enqueued routes, paid from the account's one Congo wallet (deposits fill it less pawaPay's 4% fee, payouts and refunds take 1% on top); `POST /_mbongo/pawapay/{id}/fund`
  tops it up. The sandbox's payout test numbers settle at once; a `stuck` rule leaves a payout ENQUEUED.
- pawaPay `GET /v2/wallet-balances` (fault operation `balance`), in hundredths of a franc as the sandbox
  shows fees, and active-conf lists `PAYOUT` and `REFUND`.
- The demo's workspace holds pawaPay accounts: create one, see its token and its MTN and Airtel wallets, add
  money, auto-approve, and use the workspace token on its fund, approve and refuse routes. See
  [docs/portal.md](docs/portal.md).
- Every page fits a phone's width: the home page, the workspace, the reports and the phone no longer scroll
  sideways, and the top bar's links take their own row on a small screen.

## 0.13.0 (2026-12-01)

- An embedded prompt follows your page's theme switch: `setAppearance()` on the object `Mbongo.phone` returns
  recolours the open frame in place, without reloading it.

## 0.12.0 (2026-12-01)

- The payment prompt can show inside your app: your server asks `POST /_mbongo/phone-links` (workspace or admin
  token) for a link to one number's prompts, and `/_mbongo/embed.js` shows them in a frame on your page. A link
  works for 5 minutes, and for as long as a payment it shows waits, 24 hours at most. With a workspace token it
  shows only your own clients' payments. Its `appearance` option (theme, colors, font, corners) matches the
  frame to your page. See [docs/embed.md](docs/embed.md).

## 0.11.1 (2026-11-30)

- On the demo, the Phones and Report pages list your own phones and clients instead of sending you back to your
  workspace; a client without calls in its current run says so.
- Each form on the workspace page brings you back to its own section, not to the top of the page.

## 0.11.0 (2026-11-30)

- Get a key on the demo: sign in with GitHub for a workspace with your own MTN subscription keys and API users,
  Airtel apps, and a workspace token that works on the admin API for your clients only. See
  [docs/portal.md](docs/portal.md). Off unless `MBONGO_PORTAL=true`.
- Auto-approve per client (`"autoApprove": true`), or for every customer with `MBONGO_AUTO_APPROVE=true`.
- Fault rules and report runs can name one client (`"client"`); other clients are not touched.
- On the demo, a workspace reaches only its own clients' reports, and only the phones of numbers its clients used;
  a number is one phone, shared by everyone who uses it.
- A client's keys can be switched off; on the demo, after 30 days without a token, with a cap of 10 clients per
  workspace and 20 new ones a day per network.
- A home page, a theme with light and dark modes, the docs inside the app at `/docs/`, and a French version of
  every page (SMS included); the JSON report stays English.

## 0.10.0 (2026-11-29)

- The report flags an Airtel number sent with 242 (`country_code_sent`): Airtel Congo refuses it as an unknown customer.
- The report flags a client that asks for the status of a payment refused in its answer (`refusal_unseen`): it took
  the refusal for a payment in progress.

## 0.9.1 (2026-11-29)

- Images for amd64 and arm64 published on ghcr.io: `docker run ghcr.io/chrismoussounda/mbongo`.
- Each release is deployed to the demo at https://mbongo.chrismoussounda.com.

## 0.9.0 (2026-11-29)

First release, the first to be deployed.

- A fake MTN MoMo operator: collections and payouts, in the sandbox and Congo flavours.
- A fake Airtel Money Congo operator: collections, refunds, cash-in, cash-out and payouts.
- Books where every movement adds up to zero, and a clock tests can move.
- Failures on demand: lost answers, late or repeated callbacks, payments stuck in progress, tokens that expire early.
- A phone page for each customer, to approve or refuse what an app asks.
- A report on what an integration got wrong.
- `/healthz` reports the version given at build time.
