"""Reads of Feishu's gateway over connections that are kept for the next read.

Opening a chat takes several reads in a row, and a new connection costs each of
them another round trip or two. Only the commands listed here use these
connections: a send always opens its own and is never repeated.
"""
import threading
import time
from http.cookiejar import DefaultCookiePolicy

# Chats, their members, messages, threads, receipts, reactions and emoji. None of them changes anything.
READ_COMMANDS = {"8", "12", "24", "43", "44", "64", "142", "145", "5023", "8108", "8111"}
IDLE_MOST = 30  # seconds a connection may rest before it is closed instead of used
KEPT_MOST = 4

_lock = threading.Lock()
_kept = []  # (session, when it was last used), the newest last; each has one connection and one user at a time


def _new():
    import requests
    session = requests.Session()
    # The sign-in's cookies come with each request. What Feishu sets stays out of them.
    session.cookies.set_policy(DefaultCookiePolicy(allowed_domains=[]))
    return session


def _take():
    stale, session = [], None
    with _lock:
        while _kept and session is None:
            kept, used = _kept.pop()
            if time.monotonic() - used < IDLE_MOST:
                session = kept
            else:
                stale.append(kept)
    for old in stale:
        old.close()
    return session


def _give(session):
    with _lock:
        _kept.append((session, time.monotonic()))
        old = _kept.pop(0)[0] if len(_kept) > KEPT_MOST else None
    if old is not None:
        old.close()


def forget():
    """Closes what is kept: another account has signed in, or none."""
    with _lock:
        old = [session for session, _ in _kept]
        _kept.clear()
    for session in old:
        session.close()


def post(url, **kwargs):
    import requests
    session = _take()
    while True:
        reused, session = session is not None, session or _new()
        try:
            response = session.post(url, **kwargs)
        except BaseException as e:
            session.close()
            # The other side may close a resting connection just as it is used.
            # A timeout says nothing of the kind, nor does a new connection that fails.
            if reused and isinstance(e, requests.ConnectionError) and not isinstance(e, requests.Timeout):
                session = None
                continue
            raise
        _give(session)
        return response
