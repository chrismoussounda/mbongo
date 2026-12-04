from __future__ import annotations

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
