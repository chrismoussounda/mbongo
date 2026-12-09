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


class PawapayError(Exception):
    """An answer from pawaPay that is not a success. ``code`` is pawaPay's failureCode when it sent one. ``id`` is the
    deposit_id, payout_id or refund_id sent, when the call sent one; ``ids`` lists every payout_id of a bulk payout."""

    def __init__(self, answer: Answer, what: str, ids: str | list[str] | None = None) -> None:
        reason = get(answer.body, "failureReason")
        self.status = answer.status
        self.code: str | None = text_of(get(reason, "failureCode"))
        self.body: Any = answer.body
        self.ids: list[str] = [ids] if isinstance(ids, str) else list(ids or [])
        self.id: str | None = self.ids[0] if self.ids else None
        message = text_of(get(reason, "failureMessage")) or answer.text[:200]
        super().__init__(
            f"{what}: HTTP {answer.status}"
            + (f" {self.code}" if self.code else "")
            + (f": {message}" if message else "")
        )

    @property
    def outcome_unknown(self) -> bool:
        """True when the deposit, payout or refund may exist: a 5xx (pawaPay's UNKNOWN_ERROR), a 408 (a proxy may
        answer it after pawaPay took it) or an answer with no status to read.
        Ask its status, or send it again with the same id (pawaPay ignores a duplicate); never under a new one."""
        return (
            self.status >= 500
            or self.status == 408
            or self.code == "UNKNOWN_ERROR"
            or (self.status == 200 and get(self.body, "status") is None)
        )


class PawapayDuplicateError(PawapayError):
    """pawaPay already has a deposit, payout or refund with this id (DUPLICATE_IGNORED): it was not sent twice. Ask
    its status."""

    def __init__(self, answer: Answer, what: str, id: str) -> None:
        super().__init__(answer, what, id)


class PawapayNoAnswerError(Exception):
    """No answer came back (timeout or network error). The deposit, payout or refund may exist: ask its status, or
    send it again with the same id. A bulk payout lists every payout_id it sent in ``ids``."""

    def __init__(self, ids: str | list[str]) -> None:
        self.ids: list[str] = [ids] if isinstance(ids, str) else list(ids)
        self.id: str = self.ids[0] if self.ids else ""
        super().__init__(
            f"no answer from pawaPay for {', '.join(self.ids)}; ask its status or send it again with the same id"
        )

    @property
    def outcome_unknown(self) -> bool:
        return True
