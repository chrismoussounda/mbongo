from __future__ import annotations

import json
from collections.abc import Callable
from dataclasses import dataclass, field
from typing import Any

import httpx
import pytest

from mbongo import MtnKeys

Reply = Callable[[httpx.Request], "httpx.Response | Exception"]

KEYS = MtnKeys("sub", "user", "key")


@pytest.fixture
def anyio_backend() -> str:
    return "asyncio"


@dataclass
class Fake:
    """Answers each request with the next reply, and keeps what was sent."""

    replies: list[Reply]
    seen: list[httpx.Request] = field(default_factory=list)

    def handle(self, req: httpx.Request) -> httpx.Response:
        self.seen.append(req)
        if not self.replies:
            raise AssertionError(f"unexpected call {req.method} {req.url}")
        r = self.replies.pop(0)(req)
        if isinstance(r, Exception):
            raise r
        return r

    def client(self) -> httpx.Client:
        return httpx.Client(transport=httpx.MockTransport(self.handle))

    def async_client(self) -> httpx.AsyncClient:
        return httpx.AsyncClient(transport=httpx.MockTransport(self.handle))

    def body(self, i: int) -> Any:
        return json.loads(self.seen[i].content)


def reply(status: int, body: Any = None) -> Reply:
    return lambda _: httpx.Response(status, content=b"" if body is None else json.dumps(body).encode())


def lost(req: httpx.Request) -> Exception:
    return httpx.ConnectError("connection reset", request=req)


TOKEN = reply(200, {"access_token": "t1", "token_type": "access_token", "expires_in": 3600})
