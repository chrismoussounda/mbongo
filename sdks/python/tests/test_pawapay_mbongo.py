"""Runs against a running Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary)."""

from __future__ import annotations

import os
import random
import threading
import time
import uuid
from collections.abc import Iterator
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import httpx
import pytest

from mbongo import Pawapay, PawapayDuplicateError, PawapayError, parse_pawapay_callback
from mbongo.testing import Mbongo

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

    def find(self, deposit_id: str, timeout: float = 5.0) -> Received:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            for r in self.received:
                if parse_pawapay_callback(r.body).deposit_id == deposit_id:
                    return r
            time.sleep(0.05)
        raise AssertionError(f"no callback for {deposit_id}")


@pytest.fixture(scope="module")
def callbacks() -> Iterator[Callbacks]:
    c = Callbacks()
    yield c
    c.server.shutdown()
    c.server.server_close()


def admin(mb: Mbongo, method: str, path: str, body: Any = None) -> Any:
    res = httpx.request(
        method, mb.url + path, json=body, headers={"Authorization": f"Bearer {os.environ['MBONGO_ADMIN_TOKEN']}"}
    )
    assert res.is_success, f"{method} {path}: {res.status_code} {res.text}"
    return res.json() if res.content else None


@dataclass
class Client:
    pawapay: Pawapay
    account_id: str


@pytest.fixture
def make(mbongo: Mbongo, callbacks: Callbacks) -> Iterator[Any]:
    made: list[Pawapay] = []

    def make(signed_callbacks: bool = True) -> Client:
        account = admin(
            mbongo,
            "POST",
            "/_mbongo/pawapay/accounts",
            {"name": "Acme Shop", "callbackUrl": callbacks.url, "signedCallbacks": signed_callbacks},
        )
        p = Pawapay("mock", base_url=mbongo.url, api_token=account["token"], callback_url=callbacks.url, timeout=3.0)
        made.append(p)
        return Client(p, account["id"])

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

    admin(mbongo, "POST", f"/_mbongo/pawapay/{c.account_id}/deposits/{id}/approve")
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
