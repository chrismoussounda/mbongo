# mbongo (Python SDK)

MTN MoMo clients for Python that run the same code against three targets:

| mode | MTN |
| --- | --- |
| `mock` | [Mbongo](https://github.com/chrismoussounda/mbongo), the MTN and Airtel mock (your URL); XAF, or EUR for a `sandbox` API user |
| `sandbox` | `https://sandbox.momodeveloper.mtn.com`, environment `sandbox`, EUR |
| `live` | MTN Congo, `https://momoapi.momo.africa`, environment `mtncongo`, XAF |

Only the options change between modes. An app built on the mock goes live with new keys, not a new integration.
Airtel Money comes in a later version.

Python 3.10 or later. Sync (`Mtn`) and async (`AsyncMtn`) clients on [httpx](https://www.python-httpx.org), typed.

```sh
pip install mbongo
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

## Develop

```sh
pip install -e ".[dev]"
ruff check . && ruff format --check .
mypy
pytest   # unit tests; set MBONGO_URL and MBONGO_ADMIN_TOKEN to run the tests against a running Mbongo too
```

## License

MIT
