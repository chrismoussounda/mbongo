# Mbongo

A customer in Brazzaville taps "pay" on your app. MTN takes the money, but the answer never reaches
your server. Your app shows an error, the customer pays again, and now they've paid twice.

That kind of failure is hard to test. The operators' sandboxes rarely misbehave on demand, and home-made
mocks are too polite: they accept any token, answer "pending" for payments that don't exist, and never
lose a callback.

Mbongo ("money" in Lingala) is a fake MTN MoMo and Airtel Money operator for Congo-Brazzaville, with a fake
pawaPay in front of both for deposits, payouts and refunds. You
point your app at it instead of the real API, and it answers the same way, then fails the way real
operators fail: lost answers, late or repeated callbacks, payments stuck in progress, tokens that expire
early. At the end, it tells you what your app got wrong.

**It never moves real money and has nothing to do with MTN, Airtel or pawaPay.**

## Status

Early work. MTN's collection and payout APIs work, in their sandbox flavour and their Congo flavour, and
so do Airtel Money Congo's collections, refunds, cash-in, cash-out and payouts, all on top of books where
every movement adds up to zero. Tests can make either operator fail on purpose, each customer has
a phone page to approve or refuse what your app asks, and a report says what your app got wrong.

| Step | What | State |
| --- | --- | --- |
| 1 | Server, CI, Docker image | done |
| 2 | Wallets, transactions, a clock you can move | done |
| 3 | MTN collections | done |
| 4 | MTN payouts | done |
| 5 | Airtel Money | done |
| 6 | Failures on demand | done |
| 7 | A phone page to approve or ignore payments | done |
| 8 | A report on your integration | done |
| 9 | End-to-end checks, demo, write-up | in progress |

How it was built, and how close it is to the real operators: [docs/how-it-was-built.md](docs/how-it-was-built.md).

## Demo

The latest release runs at [mbongo.chrismoussounda.com](https://mbongo.chrismoussounda.com). To point
your own app at it, [get a key](https://mbongo.chrismoussounda.com/_mbongo/account/): sign in with
GitHub and your workspace gives you MTN subscription keys and API users, Airtel apps, pawaPay accounts, a token for your
tests, fault rules, phones and a report for each of your clients. It is free, with a few limits; see
[docs/portal.md](docs/portal.md). The demo's admin token is not public: for anything past those limits,
run Mbongo yourself as below.

## Run it

With Go 1.27:

```sh
go run ./cmd/mbongo
curl localhost:8080/healthz
```

With Docker, from the published image (amd64 and arm64):

```sh
docker run --rm -p 8080:8080 ghcr.io/chrismoussounda/mbongo:latest
```

Or built from the source:

```sh
docker build --build-arg VERSION=0.9.0 -t mbongo:0.9.0 .
docker run --rm -p 8080:8080 mbongo:0.9.0
```

`VERSION` is what `/healthz` reports; it is `dev` without it. Versions are listed in [CHANGELOG.md](CHANGELOG.md).
Pushing a tag such as `v0.9.1` publishes that version's image and deploys it to the demo.
The SDKs have their own tags: `sdk-python-v0.1.0` publishes the Python package to PyPI, `sdk-node-v0.1.0` the Node
package to npm. The tag must match the version in `pyproject.toml` or `package.json`.

`PORT` or `MBONGO_ADDR` changes the address. `MBONGO_DB` is the SQLite file (`mbongo.db` by default,
`/data/mbongo.db` in the image). `MBONGO_ADMIN_TOKEN` turns on the admin API below,
described in full in [docs/openapi.json](docs/openapi.json) (OpenAPI 3.1).
`MBONGO_AUTO_CUSTOMERS=true` makes any MTN or Airtel Congo number your calls use a customer with
100 000 XAF (`MBONGO_AUTO_BALANCE`), so you don't have to create them first.
`MBONGO_AUTO_APPROVE=true` says yes for every customer as soon as a payment is asked, as MTN's sandbox
does; give `"autoApprove": true` when creating an API user or app to do it for that client only.
`MBONGO_PORTAL=true`, with `MBONGO_GITHUB_CLIENT_ID` and `MBONGO_GITHUB_CLIENT_SECRET`, turns on the
GitHub sign-in and workspaces the demo uses ([docs/portal.md](docs/portal.md#run-the-portal-yourself)).

## Use it in place of MTN

Point your MTN client at Mbongo instead of `sandbox.momodeveloper.mtn.com`. Then get a subscription
key, as you would from MTN's portal:

```sh
curl -X POST localhost:8080/_mbongo/mtn/subscriptions \
  -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" -d '{"product":"collection"}'
```

**Sandbox:** create the API user and key through `/v1_0/apiuser`, exactly as with MTN. Payments are in
euros, succeed at once, and MTN's test numbers fail on purpose (`46733123451` is rejected, `46733123452`
expires). As in MTN's sandbox, balance and account holder checks are refused.

**Congo (`mtncongo`):** payments are in francs, and the payer needs a wallet and has to say yes:

```sh
curl -X POST localhost:8080/_mbongo/mtn/api-users -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" \
  -d '{"subscriptionKey":"...","providerCallbackHost":"acme.example","targetEnvironment":"mtncongo"}'
curl -X POST localhost:8080/_mbongo/customers -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" \
  -d '{"operator":"mtn","phone":"242061234567","currency":"XAF","balance":"5000"}'
# after your app asks for a payment:
curl -X POST localhost:8080/_mbongo/mtn/<apiUser>/requests/<X-Reference-Id>/approve \
  -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"
```

A payer who doesn't answer within five minutes lets the payment expire.

**Payouts** (`transfer`, `deposit`, `refund`) need a `disbursement` subscription and API user of their
own. Give both subscriptions the same `partner` (`{"product":"disbursement","partner":"my-company"}`) so
refunds can reach your collections. In Congo, top up the account payouts are paid from first:

```sh
curl -X POST localhost:8080/_mbongo/mtn/<apiUser>/fund -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" \
  -d '{"amount":"250000"}'
```

## Use it in place of Airtel

Point your Airtel client at Mbongo instead of `openapiuat.airtel.cg`. Create an application, as on
Airtel's portal; the answer has the client id and secret, and the PIN payouts need (1234 unless you
give one). Callbacks go to `callbackUrl`, signed when you give a `callbackKey`:

```sh
curl -X POST localhost:8080/_mbongo/airtel/apps -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   -d '{"name":"Acme","callbackUrl":"https://acme.example/airtel","callbackKey":"secret"}'
curl -X POST localhost:8080/_mbongo/customers -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   -d '{"operator":"airtel","phone":"055123456","currency":"XAF","balance":"5000"}'
# after your app asks for a payment (POST /merchant/v1/payments/):
curl -X POST localhost:8080/_mbongo/airtel/<clientId>/payments/<transaction.id>/approve   -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"
# before paying out (cash-in or disbursement):
curl -X POST localhost:8080/_mbongo/airtel/<clientId>/fund -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   -d '{"amount":"250000"}'
```

Encrypt the PIN with the key from `GET /v1/rsa/encryption-keys`, as with Airtel. Phone numbers have no
242: a number sent with it is an unknown customer.

## Use it in place of pawaPay

Point your pawaPay client at Mbongo instead of `api.sandbox.pawapay.io`. Create an account, as in pawaPay's
dashboard; the answer has the API token. Deposits, payouts and refunds with MTN and Airtel Congo wallets
work, with their callbacks (signed, with `signedCallbacks`), resend, fail-enqueued, active-conf, wallet balances,
predict-provider and the public key. Payouts are paid from the account's one wallet: deposits fill it, less
pawaPay's 4% fee, payouts and refunds take 1% on top, and `POST /_mbongo/pawapay/<id>/fund` tops it up:

```sh
curl -X POST localhost:8080/_mbongo/pawapay/accounts -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   -d '{"name":"Acme","callbackUrl":"https://acme.example/pawapay","signedCallbacks":true}'
# after your app asks for a deposit (POST /v2/deposits) from a customer's number:
curl -X POST localhost:8080/_mbongo/pawapay/<id>/deposits/<depositId>/approve   -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"
```

The sandbox's test numbers (such as `242063456789`, completed, or `242063456039`, not approved) settle at
once, as on pawaPay's sandbox. See [docs/pawapay.md](docs/pawapay.md).

## Approve on the phone

Instead of the approve calls above, open `/_mbongo/phone/` and pick a phone. Every customer has one,
holding one or two SIMs (`"sameDeviceAs"` puts a new customer in another number's phone). Payments your
app asks for pop up on it: approve, refuse, or ignore and let them expire. An SMS arrives for each
money move, and the page updates by itself.

Or let auto-approve say yes for the customer (`MBONGO_AUTO_APPROVE`, or `"autoApprove"` per client). A
`stuck` fault rule still wins over it, and a customer without enough money still fails.

To approve without leaving your app, let it show the prompt in a frame of its own page: your server
asks `POST /_mbongo/phone-links` for a short-lived link, and `embed.js` shows the frame. See
[docs/phone.md](docs/phone.md) and [docs/embed.md](docs/embed.md).

## Make it fail

Rules on the admin API make the next matching calls fail the way operators fail: the answer lost after
the money moved, a 500 after the money moved, a slow answer, 429, 503, a revoked token, a payment stuck
in progress, Airtel's ambiguous TA, and callbacks that never come, come twice, come late or come before
the answer:

```sh
curl -X POST localhost:8080/_mbongo/rules -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   -d '{"operator":"airtel","operation":"disbursement","fault":"ambiguous"}'
```

See [docs/faults.md](docs/faults.md).

## Read the report

Mbongo keeps every call your app makes and every callback it sends, and checks them for the mistakes
that lose or double money: an order paid twice, a lost answer retried under a new reference, a callback
believed without a status call, money taken that your app never confirmed, refunds of more than was
paid, a callback endpoint that fails. Open `/_mbongo/report/` for a page per MTN API user and
Airtel app, or read the same as JSON in CI:

```sh
curl -X POST localhost:8080/_mbongo/report/runs -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN"   # start a run
# ... run your tests ...
curl -s localhost:8080/_mbongo/report -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" | jq -e '.errors == 0'
```

See [docs/report.md](docs/report.md).

## How close to the real thing

Every behaviour says where it comes from: the operator's sandbox, its documentation, a public SDK, a
developer's report, what integrations do in practice, or an assumption. For MTN, the documentation is first of all
its API reference on [momodeveloper.mtn.com](https://momodeveloper.mtn.com/API-collections); for Airtel,
its Congo developer portal; for pawaPay, its v2 reference and its sandbox's answers. See [docs/mtn.md](docs/mtn.md),
[docs/airtel.md](docs/airtel.md) and [docs/pawapay.md](docs/pawapay.md).
The [lepresk/momo-api](https://github.com/lepresk/momo-api) client was checked against Mbongo and works without changes,
except for its deposits, which name a `payer` where MTN's reference wants a `payee`.

## Licence

MIT
