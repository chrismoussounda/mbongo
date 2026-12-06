# mbongo (Python SDK)

MTN MoMo and Airtel Money Congo clients for Python that run the same code against three targets:

| mode | MTN | Airtel |
| --- | --- | --- |
| `mock` | [Mbongo](https://github.com/chrismoussounda/mbongo), the MTN and Airtel mock (your URL); XAF, or EUR for a `sandbox` API user | Mbongo (your URL) |
| `sandbox` | `https://sandbox.momodeveloper.mtn.com`, environment `sandbox`, EUR | Airtel's staging, `https://openapiuat.airtel.cg` |
| `live` | MTN Congo, `https://momoapi.momo.africa`, environment `mtncongo`, XAF | `https://openapi.airtel.cg` |

Only the options change between modes. An app built on the mock goes live with new keys, not a new integration.

Python 3.10 or later. Sync (`Mtn`, `Airtel`) and async (`AsyncMtn`, `AsyncAirtel`) clients on
[httpx](https://www.python-httpx.org), typed.

```sh
pip install mbongo
pip install 'mbongo[airtel]'   # to send Airtel's PIN, for disbursements and cash-in
```

## Quick start

```python
import os
from mbongo import Mtn, MtnKeys

mtn = Mtn(
    "mock",  # "sandbox" or "live" later
    base_url="http://localhost:8080",  # mock mode only
    collection=MtnKeys(
        subscription_key=os.environ["MTN_COLLECTION_KEY"],
        api_user=os.environ["MTN_API_USER"],
        api_key=os.environ["MTN_API_KEY"],
    ),
    callback_url="https://example.com/momo/callback",
)

reference_id = mtn.collection.request_to_pay(1500, "242061234567", "order-42")
# Save reference_id with the order before anything else.

status = mtn.collection.wait_for(reference_id)  # or wait for your callback
if status.status == "SUCCESSFUL":
    ...  # deliver
elif status.status == "FAILED":
    print(status.reason)  # APPROVAL_REJECTED, EXPIRED, NOT_ENOUGH_FUNDS...
```

`request_to_pay` returns once MTN has accepted the request (HTTP 202), not once the customer has paid. The customer
approves on their phone; follow the payment with `get_status`, `wait_for` or your callback.

The async client takes the same options and has the same calls, awaited:

```python
from mbongo import AsyncMtn

async with AsyncMtn("live", collection=keys) as mtn:
    reference_id = await mtn.collection.request_to_pay(1500, "242061234567", "order-42")
```

### Options

| option | default |
| --- | --- |
| `mode` | required: `"mock"`, `"sandbox"` or `"live"` |
| `base_url` | required in mock mode; MTN's URL for the mode otherwise |
| `target_environment` | `sandbox` in sandbox mode, `mtncongo` otherwise. In mock mode, pass `sandbox` for an API user made in Mbongo's sandbox environment |
| `currency` | `EUR` for the `sandbox` environment, `XAF` otherwise |
| `collection`, `disbursement` | `MtnKeys(subscription_key, api_user, api_key)` for each product you use |
| `callback_url` | sent as `X-Callback-Url`; its host must be the API user's `providerCallbackHost` |
| `timeout` | 30 seconds for each step of a call (connect, send, read), as httpx counts it |
| `http_client` | your own `httpx.Client` (`httpx.AsyncClient` for `AsyncMtn`); you close it. Otherwise close the client, or use it as a context manager |

### Calls

Collection (asking customers to pay):

- `request_to_pay(amount, phone, external_id, *, currency=None, payer_message="", payee_note="", reference_id=None, callback_url=None)`:
  returns the reference id
- `get_status(reference_id)`, `wait_for(reference_id, *, timeout=300, interval=5)`: an `MtnStatus`
  (`status`, `amount`, `currency`, `external_id`, `payer`, `financial_transaction_id`, `reason`, ...; `raw` is
  MTN's body). `wait_for` asks again after a 5xx, a 429 or no answer, and raises only once the time is up
- `get_balance()`, `is_active(id, type="msisdn")`: whether the account holder is active; `type` is `"msisdn"`
  (`242061234567`), `"email"` or `"party_code"`. MTN's sandbox environment does not answer it; Mbongo answers
  numbers only

Disbursement (payouts; nobody approves them):

- `transfer(...)`, `deposit(...)`: same arguments as `request_to_pay`, `phone` is the payee
- `refund(amount, reference_id_to_refund, external_id, ...)`: pays back a successful request to pay
- `get_status(kind, reference_id)`, `wait_for(kind, reference_id)` with `kind` `"transfer"`, `"deposit"` or `"refund"`
- `get_balance()`, `is_active(id, type="msisdn")` as for collection

Tokens are asked for you, kept until a minute before they expire, and asked again once if MTN refuses one.

Sandbox API users (MTN's sandbox, or Mbongo's `sandbox` environment; in production MTN's partner portal makes
them), with a subscription key only:

```python
mtn = Mtn("sandbox")
api_user = mtn.create_api_user(subscription_key, "example.com")
api_key = mtn.create_api_key(subscription_key, api_user)
mtn.get_api_user(subscription_key, api_user)  # MtnApiUser(provider_callback_host, target_environment)
```

## Retries: keep the reference

A request to pay or a payout can reach MTN even when its answer does not reach you. Sending it again under a
new reference can charge or pay twice. The SDK makes a UUID v4 reference for each call unless you give
`reference_id`:

- `MtnNoAnswerError` (timeout, network error or an answer that could not be read) or an `MtnError` with `outcome_unknown` (a 5xx): ask
  `get_status` with the same reference. If MTN does not know it (404), send again **with the same
  `reference_id`**, never a new one. If that gets the same error again, stop: MTN refused the call. It answers
  some refusals with a 500, such as `INVALID_CURRENCY`.
- `MtnDuplicateError` (409): the reference was used before, so the payment exists. Ask its status.
- Any other `MtnError` (4xx): MTN refused the call. `status`, `code` and `body` say why.
- A failed token call comes before the payment is sent: an `MtnError` with `outcome_unknown` false, or the
  httpx error when no answer came. Sending again is safe.

`external_id` is your own id. MTN does not refuse a repeat of it, so it does not protect you against double payments.

## Callbacks

MTN sends the callback as a PUT to the `callback_url` of the call. The body may not hold the reference, so put it
in the URL. MTN does not sign callbacks: anyone can send one, so confirm with `get_status` before delivering:

```python
import uuid
from mbongo import parse_mtn_callback

reference_id = str(uuid.uuid4())  # save it with the order before the call
mtn.collection.request_to_pay(
    1500,
    "242061234567",
    "order-42",
    reference_id=reference_id,
    callback_url=f"https://example.com/momo/callback/{reference_id}",
)

# In your web framework, for PUT /momo/callback/<ref>: answer 200 first, then
cb = parse_mtn_callback(request_body, ref)  # raises ValueError on a body that is not a callback
confirmed = mtn.collection.get_status(cb.reference_id)
# act on confirmed.status, once per reference
```

Callbacks can arrive late, twice or not at all, so keep polling for payments still pending.

## Airtel Money Congo

```python
import os
from mbongo import Airtel

airtel = Airtel(
    "mock",  # "sandbox" or "live" later
    base_url="http://localhost:8080",  # mock mode only
    client_id=os.environ["AIRTEL_CLIENT_ID"],
    client_secret=os.environ["AIRTEL_CLIENT_SECRET"],
    pin=os.environ.get("AIRTEL_PIN"),  # only for disbursements and cash-in
)

id = airtel.collect(1500, "051234567", "order 42")
# Save id with the order before anything else.

s = airtel.wait_for_payment(id)  # or wait for your callback
if s.status == "TS":
    ...  # deliver; keep s.airtel_money_id to refund
```

`collect` sends the USSD prompt and returns once Airtel has taken it, not once paid. Statuses: `TIP` in progress,
`TS` paid, `TF` failed, `TE` expired, `TA` ambiguous. `TA` is not a failure: ask again later. `wait_for_payment`
keeps asking through `TIP`, `TA` and lost or 5xx answers, until a final status or the time is up. `AsyncAirtel`
takes the same options and has the same calls, awaited.

| option | default |
| --- | --- |
| `mode`, `base_url`, `timeout`, `http_client` | as for MTN |
| `client_id`, `client_secret` | required: the app's keys |
| `pin` | the app's PIN, for disbursements and cash-in; encrypted before it is sent, which needs `mbongo[airtel]` |
| `public_key` | Airtel's RSA key in Base64, as the portal shows it; asked from Airtel when not given |
| `country`, `currency` | `CG`, `XAF` |

Calls: `collect(amount, phone, reference, id=None)`, `get_payment(id)`, `wait_for_payment(id, timeout=300,
interval=5)`, `refund(airtel_money_id)` (full amount, once), `disburse(amount, phone, reference, id=None)`
(returns the status, like `cash_in`; give its `id` to `get_disbursement`), `get_disbursement(id)`, `wait_for_disbursement(id)`, `get_balance()` (`amount` is a `Decimal`), `get_user(phone)`
(KYC: names, grade, `is_barred`, `registration_status`; an unknown number raises `AirtelError`). Amounts are an
`int`, `float`, `str` or `Decimal`. Numbers are sent national, without 242 or 00242: `+242 05 123 4567` becomes
`051234567` (`airtel_number`); a number with no digits raises `ValueError` before any call. Tokens last three
minutes; they are renewed for you.

`cash_in(amount, phone, reference, id=None)` pays the customer from the app's wallet (needs the PIN);
`cash_out(...)`, same arguments, takes from the customer's wallet with no prompt documented. Both return the
status: `TS` once Airtel's code says paid, otherwise the status as Airtel gives it. Ask it later with
`get_payment(id)`, like a collection's. A short customer raises `AirtelError` with code `DP01000001007`.

Retries work as for MTN, with your transaction `id` in place of the reference: on `AirtelNoAnswerError` or an
`AirtelError` with `outcome_unknown` (5xx, 408, an ambiguous `…00` code, `ROUTER117`, a 200 with no code), ask
the status of the same `id`. `AirtelDuplicateError` means the id was used before (disbursements, cash-in,
cash-out). Airtel's docs give no duplicate code for collections: a reused collection id comes back as a plain
`AirtelError`, so ask `get_payment` for that id before anything else. Refusals come as HTTP 200 with Airtel's code
in `code`, such as `DP00800001010` (unknown number) or `ROUTER115` (wrong PIN). On `ROUTER116` (PIN encrypted with
another key), the SDK fetches Airtel's key again and sends once more with the same id, unless you gave
`public_key`.

Refunds have no status call. On `AirtelNoAnswerError` from `refund`, check your balance before sending it again:
Mbongo refuses a second refund of one payment, but Airtel's docs don't say whether Airtel does.

Airtel posts callbacks to the one URL set in the app's settings. With a callback key there, check the `hash`.
Give the body as the text or bytes received, so the hash is checked on the bytes Airtel sent:

```python
from mbongo import parse_airtel_callback

# In your web framework, for POST /airtel/callback: answer 200 first, then
try:
    # Raises ValueError if the hash is wrong, or if the body has a hash and the key is missing or empty.
    cb = parse_airtel_callback(request_body, os.environ.get("AIRTEL_CALLBACK_KEY"))
    confirmed = airtel.get_payment(cb.id)
    # act on confirmed.status, once per id
except ValueError:
    pass  # log it: the status poll still catches the payment
```

Airtel's docs don't say which bytes the hash covers; the SDK follows Mbongo (the `transaction` object). Without a
key and a hash, anyone can send a callback: confirm with `get_payment` before delivering.

## Testing with Mbongo: `mbongo.testing`

`mbongo.testing` drives Mbongo itself: keys, customer wallets, the customer's answer, faults and the report of
your integration's mistakes. It works in mock mode only. Start Mbongo with an admin token:

```sh
docker run --rm -p 8080:8080 -e MBONGO_ADMIN_TOKEN=dev-admin ghcr.io/chrismoussounda/mbongo:latest
```

```python
from mbongo import Mtn
from mbongo.testing import Mbongo

mb = Mbongo("http://localhost:8080", "dev-admin")

keys = mb.mtn.create_keys("collection", provider_callback_host="localhost")
mb.create_customer("mtn", "242061234567", "XAF", balance=50_000)
mb.report.start_run(operator="mtn", client=keys.api_user)

mtn = Mtn("mock", base_url=mb.url, collection=keys)
reference_id = mtn.collection.request_to_pay(1500, "242061234567", "o-1")

mb.mtn.approve(keys.api_user, reference_id)  # the customer approves; or mb.mtn.refuse(...)
mtn.collection.wait_for(reference_id)  # SUCCESSFUL

# Raises a ReportError (an AssertionError) listing your integration's mistakes, such as a
# payment whose status was never asked or a retry under a new reference.
mb.report.expect_clean(operator="mtn", client=keys.api_user)
```

For Airtel, the same with an app:

```python
from mbongo import Airtel

app = mb.airtel.create_app("my app", callback_url="http://localhost:3000/airtel/callback")
mb.create_customer("airtel", "051234567", "XAF", balance=50_000)
airtel = Airtel("mock", base_url=mb.url, client_id=app.client_id, client_secret=app.client_secret, pin=app.pin)
id = airtel.collect(1500, "051234567", "o-1")
mb.airtel.approve(app.client_id, id)  # or mb.airtel.refuse(...)
```

Payouts, cash-in and refunds pay from the app's own wallet, which starts empty in Mbongo: fund it first (with
MTN and Airtel, the account is topped up outside the API). An MTN refund finds the payment only when the
disbursement keys were made with the same `partner` as the collection keys:

```python
keys = mb.mtn.create_keys("collection", partner="shop")
payout_keys = mb.mtn.create_keys("disbursement", partner="shop")
mb.mtn.fund(payout_keys.api_user, 100_000)
mb.airtel.fund(app.client_id, 100_000)

mtn = Mtn("mock", base_url=mb.url, collection=keys, disbursement=payout_keys)
mtn.disbursement.refund(1500, reference_id, "refund-1")  # reference_id: a successful request to pay
```

`AsyncMbongo` is the same, awaited.

### pytest

Installing the package adds a `mbongo` fixture: an `Mbongo` built from `MBONGO_URL` and `MBONGO_ADMIN_TOKEN`.
A test that asks for it is skipped when either is unset.

```python
def test_checkout(mbongo):
    keys = mbongo.mtn.create_keys("collection")
    ...
    mbongo.report.expect_clean(operator="mtn", client=keys.api_user)
```

### Faults

```python
# The next request to pay is made, but its answer is lost: request_to_pay raises MtnNoAnswerError.
mb.faults.add("mtn", "answer_lost", client=keys.api_user, operation="requesttopay")
```

Faults: `answer_lost`, `error_after_money`, `slow`, `rate_limited`, `maintenance`, `token_revoked`, `stuck`,
`ambiguous`, `callback_never`, `callback_twice`, `callback_late`, `callback_before_answer`, described in
[docs/faults.md](https://github.com/chrismoussounda/mbongo/blob/main/docs/faults.md). The full admin API is in
[docs/openapi.json](https://github.com/chrismoussounda/mbongo/blob/main/docs/openapi.json).

## Going to sandbox, then live

1. `Mtn("sandbox", ...)`, with the keys from [MTN's developer portal](https://momodeveloper.mtn.com) (an API user
   made through `/v1_0/apiuser`). Amounts are in EUR. Test numbers: `46733123450` fails with
   `INTERNAL_PROCESSING_ERROR`, `46733123451` `APPROVAL_REJECTED`, `46733123452` `EXPIRED`, `46733123453` stays
   `PENDING`, `46733123454` stays `CREATED`, `56733123453` succeeds. Other numbers fail with other reasons, such
   as `46733123459` `INVALID_CALLBACK_URL_HOST`. The sandbox does not answer `is_active`, and sometimes not
   `get_balance` (500 or 503).
2. `Mtn("live", ...)`, with the keys MTN Congo gives you. Nothing else changes.

For Airtel, `Airtel("sandbox", ...)` calls Airtel's staging with the app's staging keys, and `Airtel("live", ...)`
production. Not yet checked against Airtel's staging: only against Mbongo and Airtel's docs.

## Develop

```sh
pip install -e ".[dev,airtel]"
ruff check . && ruff format --check .
mypy
pytest   # unit tests; set MBONGO_URL and MBONGO_ADMIN_TOKEN to run the tests against a running Mbongo too
```

## License

MIT
