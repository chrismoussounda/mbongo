# Get a key: the portal on the demo

The demo at [mbongo.chrismoussounda.com](https://mbongo.chrismoussounda.com) gives anyone their own MTN
MoMo, Airtel Money and pawaPay test keys, without the admin token. Sign in with GitHub, create a client as you
would on the operator's developer portal, and point your app at the demo. It is free, and it never moves
real money.

## Get started

1. Open [Get a key](https://mbongo.chrismoussounda.com/_mbongo/account/) and sign in with GitHub.
2. In your workspace, get an MTN subscription key, or create an Airtel app or a pawaPay account.
3. Point your app at `https://mbongo.chrismoussounda.com` instead of the operator, with those keys.
4. Ask for a payment, then approve it on the customer's phone, or turn auto-approve on.
5. Read your client's report: what your app got wrong.

Any MTN or Airtel Congo number your app uses becomes a customer with 100 000 XAF, so there is nothing
to create first.

## Sign-in

Mbongo asks GitHub for no permission: it keeps only your GitHub id and login. The session lasts 7 days
and signing out ends it. Your workspace is not public: search engines do not index it, and its address
is not passed on to the sites you open from it.

## Your workspace

One workspace per GitHub account. It holds your clients: MTN API users, Airtel apps and pawaPay
accounts.

**MTN MoMo.** As on MTN's developer portal, get one subscription key per product: `collection` for
payments, `disbursement` for payouts. Send it as `Ocp-Apim-Subscription-Key`.

- Sandbox (EUR): your app creates its API user and key with `POST /v1_0/apiuser`, as with MTN.
- Congo (`mtncongo`, XAF): MTN gives you the API user, so create it in the workspace with your callback
  host. Its API user and key show there.

**Airtel Money.** Create an app with a name and, if you want callbacks, a callback URL. The workspace
shows its client id, client secret and the PIN payouts need. Encrypt the PIN with the key from
`GET /v1/rsa/encryption-keys`, as with Airtel.

**pawaPay.** Create an account with a name, an optional callback URL, and whether callbacks are signed.
The workspace shows its id and the token your app sends as `Authorization: Bearer`, and its wallets at
MTN and at Airtel, each with its own **Add money**: payouts and refunds are paid from the wallet of the
provider they go through.

Each client row also has:

- **Keys**: on, or off after 30 days without a token, or for pawaPay without a call (see [limits](#limits)).
- **Auto-approve**: off by default, so payments wait for the customer on the phone page. On, Mbongo says
  yes for the customer at once, like MTN's sandbox. A `stuck` fault rule still wins, and a customer
  without enough money still fails.
- **Add money**: tops up the account your payouts are paid from.

The calls themselves, and how close they are to the operators, are in [docs/mtn.md](mtn.md) and
[docs/airtel.md](airtel.md).

## Workspace token

For tests and CI, create a workspace token. It is shown once, then kept only as a hash; making a new one
ends the old one. It works on the [admin API](../README.md#use-it-in-place-of-mtn) for your own clients
only:

| Call | What |
| --- | --- |
| `POST /_mbongo/mtn/<apiUser>/fund`, `POST /_mbongo/airtel/<clientId>/fund` | add money to the payout account |
| `POST /_mbongo/mtn/<apiUser>/requests/<ref>/approve` or `/refuse` | answer for the MTN customer |
| `POST /_mbongo/airtel/<clientId>/payments/<id>/approve` or `/refuse` | answer for the Airtel customer |
| `POST /_mbongo/pawapay/<id>/fund` (`{"provider":"MTN_MOMO_COG","amount":"100000"}`) | add money to a pawaPay wallet |
| `POST /_mbongo/pawapay/<id>/deposits/<depositId>/approve` or `/refuse` | answer for the pawaPay payer |
| `GET`, `POST`, `DELETE /_mbongo/rules` | your fault rules |
| `GET /_mbongo/report`, `GET` and `POST /_mbongo/report/runs` | your reports and runs |

```sh
curl -X POST https://mbongo.chrismoussounda.com/_mbongo/airtel/<clientId>/fund \
  -H "Authorization: Bearer $MBONGO_TOKEN" -d '{"amount":"100000"}'
```

Calls about another workspace's clients answer 401, as a wrong token does. Subscriptions, API users and
apps are created in the workspace page only.

## Fault rules

A rule makes the next matching calls of one of your clients fail the way operators fail: a lost
answer, a 503, a payment stuck in progress, a callback that never comes. Pick the client, the call (or
any), the fault, an optional phone number, how many times, and an optional delay. Other clients, yours
or anyone's, are not touched.

With the workspace token, a rule must name one of your clients:

```sh
curl -X POST https://mbongo.chrismoussounda.com/_mbongo/rules -H "Authorization: Bearer $MBONGO_TOKEN" \
  -d '{"operator":"airtel","client":"<clientId>","operation":"disbursement","fault":"ambiguous"}'
```

Every fault is in [docs/faults.md](faults.md).

## Reports

Each client has its own report. A new run starts that client's report afresh and leaves everyone
else's alone, so you can start one before each test run. With the workspace token, name the client:

```sh
curl -X POST https://mbongo.chrismoussounda.com/_mbongo/report/runs -H "Authorization: Bearer $MBONGO_TOKEN" \
  -d '{"operator":"airtel","client":"<clientId>"}'
# ... run your tests ...
curl -s "https://mbongo.chrismoussounda.com/_mbongo/report?operator=airtel&client=<clientId>"   -H "Authorization: Bearer $MBONGO_TOKEN" | jq -e '.errors == 0'
```

What the report checks is in [docs/report.md](report.md).

## Phones

The workspace lists the phone of every number your clients used, to approve or refuse what your app
asks and read the SMS. On the demo, the phone and report indexes are not public: you reach only the
numbers your own clients used. A number is one phone, as at a real operator: everyone whose client used
it sees its SMS and payment prompts and can answer them, and they share its wallet. Pick a number of
your own. See [docs/phone.md](phone.md).

## Limits

The demo is shared, so it has limits of its own. They are about hosting, not about the operators:

- A workspace holds up to 10 clients: MTN API users, Airtel apps and pawaPay accounts together, including the sandbox API
  users your app makes with `POST /v1_0/apiuser`, which past the limit answers 403
  `RESOURCE_LIMIT_REACHED`.
- At most 20 new clients a day from the same network.
- A client that gets no token for 30 days (a pawaPay account: no call for 30 days) has its keys switched off: its token calls are refused as if
  the keys were wrong. Turn it back on from the workspace. Payments, balances and books stay.

For more, or for private tests, run Mbongo yourself.

## Run the portal yourself

The portal is off unless `MBONGO_PORTAL=true`; without it, Mbongo keeps the admin token flow. To turn it
on, register an OAuth app on GitHub (no permissions needed) with the callback
`https://<your host>/_mbongo/auth/github/callback`, then set:

```sh
MBONGO_PORTAL=true
MBONGO_GITHUB_CLIENT_ID=...
MBONGO_GITHUB_CLIENT_SECRET=...
```

Behind a proxy on the same machine or network, Mbongo reads the visitor's address from the last
`X-Forwarded-For` entry, the one the proxy added.
