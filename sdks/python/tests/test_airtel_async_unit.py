from __future__ import annotations

from decimal import Decimal

import httpx
import pytest
from conftest import Fake, Reply, lost, reply
from test_airtel_unit import B64, PAID, TOKEN, decrypt, env, key_answer

from mbongo import AirtelDuplicateError, AirtelError, AirtelNoAnswerError, AsyncAirtel

pytestmark = pytest.mark.anyio


def airtel(f: Fake, **kw: object) -> AsyncAirtel:
    return AsyncAirtel(
        "mock",
        base_url="http://m",
        client_id="id",
        client_secret="secret",
        http_client=f.async_client(),
        **kw,  # type: ignore[arg-type]
    )


def st(s: str, id: str = "o1") -> Reply:
    return env({"transaction": {"id": id, "status": s}}, "DP00800001006")


async def test_collects_reads_and_waits_for_a_payment() -> None:
    f = Fake([TOKEN, st("SUCCESS"), st("TIP"), st("TIP"), lost, st("TS")])
    a = airtel(f)
    assert await a.collect(1500, "242051234567", "order 1", id="o1") == "o1"
    assert (await a.get_payment("o1")).status == "TIP"
    assert (await a.wait_for_payment("o1", interval=0.001, timeout=5)).status == "TS"
    assert [s.url.path for s in f.seen[:2]] == ["/auth/oauth2/token", "/merchant/v1/payments/"]
    assert f.body(1)["transaction"]["amount"] == 1500


async def test_asks_a_new_token_once_when_airtel_says_the_token_is_no_longer_good() -> None:
    f = Fake([TOKEN, reply(401, {"error": "invalid_token"}), TOKEN, st("SUCCESS")])
    await airtel(f).collect(1, "051234567", "r")
    assert [s.url.path for s in f.seen].count("/auth/oauth2/token") == 2


async def test_raises_no_answer_duplicate_and_airtel_errors() -> None:
    with pytest.raises(AirtelNoAnswerError) as n:
        await airtel(Fake([TOKEN, lost])).collect(1, "0", "r", id="x")
    assert (n.value.id, n.value.outcome_unknown) == ("x", True)
    assert isinstance(n.value.__cause__, httpx.ConnectError)
    dup = env({}, "DP00900001011", False, "Transaction with similar information already exists")
    with pytest.raises(AirtelDuplicateError):
        await airtel(Fake([TOKEN, dup]), pin="1", public_key=B64).disburse(1, "0", "r")
    with pytest.raises(AirtelError) as e:
        await airtel(Fake([TOKEN, env({}, "DP00800001025", False, "Transaction Not Found")])).get_payment("nope")
    assert (e.value.code, e.value.outcome_unknown) == ("DP00800001025", False)


async def test_disburses_with_the_fetched_key_and_waits_for_it() -> None:
    f = Fake([TOKEN, key_answer(), PAID, st("TIP", "d1"), st("TS", "d1")])
    a = airtel(f, pin="1234")
    assert (await a.disburse(500, "242041234567", "pay", id="d1")).status == "TS"
    assert decrypt(f.body(2)["pin"]) == "1234"
    assert (await a.get_disbursement("d1")).status == "TIP"
    assert (await a.wait_for_disbursement("d1", interval=0.001)).status == "TS"
    assert str(f.seen[3].url) == "http://m/standard/v1/disbursements/d1"


async def test_refunds_cashes_in_and_out_and_reads_the_user_and_balance() -> None:
    user = {"first_name": "A", "last_name": "B", "grade": "SUBS", "is_barred": False, "msisdn": "051234567"}
    f = Fake(
        [
            TOKEN,
            env({"transaction": {"airtel_money_id": "MP2", "status": "SUCCESS"}}, "DP00800001001"),
            env({"status": "SUCCESS", "transaction": {"airtel_money_id": "MP3", "id": "c1"}}, "DP01000001001"),
            env({"id": "c2", "status": "SUCCESS"}, "DP01000001001"),
            env(user, "DP02000001001"),
            env({"balance": "37,600.00", "currency": "XAF", "account_status": "Active"}, "DP02100000001"),
        ]
    )
    async with airtel(f, pin="1234", public_key=B64) as a:
        assert (await a.refund("MP1")).airtel_money_id == "MP2"
        assert (await a.cash_in(2500, "051234567", "r", id="c1")).status == "TS"
        assert decrypt(f.body(2)["pin"]) == "1234"
        assert (await a.cash_out("700", "051234567", "r", id="c2")).id == "c2"
        assert "pin" not in f.body(3)
        assert (await a.get_user("+242 05 123 4567")).first_name == "A"
        assert (await a.get_balance()).amount == Decimal("37600.00")


async def test_closes_its_own_client_and_leaves_a_given_one_open() -> None:
    async with AsyncAirtel("sandbox", client_id="id", client_secret="secret") as own:
        pass
    assert own._client.is_closed
    given = httpx.AsyncClient()
    async with AsyncAirtel("sandbox", client_id="id", client_secret="secret", http_client=given):
        pass
    assert not given.is_closed
    await given.aclose()
