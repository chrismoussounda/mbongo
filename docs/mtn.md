# MTN MoMo: what Mbongo copies, and from where

Each behaviour is tagged with its source:

- **sandbox**: what MTN's own sandbox (`sandbox.momodeveloper.mtn.com`) answered when the same calls
  were sent to it and to Mbongo.
- **docs**: MTN's own API reference ([API Sandbox](https://momodeveloper.mtn.com/API-collections): Collection,
  Disbursements and Sandbox User Provisioning, with each operation's headers, bodies and examples) and pages
  ([callbacks](https://momoapi.mtn.com/content/html_widgets/lflwl.html),
  [FAQ](https://momodeveloper.mtn.com/content/html_widgets/qoftb.html),
  [failure reasons](https://momodeveloper.mtn.com/content/html_widgets/4p5s8.html),
  [request to pay](https://momoapi.mtn.com/content/html_widgets/i5xpi.html),
  [API users](https://momoapi.mtn.com/content/html_widgets/wabm9.html)).
- **sdk**: [lepresk/momo-api](https://github.com/lepresk/momo-api), used against MTN Congo in production,
  for what only Congo shows.
- **report**: a developer's write-up or forum post, not confirmed by MTN.
- **assumed**: our best guess; tell us if the real operator differs.

## Environments

| | `sandbox` | `mtncongo` |
| --- | --- | --- |
| Currency | EUR only (sandbox) | XAF |
| Payer | any number, with enough money; a few test numbers fail on purpose (sandbox) | must have a wallet, and approve (assumed) |
| Failure reason in status | bare string, such as `"APPROVAL_REJECTED"` (sandbox) | bare string (sdk) |
| Balance | answered; MTN's sandbox answers 200, 404 or 500 at random, Mbongo always 200 (sandbox) | answered (sdk) |
| Account holder check | refused (sandbox) | answered (sdk) |
| API users | created through the API (docs, sandbox) | created by Mbongo's admin API, like MTN's partner portal (assumed) |

Sandbox test numbers (sandbox): `46733123450` fails with `INTERNAL_PROCESSING_ERROR`, `46733123451` is
rejected with `APPROVAL_REJECTED`, `46733123452` fails with `EXPIRED` at once, `46733123454` stays
`CREATED` as a request to pay (MTN's sandbox sometimes turns it `SUCCESSFUL` after a while). Any other number succeeds at once in Mbongo. MTN's sandbox left a payment to another number
pending until it expired, and a transfer pending; Mbongo approves them so the happy path stays testable.

## Calls

| Call | Answer | Source |
| --- | --- | --- |
| `POST /v1_0/apiuser` with `X-Reference-Id` (UUID v4) and `{"providerCallbackHost"}` | 201, empty | docs, sandbox |
| `POST /v1_0/apiuser/{id}/apikey` | 201 `{"apiKey"}` | docs, sandbox |
| `GET /v1_0/apiuser/{id}` | 200 `{"providerCallbackHost","targetEnvironment"}` | docs, sandbox |
| `POST /collection/token/` with Basic auth and subscription key; `X-Target-Environment` not needed | 200 `{"access_token","token_type":"access_token","expires_in":3600}` | sandbox |
| `POST /collection/v1_0/requesttopay` | 202, empty body | docs, sandbox |
| `GET /collection/v1_0/requesttopay/{referenceId}` | 200 status body | docs, sandbox |
| `GET /collection/v1_0/account/balance` | 200 `{"availableBalance","currency"}` | sandbox, sdk |
| `GET /collection/v1_0/accountholder/msisdn/{msisdn}/active` | sandbox: 500 `NOT_ALLOWED_TARGET_ENVIRONMENT`; Congo: 200 `{"result": bool}` | sandbox, sdk |

Status body: `amount` (text), `currency`, `externalId`, `payer {partyIdType, partyId}`, `payerMessage`,
`payeeNote`, `status` (`CREATED`, `PENDING`, `SUCCESSFUL`, `FAILED`), `financialTransactionId` only once
successful, `reason` only when failed (docs, sandbox).

## Errors

Error bodies are `{"code", "message"}` (docs, sandbox).

| Case | Answer | Source |
| --- | --- | --- |
| Wrong or empty subscription key | 401, Azure API Management body `{"statusCode":401,"message":"Access denied due to invalid subscription key. ..."}` | sandbox |
| Missing subscription key, on any call | 401, same body with "Access denied due to missing subscription key. ..." | sandbox |
| Wrong API key of 32 lower-case letters or digits, or unknown API user, on the token call | 401 `{"error":"invalid_client"}` | sandbox |
| API key that is not 32 lower-case letters or digits (empty, 31 or 33 long, upper case, with `-`), or an API user that is not a UUID, on the token call | 500 `{"error":"login_failed"}` | sandbox |
| Missing or wrong token | 401, empty body | sandbox |
| `Authorization` sent but not `Bearer <token>` (empty, Basic, `Bearer` alone) | 400, empty body | sandbox |
| `bearer <token>` in lower case | 400, empty body; MTN's sandbox is not steady here: status and account holder calls take it, balance and transfer refuse it, a payment did both | sandbox |
| Expired or other-product token | 401, empty body; MTN's sandbox takes the other product's token, Mbongo keeps a token to its own product | assumed |
| `X-Target-Environment` not the user's | 500 `NOT_ALLOWED_TARGET_ENVIRONMENT` | docs, sandbox |
| `X-Target-Environment` missing or not the user's, on a status call | 404 `RESOURCE_NOT_FOUND` | sandbox |
| `X-Target-Environment` missing, on a payment or account holder call | 400, empty body | sandbox |
| `X-Target-Environment` missing, on a balance call | 500, empty body | sandbox |
| `X-Target-Environment` sent empty, on any call | 400, empty body | sandbox |
| `X-Target-Environment` none of MTN's environments (`foo`, `SANDBOX`), on any call | 400, empty body; another country such as `mtnuganda` gets `NOT_ALLOWED_TARGET_ENVIRONMENT` | sandbox, docs (list) |
| `X-Reference-Id`, a status reference or an API user id in the path not a lower-case UUID | 400, empty body, whatever `X-Target-Environment` says | sandbox |
| `X-Reference-Id` reused | 409 `RESOURCE_ALREADY_EXIST` | docs, sandbox |
| `X-Reference-Id` missing, on `POST /v1_0/apiuser` | 500, empty body | sandbox |
| `providerCallbackHost` missing, empty or null | 400, empty body | sandbox |
| Unknown reference on status | 404 `RESOURCE_NOT_FOUND` | docs, sandbox |
| Callback host not the user's `providerCallbackHost` | 500 `INVALID_CALLBACK_URL_HOST` | docs, sandbox |
| Callback that is not a URL | 500, empty body | sandbox |
| `X-Callback-Url` sent empty | 500, empty body | sandbox |
| `Content-Type: application/x-www-form-urlencoded` on a payment (any other type, or none, is read as JSON) | 400, empty body | sandbox |
| Wrong currency | 500 `INVALID_CURRENCY` | docs, sandbox |
| Currency missing, empty, lower case or not an ISO 4217 code | 400, empty body | sandbox |
| Path MTN's API doesn't have, such as a transfer under `/collection/` | 404 `{"statusCode":404,"message":"Resource not found"}` | sandbox |
| Account holder: `msisdn` with letters | 400, empty body | sandbox |
| Account holder: `msisdn`, `email` or `party_code` id starting with `+` | 404, empty body | sandbox |
| Account holder: `email` or `party_code` | 400, empty body; Mbongo's wallets are phone numbers | sandbox |
| Account holder: any other type, `MSISDN` in upper case too | 200 `text/html` "Request Rejected" page from the firewall | sandbox |
| Token call whose Basic credentials are not base64 | 200 `text/html` "Request Rejected" page from the firewall | sandbox |
| Token call whose Basic credentials are base64 without `=` padding | read as if padded: `dXNlcjpwYXM` (`user:pas`) gets 500 `login_failed` | sandbox |
| Body that is not JSON | 200 `text/html` "Request Rejected" page from the firewall in front of the API | sandbox |
| Empty body, `null`, or JSON that is not an object | 500, empty body | sandbox |
| Amount missing | 400, empty body | sandbox |
| `externalId` missing, null or only spaces (an empty one is taken) | 400, empty body | sandbox |
| Body over 64 KiB | 400 `VALIDATION_ERROR` | assumed |
| Payer or payee missing or not an MSISDN | 400, empty body; MTN's sandbox takes and pays an `EMAIL` payer, Mbongo's wallets are phone numbers | sandbox |
| `partyId` with `+` or longer than 15 digits | 400, empty body; MTN's sandbox takes it, Mbongo's wallets are phone numbers | sandbox |
| Payer or payee `{}`, with `partyIdType` missing, empty or none of `MSISDN`, `EMAIL`, `PARTY_CODE` (any case), or with no `partyId` | 500, empty body | sandbox |
| `partyIdType` `msisdn` in lower case | taken as `MSISDN` | sandbox |
| Amount that is not a number | 500, empty body | sandbox |
| A JSON number for `amount`, `externalId`, `payerMessage`, `payeeNote`, `partyId` or `providerCallbackHost` | taken as the text of the number | sandbox |
| Amount zero or negative | 400, empty body | sandbox |
| Amount with an exponent, such as `1e2` | taken as 100 | sandbox |
| Amount echoed by a status call | its shortest form: `1e2`, `0100` and `100.00` come back as `100`, `1.50` as `1.5` | sandbox |
| Amount with more decimals than the currency (MTN's sandbox takes `1.555` EUR) | 400 `VALIDATION_ERROR` | docs (code), assumed (limit) |
| Amount with more decimals than the currency however many, such as a `1.` followed by a hundred zeros and a `1` | 400 `VALIDATION_ERROR` "amount has more decimals than the currency.", never rounded away | assumed |
| Amount too large for 64 bits of the currency's smallest unit, such as `1e30`, `1e100` or `1E+100` | 400 `VALIDATION_ERROR` "amount is too large."; MTN's sandbox takes it, Mbongo's ledger can't hold it | sandbox |
| Positive amount beyond what a double holds, too large like `1e999` or too small like `1e-999` | 500, empty body; a negative one such as `-1e999` gets the 400 for a negative amount | sandbox |

Failure reasons in a FAILED status: `PAYER_NOT_FOUND`, `NOT_ENOUGH_FUNDS` (Congo:
`LOW_BALANCE_OR_PAYEE_LIMIT_REACHED_OR_NOT_ALLOWED`, sdk), `APPROVAL_REJECTED`, `EXPIRED`,
`INTERNAL_PROCESSING_ERROR` (docs, sandbox).

## Payouts (disbursement)

A separate product, with its own subscription key, API user and token (docs, sandbox). Subscriptions
created with the same `partner` belong to one business, as on MTN's partner portal, so its payouts can
refund its collections (assumed).

| Call | Answer | Source |
| --- | --- | --- |
| `POST /disbursement/token/` | as for collection | docs, sandbox |
| `POST /disbursement/v1_0/transfer` with `payee` | 202, then paid at once | docs, sandbox (call), assumed (timing) |
| `POST /disbursement/v1_0/deposit` with `payee` | 202, then paid at once | docs, sandbox |
| `POST /disbursement/v1_0/refund` with `referenceIdToRefund` and no `payee` | 202, paid back to the original payer | docs (call), assumed (who is paid) |
| `GET /disbursement/v1_0/{transfer,deposit,refund}/{referenceId}` | 200 status body with `payee` | docs, sandbox |
| `GET /disbursement/v1_0/account/balance` | as for collection | sandbox, sdk |

- Every status body carries `payerMessage` and `payeeNote` (docs, sandbox). Not built yet: `v2_0`
  deposit and refund, which MTN lists with the same body (docs).
- Nobody approves a payout. It fails with the same low-balance reason as a collection when the
  account is short (assumed for Congo), and with `PAYEE_NOT_FOUND` for an unknown number in Congo.
- Sandbox payout accounts start with plenty of euros; Congo ones start empty and are topped up with
  `POST /_mbongo/mtn/{apiUser}/fund` (assumed: MTN funds them outside the API).
- The sandbox test numbers fail or stay pending as for collections; a payee can't reject (sandbox).
- A deposit names the `payee`; one that names a `payer` gets 400 with an empty body (docs, sandbox).
- A refund needs a successful request to pay of the same partner and environment; otherwise it gets
  500 `TRANSACTION_NOT_FOUND` (sandbox; partner and environment assumed). A `referenceIdToRefund` missing,
  empty or not a UUID gets 400 with an empty body (sandbox). All refunds of a payment
  together can't pass the amount paid, or the next one gets 400 `NOT_ALLOWED` (assumed; MTN's sandbox
  takes a refund larger than the payment).

## Callbacks

Sent once, never retried, only when the request carried `X-Callback-Url` (docs). The body is the
status body (docs: "similar to the response returned by the status check"). MTN's pages say both PUT
and POST; one developer saw no signature and a second delivery three minutes later (report).
Mbongo sends one unsigned PUT for now; repeats and other methods come with the trouble rules.

The approval window is five minutes (docs).
