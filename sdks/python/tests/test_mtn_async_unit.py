from __future__ import annotations

import pytest
from conftest import KEYS, TOKEN, Fake, lost, reply

from mbongo import AsyncMtn, MtnDuplicateError, MtnError, MtnNoAnswerError

pytestmark = pytest.mark.anyio


def mtn(f: Fake, **kw: object) -> AsyncMtn:
    return AsyncMtn("live", http_client=f.async_client(), **kw)  # type: ignore[arg-type]


async def test_pays_waits_and_reads_the_balance() -> None:
    pending = reply(200, {"status": "PENDING", "amount": "1", "currency": "XAF"})
    ok = reply(200, {"status": "SUCCESSFUL", "amount": "1", "currency": "XAF", "financialTransactionId": "9"})
    f = Fake([TOKEN, reply(202), pending, ok, ok, reply(200, {"availableBalance": "7", "currency": "XAF"})])
    c = mtn(f, collection=KEYS).collection
    ref = await c.request_to_pay(1, "242061234567", "o1", reference_id="r1", callback_url="https://a.example/cb")
    assert ref == "r1"
    assert f.seen[1].headers["X-Callback-Url"] == "https://a.example/cb"
    assert (await c.wait_for(ref, interval=0.001)).financial_transaction_id == "9"
    assert (await c.get_status(ref)).status == "SUCCESSFUL"
    assert (await c.get_balance()).available_balance == "7"


async def test_asks_one_new_token_when_mtn_says_the_token_is_no_longer_good() -> None:
    f = Fake(
        [TOKEN, reply(401, {}), reply(200, {"access_token": "t2", "expires_in": 3600}), reply(200, {"result": True})]
    )
    assert await mtn(f, collection=KEYS).collection.is_active("242061234567") is True
    assert f.seen[3].headers["Authorization"] == "Bearer t2"


async def test_raises_no_answer_duplicate_and_mtn_errors() -> None:
    f = Fake([TOKEN, lost, reply(409, {"code": "RESOURCE_ALREADY_EXIST"}), reply(500, {"code": "X"})])
    d = mtn(f, disbursement=KEYS).disbursement
    with pytest.raises(MtnNoAnswerError) as e:
        await d.transfer(1, "1", "p", reference_id="r1")
    assert e.value.reference_id == "r1"
    with pytest.raises(MtnDuplicateError):
        await d.deposit(1, "1", "p", reference_id="r1")
    with pytest.raises(MtnError) as e2:
        await d.refund(1, "r0", "p")
    assert e2.value.outcome_unknown


async def test_payout_status_wait_balance_and_account_holder() -> None:
    ok = reply(200, {"status": "SUCCESSFUL", "amount": "1", "currency": "XAF"})
    f = Fake([TOKEN, ok, ok, reply(200, {"availableBalance": "1", "currency": "XAF"}), reply(200, {"result": False})])
    d = mtn(f, disbursement=KEYS).disbursement
    assert (await d.get_status("transfer", "r")).status == "SUCCESSFUL"
    assert (await d.wait_for("deposit", "r")).status == "SUCCESSFUL"
    assert (await d.get_balance()).currency == "XAF"
    assert await d.is_active("x", "party_code") is False
    assert str(f.seen[4].url).endswith("/disbursement/v1_0/accountholder/party_code/x/active")


async def test_makes_reads_and_keys_sandbox_api_users() -> None:
    f = Fake(
        [
            reply(201),
            reply(201, {"apiKey": "k1"}),
            reply(200, {"providerCallbackHost": "h", "targetEnvironment": "sandbox"}),
            lost,
        ]
    )
    async with AsyncMtn("sandbox", http_client=f.async_client()) as m:
        user = await m.create_api_user("s", "h")
        assert await m.create_api_key("s", user) == "k1"
        assert (await m.get_api_user("s", user)).target_environment == "sandbox"
        with pytest.raises(MtnNoAnswerError) as e:
            await m.create_api_user("s", "h", reference_id="u2")
        assert e.value.reference_id == "u2"


async def test_closes_its_own_client() -> None:
    async with AsyncMtn("sandbox") as m:
        pass
    assert m._client.is_closed
