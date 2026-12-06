"""Runs against a running Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary)."""

from __future__ import annotations

import itertools
import random
import threading
import time
from collections.abc import Iterator
from decimal import Decimal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

from mbongo import Airtel, AirtelError, AirtelNoAnswerError, parse_airtel_callback
from mbongo.testing import AirtelApp, Mbongo

_n = itertools.count(random.randrange(9_000_000))
FAST = {"interval": 0.1, "timeout": 5.0}


def phone() -> str:
    return f"05{next(_n):07d}"


class Callbacks:
    def __init__(self) -> None:
        self.bodies: list[bytes] = []
        received = self.bodies

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                received.append(self.rfile.read(int(self.headers.get("Content-Length", 0))))
                self.send_response(200)
                self.end_headers()

            def log_message(self, format: str, *args: object) -> None:
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}/airtel"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def find(self, id: str, timeout: float = 5.0) -> bytes:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            for b in self.bodies:
                if id.encode() in b:
                    return b
            time.sleep(0.05)
        raise AssertionError(f"no callback for {id}")


@pytest.fixture(scope="module")
def callbacks() -> Iterator[Callbacks]:
    c = Callbacks()
    yield c
    c.server.shutdown()
    c.server.server_close()


@pytest.fixture
def mb(mbongo: Mbongo) -> Mbongo:
    mbongo.faults.clear()
    return mbongo


class Client:
    def __init__(self, mb: Mbongo, callback_url: str, callback_key: str | None = None, pin: str | None = None) -> None:
        self.app: AirtelApp = mb.airtel.create_app(
            f"sdk {next(_n)}", callback_url=callback_url, callback_key=callback_key, pin=pin
        )
        mb.report.start_run(operator="airtel", client=self.app.client_id)
        self.airtel = Airtel(
            "mock",
            base_url=mb.url,
            client_id=self.app.client_id,
            client_secret=self.app.client_secret,
            pin=self.app.pin,
            timeout=3.0,
        )

    @property
    def id(self) -> str:
        return self.app.client_id


@pytest.fixture
def client(mb: Mbongo, callbacks: Callbacks) -> Iterator[Client]:
    c = Client(mb, callbacks.url)
    with c.airtel:
        yield c


@pytest.fixture
def payouts(mb: Mbongo, callbacks: Callbacks) -> Iterator[Client]:
    c = Client(mb, callbacks.url, pin="4321")
    with c.airtel:
        yield c


def payer(mb: Mbongo, balance: int = 50_000) -> str:
    p = phone()
    mb.create_customer("airtel", p, "XAF", balance=balance)
    return p


def test_gets_paid_once_the_payer_approves_with_a_signed_callback_and_a_clean_report(
    mb: Mbongo, callbacks: Callbacks
) -> None:
    c = Client(mb, callbacks.url, callback_key="secret-key")
    with c.airtel as airtel:
        id = airtel.collect(1500, f"+242 {payer(mb)}", "order 1")
        assert airtel.get_payment(id).status == "TIP"

        mb.airtel.approve(c.id, id)
        s = airtel.wait_for_payment(id, **FAST)
        assert (s.id, s.status) == (id, "TS")
        assert s.airtel_money_id and s.airtel_money_id.startswith("MP")

    cb = callbacks.find(id)
    got = parse_airtel_callback(cb, "secret-key")
    assert (got.id, got.status, got.airtel_money_id) == (id, "TS", s.airtel_money_id)
    with pytest.raises(ValueError, match="hash"):
        parse_airtel_callback(cb, "wrong-key")

    mb.report.expect_clean(operator="airtel", client=c.id, warnings=True)


def test_sees_a_refusal_as_tf(mb: Mbongo, client: Client) -> None:
    id = client.airtel.collect(100, payer(mb), "order 2")
    mb.airtel.refuse(client.id, id)
    assert client.airtel.wait_for_payment(id, **FAST).status == "TF"


def test_raises_airtels_code_for_an_unknown_number(client: Client) -> None:
    with pytest.raises(AirtelError) as e:
        client.airtel.collect(100, "0699999999", "x")
    assert (e.value.code, e.value.outcome_unknown) == ("DP00800001010", False)


def test_refunds_a_paid_collection_pays_out_with_the_encrypted_pin_and_reads_the_balance(
    mb: Mbongo, payouts: Client
) -> None:
    airtel = payouts.airtel
    p = payer(mb)
    mb.airtel.fund(payouts.id, 100_000)

    id = airtel.collect(3000, p, "order 3")
    mb.airtel.approve(payouts.id, id)
    paid = airtel.wait_for_payment(id, **FAST)
    assert paid.airtel_money_id
    assert airtel.refund(paid.airtel_money_id).status == "TS"

    d = airtel.disburse(2000, p, "payout 1")
    assert d.status == "TS"
    assert airtel.wait_for_disbursement(d.id, **FAST).status == "TS"
    b = airtel.get_balance()
    assert (b.currency, b.amount) == ("XAF", Decimal(98_000))


def test_pays_by_cash_in_takes_by_cash_out_and_reads_who_holds_a_number(mb: Mbongo, payouts: Client) -> None:
    airtel = payouts.airtel
    p = payer(mb, 10_000)
    mb.airtel.fund(payouts.id, 20_000)

    cin = airtel.cash_in(5000, f"242{p}", "cash 1")
    assert (cin.status, cin.code) == ("TS", "DP01000001001")
    assert cin.airtel_money_id and cin.airtel_money_id.startswith("MP")
    s = airtel.get_payment(cin.id)
    assert (s.status, s.airtel_money_id) == ("TS", cin.airtel_money_id)

    cout = airtel.cash_out(12_000, p, "cash 2")
    assert (cout.status, cout.code) == ("TS", "DP01000001001")
    assert airtel.wait_for_payment(cout.id, **FAST).status == "TS"
    assert airtel.get_balance().amount == 27_000

    with pytest.raises(AirtelError) as e:
        airtel.cash_out(5000, p, "cash 3")
    assert (e.value.code, e.value.outcome_unknown) == ("DP01000001007", False)

    u = airtel.get_user(f"+242 {p}")
    assert (u.msisdn, u.is_barred, u.registration_status) == (p, False, "SUBS")
    with pytest.raises(AirtelError, match="User not found"):
        airtel.get_user("0699999999")
    mb.report.expect_clean(operator="airtel", client=payouts.id)


def test_refuses_a_payout_with_the_wrong_pin(mb: Mbongo, payouts: Client) -> None:
    app = payouts.app
    with (
        Airtel("mock", base_url=mb.url, client_id=app.client_id, client_secret=app.client_secret, pin="0000") as wrong,
        pytest.raises(AirtelError) as e,
    ):
        wrong.disburse(1, payer(mb), "r")
    assert e.value.code == "ROUTER115"


def test_gets_a_new_token_by_itself_when_airtel_revokes_the_one_it_has(mb: Mbongo, client: Client) -> None:
    p = payer(mb)
    client.airtel.get_balance()
    mb.faults.add("airtel", "token_revoked", client=client.id, operation="collection")
    id = client.airtel.collect(100, p, "order 4")
    assert client.airtel.get_payment(id).status == "TIP"


def test_recovers_a_lost_answer_with_the_same_id_and_waits_through_an_ambiguous_status(
    mb: Mbongo, client: Client
) -> None:
    p = payer(mb)
    mb.faults.add("airtel", "answer_lost", client=client.id, operation="collection")
    with pytest.raises(AirtelNoAnswerError) as e:
        client.airtel.collect(700, p, "order 5")
    id = e.value.id
    assert client.airtel.get_payment(id).status == "TIP"
    mb.airtel.approve(client.id, id)
    assert client.airtel.wait_for_payment(id, **FAST).status == "TS"

    mb.faults.add("airtel", "ambiguous", client=client.id, operation="collection", delay_seconds=1)
    amb = client.airtel.collect(100, p, "order 6")
    mb.airtel.approve(client.id, amb)
    assert client.airtel.get_payment(amb).status == "TA"
    assert client.airtel.wait_for_payment(amb, **FAST).status == "TS"

    mb.report.expect_clean(operator="airtel", client=client.id)
