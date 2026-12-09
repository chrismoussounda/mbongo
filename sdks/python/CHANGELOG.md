# Changelog

The `mbongo` Python package. Versions follow [Semantic Versioning](https://semver.org), on their own: the
Mbongo server has its own [changelog](https://github.com/chrismoussounda/mbongo/blob/main/CHANGELOG.md).

## 0.2.0 (2026-12-09)

- `Pawapay` and `AsyncPawapay` for pawaPay's merchant API v2: deposits (`deposit`, `get_deposit`,
  `wait_for_deposit`, `resend_deposit_callback`), payouts (`payout`, bulk `payouts`, `get_payout`,
  `wait_for_payout`, `resend_payout_callback`, `fail_enqueued_payout`), refunds (`refund`, `get_refund`,
  `wait_for_refund`, `resend_refund_callback`, `fail_enqueued_refund`), `wallet_balances`, `predict_provider`,
  `active_conf`, signed callback checks (`verify_callback`, with `pip install 'mbongo[pawapay]'`),
  `parse_pawapay_callback`, `parse_pawapay_payout_callback` and `parse_pawapay_refund_callback`. Mock (Mbongo),
  sandbox and live.
- `mbongo.testing`: `mb.pawapay` makes, changes and funds accounts and answers deposits for the payer; fault rules
  and the report take `operator="pawapay"`.

## 0.1.0 (2026-12-06)

First version, for Python 3.10 or later.

- `Mtn` and `AsyncMtn` for MTN MoMo: collections, disbursements and sandbox API users, with
  `parse_mtn_callback`. The same code runs against Mbongo, MTN's sandbox and MTN Congo: only the mode changes.
- `Airtel` and `AsyncAirtel` for Airtel Money Congo: collections, refunds, disbursements, cash-in, cash-out, user
  and balance, with `parse_airtel_callback`, which checks the callback hash. Sending the PIN needs
  `pip install 'mbongo[airtel]'`.
- A lost answer raises `MtnNoAnswerError` or `AirtelNoAnswerError`, and an error whose `outcome_unknown` is true
  means the payment may exist: ask its status with the same id before sending it again.
- `mbongo.testing` drives Mbongo from your tests (keys, apps, wallets, the payer's answer, fault rules, the
  report), and the `mbongo` pytest fixture reads `MBONGO_URL` and `MBONGO_ADMIN_TOKEN`.
