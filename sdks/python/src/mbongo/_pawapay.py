from __future__ import annotations

import base64
import binascii
import hashlib
import hmac
import json
import math
import re
import time
import uuid
from collections.abc import Callable, Iterable, Mapping, Sequence
from dataclasses import dataclass, field
from decimal import Decimal
from typing import Any, Generic, Protocol, TypeVar, cast
from urllib.parse import urlencode, urlsplit

import httpx

from ._airtel import Amount, _js_number
from ._core import MODES, Answer, Mode, Request, Step, call, get, sleep, text_of
from ._mtn import enc
from .errors import PawapayDuplicateError, PawapayError, PawapayNoAnswerError

PAWAPAY_SANDBOX_URL = "https://api.sandbox.pawapay.io"
PAWAPAY_LIVE_URL = "https://api.pawapay.io"

FINAL = ("COMPLETED", "FAILED")
KEYS_TTL = 3600.0
KEYS_REFETCH = 60.0
SKEW = 5.0

Headers = Mapping[str, Any] | Iterable[tuple[str | bytes, str | bytes]]
"""A mapping of header names to values (a list of values for a repeated header), or (name, value) pairs, as str
or bytes."""

# pawaPay's amount shape: no sign, no exponent, no leading zero, at most 4 decimals.
_AMOUNT = re.compile(r"(0|[1-9][0-9]{0,17})(\.[0-9]{1,4})?")


@dataclass(frozen=True)
class PawapayFailureReason:
    code: str
    """pawaPay's failureCode, such as PAYMENT_NOT_APPROVED, INSUFFICIENT_BALANCE, PAYER_NOT_FOUND."""
    message: str | None = None


@dataclass(frozen=True)
class PawapayDeposit:
    """A deposit as pawaPay has it. ``status`` is ACCEPTED, PROCESSING or IN_RECONCILIATION (not final: ask again
    later), COMPLETED or FAILED (final), or NOT_FOUND: pawaPay never got it, so send it again with the same
    deposit_id. ``raw`` is pawaPay's object as it came."""

    deposit_id: str
    status: str
    amount: str | None = None
    currency: str | None = None
    country: str | None = None
    phone_number: str | None = None
    provider: str | None = None
    customer_message: str | None = None
    client_reference_id: str | None = None
    provider_transaction_id: str | None = None
    """The operator's own id, once there is one."""
    created: str | None = None
    failure_reason: PawapayFailureReason | None = None
    """Only when FAILED."""
    metadata: dict[str, Any] | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)


@dataclass(frozen=True)
class PawapayPayout:
    """A payout as pawaPay has it. ``status`` is ACCEPTED, ENQUEUED (the operator is closed for now;
    ``fail_enqueued_payout`` can end it), PROCESSING or IN_RECONCILIATION (not final: ask again later), COMPLETED or
    FAILED (final), or NOT_FOUND: pawaPay never got it, so send it again with the same payout_id. ``phone_number`` and
    ``provider`` are the recipient's. ``raw`` is pawaPay's object as it came."""

    payout_id: str
    status: str
    amount: str | None = None
    currency: str | None = None
    country: str | None = None
    phone_number: str | None = None
    provider: str | None = None
    customer_message: str | None = None
    client_reference_id: str | None = None
    provider_transaction_id: str | None = None
    created: str | None = None
    failure_reason: PawapayFailureReason | None = None
    """Only when FAILED: RECIPIENT_NOT_FOUND, PAWAPAY_WALLET_OUT_OF_FUNDS, MANUALLY_CANCELLED..."""
    metadata: dict[str, Any] | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)


@dataclass(frozen=True)
class PawapayRefund:
    """A refund as pawaPay has it, with the statuses of a payout. It is paid to the deposit's payer, whose
    ``phone_number`` and ``provider`` these are."""

    refund_id: str
    status: str
    amount: str | None = None
    currency: str | None = None
    country: str | None = None
    phone_number: str | None = None
    provider: str | None = None
    customer_message: str | None = None
    client_reference_id: str | None = None
    provider_transaction_id: str | None = None
    created: str | None = None
    failure_reason: PawapayFailureReason | None = None
    metadata: dict[str, Any] | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)


@dataclass(frozen=True)
class PawapayPayoutInput:
    """One payout of a bulk ``payouts`` call; the same fields as ``payout``."""

    amount: Amount
    phone: str
    provider: str | None = None
    currency: str | None = None
    payout_id: str | None = None
    client_reference_id: str | None = None
    customer_message: str | None = None
    metadata: list[dict[str, str | bool]] | None = None


@dataclass(frozen=True)
class PawapayBulkResult:
    """pawaPay's answer to one payout of a bulk call: ``status`` is ACCEPTED, REJECTED (with ``failure_reason``),
    DUPLICATE_IGNORED, or empty when pawaPay gave none, as for an UNKNOWN_ERROR."""

    payout_id: str
    status: str
    created: str | None = None
    failure_reason: PawapayFailureReason | None = None
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)

    @property
    def outcome_unknown(self) -> bool:
        """True when this payout may exist: pawaPay gave no status or failed with UNKNOWN_ERROR. Ask its status, or
        send it again with the same ``payout_id``; never a new one."""
        return not self.status or (self.failure_reason is not None and self.failure_reason.code == "UNKNOWN_ERROR")


@dataclass(frozen=True)
class PawapayWalletBalance:
    country: str
    balance: str
    currency: str
    provider: str | None = None
    """None for a country-wide wallet."""


@dataclass(frozen=True)
class PawapayPrediction:
    country: str
    provider: str
    phone_number: str
    """The number cleaned as pawaPay wants it."""


@dataclass(frozen=True)
class Config:
    mode: Mode
    base_url: str
    api_token: str = field(repr=False)
    currency: str
    callback_url: str | None


def config(mode: Mode, base_url: str | None, api_token: str, currency: str, callback_url: str | None) -> Config:
    if mode not in MODES:
        raise ValueError(f"unknown mode {mode!r}")
    if mode == "mock" and not base_url:
        raise ValueError("mock mode needs base_url: your Mbongo URL")
    if not api_token:
        raise ValueError("api_token is required")
    url = (base_url or (PAWAPAY_SANDBOX_URL if mode == "sandbox" else PAWAPAY_LIVE_URL)).rstrip("/")
    return Config(mode, url, api_token, currency, callback_url)


def pawapay_number(phone: str) -> str:
    """The number as pawaPay wants it: digits only, with the country code. A 9-digit Congo number gets 242. Raises
    ``ValueError`` when there are no digits."""
    digits = _digits(phone)
    return f"242{digits}" if len(digits) == 9 and digits.startswith("0") else digits


def _digits(phone: str) -> str:
    digits = re.sub(r"\D", "", phone)
    if not digits:
        raise ValueError(f"phone has no digits: {phone!r}")
    return digits[2:] if digits.startswith("00") else digits


def congo_provider(phone: str) -> str | None:
    """MTN_MOMO_COG for 06, AIRTEL_COG for 04 and 05; None for any other number."""
    n = pawapay_number(phone)
    if len(n) != 12 or not n.startswith("242"):
        return None
    prefix = n[3:5]
    if prefix == "06":
        return "MTN_MOMO_COG"
    return "AIRTEL_COG" if prefix in ("04", "05") else None


def amount_of(v: Amount) -> str:
    if isinstance(v, bool):
        s = ""
    elif isinstance(v, int):
        s = str(v)
    elif isinstance(v, float):
        s = _js_number(v)
    elif isinstance(v, Decimal):
        s = format(v.normalize(), "f") if v.is_finite() else ""
    else:
        s = v.strip()
    if _AMOUNT.fullmatch(s) is None or Decimal(s) <= 0:
        raise ValueError(f"amount is not a plain positive amount: {v!r}")
    # pawaPay writes amounts as "1500.00" but refuses any decimal for an operator that has none (XAF): an amount
    # read from a deposit can be sent back as it is.
    return re.sub(r"\.?0+$", "", s) if "." in s else s


def _reason(raw: Any) -> PawapayFailureReason | None:
    reason = get(raw, "failureReason")
    code = text_of(get(reason, "failureCode"))
    return PawapayFailureReason(code, text_of(get(reason, "failureMessage"))) if code else None


def _fields(raw: dict[str, Any], party: str) -> dict[str, Any]:
    details = get(get(raw, party), "accountDetails")
    metadata = get(raw, "metadata")
    return {
        "amount": text_of(get(raw, "amount")),
        "currency": text_of(get(raw, "currency")),
        "country": text_of(get(raw, "country")),
        "phone_number": text_of(get(details, "phoneNumber")),
        "provider": text_of(get(details, "provider")),
        "customer_message": text_of(get(raw, "customerMessage")),
        "client_reference_id": text_of(get(raw, "clientReferenceId")),
        "provider_transaction_id": text_of(get(raw, "providerTransactionId")),
        "created": text_of(get(raw, "created")),
        "failure_reason": _reason(raw),
        "metadata": metadata if isinstance(metadata, dict) else None,
        "raw": raw,
    }


def deposit_of(raw: dict[str, Any], deposit_id: str, status: str) -> PawapayDeposit:
    return PawapayDeposit(deposit_id, status, **_fields(raw, "payer"))


def payout_of(raw: dict[str, Any], payout_id: str, status: str) -> PawapayPayout:
    return PawapayPayout(payout_id, status, **_fields(raw, "recipient"))


def refund_of(raw: dict[str, Any], refund_id: str, status: str) -> PawapayRefund:
    return PawapayRefund(refund_id, status, **_fields(raw, "recipient"))


class _HasStatus(Protocol):
    @property
    def status(self) -> str: ...


S = TypeVar("S", bound=_HasStatus)


@dataclass(frozen=True)
class Kind(Generic[S]):
    path: str
    id_key: str
    label: str
    of: Callable[[dict[str, Any], str, str], S]


DEPOSIT = Kind("deposits", "depositId", "deposit", deposit_of)
PAYOUT = Kind("payouts", "payoutId", "payout", payout_of)
REFUND = Kind("refunds", "refundId", "refund", refund_of)


def _parse_callback(body: str | bytes | dict[str, Any], kind: Kind[S]) -> S:
    data: Any = json.loads(body) if isinstance(body, (str, bytes)) else body
    id, status = text_of(get(data, kind.id_key)), text_of(get(data, "status"))
    # A refund's callback may name its deposit too: only its own id makes it one of this kind.
    other = any(k is not kind and text_of(get(data, k.id_key)) for k in (PAYOUT, REFUND))
    if id is None or status is None or other:
        raise ValueError(f"not a pawaPay {kind.label} callback: no {kind.id_key} or status")
    return kind.of(data, id, status)


def parse_pawapay_callback(body: str | bytes | dict[str, Any]) -> PawapayDeposit:
    """Reads a pawaPay deposit callback body. Check its signature first with ``verify_callback`` when signed
    callbacks are on; either way, confirm with ``get_deposit`` before you deliver anything. Raises ``ValueError``."""
    return _parse_callback(body, DEPOSIT)


def parse_pawapay_payout_callback(body: str | bytes | dict[str, Any]) -> PawapayPayout:
    """As ``parse_pawapay_callback``, for a payout: check the signature first, then confirm with ``get_payout``."""
    return _parse_callback(body, PAYOUT)


def parse_pawapay_refund_callback(body: str | bytes | dict[str, Any]) -> PawapayRefund:
    """As ``parse_pawapay_callback``, for a refund: check the signature first, then confirm with ``get_refund``."""
    return _parse_callback(body, REFUND)


@dataclass(frozen=True)
class Signed:
    """A callback whose digest matched, ready for the signature check once its key is known."""

    key_id: str
    base: bytes
    signature: bytes


def _header_reader(headers: Headers) -> dict[str, str]:
    # Not only Mapping: Flask's and Django's header objects have items() without being one.
    pairs: Iterable[tuple[Any, Any]] = cast(Any, headers).items() if hasattr(headers, "items") else headers
    lower: dict[str, str] = {}
    for k, v in pairs:
        if v is None:
            continue
        value = ", ".join(_text(x) for x in v) if isinstance(v, (list, tuple)) else _text(v)
        name = _text(k).lower()
        lower[name] = f"{lower[name]}, {value}" if name in lower else value
    return lower


def _text(v: Any) -> str:
    # ASGI scope["headers"] and Starlette's headers.raw hold bytes.
    return v.decode("latin-1") if isinstance(v, bytes) else str(v)


def _byte_sequence(v: str) -> bytes | None:
    """The bytes of a structured-field byte sequence ``:base64:``, after an optional ``key=``."""
    m = re.fullmatch(r"(?:[^=:]+=)?:([A-Za-z0-9+/=]+):", v.strip())
    if m is None:
        return None
    try:
        return base64.b64decode(m.group(1))
    except (binascii.Error, ValueError):
        return None


def _authority(url: str) -> tuple[str, str, str]:
    u = urlsplit(url)
    default = {"http": 80, "https": 443}.get(u.scheme)
    host = (u.hostname or "").lower()
    if ":" in host:
        host = f"[{host}]"
    port = u.port
    authority = host if port is None or port == default else f"{host}:{port}"
    return authority, u.path or "/", f"?{u.query}" if u.query else "?"


def signed_callback(
    headers: Headers, raw_body: str | bytes, method: str, callback_url: str | None
) -> Signed | bool | None:
    """The first half of verify_callback, with no I/O: None when not signed, False when it can't be right."""
    h = _header_reader(headers)
    signature, sig_input = h.get("signature"), h.get("signature-input")
    if signature is None and sig_input is None:
        return None
    if not signature or not sig_input:
        return False
    if not callback_url:
        raise ValueError("verify_callback needs callback_url: the URL set in pawaPay's dashboard")

    body = raw_body.encode() if isinstance(raw_body, str) else raw_body
    digest_header = h.get("content-digest")
    digest = (
        _byte_sequence(digest_header.strip())
        if digest_header and re.match(r"\s*sha-512=", digest_header, re.IGNORECASE)
        else None
    )
    if digest is None or not hmac.compare_digest(digest, hashlib.sha512(body).digest()):
        return False

    eq = sig_input.find("=")
    if eq < 1:
        return False
    label, params = sig_input[:eq].strip(), sig_input[eq + 1 :].strip()
    listed = re.fullmatch(r"\(([^)]*)\)(.*)", params)
    if listed is None:
        return False
    components = re.findall(r'"([^"]+)"', listed.group(1))
    if "content-digest" not in components:
        return False
    attrs: dict[str, str] = {}
    for part in listed.group(2).split(";"):
        at = part.find("=")
        if at > 0:
            attrs[part[:at].strip()] = re.sub(r'^"|"$', "", part[at + 1 :].strip())
    if attrs.get("alg") != "ecdsa-p256-sha256":
        return False
    try:
        expires = float(attrs.get("expires", ""))
    except ValueError:
        return False
    # pawaPay always sets expires (created + 60 s); without it an old callback could be sent again forever.
    if not math.isfinite(expires) or time.time() > expires + SKEW:
        return False
    key_id = attrs.get("keyid")
    if not key_id:
        return False

    sig = next((s for s in (p.strip() for p in signature.split(",")) if s.startswith(f"{label}=")), None)
    sig_bytes = _byte_sequence(sig[len(label) + 1 :]) if sig else None
    if not sig_bytes:
        return False

    authority, path, query = _authority(callback_url)
    lines: list[str] = []
    for name in components:
        if name == "@method":
            value: str | None = method.upper()
        elif name == "@authority":
            value = authority
        elif name == "@path":
            value = path
        elif name == "@query":
            value = query
        elif name.startswith("@"):
            return False
        else:
            got = h.get(name)
            value = got.strip() if got is not None else None
        if value is None:
            return False
        lines.append(f'"{name}": {value}')
    lines.append(f'"@signature-params": {params}')
    return Signed(key_id, "\n".join(lines).encode(), sig_bytes)


def check_signature(pem: str, signed: Signed) -> bool:
    try:
        from cryptography.hazmat.primitives.asymmetric.ec import ECDSA, EllipticCurvePublicKey
        from cryptography.hazmat.primitives.asymmetric.utils import encode_dss_signature
        from cryptography.hazmat.primitives.hashes import SHA256
        from cryptography.hazmat.primitives.serialization import load_pem_public_key
    except ImportError as e:
        raise ImportError(
            "checking pawaPay's signature needs the cryptography package: pip install 'mbongo[pawapay]'"
        ) from e

    sig = signed.signature
    tries = [sig]
    # pawaPay signs in DER; 64 bytes may also be the raw r||s form (or a DER one with short r and s).
    if len(sig) == 64:
        tries.append(encode_dss_signature(int.from_bytes(sig[:32], "big"), int.from_bytes(sig[32:], "big")))
    try:
        key = load_pem_public_key(pem.encode())
    except Exception:
        return False
    if not isinstance(key, EllipticCurvePublicKey):
        return False
    for candidate in tries:
        try:
            key.verify(candidate, signed.base, ECDSA(SHA256()))
            return True
        except Exception:
            # InvalidSignature, a malformed DER blob...: never raise.
            continue
    return False


class PawapayCore:
    """Every call, shared by the sync and async clients through the generator drivers. The public keys for
    callbacks are kept here; the clients guard their fetch with a lock."""

    def __init__(self, cfg: Config) -> None:
        self.cfg = cfg
        self._keys: tuple[float, dict[str, str]] | None = None
        self._keys_tried_at: float | None = None

    def _call(self, method: str, path: str, body: Any = None) -> Step[Answer]:
        return call(Request(method, self.cfg.base_url + path, {"Authorization": f"Bearer {self.cfg.api_token}"}, body))

    @staticmethod
    def _account(phone: str, provider: str | None) -> dict[str, Any]:
        # A 9-digit number starting with 0 is local in other pawaPay countries too: 242 only for Congo.
        phone_number = pawapay_number(phone) if provider is None or provider.endswith("_COG") else _digits(phone)
        operator = provider or congo_provider(phone_number)
        if not operator:
            raise ValueError(f"no provider given, and {phone_number} is not an MTN or Airtel Congo number")
        return {"type": "MMO", "accountDetails": {"phoneNumber": phone_number, "provider": operator}}

    @staticmethod
    def _add(body: dict[str, Any], *pairs: tuple[str, Any]) -> dict[str, Any]:
        for key, value in pairs:
            if value is not None:
                body[key] = value
        return body

    def deposit(
        self,
        amount: Amount,
        phone: str,
        provider: str | None,
        currency: str | None,
        deposit_id: str | None,
        client_reference_id: str | None,
        customer_message: str | None,
        metadata: list[dict[str, str | bool]] | None,
        pre_authorisation_code: str | None,
    ) -> Step[str]:
        id = str(uuid.uuid4()) if deposit_id is None else deposit_id
        body = self._add(
            {
                "depositId": id,
                "amount": amount_of(amount),
                "currency": currency or self.cfg.currency,
                "payer": self._account(phone, provider),
            },
            ("clientReferenceId", client_reference_id),
            ("customerMessage", customer_message),
            ("metadata", metadata),
            ("preAuthorisationCode", pre_authorisation_code),
        )
        yield from self._initiate(DEPOSIT, id, body)
        return id

    def _payout_body(self, p: PawapayPayoutInput) -> dict[str, Any]:
        return self._add(
            {
                "payoutId": str(uuid.uuid4()) if p.payout_id is None else p.payout_id,
                "amount": amount_of(p.amount),
                "currency": p.currency or self.cfg.currency,
                "recipient": self._account(p.phone, p.provider),
            },
            ("clientReferenceId", p.client_reference_id),
            ("customerMessage", p.customer_message),
            ("metadata", p.metadata),
        )

    def payout(self, p: PawapayPayoutInput) -> Step[str]:
        body = self._payout_body(p)
        yield from self._initiate(PAYOUT, body["payoutId"], body)
        return str(body["payoutId"])

    def payouts(self, items: Sequence[PawapayPayoutInput]) -> Step[list[PawapayBulkResult]]:
        if not items:
            raise ValueError("payouts needs at least one payout")
        bodies = [self._payout_body(p) for p in items]
        ids = [str(b["payoutId"]) for b in bodies]
        try:
            a = yield from self._call("POST", "/v2/payouts/bulk", bodies)
        except httpx.RequestError as e:
            raise PawapayNoAnswerError(ids) from e
        if a.status != 200 or not isinstance(a.body, list):
            raise PawapayError(a, "bulk payout", ids)
        return [
            PawapayBulkResult(
                payout_id=text_of(get(r, "payoutId")) or (ids[i] if i < len(ids) else ""),
                status=text_of(get(r, "status")) or "",
                created=text_of(get(r, "created")),
                failure_reason=_reason(r),
                raw=r if isinstance(r, dict) else {},
            )
            for i, r in enumerate(a.body)
        ]

    def refund(
        self,
        deposit_id: str,
        amount: Amount,
        currency: str | None,
        refund_id: str | None,
        client_reference_id: str | None,
        metadata: list[dict[str, str | bool]] | None,
    ) -> Step[str]:
        id = str(uuid.uuid4()) if refund_id is None else refund_id
        body = self._add(
            {
                "refundId": id,
                "depositId": deposit_id,
                "amount": amount_of(amount),
                "currency": currency or self.cfg.currency,
            },
            ("clientReferenceId", client_reference_id),
            ("metadata", metadata),
        )
        yield from self._initiate(REFUND, id, body)
        return id

    def _initiate(self, kind: Kind[Any], id: str, body: dict[str, Any]) -> Step[None]:
        try:
            a = yield from self._call("POST", f"/v2/{kind.path}", body)
        except httpx.RequestError as e:
            raise PawapayNoAnswerError(id) from e
        status = get(a.body, "status")
        if a.status == 200 and status == "ACCEPTED":
            return
        if a.status == 200 and status == "DUPLICATE_IGNORED":
            raise PawapayDuplicateError(a, kind.label, id)
        raise PawapayError(a, kind.label, id)

    def find(self, kind: Kind[S], id: str) -> Step[S]:
        a = yield from self._call("GET", f"/v2/{kind.path}/{enc(id)}")
        found = get(a.body, "status")
        if a.status == 200 and found == "NOT_FOUND":
            return kind.of({}, id, "NOT_FOUND")
        data = get(a.body, "data")
        status = get(data, "status")
        if a.status != 200 or found != "FOUND" or not isinstance(status, str):
            raise PawapayError(a, f"{kind.label} status")
        return kind.of(data, text_of(get(data, kind.id_key)) or id, status)

    def wait_for(self, kind: Kind[S], id: str, timeout: float, interval: float) -> Step[S]:
        deadline = time.monotonic() + timeout
        last: S | None = None
        failure: Exception | None = None
        while True:
            try:
                last = yield from self.find(kind, id)
                if last.status in FINAL:
                    return last
            except (httpx.RequestError, PawapayError) as e:
                # These answers say nothing about the state: ask again rather than raise.
                if isinstance(e, PawapayError) and not (e.outcome_unknown or e.status in (408, 429)):
                    raise
                failure = e
            if time.monotonic() + interval > deadline:
                if last is not None:
                    return last
                assert failure is not None
                raise failure
            yield from sleep(interval)

    def act(self, kind: Kind[Any], action: str, id: str) -> Step[None]:
        a = yield from self._call("POST", f"/v2/{kind.path}/{action}/{enc(id)}")
        if a.status != 200 or get(a.body, "status") != "ACCEPTED":
            raise PawapayError(a, f"{kind.label} {action}")

    def wallet_balances(self, country: str | None) -> Step[list[PawapayWalletBalance]]:
        q = f"?{urlencode({'country': country})}" if country else ""
        a = yield from self._call("GET", f"/v2/wallet-balances{q}")
        balances = get(a.body, "balances")
        if a.status != 200 or not isinstance(balances, list):
            raise PawapayError(a, "wallet balances")
        return [
            PawapayWalletBalance(
                country=text_of(get(b, "country")) or "",
                balance=text_of(get(b, "balance")) or "",
                currency=text_of(get(b, "currency")) or "",
                provider=text_of(get(b, "provider")),
            )
            for b in balances
        ]

    def predict_provider(self, phone: str) -> Step[PawapayPrediction]:
        a = yield from self._call("POST", "/v2/predict-provider", {"phoneNumber": phone})
        provider = text_of(get(a.body, "provider"))
        if a.status != 200 or provider is None:
            raise PawapayError(a, "predict provider")
        return PawapayPrediction(
            country=text_of(get(a.body, "country")) or "",
            provider=provider,
            phone_number=text_of(get(a.body, "phoneNumber")) or "",
        )

    def active_conf(self, country: str | None, operation_type: str | None) -> Step[dict[str, Any]]:
        q = urlencode({k: v for k, v in (("country", country), ("operationType", operation_type)) if v})
        a = yield from self._call("GET", f"/v2/active-conf{'?' + q if q else ''}")
        if a.status != 200 or not isinstance(a.body, dict):
            raise PawapayError(a, "active configuration")
        return a.body

    def has_key(self, key_id: str) -> bool:
        """True when the key is known and fresh: no fetch, so no need to take the client's lock."""
        return bool(self._keys and key_id in self._keys[1] and time.monotonic() - self._keys[0] < KEYS_TTL)

    def needs_keys(self, key_id: str) -> bool:
        """True when the keys must be fetched now. At most one fetch a minute, failed or not: unknown key ids must
        not flood pawaPay. Call it under the client's lock, then ``fetch_keys``."""
        now = time.monotonic()
        if self.has_key(key_id):
            return False
        if self._keys_tried_at is not None and now - self._keys_tried_at < KEYS_REFETCH:
            return False
        self._keys_tried_at = now
        return True

    def fetch_keys(self) -> Step[None]:
        try:
            a = yield from self._call("GET", "/v2/public-key/http")
        except httpx.RequestError:
            return
        if a.status != 200 or not isinstance(a.body, list):
            return
        by_id: dict[str, str] = {}
        for k in a.body:
            id, pem = text_of(get(k, "id")), text_of(get(k, "key"))
            if id and pem:
                by_id[id] = pem
        self._keys = (time.monotonic(), by_id)

    def check(self, signed: Signed) -> bool:
        pem = self._keys[1].get(signed.key_id) if self._keys else None
        return pem is not None and check_signature(pem, signed)
