# Changelog

The `mbongo` npm package. Versions follow [Semantic Versioning](https://semver.org), on their own: the Mbongo
server has its own [changelog](https://github.com/chrismoussounda/mbongo/blob/main/CHANGELOG.md).

## 0.2.0 (2026-12-09)

- `Pawapay` for pawaPay's merchant API v2: deposits (`deposit`, `getDeposit`, `waitForDeposit`,
  `resendDepositCallback`), payouts (`payout`, bulk `payouts`, `getPayout`, `waitForPayout`,
  `resendPayoutCallback`, `failEnqueuedPayout`), refunds (`refund`, `getRefund`, `waitForRefund`,
  `resendRefundCallback`, `failEnqueuedRefund`), `walletBalances`, `predictProvider`, `activeConf`, signed callback
  checks (`verifyCallback`), `parsePawapayCallback`, `parsePawapayPayoutCallback` and `parsePawapayRefundCallback`.
  Mock (Mbongo), sandbox and live.
- `mbongo/testing`: `mb.pawapay` makes, changes and funds accounts and answers deposits for the payer; fault rules
  and the report take `operator: "pawapay"`.
- MTN: `waitFor` keeps asking through lost, 5xx, 408, 429 and unreadable answers instead of throwing on the first
  one; `getStatus` throws `MtnError` on an answer with no known status; a failed token call no longer throws `MtnNoAnswerError` or an
  `MtnError` with `outcomeUnknown`, since nothing was sent. README: the sandbox's test numbers.

## 0.1.0 (2026-12-06)

First version, for Node 20 or later: ESM and CommonJS, with types, no runtime dependencies.

- `Mtn` for MTN MoMo: collections, disbursements and sandbox API users, with `parseMtnCallback`. The same code
  runs against Mbongo, MTN's sandbox and MTN Congo: only the mode changes.
- `Airtel` for Airtel Money Congo: collections, refunds, disbursements, cash-in, cash-out, user and balance, with
  `parseAirtelCallback`, which checks the callback hash.
- A lost answer throws `MtnNoAnswerError` or `AirtelNoAnswerError`, and an error whose `outcomeUnknown` is true
  means the payment may exist: ask its status with the same id before sending it again.
- `mbongo/testing` drives Mbongo from your tests: keys, apps, wallets, the payer's answer, fault rules, the
  report.

Fixed in the Airtel client since it came to `main`:

- An id or `airtelMoneyId` that Airtel writes as a JSON number is read as text. A callback with a numeric id was
  refused as not an Airtel callback, and a status or cash answer lost a numeric `airtelMoneyId`, which a refund
  needs.
- `getBalance` throws `AirtelError` when the balance is not a finite number ("NaN", "Infinity", any other text)
  instead of giving it back as the amount.
- Cash-in and cash-out write the amount with all its digits: 0.0000001 went out as "1e-7".
- A phone with no digits throws before any call instead of going out as an empty number.
- A token whose `expires_in` is not a positive number lasts three minutes: a negative one asked a new token
  before every call, and "Infinity" was never renewed.
