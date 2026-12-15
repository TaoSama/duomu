"""Bounded, account-scoped SQLite cache of pre-recall Feishu message originals."""
import logging
import os
import sqlite3
import threading
import time

import message_view

log = logging.getLogger("larkx")

RECALLED_TEXT = "撤回了一条消息"
RECALLED_SUFFIX = "（已撤回）"
CACHE_FILE = "recall_cache.sqlite3"
MAX_ROWS = 5000
TTL_SECONDS = 14 * 86400
MAX_TEXT_CHARS = 4000
PRUNE_EVERY = 100
PRUNE_INTERVAL = 3600


def format_file_size(size):
    try:
        n = int(size)
    except (TypeError, ValueError):
        return ""
    if n <= 0:
        return ""
    if n >= 1048576:
        return f"{n / 1048576:.1f} MB"
    if n >= 1024:
        return f"{n / 1024:.1f} KB"
    return f"{n} B"


def format_file_summary(name, size=None):
    clean = str(name or "").strip()
    size_text = format_file_size(size)
    parts = [p for p in (clean, size_text) if p]
    return "[文件] " + " · ".join(parts) if parts else "[文件]"


def recall_summary(msg, text="", view=None, preview=""):
    """Build (orig_kind, orig_text) for caching before a message is recalled."""
    mtype = msg.get("msg_type")
    if mtype == message_view.SYSTEM:
        return "", ""
    data = msg.get("content_data") or {}
    if mtype == message_view.IMAGE:
        return "image", "[图片]"
    if mtype == message_view.STICKER:
        return "image", "[表情包]"
    if mtype == message_view.FILE:
        return "file", format_file_summary(data.get("name"), data.get("size"))
    if mtype in (message_view.TEXT, message_view.POST):
        body = (text or "").strip()
        title = str(data.get("title") or "").strip()
        if title and body.startswith(f"**{title}**\n"):
            body = f"{title}\n{body[len(title) + 5:]}"
        elif title and body == f"**{title}**":
            body = title
        body = body or (preview or "").strip()
        return ("text", body) if body else ("", "")
    summary = (preview or text or "").strip()
    if not summary and isinstance(view, dict):
        summary = str(view.get("title") or view.get("subtitle") or "").strip()
    return ("card", summary) if summary else ("", "")


def recalled_view(original="", orig_kind=""):
    if original:
        return dict(
            kind="recalled",
            tone="cached",
            subtitle=orig_kind or "text",
            nodes=[message_view.node("text", original)],
        )
    return dict(kind="recalled", nodes=[message_view.node("text", RECALLED_TEXT)])


class RecallCache:
    """Thread-safe persistent cache of pre-recall message summaries.

    Every read/write requires an active signed-in account and matches the
    monotonic session generation, so delayed writes from a prior session cannot
    repopulate the cache after logout or account switch. All SQLite and
    filesystem errors degrade cleanly to cache misses or skipped writes.
    """

    def __init__(self, data_dir="", *, max_rows=MAX_ROWS, ttl_seconds=TTL_SECONDS,
                 prune_interval=PRUNE_INTERVAL):
        self._data_dir = data_dir or ""
        self._max_rows = max(1, int(max_rows))
        self._ttl = max(1, int(ttl_seconds))
        self._prune_interval = max(1, int(prune_interval))
        self._lock = threading.Lock()
        self._conn = None
        self._account = ""
        self._gen = 0
        self._next_gen = 0
        self._writes = 0
        self._last_prune = 0

    @property
    def path(self):
        return os.path.join(self._data_dir, CACHE_FILE) if self._data_dir else ""

    def current_gen(self):
        with self._lock:
            return self._gen if self._account else 0

    def set_account(self, account):
        account = str(account or "")
        with self._lock:
            if not account:
                self._account = ""
                self._gen = 0
                return 0
            if self._account != account:
                if self._account:
                    self._clear_locked()
                self._next_gen += 1
                self._gen = self._next_gen
                self._account = account
            elif self._gen == 0:
                self._next_gen += 1
                self._gen = self._next_gen
            if self._conn is not None:
                try:
                    self._sync_account_locked(self._conn)
                    self._conn.commit()
                except (sqlite3.Error, OSError) as e:
                    log.warning("recall cache account sync: %s", e)
                    self._reset_on_error_locked()
            return self._gen

    def _open_locked(self, now):
        if self._conn is not None:
            return self._conn
        path = self.path
        if path:
            os.makedirs(os.path.dirname(path), exist_ok=True)
            if not os.path.exists(path):
                fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
                os.close(fd)
            else:
                try:
                    os.chmod(path, 0o600)
                except OSError:
                    pass
        try:
            conn = self._connect_and_init(path or ":memory:", now)
        except sqlite3.DatabaseError as e:
            if not path:
                raise
            log.warning("recall cache damaged, recreating: %s", e)
            self._unlink_files_locked()
            fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
            os.close(fd)
            conn = self._connect_and_init(path, now)
        self._conn = conn
        return conn

    def _connect_and_init(self, target, now):
        conn = sqlite3.connect(target, check_same_thread=False)
        try:
            conn.execute("PRAGMA journal_mode=DELETE")
            conn.execute("PRAGMA synchronous=NORMAL")
            conn.execute(
                "CREATE TABLE IF NOT EXISTS recall_meta ("
                "  key TEXT PRIMARY KEY,"
                "  value TEXT NOT NULL"
                ")"
            )
            conn.execute(
                "CREATE TABLE IF NOT EXISTS recall_cache ("
                "  mid TEXT PRIMARY KEY,"
                "  chat_id TEXT NOT NULL,"
                "  kind TEXT NOT NULL,"
                "  text TEXT NOT NULL,"
                "  updated_at INTEGER NOT NULL"
                ")"
            )
            conn.execute("CREATE INDEX IF NOT EXISTS idx_recall_cache_updated ON recall_cache(updated_at)")
            self._sync_account_locked(conn)
            self._prune_locked(conn, now)
            conn.commit()
            return conn
        except Exception:
            try:
                conn.close()
            except Exception:
                pass
            raise

    def _sync_account_locked(self, conn):
        if not self._account:
            return
        row = conn.execute("SELECT value FROM recall_meta WHERE key = 'account'").fetchone()
        stored = row[0] if row else ""
        if stored and stored != self._account:
            conn.execute("DELETE FROM recall_cache")
        if stored != self._account:
            conn.execute("INSERT OR REPLACE INTO recall_meta(key, value) VALUES ('account', ?)", (self._account,))

    def _prune_locked(self, conn, now):
        cutoff = now - self._ttl
        conn.execute("DELETE FROM recall_cache WHERE updated_at < ?", (cutoff,))
        count_row = conn.execute("SELECT COUNT(*) FROM recall_cache").fetchone()
        count = count_row[0] if count_row else 0
        if count > self._max_rows:
            conn.execute(
                "DELETE FROM recall_cache WHERE mid NOT IN ("
                "  SELECT mid FROM recall_cache ORDER BY updated_at DESC, mid DESC LIMIT ?"
                ")",
                (self._max_rows,),
            )
        self._last_prune = now
        self._writes = 0

    def _session_valid_locked(self, gen):
        if not self._account or self._gen <= 0:
            return False
        if gen is not None and gen != self._gen:
            return False
        return True

    def put(self, mid, chat_id, kind, text, *, now=None, gen=None):
        mid = str(mid or "").strip()
        chat_id = str(chat_id or "").strip()
        text = str(text or "").strip()
        if not mid or not chat_id or not text:
            return False
        if len(text) > MAX_TEXT_CHARS:
            text = text[:MAX_TEXT_CHARS - 1] + "…"
        kind = str(kind or "text")
        ts = int(time.time() if now is None else now)
        with self._lock:
            if not self._session_valid_locked(gen):
                return False
            try:
                conn = self._open_locked(ts)
                conn.execute(
                    "INSERT OR REPLACE INTO recall_cache(mid, chat_id, kind, text, updated_at) "
                    "VALUES (?, ?, ?, ?, ?)",
                    (mid, chat_id, kind, text, ts),
                )
                self._prune_locked(conn, ts)
                conn.commit()
                return True
            except (sqlite3.Error, OSError) as e:
                log.warning("recall cache write %s: %s", mid, e)
                self._reset_on_error_locked()
                return False

    def get(self, mid, chat_id="", *, now=None, gen=None):
        mid = str(mid or "").strip()
        chat_id = str(chat_id or "").strip()
        if not mid:
            return None
        ts = int(time.time() if now is None else now)
        with self._lock:
            if not self._session_valid_locked(gen):
                return None
            try:
                if self._conn is None and self.path and not os.path.exists(self.path):
                    return None
                conn = self._open_locked(ts)
                if ts - self._last_prune >= self._prune_interval:
                    self._prune_locked(conn, ts)
                    conn.commit()
                row = conn.execute(
                    "SELECT chat_id, kind, text, updated_at FROM recall_cache WHERE mid = ?",
                    (mid,),
                ).fetchone()
                if not row:
                    return None
                row_chat, kind, text, updated_at = row
                if ts - int(updated_at) > self._ttl:
                    self._prune_locked(conn, ts)
                    conn.commit()
                    return None
            except (sqlite3.Error, OSError) as e:
                log.warning("recall cache read %s: %s", mid, e)
                self._reset_on_error_locked()
                return None
        if chat_id and row_chat != chat_id:
            return None
        return kind, text

    def prune(self, *, now=None):
        ts = int(time.time() if now is None else now)
        with self._lock:
            if not self._account or self._gen <= 0:
                return
            try:
                if self._conn is None and self.path and not os.path.exists(self.path):
                    return
                conn = self._open_locked(ts)
                self._prune_locked(conn, ts)
                conn.commit()
            except (sqlite3.Error, OSError) as e:
                log.warning("recall cache prune: %s", e)
                self._reset_on_error_locked()

    def clear(self):
        with self._lock:
            self._clear_locked()
            self._account = ""
            self._gen = 0

    def close(self):
        with self._lock:
            self._close_locked()

    def _clear_locked(self):
        self._close_locked()
        self._unlink_files_locked()
        self._writes = 0
        self._last_prune = 0

    def _reset_on_error_locked(self):
        self._close_locked()
        self._unlink_files_locked()
        self._writes = 0
        self._last_prune = 0

    def _close_locked(self):
        if self._conn is not None:
            try:
                self._conn.close()
            except Exception:
                pass
            self._conn = None

    def _unlink_files_locked(self):
        path = self.path
        if not path:
            return
        for suffix in ("", "-journal", "-wal", "-shm"):
            p = path + suffix
            try:
                if os.path.exists(p):
                    os.unlink(p)
            except OSError as e:
                log.warning("recall cache remove %s: %s", p, e)
