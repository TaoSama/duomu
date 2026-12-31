"""Marks work done for a chat nobody has opened, so its log lines say what failed and nothing of the chat.
Also notes when Feishu limits a read: parts of a window that fail are left out of it without an error.
The parts are asked for beside each other, and one after another for a while after a limit."""
import logging
import threading
import time
from contextlib import contextmanager
from contextvars import ContextVar, copy_context

import peer

_AHEAD = ContextVar("reading_ahead", default=False)
_LIMITS = ContextVar("rate_limits", default=None)
TOO_MANY_REQUESTS = 429
LIMITED_FOR = 300  # seconds of one after another
AT_ONCE = 3  # requests of one opening, whatever they are for; one that nobody waits for makes them one by one
_limited_until = 0
_sign_ins = 0
_READ = ContextVar("read", default=None)


class _Read:
    """One read of a chat: whose it is, what it has under way, and the connections it used."""

    def __init__(self):
        self.sign_in = _sign_ins
        self.most = 1 if _AHEAD.get() else AT_ONCE
        self.lock = threading.Condition()
        self.helpers = self.requests = 0
        self.futures, self.idle, self.ended = [], [], False

    def at_once(self):
        return 1 if time.monotonic() < _limited_until else self.most

    def take(self):
        with self.lock:
            return self.idle.pop() if self.idle else None

    def give(self, session):
        with self.lock:
            if not self.ended and self.sign_in == _sign_ins:
                self.idle.append(session)
                return
        session.close()

    def awaited(self):
        """Someone opened the chat meanwhile: what is left need not go one by one."""
        with self.lock:
            self.most = AT_ONCE
            self.lock.notify_all()

    def end(self):
        with self.lock:
            self.ended, idle, self.idle = True, self.idle, []
        for future in self.futures:
            future.cancel()  # one that failed waits for none of them
        for session in idle:
            session.close()


def current():
    return _READ.get()


def signed_in_anew():
    """Called before another account, or none, takes the place of the one signed in."""
    global _sign_ins
    _sign_ins += 1


def same_sign_in():
    """Raises for a read that began under an earlier sign-in: it asks for nothing more and stores nothing."""
    read = _READ.get()
    if read is not None and read.sign_in != _sign_ins:
        raise peer.Error("not_signed_in", "飞书账号已切换，请重新打开会话")


@contextmanager
def one_read():
    """Everything asked for in here, in other threads as well, is one read. One inside another is part of it."""
    if _READ.get() is not None:
        yield
        return
    read = _Read()
    token = _READ.set(read)
    try:
        yield
    finally:
        _READ.reset(token)
        read.end()


@contextmanager
def asking():
    """Around each request to Feishu: it waits while its read has as many under way as it may."""
    read = _READ.get()
    if read is None:
        yield
        return
    with read.lock:
        while read.requests >= read.at_once():
            read.lock.wait(1)  # nobody tells when the time after a limit is over
        read.requests += 1
    try:
        same_sign_in()
        yield
    finally:
        with read.lock:
            read.requests -= 1
            read.lock.notify_all()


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
    global _limited_until
    if status != TOO_MANY_REQUESTS:
        return
    _limited_until = time.monotonic() + LIMITED_FOR
    if (limits := _LIMITS.get()) is not None:
        limits.append(status)


def beside(pool, fn, *args, **kwargs):
    """A function that returns fn's result: under way in the pool already, or made when it is called."""
    return under_way(pool, fn, *args, **kwargs) or (lambda: fn(*args, **kwargs))


def under_way(pool, fn, *args, **kwargs):
    """A function that returns the result of fn, which the pool has begun; None without room for it.
    The read's own thread makes requests too, so there is one helper less than it may have under way."""
    read = _READ.get()
    if read is None:
        return None
    with read.lock:
        if read.helpers >= read.at_once() - 1:
            return None
        read.helpers += 1

    def run():
        try:
            return fn(*args, **kwargs)
        finally:
            with read.lock:
                read.helpers -= 1
    future = pool.submit(copy_context().run, run)
    read.futures.append(future)
    return future.result


def carried(fn):
    """fn for another thread, marked as this one is; the rest of the context stays behind."""
    ahead, limits, read = _AHEAD.get(), _LIMITS.get(), _READ.get()

    def run(*args):
        token, reading = _LIMITS.set(limits), _READ.set(read)
        try:
            with reading_ahead(ahead):
                return fn(*args)
        finally:
            _LIMITS.reset(token)
            _READ.reset(reading)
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
