"""Runs the Python SDK's pawaPay client against pawaPay's sandbox and fails on any answer the SDK does not expect:
deposits, payouts, refunds and wallet balances. Payouts and refunds are paid from the sandbox wallet.

Needs PAWAPAY_API_TOKEN (a sandbox token), or PAWAPAY_SANDBOX_ENV naming a file that holds it. The token is never
printed. Install the SDK first (pip install -e sdks/python). Run: python checks/sandbox/pawapay.py

Callbacks are not checked here: pawaPay sends them from its servers to the public URL set in its dashboard, and
checks/sandbox/pawapay.mjs covers them for the Node client.
"""

from __future__ import annotations

import os
import re
import sys
import uuid
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from typing import Any

from mbongo import (
    Pawapay,
    PawapayDeposit,
    PawapayDuplicateError,
    PawapayError,
    PawapayPayout,
    PawapayPayoutInput,
)


def token() -> str:
    if os.environ.get("PAWAPAY_API_TOKEN"):
        return os.environ["PAWAPAY_API_TOKEN"]
    file = os.environ.get("PAWAPAY_SANDBOX_ENV")
    if not file:
        raise SystemExit("set PAWAPAY_API_TOKEN or PAWAPAY_SANDBOX_ENV")
    with open(file, encoding="utf-8") as f:
        m = re.search(r"^PAWAPAY_API_TOKEN=(.+)$", f.read(), re.MULTILINE)
    if not m:
        raise SystemExit(f"no PAWAPAY_API_TOKEN in {file}")
    return m.group(1).strip().strip('"')


p = Pawapay("sandbox", api_token=token())
WAIT = {"timeout": 120.0, "interval": 3.0}
AMOUNT = os.environ.get("PAWAPAY_AMOUNT", "100")
results: list[tuple[bool, str, str]] = []


def check(name: str, fn: Callable[[], Any]) -> None:
    try:
        detail = fn()
        results.append((True, name, "" if detail is None else str(detail)))
    except Exception as e:
        results.append((False, name, f"{type(e).__name__}: {e}"))


def expect(cond: object, what: str) -> None:
    if not cond:
        raise AssertionError(what)


def raises(fn: Callable[[], Any]) -> BaseException | None:
    try:
        fn()
    except Exception as e:
        return e
    return None


def code(x: PawapayDeposit | PawapayPayout) -> str | None:
    return x.failure_reason.code if x.failure_reason else None


def parallel(cases: list[tuple[str, str, str | None]], run: Callable[[tuple[str, str, str | None]], None]) -> None:
    with ThreadPoolExecutor(len(cases)) as ex:
        list(ex.map(run, cases))


CASES: list[tuple[str, str, str | None]] = [
    ("242063456789", "COMPLETED", None),
    ("242063456029", "FAILED", "PAYER_NOT_FOUND"),
    ("242063456039", "FAILED", "PAYMENT_NOT_APPROVED"),
    ("242063456049", "FAILED", "INSUFFICIENT_BALANCE"),
    ("242063456069", "FAILED", "UNSPECIFIED_FAILURE"),
    ("242053456789", "COMPLETED", None),
    ("242053456039", "FAILED", "PAYMENT_NOT_APPROVED"),
    ("242053456049", "FAILED", "INSUFFICIENT_BALANCE"),
    ("242053456069", "FAILED", "UNSPECIFIED_FAILURE"),
]


def active_conf() -> str:
    conf = p.active_conf(country="COG", operation_type="DEPOSIT")
    cog = next((c for c in conf.get("countries", []) if c.get("country") == "COG"), None)
    expect(cog, "no COG in active-conf")
    out = []
    for pr in cog.get("providers", []):
        cur = next((c for c in pr.get("currencies", []) if c.get("currency") == "XAF"), {})
        dep = cur.get("operationTypes", {}).get("DEPOSIT", {})
        expect("minAmount" in dep and "maxAmount" in dep, f"no minAmount/maxAmount for {pr.get('provider')}")
        out.append(f"{pr.get('provider')} {dep.get('status')} min={dep['minAmount']} max={dep['maxAmount']}")
    return "; ".join(out)


check("active-conf COG DEPOSIT", active_conf)

for phone, want in [("+242 06 345 6789", "MTN_MOMO_COG"), ("242 05 345 6789", "AIRTEL_COG")]:

    def predict(phone: str = phone, want: str = want) -> str:
        r = p.predict_provider(phone)
        expect(r.provider == want, f"got {r.provider}")
        return f"{r.provider} {r.phone_number}"

    check(f"predict-provider {phone}", predict)


def unknown_deposit() -> None:
    d = p.get_deposit(str(uuid.uuid4()))
    expect(d.status == "NOT_FOUND", f"got {d.status}")


check("NOT_FOUND for an unknown depositId", unknown_deposit)

finals: list[PawapayDeposit] = []


def deposit_case(case: tuple[str, str, str | None]) -> None:
    phone, want, fail = case

    def run() -> str:
        id = p.deposit(AMOUNT, phone, client_reference_id="mbongo-check")
        d = p.wait_for_deposit(id, **WAIT)
        expect(d.status == want, f"got {d.status} {code(d) or ''}")
        if fail:
            expect(code(d) == fail, f"got {code(d)}")
        expect(d.client_reference_id == "mbongo-check", f"clientReferenceId came back as {d.client_reference_id}")
        finals.append(d)
        return id

    check(f"{phone} -> {want}{f' {fail}' if fail else ''}", run)


parallel(CASES, deposit_case)


def message_and_metadata() -> str:
    id = p.deposit(
        AMOUNT,
        "242063456789",
        customer_message="Mbongo check 42",
        metadata=[{"orderId": "o-42"}, {"email": "payer@example.com", "isPII": True}],
    )
    d = p.wait_for_deposit(id, **WAIT)
    expect(d.customer_message == "Mbongo check 42", f"customerMessage came back as {d.customer_message}")
    expect("o-42" in str(d.metadata), f"metadata came back as {d.metadata}")
    return f"metadata {d.metadata}"


check("customer_message and metadata come back", message_and_metadata)


def short_message() -> str:
    e = raises(lambda: p.deposit(AMOUNT, "242063456789", customer_message="ab"))
    expect(isinstance(e, PawapayError) and not e.outcome_unknown, f"got {e!r}")
    assert isinstance(e, PawapayError)
    return f"{e.status} {e.code}"


check("customer_message too short -> refused, not unknown", short_message)


def not_final() -> str:
    id = p.deposit(AMOUNT, "242063456129")
    d = p.wait_for_deposit(id, timeout=20.0, interval=3.0)
    expect(d.status not in ("COMPLETED", "FAILED"), f"got {d.status}")
    return d.status


check("242063456129 stays not final", not_final)


def duplicate_deposit() -> None:
    id = str(uuid.uuid4())
    p.deposit(AMOUNT, "242063456789", deposit_id=id)
    e = raises(lambda: p.deposit(AMOUNT, "242063456789", deposit_id=id))
    expect(isinstance(e, PawapayDuplicateError), f"got {e!r}")


check("same deposit_id twice -> DUPLICATE_IGNORED", duplicate_deposit)


def over_limit() -> str:
    e = raises(lambda: p.deposit("100000000", "242063456789"))
    expect(isinstance(e, PawapayError) and not e.outcome_unknown and e.code == "AMOUNT_OUT_OF_BOUNDS", f"got {e!r}")
    assert isinstance(e, PawapayError)
    return f"{e.status} {e.code}"


check("amount over the limit -> REJECTED AMOUNT_OUT_OF_BOUNDS", over_limit)


def wallet() -> str:
    b = p.wallet_balances(country="COG")
    expect(b and all(x.country == "COG" for x in b), f"got {b}")
    expect(any(x.currency == "XAF" for x in b), f"no XAF wallet in {b}")
    return "; ".join(f"{x.balance} {x.currency} provider={x.provider!r}" for x in b)


check("wallet balance for COG in XAF", wallet)

PAYOUT_CASES: list[tuple[str, str, str | None]] = [
    ("242063456789", "COMPLETED", None),
    ("242053456789", "COMPLETED", None),
    ("242063456089", "FAILED", "RECIPIENT_NOT_FOUND"),
    ("242053456119", "FAILED", "UNSPECIFIED_FAILURE"),
]
payouts: list[PawapayPayout] = []


def payout_case(case: tuple[str, str, str | None]) -> None:
    phone, want, fail = case

    def run() -> str:
        id = p.payout(AMOUNT, phone, client_reference_id="mbongo-check")
        o = p.wait_for_payout(id, **WAIT)
        expect(o.status == want, f"got {o.status} {code(o) or ''}")
        if fail:
            expect(code(o) == fail, f"got {code(o)}")
        expect(o.client_reference_id == "mbongo-check", f"clientReferenceId came back as {o.client_reference_id}")
        payouts.append(o)
        return id

    check(f"payout {phone} -> {want}{f' {fail}' if fail else ''}", run)


parallel(PAYOUT_CASES, payout_case)


def unknown_payout_refund() -> None:
    o = p.get_payout(str(uuid.uuid4()))
    r = p.get_refund(str(uuid.uuid4()))
    expect(o.status == "NOT_FOUND" and r.status == "NOT_FOUND", f"got {o.status} {r.status}")


check("NOT_FOUND for an unknown payout_id and refund_id", unknown_payout_refund)


def duplicate_payout() -> None:
    id = str(uuid.uuid4())
    p.payout(AMOUNT, "242063456789", payout_id=id)
    e = raises(lambda: p.payout(AMOUNT, "242063456789", payout_id=id))
    expect(isinstance(e, PawapayDuplicateError), f"got {e!r}")


check("same payout_id twice -> DUPLICATE_IGNORED", duplicate_payout)


def bulk() -> str:
    r = p.payouts(
        [PawapayPayoutInput(AMOUNT, "242063456789"), PawapayPayoutInput(AMOUNT, "242063456789", customer_message="ab")]
    )
    expect(len(r) == 2 and r[0].status == "ACCEPTED" and r[1].status == "REJECTED", f"got {[x.status for x in r]}")
    expect(not r[0].outcome_unknown and not r[1].outcome_unknown, "outcome_unknown set on a known result")
    return f"{r[0].status}, {r[1].status} {r[1].failure_reason.code if r[1].failure_reason else ''}"


check("bulk payout answers each item, in order", bulk)


def payout_actions() -> str:
    o = next((x for x in payouts if x.status == "COMPLETED"), None)
    expect(o, "no completed payout")
    assert o is not None
    p.resend_payout_callback(o.payout_id)
    e = raises(lambda: p.fail_enqueued_payout(o.payout_id))
    expect(isinstance(e, PawapayError) and e.code == "INVALID_STATE", f"got {e!r}")
    assert isinstance(e, PawapayError)
    return f"{e.status} {e.code}"


check("payout: resend callback of a final one, fail-enqueued refused", payout_actions)


def refunds() -> str:
    d = next((x for x in finals if x.status == "COMPLETED"), None)
    expect(d and d.amount, "no completed deposit")
    assert d is not None and d.amount is not None
    part = str(max(1, int(float(d.amount)) // 2))
    id = p.refund(d.deposit_id, part, client_reference_id="mbongo-check")
    r = p.wait_for_refund(id, **WAIT)
    expect(r.status == "COMPLETED", f"got {r.status} {r.failure_reason.code if r.failure_reason else ''}")
    p.resend_refund_callback(id)
    failed = raises(lambda: p.fail_enqueued_refund(id))
    expect(isinstance(failed, PawapayError) and failed.code == "INVALID_STATE", f"fail-enqueued gave {failed!r}")
    e = raises(lambda: p.refund(d.deposit_id, d.amount or ""))
    expect(isinstance(e, PawapayError) and not e.outcome_unknown and e.code == "INVALID_AMOUNT", f"got {e!r}")
    return f"{part} of {d.amount}: {r.status}; then INVALID_AMOUNT"


check("refund part of a completed deposit, then more than is left -> INVALID_AMOUNT", refunds)


def unknown_deposit_refund() -> None:
    e = raises(lambda: p.refund(str(uuid.uuid4()), AMOUNT))
    expect(isinstance(e, PawapayError) and e.code == "DEPOSIT_NOT_FOUND", f"got {e!r}")


check("refund of an unknown deposit -> DEPOSIT_NOT_FOUND", unknown_deposit_refund)


def bad_token() -> str:
    with Pawapay("sandbox", api_token="not-a-token") as bad:
        e = raises(lambda: bad.get_deposit(str(uuid.uuid4())))
    expect(isinstance(e, PawapayError) and e.status in (401, 403), f"got {e!r}")
    assert isinstance(e, PawapayError)
    return f"{e.status} {e.code}"


check("bad token -> 401/403", bad_token)

p.close()
for ok, name, detail in results:
    print(f"{'ok  ' if ok else 'FAIL'} {name}{f': {detail}' if detail else ''}")
failed = sum(1 for r in results if not r[0])
print(f"{len(results) - failed}/{len(results)} passed (callbacks not checked)")
sys.exit(1 if failed else 0)
