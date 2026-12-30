"""Marks work done for a chat nobody has opened, so its log lines say what failed and nothing of the chat.
Also notes when Feishu limits a read: parts of a window that fail are left out of it without an error."""
import logging
from contextlib import contextmanager
from contextvars import ContextVar

_AHEAD = ContextVar("reading_ahead", default=False)
_LIMITS = ContextVar("rate_limits", default=None)
TOO_MANY_REQUESTS = 429


@contextmanager
def reading_ahead(on=True):
    token = _AHEAD.set(on)
    try:
        yield
    finally:
        _AHEAD.reset(token)


@contextmanager
def noting_limits():
    """The statuses with which Feishu limited this read, as a list that fills meanwhile."""
    limits = []
    token = _LIMITS.set(limits)
    try:
        yield limits
    finally:
        _LIMITS.reset(token)


def note_status(status):
    limits = _LIMITS.get()
    if status == TOO_MANY_REQUESTS and limits is not None:
        limits.append(status)


def carried(fn):
    """fn for another thread, marked as this one is; the rest of the context stays behind."""
    ahead, limits = _AHEAD.get(), _LIMITS.get()

    def run(*args):
        token = _LIMITS.set(limits)
        try:
            with reading_ahead(ahead):
                return fn(*args)
        finally:
            _LIMITS.reset(token)
    return run


class LogFilter(logging.Filter):
    """For the log's handler: an error's text can quote the chat, its type cannot."""

    def filter(self, record):
        if _AHEAD.get():
            args = record.args if isinstance(record.args, tuple) else ()
            kinds = [type(arg).__name__ for arg in args if isinstance(arg, BaseException)]
            if record.exc_info and record.exc_info[0]:
                kinds.append(record.exc_info[0].__name__)
            record.msg = "reading ahead: %s:%d %s"
            record.args = (record.module, record.lineno, " ".join(kinds))
            record.exc_info = record.exc_text = record.stack_info = None
        return True
