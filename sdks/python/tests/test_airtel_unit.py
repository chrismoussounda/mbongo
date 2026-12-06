from __future__ import annotations

import base64
import hashlib
import hmac
import itertools
import json
import re
import sys
import time
from datetime import datetime, timedelta, timezone
from decimal import Decimal
from typing import Any, ClassVar

import httpx
import pytest
from conftest import Fake, Reply, lost, reply
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric import padding, rsa

from mbongo import (
    Airtel,
    AirtelBalance,
    AirtelCallback,
    AirtelDuplicateError,
    AirtelError,
    AirtelNoAnswerError,
    AirtelStatus,
    AirtelUser,
    airtel_number,
    parse_airtel_callback,
)
from mbongo._airtel import raw_transaction

UUID = re.compile(r"^[0-9a-f-]{36}$")


def env(data: Any, code: str, success: bool = True, message: str = "SUCCESS") -> Reply:
    return reply(
        200,
        {
            "data": data,
            "status": {
                "code": "200",
                "message": message,
                "result_code": "ESB000010",
                "response_code": code,
                "success": success,
            },
        },
    )


TOKEN = reply(200, {"access_token": "t1", "expires_in": "180", "token_type": "bearer"})
WRONG_KEY = reply(
    200,
    {
        "data": {},
        "status": {
            "code": "200",
            "message": "Incorrect Encrypted Pin",
            "result_code": "ROUTER116",
            "response_code": "ROUTER116",
            "success": False,
        },
    },
)


def airtel(f: Fake, **kw: Any) -> Airtel:
    return Airtel("mock", base_url="http://m", client_id="id", client_secret="secret", http_client=f.client(), **kw)


def keypair() -> tuple[rsa.RSAPrivateKey, str]:
    private = rsa.generate_private_key(public_exponent=65537, key_size=1024)
    der = private.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)
    return private, base64.b64encode(der).decode()


PRIVATE, B64 = keypair()
_, OTHER_B64 = keypair()


def key_answer(key: str = B64, upto: str = "01-01-2099 00:00:00") -> Reply:
    return env({"key_id": 1, "key": key, "valid_upto": upto}, "DP02010001001")


def decrypt(pin: str, key: rsa.RSAPrivateKey = PRIVATE) -> str:
    return key.decrypt(base64.b64decode(pin), padding.PKCS1v15()).decode()


def ends(f: Fake, path: str) -> list[httpx.Request]:
    return [s for s in f.seen if s.url.path.endswith(path)]


PAID = env(
    {"transaction": {"reference_id": "1", "airtel_money_id": "MP3", "id": "d1", "status": "TS"}}, "DP00900001001"
)


class TestModesAndNumbers:
    def test_picks_airtels_url_for_each_mode_cg_and_xaf_by_default(self) -> None:
        s = Airtel("sandbox", client_id="id", client_secret="secret")
        assert (s.base_url, s.country, s.currency) == ("https://openapiuat.airtel.cg", "CG", "XAF")
        assert Airtel("live", client_id="id", client_secret="secret").base_url == "https://openapi.airtel.cg"
        m = Airtel("mock", base_url="http://localhost:8080/", client_id="id", client_secret="secret")
        assert m.base_url == "http://localhost:8080"

    def test_refuses_mock_mode_without_a_url_and_unknown_modes(self) -> None:
        with pytest.raises(ValueError, match="base_url"):
            Airtel("mock", client_id="id", client_secret="secret")
        with pytest.raises(ValueError, match="unknown mode"):
            Airtel("prod", client_id="id", client_secret="secret")  # type: ignore[arg-type]

    def test_keeps_the_secret_and_pin_out_of_repr(self) -> None:
        a = Airtel("live", client_id="id", client_secret="s3cret", pin="9876")
        assert "s3cret" not in repr(a._core.cfg) and "9876" not in repr(a._core.cfg)

    def test_sends_national_numbers_without_242_and_refuses_one_without_digits(self) -> None:
        assert airtel_number("+242 05 123 4567") == "051234567"
        assert airtel_number("242051234567") == "051234567"
        assert airtel_number("051234567") == "051234567"
        assert airtel_number("00242 05 123 4567") == "051234567"
        assert airtel_number("+242051234567") == "051234567"
        f = Fake([])
        for call in (
            lambda: airtel_number(" + "),
            lambda: airtel(f).collect(1, "", "r"),
            lambda: airtel(f).get_user("n/a"),
            lambda: airtel(f).cash_out(1, "-", "r"),
        ):
            with pytest.raises(ValueError, match="no digits"):
                call()
        assert f.seen == []


class TestCollection:
    def test_asks_a_token_then_sends_the_prompt_with_airtels_headers_and_body(self) -> None:
        f = Fake([TOKEN, env({"transaction": {"id": "o1", "status": "SUCCESS"}}, "DP00800001006")])
        assert airtel(f).collect("1500", "242051234567", "order 1", id="o1") == "o1"
        t, p = f.seen
        assert (t.method, str(t.url)) == ("POST", "http://m/auth/oauth2/token")
        assert f.body(0) == {"client_id": "id", "client_secret": "secret", "grant_type": "client_credentials"}
        assert (p.method, str(p.url)) == ("POST", "http://m/merchant/v1/payments/")
        assert {k: p.headers[k] for k in ("Authorization", "X-Country", "X-Currency")} == {
            "Authorization": "Bearer t1",
            "X-Country": "CG",
            "X-Currency": "XAF",
        }
        assert f.body(1) == {
            "reference": "order 1",
            "subscriber": {"country": "CG", "currency": "XAF", "msisdn": "051234567"},
            "transaction": {"amount": 1500, "country": "CG", "currency": "XAF", "id": "o1"},
        }
        assert b'"amount": 1500,' in f.seen[1].content

    def test_takes_floats_and_decimals_and_writes_whole_amounts_without_a_point(self) -> None:
        ok = env({"transaction": {"status": "SUCCESS"}}, "DP00800001006")
        f = Fake([TOKEN, ok, ok, ok])
        a = airtel(f)
        a.collect(Decimal("1500.00"), "0", "r")
        a.collect(12.5, "0", "r")
        a.collect(" 7 ", "0", "r")
        assert [f.body(i)["transaction"]["amount"] for i in (1, 2, 3)] == [1500, 12.5, 7]
        assert isinstance(f.body(1)["transaction"]["amount"], int)

    @pytest.mark.parametrize("amount", ["12a", " ", "", "NaN", "Infinity", float("inf"), True, None])
    def test_refuses_an_amount_that_is_not_a_number_before_calling(self, amount: Any) -> None:
        f = Fake([])
        with pytest.raises(ValueError, match="amount"):
            airtel(f).collect(amount, "0", "r")
        assert f.seen == []

    def test_makes_a_uuid_when_no_id_is_given_and_keeps_the_token_for_the_next_call(self) -> None:
        accepted = env({"transaction": {"status": "SUCCESS"}}, "DP00800001006")
        f = Fake([TOKEN, accepted, accepted])
        a = airtel(f)
        id = a.collect(1, "051234567", "r")
        a.collect(1, "051234567", "r")
        assert UUID.match(id)
        assert len(ends(f, "/token")) == 1

    def test_asks_a_new_token_once_when_airtel_says_the_token_is_no_longer_good(self) -> None:
        f = Fake(
            [
                TOKEN,
                reply(401, {"error": "invalid_token"}),
                TOKEN,
                env({"transaction": {"status": "SUCCESS"}}, "DP00800001006"),
            ]
        )
        airtel(f).collect(1, "051234567", "r")
        assert [s.url.path for s in f.seen] == [
            "/auth/oauth2/token",
            "/merchant/v1/payments/",
            "/auth/oauth2/token",
            "/merchant/v1/payments/",
        ]

    def test_renews_the_token_before_it_expires(self, monkeypatch: pytest.MonkeyPatch) -> None:
        accepted = env({"transaction": {"status": "SUCCESS"}}, "DP00800001006")
        f = Fake([TOKEN, accepted, reply(200, {"access_token": "t2", "expires_in": "180"}), accepted])
        a = airtel(f)
        a.collect(1, "0", "r")
        now = time.monotonic()
        monkeypatch.setattr(time, "monotonic", lambda: now + 121)
        a.collect(1, "0", "r")
        assert f.seen[3].headers["Authorization"] == "Bearer t2"

    def test_keeps_a_token_three_minutes_when_its_life_is_not_a_positive_number(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        accepted = env({"transaction": {"status": "SUCCESS"}}, "DP00800001006")
        now = 1000.0
        for life in ("NaN", "Infinity", "-5", "0", None):
            token = reply(200, {"access_token": "t1", "expires_in": life})
            f = Fake([token, accepted, accepted, reply(200, {"access_token": "t2"}), accepted])
            a = airtel(f)
            monkeypatch.setattr(time, "monotonic", lambda: now)
            a.collect(1, "0", "r")
            a.collect(1, "0", "r")
            monkeypatch.setattr(time, "monotonic", lambda: now + 121)
            a.collect(1, "0", "r")
            assert [r.headers["Authorization"] for r in (f.seen[1], f.seen[2], f.seen[4])] == [
                "Bearer t1",
                "Bearer t1",
                "Bearer t2",
            ]

    def test_raises_airtels_code_on_a_refusal_sent_as_http_200(self) -> None:
        f = Fake([TOKEN, env({}, "DP00800001010", False, "Invalid mobile number")])
        with pytest.raises(AirtelError) as e:
            airtel(f).collect(1, "0", "r")
        assert (e.value.status, e.value.code, e.value.outcome_unknown) == (200, "DP00800001010", False)
        assert "Invalid mobile number" in str(e.value)

    def test_says_the_outcome_is_unknown_on_a_5xx_an_ambiguous_code_or_no_answer(self) -> None:
        for answer in (reply(502, {}), env({}, "DP00800001000", False)):
            with pytest.raises(AirtelError) as e:
                airtel(Fake([TOKEN, answer])).collect(1, "0", "r")
            assert e.value.outcome_unknown
        with pytest.raises(AirtelNoAnswerError) as n:
            airtel(Fake([TOKEN, lost])).collect(1, "0", "r", id="x")
        assert (n.value.id, n.value.outcome_unknown) == ("x", True)
        assert isinstance(n.value.__cause__, httpx.ConnectError)


class TestStatus:
    def test_reads_the_enquiry_even_when_the_envelope_says_success_false(self) -> None:
        tx = {"id": "o1", "status": "TS", "airtel_money_id": "MP1", "message": "success"}
        f = Fake([TOKEN, env({"transaction": tx}, "DP00800001001", False)])
        assert airtel(f).get_payment("o 1") == AirtelStatus("o1", "TS", "MP1", "success", "DP00800001001")
        assert (f.seen[1].method, str(f.seen[1].url)) == ("GET", "http://m/standard/v1/payments/o%201")

    def test_reads_numeric_ids_as_text(self) -> None:
        tx = {"id": 42, "status": "TS", "airtel_money_id": 7001}
        f = Fake([TOKEN, env({"transaction": tx}, "DP00800001001")])
        s = airtel(f).get_payment("o1")
        assert (s.id, s.airtel_money_id) == ("42", "7001")
        f = Fake([TOKEN, env({"id": 5, "status": "SUCCESS"}, "DP01000001001")])
        assert airtel(f).cash_out(1, "0", "r", id="c6").id == "5"

    def test_raises_on_an_unknown_id(self) -> None:
        f = Fake([TOKEN, env({}, "DP00800001025", False, "Transaction Not Found")])
        with pytest.raises(AirtelError) as e:
            airtel(f).get_payment("nope")
        assert e.value.code == "DP00800001025"

    def test_waits_through_tip_ta_and_a_lost_answer_until_a_final_status(self) -> None:
        def st(s: str) -> Reply:
            return env({"transaction": {"id": "o1", "status": s}}, "DP00800001006")

        f = Fake([TOKEN, st("TIP"), reply(503, {}), lost, st("TA"), st("TF")])
        assert airtel(f).wait_for_payment("o1", interval=0.001, timeout=5).status == "TF"

    def test_gives_back_the_last_status_when_the_time_is_up_and_stops_on_a_refusal(self) -> None:
        st = env({"transaction": {"id": "o1", "status": "TIP"}}, "DP00800001006")
        assert airtel(Fake([TOKEN, st])).wait_for_payment("o1", interval=0.05, timeout=0.01).status == "TIP"
        f = Fake([TOKEN, reply(400, {"status": {"response_code": "ROUTER003", "success": False}})])
        with pytest.raises(AirtelError) as e:
            airtel(f).wait_for_payment("o1", interval=0.001, timeout=5)
        assert (e.value.status, e.value.code) == (400, "ROUTER003")

    def test_never_gives_back_none_when_the_time_runs_out_after_a_lost_answer(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        # The clock moves 10 ms a read: 20 timeouts cover every place the deadline can fall.
        for timeout_ms in range(15, 35):
            clock = itertools.count(10, 10)
            monkeypatch.setattr(time, "monotonic", lambda c=clock: next(c) / 1000)
            f = Fake([TOKEN, *[lost] * 50])
            with pytest.raises(httpx.ConnectError):
                airtel(f).wait_for_payment("o1", interval=0.001, timeout=timeout_ms / 1000)

    def test_keeps_waiting_through_a_token_failure(self) -> None:
        st = env({"transaction": {"id": "o1", "status": "TS"}}, "DP00800001001")
        f = Fake([reply(503, {}), TOKEN, st])
        assert airtel(f).wait_for_payment("o1", interval=0.001, timeout=5).status == "TS"


class TestRefundAndBalance:
    def test_refunds_by_airtel_money_id(self) -> None:
        f = Fake([TOKEN, env({"transaction": {"airtel_money_id": "MP2", "status": "SUCCESS"}}, "DP00800001001")])
        s = airtel(f).refund("MP1")
        assert (s.id, s.airtel_money_id, s.status) == ("MP2", "MP2", "TS")
        assert f.body(1) == {"transaction": {"airtel_money_id": "MP1"}}

    def test_reads_the_balance_with_airtels_thousands_commas(self) -> None:
        f = Fake([TOKEN, env({"balance": "37,600.00", "currency": "XAF", "account_status": "Active"}, "DP02100000001")])
        assert airtel(f).get_balance() == AirtelBalance("37,600.00", Decimal("37600.00"), "XAF", "Active")

    def test_reads_the_balance_and_the_key_when_success_is_false_beside_real_data(self) -> None:
        f = Fake([TOKEN, env({"balance": "10.00", "currency": "XAF"}, "DP02100000001", False)])
        assert airtel(f).get_balance().amount == 10
        paid = env({"transaction": {"id": "d1", "status": "TS"}}, "DP00900001001")
        f = Fake([TOKEN, env({"key": B64, "valid_upto": "01-01-2099 00:00:00"}, "DP02010001001", False), paid])
        assert airtel(f, pin="1").disburse(1, "0", "r", id="d1").status == "TS"

    def test_does_not_call_a_balance_it_cannot_read_an_unknown_outcome(self) -> None:
        bad = ("lots", "NaN", "Infinity", "-inf")
        for answer in (*(env({"balance": b}, "DP02100000001") for b in bad), reply(503, {})):
            with pytest.raises(AirtelError) as e:
                airtel(Fake([TOKEN, answer])).get_balance()
            assert not e.value.outcome_unknown


class TestDisbursement:
    def test_fetches_airtels_key_once_and_sends_the_pin_encrypted_with_it(self) -> None:
        f = Fake([TOKEN, key_answer(), PAID, PAID])
        a = airtel(f, pin="1234")
        s = a.disburse(500, "242041234567", "pay", id="d1")
        a.disburse(500, "041234567", "pay", id="d2")
        assert (s.id, s.status, s.airtel_money_id) == ("d1", "TS", "MP3")
        assert len(ends(f, "/v1/rsa/encryption-keys")) == 1
        body = f.body(2)
        assert body["payee"] == {"msisdn": "041234567"}
        assert (body["reference"], body["transaction"]) == ("pay", {"amount": 500, "id": "d1"})
        assert decrypt(body["pin"]) == "1234"

    def test_uses_the_portals_key_when_given_and_needs_a_pin(self) -> None:
        f = Fake([TOKEN, PAID])
        airtel(f, pin="1234", public_key=B64).disburse(1, "041234567", "r")
        assert len(f.seen) == 2
        with pytest.raises(ValueError, match=r"^this call needs the app's pin$"):
            airtel(f).disburse(1, "0", "r")

    def test_says_which_extra_to_install_without_cryptography_before_calling(
        self, monkeypatch: pytest.MonkeyPatch
    ) -> None:
        monkeypatch.setitem(sys.modules, "cryptography.hazmat.primitives.serialization", None)
        f = Fake([])
        for send in (airtel(f, pin="1").disburse, airtel(f, pin="1").cash_in):
            with pytest.raises(ImportError, match=re.escape("mbongo[airtel]")):
                send(1, "0", "r")
        assert f.seen == []

    def test_sees_a_reused_id_as_a_duplicate(self) -> None:
        f = Fake([TOKEN, env({}, "DP00900001011", False, "Transaction with similar information already exists")])
        with pytest.raises(AirtelDuplicateError):
            airtel(f, pin="1", public_key=B64).disburse(1, "0", "r")

    def test_fetches_the_key_again_once_when_airtel_says_the_pin_was_encrypted_with_another_key(self) -> None:
        f = Fake([TOKEN, key_answer(OTHER_B64), WRONG_KEY, key_answer(), PAID])
        assert airtel(f, pin="1234").disburse(1, "0", "r", id="d1").status == "TS"
        sends = [json.loads(s.content) for s in ends(f, "/disbursements/")]
        assert [b["transaction"]["id"] for b in sends] == ["d1", "d1"]
        assert decrypt(sends[1]["pin"]) == "1234"

    def test_does_not_send_again_on_router116_with_the_portals_key_or_twice(self) -> None:
        given = Fake([TOKEN, WRONG_KEY])
        with pytest.raises(AirtelError) as e:
            airtel(given, pin="1", public_key=B64).disburse(1, "0", "r")
        assert e.value.code == "ROUTER116"
        assert len(given.seen) == 2
        fetched = Fake([TOKEN, key_answer(), WRONG_KEY, key_answer(), WRONG_KEY])
        with pytest.raises(AirtelError) as e:
            airtel(fetched, pin="1").disburse(1, "0", "r")
        assert e.value.code == "ROUTER116"
        assert len(fetched.seen) == 5

    def test_reads_valid_upto_as_congo_time_so_a_key_given_for_30_more_minutes_utc_is_fetched_again(self) -> None:
        upto = (datetime.now(timezone.utc) + timedelta(minutes=30)).strftime("%d-%m-%Y %H:%M:%S")
        f = Fake([TOKEN, key_answer(upto=upto), PAID, key_answer(upto=upto), PAID])
        a = airtel(f, pin="1234")
        a.disburse(1, "0", "r")
        a.disburse(1, "0", "r")
        assert len(ends(f, "/v1/rsa/encryption-keys")) == 2

    def test_reads_a_disbursements_success_with_a_001_code_as_ts(self) -> None:
        f = Fake([TOKEN, env({"transaction": {"id": "d1", "status": "SUCCESS"}}, "DP00900001001")])
        assert airtel(f, pin="1", public_key=B64).disburse(1, "0", "r", id="d1").status == "TS"

    def test_does_not_call_a_failed_key_fetch_an_unknown_outcome(self) -> None:
        f = Fake([TOKEN, reply(503, {})])
        with pytest.raises(AirtelError) as e:
            airtel(f, pin="1").disburse(1, "0", "r")
        assert (e.value.status, e.value.outcome_unknown) == (503, False)
        assert len(f.seen) == 2


class TestLostAnswers:
    def test_lets_a_token_failure_through_as_it_is_the_payment_was_never_sent(self) -> None:
        f = Fake([lost])
        with pytest.raises(httpx.ConnectError):
            airtel(f).collect(1, "0", "r")
        assert len(f.seen) == 1

    def test_lets_a_token_failure_after_a_401_through_as_it_is(self) -> None:
        with pytest.raises(httpx.ConnectError):
            airtel(Fake([TOKEN, reply(401, {}), lost])).collect(1, "0", "r")

    def test_does_not_tell_a_refund_with_no_answer_to_ask_a_status_that_does_not_exist(self) -> None:
        with pytest.raises(AirtelNoAnswerError, match=r"no refund status call.*balance") as e:
            airtel(Fake([TOKEN, lost])).refund("MP1")
        assert e.value.id == "MP1"

    def test_says_the_outcome_is_unknown_when_a_200_answer_cant_be_read(self) -> None:
        html: Reply = lambda _: httpx.Response(200, content=b"<html>gateway")  # noqa: E731
        for answer in (html, reply(200, {}), reply(200)):
            with pytest.raises(AirtelError) as e:
                airtel(Fake([TOKEN, answer])).collect(1, "0", "r")
            assert (e.value.status, e.value.outcome_unknown) == (200, True)

    def test_does_not_call_a_token_failure_an_unknown_outcome(self) -> None:
        f = Fake([reply(503, {})])
        with pytest.raises(AirtelError) as e:
            airtel(f).collect(1, "0", "r")
        assert (e.value.status, e.value.outcome_unknown) == (503, False)
        assert len(f.seen) == 1


class TestCashAndUser:
    def test_cash_in_sends_the_encrypted_pin_and_a_string_amount_and_reads_success_as_ts(self) -> None:
        ok = env(
            {
                "message": "Transaction Successfull",
                "status": "SUCCESS",
                "transaction": {"airtel_money_id": "MP1", "id": "c1"},
            },
            "DP01000001001",
        )
        f = Fake([TOKEN, ok])
        s = airtel(f, pin="1234", public_key=B64).cash_in(2500, "242051234567", "pay 1", id="c1")
        assert (s.id, s.status, s.airtel_money_id, s.code) == ("c1", "TS", "MP1", "DP01000001001")
        assert (f.seen[1].method, str(f.seen[1].url)) == ("POST", "http://m/standard/v1/cashin/")
        body = f.body(1)
        assert (body["subscriber"], body["reference"], body["transaction"]) == (
            {"msisdn": "051234567"},
            "pay 1",
            {"amount": "2500", "id": "c1"},
        )
        assert decrypt(body["pin"]) == "1234"

    def test_cash_in_needs_the_pin_and_a_number_before_calling(self) -> None:
        f = Fake([])
        with pytest.raises(ValueError, match="pin"):
            airtel(f).cash_in(1, "0", "r")
        with pytest.raises(ValueError, match="amount"):
            airtel(f, pin="1", public_key=B64).cash_in("x", "0", "r")
        assert f.seen == []

    def test_cash_out_sends_no_pin_and_reads_data_id_and_status(self) -> None:
        f = Fake([TOKEN, env({"id": "c2", "status": "SUCCESS"}, "DP01000001001")])
        s = airtel(f).cash_out("700", "051234567", "r", id="c2")
        assert (s.id, s.status) == ("c2", "TS")
        assert str(f.seen[1].url) == "http://m/standard/v1/cashout/"
        assert f.body(1) == {
            "subscriber": {"msisdn": "051234567"},
            "reference": "r",
            "transaction": {"amount": "700", "id": "c2"},
        }

    def test_writes_a_cash_amount_without_an_exponent(self) -> None:
        for amount, written in ((0.00001, "0.00001"), (Decimal("2.50"), "2.5"), ("1e3", "1000"), (0.1, "0.1")):
            f = Fake([TOKEN, env({"id": "c7", "status": "SUCCESS"}, "DP01000001001")])
            airtel(f).cash_out(amount, "0", "r", id="c7")
            assert f.body(1)["transaction"]["amount"] == written

    def test_keeps_a_status_still_in_progress_as_airtel_gives_it(self) -> None:
        f = Fake([TOKEN, env({"id": "c3", "status": "TIP"}, "DP01000001006")])
        s = airtel(f).cash_out(1, "0", "r", id="c3")
        assert (s.id, s.status) == ("c3", "TIP")

    def test_raises_airtels_code_for_a_refused_cash_out_and_a_duplicate_for_a_reused_id(self) -> None:
        f = Fake(
            [
                TOKEN,
                env({"id": "c4", "status": "FAILED"}, "DP01000001007", False, "Insufficient Funds"),
                env({}, "DP01000001011", False),
            ]
        )
        a = airtel(f)
        with pytest.raises(AirtelError) as e:
            a.cash_out(1, "0", "r", id="c4")
        assert type(e.value) is AirtelError
        assert (e.value.code, e.value.outcome_unknown) == ("DP01000001007", False)
        with pytest.raises(AirtelDuplicateError):
            a.cash_out(1, "0", "r", id="c4")

    def test_reads_a_user_by_national_number(self) -> None:
        user = {
            "first_name": "A",
            "last_name": "B",
            "grade": "SUBS",
            "is_barred": False,
            "is_pin_set": True,
            "msisdn": "051234567",
            "registration": {"status": "SUBS"},
        }
        f = Fake([TOKEN, env(user, "DP02000001001")])
        assert airtel(f).get_user("+242 05 123 4567") == AirtelUser("051234567", "A", "B", "SUBS", False, True, "SUBS")
        assert (f.seen[1].method, str(f.seen[1].url)) == ("GET", "http://m/standard/v1/users/051234567")

    def test_raises_for_an_unknown_user_and_does_not_call_it_an_unknown_outcome(self) -> None:
        f = Fake(
            [TOKEN, reply(200, {"data": {}, "status": {"code": "200", "message": "User not found", "success": False}})]
        )
        with pytest.raises(AirtelError, match=r"^user: HTTP 200.*User not found") as e:
            airtel(f).get_user("059999999")
        assert not e.value.outcome_unknown

    def test_reads_the_user_when_success_is_false_beside_real_data(self) -> None:
        f = Fake([TOKEN, env({"first_name": "A", "msisdn": "051234567"}, "DP02000001001", False)])
        u = airtel(f).get_user("051234567")
        assert (u.msisdn, u.first_name) == ("051234567", "A")

    def test_cash_in_fetches_the_key_again_once_on_router116_with_the_same_id(self) -> None:
        ok = env({"status": "SUCCESS", "transaction": {"airtel_money_id": "MP2", "id": "c5"}}, "DP01000001001")
        f = Fake([TOKEN, key_answer(OTHER_B64), WRONG_KEY, key_answer(), ok])
        assert airtel(f, pin="1234").cash_in(1, "0", "r", id="c5").status == "TS"
        assert [json.loads(s.content)["transaction"]["id"] for s in ends(f, "/cashin/")] == ["c5", "c5"]


def sign(s: str, key: str = "k") -> str:
    return base64.b64encode(hmac.new(key.encode(), s.encode(), hashlib.sha256).digest()).decode()


class TestCallbacks:
    tx: ClassVar[dict[str, str]] = {
        "id": "o1",
        "message": "Paid XAF 1,000 to A&B",
        "status_code": "TS",
        "airtel_money_id": "MP1",
    }
    plain = json.dumps(tx, separators=(",", ":"))

    def test_reads_the_body_as_a_dict_a_string_or_bytes(self) -> None:
        cb = parse_airtel_callback({"transaction": self.tx})
        assert cb == AirtelCallback("o1", "TS", "MP1", "Paid XAF 1,000 to A&B")
        assert parse_airtel_callback(json.dumps({"transaction": self.tx})).id == "o1"
        assert parse_airtel_callback(json.dumps({"transaction": self.tx}).encode()).id == "o1"
        with pytest.raises(ValueError, match="not an Airtel callback"):
            parse_airtel_callback({"hello": 1})

    def test_checks_the_hash_with_the_callback_key_in_both_json_spellings(self) -> None:
        plain, go_style = sign(self.plain), sign(self.plain.replace("&", "\\u0026"))
        assert parse_airtel_callback({"transaction": self.tx, "hash": plain}, "k").status == "TS"
        assert parse_airtel_callback({"transaction": self.tx, "hash": go_style}, "k").status == "TS"
        with pytest.raises(ValueError, match="hash"):
            parse_airtel_callback({"transaction": self.tx, "hash": plain}, "other")
        with pytest.raises(ValueError, match="hash"):
            parse_airtel_callback({"transaction": self.tx}, "k")
        with pytest.raises(ValueError, match="hash"):
            parse_airtel_callback({"transaction": self.tx, "hash": "not base64!"}, "k")

    def test_reads_numeric_ids_as_text_and_refuses_a_boolean_id(self) -> None:
        cb = parse_airtel_callback({"transaction": {"id": 12, "status_code": "TF", "airtel_money_id": 99}})
        assert (cb.id, cb.airtel_money_id) == ("12", "99")
        with pytest.raises(ValueError, match="not an Airtel callback"):
            parse_airtel_callback({"transaction": {"id": True, "status_code": "TS"}})

    def test_hashes_a_dict_as_json_stringify_writes_it(self) -> None:
        tx = {"id": "o1", "status_code": "TS", "amount": 1500.0, "note": "é <b>"}
        written = '{"id":"o1","status_code":"TS","amount":1500,"note":"é <b>"}'
        assert parse_airtel_callback({"transaction": tx, "hash": sign(written)}, "k").id == "o1"
        go = written.replace("<", "\\u003c").replace(">", "\\u003e")
        assert parse_airtel_callback({"transaction": tx, "hash": sign(go)}, "k").id == "o1"

    def test_hashes_a_dicts_numbers_as_javascript_writes_them(self) -> None:
        tx = {"id": "o1", "status_code": "TS", "a": 0.00001, "b": 1e-7, "c": 2.0**60, "d": 1.5e22}
        written = '{"id":"o1","status_code":"TS","a":0.00001,"b":1e-7,"c":1152921504606847000,"d":1.5e+22}'
        assert parse_airtel_callback({"transaction": tx, "hash": sign(written)}, "k").id == "o1"

    def test_refuses_to_skip_the_check_when_the_body_has_a_hash_but_the_key_is_missing_or_empty(self) -> None:
        h = sign(self.plain)
        with pytest.raises(ValueError, match="give the callback key"):
            parse_airtel_callback({"transaction": self.tx, "hash": h})
        with pytest.raises(ValueError, match="key is empty"):
            parse_airtel_callback({"transaction": self.tx, "hash": h}, "")
        with pytest.raises(ValueError, match="key is empty"):
            parse_airtel_callback({"transaction": self.tx}, "")

    def test_checks_the_hash_on_the_bytes_sent_when_given_the_body_as_text(self) -> None:
        sent = '{ "id": "o1", "amount": 1500.00, "status_code": "TS", "airtel_money_id": "MP1", "note": "a\\/b}" }'
        body = f'{{"transaction" : {sent},\n "hash": "{sign(sent)}"}}'
        assert raw_transaction(body) == sent
        assert parse_airtel_callback(body, "k").status == "TS"
        assert parse_airtel_callback(body.encode(), "k").status == "TS"
        with pytest.raises(ValueError, match="hash"):
            parse_airtel_callback(json.loads(body), "k")
        assert raw_transaction('{"a": {"transaction": 1}, "transaction": "x"}') == '"x"'

    def test_takes_only_a_key_named_transaction_not_a_value(self) -> None:
        assert raw_transaction('{"kind":"transaction","transaction":{"amount":1500.00}}') == '{"amount":1500.00}'
        assert raw_transaction('{"transaction": 12 , "x": 1}') == "12"

    def test_refuses_a_callback_with_two_transaction_fields_whose_hash_covers_only_one(self) -> None:
        signed = '{"id":"mine","status_code":"TS","airtel_money_id":"MP1"}'
        body = f'{{"transaction":{signed},"transaction":{{"id":"victim","status_code":"TS"}},"hash":"{sign(signed)}"}}'
        with pytest.raises(ValueError, match="two transaction"):
            parse_airtel_callback(body, "k")

    def test_sees_a_second_transaction_key_written_with_escapes(self) -> None:
        signed = '{"id":"mine","status_code":"TS"}'
        victim = '"\\u0074ransaction":{"id":"victim","status_code":"TS"}'
        body = f'{{"transaction":{signed},{victim},"hash":"{sign(signed)}"}}'
        assert json.loads(body)["transaction"]["id"] == "victim"
        with pytest.raises(ValueError, match="two transaction"):
            parse_airtel_callback(body, "k")
