"""What a message looked like before it was recalled, kept on this computer only.

Used by the 「显示已撤回的消息」 switch: Feishu returns a recalled message
without its content, so the view is saved while it is still readable. Rows are
keyed by the signed-in account; the hub never receives them except as the
response of a history read.
"""
import json
import logging
import os
import sqlite3
import threading
import time
from pathlib import Path

FILE = "recall.sqlite3"
KEEP = 7 * 86400
MOST = 5000
PRUNE_EVERY = 200  # writes between two prunes

log = logging.getLogger("larkx")


def remove(data_dir):
    """Delete the cache when the switch is off, so no original stays behind."""
    for suffix in ("", "-journal", "-wal", "-shm"):
        try:
            os.remove(Path(data_dir) / (FILE + suffix))
        except FileNotFoundError:
            pass


class RecallCache:
    def __init__(self, data_dir):
        path = Path(data_dir) / FILE
        os.close(os.open(path, os.O_WRONLY | os.O_CREAT, 0o600))
        self.lock = threading.Lock()
        self.writes = 0
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.db.execute("PRAGMA secure_delete = ON")
        with self.db:
            self.db.execute("""CREATE TABLE IF NOT EXISTS seen (
                account TEXT NOT NULL, id TEXT NOT NULL, at REAL NOT NULL, view TEXT NOT NULL,
                PRIMARY KEY (account, id))""")
            self.db.execute("CREATE INDEX IF NOT EXISTS seen_by_age ON seen (at)")
        self.prune()

    def put(self, account, mid, view):
        if not account or not mid or not view:
            return
        data = json.dumps(view, ensure_ascii=False)
        # A full disk or damaged file costs only the recalled original, never the message.
        try:
            with self.lock, self.db:
                self.db.execute("""INSERT INTO seen (account, id, at, view) VALUES (?, ?, ?, ?)
                    ON CONFLICT (account, id) DO UPDATE SET view = excluded.view WHERE view != excluded.view""",
                                (account, mid, time.time(), data))
                self.writes += 1
                if self.writes % PRUNE_EVERY == 0:
                    self._prune_locked()
        except sqlite3.Error as e:
            log.warning("recall cache write %s: %s", mid, e)

    def get(self, account, mid):
        try:
            with self.lock:
                row = self.db.execute("SELECT view FROM seen WHERE account = ? AND id = ? AND at > ?",
                                      (account, mid, time.time() - KEEP)).fetchone()
        except sqlite3.Error as e:
            log.warning("recall cache read %s: %s", mid, e)
            return None
        if not row:
            return None
        try:
            return json.loads(row[0])
        except ValueError:
            log.warning("recall cache row %s is damaged", mid)
            return None

    def prune(self):
        with self.lock, self.db:
            self._prune_locked()

    def _prune_locked(self):
        self.db.execute("DELETE FROM seen WHERE at <= ?", (time.time() - KEEP,))
        self.db.execute("""DELETE FROM seen WHERE rowid IN (
            SELECT rowid FROM seen ORDER BY at DESC LIMIT -1 OFFSET ?)""", (MOST,))
