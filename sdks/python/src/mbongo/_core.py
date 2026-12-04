"""One implementation of every call, run by a sync and an async driver.

Each operation is a generator: it yields a Request (or a Sleep) and gets back an Answer, so the logic
(tokens, retries, waiting) is written once for both Mtn and AsyncMtn.
"""

from __future__ import annotations

import json
import time
from collections.abc import Generator
from dataclasses import dataclass, field
from typing import Any, Literal, TypeVar

import anyio
import httpx

Mode = Literal["mock", "sandbox", "live"]
MODES = ("mock", "sandbox", "live")

T = TypeVar("T")


@dataclass(frozen=True)
class Request:
    method: str
    url: str
    headers: dict[str, str] = field(default_factory=dict)
    json: Any = None


@dataclass(frozen=True)
class Sleep:
    seconds: float


@dataclass(frozen=True)
class Answer:
    status: int
    body: Any
    text: str


Step = Generator["Request | Sleep", "Answer | None", T]


def _build(r: Request) -> tuple[dict[str, str], bytes | None]:
    headers = {"Accept": "application/json", **r.headers}
    if r.json is not None:
        headers["Content-Type"] = "application/json"
        return headers, json.dumps(r.json).encode()
    if r.method == "POST":
        # MTN answers 411 Length Required to a POST without a body.
        return headers, b""
    return headers, None


def _answer(status: int, text: str) -> Answer:
    body: Any = None
    if text.strip():
        try:
            body = json.loads(text)
        except ValueError:
            body = None
    return Answer(status, body, text)


def run_sync(client: httpx.Client, gen: Step[T]) -> T:
    try:
        step = next(gen)
        while True:
            if isinstance(step, Sleep):
                time.sleep(step.seconds)
                step = gen.send(None)
                continue
            headers, content = _build(step)
            try:
                res = client.request(step.method, step.url, headers=headers, content=content)
            except httpx.TransportError as e:
                step = gen.throw(e)
                continue
            step = gen.send(_answer(res.status_code, res.text))
    except StopIteration as done:
        return done.value  # type: ignore[no-any-return]


async def run_async(client: httpx.AsyncClient, gen: Step[T]) -> T:
    try:
        step = next(gen)
        while True:
            if isinstance(step, Sleep):
                await anyio.sleep(step.seconds)
                step = gen.send(None)
                continue
            headers, content = _build(step)
            try:
                res = await client.request(step.method, step.url, headers=headers, content=content)
            except httpx.TransportError as e:
                step = gen.throw(e)
                continue
            step = gen.send(_answer(res.status_code, res.text))
    except StopIteration as done:
        return done.value  # type: ignore[no-any-return]


def call(r: Request) -> Step[Answer]:
    a = yield r
    assert a is not None
    return a


def sleep(seconds: float) -> Step[None]:
    yield Sleep(seconds)


def get(body: Any, key: str) -> Any:
    return body.get(key) if isinstance(body, dict) else None


def text_of(v: Any) -> str | None:
    return v if isinstance(v, str) and v != "" else None
