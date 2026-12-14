# The report

Mbongo records every call your app makes, every callback it sends and what your endpoint answered,
then looks for the mistakes that lose money or move it twice. The report is per client: an MTN API
user, or an Airtel app.

- **Page:** `/_mbongo/report/` lists the clients of the current run with their errors and warnings;
  each one opens a page with its findings, the calls behind each finding, and its whole traffic. Like
  the phone pages, it is open to anyone who can reach Mbongo. On the public demo the list is closed
  and each client's page opens only for its owner, from the workspace.
- **JSON:** `GET /_mbongo/report` on the admin API (`MBONGO_ADMIN_TOKEN`). It always answers 200,
  whatever it finds, so a test reads the counts:

```sh
curl -s localhost:8080/_mbongo/report -H "Authorization: Bearer $MBONGO_ADMIN_TOKEN" | jq -e '.errors == 0'
```

`?run=2` reads an older run, `?operator=mtn` and `?client=<API user or client_id>` keep one client.
Each finding has a `check`, a `group`, a `severity` (`error` or `warning`), the `reference` it is about,
a `message`, and the ids of the `calls` behind it.

## Runs

A run is a stretch of traffic. The first one starts with Mbongo and goes on across restarts.
`POST /_mbongo/report/runs` starts the next one; what follows is recorded in it, and older runs stay
readable. `GET /_mbongo/report/runs` lists them. Start a run before each test suite so earlier
experiments don't show up in its report.

A run can also belong to one client: `POST /_mbongo/report/runs` with
`{"operator":"airtel","client":"<client_id>"}` (or an MTN API user) starts a run that only that
client's calls and callbacks go into; the others stay in theirs. A client's traffic goes into its
newest run, or a newer run for everyone, so a run started without a body still takes everyone's.
With `operator` and `client` in the query, `GET /_mbongo/report/runs` lists that client's runs and
those for everyone, and `GET /_mbongo/report` reads its newest one. Mbongo keeps the last 20 runs of
each client, and of everyone, and forgets older ones with their traffic.

On the public demo, a workspace token works on these three routes for its own clients, and must
name one; the workspace page starts a new run per client too.

## Checks

An **error** loses money, moves it twice, or leaves it unaccounted for. A **warning** is a habit that
will cause one sooner or later.

### Money moved twice

| Check | Severity | When |
| --- | --- | --- |
| `order_paid_twice` | error | Two MTN payments with the same `externalId` both succeeded. Airtel's `reference` is the text the customer reads, not an order number, so Airtel payments are matched by number and amount instead |
| `lost_answer_new_reference` | error | A payment got no answer or a 5xx, then the same order (or number and amount) was sent under a new reference without a status call first. Retry with the same reference, or ask the status |
| `failed_retried_same_reference` | warning | A payment the app knew had failed was sent again with its old reference; a new attempt needs a new one |

### Trust and follow-up

| Check | Severity | When |
| --- | --- | --- |
| `callback_trusted` | warning | A callback said a payment succeeded and no status call followed |
| `money_unconfirmed` | error | A payment succeeded and the app never learned it: it never asked, or stopped asking while it was pending, and no callback reached it |
| `failure_unseen` | warning | The same for a payment that failed |
| `refusal_unseen` | warning | A payment was refused in its answer, and the client asked for its status afterwards: it took the refusal for a payment in progress |

### Refunds

| Check | Severity | When |
| --- | --- | --- |
| `refund_of_refund` | error | A refund named a refund |
| `refund_of_payout` | error | A refund named a payout |
| `over_refund` | error | Refunds asked back more than was paid, counting those that succeeded or are on their way |
| `refund_while_pending` | error | A second refund of a payment was sent while the first one's outcome was still unknown to the app |

A failed refund resent with its old reference shows as `failed_retried_same_reference`.

### API hygiene

| Check | Severity | When |
| --- | --- | --- |
| `rate_limit_ignored` | warning | A call sent less than 1 s after a 429 |
| `callback_failing` (MTN, Airtel) | error | The callback endpoint answered other than 2xx, or could not be reached; a callback is sent once and never retried |
| `callback_failing` (pawaPay) | warning, or error | A callback attempt was not answered 200, or could not be reached; a warning while pawaPay still retries or once a retry got through, an error when a payment got no 200 in 8 attempts or 25 minutes |
| `country_code_sent` | warning | An Airtel call sent the number with 242; Airtel Congo wants the national number and refuses the other as an unknown customer |

Calls that a rule made fail say so on the page (`rule: answer_lost`), so you can tell Mbongo's doing
from your app's.

## Checked in CI

[checks/e2e/report.py](../checks/e2e/report.py) runs against the built binary on every change. An MTN
client makes the mistakes on purpose (a callback endpoint that fails, payments never checked, a lost
answer sent again under a new reference for the same order) and must get exactly those five errors; an
Airtel client that checks and refunds once must get none. It needs only Python's standard library:

```sh
MBONGO_URL=http://localhost:8080 MBONGO_ADMIN_TOKEN=<token> python3 checks/e2e/report.py
```

## What it cannot see

Mbongo only sees your app from the outside. It cannot see your own books: whether an order was
delivered, marked paid, or paid out twice from your side is for your own tests. `callback_trusted`
means no status call followed; it cannot tell whether your app acted on the callback. Payments still
pending are not judged; read the report again once they have ended.

## Sources

The checks judge only what the operators state or what moves money: check the status before
fulfilling an order, never retry a lost payment under a new id, never send a second refund while one
is pending, retry a failed one under a new id, wait as long as a 429 says (MTN's callback and
integration guides, Airtel's API docs, OWASP's payment gateway cheat sheet). Mbongo sets no limits of
its own on polling, tokens or how fast your callback endpoint answers, and does not guess that two
equal payouts to one number are one paid twice.
