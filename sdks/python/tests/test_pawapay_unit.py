from __future__ import annotations

import base64
import hashlib
import json
import re
import threading
import time
from decimal import Decimal
from typing import Any

import anyio
import httpx
import pytest
from conftest import Fake, Reply, lost, reply
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec, rsa
from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature

from mbongo import (
    AsyncPawapay,
    Pawapay,
    PawapayDuplicateError,
    PawapayError,
    PawapayFailureReason,
    PawapayNoAnswerError,
    PawapayPayoutInput,
    PawapayWalletBalance,
    congo_provider,
    parse_pawapay_callback,
    parse_pawapay_payout_callback,
    parse_pawapay_refund_callback,
    pawapay_number,
)

ID = "8917c345-4791-4285-a416-62f24b6982db"
SANDBOX = "https://api.sandbox.pawapay.io"


def pawapay(f: Fake, **kw: Any) -> Pawapay:
    return Pawapay("sandbox", api_token="tok", http_client=f.client(), **kw)


def found(status: str, **extra: Any) -> Reply:
    return reply(
        200,
        {"status": "FOUND", "data": {"depositId": ID, "status": status, "amount": "1500", "currency": "XAF", **extra}},
    )


def test_picks_pawapays_url_for_each_mode() -> None:
    assert Pawapay("sandbox", api_token="t").base_url == SANDBOX
    assert Pawapay("live", api_token="t").base_url == "https://api.pawapay.io"
    p = Pawapay("mock", api_token="t", base_url="http://localhost:8080/")
    assert (p.base_url, p.currency, p.mode) == ("http://localhost:8080", "XAF", "mock")


def test_refuses_mock_mode_without_a_url_unknown_modes_and_no_token() -> None:
    with pytest.raises(ValueError, match="base_url"):
        Pawapay("mock", api_token="t")
    with pytest.raises(ValueError, match="unknown mode"):
        Pawapay("prod", api_token="t")  # type: ignore[arg-type]
    with pytest.raises(ValueError, match="api_token"):
        Pawapay("live", api_token="")


def test_writes_numbers_with_242_and_digits_only() -> None:
    assert pawapay_number("06 123 45 67") == "242061234567"
    assert pawapay_number("+242 06 123 4567") == "242061234567"
    assert pawapay_number("00242061234567") == "242061234567"
    assert pawapay_number("260763456789") == "260763456789"
    with pytest.raises(ValueError, match="no digits"):
        pawapay_number("abc")


def test_guesses_the_congo_operator_from_the_prefix() -> None:
    assert congo_provider("061234567") == "MTN_MOMO_COG"
    assert congo_provider("242051234567") == "AIRTEL_COG"
    assert congo_provider("242041234567") == "AIRTEL_COG"
    assert congo_provider("242221234567") is None
    assert congo_provider("260763456789") is None


def test_sends_the_deposit_with_the_token_the_number_and_the_guessed_operator() -> None:
    f = Fake([reply(200, {"depositId": ID, "status": "ACCEPTED", "created": "2026-12-08T10:00:00Z"})])
    got = pawapay(f).deposit(
        1500,
        "061234567",
        deposit_id=ID,
        client_reference_id="o-42",
        customer_message="Order 42",
        metadata=[{"orderId": "o-42"}],
    )
    assert got == ID
    s = f.seen[0]
    assert (s.method, str(s.url), s.headers["Authorization"]) == ("POST", f"{SANDBOX}/v2/deposits", "Bearer tok")
    assert f.body(0) == {
        "depositId": ID,
        "amount": "1500",
        "currency": "XAF",
        "payer": {"type": "MMO", "accountDetails": {"phoneNumber": "242061234567", "provider": "MTN_MOMO_COG"}},
        "clientReferenceId": "o-42",
        "customerMessage": "Order 42",
        "metadata": [{"orderId": "o-42"}],
    }


def test_makes_a_uuid_when_none_is_given_and_keeps_the_operator_given() -> None:
    f = Fake([reply(200, {"status": "ACCEPTED"})])
    id = pawapay(f).deposit("100", "242061234567", provider="AIRTEL_COG")
    assert re.fullmatch(r"[0-9a-f-]{36}", id)
    assert f.body(0)["payer"]["accountDetails"]["provider"] == "AIRTEL_COG"


@pytest.mark.parametrize(
    "amount",
    ["x", "1e3", "-5", "0", "0.00", "100.", "1.23456", "0x10", "01", 0.1 + 0.2, -100, 1e21, "", True, Decimal("NaN")],
)
def test_refuses_a_bad_amount_before_calling(amount: Any) -> None:
    f = Fake([])
    with pytest.raises(ValueError, match="amount"):
        pawapay(f).deposit(amount, "061234567")
    assert f.seen == []


@pytest.mark.parametrize(
    ("amount", "sent"),
    [
        (1500.5, "1500.5"),
        (1500.0, "1500"),
        (Decimal("1500.00"), "1500"),
        (" 25.125 ", "25.125"),
        ("1500.00", "1500"),
        ("20.50", "20.5"),
        ("1.2345", "1.2345"),
    ],
)
def test_writes_amounts_as_pawapay_wants_them(amount: Any, sent: str) -> None:
    f = Fake([reply(200, {"status": "ACCEPTED"})])
    pawapay(f).deposit(amount, "061234567")
    assert f.body(0)["amount"] == sent


def test_puts_242_in_front_only_for_a_congo_provider() -> None:
    f = Fake([reply(200, {"status": "ACCEPTED"})] * 3)
    p = pawapay(f)
    p.payout(1, "076123456", provider="ORANGE_SLE")
    p.deposit(1, "+232 76 123 456", provider="ORANGE_SLE")
    p.deposit(1, "051234567", provider="AIRTEL_COG")
    assert f.body(0)["recipient"]["accountDetails"]["phoneNumber"] == "076123456"
    assert f.body(1)["payer"]["accountDetails"]["phoneNumber"] == "23276123456"
    assert f.body(2)["payer"]["accountDetails"]["phoneNumber"] == "242051234567"


def test_refuses_a_number_it_cannot_place_before_calling() -> None:
    f = Fake([])
    with pytest.raises(ValueError, match="no provider"):
        pawapay(f).deposit(1, "260763456789")


def test_raises_rejected_with_pawapays_code_not_as_an_unknown_outcome() -> None:
    f = Fake(
        [
            reply(
                200,
                {
                    "depositId": ID,
                    "status": "REJECTED",
                    "failureReason": {"failureCode": "INVALID_PHONE_NUMBER", "failureMessage": "bad number"},
                },
            )
        ]
    )
    with pytest.raises(PawapayError, match="bad number") as e:
        pawapay(f).deposit(1, "061234567")
    assert (e.value.status, e.value.code, e.value.outcome_unknown) == (200, "INVALID_PHONE_NUMBER", False)


def test_raises_a_400_and_a_401_as_known_failures() -> None:
    f = Fake(
        [
            reply(400, {"status": "REJECTED", "failureReason": {"failureCode": "INVALID_PARAMETER"}}),
            reply(401, {"status": "REJECTED", "failureReason": {"failureCode": "AUTHENTICATION_ERROR"}}),
        ]
    )
    p = pawapay(f)
    for status, code in ((400, "INVALID_PARAMETER"), (401, "AUTHENTICATION_ERROR")):
        with pytest.raises(PawapayError) as e:
            p.deposit(1, "061234567")
        assert (e.value.status, e.value.code, e.value.outcome_unknown) == (status, code, False)


def test_raises_duplicate_ignored_as_a_duplicate() -> None:
    f = Fake([reply(200, {"depositId": ID, "status": "DUPLICATE_IGNORED"})])
    with pytest.raises(PawapayDuplicateError):
        pawapay(f).deposit(1, "061234567", deposit_id=ID)


def test_calls_a_500_a_200_without_status_and_a_lost_answer_unknown_outcomes() -> None:
    f = Fake(
        [
            reply(500, {"depositId": ID, "failureReason": {"failureCode": "UNKNOWN_ERROR"}}),
            reply(200, {}),
            reply(408, {}),
            lost,
        ]
    )
    p = pawapay(f)
    with pytest.raises(PawapayError) as e:
        p.deposit(1, "061234567", deposit_id=ID)
    assert (e.value.code, e.value.outcome_unknown, e.value.id, e.value.ids) == ("UNKNOWN_ERROR", True, ID, [ID])
    with pytest.raises(PawapayError) as e:
        p.deposit(1, "061234567", deposit_id=ID)
    assert e.value.outcome_unknown
    with pytest.raises(PawapayError) as e:
        p.deposit(1, "061234567", deposit_id=ID)
    assert e.value.outcome_unknown
    with pytest.raises(PawapayNoAnswerError) as n:
        p.deposit(1, "061234567", deposit_id=ID)
    assert (n.value.id, n.value.ids, n.value.outcome_unknown) == (ID, [ID], True)


def test_reads_a_found_deposit_and_not_found_as_a_status() -> None:
    f = Fake(
        [
            found(
                "FAILED",
                payer={"type": "MMO", "accountDetails": {"phoneNumber": "242061234567", "provider": "MTN_MOMO_COG"}},
                failureReason={"failureCode": "INSUFFICIENT_BALANCE", "failureMessage": "low"},
            ),
            reply(200, {"status": "NOT_FOUND"}),
        ]
    )
    p = pawapay(f)
    d = p.get_deposit(ID)
    assert (d.deposit_id, d.status, d.amount, d.phone_number, d.provider) == (
        ID,
        "FAILED",
        "1500",
        "242061234567",
        "MTN_MOMO_COG",
    )
    assert d.failure_reason == PawapayFailureReason("INSUFFICIENT_BALANCE", "low")
    assert d.raw["currency"] == "XAF"
    assert str(f.seen[0].url) == f"{SANDBOX}/v2/deposits/{ID}"
    nf = p.get_deposit(ID)
    assert (nf.deposit_id, nf.status, nf.amount) == (ID, "NOT_FOUND", None)


def test_refuses_a_status_answer_it_cannot_read() -> None:
    f = Fake(
        [
            reply(200, {"status": "FOUND", "data": {}}),
            reply(403, {"failureReason": {"failureCode": "AUTHORISATION_ERROR"}}),
        ]
    )
    p = pawapay(f)
    with pytest.raises(PawapayError):
        p.get_deposit(ID)
    with pytest.raises(PawapayError) as e:
        p.get_deposit(ID)
    assert e.value.code == "AUTHORISATION_ERROR"


def test_keeps_asking_through_non_final_statuses_5xx_408_429_and_lost_answers() -> None:
    f = Fake(
        [
            found("ACCEPTED"),
            reply(500, {}),
            reply(408, {}),
            reply(429, {}),
            lost,
            lambda _: httpx.ReadTimeout("timed out"),
            reply(200, {"status": "NOT_FOUND"}),
            found("PROCESSING"),
            found("COMPLETED"),
        ]
    )
    assert pawapay(f).wait_for_deposit(ID, interval=0.001, timeout=5).status == "COMPLETED"
    assert len(f.seen) == 9


def test_stops_on_a_4xx_that_will_not_change_and_returns_the_last_status_when_time_is_up() -> None:
    f = Fake([reply(401, {"failureReason": {"failureCode": "AUTHENTICATION_ERROR"}})])
    with pytest.raises(PawapayError) as e:
        pawapay(f).wait_for_deposit(ID, interval=0.001)
    assert e.value.status == 401
    g = Fake([found("PROCESSING")])
    assert pawapay(g).wait_for_deposit(ID, interval=0.01, timeout=0.005).status == "PROCESSING"
    h = Fake([lost])
    with pytest.raises(httpx.ConnectError):
        pawapay(h).wait_for_deposit(ID, interval=0.01, timeout=0.005)


def test_resends_a_callback() -> None:
    f = Fake(
        [
            reply(200, {"depositId": ID, "status": "ACCEPTED"}),
            reply(200, {"depositId": ID, "status": "REJECTED", "failureReason": {"failureCode": "INVALID_STATE"}}),
        ]
    )
    p = pawapay(f)
    p.resend_deposit_callback(ID)
    assert (f.seen[0].method, str(f.seen[0].url)) == ("POST", f"{SANDBOX}/v2/deposits/resend-callback/{ID}")
    with pytest.raises(PawapayError) as e:
        p.resend_deposit_callback(ID)
    assert e.value.code == "INVALID_STATE"


def test_predicts_a_provider_and_reads_the_active_configuration() -> None:
    f = Fake(
        [
            reply(200, {"country": "COG", "provider": "MTN_MOMO_COG", "phoneNumber": "242061234567"}),
            reply(200, {"countries": [{"country": "COG", "providers": [{"provider": "AIRTEL_COG"}]}]}),
            reply(200, {}),
        ]
    )
    p = pawapay(f)
    pred = p.predict_provider("+242 06 123 4567")
    assert (pred.country, pred.provider, pred.phone_number) == ("COG", "MTN_MOMO_COG", "242061234567")
    assert f.body(0) == {"phoneNumber": "+242 06 123 4567"}
    conf = p.active_conf(country="COG", operation_type="DEPOSIT")
    assert conf["countries"][0]["providers"][0]["provider"] == "AIRTEL_COG"
    assert str(f.seen[1].url) == f"{SANDBOX}/v2/active-conf?country=COG&operationType=DEPOSIT"
    p.active_conf()
    assert str(f.seen[2].url) == f"{SANDBOX}/v2/active-conf"


def test_reads_a_callback_body() -> None:
    body = json.dumps({"depositId": ID, "status": "COMPLETED", "amount": "1500", "providerTransactionId": "p1"})
    for b in (body, body.encode(), json.loads(body)):
        d = parse_pawapay_callback(b)
        assert (d.deposit_id, d.status, d.provider_transaction_id) == (ID, "COMPLETED", "p1")
    with pytest.raises(ValueError, match="not a pawaPay"):
        parse_pawapay_callback({"status": "COMPLETED"})


ID2 = "0c0b7e8e-61c5-4b55-a3d8-2c8f4d4a3b61"
ID3 = "5e1f4a2b-9c3d-4e6f-8a7b-1c2d3e4f5a6b"


def test_sends_a_payout_to_a_congo_number_with_its_provider_guessed() -> None:
    f = Fake([reply(200, {"payoutId": ID, "status": "ACCEPTED", "created": "2026-12-09T10:00:00Z"})])
    got = pawapay(f).payout(
        1500, "05 123 45 67", payout_id=ID, client_reference_id="w-1", customer_message="Gains semaine"
    )
    assert got == ID
    assert (f.seen[0].method, str(f.seen[0].url)) == ("POST", f"{SANDBOX}/v2/payouts")
    assert f.body(0) == {
        "payoutId": ID,
        "amount": "1500",
        "currency": "XAF",
        "recipient": {"type": "MMO", "accountDetails": {"phoneNumber": "242051234567", "provider": "AIRTEL_COG"}},
        "clientReferenceId": "w-1",
        "customerMessage": "Gains semaine",
    }


def test_raises_on_a_rejected_a_duplicate_and_a_lost_payout_naming_the_payout_id() -> None:
    f = Fake(
        [
            reply(
                200, {"payoutId": ID, "status": "REJECTED", "failureReason": {"failureCode": "AMOUNT_OUT_OF_BOUNDS"}}
            ),
            reply(200, {"payoutId": ID, "status": "DUPLICATE_IGNORED"}),
            lost,
        ]
    )
    p = pawapay(f)
    with pytest.raises(PawapayError) as e:
        p.payout(1, "061234567", payout_id=ID)
    assert (e.value.code, e.value.id, e.value.ids) == ("AMOUNT_OUT_OF_BOUNDS", ID, [ID])
    with pytest.raises(PawapayDuplicateError) as d:
        p.payout(1, "061234567", payout_id=ID)
    assert d.value.id == ID
    with pytest.raises(PawapayNoAnswerError) as n:
        p.payout(1, "061234567", payout_id=ID)
    assert n.value.id == ID
    with pytest.raises(ValueError, match="no provider"):
        p.payout(1, "071234567")


def test_sends_a_bulk_payout_and_gives_each_result_in_order() -> None:
    f = Fake(
        [
            reply(
                200,
                [
                    {"payoutId": ID, "status": "ACCEPTED", "created": "c"},
                    {"payoutId": ID2, "status": "REJECTED", "failureReason": {"failureCode": "INVALID_PHONE_NUMBER"}},
                    {"status": "ACCEPTED"},
                    {"payoutId": ID3, "failureReason": {"failureCode": "UNKNOWN_ERROR"}},
                ],
            )
        ]
    )
    r = pawapay(f).payouts(
        [
            PawapayPayoutInput(10, "061234567", payout_id=ID),
            PawapayPayoutInput("20.50", "241011234567", provider="AIRTEL_GAB", payout_id=ID2),
            PawapayPayoutInput(5, "061234567"),
            PawapayPayoutInput(5, "061234567", payout_id=ID3),
        ]
    )
    assert [x.outcome_unknown for x in r] == [False, False, False, True]
    assert r[3].status == ""
    assert [(x.payout_id, x.status, x.created) for x in r[:2]] == [(ID, "ACCEPTED", "c"), (ID2, "REJECTED", None)]
    assert r[1].failure_reason == PawapayFailureReason("INVALID_PHONE_NUMBER")
    assert str(f.seen[0].url) == f"{SANDBOX}/v2/payouts/bulk"
    sent = f.body(0)
    assert [b["payoutId"] for b in sent[:2]] == [ID, ID2]
    assert r[2].payout_id == sent[2]["payoutId"]
    assert (sent[1]["amount"], sent[1]["recipient"]["accountDetails"]["provider"]) == ("20.5", "AIRTEL_GAB")


def test_raises_on_a_bulk_call_that_fails_whole_and_lists_every_id_when_the_answer_is_lost() -> None:
    f = Fake([reply(500, {"failureReason": {"failureCode": "UNKNOWN_ERROR"}}), lost])
    p = pawapay(f)
    items = [PawapayPayoutInput(1, "061234567", payout_id=ID), PawapayPayoutInput(1, "061234567", payout_id=ID2)]
    with pytest.raises(PawapayError) as e:
        p.payouts(items)
    assert (e.value.outcome_unknown, e.value.id, e.value.ids) == (True, ID, [ID, ID2])
    with pytest.raises(PawapayNoAnswerError) as n:
        p.payouts(items)
    assert n.value.ids == [ID, ID2]


def test_refuses_an_empty_bulk_payout_without_calling_pawapay() -> None:
    f = Fake([])
    with pytest.raises(ValueError, match="at least one payout"):
        pawapay(f).payouts([])
    assert f.seen == []


def test_reads_a_payout_and_waits_through_enqueued() -> None:
    def payout(status: str) -> Reply:
        recipient = {"accountDetails": {"phoneNumber": "242061234567", "provider": "MTN_MOMO_COG"}}
        return reply(200, {"status": "FOUND", "data": {"payoutId": ID, "status": status, "recipient": recipient}})

    f = Fake([reply(200, {"status": "NOT_FOUND"}), payout("ENQUEUED"), payout("PROCESSING"), payout("COMPLETED")])
    p = pawapay(f)
    nf = p.get_payout(ID)
    assert (nf.payout_id, nf.status) == (ID, "NOT_FOUND")
    assert str(f.seen[0].url) == f"{SANDBOX}/v2/payouts/{ID}"
    o = p.wait_for_payout(ID, interval=0.001, timeout=5)
    assert (o.status, o.phone_number, o.provider) == ("COMPLETED", "242061234567", "MTN_MOMO_COG")


def test_refunds_a_deposit_and_reads_the_refund() -> None:
    f = Fake(
        [
            reply(200, {"refundId": ID2, "status": "ACCEPTED"}),
            reply(
                200,
                {
                    "status": "FOUND",
                    "data": {
                        "refundId": ID2,
                        "status": "FAILED",
                        "failureReason": {"failureCode": "DEPOSIT_NOT_FOUND"},
                    },
                },
            ),
            reply(200, {"status": "FOUND", "data": {"refundId": ID2, "status": "COMPLETED"}}),
        ]
    )
    p = pawapay(f)
    assert p.refund(ID, "500.00", refund_id=ID2, client_reference_id="r-1") == ID2
    assert str(f.seen[0].url) == f"{SANDBOX}/v2/refunds"
    assert f.body(0) == {
        "refundId": ID2,
        "depositId": ID,
        "amount": "500",
        "currency": "XAF",
        "clientReferenceId": "r-1",
    }
    r = p.get_refund(ID2)
    assert (r.refund_id, r.status, r.failure_reason) == (ID2, "FAILED", PawapayFailureReason("DEPOSIT_NOT_FOUND"))
    assert p.wait_for_refund(ID2, interval=0.001).status == "COMPLETED"


def test_resends_callbacks_and_fails_enqueued_payouts_and_refunds() -> None:
    ok = reply(200, {"status": "ACCEPTED"})
    f = Fake([ok, ok, ok, ok, reply(200, {"status": "REJECTED", "failureReason": {"failureCode": "INVALID_STATE"}})])
    p = pawapay(f)
    p.resend_payout_callback(ID)
    p.fail_enqueued_payout(ID)
    p.resend_refund_callback(ID2)
    p.fail_enqueued_refund(ID2)
    with pytest.raises(PawapayError) as e:
        p.fail_enqueued_payout(ID)
    assert e.value.code == "INVALID_STATE"
    assert [str(s.url).removeprefix(SANDBOX) for s in f.seen] == [
        f"/v2/payouts/resend-callback/{ID}",
        f"/v2/payouts/fail-enqueued/{ID}",
        f"/v2/refunds/resend-callback/{ID2}",
        f"/v2/refunds/fail-enqueued/{ID2}",
        f"/v2/payouts/fail-enqueued/{ID}",
    ]


def test_reads_the_wallet_balances() -> None:
    f = Fake(
        [
            reply(200, {"balances": [{"country": "COG", "balance": "1000.5", "currency": "XAF", "provider": ""}]}),
            reply(200, {}),
        ]
    )
    p = pawapay(f)
    assert p.wallet_balances(country="COG") == [PawapayWalletBalance("COG", "1000.5", "XAF", None)]
    assert str(f.seen[0].url) == f"{SANDBOX}/v2/wallet-balances?country=COG"
    with pytest.raises(PawapayError):
        p.wallet_balances()
    assert str(f.seen[1].url) == f"{SANDBOX}/v2/wallet-balances"


def test_reads_payout_and_refund_callbacks_and_tells_them_apart() -> None:
    payout = {"payoutId": ID, "status": "COMPLETED", "amount": "10.00"}
    refund = {"refundId": ID2, "status": "FAILED", "depositId": ID}
    o = parse_pawapay_payout_callback(json.dumps(payout))
    assert (o.payout_id, o.status, o.amount) == (ID, "COMPLETED", "10.00")
    r = parse_pawapay_refund_callback(refund)
    assert (r.refund_id, r.status) == (ID2, "FAILED")
    with pytest.raises(ValueError, match="not a pawaPay payout"):
        parse_pawapay_payout_callback(refund)
    with pytest.raises(ValueError, match="not a pawaPay refund"):
        parse_pawapay_refund_callback(payout)
    for body in (payout, refund):
        with pytest.raises(ValueError, match="not a pawaPay deposit"):
            parse_pawapay_callback(body)


PRIVATE = ec.generate_private_key(ec.SECP256R1())
PRIVATE_RSA = rsa.generate_private_key(public_exponent=65537, key_size=1024)
PEM = PRIVATE.public_key().public_bytes(serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo)
KEY_ID = "HTTP_EC_P256_KEY:1"
CALLBACK_URL = "https://shop.example/pawapay/callback"
BODY = json.dumps({"depositId": ID, "status": "COMPLETED"})
COMPONENTS = ["@method", "@authority", "@path", "signature-date", "content-digest", "content-type"]


def signed(
    *, raw: bool = False, expires: int | None = None, no_expiry: bool = False, components: list[str] = COMPONENTS
) -> dict[str, str]:
    date = "2026-12-08T10:00:00.000000000Z"
    digest = f"sha-512=:{base64.b64encode(hashlib.sha512(BODY.encode()).digest()).decode()}:"
    now = int(time.time())
    exp = now + 60 if expires is None else expires
    listed = " ".join(f'"{c}"' for c in components)
    params = f'({listed});alg="ecdsa-p256-sha256";keyid="{KEY_ID}";'
    params += f"created={now}" if no_expiry else f"created={exp - 60};expires={exp}"
    values = {
        "@method": "POST",
        "@authority": "shop.example",
        "@path": "/pawapay/callback",
        "signature-date": date,
        "content-digest": digest,
        "content-type": "application/json",
    }
    base = "\n".join([*(f'"{c}": {values[c]}' for c in components), f'"@signature-params": {params}'])
    sig = PRIVATE.sign(base.encode(), ec.ECDSA(hashes.SHA256()))
    if raw:
        r, s = decode_dss_signature(sig)
        sig = r.to_bytes(32, "big") + s.to_bytes(32, "big")
    return {
        "Content-Type": "application/json",
        "Content-Digest": digest,
        "Signature-Date": date,
        "Signature-Input": f"sig-pp={params}",
        "Signature": f"sig-pp=:{base64.b64encode(sig).decode()}:",
    }


def with_keys() -> Fake:
    return Fake([reply(200, [{"id": KEY_ID, "key": PEM.decode()}])])


def test_accepts_pawapays_der_signature_and_a_raw_one_fetching_the_key_once() -> None:
    f = with_keys()
    p = pawapay(f, callback_url=CALLBACK_URL)
    assert p.verify_callback(signed(), BODY) is True
    assert p.verify_callback(signed(raw=True), BODY.encode()) is True
    assert p.verify_callback(list(signed().items()), BODY, "post") is True
    assert p.verify_callback(httpx.Headers(signed()), BODY) is True
    assert p.verify_callback([(k.lower().encode(), v.encode()) for k, v in signed().items()], BODY) is True
    assert [str(r.url) for r in f.seen] == [f"{SANDBOX}/v2/public-key/http"]


def test_returns_none_unsigned_and_false_for_a_changed_body_an_old_one_or_one_not_covering_the_digest() -> None:
    p = pawapay(with_keys(), callback_url=CALLBACK_URL)
    assert p.verify_callback({"content-type": "application/json"}, BODY) is None
    assert p.verify_callback(signed(), BODY.replace("COMPLETED", "FAILED")) is False
    assert p.verify_callback(signed(expires=int(time.time()) - 60), BODY) is False
    assert p.verify_callback(signed(no_expiry=True), BODY) is False
    assert p.verify_callback(signed(components=["@method", "@path"]), BODY) is False
    assert p.verify_callback({**signed(), "Signature": ""}, BODY) is False
    other = signed()
    m = re.search(r":(.+):$", other["Signature"])
    assert m
    sig = bytearray(base64.b64decode(m.group(1)))
    sig[-1] ^= 1
    other["Signature"] = f"sig-pp=:{base64.b64encode(bytes(sig)).decode()}:"
    assert p.verify_callback(other, BODY) is False
    assert p.verify_callback(signed(), BODY, "PUT") is False


def test_checks_the_path_and_host_of_the_callback_url_it_was_given() -> None:
    assert pawapay(with_keys(), callback_url="https://shop.example/other").verify_callback(signed(), BODY) is False
    assert (
        pawapay(with_keys(), callback_url="https://shop.example:8443/pawapay/callback").verify_callback(signed(), BODY)
        is False
    )
    assert (
        pawapay(with_keys(), callback_url="https://SHOP.example:443/pawapay/callback").verify_callback(signed(), BODY)
        is True
    )
    other = pawapay(with_keys(), callback_url="https://shop.example/other")
    assert other.verify_callback(signed(), BODY, callback_url=CALLBACK_URL) is True


def test_fetches_the_keys_at_most_once_a_minute_failed_or_not_and_once_for_callbacks_at_the_same_time() -> None:
    f = Fake([reply(503, {})])
    p = pawapay(f, callback_url=CALLBACK_URL)
    assert p.verify_callback(signed(), BODY) is False
    assert p.verify_callback(signed(), BODY) is False
    assert len(f.seen) == 1

    g = with_keys()
    q = pawapay(g, callback_url=CALLBACK_URL)
    results: list[bool | None] = []
    threads = [threading.Thread(target=lambda: results.append(q.verify_callback(signed(), BODY))) for _ in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert (results, len(g.seen)) == ([True] * 4, 1)


def test_returns_false_for_a_key_it_cannot_use() -> None:
    rsa = PRIVATE_RSA.public_key().public_bytes(
        serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo
    )
    for key in (rsa.decode(), "not a key"):
        p = pawapay(Fake([reply(200, [{"id": KEY_ID, "key": key}])]), callback_url=CALLBACK_URL)
        assert p.verify_callback(signed(), BODY) is False


def test_returns_false_for_an_unknown_key_id_and_needs_the_callback_url() -> None:
    p = pawapay(Fake([reply(200, [{"id": "OTHER", "key": PEM.decode()}])]), callback_url=CALLBACK_URL)
    assert p.verify_callback(signed(), BODY) is False
    with pytest.raises(ValueError, match="callback_url"):
        pawapay(Fake([])).verify_callback(signed(), BODY)


@pytest.mark.anyio
async def test_runs_the_same_calls_awaited() -> None:
    f = Fake(
        [
            reply(200, {"status": "ACCEPTED"}),
            found("PROCESSING"),
            reply(500, {}),
            found("COMPLETED", providerTransactionId="p1"),
            reply(200, [{"id": KEY_ID, "key": PEM.decode()}]),
            reply(200, {"status": "ACCEPTED"}),
            reply(200, [{"payoutId": ID2, "status": "ACCEPTED"}]),
            reply(200, {"status": "FOUND", "data": {"payoutId": ID, "status": "COMPLETED"}}),
            reply(200, {"status": "ACCEPTED"}),
            reply(200, {"status": "FOUND", "data": {"refundId": ID2, "status": "COMPLETED"}}),
            reply(200, {"status": "ACCEPTED"}),
            reply(200, {"balances": [{"country": "COG", "balance": "10", "currency": "XAF"}]}),
        ]
    )
    async with AsyncPawapay("sandbox", api_token="tok", callback_url=CALLBACK_URL, http_client=f.async_client()) as p:
        id = await p.deposit(1500, "051234567", deposit_id=ID)
        assert id == ID
        assert f.body(0)["payer"]["accountDetails"]["provider"] == "AIRTEL_COG"
        assert (await p.get_deposit(ID)).status == "PROCESSING"
        d = await p.wait_for_deposit(ID, interval=0.001, timeout=5)
        assert (d.status, d.provider_transaction_id) == ("COMPLETED", "p1")

        results: list[bool | None] = []

        async def check() -> None:
            results.append(await p.verify_callback(signed(), BODY))

        async with anyio.create_task_group() as tg:
            for _ in range(3):
                tg.start_soon(check)
        assert results == [True] * 3

        assert await p.payout(100, "061234567", payout_id=ID) == ID
        assert [r.status for r in await p.payouts([PawapayPayoutInput(100, "061234567", payout_id=ID2)])] == [
            "ACCEPTED"
        ]
        assert (await p.wait_for_payout(ID, interval=0.001)).status == "COMPLETED"
        assert await p.refund(ID, 100, refund_id=ID2) == ID2
        assert (await p.get_refund(ID2)).status == "COMPLETED"
        await p.fail_enqueued_refund(ID2)
        assert [b.balance for b in await p.wallet_balances()] == ["10"]
    assert len(f.seen) == 12
