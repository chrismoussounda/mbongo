"""Mbongo's own API (docs/openapi.json): keys, wallets, the payer's answer, faults and the report. Mock mode only."""

from __future__ import annotations

from dataclasses import dataclass, field
from types import TracebackType
from typing import Any, Literal
from urllib.parse import urlencode

import httpx

from ._core import Answer, Request, Step, call, get, run_async, run_sync, text_of
from ._mtn import MtnKeys, enc

Operator = Literal["mtn", "airtel", "pawapay"]
Wallet = Literal["mtn", "airtel"]
Product = Literal["collection", "disbursement"]
Fault = Literal[
    "answer_lost",
    "error_after_money",
    "slow",
    "rate_limited",
    "maintenance",
    "token_revoked",
    "stuck",
    "ambiguous",
    "callback_never",
    "callback_twice",
    "callback_late",
    "callback_before_answer",
]


@dataclass(frozen=True)
class FaultRule:
    id: int
    operator: Operator
    fault: Fault
    times: int
    client: str | None = None
    operation: str | None = None
    phone: str | None = None
    delay_seconds: float | None = None


@dataclass(frozen=True)
class Run:
    id: int
    started_at: str
    operator: Operator | None = None
    client: str | None = None


@dataclass(frozen=True)
class Finding:
    check: str
    group: str
    severity: Literal["error", "warning"]
    message: str
    reference: str | None = None
    calls: list[int] = field(default_factory=list)


@dataclass(frozen=True)
class ClientReport:
    run: int
    operator: Operator
    client: str
    calls: int
    callbacks: int
    errors: int
    warnings: int
    findings: list[Finding]
    name: str | None = None


@dataclass(frozen=True)
class Report:
    run: Run
    errors: int
    warnings: int
    clients: list[ClientReport]
    limits: list[str]


@dataclass(frozen=True)
class Balance:
    balance: str
    currency: str


@dataclass(frozen=True)
class AirtelApp:
    client_id: str
    client_secret: str = field(repr=False)
    pin: str = field(repr=False)


@dataclass(frozen=True)
class PawapayAccount:
    """A merchant account: ``token`` is the API token ``Pawapay`` takes."""

    id: str
    token: str = field(repr=False)
    name: str
    callback_url: str
    signed_callbacks: bool
    auto_approve: bool
    off: bool


@dataclass(frozen=True)
class Customer:
    operator: Wallet
    phone: str
    currency: str
    balance: str
    same_device_as: str | None = None


@dataclass(frozen=True)
class PhoneLink:
    url: str
    origin: str
    expires_at: str


class MbongoAdminError(Exception):
    def __init__(self, a: Answer, what: str) -> None:
        msg = text_of(get(a.body, "error"))
        super().__init__(f"{what}: HTTP {a.status}" + (f": {msg}" if msg else ""))
        self.status = a.status
        self.body: Any = a.body


class ReportError(AssertionError):
    """The report found mistakes. ``report`` holds them."""

    def __init__(self, report: Report, findings: list[Finding]) -> None:
        lines = [
            f"  {f.severity} {f.check}" + (f" ({f.reference})" if f.reference else "") + f": {f.message}"
            for f in findings
        ]
        super().__init__(
            f"Mbongo's report found {report.errors} error(s) and {report.warnings} warning(s):\n" + "\n".join(lines)
        )
        self.report = report


def _drop_none(d: dict[str, Any]) -> dict[str, Any]:
    return {k: v for k, v in d.items() if v is not None}


def _query(**scope: Any) -> str:
    q = {k: str(v) for k, v in scope.items() if v is not None and v != ""}
    return f"?{urlencode(q)}" if q else ""


def _run(b: Any) -> Run:
    return Run(b["id"], b["startedAt"], b.get("operator"), b.get("client"))


def _rule(b: Any) -> FaultRule:
    return FaultRule(
        b["id"],
        b["operator"],
        b["fault"],
        b["times"],
        b.get("client"),
        b.get("operation"),
        b.get("phone"),
        b.get("delaySeconds"),
    )


def _report(b: Any) -> Report:
    clients = [
        ClientReport(
            run=c["run"],
            operator=c["operator"],
            client=c["client"],
            calls=c["calls"],
            callbacks=c["callbacks"],
            errors=c["errors"],
            warnings=c["warnings"],
            findings=[
                Finding(f["check"], f["group"], f["severity"], f["message"], f.get("reference"), f.get("calls") or [])
                for f in c["findings"] or []
            ],
            name=c.get("name"),
        )
        for c in b["clients"] or []
    ]
    return Report(_run(b["run"]), b["errors"], b["warnings"], clients, list(b["limits"] or []))


def _balance(b: Any) -> Balance:
    return Balance(str(b["balance"]), str(b["currency"]))


class _Api:
    """Every call of Mbongo's API as a generator, run by the sync or the async driver."""

    def __init__(self, url: str, token: str) -> None:
        self.url = url.rstrip("/")
        self._token = token

    def call(self, method: str, path: str, want: int, what: str, body: Any = None) -> Step[Any]:
        a = yield from call(Request(method, self.url + path, {"Authorization": f"Bearer {self._token}"}, body))
        if a.status != want:
            raise MbongoAdminError(a, what)
        return a.body

    def mtn_subscription(self, product: Product, partner: str | None) -> Step[str]:
        b = yield from self.call(
            "POST",
            "/_mbongo/mtn/subscriptions",
            201,
            "MTN subscription",
            _drop_none({"product": product, "partner": partner}),
        )
        return str(b["subscriptionKey"])

    def mtn_api_user(
        self,
        subscription_key: str,
        target_environment: str,
        provider_callback_host: str | None,
        auto_approve: bool | None,
    ) -> Step[MtnKeys]:
        b = yield from self.call(
            "POST",
            "/_mbongo/mtn/api-users",
            201,
            "MTN API user",
            _drop_none(
                {
                    "subscriptionKey": subscription_key,
                    "targetEnvironment": target_environment,
                    "providerCallbackHost": provider_callback_host,
                    "autoApprove": auto_approve,
                }
            ),
        )
        return MtnKeys(subscription_key, str(b["apiUser"]), str(b["apiKey"]))

    def mtn_keys(
        self,
        product: Product,
        target_environment: str,
        provider_callback_host: str | None,
        auto_approve: bool | None,
        partner: str | None,
    ) -> Step[MtnKeys]:
        sub = yield from self.mtn_subscription(product, partner)
        return (yield from self.mtn_api_user(sub, target_environment, provider_callback_host, auto_approve))

    def fund(self, operator: Operator, client: str, amount: int | str) -> Step[Balance]:
        b = yield from self.call(
            "POST",
            f"/_mbongo/{operator}/{enc(client)}/fund",
            200,
            f"{operator.upper()} fund",
            {"amount": str(amount)},
        )
        return _balance(b)

    def answer(self, operator: Operator, client: str, ref: str, verb: str) -> Step[None]:
        kind = {"mtn": "requests", "airtel": "payments", "pawapay": "deposits"}[operator]
        name = {"mtn": "MTN", "airtel": "Airtel", "pawapay": "pawaPay"}[operator]
        yield from self.call(
            "POST", f"/_mbongo/{operator}/{enc(client)}/{kind}/{enc(ref)}/{verb}", 204, f"{name} {verb}"
        )

    def airtel_app(
        self,
        name: str,
        callback_url: str | None,
        callback_key: str | None,
        pin: str | None,
        auto_approve: bool | None,
    ) -> Step[AirtelApp]:
        b = yield from self.call(
            "POST",
            "/_mbongo/airtel/apps",
            201,
            "Airtel app",
            _drop_none(
                {
                    "name": name,
                    "callbackUrl": callback_url,
                    "callbackKey": callback_key,
                    "pin": pin,
                    "autoApprove": auto_approve,
                }
            ),
        )
        return AirtelApp(str(b["clientId"]), str(b["clientSecret"]), str(b["pin"]))

    def pawapay_account(self, method: str, path: str, want: int, body: dict[str, Any]) -> Step[PawapayAccount]:
        b = yield from self.call(method, path, want, "pawaPay account", _drop_none(body))
        return PawapayAccount(
            str(b["id"]),
            str(b["token"]),
            str(b["name"]),
            str(b["callbackUrl"]),
            bool(b["signedCallbacks"]),
            bool(b["autoApprove"]),
            bool(b["off"]),
        )

    def pawapay_create(
        self, name: str, callback_url: str | None, signed_callbacks: bool | None, auto_approve: bool | None
    ) -> Step[PawapayAccount]:
        return (
            yield from self.pawapay_account(
                "POST",
                "/_mbongo/pawapay/accounts",
                201,
                {
                    "name": name,
                    "callbackUrl": callback_url,
                    "signedCallbacks": signed_callbacks,
                    "autoApprove": auto_approve,
                },
            )
        )

    def pawapay_update(
        self, account: str, signed_callbacks: bool | None, auto_approve: bool | None, off: bool | None
    ) -> Step[PawapayAccount]:
        return (
            yield from self.pawapay_account(
                "PATCH",
                f"/_mbongo/pawapay/accounts/{enc(account)}",
                200,
                {"signedCallbacks": signed_callbacks, "autoApprove": auto_approve, "off": off},
            )
        )

    def pawapay_fund(self, account: str, provider: str, amount: int | str) -> Step[Balance]:
        b = yield from self.call(
            "POST",
            f"/_mbongo/pawapay/{enc(account)}/fund",
            200,
            "pawaPay fund",
            {"provider": provider, "amount": str(amount)},
        )
        return _balance(b)

    def customer(
        self, operator: Wallet, phone: str, currency: str, balance: int | str | None, same_device_as: str | None
    ) -> Step[Customer]:
        b = yield from self.call(
            "POST",
            "/_mbongo/customers",
            201,
            "customer",
            _drop_none(
                {
                    "operator": operator,
                    "phone": phone,
                    "currency": currency,
                    "balance": None if balance is None else str(balance),
                    "sameDeviceAs": same_device_as,
                }
            ),
        )
        return Customer(b["operator"], b["phone"], b["currency"], str(b["balance"]), b.get("sameDeviceAs"))

    def add_rule(
        self,
        operator: Operator,
        fault: Fault,
        client: str | None,
        operation: str | None,
        phone: str | None,
        times: int | None,
        delay_seconds: float | None,
    ) -> Step[FaultRule]:
        b = yield from self.call(
            "POST",
            "/_mbongo/rules",
            201,
            "fault rule",
            _drop_none(
                {
                    "operator": operator,
                    "fault": fault,
                    "client": client,
                    "operation": operation,
                    "phone": phone,
                    "times": times,
                    "delaySeconds": delay_seconds,
                }
            ),
        )
        return _rule(b)

    def rules(self) -> Step[list[FaultRule]]:
        b = yield from self.call("GET", "/_mbongo/rules", 200, "fault rules")
        return [_rule(r) for r in b or []]

    def remove_rule(self, id: int) -> Step[None]:
        yield from self.call("DELETE", f"/_mbongo/rules/{id}", 204, "remove fault rule")

    def clear_rules(self) -> Step[None]:
        yield from self.call("DELETE", "/_mbongo/rules", 204, "clear fault rules")

    def start_run(self, operator: Operator | None, client: str | None) -> Step[Run]:
        b = yield from self.call(
            "POST", "/_mbongo/report/runs", 201, "report run", _drop_none({"operator": operator, "client": client})
        )
        return _run(b)

    def runs(self, operator: Operator | None, client: str | None) -> Step[list[Run]]:
        b = yield from self.call(
            "GET", f"/_mbongo/report/runs{_query(operator=operator, client=client)}", 200, "report runs"
        )
        return [_run(r) for r in b or []]

    def report(self, operator: Operator | None, client: str | None, run: int | None) -> Step[Report]:
        b = yield from self.call(
            "GET", f"/_mbongo/report{_query(operator=operator, client=client, run=run)}", 200, "report"
        )
        return _report(b)

    def expect_clean(
        self, operator: Operator | None, client: str | None, run: int | None, warnings: bool
    ) -> Step[Report]:
        r = yield from self.report(operator, client, run)
        bad = [f for c in r.clients for f in c.findings if f.severity == "error" or warnings]
        if bad:
            raise ReportError(r, bad)
        return r

    def phone_link(self, operator: Wallet, number: str, origin: str) -> Step[PhoneLink]:
        b = yield from self.call(
            "POST",
            "/_mbongo/phone-links",
            201,
            "phone link",
            {"operator": operator, "number": number, "origin": origin},
        )
        return PhoneLink(b["url"], b["origin"], b["expiresAt"])


class _MbongoMtn:
    def __init__(self, api: _Api, client: httpx.Client) -> None:
        self._api, self._c = api, client

    def create_subscription(self, product: Product, partner: str | None = None) -> str:
        """Returns the subscription key. Admin token only."""
        return run_sync(self._c, self._api.mtn_subscription(product, partner))

    def create_api_user(
        self,
        subscription_key: str,
        target_environment: Literal["sandbox", "mtncongo"] = "mtncongo",
        *,
        provider_callback_host: str | None = None,
        auto_approve: bool | None = None,
    ) -> MtnKeys:
        """Admin token only."""
        return run_sync(
            self._c, self._api.mtn_api_user(subscription_key, target_environment, provider_callback_host, auto_approve)
        )

    def create_keys(
        self,
        product: Product,
        *,
        target_environment: Literal["sandbox", "mtncongo"] = "mtncongo",
        provider_callback_host: str | None = None,
        auto_approve: bool | None = None,
        partner: str | None = None,
    ) -> MtnKeys:
        """A subscription and an API user in one go: the keys ``Mtn`` takes for one product. Admin token only."""
        return run_sync(
            self._c,
            self._api.mtn_keys(product, target_environment, provider_callback_host, auto_approve, partner),
        )

    def fund(self, api_user: str, amount: int | str) -> Balance:
        return run_sync(self._c, self._api.fund("mtn", api_user, amount))

    def approve(self, api_user: str, reference_id: str) -> None:
        run_sync(self._c, self._api.answer("mtn", api_user, reference_id, "approve"))

    def refuse(self, api_user: str, reference_id: str) -> None:
        run_sync(self._c, self._api.answer("mtn", api_user, reference_id, "refuse"))


class _MbongoAirtel:
    def __init__(self, api: _Api, client: httpx.Client) -> None:
        self._api, self._c = api, client

    def create_app(
        self,
        name: str,
        *,
        callback_url: str | None = None,
        callback_key: str | None = None,
        pin: str | None = None,
        auto_approve: bool | None = None,
    ) -> AirtelApp:
        """Admin token only."""
        return run_sync(self._c, self._api.airtel_app(name, callback_url, callback_key, pin, auto_approve))

    def fund(self, client_id: str, amount: int | str) -> Balance:
        return run_sync(self._c, self._api.fund("airtel", client_id, amount))

    def approve(self, client_id: str, transaction_id: str) -> None:
        run_sync(self._c, self._api.answer("airtel", client_id, transaction_id, "approve"))

    def refuse(self, client_id: str, transaction_id: str) -> None:
        run_sync(self._c, self._api.answer("airtel", client_id, transaction_id, "refuse"))


class _MbongoPawapay:
    def __init__(self, api: _Api, client: httpx.Client) -> None:
        self._api, self._c = api, client

    def create_account(
        self,
        name: str,
        *,
        callback_url: str | None = None,
        signed_callbacks: bool | None = None,
        auto_approve: bool | None = None,
    ) -> PawapayAccount:
        """Admin token only."""
        return run_sync(self._c, self._api.pawapay_create(name, callback_url, signed_callbacks, auto_approve))

    def update_account(
        self,
        account: str,
        *,
        signed_callbacks: bool | None = None,
        auto_approve: bool | None = None,
        off: bool | None = None,
    ) -> PawapayAccount:
        """Admin token only."""
        return run_sync(self._c, self._api.pawapay_update(account, signed_callbacks, auto_approve, off))

    def fund(self, account: str, provider: str, amount: int | str) -> Balance:
        return run_sync(self._c, self._api.pawapay_fund(account, provider, amount))

    def approve(self, account: str, deposit_id: str) -> None:
        run_sync(self._c, self._api.answer("pawapay", account, deposit_id, "approve"))

    def refuse(self, account: str, deposit_id: str) -> None:
        run_sync(self._c, self._api.answer("pawapay", account, deposit_id, "refuse"))


class _MbongoFaults:
    def __init__(self, api: _Api, client: httpx.Client) -> None:
        self._api, self._c = api, client

    def add(
        self,
        operator: Operator,
        fault: Fault,
        *,
        client: str | None = None,
        operation: str | None = None,
        phone: str | None = None,
        times: int | None = None,
        delay_seconds: float | None = None,
    ) -> FaultRule:
        """``times`` is 1 by default; 0 keeps the rule until removed."""
        return run_sync(self._c, self._api.add_rule(operator, fault, client, operation, phone, times, delay_seconds))

    def list(self) -> list[FaultRule]:
        return run_sync(self._c, self._api.rules())

    def remove(self, id: int) -> None:
        run_sync(self._c, self._api.remove_rule(id))

    def clear(self) -> None:
        """Every rule; with a workspace token, its own."""
        run_sync(self._c, self._api.clear_rules())


class _MbongoReport:
    def __init__(self, api: _Api, client: httpx.Client) -> None:
        self._api, self._c = api, client

    def start_run(self, *, operator: Operator | None = None, client: str | None = None) -> Run:
        """Later calls are reported apart from earlier ones. Without a client, for everyone (admin token only)."""
        return run_sync(self._c, self._api.start_run(operator, client))

    def runs(self, *, operator: Operator | None = None, client: str | None = None) -> list[Run]:
        return run_sync(self._c, self._api.runs(operator, client))

    def get(self, *, operator: Operator | None = None, client: str | None = None, run: int | None = None) -> Report:
        return run_sync(self._c, self._api.report(operator, client, run))

    def expect_clean(
        self,
        *,
        operator: Operator | None = None,
        client: str | None = None,
        run: int | None = None,
        warnings: bool = False,
    ) -> Report:
        """Raises a ``ReportError`` listing the findings when the report has errors, or warnings too with
        ``warnings=True``. Returns the report otherwise."""
        return run_sync(self._c, self._api.expect_clean(operator, client, run, warnings))


class Mbongo:
    """Mbongo's own API, for tests. ``url`` is Mbongo's URL, such as http://localhost:8080; ``token`` is
    MBONGO_ADMIN_TOKEN, or a workspace token on the demo."""

    def __init__(self, url: str, token: str, *, timeout: float = 30.0, http_client: httpx.Client | None = None) -> None:
        self._api = _Api(url, token)
        self._own = http_client is None
        self._client = http_client or httpx.Client(timeout=timeout)
        self.mtn = _MbongoMtn(self._api, self._client)
        self.airtel = _MbongoAirtel(self._api, self._client)
        self.pawapay = _MbongoPawapay(self._api, self._client)
        self.faults = _MbongoFaults(self._api, self._client)
        self.report = _MbongoReport(self._api, self._client)

    @property
    def url(self) -> str:
        return self._api.url

    def create_customer(
        self,
        operator: Wallet,
        phone: str,
        currency: Literal["XAF", "XOF", "EUR"],
        *,
        balance: int | str | None = None,
        same_device_as: str | None = None,
    ) -> Customer:
        """Opens a payer's wallet, with its phone. Admin token only."""
        return run_sync(self._client, self._api.customer(operator, phone, currency, balance, same_device_as))

    def phone_link(self, operator: Wallet, number: str, origin: str) -> PhoneLink:
        """A link to one number's payment prompts, for /_mbongo/embed.js on your page."""
        return run_sync(self._client, self._api.phone_link(operator, number, origin))

    def close(self) -> None:
        if self._own:
            self._client.close()

    def __enter__(self) -> Mbongo:
        return self

    def __exit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        self.close()


class _AsyncMbongoMtn:
    def __init__(self, api: _Api, client: httpx.AsyncClient) -> None:
        self._api, self._c = api, client

    async def create_subscription(self, product: Product, partner: str | None = None) -> str:
        return await run_async(self._c, self._api.mtn_subscription(product, partner))

    async def create_api_user(
        self,
        subscription_key: str,
        target_environment: Literal["sandbox", "mtncongo"] = "mtncongo",
        *,
        provider_callback_host: str | None = None,
        auto_approve: bool | None = None,
    ) -> MtnKeys:
        return await run_async(
            self._c, self._api.mtn_api_user(subscription_key, target_environment, provider_callback_host, auto_approve)
        )

    async def create_keys(
        self,
        product: Product,
        *,
        target_environment: Literal["sandbox", "mtncongo"] = "mtncongo",
        provider_callback_host: str | None = None,
        auto_approve: bool | None = None,
        partner: str | None = None,
    ) -> MtnKeys:
        return await run_async(
            self._c,
            self._api.mtn_keys(product, target_environment, provider_callback_host, auto_approve, partner),
        )

    async def fund(self, api_user: str, amount: int | str) -> Balance:
        return await run_async(self._c, self._api.fund("mtn", api_user, amount))

    async def approve(self, api_user: str, reference_id: str) -> None:
        await run_async(self._c, self._api.answer("mtn", api_user, reference_id, "approve"))

    async def refuse(self, api_user: str, reference_id: str) -> None:
        await run_async(self._c, self._api.answer("mtn", api_user, reference_id, "refuse"))


class _AsyncMbongoAirtel:
    def __init__(self, api: _Api, client: httpx.AsyncClient) -> None:
        self._api, self._c = api, client

    async def create_app(
        self,
        name: str,
        *,
        callback_url: str | None = None,
        callback_key: str | None = None,
        pin: str | None = None,
        auto_approve: bool | None = None,
    ) -> AirtelApp:
        return await run_async(self._c, self._api.airtel_app(name, callback_url, callback_key, pin, auto_approve))

    async def fund(self, client_id: str, amount: int | str) -> Balance:
        return await run_async(self._c, self._api.fund("airtel", client_id, amount))

    async def approve(self, client_id: str, transaction_id: str) -> None:
        await run_async(self._c, self._api.answer("airtel", client_id, transaction_id, "approve"))

    async def refuse(self, client_id: str, transaction_id: str) -> None:
        await run_async(self._c, self._api.answer("airtel", client_id, transaction_id, "refuse"))


class _AsyncMbongoPawapay:
    def __init__(self, api: _Api, client: httpx.AsyncClient) -> None:
        self._api, self._c = api, client

    async def create_account(
        self,
        name: str,
        *,
        callback_url: str | None = None,
        signed_callbacks: bool | None = None,
        auto_approve: bool | None = None,
    ) -> PawapayAccount:
        return await run_async(self._c, self._api.pawapay_create(name, callback_url, signed_callbacks, auto_approve))

    async def update_account(
        self,
        account: str,
        *,
        signed_callbacks: bool | None = None,
        auto_approve: bool | None = None,
        off: bool | None = None,
    ) -> PawapayAccount:
        return await run_async(self._c, self._api.pawapay_update(account, signed_callbacks, auto_approve, off))

    async def fund(self, account: str, provider: str, amount: int | str) -> Balance:
        return await run_async(self._c, self._api.pawapay_fund(account, provider, amount))

    async def approve(self, account: str, deposit_id: str) -> None:
        await run_async(self._c, self._api.answer("pawapay", account, deposit_id, "approve"))

    async def refuse(self, account: str, deposit_id: str) -> None:
        await run_async(self._c, self._api.answer("pawapay", account, deposit_id, "refuse"))


class _AsyncMbongoFaults:
    def __init__(self, api: _Api, client: httpx.AsyncClient) -> None:
        self._api, self._c = api, client

    async def add(
        self,
        operator: Operator,
        fault: Fault,
        *,
        client: str | None = None,
        operation: str | None = None,
        phone: str | None = None,
        times: int | None = None,
        delay_seconds: float | None = None,
    ) -> FaultRule:
        return await run_async(
            self._c, self._api.add_rule(operator, fault, client, operation, phone, times, delay_seconds)
        )

    async def list(self) -> list[FaultRule]:
        return await run_async(self._c, self._api.rules())

    async def remove(self, id: int) -> None:
        await run_async(self._c, self._api.remove_rule(id))

    async def clear(self) -> None:
        await run_async(self._c, self._api.clear_rules())


class _AsyncMbongoReport:
    def __init__(self, api: _Api, client: httpx.AsyncClient) -> None:
        self._api, self._c = api, client

    async def start_run(self, *, operator: Operator | None = None, client: str | None = None) -> Run:
        return await run_async(self._c, self._api.start_run(operator, client))

    async def runs(self, *, operator: Operator | None = None, client: str | None = None) -> list[Run]:
        return await run_async(self._c, self._api.runs(operator, client))

    async def get(
        self, *, operator: Operator | None = None, client: str | None = None, run: int | None = None
    ) -> Report:
        return await run_async(self._c, self._api.report(operator, client, run))

    async def expect_clean(
        self,
        *,
        operator: Operator | None = None,
        client: str | None = None,
        run: int | None = None,
        warnings: bool = False,
    ) -> Report:
        return await run_async(self._c, self._api.expect_clean(operator, client, run, warnings))


class AsyncMbongo:
    """As ``Mbongo``, awaited, on an ``httpx.AsyncClient``."""

    def __init__(
        self, url: str, token: str, *, timeout: float = 30.0, http_client: httpx.AsyncClient | None = None
    ) -> None:
        self._api = _Api(url, token)
        self._own = http_client is None
        self._client = http_client or httpx.AsyncClient(timeout=timeout)
        self.mtn = _AsyncMbongoMtn(self._api, self._client)
        self.airtel = _AsyncMbongoAirtel(self._api, self._client)
        self.pawapay = _AsyncMbongoPawapay(self._api, self._client)
        self.faults = _AsyncMbongoFaults(self._api, self._client)
        self.report = _AsyncMbongoReport(self._api, self._client)

    @property
    def url(self) -> str:
        return self._api.url

    async def create_customer(
        self,
        operator: Wallet,
        phone: str,
        currency: Literal["XAF", "XOF", "EUR"],
        *,
        balance: int | str | None = None,
        same_device_as: str | None = None,
    ) -> Customer:
        return await run_async(self._client, self._api.customer(operator, phone, currency, balance, same_device_as))

    async def phone_link(self, operator: Wallet, number: str, origin: str) -> PhoneLink:
        return await run_async(self._client, self._api.phone_link(operator, number, origin))

    async def aclose(self) -> None:
        if self._own:
            await self._client.aclose()

    async def __aenter__(self) -> AsyncMbongo:
        return self

    async def __aexit__(self, t: type[BaseException] | None, e: BaseException | None, tb: TracebackType | None) -> None:
        await self.aclose()
