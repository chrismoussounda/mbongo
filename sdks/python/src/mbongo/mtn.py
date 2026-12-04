from __future__ import annotations

import json
from types import TracebackType
from typing import Any, TypeVar

import httpx

from ._core import Mode, Step, get, run_async, run_sync
from ._mtn import (
    STATUSES,
    Config,
    MtnAccountType,
    MtnApiUser,
    MtnBalance,
    MtnKeys,
    MtnStatus,
    PayoutKind,
    ProductCore,
    create_api_key,
    create_api_user,
    get_api_user,
    status_of,
)

T = TypeVar("T")

FIVE_MINUTES = 300.0
"""MTN's approval window."""

_REQUEST = "/collection/v1_0/requesttopay"


def _payout_path(kind: PayoutKind) -> str:
    return f"/disbursement/v1_0/{kind}"


class _Collection:
    def __init__(self, cfg: Config, keys: MtnKeys) -> None:
        self._p = ProductCore(cfg, "collection", keys)

    def _request_to_pay(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        currency: str | None,
        payer_message: str,
        payee_note: str,
        reference_id: str | None,
        callback_url: str | None,
    ) -> Step[str]:
        body = self._p.payment("payer", amount, phone, external_id, currency, payer_message, payee_note)
        return self._p.create("request to pay", _REQUEST, body, reference_id, callback_url)


class _Disbursement:
    def __init__(self, cfg: Config, keys: MtnKeys) -> None:
        self._p = ProductCore(cfg, "disbursement", keys)

    def _payout(
        self,
        kind: PayoutKind,
        amount: int | str,
        phone: str,
        external_id: str,
        currency: str | None,
        payer_message: str,
        payee_note: str,
        reference_id: str | None,
        callback_url: str | None,
    ) -> Step[str]:
        body = self._p.payment("payee", amount, phone, external_id, currency, payer_message, payee_note)
        return self._p.create(kind, _payout_path(kind), body, reference_id, callback_url)

    def _refund(
        self,
        amount: int | str,
        reference_id_to_refund: str,
        external_id: str,
        currency: str | None,
        payer_message: str,
        payee_note: str,
        reference_id: str | None,
        callback_url: str | None,
    ) -> Step[str]:
        body = self._p.payment(None, amount, None, external_id, currency, payer_message, payee_note)
        body["referenceIdToRefund"] = reference_id_to_refund
        return self._p.create("refund", _payout_path("refund"), body, reference_id, callback_url)


class MtnCollection(_Collection):
    """Collections: asking customers to pay."""

    def __init__(self, cfg: Config, keys: MtnKeys, client: httpx.Client) -> None:
        super().__init__(cfg, keys)
        self._client = client

    def request_to_pay(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        """Asks the customer to pay and returns the reference id.

        Returns once MTN has taken the request (202), not once paid: follow it with ``get_status``,
        ``wait_for`` or your callback. ``phone`` is the number with the country code: 242061234567.
        ``external_id`` is your order id: MTN does not refuse a repeat. On ``MtnNoAnswerError`` or a 5xx,
        ask the status with the same ``reference_id``, or send again with it; never under a new one.
        """
        return run_sync(
            self._client,
            self._request_to_pay(
                amount, phone, external_id, currency, payer_message, payee_note, reference_id, callback_url
            ),
        )

    def get_status(self, reference_id: str) -> MtnStatus:
        return run_sync(self._client, self._p.status(_REQUEST, reference_id, "request to pay status"))

    def wait_for(self, reference_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0) -> MtnStatus:
        """Asks the status until SUCCESSFUL or FAILED, or the time is up (then the last status, still PENDING
        or CREATED). A 5xx, a 429 or no answer is asked again; it raises only once the time is up."""
        return run_sync(
            self._client, self._p.wait_for(_REQUEST, reference_id, "request to pay status", timeout, interval)
        )

    def get_balance(self) -> MtnBalance:
        return run_sync(self._client, self._p.balance())

    def is_active(self, id: str, type: MtnAccountType = "msisdn") -> bool:
        """Whether the account holder is active: a number by default (242061234567), or an email or party
        code. Not answered by MTN's sandbox environment; Mbongo answers numbers only."""
        return run_sync(self._client, self._p.is_active(id, type))


class MtnDisbursement(_Disbursement):
    """Payouts: transfers, deposits and refunds. Nobody approves them."""

    def __init__(self, cfg: Config, keys: MtnKeys, client: httpx.Client) -> None:
        super().__init__(cfg, keys)
        self._client = client

    def transfer(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return run_sync(
            self._client,
            self._payout(
                "transfer",
                amount,
                phone,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    def deposit(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return run_sync(
            self._client,
            self._payout(
                "deposit",
                amount,
                phone,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    def refund(
        self,
        amount: int | str,
        reference_id_to_refund: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        """Pays back a successful request to pay, to its payer. Needs a disbursement subscription of the
        same partner."""
        return run_sync(
            self._client,
            self._refund(
                amount,
                reference_id_to_refund,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    def get_status(self, kind: PayoutKind, reference_id: str) -> MtnStatus:
        return run_sync(self._client, self._p.status(_payout_path(kind), reference_id, f"{kind} status"))

    def wait_for(
        self, kind: PayoutKind, reference_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0
    ) -> MtnStatus:
        return run_sync(
            self._client, self._p.wait_for(_payout_path(kind), reference_id, f"{kind} status", timeout, interval)
        )

    def get_balance(self) -> MtnBalance:
        return run_sync(self._client, self._p.balance())

    def is_active(self, id: str, type: MtnAccountType = "msisdn") -> bool:
        return run_sync(self._client, self._p.is_active(id, type))


class AsyncMtnCollection(_Collection):
    """As ``MtnCollection``, awaited."""

    def __init__(self, cfg: Config, keys: MtnKeys, client: httpx.AsyncClient) -> None:
        super().__init__(cfg, keys)
        self._client = client

    async def request_to_pay(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return await run_async(
            self._client,
            self._request_to_pay(
                amount, phone, external_id, currency, payer_message, payee_note, reference_id, callback_url
            ),
        )

    async def get_status(self, reference_id: str) -> MtnStatus:
        return await run_async(self._client, self._p.status(_REQUEST, reference_id, "request to pay status"))

    async def wait_for(self, reference_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0) -> MtnStatus:
        return await run_async(
            self._client, self._p.wait_for(_REQUEST, reference_id, "request to pay status", timeout, interval)
        )

    async def get_balance(self) -> MtnBalance:
        return await run_async(self._client, self._p.balance())

    async def is_active(self, id: str, type: MtnAccountType = "msisdn") -> bool:
        return await run_async(self._client, self._p.is_active(id, type))


class AsyncMtnDisbursement(_Disbursement):
    """As ``MtnDisbursement``, awaited."""

    def __init__(self, cfg: Config, keys: MtnKeys, client: httpx.AsyncClient) -> None:
        super().__init__(cfg, keys)
        self._client = client

    async def transfer(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return await run_async(
            self._client,
            self._payout(
                "transfer",
                amount,
                phone,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    async def deposit(
        self,
        amount: int | str,
        phone: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return await run_async(
            self._client,
            self._payout(
                "deposit",
                amount,
                phone,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    async def refund(
        self,
        amount: int | str,
        reference_id_to_refund: str,
        external_id: str,
        *,
        currency: str | None = None,
        payer_message: str = "",
        payee_note: str = "",
        reference_id: str | None = None,
        callback_url: str | None = None,
    ) -> str:
        return await run_async(
            self._client,
            self._refund(
                amount,
                reference_id_to_refund,
                external_id,
                currency,
                payer_message,
                payee_note,
                reference_id,
                callback_url,
            ),
        )

    async def get_status(self, kind: PayoutKind, reference_id: str) -> MtnStatus:
        return await run_async(self._client, self._p.status(_payout_path(kind), reference_id, f"{kind} status"))

    async def wait_for(
        self, kind: PayoutKind, reference_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0
    ) -> MtnStatus:
        return await run_async(
            self._client, self._p.wait_for(_payout_path(kind), reference_id, f"{kind} status", timeout, interval)
        )

    async def get_balance(self) -> MtnBalance:
        return await run_async(self._client, self._p.balance())

    async def is_active(self, id: str, type: MtnAccountType = "msisdn") -> bool:
        return await run_async(self._client, self._p.is_active(id, type))


class _MtnBase:
    def __init__(
        self,
        mode: Mode,
        base_url: str | None,
        target_environment: str | None,
        currency: str | None,
        callback_url: str | None,
    ) -> None:
        self._cfg = Config.of(mode, base_url, target_environment, currency, callback_url)

    @property
    def mode(self) -> Mode:
        return self._cfg.mode

    @property
    def base_url(self) -> str:
        return self._cfg.base_url

    @property
    def target_environment(self) -> str:
        return self._cfg.target_environment

    @property
    def currency(self) -> str:
        return self._cfg.currency

    @property
    def callback_url(self) -> str | None:
        return self._cfg.callback_url


def _need(product: T | None, name: str) -> T:
    if product is None:
        raise ValueError(f"no {name} keys given")
    return product


class Mtn(_MtnBase):
    """MTN MoMo. The same code runs against Mbongo (``mock``), MTN's sandbox (``sandbox``) and MTN Congo
    (``live``): only the options change.

    ``base_url`` is required in mock mode (Mbongo's URL) and defaults to MTN's URL otherwise.
    ``target_environment`` is ``sandbox`` in sandbox mode, ``mtncongo`` otherwise. In mock mode, pass
    ``sandbox`` for an API user made in Mbongo's sandbox environment. ``currency`` is EUR for the sandbox
    environment, XAF otherwise. ``callback_url`` is sent as X-Callback-Url when a call gives none; its host must
    be the API user's providerCallbackHost.
    Give ``http_client`` to use your own ``httpx.Client``; it is then yours to close.
    """

    def __init__(
        self,
        mode: Mode,
        *,
        base_url: str | None = None,
        target_environment: str | None = None,
        currency: str | None = None,
        collection: MtnKeys | None = None,
        disbursement: MtnKeys | None = None,
        callback_url: str | None = None,
        timeout: float = 30.0,
        http_client: httpx.Client | None = None,
    ) -> None:
        super().__init__(mode, base_url, target_environment, currency, callback_url)
        self._own = http_client is None
        self._client = http_client or httpx.Client(timeout=timeout)
        self._collection = MtnCollection(self._cfg, collection, self._client) if collection else None
        self._disbursement = MtnDisbursement(self._cfg, disbursement, self._client) if disbursement else None

    @property
    def collection(self) -> MtnCollection:
        return _need(self._collection, "collection")

    @property
    def disbursement(self) -> MtnDisbursement:
        return _need(self._disbursement, "disbursement")

    def create_api_user(
        self, subscription_key: str, provider_callback_host: str, *, reference_id: str | None = None
    ) -> str:
        """Makes an API user under a subscription key and returns it (MTN's sandbox, and Mbongo's sandbox
        environment; in production MTN's partner portal makes them). Follow it with ``create_api_key``. On
        ``MtnNoAnswerError``, its ``reference_id`` is the API user: ask ``get_api_user`` before making
        another."""
        return run_sync(
            self._client, create_api_user(self._cfg, subscription_key, provider_callback_host, reference_id)
        )

    def create_api_key(self, subscription_key: str, api_user: str) -> str:
        """A new API key for a sandbox API user."""
        return run_sync(self._client, create_api_key(self._cfg, subscription_key, api_user))

    def get_api_user(self, subscription_key: str, api_user: str) -> MtnApiUser:
        return run_sync(self._client, get_api_user(self._cfg, subscription_key, api_user))

    def close(self) -> None:
        if self._own:
            self._client.close()

    def __enter__(self) -> Mtn:
        return self

    def __exit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        self.close()


class AsyncMtn(_MtnBase):
    """As ``Mtn``, awaited, on an ``httpx.AsyncClient``."""

    def __init__(
        self,
        mode: Mode,
        *,
        base_url: str | None = None,
        target_environment: str | None = None,
        currency: str | None = None,
        collection: MtnKeys | None = None,
        disbursement: MtnKeys | None = None,
        callback_url: str | None = None,
        timeout: float = 30.0,
        http_client: httpx.AsyncClient | None = None,
    ) -> None:
        super().__init__(mode, base_url, target_environment, currency, callback_url)
        self._own = http_client is None
        self._client = http_client or httpx.AsyncClient(timeout=timeout)
        self._collection = AsyncMtnCollection(self._cfg, collection, self._client) if collection else None
        self._disbursement = AsyncMtnDisbursement(self._cfg, disbursement, self._client) if disbursement else None

    @property
    def collection(self) -> AsyncMtnCollection:
        return _need(self._collection, "collection")

    @property
    def disbursement(self) -> AsyncMtnDisbursement:
        return _need(self._disbursement, "disbursement")

    async def create_api_user(
        self, subscription_key: str, provider_callback_host: str, *, reference_id: str | None = None
    ) -> str:
        return await run_async(
            self._client, create_api_user(self._cfg, subscription_key, provider_callback_host, reference_id)
        )

    async def create_api_key(self, subscription_key: str, api_user: str) -> str:
        return await run_async(self._client, create_api_key(self._cfg, subscription_key, api_user))

    async def get_api_user(self, subscription_key: str, api_user: str) -> MtnApiUser:
        return await run_async(self._client, get_api_user(self._cfg, subscription_key, api_user))

    async def aclose(self) -> None:
        if self._own:
            await self._client.aclose()

    async def __aenter__(self) -> AsyncMtn:
        return self

    async def __aexit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        await self.aclose()


def parse_mtn_callback(body: str | bytes | dict[str, Any], reference_id: str | None = None) -> MtnStatus:
    """Reads an MTN callback body. MTN does not sign callbacks, so anyone can send one: confirm with
    ``get_status`` before you deliver anything. The body may not hold the reference: give the one you put
    in your callback URL."""
    data: Any = json.loads(body) if isinstance(body, (str, bytes)) else body
    if get(data, "status") not in STATUSES:
        raise ValueError("not an MTN callback: no status")
    ref = reference_id or get(data, "referenceId")
    return status_of(data, "" if ref is None else str(ref))
