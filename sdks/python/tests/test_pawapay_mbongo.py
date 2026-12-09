"""Runs against a running Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary)."""

from __future__ import annotations

import contextlib
import json
import random
import threading
import time
import uuid
from collections.abc import Iterator
from dataclasses import dataclass
from decimal import Decimal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest

from mbongo import (
    Pawapay,
    PawapayDuplicateError,
    PawapayError,
    PawapayPayoutInput,
    parse_pawapay_callback,
    parse_pawapay_payout_callback,
    parse_pawapay_refund_callback,
)
from mbongo.testing import Mbongo, MbongoAdminError

FAST = {"interval": 0.1, "timeout": 5.0}


@dataclass
class Received:
    headers: list[tuple[str, str]]
    body: bytes


class Callbacks:
    def __init__(self) -> None:
        self.received: list[Received] = []
        received = self.received

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                received.append(Received(list(self.headers.items()), body))
                self.send_response(200)
                self.end_headers()

            def log_message(self, format: str, *args: object) -> None:
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}/pawapay/callback"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def find(self, id: str, timeout: float = 5.0) -> Received:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            for r in self.received:
                body = json.loads(r.body)
                if (body.get("refundId") or body.get("payoutId") or body.get("depositId")) == id:
                    return r
            time.sleep(0.05)
        raise AssertionError(f"no callback for {id}")


@pytest.fixture(scope="module")
def callbacks() -> Iterator[Callbacks]:
    c = Callbacks()
    yield c
    c.server.shutdown()
    c.server.server_close()


@dataclass
class Client:
    pawapay: Pawapay
    account_id: str


@pytest.fixture
def make(mbongo: Mbongo, callbacks: Callbacks) -> Iterator[Any]:
    made: list[Pawapay] = []

    def make(signed_callbacks: bool = True) -> Client:
        account = mbongo.pawapay.create_account(
            "Acme Shop", callback_url=callbacks.url, signed_callbacks=signed_callbacks
        )
        p = Pawapay("mock", base_url=mbongo.url, api_token=account.token, callback_url=callbacks.url, timeout=3.0)
        made.append(p)
        return Client(p, account.id)

    yield make
    for p in made:
        p.close()


def test_completes_a_sandbox_test_number_with_a_callback_whose_signature_verifies(
    make: Any, callbacks: Callbacks
) -> None:
    pawapay = make().pawapay
    id = pawapay.deposit("100", "242063456789", client_reference_id="order 1")
    d = pawapay.wait_for_deposit(id, **FAST)
    assert (d.deposit_id, d.status, d.client_reference_id) == (id, "COMPLETED", "order 1")

    cb = callbacks.find(id)
    assert pawapay.verify_callback(cb.headers, cb.body) is True
    assert pawapay.verify_callback(cb.headers, cb.body.replace(b"COMPLETED", b"FAILED")) is False
    assert parse_pawapay_callback(cb.body).status == "COMPLETED"


def test_gives_a_test_numbers_failure_code(make: Any, callbacks: Callbacks) -> None:
    pawapay = make(signed_callbacks=False).pawapay
    id = pawapay.deposit(100, "242053456049")
    d = pawapay.wait_for_deposit(id, **FAST)
    assert d.status == "FAILED"
    assert d.failure_reason and d.failure_reason.code == "INSUFFICIENT_BALANCE"
    cb = callbacks.find(id)
    assert pawapay.verify_callback(cb.headers, cb.body) is None


def test_waits_for_the_payer_then_completes_once_mbongo_approves_for_them(make: Any, mbongo: Mbongo) -> None:
    c = make()
    phone = f"24206{random.randrange(9_000_000):07d}"
    mbongo.create_customer("mtn", phone, "XAF", balance=50_000)
    id = c.pawapay.deposit(1500, phone)
    assert c.pawapay.get_deposit(id).status == "PROCESSING"

    mbongo.pawapay.approve(c.account_id, id)
    d = c.pawapay.wait_for_deposit(id, **FAST)
    assert (d.status, d.amount) == ("COMPLETED", "1500.00")


def test_refuses_a_reused_deposit_id_a_bad_amount_and_a_bad_token(make: Any, mbongo: Mbongo) -> None:
    pawapay = make().pawapay
    id = str(uuid.uuid4())
    pawapay.deposit(100, "242063456789", deposit_id=id)
    with pytest.raises(PawapayDuplicateError):
        pawapay.deposit(100, "242063456789", deposit_id=id)
    with pytest.raises(PawapayError) as e:
        pawapay.deposit("100000000", "242063456789")
    assert (e.value.code, e.value.outcome_unknown) == ("AMOUNT_OUT_OF_BOUNDS", False)
    with Pawapay("mock", base_url=mbongo.url, api_token="not-a-token") as bad, pytest.raises(PawapayError) as e:
        bad.get_deposit(str(uuid.uuid4()))
    assert e.value.status == 401


def test_predicts_the_provider_and_reads_the_active_configuration(make: Any) -> None:
    pawapay = make().pawapay
    assert pawapay.predict_provider("+242 05 345 6789").provider == "AIRTEL_COG"
    conf = pawapay.active_conf(country="COG", operation_type="DEPOSIT")
    cog = next(c for c in conf["countries"] if c["country"] == "COG")
    assert sorted(p["provider"] for p in cog["providers"]) == ["AIRTEL_COG", "MTN_MOMO_COG"]


def test_pays_out_from_the_funded_wallet_with_a_signed_callback_and_takes_the_fee_on_completion(
    make: Any, mbongo: Mbongo, callbacks: Callbacks
) -> None:
    c = make()
    mbongo.pawapay.fund(c.account_id, "MTN_MOMO_COG", 10_000)
    [cog] = c.pawapay.wallet_balances(country="COG")
    assert (cog.country, cog.currency) == ("COG", "XAF")
    before = Decimal(cog.balance)

    id = c.pawapay.payout(1000, "242063456789", client_reference_id="w-1")
    o = c.pawapay.wait_for_payout(id, **FAST)
    assert (o.payout_id, o.status, o.amount, o.client_reference_id, o.provider) == (
        id,
        "COMPLETED",
        "1000.00",
        "w-1",
        "MTN_MOMO_COG",
    )
    assert Decimal(c.pawapay.wallet_balances()[0].balance) == before - 1010

    cb = callbacks.find(id)
    assert c.pawapay.verify_callback(cb.headers, cb.body) is True
    assert parse_pawapay_payout_callback(cb.body).status == "COMPLETED"
    c.pawapay.resend_payout_callback(id)


def test_gives_a_payout_test_numbers_failure_and_sends_a_bulk_payout_item_by_item(make: Any, mbongo: Mbongo) -> None:
    c = make(signed_callbacks=False)
    mbongo.pawapay.fund(c.account_id, "MTN_MOMO_COG", 10_000)
    results = c.pawapay.payouts(
        [
            PawapayPayoutInput(100, "242063456089"),
            PawapayPayoutInput(100, "242063456789"),
            PawapayPayoutInput(100, "242063456789", customer_message="no"),
        ]
    )
    assert [r.status for r in results] == ["ACCEPTED", "ACCEPTED", "REJECTED"]
    assert results[2].failure_reason and results[2].failure_reason.code == "INVALID_PARAMETER"
    failed = c.pawapay.wait_for_payout(results[0].payout_id, **FAST)
    assert failed.failure_reason and (failed.status, failed.failure_reason.code) == ("FAILED", "RECIPIENT_NOT_FOUND")
    assert c.pawapay.wait_for_payout(results[1].payout_id, **FAST).status == "COMPLETED"
    assert c.pawapay.get_payout(results[2].payout_id).status == "NOT_FOUND"


def test_fails_a_payout_left_enqueued(make: Any, mbongo: Mbongo) -> None:
    c = make(signed_callbacks=False)
    mbongo.pawapay.fund(c.account_id, "AIRTEL_COG", 10_000)
    rule = mbongo.faults.add("pawapay", "stuck", client=c.account_id, operation="payout")
    try:
        id = c.pawapay.payout(500, "242053456789")
        assert c.pawapay.get_payout(id).status == "ENQUEUED"
        c.pawapay.fail_enqueued_payout(id)
        o = c.pawapay.wait_for_payout(id, **FAST)
        assert o.failure_reason and (o.status, o.failure_reason.code) == ("FAILED", "MANUALLY_CANCELLED")
        with pytest.raises(PawapayError) as e:
            c.pawapay.fail_enqueued_payout(id)
        assert e.value.code == "INVALID_STATE"
    finally:
        with contextlib.suppress(MbongoAdminError):
            mbongo.faults.remove(rule.id)


def test_refunds_part_of_a_completed_deposit_and_no_more_than_it(
    make: Any, mbongo: Mbongo, callbacks: Callbacks
) -> None:
    c = make()
    mbongo.pawapay.fund(c.account_id, "MTN_MOMO_COG", 10_000)
    deposit_id = c.pawapay.deposit("1000", "242063456789")
    assert c.pawapay.wait_for_deposit(deposit_id, **FAST).status == "COMPLETED"

    id = c.pawapay.refund(deposit_id, 400, client_reference_id="r-1")
    r = c.pawapay.wait_for_refund(id, **FAST)
    assert (r.refund_id, r.status, r.amount) == (id, "COMPLETED", "400.00")
    cb = callbacks.find(id)
    assert c.pawapay.verify_callback(cb.headers, cb.body) is True
    assert parse_pawapay_refund_callback(cb.body).refund_id == id
    c.pawapay.resend_refund_callback(id)

    with pytest.raises(PawapayError) as e:
        c.pawapay.refund(deposit_id, 700)
    assert e.value.code == "INVALID_AMOUNT"
    with pytest.raises(PawapayError) as e:
        c.pawapay.fail_enqueued_refund(id)
    assert e.value.code == "INVALID_STATE"
