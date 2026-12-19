"""Persist and retry incoming messages while the hub is away."""
import json
import logging
import os
from pathlib import Path
import sqlite3
import time

import peer

log = logging.getLogger("larkx")
PENDING_KEEP = 86400
PENDING_MOST = 500
PENDING_WAITS = (2, 5, 10, 30)  # seconds between flush retries while the hub is away
TIMEOUT_WAITS = (5, 10, 20, 30)  # seconds between retries after a channel.receive timeout
# "closed" is the host tearing down the extension pipe (node restart or
# self-update): the call did not reach the hub, so the message stays on disk
# and is replayed by the next extension process; channel.receive is idempotent
# by Feishu message id on the hub side.
RETRYABLE_RECEIVE = ("hub_unavailable", "timeout", "closed")


class PendingMessages:
    # Undelivered incoming messages, by id: kept on disk while the hub is away.

    def _read_legacy_pending(self, path):
        try:
            with path.open(encoding="utf-8") as f:
                raw = json.load(f)
        except FileNotFoundError:
            return {}
        except ValueError:
            log.warning("pending.json is damaged; starting it over")
            return {}
        if not isinstance(raw, dict):
            return {}
        old = time.time() - PENDING_KEEP
        return {k: v for k, v in raw.items()
                if isinstance(v, dict) and isinstance(v.get("message"), dict)
                and isinstance(v.get("at"), (int, float)) and v["at"] > old}

    def _pending_db_locked(self):
        if self.pending_db is not None:
            return self.pending_db
        path = Path(self.data) / "pending.sqlite3"
        os.close(os.open(path, os.O_WRONLY | os.O_CREAT, 0o600))
        db = sqlite3.connect(path, check_same_thread=False)
        legacy_path = path.with_name("pending.json")
        try:
            db.execute("PRAGMA secure_delete = ON")
            db.execute("PRAGMA synchronous = EXTRA")
            if db.execute("PRAGMA user_version").fetchone()[0] == 0:
                legacy = self._read_legacy_pending(legacy_path)
                with db:
                    db.execute("BEGIN")
                    db.execute("""CREATE TABLE pending (
                        position INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE,
                        at REAL NOT NULL, message TEXT NOT NULL
                    )""")
                    db.execute("CREATE INDEX pending_by_age ON pending (at)")
                    db.executemany(
                        "INSERT INTO pending (id, at, message) VALUES (?, ?, ?)",
                        ((mid, rec["at"], json.dumps(rec["message"], ensure_ascii=False))
                         for mid, rec in list(legacy.items())[-PENDING_MOST:]),
                    )
                    # Record migration in the same commit so a restart before unlink cannot reimport rows.
                    db.execute("PRAGMA user_version = 1")
        except (OSError, sqlite3.Error):
            db.close()
            raise
        try:
            legacy_path.unlink(missing_ok=True)
        except OSError as e:
            log.warning("removing migrated pending.json: %s", e)
        self.pending_db = db
        return db

    def _read_pending(self):
        try:
            with self.pending_mu, self._pending_db_locked() as db:
                db.execute("DELETE FROM pending WHERE at <= ?", (time.time() - PENDING_KEEP,))
                rows = db.execute("SELECT id, at, message FROM pending ORDER BY position")
                return {mid: {"at": at, "message": json.loads(message)} for mid, at, message in rows}
        except (OSError, sqlite3.Error, ValueError) as e:
            log.error("loading pending messages: %s", e)
            raise peer.Error("not_ready", "暂时无法读取飞书待补投消息") from e

    @staticmethod
    def _expire_pending(db, now):
        cutoff = (now - PENDING_KEEP,)
        expired = {mid for mid, in db.execute("SELECT id FROM pending WHERE at <= ?", cutoff)}
        if expired:
            db.execute("DELETE FROM pending WHERE at <= ?", cutoff)
        return expired

    def _clear_pending(self):
        with self.pending_mu:
            self.pending.clear()
            self.pending_retry_at = 0.0
            self.pending_retry_reason = ""
            if not self.data:
                return
            try:
                with self._pending_db_locked() as db:
                    db.execute("DELETE FROM pending")
            except (OSError, sqlite3.Error) as e:
                log.error("clearing pending messages: %s", e)

    def _queue_pending(self, m, stop=None, *, delay=0.0, reason=""):
        mid = m.get("id") or ""
        if not mid:
            return False
        source = (m.get("doc") or {}).get("source") or {}
        if source.get("account"):
            mid = source["account"] + ":" + mid
        try:
            with self.pending_mu:
                if stop is not None and stop.is_set():
                    return False
                was_empty = not self.pending
                prev = self.pending.get(mid)
                if prev and not prev["message"].get("updated") and m.get("updated"):
                    m = dict(m)
                    m.pop("updated", None)
                now = time.time()
                with self._pending_db_locked() as db:
                    db.execute(
                        """INSERT INTO pending (id, at, message) VALUES (?, ?, ?)
                           ON CONFLICT(id) DO UPDATE SET at = excluded.at, message = excluded.message""",
                        (mid, now, json.dumps(m, ensure_ascii=False)),
                    )
                    removed = self._expire_pending(db, now)
                    if prev is None and len(self.pending) - len(removed) >= PENDING_MOST:
                        oldest, = db.execute("SELECT id FROM pending ORDER BY position LIMIT 1").fetchone()
                        db.execute("DELETE FROM pending WHERE id = ?", (oldest,))
                        removed.add(oldest)
                for key in removed:
                    del self.pending[key]
                self.pending[mid] = {"at": now, "message": m}
                if delay > 0:
                    deadline = time.monotonic() + delay
                    if deadline > getattr(self, "pending_retry_at", 0.0):
                        self.pending_retry_at = deadline
                    if reason and (was_empty or reason == "timeout"):
                        self.pending_retry_reason = reason
        except (OSError, sqlite3.Error) as e:
            log.error("saving pending message: %s", e)
            return False
        if was_empty:
            self.pending_wake.set()
        return True

    def _has_pending(self):
        with self.pending_mu:
            return bool(self.pending)

    def _wake_pending(self):
        with self.pending_mu:
            if not self.pending:
                return
            # A host RPC proves the hub is reachable (clearing hub_unavailable
            # backoff), but a channel.receive timeout means the link is busy,
            # so routine status/read polls must not cut short timeout backoff.
            if getattr(self, "pending_retry_reason", "") == "timeout":
                return
            self.pending_retry_at = 0.0
            self.pending_retry_reason = ""
        self.pending_wake.set()

    def _flush_pending(self):
        self._last_flush_error = ""
        try:
            with self.pending_mu:
                with self._pending_db_locked() as db:
                    expired = self._expire_pending(db, time.time())
                for mid in expired:
                    del self.pending[mid]
                items = list(self.pending.items())
        except (OSError, sqlite3.Error) as e:
            log.error("expiring pending messages: %s", e)
            return False
        finished = []
        ok = True
        for mid, rec in items:
            with self.pending_mu:
                if self.pending.get(mid) is not rec:
                    continue
            if rec["at"] <= time.time() - PENDING_KEEP:
                finished.append((mid, rec))
                continue
            if self.peer.closed.is_set():
                ok = False
                break
            try:
                self.peer.call("channel.receive", {"contribution": self.contribution, "message": rec["message"]})
            except peer.Error as e:
                if e.code in RETRYABLE_RECEIVE:
                    log.warning("retrying message %s: %s", mid, e.message)
                    self._last_flush_error = e.code
                    ok = False
                    break
                log.warning("dropping message %s: %s", mid, e.message)
            finished.append((mid, rec))
        if finished:
            try:
                with self.pending_mu:
                    removed = [mid for mid, rec in finished if self.pending.get(mid) is rec]
                    with self._pending_db_locked() as db:
                        db.executemany("DELETE FROM pending WHERE id = ?", ((mid,) for mid in removed))
                    for mid in removed:
                        del self.pending[mid]
            except (OSError, sqlite3.Error) as e:
                log.error("deleting pending messages: %s", e)
                return False
        return ok

    def _flush_loop(self):
        tries = 0
        while not self.peer.closed.is_set():
            self.pending_wake.clear()
            with self.pending_mu:
                has_pending = bool(self.pending)
                if not has_pending:
                    self.pending_retry_at = 0.0
                    self.pending_retry_reason = ""
                    retry_at = 0.0
                    retry_reason = ""
                else:
                    retry_at = getattr(self, "pending_retry_at", 0.0)
                    retry_reason = getattr(self, "pending_retry_reason", "")
            if not has_pending:
                tries = 0
                self.pending_wake.wait()
                continue
            rem = retry_at - time.monotonic()
            if rem > 0:
                if self.pending_wake.wait(rem):
                    with self.pending_mu:
                        if getattr(self, "pending_retry_at", 0.0) <= time.monotonic():
                            tries = 0
                continue
            if self._flush_pending():
                tries = 0
                with self.pending_mu:
                    if not self.pending or getattr(self, "pending_retry_at", 0.0) <= time.monotonic():
                        self.pending_retry_at = 0.0
                        self.pending_retry_reason = ""
                continue
            reason = getattr(self, "_last_flush_error", "") or retry_reason
            waits = TIMEOUT_WAITS if reason == "timeout" else PENDING_WAITS
            if reason == "timeout" and retry_reason == "timeout" and tries == 0:
                tries = 1  # initial enqueue already waited TIMEOUT_WAITS[0]
            wait = waits[tries] if tries < len(waits) else waits[-1]
            tries += 1
            with self.pending_mu:
                deadline = time.monotonic() + wait
                if deadline > getattr(self, "pending_retry_at", 0.0):
                    self.pending_retry_at = deadline
                self.pending_retry_reason = reason
