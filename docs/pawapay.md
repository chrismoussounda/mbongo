# pawaPay (merchant API v2): what Mbongo copies, and from where

Mbongo answers like pawaPay's merchant API v2 for **deposits** (collections), **payouts** and **refunds**
with MTN and Airtel wallets in Congo (`COG`, `XAF`). Payment pages, availability, statements and other
countries are not served yet.

Each behaviour is tagged with its source:

- **docs**: pawaPay's API reference, [docs.pawapay.io](https://docs.pawapay.io/v2), in our own words.
- **sandbox**: what pawaPay's sandbox answered on 8 Dec 2026 to the same request; Mbongo copies the shape
  and the messages word for word.
- **assumed**: neither says; Mbongo's own choice.

## Accounts and money

A merchant account is made on the admin API, as pawaPay's dashboard makes one:

```sh
curl -X POST localhost:8080/_mbongo/pawapay/accounts -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" \
  -d '{"name":"My shop","callbackUrl":"https://example.com/pawapay/callback","signedCallbacks":true}'
# {"id":"…","token":"…","name":"My shop",…}  → call pawaPay's routes with Authorization: Bearer <token>
```

`PATCH /_mbongo/pawapay/accounts/{id}` changes `signedCallbacks`, `autoApprove` and `off` (off revokes the
token). These two routes need the admin token. On the demo, a workspace creates its own accounts on the
workspace page, and its token works on the fund, approve and refuse routes below for them.

pawaPay collects through an account at each operator, so Mbongo gives each pawaPay account a merchant
wallet `pawapay:<id>` at MTN and at Airtel. A deposit takes the money from the payer's own MTN or Airtel
wallet, the same wallet Mbongo's MTN and Airtel APIs use, and the payer approves it on the same phone
page. The prompt names PAWAPAY, as `nameDisplayedToCustomer` in active-conf does, since pawaPay collects
through its own account at the operator (docs, sandbox); the deposit's `customerMessage` is shown under it.

The two merchant wallets are the halves of one pawaPay wallet for Congo, as the sandbox has one wallet per
country: `GET /v2/wallet-balances` shows their sum, and a payout or refund through one provider takes what
its half lacks from the other (sandbox). A deposit fills the wallet less pawaPay's fee of 4% (sandbox: 1000
gave 960). The wallet keeps hundredths of a franc, as the sandbox's does: a fee of 4.20 on 105 leaves
`"100.8"`, and `wallet-balances` writes a whole balance without decimals (`"14019"`, sandbox). Mbongo's bank
has no decimals, so the MTN and Airtel merchant wallets round the fee down. The admin API tops the wallet up, as a
merchant funds their pawaPay wallet; `provider` says which half holds the money, and the answer shows that
half:

```sh
curl -X POST localhost:8080/_mbongo/pawapay/<id>/fund -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" \
  -d '{"provider":"MTN_MOMO_COG","amount":"50000"}'
# {"provider":"MTN_MOMO_COG","balance":"…","currency":"XAF"}
```

An accepted payout or refund sets its amount aside at once; a failed one gives it back (docs). A completed
one also takes pawaPay's fee of 1% from the wallet, on top of its amount (docs; the rate from the sandbox,
which took 2525 for 2500 paid out, and 98.98 for 98). A wallet that holds the amount but not the fee fails the
payout `PAWAPAY_WALLET_OUT_OF_FUNDS`.

## Calls

| Call | Answer | Source |
| --- | --- | --- |
| `POST /v2/deposits` | `{depositId, status: "ACCEPTED", created, nextStep: "FINAL_STATUS"}`; `DUPLICATE_IGNORED` with the first `created` for a depositId already used | sandbox |
| `GET /v2/deposits/{id}` | `{data: {…}, status: "FOUND"}`, or `{status: "NOT_FOUND"}` (also for an id that is not a UUID) | sandbox |
| `POST /v2/deposits/resend-callback/{id}` | `ACCEPTED`; `REJECTED` `NOT_FOUND` or `INVALID_STATE` (not final) | sandbox |
| `GET /v2/active-conf?country=&operationType=` | Congo `DEPOSIT`, `PAYOUT` and `REFUND`: MTN 1–1,000,000, Airtel 10–1,500,000, no decimals; payouts and refunds carry only `minAmount`, `maxAmount`, `decimalsInAmount`, `status`, `callbackUrl` (the docs' example names the limits `minTransactionLimit`/`maxTransactionLimit`, the schema and the sandbox's deposits `minAmount`/`maxAmount`); another country or operation type gives an empty `countries` | sandbox (deposit limits), docs (shape), assumed (payout and refund limits, filters) |
| `GET /v2/wallet-balances?country=` | `{balances: [{country: "COG", balance: "700", currency: "XAF", provider: ""}]}`, one wallet for the country, less the payouts and refunds still running; another country gives an empty list (the sandbox lists every country it runs) | sandbox (one wallet), assumed (amount set aside, other country) |
| `POST /v2/predict-provider` | strips all but digits; `06…` is MTN, other Congo numbers Airtel; not `242` → 400 `INVALID_COUNTRY` | sandbox |
| `GET /v2/public-key/http` | `[{id: "HTTP_EC_P256_KEY:1", key: "<PEM>"}]`, the key callbacks are signed with | sandbox |

Checks on a new deposit run in the sandbox's order: body shape (400: `INVALID_INPUT`,
`UNSUPPORTED_PARAMETER`, `MISSING_PARAMETER`, `INVALID_PARAMETER`), then the duplicate check, then the
payment's own refusals (200 `REJECTED`: `INVALID_AMOUNT`, `INVALID_CURRENCY`, `INVALID_PAYER_FORMAT`,
`INVALID_PHONE_NUMBER`, `AMOUNT_OUT_OF_BOUNDS`, `DUPLICATE_METADATA_FIELD`) (sandbox). The amount is a
string or a number (sandbox). An amount that is not a decimal (`"100."`, `"1e2"`, `"+5"`) is 400
`INVALID_PARAMETER`; a negative or zero one `Amount should be greater than 0!`, a leading zero `Leading
zeroes not allowed!`, more than 18 digits `Amount must be less than 1000000000000000000!`, any decimals,
`"100.00"` too, `The provider '<P>' only supports up to '0' decimal places in amount.`, in that order
(sandbox). `metadata` comes back as one flat object, without `isPII` (sandbox).
Without `customerMessage` the account's name is shown (sandbox). A phone number and provider that do not
match are accepted, as the sandbox does.

No token is 401 `NO_AUTHENTICATION`, a wrong or revoked one 401 `AUTHENTICATION_ERROR`, both with the
deposit's id and, on a new deposit, `status: "REJECTED"` (sandbox; the docs' table says 403).

## Payouts

| Call | Answer | Source |
| --- | --- | --- |
| `POST /v2/payouts` | `{payoutId, status: "ACCEPTED", created}`; `DUPLICATE_IGNORED` with the first `created` for a payoutId already used | docs |
| `GET /v2/payouts/{id}` | `{data: {…}, status: "FOUND"}`, or `{status: "NOT_FOUND"}` | docs |
| `POST /v2/payouts/resend-callback/{id}` | `ACCEPTED`; `REJECTED` `NOT_FOUND` `Payment with this ID was not found.` or `INVALID_STATE` `Cannot resend callback as the payment is not in a final state.` | sandbox |
| `POST /v2/payouts/fail-enqueued/{id}` | `ACCEPTED`, and the payout fails `MANUALLY_CANCELLED` with a callback; `REJECTED` `NOT_FOUND` (as for resend), or `INVALID_STATE` `Payout is not enqueued. Only enqueued payouts can be cancelled.` | sandbox (the guide shows GET, the reference POST: Mbongo takes POST) |
| `POST /v2/payouts/bulk` | a list of payout requests; answers a list with one result per payout, in the same order, each as `POST /v2/payouts` would answer it | docs |

A payout is `{payoutId, recipient: {type: "MMO", accountDetails: {phoneNumber, provider}}, amount,
currency, clientReferenceId?, customerMessage?, metadata?}` (docs). Its checks run in the deposits' order
(assumed): body shape (400: `INVALID_INPUT`, `UNSUPPORTED_PARAMETER`, `MISSING_PARAMETER`,
`INVALID_PARAMETER`; `customerMessage` 4 to 22 characters, punctuation taken, sandbox), the duplicate check, then
200 `REJECTED`: `INVALID_PHONE_NUMBER` for a provider of another country such as `MTN_MOMO_ZMB` (sandbox),
`INVALID_CURRENCY`, `INVALID_PAYER_FORMAT` and `INVALID_PHONE_NUMBER` as for deposits (too short: sandbox), `INVALID_AMOUNT`,
`AMOUNT_OUT_OF_BOUNDS` (the deposit limits, assumed), `DUPLICATE_METADATA_FIELD`. A payout the wallet at that
provider can't pay is `ACCEPTED`, then `FAILED` `PAWAPAY_WALLET_OUT_OF_FUNDS` (`Your pawaPay wallet does not have
enough funds for this payment. Please top up your wallet.`) with a callback (sandbox). A bulk
call takes any number of payouts, each run as above (sandbox: 21 went through one by one). A body that is
not a list is 400 `INVALID_INPUT` with a new `payoutId`, and an empty list is 500 `UNKNOWN_ERROR` with no id
(sandbox). When one payout of a bulk call hits an error
inside Mbongo, its result is `{payoutId, failureReason: {failureCode: "UNKNOWN_ERROR", …}}` with no
status, as pawaPay's 500 answers, and the others still run (assumed).

A payout runs at once; nobody approves it (assumed). Any other well-formed number gets a wallet and is
paid (assumed). The sandbox's payout test numbers settle at once (docs): `242063456` (MTN) or `242053456`
(Airtel) followed by `789` `COMPLETED`, `089` `FAILED` `RECIPIENT_NOT_FOUND` (`The customer does not have an account with the provider.`, sandbox), `119` `FAILED`
`UNSPECIFIED_FAILURE`, and `129` stays `IN_RECONCILIATION` for good and never calls back (sandbox).

## Refunds

| Call | Answer | Source |
| --- | --- | --- |
| `POST /v2/refunds` | `{refundId, status: "ACCEPTED", created}`; `DUPLICATE_IGNORED` for a refundId already used | docs |
| `GET /v2/refunds/{id}` | `{data: {…}, status: "FOUND"}`, or `{status: "NOT_FOUND"}`; `data.recipient` is the deposit's payer | docs |
| `POST /v2/refunds/resend-callback/{id}` | as for payouts | sandbox |
| `POST /v2/refunds/fail-enqueued/{id}` | as for payouts, `Refund is not enqueued. Only enqueued refunds can be cancelled.` | sandbox |

A refund is `{refundId, depositId, amount, currency, clientReferenceId?, metadata?}`; `amount` and
`currency` are required, as the reference says (the guide's examples leave the amount out). It pays the
deposit's payer back from the wallet the deposit went into. After the body checks (as for payouts), it is
`REJECTED` with (sandbox, unless marked):

- `DEPOSIT_NOT_FOUND` `No deposit found for requested id: …` when the account has no such deposit;
- `DEPOSIT_NOT_COMPLETED` `Requested deposit status must be COMPLETED` when the deposit is not `COMPLETED`;
- `INVALID_CURRENCY` when the currency is not the deposit's (docs);
- `REFUND_IN_PROGRESS` while another refund of the deposit is still running (guide; message assumed);
- `INVALID_STATE` `Requested deposit has been already refunded` once the refunds that went through add up
  to the deposit;
- `INVALID_AMOUNT` `The requested refund amount '500' is more than the refundable part of the original
  deposit '400'` when the amount is more than what is left to refund.

A refund the wallet can't pay is `ACCEPTED`, then `FAILED` `PAWAPAY_WALLET_OUT_OF_FUNDS`, as a payout is
(assumed). Partial refunds are taken while their total stays within the deposit (sandbox). The docs give
no refund test numbers.

## Statuses

| Case | Status | Source |
| --- | --- | --- |
| waiting for the payer's PIN | `PROCESSING` | assumed: the sandbox never showed a pending deposit |
| approved | `COMPLETED` with `providerTransactionId` | sandbox |
| refused, or not answered in 5 minutes | `FAILED` `PAYMENT_NOT_APPROVED` | sandbox (code), assumed (5 minutes) |
| not enough money | `FAILED` `INSUFFICIENT_BALANCE` | sandbox |
| no wallet for that number | `FAILED` `PAYER_NOT_FOUND` | sandbox |
| payout or refund running | `PROCESSING` | docs |
| payout or refund held by a `stuck` rule | `ENQUEUED` until `fail-enqueued` cancels it | docs (status), assumed (when) |
| payout or refund paid | `COMPLETED` with `providerTransactionId` | docs |
| payout or refund cancelled while enqueued | `FAILED` `MANUALLY_CANCELLED` | docs |

Amounts come back with two decimals (`"100.00"`), even for XAF (sandbox).

The sandbox's test numbers settle at once, whatever the account (sandbox): `2420634560` (MTN) or
`2420534560` (Airtel) followed by `29` `PAYER_NOT_FOUND`, `39` `PAYMENT_NOT_APPROVED`, `49`
`INSUFFICIENT_BALANCE`, `69` `UNSPECIFIED_FAILURE`, `129` stays `IN_RECONCILIATION` for good and never
calls back, `789` `COMPLETED`. Any other number waits for the payer, unless the account (or Mbongo) says yes
for every payer.

## Callbacks

One POST to the account's callback URL when the deposit, payout or refund reaches `COMPLETED` or `FAILED`; its body is the
status call's `data` (sandbox). Until the endpoint answers `200` (any other status, a 204 included,
counts as failed), it tries again 1, 2, 5, 10, 15, 20 and 25 minutes after the first attempt, then stops:
8 attempts in all, each signed afresh; it waits 10 seconds to connect and 30 for the answer (docs). Retries
planned when Mbongo restarts are lost. Resend sends it again and replaces the retries under way; the second
copy a `twice` callback rule sends is not retried; with no callback URL on the account it still answers `ACCEPTED`,
and the report shows the callback as not sent.

With `signedCallbacks`, the callback is signed as pawaPay signs it (sandbox, docs): `Content-Digest:
sha-512=:…:`, `Signature-Date`, `Signature-Input: sig-pp=("@method" "@authority" "@path" "signature-date"
"content-digest" "content-type");alg="ecdsa-p256-sha256";keyid="HTTP_EC_P256_KEY:1";created=…;expires=…`
(60 s), and `Signature: sig-pp=:<DER, Base64>:`. The key is made once and kept in Mbongo's database.

## Failures on demand

Fault rules take `"operator":"pawapay"` and the operations `deposit`, `status`, `resend`, `payout`,
`bulkpayout`, `payoutstatus`, `payoutresend`, `payoutcancel`, `refund`, `refundstatus`, `refundresend`,
`refundcancel`, `activeconf`, `balance`, `predict`, `keys` and `callback`; `ambiguous` holds a deposit, payout or
refund `IN_RECONCILIATION` for `delaySeconds`, and `stuck` leaves a payout or refund `ENQUEUED`. A rule's
`phone` matches a payout's recipient; a rule on `bulkpayout` matches the first payout's recipient and acts
on the whole call. The report counts each payout of a bulk call as a payout of its own. See [faults.md](faults.md).

## The payer's answer

`POST /_mbongo/pawapay/{account}/deposits/{depositId}/approve` (or `/refuse`) answers for the payer, as the
phone page does.
