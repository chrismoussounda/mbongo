# Changelog

Versions follow [Semantic Versioning](https://semver.org). Each one has a
[GitHub release](https://github.com/chrismoussounda/mbongo/releases). 1.0.0 comes once step 9
(end-to-end checks, demo, write-up) is done.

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
