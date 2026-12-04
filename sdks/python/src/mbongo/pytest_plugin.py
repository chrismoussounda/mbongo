"""The ``mbongo`` fixture: a client of Mbongo's own API, from MBONGO_URL and MBONGO_ADMIN_TOKEN.

A test that asks for it is skipped when either is unset.
"""

from __future__ import annotations

import os
from collections.abc import Iterator

import pytest

from .testing import Mbongo


@pytest.fixture
def mbongo() -> Iterator[Mbongo]:
    url, token = os.environ.get("MBONGO_URL"), os.environ.get("MBONGO_ADMIN_TOKEN")
    if not url or not token:
        pytest.skip("MBONGO_URL and MBONGO_ADMIN_TOKEN are not set")
    with Mbongo(url, token) as mb:
        yield mb
