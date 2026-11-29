# How Mbongo was built

## The problem

Apps in Congo-Brazzaville take payments through MTN MoMo and Airtel Money. The cases that lose money
are the ones nobody can make happen on demand: the operator takes the money but the answer never comes
back, a callback arrives twice or never, a payment stays "in progress" for minutes. MTN's sandbox
answers in euros and almost never misbehaves; Airtel's needs an approved application first.

So teams write their own mocks, and those mocks are kind. The one in an earlier app of mine answered
"pending" for payments that did not exist, accepted any token and copied a wrong Airtel path. Its
tests passed while the code, against the real API, would have paid customers instead of charging them.

Mbongo is the opposite of a kind mock: a server that answers like the operators, keeps real books, and
fails the way they fail when a test asks it to.

## Choices

- **Go, one binary, one Docker image.** Timers, delayed callbacks and many open connections are
  ordinary Go. The image is a static binary on a distroless base.
- **SQLite** through a pure-Go driver, so state survives a restart and there is nothing else to run.
- **A clock tests can move.** An approval window of five minutes or an Airtel token of three minutes is
  tested in milliseconds.
- **Books that always balance.** Every movement of money has two sides that add up to zero, so money
  is never created or lost, even when a fault fires halfway.
- **Pages rendered on the server**, for the phone and the report, with no front-end framework.
- **Every behaviour says where it comes from:** the operator's docs, its sandbox, a public client
  library, or an assumption. [mtn.md](mtn.md) and [airtel.md](airtel.md) list them, so nobody mistakes
  a guess for the operator's truth.

## Built in nine steps

Each step was one pull request, researched first, then built piece by piece with tests and reviewed
before merging.

1. Server, CI (tests, vet, lint, race detector) and the Docker image.
2. Wallets, transactions and the clock.
3. MTN collections: tokens, request to pay, status, callbacks, in MTN's sandbox flavour (euros, test
   numbers) and its Congo flavour (francs, the payer approves).
4. MTN payouts: transfer, deposit, refund.
5. Airtel Money Congo: tokens, the RSA-encrypted PIN, collections, refunds, cash-in, cash-out,
   disbursements, balance, user lookup, callbacks with an optional signature.
6. [Failures on demand](faults.md): lost answers, errors after the money moved, slow answers, 429, 503,
   revoked tokens, payments stuck in progress, callbacks never sent, sent twice, late or early.
7. [A phone page](phone.md) per customer, to approve, refuse or ignore what an app asks.
8. [A report](report.md) on what the app got wrong.
9. An end-to-end check of the report in CI, and this write-up.

## How close to the real operators

The first version of the MTN side came from MTN's API reference and a public client library. Then a
script sent the same 38 calls to MTN's real sandbox and to Mbongo and compared them one by one: 22
matched. The library had been wrong about several answers: the token needs no target environment, a
wrong key or currency is a 500 with MTN's own code, the sandbox refuses balance and account holder
checks. After fixing those, 34 of 38 matched. The 4 left all come from one choice made on purpose: MTN's
sandbox leaves a payment to an ordinary number pending until it expires, while Mbongo approves it so the
happy path can be tested.

The public [lepresk/momo-api](https://github.com/lepresk/momo-api) client was also run against Mbongo,
the way a developer would use it, and works without changes except for its deposits, which name a
`payer` where MTN's reference wants a `payee`.

Airtel has not been compared yet: the staging application is still waiting for Airtel's approval. Until
then its behaviour rests on Airtel's developer docs, and what they leave out is marked as assumed.

## The report, and what was left out of it

The report watches each MTN API user and Airtel app from the operator's side: an order paid twice, a
lost answer sent again under a new reference, a callback believed without asking for the status, money
taken that the app never asked about again, refunds of refunds or of more than was paid, a callback
endpoint that fails.

A first version also flagged polling too fast, a new token for every call, a slow callback endpoint and
two equal payouts close together. Each rested on a number Mbongo had made up, and one even contradicted
Airtel's docs, which say to wait at least three minutes before asking for a status. They were removed:
the report only judges what the operators state or what moves money. It also says plainly what an
operator cannot see, such as the app's own books.

CI plays two clients against the binary ([checks/e2e](../checks/e2e/report.py)): one makes planted
mistakes and must get exactly those findings, the other makes none and must get none.

## Against the app its mock had fooled

The earlier app from the start of this page was pointed at Mbongo, unchanged, for one top-up and one
withdrawal on each operator. Its own mock had said yes to all of it.

- **MTN** went through: the top-up was approved on the phone page, the withdrawal paid out, and the
  report had nothing to say.
- **Airtel** did not. The top-up called cash-in, which pays the customer, and the withdrawal called
  cash-out, which takes from them. Both sent the number with 242, and Mbongo refused them as an
  unknown customer, as Airtel does. The refusal came as HTTP 200 with `success: false`; the app
  logged "initiated", left both orders pending for good, and kept the withdrawn amount frozen in the
  user's wallet. It then polled the top-up's status on the collection path, where a cash-in does not
  exist.

Mbongo's database showed all of it, but the report showed 0 errors: it had no check for a number sent
with 242, nor for a client that goes on polling a refused payment. Both are in the report now
(`country_code_sent`, `refusal_unseen`). The app was fixed on the operators' documented paths, with the
national number, refusals read from the answer, and callbacks confirmed by a status call; run again,
it went through on both operators.

## How it is tested

- Go tests for every package, with the race detector in CI.
- Deliberate faults: for each piece, small bugs were planted in the code to check that a test fails.
  Tests that stayed green were rewritten until they caught them.
- The real binary over HTTP, with a local server taking callbacks, for each step that sends them.
- The pages checked in a browser.
- The report scenario above, on every change.

## Not done yet

- Airtel compared against its staging environment.
- MTN's v2 deposit and refund, and Airtel's signed versions (collection v2, disbursement v3).
