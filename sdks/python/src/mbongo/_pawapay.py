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
from collections.abc import Iterable, Mapping
from dataclasses import dataclass, field
from decimal import Decimal
from typing import Any, cast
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

# pawaPay's amount pattern: no sign, no exponent, no leading zero, at most 3 decimals.
_AMOUNT = re.compile(r"(0|[1-9][0-9]{0,17})(\.[0-9]{0,3}[1-9])?")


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
    digits = re.sub(r"\D", "", phone)
    if not digits:
        raise ValueError(f"phone has no digits: {phone!r}")
    if digits.startswith("00"):
        digits = digits[2:]
    return f"242{digits}" if len(digits) == 9 and digits.startswith("0") else digits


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
    return s


def deposit_of(raw: dict[str, Any], deposit_id: str, status: str) -> PawapayDeposit:
    details = get(get(raw, "payer"), "accountDetails")
    reason = get(raw, "failureReason")
    code = text_of(get(reason, "failureCode"))
    metadata = get(raw, "metadata")
    return PawapayDeposit(
        deposit_id=deposit_id,
        status=status,
        amount=text_of(get(raw, "amount")),
        currency=text_of(get(raw, "currency")),
        country=text_of(get(raw, "country")),
        phone_number=text_of(get(details, "phoneNumber")),
        provider=text_of(get(details, "provider")),
        customer_message=text_of(get(raw, "customerMessage")),
        client_reference_id=text_of(get(raw, "clientReferenceId")),
        provider_transaction_id=text_of(get(raw, "providerTransactionId")),
        created=text_of(get(raw, "created")),
        failure_reason=PawapayFailureReason(code, text_of(get(reason, "failureMessage"))) if code else None,
        metadata=metadata if isinstance(metadata, dict) else None,
        raw=raw,
    )


def parse_pawapay_callback(body: str | bytes | dict[str, Any]) -> PawapayDeposit:
    """Reads a pawaPay deposit callback body. Check its signature first with ``verify_callback`` when signed
    callbacks are on; either way, confirm with ``get_deposit`` before you deliver anything. Raises ``ValueError``."""
    data: Any = json.loads(body) if isinstance(body, (str, bytes)) else body
    deposit_id, status = text_of(get(data, "depositId")), text_of(get(data, "status"))
    if deposit_id is None or status is None:
        raise ValueError("not a pawaPay deposit callback: no depositId or status")
    return deposit_of(data, deposit_id, status)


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
    # pawaPay signs in DER; 64 bytes is the raw r||s form, accepted too.
    if len(sig) == 64:
        sig = encode_dss_signature(int.from_bytes(sig[:32], "big"), int.from_bytes(sig[32:], "big"))
    try:
        key = load_pem_public_key(pem.encode())
        if not isinstance(key, EllipticCurvePublicKey):
            return False
        key.verify(sig, signed.base, ECDSA(SHA256()))
    except Exception:
        # InvalidSignature, a key this cryptography build can't load (UnsupportedAlgorithm)...: never raise.
        return False
    return True


class PawapayCore:
    """Every call, shared by the sync and async clients through the generator drivers. The public keys for
    callbacks are kept here; the clients guard their fetch with a lock."""

    def __init__(self, cfg: Config) -> None:
        self.cfg = cfg
        self._keys: tuple[float, dict[str, str]] | None = None
        self._keys_tried_at: float | None = None

    def _call(self, method: str, path: str, body: Any = None) -> Step[Answer]:
        return call(Request(method, self.cfg.base_url + path, {"Authorization": f"Bearer {self.cfg.api_token}"}, body))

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
        phone_number = pawapay_number(phone)
        operator = provider or congo_provider(phone_number)
        if not operator:
            raise ValueError(f"no provider given, and {phone_number} is not an MTN or Airtel Congo number")
        body: dict[str, Any] = {
            "depositId": id,
            "amount": amount_of(amount),
            "currency": currency or self.cfg.currency,
            "payer": {"type": "MMO", "accountDetails": {"phoneNumber": phone_number, "provider": operator}},
        }
        for key, value in (
            ("clientReferenceId", client_reference_id),
            ("customerMessage", customer_message),
            ("metadata", metadata),
            ("preAuthorisationCode", pre_authorisation_code),
        ):
            if value is not None:
                body[key] = value
        try:
            a = yield from self._call("POST", "/v2/deposits", body)
        except httpx.RequestError as e:
            raise PawapayNoAnswerError(id) from e
        status = get(a.body, "status")
        if a.status == 200 and status == "ACCEPTED":
            return id
        if a.status == 200 and status == "DUPLICATE_IGNORED":
            raise PawapayDuplicateError(a, "deposit")
        raise PawapayError(a, "deposit")

    def get_deposit(self, deposit_id: str) -> Step[PawapayDeposit]:
        a = yield from self._call("GET", f"/v2/deposits/{enc(deposit_id)}")
        found = get(a.body, "status")
        if a.status == 200 and found == "NOT_FOUND":
            return PawapayDeposit(deposit_id, "NOT_FOUND")
        data = get(a.body, "data")
        status = get(data, "status")
        if a.status != 200 or found != "FOUND" or not isinstance(status, str):
            raise PawapayError(a, "deposit status")
        return deposit_of(data, text_of(get(data, "depositId")) or deposit_id, status)

    def wait_for_deposit(self, deposit_id: str, timeout: float, interval: float) -> Step[PawapayDeposit]:
        deadline = time.monotonic() + timeout
        last: PawapayDeposit | None = None
        failure: Exception | None = None
        while True:
            try:
                last = yield from self.get_deposit(deposit_id)
                if last.status in FINAL:
                    return last
            except (httpx.RequestError, PawapayError) as e:
                # These answers say nothing about the deposit's state: ask again rather than raise.
                if isinstance(e, PawapayError) and not (e.outcome_unknown or e.status in (408, 429)):
                    raise
                failure = e
            if time.monotonic() + interval > deadline:
                if last is not None:
                    return last
                assert failure is not None
                raise failure
            yield from sleep(interval)

    def resend_callback(self, deposit_id: str) -> Step[None]:
        a = yield from self._call("POST", f"/v2/deposits/resend-callback/{enc(deposit_id)}")
        if a.status != 200 or get(a.body, "status") != "ACCEPTED":
            raise PawapayError(a, "resend callback")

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
