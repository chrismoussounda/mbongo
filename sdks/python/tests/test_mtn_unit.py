from __future__ import annotations

import base64
import re

import httpx
import pytest
from conftest import KEYS, TOKEN, Fake, lost, reply

from mbongo import Mtn, MtnDuplicateError, MtnError, MtnNoAnswerError, MtnParty, parse_mtn_callback

UUID = re.compile(r"^[0-9a-f-]{36}$")


def mtn(f: Fake, mode: str = "sandbox", **kw: object) -> Mtn:
    return Mtn(mode, http_client=f.client(), **kw)  # type: ignore[arg-type]


class TestModes:
    def test_picks_mtns_url_environment_and_currency_for_each_mode(self) -> None:
        s = Mtn("sandbox")
        assert (s.base_url, s.target_environment, s.currency) == (
            "https://sandbox.momodeveloper.mtn.com",
            "sandbox",
            "EUR",
        )
        live = Mtn("live")
        assert (live.base_url, live.target_environment, live.currency) == (
            "https://momoapi.momo.africa",
            "mtncongo",
            "XAF",
        )
        m = Mtn("mock", base_url="http://localhost:8080/")
        assert (m.base_url, m.target_environment, m.currency) == ("http://localhost:8080", "mtncongo", "XAF")
        assert Mtn("mock", base_url="http://m", target_environment="sandbox").currency == "EUR"

    def test_refuses_mock_mode_without_a_url_and_unknown_modes(self) -> None:
        with pytest.raises(ValueError, match="base_url"):
            Mtn("mock")
        with pytest.raises(ValueError, match="unknown mode"):
            Mtn("prod")  # type: ignore[arg-type]

    def test_says_which_product_has_no_keys(self) -> None:
        with pytest.raises(ValueError, match="collection"):
            _ = Mtn("sandbox").collection
        with pytest.raises(ValueError, match="disbursement"):
            _ = Mtn("sandbox", collection=KEYS).disbursement

    def test_keeps_the_api_key_out_of_repr(self) -> None:
        assert "key" not in repr(KEYS).replace("subscription_key", "")


class TestRequestToPay:
    def test_asks_a_token_then_sends_the_payment_with_mtns_headers_and_body(self) -> None:
        f = Fake([TOKEN, reply(202)])
        ref = mtn(f, "live", collection=KEYS, callback_url="https://acme.example/cb").collection.request_to_pay(
            1500, "242061234567", "o1"
        )

        assert UUID.match(ref)
        t, p = f.seen
        assert (t.method, str(t.url), t.content) == ("POST", "https://momoapi.momo.africa/collection/token/", b"")
        assert t.headers["Authorization"] == "Basic " + base64.b64encode(b"user:key").decode()
        assert t.headers["Ocp-Apim-Subscription-Key"] == "sub"
        assert str(p.url) == "https://momoapi.momo.africa/collection/v1_0/requesttopay"
        assert {k: p.headers[k] for k in ("Authorization", "X-Reference-Id", "X-Target-Environment")} == {
            "Authorization": "Bearer t1",
            "X-Reference-Id": ref,
            "X-Target-Environment": "mtncongo",
        }
        assert p.headers["X-Callback-Url"] == "https://acme.example/cb"
        assert p.headers["Ocp-Apim-Subscription-Key"] == "sub"
        assert f.body(1) == {
            "amount": "1500",
            "currency": "XAF",
            "externalId": "o1",
            "payer": {"partyIdType": "MSISDN", "partyId": "242061234567"},
            "payerMessage": "",
            "payeeNote": "",
        }

    def test_keeps_the_token_for_later_calls(self) -> None:
        f = Fake([TOKEN, reply(202), reply(202)])
        c = mtn(f, collection=KEYS).collection
        c.request_to_pay(1, "1", "a")
        c.request_to_pay(1, "1", "b")
        assert [str(s.url).endswith("/token/") for s in f.seen] == [True, False, False]

    def test_asks_a_new_token_once_the_old_one_has_expired(self) -> None:
        short = reply(200, {"access_token": "t0", "expires_in": 30})
        f = Fake([short, reply(202), TOKEN, reply(202)])
        c = mtn(f, collection=KEYS).collection
        c.request_to_pay(1, "1", "a")
        c.request_to_pay(1, "1", "b")
        assert f.seen[3].headers["Authorization"] == "Bearer t1"

    def test_asks_one_new_token_when_mtn_says_the_token_is_no_longer_good(self) -> None:
        f = Fake(
            [
                TOKEN,
                reply(401, {"code": "INVALID_TOKEN"}),
                reply(200, {"access_token": "t2", "expires_in": 3600}),
                reply(202),
            ]
        )
        mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a", reference_id="r1")
        assert f.seen[3].headers["Authorization"] == "Bearer t2"
        assert f.seen[3].headers["X-Reference-Id"] == "r1"

    def test_gives_up_after_one_new_token(self) -> None:
        bad = reply(401, {"code": "INVALID_TOKEN"})
        f = Fake([TOKEN, bad, TOKEN, bad])
        with pytest.raises(MtnError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert e.value.status == 401
        assert len(f.seen) == 4

    def test_does_not_ask_a_new_token_for_a_wrong_subscription_key(self) -> None:
        f = Fake([TOKEN, reply(401, {"statusCode": 401, "message": "Access denied"})])
        with pytest.raises(MtnError):
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert len(f.seen) == 2

    def test_reports_a_reused_reference_as_a_duplicate_not_a_failure_to_retry(self) -> None:
        f = Fake([TOKEN, reply(409, {"code": "RESOURCE_ALREADY_EXIST", "message": "Duplicated reference id"})])
        with pytest.raises(MtnDuplicateError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert (e.value.status, e.value.code, e.value.outcome_unknown) == (409, "RESOURCE_ALREADY_EXIST", False)
        assert "Duplicated reference id" in str(e.value)

    def test_hands_back_the_reference_when_no_answer_came(self) -> None:
        f = Fake([TOKEN, lost])
        with pytest.raises(MtnNoAnswerError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a", reference_id="r9")
        assert (e.value.reference_id, e.value.outcome_unknown) == ("r9", True)

    def test_hands_back_the_reference_when_the_answer_could_not_be_read(self) -> None:
        f = Fake([TOKEN, lambda req: httpx.DecodingError("bad gzip", request=req)])
        with pytest.raises(MtnNoAnswerError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a", reference_id="r9")
        assert e.value.reference_id == "r9"

    def test_lets_a_lost_token_call_through_as_nothing_was_sent(self) -> None:
        f = Fake([lost])
        with pytest.raises(httpx.ConnectError):
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert len(f.seen) == 1

    def test_does_not_mark_a_token_5xx_as_an_unknown_outcome(self) -> None:
        f = Fake([reply(500, {"error": "login_failed"})])
        with pytest.raises(MtnError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert (e.value.status, e.value.outcome_unknown) == (500, False)

    def test_marks_a_5xx_as_an_unknown_outcome(self) -> None:
        f = Fake([TOKEN, reply(500, {"code": "INTERNAL_PROCESSING_ERROR", "message": "x"})])
        with pytest.raises(MtnError) as e:
            mtn(f, collection=KEYS).collection.request_to_pay(1, "1", "a")
        assert (e.value.status, e.value.code, e.value.outcome_unknown) == (500, "INTERNAL_PROCESSING_ERROR", True)

    def test_reports_a_refused_token_with_mtns_error(self) -> None:
        f = Fake([reply(500, {"error": "login_failed"})])
        with pytest.raises(MtnError) as e:
            mtn(f, collection=KEYS).collection.get_status("r")
        assert (e.value.status, e.value.code) == (500, "login_failed")

    def test_lets_a_transport_error_through_outside_payments(self) -> None:
        f = Fake([TOKEN, lost])
        with pytest.raises(Exception, match="connection reset"):
            mtn(f, collection=KEYS).collection.get_status("r")


class TestStatus:
    def test_reads_mtns_status_body_with_the_reference(self) -> None:
        f = Fake(
            [
                TOKEN,
                reply(
                    200,
                    {
                        "amount": "100",
                        "currency": "XAF",
                        "status": "FAILED",
                        "reason": "APPROVAL_REJECTED",
                        "payer": {"partyIdType": "MSISDN", "partyId": "242061234567"},
                    },
                ),
            ]
        )
        s = mtn(f, collection=KEYS).collection.get_status("r1")
        assert (s.reference_id, s.amount, s.currency, s.status, s.reason) == (
            "r1",
            "100",
            "XAF",
            "FAILED",
            "APPROVAL_REJECTED",
        )
        assert s.payer == MtnParty("MSISDN", "242061234567")
        assert s.raw["reason"] == "APPROVAL_REJECTED"
        assert str(f.seen[1].url).endswith("/collection/v1_0/requesttopay/r1")

    def test_waits_while_pending_and_stops_at_the_deadline(self) -> None:
        pending = reply(200, {"status": "PENDING", "amount": "1", "currency": "XAF"})
        f = Fake([TOKEN, pending, reply(200, {"status": "SUCCESSFUL", "amount": "1", "currency": "XAF"})])
        assert mtn(f, collection=KEYS).collection.wait_for("r", interval=0.001).status == "SUCCESSFUL"

        g = Fake([TOKEN, pending])
        assert mtn(g, collection=KEYS).collection.wait_for("r", interval=0.05, timeout=0.01).status == "PENDING"

    def test_refuses_an_answer_without_a_known_status(self) -> None:
        f = Fake([TOKEN, reply(200), reply(200, {"status": "DONE"})])
        c = mtn(f, collection=KEYS).collection
        with pytest.raises(MtnError, match="no known status"):
            c.get_status("r")
        with pytest.raises(MtnError, match="no known status"):
            c.wait_for("r", interval=0.001)

    def test_keeps_waiting_through_5xx_429_and_lost_answers(self) -> None:
        done = reply(200, {"status": "SUCCESSFUL", "amount": "1", "currency": "XAF"})
        f = Fake([TOKEN, reply(503), reply(429), lost, done])
        assert mtn(f, collection=KEYS).collection.wait_for("r", interval=0.001).status == "SUCCESSFUL"

    def test_raises_a_passing_error_once_the_time_is_up_and_a_refusal_at_once(self) -> None:
        f = Fake([TOKEN, reply(503, {"code": "X"})])
        with pytest.raises(MtnError) as e:
            mtn(f, collection=KEYS).collection.wait_for("r", interval=0.05, timeout=0.01)
        assert e.value.status == 503

        g = Fake([TOKEN, reply(404, {"code": "RESOURCE_NOT_FOUND"})])
        with pytest.raises(MtnError) as e:
            mtn(g, collection=KEYS).collection.wait_for("r", interval=0.001)
        assert e.value.status == 404

    def test_keeps_waiting_on_created(self) -> None:
        created = reply(200, {"status": "CREATED", "amount": "1", "currency": "EUR"})
        failed = reply(200, {"status": "FAILED", "reason": "EXPIRED", "amount": "1", "currency": "EUR"})
        f = Fake([TOKEN, created, created, failed])
        s = mtn(f, collection=KEYS).collection.wait_for("r", interval=0.001)
        assert (s.status, s.reason) == ("FAILED", "EXPIRED")


class TestPayouts:
    def test_sends_transfers_and_deposits_to_the_payee_refunds_by_reference(self) -> None:
        f = Fake([TOKEN, reply(202), reply(202), reply(202)])
        d = mtn(f, "live", disbursement=KEYS).disbursement
        d.transfer(5, "242061234567", "p1")
        d.deposit(5, "242061234567", "p2")
        d.refund(5, "r0", "p3")
        assert str(f.seen[0].url).endswith("/disbursement/token/")
        assert [str(s.url).split("/v1_0/")[1] for s in f.seen[1:]] == ["transfer", "deposit", "refund"]
        assert f.body(1)["payee"] == {"partyIdType": "MSISDN", "partyId": "242061234567"}
        refund = f.body(3)
        assert refund["referenceIdToRefund"] == "r0"
        assert "payee" not in refund

    def test_asks_each_payout_kinds_status_and_the_balance(self) -> None:
        ok = reply(200, {"status": "SUCCESSFUL", "amount": "5", "currency": "XAF"})
        f = Fake([TOKEN, ok, ok, reply(200, {"availableBalance": "10", "currency": "XAF"})])
        d = mtn(f, "live", disbursement=KEYS).disbursement
        assert d.get_status("deposit", "r1").status == "SUCCESSFUL"
        assert d.wait_for("refund", "r2").status == "SUCCESSFUL"
        b = d.get_balance()
        assert (b.available_balance, b.currency) == ("10", "XAF")
        assert [str(s.url).split("/v1_0/")[1] for s in f.seen[1:]] == ["deposit/r1", "refund/r2", "account/balance"]

    def test_leaves_a_field_mtn_did_not_send_empty(self) -> None:
        f = Fake([TOKEN, reply(200, {"currency": "XAF"}), reply(200, {"status": "PENDING"})])
        d = mtn(f, "live", disbursement=KEYS).disbursement
        assert d.get_balance().available_balance == ""
        s = d.get_status("transfer", "r1")
        assert (s.amount, s.currency) == ("", "")


class TestAccountHolders:
    def test_asks_with_either_products_keys_a_number_by_default_or_another_type(self) -> None:
        f = Fake([TOKEN, reply(200, {"result": True}), TOKEN, reply(200, {"result": False})])
        m = mtn(f, "live", collection=KEYS, disbursement=KEYS)
        assert m.collection.is_active("242061234567") is True
        assert m.disbursement.is_active("a@b.cg", "email") is False
        assert (
            str(f.seen[1].url) == "https://momoapi.momo.africa/collection/v1_0/accountholder/msisdn/242061234567/active"
        )
        assert str(f.seen[3].url) == "https://momoapi.momo.africa/disbursement/v1_0/accountholder/email/a%40b.cg/active"

    def test_raises_mtns_error_when_the_check_is_refused(self) -> None:
        f = Fake([TOKEN, reply(500, {"code": "NOT_ALLOWED_TARGET_ENVIRONMENT", "message": "no"})])
        with pytest.raises(MtnError) as e:
            mtn(f, disbursement=KEYS).disbursement.is_active("46733123450")
        assert (e.value.status, e.value.code) == (500, "NOT_ALLOWED_TARGET_ENVIRONMENT")


class TestSandboxApiUsers:
    def test_makes_an_api_user_its_key_and_reads_it_with_the_subscription_key_only(self) -> None:
        f = Fake(
            [
                reply(201),
                reply(201, {"apiKey": "k1"}),
                reply(200, {"providerCallbackHost": "example.com", "targetEnvironment": "sandbox"}),
            ]
        )
        m = mtn(f)
        base = "https://sandbox.momodeveloper.mtn.com/v1_0/apiuser"
        user = m.create_api_user("sub", "example.com")
        assert UUID.match(user)
        assert m.create_api_key("sub", user) == "k1"
        u = m.get_api_user("sub", user)
        assert (u.provider_callback_host, u.target_environment) == ("example.com", "sandbox")
        assert (f.seen[0].method, str(f.seen[0].url)) == ("POST", base)
        assert f.seen[0].headers["Ocp-Apim-Subscription-Key"] == "sub"
        assert f.seen[0].headers["X-Reference-Id"] == user
        assert "Authorization" not in f.seen[0].headers
        assert f.body(0) == {"providerCallbackHost": "example.com"}
        assert (f.seen[1].method, str(f.seen[1].url)) == ("POST", f"{base}/{user}/apikey")
        assert (f.seen[2].method, str(f.seen[2].url)) == ("GET", f"{base}/{user}")

    def test_reports_a_reused_reference_as_a_duplicate_and_other_refusals_as_mtn_error(self) -> None:
        f = Fake(
            [
                reply(409, {"code": "RESOURCE_ALREADY_EXIST", "message": "dup"}),
                reply(404, {"code": "RESOURCE_NOT_FOUND"}),
            ]
        )
        m = mtn(f)
        with pytest.raises(MtnDuplicateError):
            m.create_api_user("s", "h", reference_id="u1")
        with pytest.raises(MtnError) as e:
            m.create_api_key("s", "u1")
        assert (e.value.status, e.value.code) == (404, "RESOURCE_NOT_FOUND")

    def test_hands_back_the_api_user_when_the_answer_is_lost(self) -> None:
        f = Fake([lost])
        with pytest.raises(MtnNoAnswerError) as e:
            mtn(f).create_api_user("s", "h")
        assert e.value.reference_id == f.seen[0].headers["X-Reference-Id"]


class TestParseMtnCallback:
    def test_reads_a_callback_body_and_refuses_anything_else(self) -> None:
        s = parse_mtn_callback('{"status":"SUCCESSFUL","amount":"1","currency":"XAF"}', "r1")
        assert (s.reference_id, s.status) == ("r1", "SUCCESSFUL")
        assert parse_mtn_callback({"status": "FAILED", "referenceId": "r2"}).reference_id == "r2"
        with pytest.raises(ValueError, match="not an MTN callback"):
            parse_mtn_callback({"hello": 1})


class TestClient:
    def test_closes_its_own_client_and_leaves_a_given_one_open(self) -> None:
        with Mtn("sandbox") as own:
            pass
        assert own._client.is_closed
        f = Fake([])
        given = f.client()
        with Mtn("sandbox", http_client=given):
            pass
        assert not given.is_closed
