from __future__ import annotations

from types import TracebackType

import httpx

from ._airtel import AirtelBalance, AirtelCore, AirtelStatus, AirtelUser, Amount, config
from ._core import Mode, run_async, run_sync

FIVE_MINUTES = 300.0
"""Airtel's approval window."""


class _AirtelBase:
    def __init__(
        self,
        mode: Mode,
        base_url: str | None,
        client_id: str,
        client_secret: str,
        pin: str | None,
        public_key: str | None,
        country: str,
        currency: str,
    ) -> None:
        self._core = AirtelCore(config(mode, base_url, client_id, client_secret, pin, public_key, country, currency))

    @property
    def mode(self) -> Mode:
        return self._core.cfg.mode

    @property
    def base_url(self) -> str:
        return self._core.cfg.base_url

    @property
    def country(self) -> str:
        return self._core.cfg.country

    @property
    def currency(self) -> str:
        return self._core.cfg.currency


class Airtel(_AirtelBase):
    """Airtel Money Congo. The same code runs against Mbongo (``mock``), Airtel's staging (``sandbox``) and
    production (``live``): only the options change.

    ``base_url`` is required in mock mode (Mbongo's URL) and defaults to Airtel's URL otherwise. ``pin`` is the
    app's 4-digit PIN, needed for disbursements and cash-in: the SDK encrypts it with Airtel's RSA key, which needs
    ``pip install 'mbongo[airtel]'``; it is never sent in clear. ``public_key`` is that key in Base64, as the portal
    shows it; it is asked from Airtel when not given.
    Give ``http_client`` to use your own ``httpx.Client``; it is then yours to close.
    """

    def __init__(
        self,
        mode: Mode,
        *,
        client_id: str,
        client_secret: str,
        base_url: str | None = None,
        pin: str | None = None,
        public_key: str | None = None,
        country: str = "CG",
        currency: str = "XAF",
        timeout: float = 30.0,
        http_client: httpx.Client | None = None,
    ) -> None:
        super().__init__(mode, base_url, client_id, client_secret, pin, public_key, country, currency)
        self._own = http_client is None
        self._client = http_client or httpx.Client(timeout=timeout)

    def collect(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> str:
        """Sends the USSD prompt asking the customer to pay, and returns your transaction id.

        Returns once Airtel has taken the request, not once paid: follow it with ``get_payment``,
        ``wait_for_payment`` or your callback. ``phone`` is the Airtel Congo number: 242 and spaces are taken off,
        so 242 05 123 4567 becomes 051234567. ``reference`` is your order reference, shown to the payer. ``id`` is
        your unique transaction id, a new UUID when not given. On ``AirtelNoAnswerError`` or an error whose
        ``outcome_unknown`` is true, ask the status of the same id.
        """
        return run_sync(self._client, self._core.collect(amount, phone, reference, id))

    def get_payment(self, id: str) -> AirtelStatus:
        """The status of a collection, by your transaction id. Cash-in and cash-out are asked here too."""
        return run_sync(self._client, self._core.payment(id))

    def wait_for_payment(self, id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0) -> AirtelStatus:
        """Asks the status until TS, TF or TE, or the time is up (then the last status, TIP or TA). A lost or 5xx
        answer on the way is asked again, never taken as a failure."""
        return run_sync(self._client, self._core.wait_for(lambda: self._core.payment(id), timeout, interval))

    def refund(self, airtel_money_id: str) -> AirtelStatus:
        """Pays a successful collection back in full, by its airtel_money_id. Airtel has no refund status call: on
        ``AirtelNoAnswerError``, check your balance before sending it again."""
        return run_sync(self._client, self._core.refund(airtel_money_id))

    def disburse(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        """Pays a customer from the app's wallet. Needs the PIN. Nobody approves it."""
        return run_sync(self._client, self._core.disburse(amount, phone, reference, id))

    def get_disbursement(self, id: str) -> AirtelStatus:
        return run_sync(self._client, self._core.disbursement(id))

    def wait_for_disbursement(self, id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0) -> AirtelStatus:
        return run_sync(self._client, self._core.wait_for(lambda: self._core.disbursement(id), timeout, interval))

    def cash_in(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        """Pays a customer from the app's wallet through cash-in. Needs the PIN. Its status is asked with
        ``get_payment``, like a collection's."""
        return run_sync(self._client, self._core.cash_in(amount, phone, reference, id))

    def cash_out(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        """Takes the money from the customer's wallet through cash-out, with no prompt documented. Its status is
        asked with ``get_payment``, like a collection's."""
        return run_sync(self._client, self._core.cash_out(amount, phone, reference, id))

    def get_user(self, phone: str) -> AirtelUser:
        """Who holds the number (KYC): names, grade, whether barred. An unknown number raises ``AirtelError``."""
        return run_sync(self._client, self._core.user(phone))

    def get_balance(self) -> AirtelBalance:
        return run_sync(self._client, self._core.balance())

    def close(self) -> None:
        if self._own:
            self._client.close()

    def __enter__(self) -> Airtel:
        return self

    def __exit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        self.close()


class AsyncAirtel(_AirtelBase):
    """As ``Airtel``, awaited, on an ``httpx.AsyncClient``."""

    def __init__(
        self,
        mode: Mode,
        *,
        client_id: str,
        client_secret: str,
        base_url: str | None = None,
        pin: str | None = None,
        public_key: str | None = None,
        country: str = "CG",
        currency: str = "XAF",
        timeout: float = 30.0,
        http_client: httpx.AsyncClient | None = None,
    ) -> None:
        super().__init__(mode, base_url, client_id, client_secret, pin, public_key, country, currency)
        self._own = http_client is None
        self._client = http_client or httpx.AsyncClient(timeout=timeout)

    async def collect(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> str:
        return await run_async(self._client, self._core.collect(amount, phone, reference, id))

    async def get_payment(self, id: str) -> AirtelStatus:
        return await run_async(self._client, self._core.payment(id))

    async def wait_for_payment(self, id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0) -> AirtelStatus:
        return await run_async(self._client, self._core.wait_for(lambda: self._core.payment(id), timeout, interval))

    async def refund(self, airtel_money_id: str) -> AirtelStatus:
        return await run_async(self._client, self._core.refund(airtel_money_id))

    async def disburse(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        return await run_async(self._client, self._core.disburse(amount, phone, reference, id))

    async def get_disbursement(self, id: str) -> AirtelStatus:
        return await run_async(self._client, self._core.disbursement(id))

    async def wait_for_disbursement(
        self, id: str, *, timeout: float = FIVE_MINUTES, interval: float = 5.0
    ) -> AirtelStatus:
        return await run_async(
            self._client, self._core.wait_for(lambda: self._core.disbursement(id), timeout, interval)
        )

    async def cash_in(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        return await run_async(self._client, self._core.cash_in(amount, phone, reference, id))

    async def cash_out(self, amount: Amount, phone: str, reference: str, *, id: str | None = None) -> AirtelStatus:
        return await run_async(self._client, self._core.cash_out(amount, phone, reference, id))

    async def get_user(self, phone: str) -> AirtelUser:
        return await run_async(self._client, self._core.user(phone))

    async def get_balance(self) -> AirtelBalance:
        return await run_async(self._client, self._core.balance())

    async def aclose(self) -> None:
        if self._own:
            await self._client.aclose()

    async def __aenter__(self) -> AsyncAirtel:
        return self

    async def __aexit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        await self.aclose()
