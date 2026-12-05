"""Runs against a running Mbongo: MBONGO_URL and MBONGO_ADMIN_TOKEN (CI builds and starts the binary)."""

from __future__ import annotations

import itertools
import os
import random
import time
from collections.abc import Iterator

import pytest

from mbongo import AsyncMtn, Mtn, MtnDuplicateError, MtnError, MtnKeys, MtnNoAnswerError
from mbongo.testing import AsyncMbongo, Mbongo, MbongoAdminError, ReportError

_n = itertools.count(random.randrange(9_000_000))


def phone() -> str:
    return f"24206{next(_n):07d}"


@pytest.fixture
def mb(mbongo: Mbongo) -> Mbongo:
    mbongo.faults.clear()
    return mbongo


class Client:
    def __init__(self, mb: Mbongo, payouts: bool = False) -> None:
        partner = f"p{time.time_ns()}{next(_n)}"
        self.collection = mb.mtn.create_keys("collection", partner=partner, provider_callback_host="localhost")
        self.disbursement: MtnKeys | None = mb.mtn.create_keys("disbursement", partner=partner) if payouts else None
        mb.report.start_run(operator="mtn", client=self.collection.api_user)
        if self.disbursement:
            mb.report.start_run(operator="mtn", client=self.disbursement.api_user)
        self.mtn = Mtn("mock", base_url=mb.url, collection=self.collection, disbursement=self.disbursement, timeout=3.0)


@pytest.fixture
def client(mb: Mbongo) -> Iterator[Client]:
    c = Client(mb)
    with c.mtn:
        yield c


@pytest.fixture
def payouts(mb: Mbongo) -> Iterator[Client]:
    c = Client(mb, payouts=True)
    with c.mtn:
        yield c


def payer(mb: Mbongo, balance: int = 50_000) -> str:
    p = phone()
    mb.create_customer("mtn", p, "XAF", balance=balance)
    return p


def test_gets_paid_once_the_payer_approves_and_the_report_finds_nothing_wrong(mb: Mbongo, client: Client) -> None:
    p = payer(mb)
    ref = client.mtn.collection.request_to_pay(1500, p, "order-1")
    assert client.mtn.collection.get_status(ref).status == "PENDING"

    mb.mtn.approve(client.collection.api_user, ref)
    s = client.mtn.collection.wait_for(ref, interval=0.1, timeout=5)
    assert (s.reference_id, s.status, s.amount, s.currency, s.external_id) == (
        ref,
        "SUCCESSFUL",
        "1500",
        "XAF",
        "order-1",
    )
    assert s.financial_transaction_id

    mb.report.expect_clean(operator="mtn", client=client.collection.api_user, warnings=True)


def test_sees_a_refusal_as_failed_with_mtns_reason(mb: Mbongo, client: Client) -> None:
    ref = client.mtn.collection.request_to_pay(100, payer(mb), "order-2")
    mb.mtn.refuse(client.collection.api_user, ref)
    s = client.mtn.collection.get_status(ref)
    assert (s.status, s.reason) == ("FAILED", "APPROVAL_REJECTED")


def test_answers_balance_and_account_holder_checks(mb: Mbongo, client: Client) -> None:
    assert client.mtn.collection.is_active(payer(mb)) is True
    assert client.mtn.collection.get_balance().currency == "XAF"


def test_checks_account_holders_with_the_disbursement_keys_too(mb: Mbongo, payouts: Client) -> None:
    assert payouts.mtn.disbursement.is_active(payer(mb)) is True
    assert payouts.mtn.disbursement.is_active("242069999999") is False
    with pytest.raises(MtnError) as e:
        payouts.mtn.collection.is_active("a@b.cg", "email")
    assert (e.value.status, e.value.code) == (400, None)


def test_makes_a_sandbox_api_user_and_key_then_gets_a_token_with_them(mb: Mbongo) -> None:
    sub = mb.mtn.create_subscription("collection")
    with Mtn("mock", base_url=mb.url, target_environment="sandbox", timeout=3.0) as mtn:
        user = mtn.create_api_user(sub, "example.com")
        key = mtn.create_api_key(sub, user)
        u = mtn.get_api_user(sub, user)
        assert (u.provider_callback_host, u.target_environment) == ("example.com", "sandbox")
        with pytest.raises(MtnDuplicateError):
            mtn.create_api_user(sub, "example.com", reference_id=user)
        with pytest.raises(MtnError):
            mtn.get_api_user("wrong-key", user)

    with Mtn(
        "mock", base_url=mb.url, target_environment="sandbox", collection=MtnKeys(sub, user, key), timeout=3.0
    ) as paid:
        assert paid.collection.get_balance().currency == "EUR"


def test_pays_out_and_refunds(mb: Mbongo, payouts: Client) -> None:
    p = payer(mb)
    assert payouts.disbursement
    assert mb.mtn.fund(payouts.disbursement.api_user, 100_000).currency == "XAF"
    d = payouts.mtn.disbursement

    t = d.transfer(2000, p, "payout-1")
    assert d.wait_for("transfer", t, interval=0.1, timeout=5).status == "SUCCESSFUL"

    pay = payouts.mtn.collection.request_to_pay(3000, p, "order-3")
    mb.mtn.approve(payouts.collection.api_user, pay)
    assert payouts.mtn.collection.get_status(pay).status == "SUCCESSFUL"
    r = d.refund(3000, pay, "refund-1")
    assert d.wait_for("refund", r, interval=0.1, timeout=5).status == "SUCCESSFUL"


def test_gets_a_new_token_by_itself_when_mtn_revokes_the_one_it_has(mb: Mbongo, client: Client) -> None:
    p = payer(mb)
    client.mtn.collection.request_to_pay(100, p, "warm-up")
    mb.faults.add("mtn", "token_revoked", client=client.collection.api_user, operation="requesttopay")
    ref = client.mtn.collection.request_to_pay(100, p, "order-4")
    assert client.mtn.collection.get_status(ref).status == "PENDING"


def test_recovers_a_lost_answer_with_the_same_reference_as_the_report_wants(mb: Mbongo, client: Client) -> None:
    p = payer(mb)
    mb.faults.add("mtn", "answer_lost", client=client.collection.api_user, operation="requesttopay")

    with pytest.raises(MtnNoAnswerError) as e:
        client.mtn.collection.request_to_pay(700, p, "order-5")
    # The request was saved before the connection dropped: its status says so, and no second one is sent.
    s = client.mtn.collection.get_status(e.value.reference_id)
    assert (s.status, s.external_id) == ("PENDING", "order-5")

    mb.mtn.approve(client.collection.api_user, s.reference_id)
    assert client.mtn.collection.get_status(s.reference_id).status == "SUCCESSFUL"
    mb.report.expect_clean(operator="mtn", client=client.collection.api_user)


def test_is_caught_by_the_report_when_a_lost_payment_is_sent_under_a_new_reference(mb: Mbongo, client: Client) -> None:
    p = payer(mb)
    mb.faults.add("mtn", "answer_lost", client=client.collection.api_user, operation="requesttopay")
    with pytest.raises(MtnNoAnswerError):
        client.mtn.collection.request_to_pay(700, p, "order-6")
    again = client.mtn.collection.request_to_pay(700, p, "order-6")
    client.mtn.collection.get_status(again)

    with pytest.raises(ReportError) as e:
        mb.report.expect_clean(operator="mtn", client=client.collection.api_user)
    assert "lost_answer_new_reference" in [f.check for f in e.value.report.clients[0].findings]


def test_reports_mtns_own_error_for_a_payment_mbongo_refuses(mb: Mbongo, client: Client) -> None:
    with pytest.raises(MtnError) as e:
        client.mtn.collection.request_to_pay(100, payer(mb), "x", currency="USD")
    assert (e.value.status, e.value.code) == (500, "INVALID_CURRENCY")


def test_lists_and_removes_fault_rules_and_runs(mb: Mbongo, client: Client) -> None:
    rule = mb.faults.add("mtn", "slow", client=client.collection.api_user, times=0, delay_seconds=0.5)
    assert (rule.times, rule.delay_seconds) == (0, 0.5)
    assert rule.id in [r.id for r in mb.faults.list()]
    mb.faults.remove(rule.id)
    assert rule.id not in [r.id for r in mb.faults.list()]
    runs = mb.report.runs(operator="mtn", client=client.collection.api_user)
    assert runs and runs[0].client == client.collection.api_user
    assert mb.report.get(operator="mtn", client=client.collection.api_user, run=runs[0].id).run.id == runs[0].id


def test_makes_airtel_apps_and_wallets(mb: Mbongo) -> None:
    app = mb.airtel.create_app(f"app{next(_n)}", pin="1234")
    assert app.client_id and app.pin == "1234"
    assert mb.airtel.fund(app.client_id, 5000).currency == "XAF"
    c = mb.create_customer("airtel", f"06{next(_n):07d}", "XAF", balance=10)
    assert c.balance == "10"


def test_raises_mbongos_error_for_a_refused_admin_call(mb: Mbongo) -> None:
    with pytest.raises(MbongoAdminError) as e:
        mb.mtn.approve("no-such-user", "no-such-reference")
    assert e.value.status == 404


def test_refuses_a_wrong_admin_token(mb: Mbongo) -> None:
    with Mbongo(mb.url, "wrong") as bad, pytest.raises(MbongoAdminError) as e:
        bad.faults.list()
    assert e.value.status == 401


@pytest.mark.anyio
async def test_gets_paid_with_the_async_clients() -> None:
    url, token = os.environ.get("MBONGO_URL"), os.environ.get("MBONGO_ADMIN_TOKEN")
    if not url or not token:
        pytest.skip("MBONGO_URL and MBONGO_ADMIN_TOKEN are not set")
    async with AsyncMbongo(url, token) as amb:
        keys = await amb.mtn.create_keys("collection", partner=f"a{time.time_ns()}")
        await amb.report.start_run(operator="mtn", client=keys.api_user)
        p = phone()
        await amb.create_customer("mtn", p, "XAF", balance=5000)
        async with AsyncMtn("mock", base_url=url, collection=keys, timeout=3.0) as mtn:
            ref = await mtn.collection.request_to_pay(500, p, "async-1")
            await amb.mtn.approve(keys.api_user, ref)
            assert (await mtn.collection.wait_for(ref, interval=0.1, timeout=5)).status == "SUCCESSFUL"
        await amb.report.expect_clean(operator="mtn", client=keys.api_user)
