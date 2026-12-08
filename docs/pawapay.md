# pawaPay (merchant API v2): what Mbongo copies, and from where

Mbongo answers like pawaPay's merchant API v2 for **deposits** (collections) from MTN and Airtel wallets
in Congo (`COG`, `XAF`). Payouts, refunds, payment pages and other countries are not served yet.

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
token). These routes need the admin token; workspaces do not hold pawaPay accounts yet.

pawaPay collects through an account at each operator, so Mbongo gives each pawaPay account a merchant
wallet `pawapay:<id>` at MTN and at Airtel. A deposit takes the money from the payer's own MTN or Airtel
wallet, the same wallet Mbongo's MTN and Airtel APIs use, and the payer approves it on the same phone
page, where the prompt shows the account's name (assumed).

## Calls

| Call | Answer | Source |
| --- | --- | --- |
| `POST /v2/deposits` | `{depositId, status: "ACCEPTED", created, nextStep: "FINAL_STATUS"}`; `DUPLICATE_IGNORED` with the first `created` for a depositId already used | sandbox |
| `GET /v2/deposits/{id}` | `{data: {…}, status: "FOUND"}`, or `{status: "NOT_FOUND"}` (also for an id that is not a UUID) | sandbox |
| `POST /v2/deposits/resend-callback/{id}` | `ACCEPTED`; `REJECTED` `NOT_FOUND` or `INVALID_STATE` (not final) | sandbox |
| `GET /v2/active-conf?country=&operationType=` | Congo deposits only: MTN 1–1,000,000, Airtel 10–1,500,000, no decimals; another country or operation type gives an empty `countries` | sandbox (limits), assumed (filters) |
| `POST /v2/predict-provider` | strips all but digits; `06…` is MTN, other Congo numbers Airtel; not `242` → 400 `INVALID_COUNTRY` | sandbox |
| `GET /v2/public-key/http` | `[{id: "HTTP_EC_P256_KEY:1", key: "<PEM>"}]`, the key callbacks are signed with | sandbox |

Checks on a new deposit run in the sandbox's order: body shape (400: `INVALID_INPUT`,
`UNSUPPORTED_PARAMETER`, `MISSING_PARAMETER`, `INVALID_PARAMETER`), then the duplicate check, then the
payment's own refusals (200 `REJECTED`: `INVALID_AMOUNT`, `INVALID_CURRENCY`, `INVALID_PAYER_FORMAT`,
`INVALID_PHONE_NUMBER`, `AMOUNT_OUT_OF_BOUNDS`, `DUPLICATE_METADATA_FIELD`) (sandbox). The amount is a
string or a number (sandbox). `metadata` comes back as one flat object, without `isPII` (sandbox).
Without `customerMessage` the account's name is shown (sandbox). A phone number and provider that do not
match are accepted, as the sandbox does.

No token is 401 `NO_AUTHENTICATION`, a wrong or revoked one 401 `AUTHENTICATION_ERROR`, both with the
deposit's id and, on a new deposit, `status: "REJECTED"` (sandbox; the docs' table says 403).

## Statuses

| Case | Status | Source |
| --- | --- | --- |
| waiting for the payer's PIN | `PROCESSING` | assumed: the sandbox never showed a pending deposit |
| approved | `COMPLETED` with `providerTransactionId` | sandbox |
| refused, or not answered in 5 minutes | `FAILED` `PAYMENT_NOT_APPROVED` | sandbox (code), assumed (5 minutes) |
| not enough money | `FAILED` `INSUFFICIENT_BALANCE` | sandbox |
| no wallet for that number | `FAILED` `PAYER_NOT_FOUND` | sandbox |

Amounts come back with two decimals (`"100.00"`), even for XAF (sandbox).

The sandbox's test numbers settle at once, whatever the account (sandbox): `2420634560` (MTN) or
`2420534560` (Airtel) followed by `29` `PAYER_NOT_FOUND`, `39` `PAYMENT_NOT_APPROVED`, `49`
`INSUFFICIENT_BALANCE`, `69` `UNSPECIFIED_FAILURE`, `129` stays `IN_RECONCILIATION` for good and never
calls back, `789` `COMPLETED`. Any other number waits for the payer, unless the account (or Mbongo) says yes
for every payer.

## Callbacks

One POST to the account's callback URL when the deposit reaches `COMPLETED` or `FAILED`; its body is the
status call's `data` (sandbox). Mbongo sends it once and does not retry (pawaPay tries 8 times over 25
minutes, docs). Resend sends it again; with no callback URL on the account it still answers `ACCEPTED`,
and the report shows the callback as not sent.

With `signedCallbacks`, the callback is signed as pawaPay signs it (sandbox, docs): `Content-Digest:
sha-512=:…:`, `Signature-Date`, `Signature-Input: sig-pp=("@method" "@authority" "@path" "signature-date"
"content-digest" "content-type");alg="ecdsa-p256-sha256";keyid="HTTP_EC_P256_KEY:1";created=…;expires=…`
(60 s), and `Signature: sig-pp=:<DER, Base64>:`. The key is made once and kept in Mbongo's database.

## Failures on demand

Fault rules take `"operator":"pawapay"` and the operations `deposit`, `status`, `resend`, `activeconf`,
`predict`, `keys` and `callback`; `ambiguous` holds a deposit `IN_RECONCILIATION` for `delaySeconds`. See
[faults.md](faults.md).

## The payer's answer

`POST /_mbongo/pawapay/{account}/deposits/{depositId}/approve` (or `/refuse`) answers for the payer, as the
phone page does.
