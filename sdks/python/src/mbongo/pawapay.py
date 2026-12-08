from __future__ import annotations

import threading
from types import TracebackType
from typing import Any

import anyio
import httpx

from ._airtel import Amount
from ._core import Mode, run_async, run_sync
from ._pawapay import Headers, PawapayCore, PawapayDeposit, PawapayPrediction, Signed, config, signed_callback

FIVE_MINUTES = 300.0


class _PawapayBase:
    def __init__(
        self, mode: Mode, base_url: str | None, api_token: str, currency: str, callback_url: str | None
    ) -> None:
        self._core = PawapayCore(config(mode, base_url, api_token, currency, callback_url))

    @property
    def mode(self) -> Mode:
        return self._core.cfg.mode

    @property
    def base_url(self) -> str:
        return self._core.cfg.base_url

    @property
    def currency(self) -> str:
        return self._core.cfg.currency

    @property
    def callback_url(self) -> str | None:
        return self._core.cfg.callback_url

    def _signed(self, headers: Headers, raw_body: str | bytes, method: str) -> Signed | bool | None:
        return signed_callback(headers, raw_body, method, self._core.cfg.callback_url)


class Pawapay(_PawapayBase):
    """pawaPay (merchant API v2), deposits from mobile money wallets. The same code runs against pawaPay's sandbox
    (``sandbox``), production (``live``) and Mbongo's mock (``mock``, your Mbongo URL): only the options change.

    ``api_token`` is the token made in pawaPay's dashboard; sandbox and live tokens differ. ``base_url`` is required
    in mock mode (Mbongo's URL) and defaults to pawaPay's URL otherwise. ``callback_url`` is the one set in pawaPay's
    dashboard, needed to check signed callbacks: their signature covers its host and path, not the ones your server
    sees behind a proxy. Checking them needs ``pip install 'mbongo[pawapay]'``.
    Give ``http_client`` to use your own ``httpx.Client``; it is then yours to close.
    """

    def __init__(
        self,
        mode: Mode,
        *,
        api_token: str,
        base_url: str | None = None,
        currency: str = "XAF",
        callback_url: str | None = None,
        timeout: float = 30.0,
        http_client: httpx.Client | None = None,
    ) -> None:
        super().__init__(mode, base_url, api_token, currency, callback_url)
        self._own = http_client is None
        self._client = http_client or httpx.Client(timeout=timeout)
        self._keys_lock = threading.Lock()

    def deposit(
        self,
        amount: Amount,
        phone: str,
        *,
        provider: str | None = None,
        currency: str | None = None,
        deposit_id: str | None = None,
        client_reference_id: str | None = None,
        customer_message: str | None = None,
        metadata: list[dict[str, str | bool]] | None = None,
        pre_authorisation_code: str | None = None,
    ) -> str:
        """Asks the payer to approve a deposit on their phone, and returns its deposit_id.

        Returns once pawaPay has ACCEPTED it, not once paid: follow it with ``get_deposit``, ``wait_for_deposit`` or
        your callback. ``amount`` is a plain positive amount: no sign, no exponent, at most 3 decimals. ``phone``
        gets 242 in front when it is a 9-digit Congo number. Without ``provider``, 06 numbers go to MTN_MOMO_COG and
        04 or 05 numbers to AIRTEL_COG. ``deposit_id`` is a new UUID v4 when not given: save it first.
        ``customer_message`` is shown to the payer: 4 to 22 letters, digits and spaces. ``metadata`` is up to 10
        items of one key each; add ``"isPII": True`` to an item holding personal data.

        Raises ``PawapayError`` when pawaPay REJECTED it (``code`` says why), ``PawapayDuplicateError`` when the
        deposit_id was used before. On ``PawapayNoAnswerError`` or an error whose ``outcome_unknown`` is true, ask
        the status of the same deposit_id, or send it again with it: pawaPay ignores a duplicate.
        """
        return run_sync(
            self._client,
            self._core.deposit(
                amount,
                phone,
                provider,
                currency,
                deposit_id,
                client_reference_id,
                customer_message,
                metadata,
                pre_authorisation_code,
            ),
        )

    def get_deposit(self, deposit_id: str) -> PawapayDeposit:
        """The deposit as pawaPay has it. A deposit_id pawaPay never got comes back with status NOT_FOUND."""
        return run_sync(self._client, self._core.get_deposit(deposit_id))

    def wait_for_deposit(
        self, deposit_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0
    ) -> PawapayDeposit:
        """Asks the status until COMPLETED or FAILED, or the time is up (then the last status). A lost answer, a
        5xx, a 408, a 429 or an unknown outcome says nothing about the deposit: it asks again rather than raise."""
        return run_sync(self._client, self._core.wait_for_deposit(deposit_id, timeout, interval))

    def resend_deposit_callback(self, deposit_id: str) -> None:
        """Asks pawaPay to send the callback of a final deposit again (one made in the last 90 days)."""
        run_sync(self._client, self._core.resend_callback(deposit_id))

    def predict_provider(self, phone: str) -> PawapayPrediction:
        """Which operator a number belongs to, as pawaPay guesses it; any country."""
        return run_sync(self._client, self._core.predict_provider(phone))

    def active_conf(self, *, country: str | None = None, operation_type: str | None = None) -> dict[str, Any]:
        """The operators open on the account, with their limits and status, as pawaPay sends it. Filter by country
        (COG) and operation (DEPOSIT)."""
        return run_sync(self._client, self._core.active_conf(country, operation_type))

    def verify_callback(self, headers: Headers, raw_body: str | bytes, method: str = "POST") -> bool | None:
        """Checks a signed callback (RFC 9421, ECDSA P-256 with SHA-256, body digest SHA-512).

        True when the signature is pawaPay's, False when it is wrong, expired, has no expiry or cannot be checked,
        None when the callback is not signed. Give the body exactly as received. Raises ``ValueError`` when the
        client has no callback_url: a setup mistake, not a bad callback. Signed callbacks are turned on in
        pawaPay's dashboard; until then every callback comes back None. A good signature says pawaPay sent it, not
        that the deposit is yours or paid: read it with ``get_deposit``.
        """
        signed = self._signed(headers, raw_body, method)
        if not isinstance(signed, Signed):
            return signed
        if not self._core.has_key(signed.key_id):
            with self._keys_lock:
                if self._core.needs_keys(signed.key_id):
                    run_sync(self._client, self._core.fetch_keys())
        return self._core.check(signed)

    def close(self) -> None:
        if self._own:
            self._client.close()

    def __enter__(self) -> Pawapay:
        return self

    def __exit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        self.close()


class AsyncPawapay(_PawapayBase):
    """As ``Pawapay``, awaited, on an ``httpx.AsyncClient``."""

    def __init__(
        self,
        mode: Mode,
        *,
        api_token: str,
        base_url: str | None = None,
        currency: str = "XAF",
        callback_url: str | None = None,
        timeout: float = 30.0,
        http_client: httpx.AsyncClient | None = None,
    ) -> None:
        super().__init__(mode, base_url, api_token, currency, callback_url)
        self._own = http_client is None
        self._client = http_client or httpx.AsyncClient(timeout=timeout)
        self._keys_lock = anyio.Lock()

    async def deposit(
        self,
        amount: Amount,
        phone: str,
        *,
        provider: str | None = None,
        currency: str | None = None,
        deposit_id: str | None = None,
        client_reference_id: str | None = None,
        customer_message: str | None = None,
        metadata: list[dict[str, str | bool]] | None = None,
        pre_authorisation_code: str | None = None,
    ) -> str:
        return await run_async(
            self._client,
            self._core.deposit(
                amount,
                phone,
                provider,
                currency,
                deposit_id,
                client_reference_id,
                customer_message,
                metadata,
                pre_authorisation_code,
            ),
        )

    async def get_deposit(self, deposit_id: str) -> PawapayDeposit:
        return await run_async(self._client, self._core.get_deposit(deposit_id))

    async def wait_for_deposit(
        self, deposit_id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0
    ) -> PawapayDeposit:
        return await run_async(self._client, self._core.wait_for_deposit(deposit_id, timeout, interval))

    async def resend_deposit_callback(self, deposit_id: str) -> None:
        await run_async(self._client, self._core.resend_callback(deposit_id))

    async def predict_provider(self, phone: str) -> PawapayPrediction:
        return await run_async(self._client, self._core.predict_provider(phone))

    async def active_conf(self, *, country: str | None = None, operation_type: str | None = None) -> dict[str, Any]:
        return await run_async(self._client, self._core.active_conf(country, operation_type))

    async def verify_callback(self, headers: Headers, raw_body: str | bytes, method: str = "POST") -> bool | None:
        signed = self._signed(headers, raw_body, method)
        if not isinstance(signed, Signed):
            return signed
        if not self._core.has_key(signed.key_id):
            async with self._keys_lock:
                if self._core.needs_keys(signed.key_id):
                    await run_async(self._client, self._core.fetch_keys())
        return self._core.check(signed)

    async def aclose(self) -> None:
        if self._own:
            await self._client.aclose()

    async def __aenter__(self) -> AsyncPawapay:
        return self

    async def __aexit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        await self.aclose()
