# Changelog

The `mbongo` Python package. Versions follow [Semantic Versioning](https://semver.org), on their own: the
Mbongo server has its own [changelog](https://github.com/chrismoussounda/mbongo/blob/main/CHANGELOG.md).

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
