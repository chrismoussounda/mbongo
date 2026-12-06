from __future__ import annotations

import base64
import binascii
import calendar
import hashlib
import hmac
import json
import math
import re
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass, field, replace
from decimal import Decimal, InvalidOperation
from typing import Any, Literal

import httpx

from ._core import MODES, Answer, Mode, Request, Step, call, get, sleep, text_of
from ._mtn import enc
from .errors import AirtelDuplicateError, AirtelError, AirtelNoAnswerError

AIRTEL_SANDBOX_URL = "https://openapiuat.airtel.cg"
AIRTEL_LIVE_URL = "https://openapi.airtel.cg"

Amount = int | float | str | Decimal

FINAL = ("TS", "TF", "TE")

SUCCESS_CODES = frozenset(
    ["DP00800001001", "DP00800001006", "DP00900001001", "DP00900001006", "DP01000001001", "DP01000001006"]
)


@dataclass(frozen=True)
class AirtelStatus:
    """A payment's status. ``status`` is TIP in progress, TS paid, TF failed, TE expired, TA ambiguous (ask again
    later), or another value Airtel sends."""

    id: str
    """Your transaction id."""
    status: str
    airtel_money_id: str | None = None
    """Airtel's id, only once paid (TS). Needed to refund."""
    message: str | None = None
    code: str | None = None
    """Airtel's response code, such as DP00800001001."""


@dataclass(frozen=True)
class AirtelBalance:
    balance: str
    """As Airtel writes it: "37,600.00"."""
    amount: Decimal
    currency: str
    account_status: str | None = None


@dataclass(frozen=True)
class AirtelUser:
    msisdn: str
    first_name: str | None = None
    last_name: str | None = None
    grade: str | None = None
    """Such as SUBS."""
    is_barred: bool | None = None
    is_pin_set: bool | None = None
    registration_status: str | None = None


@dataclass(frozen=True)
class AirtelCallback:
    id: str
    status: Literal["TS", "TF"]
    airtel_money_id: str | None = None
    message: str | None = None


@dataclass(frozen=True)
class Config:
    mode: Mode
    base_url: str
    client_id: str
    client_secret: str = field(repr=False)
    pin: str | None = field(repr=False)
    public_key: str | None
    country: str
    currency: str


def config(
    mode: Mode,
    base_url: str | None,
    client_id: str,
    client_secret: str,
    pin: str | None,
    public_key: str | None,
    country: str,
    currency: str,
) -> Config:
    if mode not in MODES:
        raise ValueError(f"unknown mode {mode!r}")
    if mode == "mock" and not base_url:
        raise ValueError("mock mode needs base_url: your Mbongo URL")
    url = (base_url or (AIRTEL_SANDBOX_URL if mode == "sandbox" else AIRTEL_LIVE_URL)).rstrip("/")
    return Config(mode, url, client_id, client_secret, pin, public_key, country, currency)


def airtel_number(phone: str) -> str:
    """Takes off spaces, signs and the 242 or 00242 country code: Airtel Congo wants the national number. Raises
    ``ValueError`` when there are no digits."""
    digits = re.sub(r"\D", "", phone)
    if not digits:
        raise ValueError(f"phone has no digits: {phone!r}")
    if len(digits) == 14 and digits.startswith("00242"):
        return digits[5:]
    return digits[3:] if len(digits) == 12 and digits.startswith("242") else digits


def amount_of(v: Amount) -> int | float:
    """The amount as a JSON number, as JavaScript writes it: whole amounts without a decimal point."""
    if isinstance(v, int) and not isinstance(v, bool):
        return v
    try:
        d = Decimal(v.strip()) if isinstance(v, str) else Decimal(v)
    except (InvalidOperation, TypeError, ValueError):
        d = Decimal("NaN")
    if isinstance(v, bool) or not d.is_finite():
        raise ValueError(f"amount is not a number: {v!r}")
    return int(d) if d == d.to_integral_value() else float(d)


def _data(a: Answer) -> dict[str, Any]:
    d = get(a.body, "data")
    return d if isinstance(d, dict) else {}


def _string(v: Any) -> str:
    if v is None:
        return ""
    if isinstance(v, bool):
        return "true" if v else "false"
    return str(v)


def _succeeded(a: Answer) -> bool:
    if a.status != 200:
        return False
    st = get(a.body, "status")
    return get(st, "success") is True or _string(get(st, "response_code")) in SUCCESS_CODES


def _paid_status(raw: str, code: str | None) -> str:
    # Refunds and the cash pages answer SUCCESS, and disbursements may: with a ...001 code it means paid, as TS
    # does elsewhere.
    return "TS" if raw == "SUCCESS" and code is not None and code.endswith("001") else raw


def _id_of(v: Any) -> str | None:
    # Airtel's docs show ids as strings, but a JSON number must not read as a missing id.
    return str(v) if isinstance(v, int) and not isinstance(v, bool) else text_of(v)


def _first(*values: Any) -> Any:
    return next((v for v in values if v is not None), None)


def to_status(id: str, a: Answer) -> AirtelStatus:
    tx = get(_data(a), "transaction")
    st = get(a.body, "status")
    return AirtelStatus(
        id=_id_of(get(tx, "id")) or id,
        status=_string(_first(get(tx, "status"), get(tx, "status_code"))),
        airtel_money_id=_id_of(get(tx, "airtel_money_id")),
        message=text_of(get(tx, "message")) or text_of(get(st, "message")),
        code=text_of(get(st, "response_code")),
    )


def _cash_status(id: str, a: Answer) -> AirtelStatus:
    # Cash-out answers data.{id, status}, cash-in data.{status, message, transaction}: SUCCESS once paid.
    d = _data(a)
    tx = get(d, "transaction")
    st = get(a.body, "status")
    code = text_of(get(st, "response_code"))
    return AirtelStatus(
        id=_id_of(get(tx, "id")) or _id_of(get(d, "id")) or id,
        status=_paid_status(_string(_first(get(d, "status"), get(tx, "status"))), code),
        airtel_money_id=_id_of(get(tx, "airtel_money_id")),
        message=text_of(get(d, "message")) or text_of(get(st, "message")),
        code=code,
    )


def _cash_body(id: str, amount: Amount, phone: str, reference: str, pin: str | None = None) -> dict[str, Any]:
    # The cash pages write the amount as a string, unlike collections and disbursements; without the exponent
    # str() gives small floats ("1e-05").
    body: dict[str, Any] = {"subscriber": {"msisdn": airtel_number(phone)}, "reference": reference}
    if pin is not None:
        body["pin"] = pin
    body["transaction"] = {"amount": format(Decimal(repr(amount_of(amount))), "f"), "id": id}
    return body


def valid_upto(s: str | None) -> float:
    """ "dd-MM-yyyy HH:mm:ss" as the docs write valid_upto, without a zone: read as Congo time (UTC+1), the earlier
    of the two readings if it is in fact UTC. Now when it can't be read."""
    m = re.fullmatch(r"(\d{2})-(\d{2})-(\d{4}) (\d{2}):(\d{2}):(\d{2})", s or "")
    if not m:
        return time.time()
    d, mo, y, h, mi, se = (int(g) for g in m.groups())
    try:
        return calendar.timegm((y, mo, d, h, mi, se, 0, 0, 0)) - 3600.0
    except (OverflowError, ValueError):
        return time.time()


def _pin_encrypter() -> Callable[[str, str], str]:
    try:
        from cryptography.hazmat.primitives.asymmetric.padding import PKCS1v15
        from cryptography.hazmat.primitives.asymmetric.rsa import RSAPublicKey
        from cryptography.hazmat.primitives.serialization import load_der_public_key
    except ImportError as e:
        raise ImportError("encrypting the PIN needs the cryptography package: pip install 'mbongo[airtel]'") from e

    def encrypt(key: str, pin: str) -> str:
        public = load_der_public_key(base64.b64decode(key))
        if not isinstance(public, RSAPublicKey):
            raise ValueError("Airtel's public key is not an RSA key")
        return base64.b64encode(public.encrypt(pin.encode(), PKCS1v15())).decode()

    return encrypt


class AirtelCore:
    """The token, the key and every call, shared by the sync and async clients through the generator drivers."""

    def __init__(self, cfg: Config) -> None:
        self.cfg = cfg
        self._token: tuple[str, float] | None = None
        self._key: tuple[str, float] | None = None

    def _raw(self, method: str, path: str, headers: dict[str, str], body: Any = None) -> Step[Answer]:
        return call(Request(method, self.cfg.base_url + path, headers, body))

    def _fresh_token(self) -> Step[str]:
        if self._token and time.monotonic() < self._token[1]:
            return self._token[0]
        a = yield from self._raw(
            "POST",
            "/auth/oauth2/token",
            {},
            {
                "client_id": self.cfg.client_id,
                "client_secret": self.cfg.client_secret,
                "grant_type": "client_credentials",
            },
        )
        value = get(a.body, "access_token")
        if a.status != 200 or not isinstance(value, str):
            raise AirtelError(a, "token", never_sent=True)
        # expires_in comes as a string, "180" in the docs: renew a third of the life early, at most a minute.
        try:
            life = float(get(a.body, "expires_in"))
        except (TypeError, ValueError):
            life = 180.0
        if not (math.isfinite(life) and life > 0):
            life = 180.0
        self._token = (value, time.monotonic() + life - min(60.0, life / 3))
        return value

    def call(
        self, method: str, path: str, body: Any = None, id: str | None = None, advice: str | None = None
    ) -> Step[Answer]:
        """Calls with a token, and asks a new one once if Airtel says the token is no longer good. With ``id``, a
        call that got no answer raises ``AirtelNoAnswerError``; a token call never does: nothing was sent."""
        attempt = 0
        while True:
            token = yield from self._fresh_token()
            headers = {
                "Authorization": f"Bearer {token}",
                "X-Country": self.cfg.country,
                "X-Currency": self.cfg.currency,
            }
            try:
                a = yield from self._raw(method, path, headers, body)
            except httpx.RequestError as e:
                if id is None:
                    raise
                raise AirtelNoAnswerError(id, advice) from e
            if a.status != 401 or attempt > 0:
                return a
            self._token = None
            attempt += 1

    def _create(self, what: str, path: str, id: str, body: Any, advice: str | None = None) -> Step[Answer]:
        a = yield from self.call("POST", path, body, id, advice)
        if _succeeded(a):
            return a
        if AirtelDuplicateError.matches(a):
            raise AirtelDuplicateError(a, what)
        raise AirtelError(a, what)

    def status(self, path: str, id: str, what: str) -> Step[AirtelStatus]:
        a = yield from self.call("GET", f"{path}/{enc(id)}")
        s = to_status(id, a)
        # The docs' enquiry examples say success false beside a valid status: the status decides.
        if a.status != 200 or s.status == "":
            raise AirtelError(a, what)
        return s

    def payment(self, id: str) -> Step[AirtelStatus]:
        return self.status("/standard/v1/payments", id, "payment status")

    def disbursement(self, id: str) -> Step[AirtelStatus]:
        return self.status("/standard/v1/disbursements", id, "disbursement status")

    def wait_for(self, ask: Callable[[], Step[AirtelStatus]], timeout: float, interval: float) -> Step[AirtelStatus]:
        deadline = time.monotonic() + timeout
        last: AirtelStatus | None = None
        failure: Exception | None = None
        while True:
            try:
                last = yield from ask()
                if last.status in FINAL:
                    return last
            except (httpx.RequestError, AirtelError) as e:
                # A lost or 5xx answer says nothing about the payment: ask again rather than call it failed.
                if isinstance(e, AirtelError) and not (e.outcome_unknown or e.status >= 500 or e.status in (408, 429)):
                    raise
                failure = e
            if time.monotonic() + interval > deadline:
                if last is not None:
                    return last
                assert failure is not None
                raise failure
            yield from sleep(interval)

    def collect(self, amount: Amount, phone: str, reference: str, id: str | None) -> Step[str]:
        tx_id = id or str(uuid.uuid4())
        c, cur = self.cfg.country, self.cfg.currency
        yield from self._create(
            "collection",
            "/merchant/v1/payments/",
            tx_id,
            {
                "reference": reference,
                "subscriber": {"country": c, "currency": cur, "msisdn": airtel_number(phone)},
                "transaction": {"amount": amount_of(amount), "country": c, "currency": cur, "id": tx_id},
            },
        )
        return tx_id

    def refund(self, airtel_money_id: str) -> Step[AirtelStatus]:
        a = yield from self._create(
            "refund",
            "/standard/v1/payments/refund",
            airtel_money_id,
            {"transaction": {"airtel_money_id": airtel_money_id}},
            "there is no refund status call: check your balance before sending it again",
        )
        s = to_status(airtel_money_id, a)
        return replace(s, id=s.airtel_money_id or airtel_money_id, status=_paid_status(s.status, s.code))

    def disburse(self, amount: Amount, phone: str, reference: str, id: str | None) -> Step[AirtelStatus]:
        tx_id = id or str(uuid.uuid4())
        n, msisdn = amount_of(amount), airtel_number(phone)

        def send(pin: str) -> Step[Answer]:
            return self._create(
                "disbursement",
                "/standard/v1/disbursements/",
                tx_id,
                {
                    "payee": {"msisdn": msisdn},
                    "reference": reference,
                    "pin": pin,
                    "transaction": {"amount": n, "id": tx_id},
                },
            )

        a = yield from self._with_pin(send)
        s = to_status(tx_id, a)
        return replace(s, status=_paid_status(s.status, s.code))

    def cash_in(self, amount: Amount, phone: str, reference: str, id: str | None) -> Step[AirtelStatus]:
        tx_id = id or str(uuid.uuid4())
        amount_of(amount)

        def send(pin: str) -> Step[Answer]:
            return self._create(
                "cash-in", "/standard/v1/cashin/", tx_id, _cash_body(tx_id, amount, phone, reference, pin)
            )

        a = yield from self._with_pin(send)
        return _cash_status(tx_id, a)

    def cash_out(self, amount: Amount, phone: str, reference: str, id: str | None) -> Step[AirtelStatus]:
        tx_id = id or str(uuid.uuid4())
        a = yield from self._create(
            "cash-out", "/standard/v1/cashout/", tx_id, _cash_body(tx_id, amount, phone, reference)
        )
        return _cash_status(tx_id, a)

    def user(self, phone: str) -> Step[AirtelUser]:
        msisdn = airtel_number(phone)
        a = yield from self.call("GET", f"/standard/v1/users/{enc(msisdn)}")
        d = _data(a)
        # As for the status enquiries, the docs' examples may say success false beside valid data: the data decides.
        found = get(get(a.body, "status"), "success") is True or text_of(get(d, "msisdn")) is not None
        if a.status != 200 or not found:
            raise AirtelError(a, "user", never_sent=True)

        def flag(v: Any) -> bool | None:
            return v if isinstance(v, bool) else None

        return AirtelUser(
            msisdn=text_of(get(d, "msisdn")) or msisdn,
            first_name=text_of(get(d, "first_name")),
            last_name=text_of(get(d, "last_name")),
            grade=text_of(get(d, "grade")),
            is_barred=flag(get(d, "is_barred")),
            is_pin_set=flag(get(d, "is_pin_set")),
            registration_status=text_of(get(get(d, "registration"), "status")),
        )

    def balance(self) -> Step[AirtelBalance]:
        a = yield from self.call("GET", "/standard/v1/users/balance")
        d = _data(a)
        balance = text_of(get(d, "balance"))
        try:
            amount = Decimal(balance.replace(",", "")) if balance is not None else None
        except InvalidOperation:
            amount = None
        # As for the enquiries, the data decides, not the success flag.
        if a.status != 200 or balance is None or amount is None or not amount.is_finite():
            raise AirtelError(a, "balance", never_sent=True)
        return AirtelBalance(
            balance=balance,
            amount=amount,
            currency=text_of(get(d, "currency")) or self.cfg.currency,
            account_status=text_of(get(d, "account_status")),
        )

    def _public_key(self) -> Step[str]:
        if self.cfg.public_key:
            return self.cfg.public_key
        if self._key and time.time() < self._key[1]:
            return self._key[0]
        a = yield from self.call("GET", "/v1/rsa/encryption-keys")
        d = _data(a)
        value = text_of(get(d, "key"))
        # As for the enquiries, the data decides, not the success flag.
        if a.status != 200 or value is None:
            raise AirtelError(a, "encryption key", never_sent=True)
        self._key = (value, min(valid_upto(text_of(get(d, "valid_upto"))), time.time() + 24 * 3600.0))
        return value

    def _encrypted_pin(self) -> Step[str]:
        if not self.cfg.pin:
            raise ValueError("this call needs the app's pin")
        encrypt = _pin_encrypter()
        key = yield from self._public_key()
        return encrypt(key, self.cfg.pin)

    def _with_pin(self, send: Callable[[str], Step[Answer]]) -> Step[Answer]:
        """Sends with the encrypted PIN. If Airtel says the PIN was encrypted with another key (ROUTER116) and the
        key came from Airtel, it may have changed early: fetch it again and send once more. The PIN is checked
        before the payment is made, so the same id is safe to send again."""
        pin = yield from self._encrypted_pin()
        try:
            return (yield from send(pin))
        except AirtelError as e:
            if self.cfg.public_key or e.code != "ROUTER116":
                raise
        self._key = None
        pin = yield from self._encrypted_pin()
        return (yield from send(pin))


def raw_transaction(text: str) -> str | None:
    """The ``transaction`` value of a JSON object as it was written, so the hash covers the bytes Airtel sent.
    Raises on a second ``transaction`` key: json.loads keeps the last, so a hash on the first would vouch for data
    it never covered."""
    depth = 0
    found: str | None = None
    i = 0
    while i < len(text):
        c = text[i]
        if c == '"':
            end = _string_end(text, i)
            j = _skip_space(text, end + 1)
            # Keys are compared decoded, as json.loads reads them: "\u0074ransaction" is a transaction key too.
            if depth == 1 and text[j : j + 1] == ":" and _key_name(text[i : end + 1]) == "transaction":
                if found is not None:
                    raise ValueError("the callback has two transaction fields")
                j = _skip_space(text, j + 1)
                v_end = _value_end(text, j)
                found = text[j : v_end + 1]
                i = v_end + 1
                continue
            i = end
        elif c in "{[":
            depth += 1
        elif c in "}]":
            depth -= 1
        i += 1
    return found


def _skip_space(text: str, i: int) -> int:
    while i < len(text) and text[i].isspace():
        i += 1
    return i


def _key_name(quoted: str) -> str | None:
    try:
        name = json.loads(quoted)
    except ValueError:
        return None
    return name if isinstance(name, str) else None


def _string_end(text: str, start: int) -> int:
    i = start + 1
    while i < len(text) and text[i] != '"':
        i += 2 if text[i] == "\\" else 1
    return i


def _value_end(text: str, start: int) -> int:
    if text[start : start + 1] == '"':
        return _string_end(text, start)
    if text[start : start + 1] not in ("{", "["):
        i = start
        while i + 1 < len(text) and not (text[i + 1] in ",}]" or text[i + 1].isspace()):
            i += 1
        return i
    depth = 0
    i = start
    while i < len(text):
        c = text[i]
        if c == '"':
            i = _string_end(text, i)
        elif c in "{[":
            depth += 1
        elif c in "}]":
            depth -= 1
            if depth == 0:
                return i
        i += 1
    return len(text) - 1


def _js_number(v: float) -> str:
    if not math.isfinite(v):
        return "null"
    r = repr(v)
    if v.is_integer() and abs(v) < 1e21:
        # The shortest digits, then zeros: 2**60 is 1152921504606847000 in JavaScript.
        return str(int(Decimal(r)))
    if "e" not in r:
        return r
    mantissa, exp = r.split("e")
    # JavaScript writes plain digits from 1e-6 up, where Python already writes 1e-05.
    e = int(exp)
    return format(Decimal(r), "f") if -6 <= e < 21 else f"{mantissa}e{'+' if e > 0 else ''}{e}"


def _js_json(v: Any) -> str:
    """As JSON.stringify writes it: compact, numbers as JavaScript writes them."""
    if isinstance(v, float):
        return _js_number(v)
    if isinstance(v, dict):
        return "{" + ",".join(f"{_js_json(str(k))}:{_js_json(x)}" for k, x in v.items()) + "}"
    if isinstance(v, list):
        return "[" + ",".join(_js_json(x) for x in v) + "]"
    return json.dumps(v, ensure_ascii=False)


def _hashes(key: str, tx: Any, sent: str | None) -> list[bytes]:
    # As JSON.stringify writes it, as Node and Go senders do.
    plain = _js_json(tx)
    # Go-built senders escape <, > and & in JSON; hash both spellings when the bytes sent are not at hand.
    escaped = re.sub(r"[<>&]", lambda m: f"\\u{ord(m.group()):04x}", plain)
    tries = [plain, escaped] if sent is None else [sent, plain, escaped]
    return [hmac.new(key.encode(), s.encode(), hashlib.sha256).digest() for s in dict.fromkeys(tries)]


def parse_airtel_callback(body: str | bytes | dict[str, Any], callback_key: str | None = None) -> AirtelCallback:
    """Reads an Airtel callback. With ``callback_key`` (set in the app's settings), the body's ``hash`` must match:
    HMAC-SHA256 of the transaction object, in Base64 (the docs don't say which bytes; this follows Mbongo). Give
    the body as the text or bytes received, so the hash is checked on the bytes Airtel sent. A body with a ``hash``
    needs the key: an empty or missing key raises rather than skip the check. Without a key and a hash, anyone can
    send a callback: confirm with ``get_payment`` before you deliver anything. Raises ``ValueError``."""
    text = body.decode() if isinstance(body, bytes) else body if isinstance(body, str) else None
    data: Any = json.loads(text) if text is not None else body
    tx = get(data, "transaction")
    status = get(tx, "status_code")
    id = _id_of(get(tx, "id"))
    if status not in ("TS", "TF") or id is None:
        raise ValueError("not an Airtel callback")
    if callback_key == "":
        raise ValueError("the callback key is empty")
    if callback_key is None and get(data, "hash") is not None:
        raise ValueError("the callback has a hash: give the callback key to check it")
    if callback_key is not None:
        try:
            got = base64.b64decode(_string(get(data, "hash")))
        except (binascii.Error, ValueError):
            got = b""
        sent = raw_transaction(text) if text is not None else None
        if not any(hmac.compare_digest(h, got) for h in _hashes(callback_key, tx, sent)):
            raise ValueError("Airtel callback hash does not match")
    return AirtelCallback(id, status, _id_of(get(tx, "airtel_money_id")), text_of(get(tx, "message")))
