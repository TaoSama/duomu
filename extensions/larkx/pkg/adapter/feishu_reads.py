"""Reads of Feishu's gateway over the connections of the chat being read.

Opening a chat takes several reads in a row, and a new connection costs each of
them another round trip or two. The commands listed here use the connections of
their read (read_ahead.one_read) and leave them to its next request; they are
closed with it. A send always opens its own and is never repeated.
"""
import time
from http.client import RemoteDisconnected
from http.cookiejar import DefaultCookiePolicy

import read_ahead

# Chats, their members, messages, threads, receipts, reactions and emoji. None of them changes anything.
READ_COMMANDS = {"8", "12", "24", "43", "44", "64", "142", "145", "5023", "8108", "8111"}
WAIT_MOST = 12  # seconds for one read and its second try; the hub waits no longer (inboxOpenWait)


def _new():
    import requests
    session = requests.Session()
    # The sign-in's cookies come with each request. What Feishu sets stays out of them.
    session.cookies.set_policy(DefaultCookiePolicy(allowed_domains=[]))
    return session


def _unanswered(error):
    """The connection was closed before a single byte of the answer, as an idle one may be just when it is used."""
    cause = error.args[0] if error.args else None
    return any(isinstance(arg, RemoteDisconnected) for arg in getattr(cause, "args", ()))


def post(url, *, timeout=WAIT_MOST, **kwargs):
    import requests
    read = read_ahead.current()
    if read is None:
        return requests.post(url, timeout=timeout, **kwargs)
    timeout = min(timeout, WAIT_MOST)
    until = time.monotonic() + timeout
    session = read.take()
    reused, session = session is not None, session or _new()
    try:
        response = session.post(url, timeout=timeout, **kwargs)
    except BaseException as e:
        session.close()
        left = until - time.monotonic()
        if not (reused and left > 0 and isinstance(e, requests.ConnectionError) and _unanswered(e)):
            raise
        read_ahead.same_sign_in()
        session = _new()
        try:
            response = session.post(url, timeout=left, **kwargs)
        except BaseException:
            session.close()
            raise
    read.give(session)
    return response
