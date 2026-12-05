from __future__ import annotations

import re
from typing import Any

from ._core import Answer, get, text_of


class MtnError(Exception):
    """An answer from MTN that is not a success. ``code`` is MTN's own code when it sent one."""

    def __init__(self, answer: Answer, what: str, *, never_sent: bool = False) -> None:
        self.status = answer.status
        self._never_sent = never_sent
        self.code: str | None = text_of(get(answer.body, "code")) or text_of(get(answer.body, "error"))
        self.body: Any = answer.body
        message = text_of(get(answer.body, "message")) or answer.text[:200]
        super().__init__(
            f"{what}: HTTP {answer.status}"
            + (f" {self.code}" if self.code else "")
            + (f": {message}" if message else "")
        )

    @property
    def outcome_unknown(self) -> bool:
        """True when the call may have reached MTN: a 5xx, except from the token call, which comes before
        anything is sent. Ask the status with the same reference instead of sending it again under a new one."""
        return not self._never_sent and self.status >= 500


class MtnDuplicateError(MtnError):
    """The reference was used before: the payment exists. Ask its status instead of sending it again."""


class MtnNoAnswerError(Exception):
    """No answer came back, or none that could be read (timeout, network or decoding error). The payment may
    exist: ask its status."""

    def __init__(self, reference_id: str) -> None:
        super().__init__(f"no answer from MTN for {reference_id}; ask its status before trying again")
        self.reference_id = reference_id

    @property
    def outcome_unknown(self) -> bool:
        return True


class AirtelError(Exception):
    """An answer from Airtel that is not a success. ``code`` is Airtel's response code (DP…, ROUTER…) when it
    sent one."""

    def __init__(self, answer: Answer, what: str, *, never_sent: bool = False) -> None:
        st = get(answer.body, "status")
        self.status = answer.status
        self._never_sent = never_sent
        self.code: str | None = (
            text_of(get(st, "response_code")) or text_of(get(st, "result_code")) or text_of(get(answer.body, "error"))
        )
        self.body: Any = answer.body
        message = text_of(get(st, "message")) or text_of(get(answer.body, "error_description")) or answer.text[:200]
        super().__init__(
            f"{what}: HTTP {answer.status}"
            + (f" {self.code}" if self.code else "")
            + (f": {message}" if message else "")
        )

    @property
    def outcome_unknown(self) -> bool:
        """True when the call may have gone through: a 5xx or 408, an ambiguous code (DP…00), ROUTER117
        (timeout), or an HTTP 200 with no code to read. Never for a call that sends no payment, such as the
        token, the key fetch or a lookup. Ask the status with the same id instead of sending it under a new one."""
        if self._never_sent:
            return False
        c = self.code or ""
        return (
            self.status >= 500
            or self.status == 408
            or re.fullmatch(r"DP\d{9}00", c) is not None
            or c == "ROUTER117"
            or (self.status == 200 and c == "")
        )


class AirtelDuplicateError(AirtelError):
    """The transaction id was used before (code …011 of disbursements, cash-in and cash-out): the payment exists.
    Ask its status. Airtel's docs give no such code for collections: a reused collection id comes back as a plain
    ``AirtelError``, so ask ``get_payment`` for that id before anything else."""

    @staticmethod
    def matches(answer: Answer) -> bool:
        code = get(get(answer.body, "status"), "response_code")
        return isinstance(code, str) and re.fullmatch(r"DP0(09|10)00001011", code) is not None


class AirtelNoAnswerError(Exception):
    """No answer came back (timeout or network error). The payment may exist: ask its status. An answer that came
    but can't be read is an ``AirtelError`` whose ``outcome_unknown`` is true."""

    def __init__(self, id: str, advice: str | None = None) -> None:
        super().__init__(f"no answer from Airtel for {id}; {advice or 'ask its status before trying again'}")
        self.id = id

    @property
    def outcome_unknown(self) -> bool:
        return True
