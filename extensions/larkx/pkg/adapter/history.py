"""Read a small inbox window and its attachments through the signed-in client."""
import base64
import collections
import hashlib
import logging
import os
import tempfile
import threading
import time
import uuid
from concurrent.futures import Future, TimeoutError as FutureTimeout
from contextlib import nullcontext

from requests import HTTPError, RequestException, Timeout

import actions
from inbox_receipts import Receipts
from lark_inbox import (
    INBOX_LOCALES, READ_POOL, TOPIC_PREVIEW_REPLIES, gateway_api, message_at_ids, raw_id, recallable, require_client, urgentable,
)
import message_view
import reply_view
from peer import Error
from read_ahead import beside, current, one_read, under_way
from user_profile import is_profile_sender

RECENT_COUNT = 12
RECENT_TTL = 30
ACTIVE_READ_WAIT = 8  # seconds, as long as the hub waits for a window
OLDER_PREVIEW_TTL = 65
RECENT_CHATS = 16
MEDIA_MOST = 20 << 20
MEDIA_CACHE_MOST = 100 << 20
MEDIA_CACHE_TTL = 24 * 3600
MEDIA_CACHE_DIR = "media-cache"
CHANNEL_CHAT = 1
RECALLED_TEXT = "撤回了一条消息"

log = logging.getLogger("larkx")
_SAMPLE_SOURCE = uuid.uuid4().hex


def _raise_media_error(exc, *, too_large_msg):
    if isinstance(exc, Error):
        raise
    if isinstance(exc, ValueError):
        if "过大" in str(exc):
            log.warning("inbox media download failed: code=media_too_large")
            raise Error("media_too_large", too_large_msg) from exc
    elif isinstance(exc, HTTPError):
        status = exc.response.status_code if exc.response is not None else None
        if status in (401, 403):
            log.warning("inbox media download failed: code=media_forbidden status=%s", status)
            raise Error("media_forbidden", "当前飞书账号没有此资源的访问权限") from exc
        if status in (404, 410):
            log.warning("inbox media download failed: code=media_unavailable status=%s", status)
            raise Error("media_unavailable", "飞书资源已失效或已被移除") from exc
        if status == 408:
            log.warning("inbox media download failed: code=timeout status=%s", status)
            raise Error("timeout", "飞书附件下载超时") from exc
        if status == 429 or (status is not None and status >= 500):
            log.warning("inbox media download failed: code=not_ready status=%s", status)
            raise Error("not_ready", f"飞书附件服务暂不可用（HTTP {status}）") from exc
        log.warning("inbox media download failed: code=media_http_error status=%s", status)
        msg = f"飞书附件请求失败（HTTP {status}）" if status is not None else "飞书附件请求失败"
        raise Error("media_http_error", msg) from exc
    elif isinstance(exc, (Timeout, TimeoutError)):
        log.warning("inbox media download failed: code=timeout")
        raise Error("timeout", "飞书附件下载超时") from exc
    elif isinstance(exc, (RequestException, OSError)):
        log.warning("inbox media download failed: code=not_ready err=%s", type(exc).__name__)
        raise Error("not_ready", f"飞书附件下载失败（{type(exc).__name__}）") from exc
    if isinstance(exc, Exception):
        log.warning("inbox media download failed: code=internal err=%s", type(exc).__name__)
        raise Error("internal", f"飞书附件下载异常（{type(exc).__name__}）") from exc
    raise


def read_sample():
    return {"sample_source": _SAMPLE_SOURCE, "sampled_ms": time.monotonic_ns() // 1000000}


def message_at_ms(msg):
    ms = int(msg.get("create_time_ms") or msg.get("createTimeMs") or 0)
    if ms > 0:
        return ms if ms > 10 ** 12 else ms * 1000
    at = int(msg.get("create_time") or msg.get("createTime") or 0)
    if at <= 0:
        return 0
    return at if at > 10 ** 12 else at * 1000


def message_at(msg):
    ms = message_at_ms(msg)
    if not ms:
        return ""
    sec, rem = divmod(ms, 1000)
    base = time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(sec))
    return f"{base}.{rem:03d}Z" if rem else f"{base}Z"


def _at_sort_key(at):
    if not at:
        return ""
    if at.endswith("Z") and "." not in at:
        return at[:-1] + ".000Z"
    return at


def _raw_time_key(raw):
    ms = int(raw.get("createTimeMs") or 0)
    if not ms:
        sec = int(raw.get("createTime") or 0)
        ms = sec if sec > 10 ** 12 else sec * 1000
    mid = raw.get("id") or ""
    return (ms, int(mid) if str(mid).isdigit() else 0)


def read_boundary(info, stream, account=""):
    keys = ("readPosition", "readPositionBadgeCount", "lastMessagePositionBadgeCount")
    tail = "lastMessagePosition"
    if stream == "t":
        keys = ("readThreadPosition", "readThreadPositionBadgeCount", "lastThreadPositionBadgeCount")
        tail = "lastThreadPosition"
    if not account or any(info.get(key) is None for key in keys):
        return None
    position, badge, latest = (int(info[key]) for key in keys)
    if position >= -1 and 0 <= badge <= latest:
        result = dict(stream=stream, position=position, badge=badge, last_badge=latest, account=account)
        if info.get(tail) is not None:
            result["last_position"] = int(info[tail])
        return result
    return None


def inbox_position(stream, position, source):
    key = "threadBadgeCount" if stream.startswith("r:") else "badgeCount"
    if position is None or int(position) < 0 or source.get(key) is None:
        return None
    return dict(stream=stream, position=int(position), badge=int(source[key]), badged=bool(source.get("isBadged")))


def unread_comments(topic, root):
    """Require both a reply tail and unread badges after a known, already-read root."""
    try:
        read, tail, first = (int(value) for value in (
            topic.get("readPosition"), topic.get("lastVisibleMessagePosition"), root.get("threadPosition"),
        ))
        read_badge, last_badge = (int(topic[key]) for key in ("readPositionBadgeCount", "lastMessagePositionBadgeCount"))
    except (TypeError, ValueError, KeyError):
        return False
    return 0 <= first <= read < tail and 0 <= read_badge < last_badge


def _recalled_view():
    return dict(kind="recalled", nodes=[message_view.node("text", RECALLED_TEXT)])


def original_view(view, text):
    """What a message shows, as the recall cache keeps it: plain text has no view of its own."""
    return view or dict(kind="post", nodes=[message_view.node("text", text)])


def recall_key(mid, locale):
    return f"{mid}:{locale}" if locale else mid


def remember(adapter, mid, view, text, *, locale=""):
    if (cache := adapter.recall_cache) is not None and adapter.me and (view or text):
        cache.put(adapter.me, recall_key(mid, locale), original_view(view, text))


def recalled_view(adapter, mid, *, locale="", include_original=True):
    """The recalled placeholder, carrying the cached original when the switch is on.
    The original only rides in this response; the hub keeps the placeholder."""
    view = _recalled_view()
    if not include_original:
        return view
    cache = adapter.recall_cache
    if adapter.show_recalled and cache is not None and adapter.me:
        # If a recall made other translations unavailable, still show the saved original.
        for language in dict.fromkeys((locale, "", *INBOX_LOCALES.values())):
            if (original := cache.get(adapter.me, recall_key(mid, language))):
                view["original"] = original
                break
    return view


class History:
    message_at = staticmethod(message_at)
    read_boundary = staticmethod(read_boundary)
    inbox_position = staticmethod(inbox_position)

    def __init__(self, adapter, previews):
        self.adapter = adapter
        self.previews = previews
        self.lock = threading.Lock()
        self.cache = collections.OrderedDict()
        self.older_previews = collections.OrderedDict()
        self.older_revision = 0
        self.active = {}
        # Of windows in the cache that were read for nobody yet: the window and its
        # originals, not written down. Gone when the window is.
        self.unkept = {}
        self.receipt_reads = set()
        self.receipts = Receipts(adapter)
        # Recent pushed comments can be newer than the last replies returned by a
        # thread pull, or absent from a normal group's positional history.
        self.topic_replies = {}

    def saw_topic_reply(self, chat, raw, entry):
        with self.lock:
            replies = self.topic_replies.setdefault(chat, collections.OrderedDict())
            replies[entry["id"]] = (raw, entry)
            replies.move_to_end(entry["id"])
            if len(replies) > RECENT_COUNT:
                replies.popitem(last=False)
            self._invalidate_windows(chat)

    def invalidate(self, chat, *, recalled_id="", edited_id="", no_trace=False):
        with self.lock:
            if recalled_id and (reply := self.topic_replies.get(chat, {}).get(recalled_id)):
                _, entry = reply
                include_original = not (
                    no_trace or (hasattr(self.adapter, "is_no_trace_recalled")
                                 and self.adapter.is_no_trace_recalled(chat, recalled_id))
                )
                recalled_entry = dict(entry, text=RECALLED_TEXT, preview=RECALLED_TEXT,
                                      view=recalled_view(self.adapter, recalled_id, include_original=include_original))
                recalled_entry.pop("profile_sender", None)
                self.topic_replies[chat][recalled_id] = (None, recalled_entry)
            if edited_id and chat in self.topic_replies:
                self.topic_replies[chat].pop(edited_id, None)
            self._invalidate_windows(chat)
            if recalled_id or edited_id:
                self.older_revision += 1
                for key in list(self.older_previews):
                    if key[0] == chat:
                        del self.older_previews[key]

    def _invalidate_windows(self, chat):
        for windows in (self.cache, self.active):
            for key in list(windows):
                if key[0] == chat:
                    del windows[key]
        for key in [key for key in self.unkept if key[0] == chat]:
            del self.unkept[key]

    def changed_receipts(self, pairs):
        self.receipts.changed(pairs)

    def invalidate_calendars(self):
        with self.lock:
            for key, (_, msgs, _, _) in list(self.cache.items()):
                if any((m.get("view") or {}).get("kind") == "calendar" for _, m in msgs):
                    self._invalidate_windows(key[0])

    def recent(self, chat, *, locale=""):
        return self.page(chat, locale=locale)[0]

    def page(self, chat, before="", *, locale="", keep=True, reactions=False):
        """reactions: they are wanted too, and may be read beside the receipts.
        keep=False reads ahead for someone who has not opened the chat: nothing
        is written to this computer until a read with keep=True uses the window."""
        if not chat.isdigit():
            return [], None, False
        if before:
            return self._older_page(chat, before, locale)
        key = (chat, locale)
        receipt_changes = originals = None
        with self.lock:
            now = time.monotonic()
            for old in [k for k in self.unkept if k not in self.active and self.cache[k][0] <= now]:
                del self.unkept[old]
            cached = self.cache.get(key)
            siblings = {k: v for k, v in self.cache.items() if k[0] == chat}
            fetch = reading = None
            if cached and (cached[0] > time.monotonic() or key in self.active):
                # A poll or second browser can reuse the last window while one request refreshes it.
                window, topic_mode, history = cached[1:]
                if key not in self.active and chat not in self.receipt_reads:
                    receipt_changes = self.receipts.take_changes(chat)
                    if receipt_changes:
                        self.receipt_reads.add(chat)
            elif key in self.active:
                reading = self.active[key]
            else:
                fetch = self.active[key] = Future()
                fetch.read = current()
                self.receipts.take_changes(chat)  # the full window rereads all watched IDs
        if reading is not None:
            if keep and (read := getattr(reading, "read", None)):
                read.awaited()
            # With no window to show yet, an empty one would pass for an empty chat.
            try:
                window, topic_mode, history = reading.result(timeout=ACTIVE_READ_WAIT)
                originals = getattr(reading, "originals", None)
            except FutureTimeout as exc:
                raise Error("timeout", "读取飞书消息超时") from exc
        if fetch is not None:
            try:
                wanted = {"reactions": True} if reactions else {}
                if keep:
                    window, topic_mode, history = self._read(chat, locale=locale, **wanted)
                else:
                    originals = fetch.originals = []
                    window, topic_mode, history = self._read(chat, locale=locale, unkept=originals, **wanted)
                fetch.set_result((window, topic_mode, history))
                with self.lock:
                    if self.active.get(key) is fetch:
                        for receipt_key in ("group_reads", "peer_reads"):
                            if updates := history.get(receipt_key):
                                self._merge_cached_receipts(siblings, receipt_key, updates)
                        self.cache[key] = (time.monotonic() + RECENT_TTL, window, topic_mode, history)
                        self.cache.move_to_end(key)
                        if keep:
                            self.unkept.pop(key, None)
                        else:
                            self.unkept[key] = (window, originals)
                        while len(self.cache) > RECENT_CHATS:
                            self.unkept.pop(self.cache.popitem(last=False)[0], None)
            except Exception as exc:
                if not fetch.done():
                    fetch.set_exception(exc)
                raise
            finally:
                with self.lock:
                    if self.active.get(key) is fetch:
                        del self.active[key]

        if keep:
            self._keep_window(key, window, originals)
        if receipt_changes:
            batch, owner, other, client = receipt_changes
            try:
                if self is not self.adapter.history or client is not self.adapter.client:
                    return [], None, False
                updates = self.receipts.read(chat, batch, owner, other, client)
                with self.lock:
                    receipt_key = "group_reads" if other is None else "peer_reads"
                    self._merge_cached_receipts(siblings, receipt_key, updates)
                    if self.cache.get(key) is not None and self.cache[key][1] is window:
                        history = self.cache[key][3]
            finally:
                with self.lock:
                    self.receipt_reads.remove(chat)

        return (self._shown(chat, window, locale=locale), history, topic_mode) if self is self.adapter.history else ([], None, False)

    def _keep_window(self, key, window, originals):
        with self.lock:
            if (held := self.unkept.get(key)) and held[0] is window:
                originals = self.unkept.pop(key)[1]
        if originals:
            self._remember_all(key[0], originals, key[1])

    def _remember_all(self, chat, originals, locale):
        adapter = self.adapter
        commit = getattr(adapter, "_chat_commit_lock", None)
        with commit(chat) if commit else nullcontext():
            if self is getattr(adapter, "history", self):
                for mid, view, text in originals:
                    if not reply_view.known_recalled(adapter, chat, mid):
                        remember(adapter, mid, view, text, locale=locale)

    def _merge_cached_receipts(self, siblings, receipt_key, updates):
        # Receipts apply to every translation, provided its window did not change
        # while this read was in flight.
        for key, record in siblings.items():
            if self.cache.get(key) is record:
                expires, rows, mode, metadata = record
                metadata = {**metadata, receipt_key: {**metadata.get(receipt_key, {}), **updates}}
                self.cache[key] = (expires, rows, mode, metadata)

    def _older_page(self, chat, before, locale):
        key = (chat, before, locale)
        with self.lock:
            revision = self.older_revision
            cached = self.older_previews.get(key)
            if cached and cached[0] <= time.monotonic():
                del self.older_previews[key]
                cached = None
        window, topic_mode, history = cached[1:] if cached else self._read(chat, before, locale=locale)
        if self is not self.adapter.history:
            return [], None, False
        # Retry the preview renderer on the same window while metadata is being resolved.
        response = dict(history)
        messages = self._shown(chat, window, response, locale=locale)
        with self.lock:
            if response.get("preview_pending"):
                if not cached and self.older_revision == revision:
                    self.older_previews[key] = (time.monotonic() + OLDER_PREVIEW_TTL, window, topic_mode, history)
                    self.older_previews.move_to_end(key)
                    while len(self.older_previews) > RECENT_CHATS:
                        self.older_previews.popitem(last=False)
            elif self.older_previews.get(key) is cached:
                self.older_previews.pop(key, None)
        return messages, response, topic_mode

    def _shown(self, chat, window, history=None, *, locale=""):
        # Cache the unadorned window so each poll can pick up newly resolved previews.
        messages, pairs = [], []
        for raw, entry in window:
            entry = dict(entry)
            if raw is not None:
                if entry.get("view") is not None:
                    entry["view"] = dict(entry["view"])
                pairs.append((raw, entry))
            messages.append(entry)
        if self.previews.enrich(pairs, include_fallback=True, locale=locale or "zh_CN") and history is not None:
            history["preview_pending"] = True
        # A render or a cached window can outlive the recall that invalidated it.
        for entry in messages:
            mid = entry["id"]
            view = entry.get("view") or {}
            if reply_view.known_recalled(self.adapter, chat, mid):
                if view.get("kind") != "recalled":
                    entry.update(text=RECALLED_TEXT, preview=RECALLED_TEXT, view=_recalled_view())
                    for field in ("can_recall", "can_urgent", "at_user_ids", "profile_sender", "at_me", "reply_quote"):
                        entry.pop(field, None)
                elif "original" in view and self.adapter.is_no_trace_recalled(chat, mid):
                    entry["view"] = {k: v for k, v in view.items() if k != "original"}
            if (quote := entry.get("reply_quote")) and reply_view.known_recalled(self.adapter, chat, quote["message_id"]):
                entry.pop("reply_quote", None)
        return messages

    @staticmethod
    def topic_root(raw, tid, root, topic, setting):
        return {**raw, "_thread": tid, "_root": root,
                "_replies": int(topic.get("replyCount", raw.get("replyCount")) or 0),
                "_subscribed": bool(setting.get("isFollowV2", setting.get("isFollow", False)))}

    @classmethod
    def thread_rows(cls, chat, result, account=""):
        """Keep each root and its metadata while retaining the recent replies in the same window."""
        rows, by_root = {}, {}
        settings = result.get("settings") or {}
        threads = result.get("threads") or {}

        def put(raw, hint=""):
            mid = str((raw or {}).get("id") or "")
            if not mid or str(raw.get("chatId") or raw.get("channelId") or chat) != chat:
                return
            root = str(raw.get("rootId") or "")
            root = root if root != "0" else ""
            tid = str(raw.get("threadId") or "")
            rows[mid] = {**raw, "_thread": (tid if tid != "0" else "") or hint, "_root": root}

        for mid, raw in (result.get("rootMessages") or {}).items():
            put(raw)
            if (mid := str((raw or {}).get("id") or mid)) in rows:
                by_root[mid] = rows[mid].get("_thread") or mid
        for raw in (result.get("lastReplyMessages") or {}).values():
            put(raw)
        for tid, bundle in (result.get("threadMessages") or {}).items():
            if not isinstance(bundle, dict):
                continue
            raw = bundle.get("rootMessage")
            put(raw, str(tid))
            if (mid := str((raw or {}).get("id") or "")) in rows:
                by_root[mid] = str(tid)
            for raw in bundle.get("lastMessages") or []:
                put(raw, str(tid))
                mid = str((raw or {}).get("id") or "")
                if mid and mid in rows and not rows[mid].get("_root"):
                    original = bundle.get("rootMessage") or {}
                    rows[mid]["_root"] = str(original.get("id") or "")
        meta = {}
        for position, topic in threads.items():
            tid = str(topic.get("id") or position)
            mid = str(topic.get("rootMessageId") or "")
            if mid and str(topic.get("channelId") or chat) == chat:
                by_root[mid] = tid
                meta[tid] = topic
        for mid, tid in by_root.items():
            if mid in rows:
                topic = meta.get(tid) or {}
                setting = settings.get(tid) or {}
                raw = rows[mid] = cls.topic_root(rows[mid], tid, mid, topic, setting)
                raw["_inbox_position"] = inbox_position("t", topic.get("position"), topic)
                raw["_comment_boundary"] = read_boundary(topic, "r:" + tid, account)
                raw["_unread_comments"] = unread_comments(topic, raw)
        roots_by_thread = {tid: mid for mid, tid in by_root.items()}
        for mid, raw in rows.items():
            if mid in by_root:
                continue
            tid = raw.get("_thread")
            root = roots_by_thread.get(tid) or raw.get("_root")
            if root and root != mid:
                raw["_root"] = root
                raw["_thread"] = by_root.get(root) or tid or root
        return rows

    @staticmethod
    def _positions(info, topic_mode, before=""):
        """The stream a page is read from ("t" topics, "m" messages), the page's first and last position, and the chat's first."""
        thread_last = info.get("lastVisibleThreadPosition", info.get("lastThreadPosition"))
        mode = "t" if topic_mode and thread_last is not None and int(thread_last) >= 0 else "m"
        if mode == "t":
            last = int(thread_last)
        else:
            message_last = info.get("lastVisibleMessagePosition") or info.get("lastMessagePosition")
            last = max(0, int(message_last or 0))
        if before:
            stream, sep, edge = before.partition(":")
            if not sep or stream != mode or not edge.isascii() or not edge.isdigit() or len(edge) > 19:
                raise Error("history_cursor", "历史位置已失效，请重新打开会话")
            last = min(last, int(edge) - 1)
        earliest = int(info.get("threadStartPosition" if mode == "t" else "firstChatMessagePosition") or 0)
        return mode, max(0, earliest, last - RECENT_COUNT + 1), last, earliest

    def _pull_positions(self, chat, mode, start, last):
        client = require_client(self.adapter)
        positions = list(range(start, last + 1))
        if mode == "t":
            return gateway_api(self.adapter, client, "thread.PullThreadsByPositionsRequest", {
                "channelId": chat, "type": CHANNEL_CHAT, "positions": positions, "lastMessageCount": TOPIC_PREVIEW_REPLIES,
            }) or {}
        return gateway_api(self.adapter, client, "messages.PullMessagesByPositionsRequest", {"chatId": chat, "positions": positions}) or {}

    def _expected(self, chat):
        """The newest page by what was last heard of the chat, under way while the chat itself is asked for.
        Returns its positions and a function for the answer, or None: nothing was heard, or there is no room beside."""
        info = self.adapter.names.peek("chatinfo:" + chat) or {}
        if not any(info.get(key) is not None for key in ("lastVisibleMessagePosition", "lastMessagePosition")):
            return None
        mode, start, last, _ = self._positions(info, self.adapter.U.decoders.is_thread_chat(info))
        if last < start:
            return None
        answer = under_way(READ_POOL, self._pull_positions, chat, mode, start, last)
        return answer and ((mode, start, last), answer)

    def _pull_raw(self, chat, info, topic_mode, before, expected=None):
        mode, start, last, earliest = self._positions(info, topic_mode, before)
        history = {"next": f"{mode}:{start}"} if start > max(0, earliest) else {}
        if not before and (not topic_mode or mode == "t") and (boundary := read_boundary(info, mode, self.adapter.me)):
            history["read"] = boundary
        if last < start:
            return [], {}
        # Any other page than the chat has now is not used: a message may have come since.
        if expected and expected[0] == (mode, start, last):
            result = expected[1]()
        else:
            result = self._pull_positions(chat, mode, start, last)
        if mode == "t":
            rows = self.thread_rows(chat, result, self.adapter.me)
            if not rows and not before:
                # Retain the legacy preview when the topic positions have no rows.
                # Its message cursor cannot page the advertised thread stream.
                fallback, _ = self._pull_raw(chat, info, False, "")
                return fallback, {}
            return sorted(rows.values(), key=_raw_time_key), history
        rows = sorted((result.get("messages") or {}).items(), key=lambda kv: int(kv[0]))
        return [{**raw, "_inbox_position": inbox_position("m", position, raw)} for position, raw in rows], history

    @one_read()
    def _read(self, chat, before="", *, locale="", unkept=None, reactions=False):
        adapter = self.adapter
        sample = read_sample()
        expected = None if before else self._expected(chat)
        info = adapter.chats_now([chat]).get(chat) or {}
        topic_mode = adapter.U.decoders.is_thread_chat(info)
        raws, history = self._pull_raw(chat, info, topic_mode, before, expected)
        if boundary := history.get("read"):
            boundary.update(sample)
        if locale and not before and (name := adapter.inbox_chat_name(chat, info, locale)):
            history["chat_name"] = name
        window = self._render(chat, raws, topic_counts=not topic_mode, topic_mode=topic_mode, locale=locale,
                              unkept=unkept)
        group = info.get("type") == adapter.U.L.entities.Chat.GROUP
        read = list(window)  # without the pushed comments added below
        if not before:
            self._add_pushed(chat, window, locale)
        primed = beside(READ_POOL, adapter.native_inbox.prime_reactions, chat, [m for _, m in window]) if reactions else None
        if receipts := self.receipts.fetch(chat, info, read, bool(before), group=group):
            history["group_reads" if group else "peer_reads"] = receipts
        if primed:
            primed()
        return window, topic_mode, history

    def _add_pushed(self, chat, window, locale):
        adapter = self.adapter
        with self.lock:
            replies = list(self.topic_replies.get(chat, {}).values())
        ids = {m["id"] for _, m in window}
        for msg, entry in replies:
            if entry["id"] in ids:
                continue
            if locale and (entry.get("view") or {}).get("kind") == "recalled":
                include_original = not (
                    hasattr(adapter, "is_no_trace_recalled") and adapter.is_no_trace_recalled(chat, entry["id"])
                )
                entry = dict(entry, view=recalled_view(adapter, entry["id"], locale=locale, include_original=include_original))
            if locale and msg and msg["msg_type"] in (
                message_view.CARD, message_view.POST, message_view.forward_view.MERGE_FORWARD,
            ):
                view, preview = adapter.describe_message(msg, locale=locale)
                entry = dict(entry, view=view, preview=preview)
                if msg["msg_type"] != message_view.POST:
                    entry["text"] = preview
            link_msg = msg if msg and msg["msg_type"] in (message_view.TEXT, message_view.POST) else None
            window.append((link_msg, entry))
        window.sort(key=lambda item: _at_sort_key(item[1]["at"]))
        # The full positional window stays, so pushed replies cannot open a gap.

    def _normal_topic_counts(self, chat, window):
        roots = {m["thread_id"]: m for _, m in window
                 if m.get("thread_id") and m.get("root_id") == m["id"]}
        if not roots:
            return []
        try:
            result = require_client(self.adapter).api("thread.PullThreadsByIDsRequest", {
                "threadIds": list(roots), "lastMessageCount": TOPIC_PREVIEW_REPLIES,
            }) or {}
        except Exception as e:
            log.warning("ordinary chat topic metadata: %s", e)
            return []
        verified = {}
        for tid, thread in (result.get("threads") or {}).items():
            root = roots.get(str(tid))
            if root and str(thread.get("channelId")) == chat and str(thread.get("rootMessageId")) == root["id"]:
                root["reply_count"] = int(thread.get("replyCount") or 0)
                verified[root["id"]] = str(tid)
        return [raw for mid, raw in self.thread_rows(chat, result).items()
                if (root := raw.get("_root")) and root != mid and verified.get(root) == raw.get("_thread")]

    def render_rows(self, chat, raws, *, locale=""):
        return self._shown(chat, self._render(chat, sorted(raws, key=_raw_time_key), locale=locale), locale=locale)

    @one_read()
    def _render(self, chat, raws, topic_counts=False, topic_mode=False, *, locale="", unkept=None):
        """Given a list, unkept receives the originals that would be written down."""
        adapter = self.adapter
        messages = []
        authors = []
        cal_pairs = []
        seen = []  # kept for 显示已撤回的消息 once authors and events are filled in
        forwards = {}
        links = {}
        for raw in raws:
            msg = message_view.decode(adapter.U, raw, chat)
            if not msg["msg_id"] or str(msg["chat_id"]) != chat:
                continue
            sender = str(msg["from_id"] or "")
            mid_str = str(msg["msg_id"])
            no_trace = bool(raw.get("isNoTraceRemoved") or raw.get("is_no_trace_removed"))
            recalled = message_view.is_removed(adapter.U.L.entities.Message, raw)
            if not recalled and hasattr(adapter, "is_known_recalled") and adapter.is_known_recalled(chat, mid_str):
                recalled = True
                no_trace = adapter.is_no_trace_recalled(chat, mid_str)
            edited = raw.get("status") == adapter.U.L.entities.Message.MODIFIED
            is_system = msg["msg_type"] == message_view.SYSTEM
            if recalled:
                if self is getattr(adapter, "history", self) and hasattr(adapter, "_forget_recalled"):
                    adapter._forget_recalled(chat, mid_str, no_trace=no_trace)
                no_trace = no_trace or (hasattr(adapter, "is_no_trace_recalled") and adapter.is_no_trace_recalled(chat, mid_str))
                text = preview = RECALLED_TEXT
                view = recalled_view(adapter, mid_str, locale=locale, include_original=not no_trace)
            else:
                view, preview = adapter.describe_message(msg, forwards, locale=locale)
                text = preview
                if msg["msg_type"] in (message_view.TEXT, message_view.POST):
                    text = adapter._written(sender, msg["content_data"] or {})[0]
                if not is_system:
                    seen.append((str(msg["msg_id"]), view, text))
            entry = dict(id=str(msg["msg_id"]), chat_id=chat, sender=sender, text=text, preview=preview,
                         sender_name="",
                         owner=not is_system and bool(adapter.me) and sender == adapter.me,
                         at=message_at(msg), view=view)
            if edited:
                entry["updated"] = True
            if not recalled and not is_system and (parent := reply_view.parent_id(msg, raw, adapter.U.L.entities.Message)):
                links[entry["id"]] = parent
            link_msg = msg if not recalled and msg["msg_type"] in (message_view.TEXT, message_view.POST) else None
            if link_msg and sender and not entry["owner"] and adapter._at_me(msg["content_data"] or {}):
                entry["at_me"] = True
            if raw.get("_inbox_position"):
                entry["inbox_position"] = raw["_inbox_position"]
            if raw.get("_unread_comments"):
                entry["unread_comments"] = True
            if raw.get("_comment_boundary"):
                entry["comment_boundary"] = raw["_comment_boundary"]
            if entry["owner"] and recallable(adapter, raw, adapter.me):
                entry["can_recall"] = True
            if entry["owner"] and urgentable(adapter, raw, adapter.me):
                entry["can_urgent"] = True
                at_ids = message_at_ids(adapter, raw, msg["content_data"])
                if at_ids:
                    entry["at_user_ids"] = at_ids
            if sender and not is_system:
                authors.append((entry, raw.get("fromType"), recalled,
                                bool(msg.get("anonymous") or message_view.is_anonymous(raw))))
            M = adapter.U.L.entities.Message
            thread_type = msg["thread_message_type"]
            root = raw_id(raw.get("_root")) or message_view.topic_root(
                M, entry["id"], raw_id(msg["root_id"]), thread_type, topic_mode=topic_mode, position=msg["position"])
            if root:
                entry["root_id"] = root
                entry["thread_id"] = raw_id(raw.get("_thread")) or raw_id(msg["thread_id"]) or root
            if thread_type == M.THREAD_ROOT_MESSAGE:
                entry["reply_count"] = int(raw.get("replyCount") or 0)
            if "_replies" in raw:
                entry["reply_count"] = raw["_replies"]
                entry["subscribed"] = raw["_subscribed"]
            messages.append((link_msg, entry))
            if view and view.get("kind") == "calendar":
                cal_pairs.append((msg, entry))
        topics = beside(READ_POOL, self._normal_topic_counts, chat, messages) if topic_counts else None
        shown = {entry["id"] for _, entry in messages}
        quoted = beside(READ_POOL, reply_view.originals, adapter, chat, links, shown, locale=locale) if links else None
        calendars = beside(READ_POOL, actions.enrich_calendars, adapter, cal_pairs) if cal_pairs else None
        pictures = adapter.user_pictures(chat, {m["sender"] for m, _, _, _ in authors})
        M = adapter.U.L.entities.Message
        bot_ids = {entry["sender"] for entry, kind, _, _ in authors
                   if kind == M.BOT or adapter.names.peek("sender_type:" + entry["sender"]) == M.BOT}
        bot_names = adapter.inbox_bot_names(chat, bot_ids, locale) if locale and bot_ids else {}
        for entry, sender_type, recalled, anonymous in authors:
            sender = entry["sender"]
            entry["sender_name"] = bot_names.get(sender) or adapter.user_name(sender, chat)
            if is_profile_sender(adapter.names, M, sender, sender_type, recalled=recalled, anonymous=anonymous):
                entry["profile_sender"] = True
            if entry["sender_name"] and pictures.get(sender):
                entry["sender_avatar"] = pictures[sender]
        adapter.fill_forward_authors(forwards)
        if quoted is not None:
            reply_view.enrich(adapter, chat, links, messages, quoted())
        if calendars is not None:
            calendars()
        if topics is not None:
            ids = {entry["id"] for _, entry in messages}
            replies = [row for row in topics() if str(row.get("id")) not in ids]
            messages.extend(self._render(chat, replies, locale=locale, unkept=unkept) if replies else [])
            messages.sort(key=lambda item: item[1]["at"])
        if unkept is None:
            self._remember_all(chat, seen, locale)
        else:
            unkept.extend(seen)
        return messages

    def media(self, chat, mid, key, max_bytes=MEDIA_MOST):
        if not chat.isdigit() or not mid.isdigit() or not message_view.media_key(key):
            raise ValueError("无效的飞书附件")
        adapter = self.adapter
        auth, media = require_client(adapter).auth, adapter.U.media
        url = media.message_resource_url(mid, key, chat, host=auth.region.file_host)

        try:
            buf, mime = media.download(auth, url, max_bytes=max_bytes)
        except Exception as exc:
            _raise_media_error(exc, too_large_msg="飞书附件超过当前大小上限")
        return {"mime": (mime or "application/octet-stream").split(";")[0], "data": base64.b64encode(buf).decode()}

    def media_to_file(self, chat, mid, key, data_dir, max_bytes=MEDIA_CACHE_MOST):
        """Stream a Feishu resource directly to the extension's private media cache."""
        if not chat.isdigit() or not mid.isdigit() or not message_view.media_key(key):
            raise ValueError("无效的飞书附件")
        base_dir = os.path.abspath(data_dir or ".")
        cache_dir = os.path.abspath(os.path.join(base_dir, MEDIA_CACHE_DIR))
        if os.path.commonpath((base_dir, cache_dir)) != base_dir:
            raise ValueError("缓存目录越界")
        os.makedirs(cache_dir, mode=0o700, exist_ok=True)
        digest = hashlib.sha256(f"{chat}\n{mid}\n{key}".encode()).hexdigest()
        target = os.path.join(cache_dir, digest)
        now = time.time()
        try:
            st = os.stat(target)
            if st.st_size > 0 and st.st_size <= max_bytes and now - st.st_mtime < MEDIA_CACHE_TTL:
                return {"mime": "application/octet-stream", "path": target, "size": st.st_size}
        except OSError:
            pass

        adapter = self.adapter
        auth, media = require_client(adapter).auth, adapter.U.media
        url = media.message_resource_url(mid, key, chat, host=auth.region.file_host)
        fd, tmp = tempfile.mkstemp(prefix=".media-", dir=cache_dir)
        os.close(fd)
        try:
            os.chmod(tmp, 0o600)
            _, mime, size = media.download(auth, url, out_path=tmp, max_bytes=max_bytes)
            if not size or size > max_bytes:
                raise Error("internal", "飞书附件内容无效")
            os.chmod(tmp, 0o600)
            os.replace(tmp, target)
        except BaseException as exc:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            _raise_media_error(exc, too_large_msg="飞书附件超过 100 MB 大小上限")

        self._prune_media_cache(cache_dir, now)
        return {"mime": (mime or "application/octet-stream").split(";")[0], "path": target, "size": int(size)}

    @staticmethod
    def _prune_media_cache(cache_dir, now):
        try:
            for entry in os.scandir(cache_dir):
                if entry.name.startswith("."):
                    continue
                try:
                    if now - entry.stat().st_mtime > MEDIA_CACHE_TTL:
                        os.unlink(entry.path)
                except OSError:
                    pass
        except OSError:
            pass
