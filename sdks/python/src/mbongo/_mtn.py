from __future__ import annotations

import base64
import time
import uuid
from dataclasses import dataclass, field
from typing import Any, Literal
from urllib.parse import quote

import httpx

from ._core import MODES, Answer, Mode, Request, Step, call, get, sleep, text_of
from .errors import MtnDuplicateError, MtnError, MtnNoAnswerError

MTN_SANDBOX_URL = "https://sandbox.momodeveloper.mtn.com"
MTN_LIVE_URL = "https://momoapi.momo.africa"

RENEW_BEFORE = 60.0

Product = Literal["collection", "disbursement"]
PayoutKind = Literal["transfer", "deposit", "refund"]
MtnAccountType = Literal["msisdn", "email", "party_code"]
MtnStatusValue = Literal["CREATED", "PENDING", "SUCCESSFUL", "FAILED"]
STATUSES = ("CREATED", "PENDING", "SUCCESSFUL", "FAILED")


@dataclass(frozen=True)
class MtnKeys:
    """The keys of one product: its subscription key, and the API user and key made under it."""

    subscription_key: str
    api_user: str
    api_key: str = field(repr=False)


@dataclass(frozen=True)
class MtnParty:
    party_id_type: str
    party_id: str


@dataclass(frozen=True)
class MtnStatus:
    """A payment's status. ``raw`` is MTN's body as it came."""

    reference_id: str
    status: MtnStatusValue
    amount: str
    currency: str
    external_id: str | None = None
    payer: MtnParty | None = None
    payee: MtnParty | None = None
    payer_message: str | None = None
    payee_note: str | None = None
    financial_transaction_id: str | None = None
    reason: str | None = None
    """Only when FAILED, such as APPROVAL_REJECTED, EXPIRED or NOT_ENOUGH_FUNDS."""
    raw: dict[str, Any] = field(default_factory=dict, repr=False, compare=False)


@dataclass(frozen=True)
class MtnBalance:
    available_balance: str
    currency: str


@dataclass(frozen=True)
class MtnApiUser:
    provider_callback_host: str
    target_environment: str


@dataclass(frozen=True)
class Config:
    mode: Mode
    base_url: str
    target_environment: str
    currency: str
    callback_url: str | None

    @staticmethod
    def of(
        mode: Mode,
        base_url: str | None,
        target_environment: str | None,
        currency: str | None,
        callback_url: str | None,
    ) -> Config:
        if mode not in MODES:
            raise ValueError(f"unknown mode {mode!r}")
        if mode == "mock" and not base_url:
            raise ValueError("mock mode needs base_url: your Mbongo URL")
        url = (base_url or (MTN_SANDBOX_URL if mode == "sandbox" else MTN_LIVE_URL)).rstrip("/")
        env = target_environment or ("sandbox" if mode == "sandbox" else "mtncongo")
        return Config(mode, url, env, currency or ("EUR" if env == "sandbox" else "XAF"), callback_url)


def enc(s: str) -> str:
    return quote(s, safe="")


def _text(v: Any) -> str:
    return "" if v is None else str(v)


def _party(v: Any) -> MtnParty | None:
    t, i = get(v, "partyIdType"), get(v, "partyId")
    return MtnParty(str(t), str(i)) if t is not None and i is not None else None


def status_of(body: Any, reference_id: str) -> MtnStatus:
    raw: dict[str, Any] = body if isinstance(body, dict) else {}

    def s(key: str) -> str | None:
        v = raw.get(key)
        return None if v is None else str(v)

    return MtnStatus(
        reference_id=reference_id,
        status=raw.get("status"),  # type: ignore[arg-type]
        amount=_text(raw.get("amount")),
        currency=_text(raw.get("currency")),
        external_id=s("externalId"),
        payer=_party(raw.get("payer")),
        payee=_party(raw.get("payee")),
        payer_message=s("payerMessage"),
        payee_note=s("payeeNote"),
        financial_transaction_id=s("financialTransactionId"),
        reason=s("reason"),
        raw=raw,
    )


def raw(cfg: Config, method: str, path: str, headers: dict[str, str], body: Any = None) -> Step[Answer]:
    return call(Request(method, cfg.base_url + path, headers, body))


class ProductCore:
    """One product's token and calls. Shared by the sync and async clients through the generator drivers."""

    def __init__(self, cfg: Config, product: Product, keys: MtnKeys) -> None:
        self.cfg = cfg
        self.product = product
        self.keys = keys
        self._token: tuple[str, float] | None = None

    def _fresh_token(self) -> Step[str]:
        if self._token and time.monotonic() < self._token[1]:
            return self._token[0]
        basic = base64.b64encode(f"{self.keys.api_user}:{self.keys.api_key}".encode()).decode()
        a = yield from raw(
            self.cfg,
            "POST",
            f"/{self.product}/token/",
            {"Authorization": f"Basic {basic}", "Ocp-Apim-Subscription-Key": self.keys.subscription_key},
        )
        value = get(a.body, "access_token")
        if a.status != 200 or not isinstance(value, str):
            raise MtnError(a, f"{self.product} token", never_sent=True)
        try:
            seconds = float(get(a.body, "expires_in")) or 3600.0
        except (TypeError, ValueError):
            seconds = 3600.0
        self._token = (value, time.monotonic() + max(0.0, seconds - RENEW_BEFORE))
        return value

    def call(
        self,
        method: str,
        path: str,
        extra: dict[str, str] | None = None,
        body: Any = None,
        reference_id: str | None = None,
    ) -> Step[Answer]:
        """Calls with a token, and asks a new one once if MTN says the token is no longer good. With
        ``reference_id``, a call that got no answer raises ``MtnNoAnswerError``; a token call never does."""
        attempt = 0
        while True:
            token = yield from self._fresh_token()
            try:
                a = yield from raw(
                    self.cfg,
                    method,
                    path,
                    {
                        "Authorization": f"Bearer {token}",
                        "Ocp-Apim-Subscription-Key": self.keys.subscription_key,
                        "X-Target-Environment": self.cfg.target_environment,
                        **(extra or {}),
                    },
                    body,
                )
            except httpx.RequestError as e:
                if reference_id is None:
                    raise
                raise MtnNoAnswerError(reference_id) from e
            # A 401 with statusCode in its body is a wrong subscription key: a new token would not help.
            if a.status != 401 or attempt > 0 or get(a.body, "statusCode") == 401:
                return a
            self._token = None
            attempt += 1

    def create(
        self,
        kind: str,
        path: str,
        body: dict[str, Any],
        reference_id: str | None,
        callback_url: str | None,
    ) -> Step[str]:
        ref = reference_id or str(uuid.uuid4())
        headers = {"X-Reference-Id": ref}
        cb = callback_url or self.cfg.callback_url
        if cb:
            headers["X-Callback-Url"] = cb
        a = yield from self.call("POST", path, headers, body, ref)
        if a.status == 202:
            return ref
        if a.status == 409:
            raise MtnDuplicateError(a, kind)
        raise MtnError(a, kind)

    def status(self, path: str, reference_id: str, what: str) -> Step[MtnStatus]:
        a = yield from self.call("GET", f"{path}/{enc(reference_id)}")
        if a.status != 200:
            raise MtnError(a, what)
        if get(a.body, "status") not in STATUSES:
            raise MtnError(a, f"{what}, no known status")
        return status_of(a.body, reference_id)

    def balance(self) -> Step[MtnBalance]:
        a = yield from self.call("GET", f"/{self.product}/v1_0/account/balance")
        if a.status != 200:
            raise MtnError(a, f"{self.product} balance")
        return MtnBalance(_text(get(a.body, "availableBalance")), _text(get(a.body, "currency")))

    def is_active(self, id: str, type: MtnAccountType) -> Step[bool]:
        a = yield from self.call("GET", f"/{self.product}/v1_0/accountholder/{enc(type)}/{enc(id)}/active")
        if a.status != 200:
            raise MtnError(a, "account holder")
        return get(a.body, "result") is True

    def wait_for(self, path: str, reference_id: str, what: str, timeout: float, interval: float) -> Step[MtnStatus]:
        deadline = time.monotonic() + timeout
        while True:
            try:
                s = yield from self.status(path, reference_id, what)
            except (httpx.RequestError, MtnError) as e:
                if not _passing(e) or time.monotonic() + interval > deadline:
                    raise
            else:
                if s.status in ("SUCCESSFUL", "FAILED") or time.monotonic() + interval > deadline:
                    return s
            yield from sleep(interval)

    def payment(
        self,
        party: Literal["payer", "payee"] | None,
        amount: int | str,
        phone: str | None,
        external_id: str,
        currency: str | None,
        payer_message: str,
        payee_note: str,
    ) -> dict[str, Any]:
        body: dict[str, Any] = {
            "amount": str(amount),
            "currency": currency or self.cfg.currency,
            "externalId": external_id,
        }
        if party:
            body[party] = {"partyIdType": "MSISDN", "partyId": phone}
        body["payerMessage"] = payer_message
        body["payeeNote"] = payee_note
        return body


def _passing(e: Exception) -> bool:
    if isinstance(e, MtnError):
        return e.status >= 500 or e.status == 429
    return True


def create_api_user(
    cfg: Config, subscription_key: str, provider_callback_host: str, reference_id: str | None
) -> Step[str]:
    api_user = reference_id or str(uuid.uuid4())
    try:
        a = yield from raw(
            cfg,
            "POST",
            "/v1_0/apiuser",
            {"Ocp-Apim-Subscription-Key": subscription_key, "X-Reference-Id": api_user},
            {"providerCallbackHost": provider_callback_host},
        )
    except httpx.RequestError as e:
        raise MtnNoAnswerError(api_user) from e
    if a.status == 409:
        raise MtnDuplicateError(a, "API user")
    if a.status != 201:
        raise MtnError(a, "API user")
    return api_user


def create_api_key(cfg: Config, subscription_key: str, api_user: str) -> Step[str]:
    a = yield from raw(
        cfg, "POST", f"/v1_0/apiuser/{enc(api_user)}/apikey", {"Ocp-Apim-Subscription-Key": subscription_key}
    )
    key = text_of(get(a.body, "apiKey"))
    if a.status != 201 or key is None:
        raise MtnError(a, "API key")
    return key


def get_api_user(cfg: Config, subscription_key: str, api_user: str) -> Step[MtnApiUser]:
    a = yield from raw(cfg, "GET", f"/v1_0/apiuser/{enc(api_user)}", {"Ocp-Apim-Subscription-Key": subscription_key})
    if a.status != 200:
        raise MtnError(a, "API user")
    return MtnApiUser(_text(get(a.body, "providerCallbackHost")), _text(get(a.body, "targetEnvironment")))
