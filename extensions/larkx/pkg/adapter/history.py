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

from requests import HTTPError

import actions
from inbox_receipts import Receipts
from lark_inbox import READ_POOL, TOPIC_PREVIEW_REPLIES, raw_id, recallable, require_client
import message_view
import recall_cache
import reply_view
from peer import Error

RECENT_COUNT = 12
RECENT_TTL = 30
OLDER_PREVIEW_TTL = 65
RECENT_CHATS = 16
MEDIA_MOST = 20 << 20
MEDIA_CACHE_MOST = 100 << 20
MEDIA_CACHE_TTL = 24 * 3600
MEDIA_CACHE_DIR = "media-cache"
CHANNEL_CHAT = 1
RECALLED_TEXT = "撤回了一条消息"
RECALLED_IDS_MOST = 2000

log = logging.getLogger("larkx")
_SAMPLE_SOURCE = uuid.uuid4().hex


def read_sample():
    return {"sample_source": _SAMPLE_SOURCE, "sampled_ms": time.monotonic_ns() // 1000000}


def message_at(msg):
    at = int(msg.get("create_time") or 0)
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(at / 1000 if at > 10 ** 12 else at)) if at else ""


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


def _recalled_view(original="", orig_kind=""):
    return recall_cache.recalled_view(original, orig_kind)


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
        self.active = {}
        self.receipt_reads = set()
        self.receipts = Receipts(adapter)
        # Replies inside a topic (position < 0) live in the topic, not in the chat's
        # own positions: the ones pushed since this run, by chat, newest last.
        self.topic_replies = {}
        self.recalled_ids = collections.OrderedDict()
        self._chat_gen = {}
        self._global_gen = 0

    def saw_topic_reply(self, chat, raw, entry):
        mid = str((entry or {}).get("id") or "")
        with self.lock:
            if mid and mid in self.recalled_ids:
                return False
            self.topic_replies.setdefault(chat, collections.deque(maxlen=RECENT_COUNT)).append((raw, entry))
            return True

    def invalidate(self, chat, *, recalled_id=""):
        with self.lock:
            self._chat_gen[chat] = self._chat_gen.get(chat, 0) + 1
            if recalled_id:
                self.recalled_ids[recalled_id] = True
                while len(self.recalled_ids) > RECALLED_IDS_MOST:
                    self.recalled_ids.popitem(last=False)
            if recalled_id and (replies := self.topic_replies.get(chat)):
                # Replies from the push stream may be absent from the chat's positions.
                # Keep only the plain recalled marker here; _shown() resolves cached
                # originals live against the current setting, session and TTL.
                for index, (_, entry) in enumerate(replies):
                    if entry["id"] == recalled_id:
                        replies[index] = (
                            None,
                            dict(entry, text=RECALLED_TEXT, preview=RECALLED_TEXT, view=_recalled_view()),
                        )
            self.cache.pop(chat, None)
            self.active.pop(chat, None)
            if recalled_id:
                for key in list(self.older_previews):
                    if key[0] == chat:
                        del self.older_previews[key]

    def clear_cache(self):
        with self.lock:
            self._global_gen += 1
            self.cache.clear()
            self.active.clear()
            self.older_previews.clear()

    def changed_receipts(self, pairs):
        self.receipts.changed(pairs)

    def invalidate_calendars(self):
        with self.lock:
            for chat in list(self.cache):
                msgs = self.cache[chat][1]
                if any((m.get("view") or {}).get("kind") == "calendar" for _, m in msgs):
                    self.cache.pop(chat, None)
                    self.active.pop(chat, None)

    def recent(self, chat):
        return self.page(chat)[0]

    def page(self, chat, before=""):
        if not chat.isdigit():
            return [], None, False
        if before:
            return self._older_page(chat, before)
        topic_mode, history = False, None
        receipt_changes = None
        with self.lock:
            cached = self.cache.get(chat)
            if (cached and cached[0] > time.monotonic()) or chat in self.active:
                # A poll or second browser can reuse the last window while one request refreshes it.
                window, topic_mode, history = cached[1:] if cached else ([], False, None)
                fetch = None
                if cached and chat not in self.active and chat not in self.receipt_reads:
                    receipt_changes = self.receipts.take_changes(chat)
                    if receipt_changes:
                        self.receipt_reads.add(chat)
            else:
                fetch = self.active[chat] = object()
                self.receipts.take_changes(chat)  # the full window rereads all watched IDs
        if fetch is not None:
            try:
                window, topic_mode, history = self._read(chat)
                with self.lock:
                    if self.active.get(chat) is fetch:
                        self.cache[chat] = (time.monotonic() + RECENT_TTL, window, topic_mode, history)
                        self.cache.move_to_end(chat)
                        while len(self.cache) > RECENT_CHATS:
                            self.cache.popitem(last=False)
            finally:
                with self.lock:
                    if self.active.get(chat) is fetch:
                        del self.active[chat]

        if receipt_changes:
            batch, owner, other, client = receipt_changes
            try:
                if self is not self.adapter.history or client is not self.adapter.client:
                    return [], None, False
                updates = self.receipts.read(chat, batch, owner, other, client)
                with self.lock:
                    if self.cache.get(chat) is cached:
                        key = "group_reads" if other is None else "peer_reads"
                        history = {**history, key: {**history.get(key, {}), **updates}}
                        self.cache[chat] = (cached[0], window, topic_mode, history)
            finally:
                with self.lock:
                    self.receipt_reads.remove(chat)

        return (self._shown(window), history, topic_mode) if self is self.adapter.history else ([], None, False)

    def _older_page(self, chat, before):
        key = (chat, before)
        with self.lock:
            gen = (self._global_gen, self._chat_gen.get(chat, 0))
            cached = self.older_previews.get(key)
            if cached and cached[0] <= time.monotonic():
                del self.older_previews[key]
                cached = None
        window, topic_mode, history = cached[1:] if cached else self._read(chat, before)
        if self is not self.adapter.history:
            return [], None, False
        # Retry the preview renderer on the same window while metadata is being resolved.
        response = dict(history)
        messages = self._shown(window, response)
        with self.lock:
            stale = (self._global_gen, self._chat_gen.get(chat, 0)) != gen
            if response.get("preview_pending") and not stale:
                if not cached:
                    self.older_previews[key] = (time.monotonic() + OLDER_PREVIEW_TTL, window, topic_mode, history)
                    self.older_previews.move_to_end(key)
                    while len(self.older_previews) > RECENT_CHATS:
                        self.older_previews.popitem(last=False)
            elif self.older_previews.get(key) is cached:
                self.older_previews.pop(key, None)
            recalled_now = set(self.recalled_ids) if stale and self.recalled_ids else ()
        if recalled_now:
            cache_gen = self.adapter._session_cache_gen() if hasattr(self.adapter, "_session_cache_gen") else None
            for entry in messages:
                if entry.get("id") in recalled_now and (entry.get("view") or {}).get("kind") != "recalled":
                    entry["text"] = RECALLED_TEXT
                    entry["preview"] = RECALLED_TEXT
                    entry["view"] = _recalled_view()
                    self._resolve_recalled(entry, cache_gen)
        return messages, response, topic_mode

    def topic_mode(self, chat):
        with self.lock:
            cached = self.cache.get(chat)
            return cached[2] if cached else False

    def _resolve_recalled(self, entry, cache_gen):
        if (entry.get("view") or {}).get("kind") != "recalled":
            return entry
        if hasattr(self.adapter, "recalled_display"):
            text, preview, view = self.adapter.recalled_display(entry.get("chat_id", ""), entry.get("id", ""), gen=cache_gen)
            entry["text"] = text
            entry["preview"] = preview
            entry["view"] = view
        return entry

    def hydrate_recalled(self, messages):
        cache_gen = self.adapter._session_cache_gen() if hasattr(self.adapter, "_session_cache_gen") else None
        out = []
        for entry in messages:
            copy = dict(entry)
            if copy.get("view") is not None:
                copy["view"] = dict(copy["view"])
            out.append(self._resolve_recalled(copy, cache_gen))
        return out

    def _shown(self, window, history=None, *, resolve_recalled=True):
        # Cache the unadorned window so each poll can pick up newly resolved previews
        # and re-check recalled originals against the current setting and TTL.
        cache_gen = (
            self.adapter._session_cache_gen()
            if resolve_recalled and hasattr(self.adapter, "_session_cache_gen")
            else None
        )
        with self.lock:
            recalled_ids = set(self.recalled_ids) if self.recalled_ids else ()
        messages, pairs = [], []
        for raw, entry in window:
            entry = dict(entry)
            if entry.get("view") is not None:
                entry["view"] = dict(entry["view"])
            if entry.get("id") in recalled_ids and (entry.get("view") or {}).get("kind") != "recalled":
                raw = None
                entry["text"] = RECALLED_TEXT
                entry["preview"] = RECALLED_TEXT
                entry["view"] = _recalled_view()
            if resolve_recalled:
                self._resolve_recalled(entry, cache_gen)
            if raw is not None:
                pairs.append((raw, entry))
            messages.append(entry)
        if self.previews.enrich(pairs, include_fallback=True) and history is not None:
            history["preview_pending"] = True
        with self.lock:
            recalled_after = set(self.recalled_ids) if self.recalled_ids else ()
        if recalled_after:
            for entry in messages:
                if entry.get("id") in recalled_after and (entry.get("view") or {}).get("kind") != "recalled":
                    entry["text"] = RECALLED_TEXT
                    entry["preview"] = RECALLED_TEXT
                    entry["view"] = _recalled_view()
                    if resolve_recalled:
                        self._resolve_recalled(entry, cache_gen)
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
        for mid, raw in rows.items():
            root = raw.get("_root")
            if root and root != mid:
                raw["_thread"] = by_root.get(root) or raw.get("_thread") or root
        return rows

    def _pull_raw(self, chat, info, topic_mode, before):
        client = require_client(self.adapter)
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
        start = max(0, earliest, last - RECENT_COUNT + 1)
        history = {"next": f"{mode}:{start}"} if start > max(0, earliest) else {}
        if not before and (not topic_mode or mode == "t") and (boundary := read_boundary(info, mode, self.adapter.me)):
            history["read"] = boundary
        if last < start:
            return [], {}
        positions = list(range(start, last + 1))
        if mode == "t":
            result = client.api("thread.PullThreadsByPositionsRequest", {
                "channelId": chat, "type": CHANNEL_CHAT, "positions": positions, "lastMessageCount": TOPIC_PREVIEW_REPLIES,
            }) or {}
            rows = self.thread_rows(chat, result, self.adapter.me)
            if not rows and not before:
                # Retain the legacy preview when the topic positions have no rows.
                # Its message cursor cannot page the advertised thread stream.
                fallback, _ = self._pull_raw(chat, info, False, "")
                return fallback, {}
            return sorted(rows.values(), key=_raw_time_key), history
        result = client.api("messages.PullMessagesByPositionsRequest", {"chatId": chat, "positions": positions}) or {}
        rows = sorted((result.get("messages") or {}).items(), key=lambda kv: int(kv[0]))
        return [{**raw, "_inbox_position": inbox_position("m", position, raw)} for position, raw in rows], history

    def _read(self, chat, before=""):
        adapter = self.adapter
        client = adapter.client
        cache_gen = adapter._session_cache_gen(client) if hasattr(adapter, "_session_cache_gen") else None
        sample = read_sample()
        info = adapter.chats_now([chat]).get(chat) or {}
        topic_mode = adapter.U.decoders.is_thread_chat(info)
        raws, history = self._pull_raw(chat, info, topic_mode, before)
        if client is not None and adapter.client is not client:
            return [], False, {}
        if boundary := history.get("read"):
            boundary.update(sample)
        window = self._render(chat, raws, topic_counts=not topic_mode, cache_gen=cache_gen)
        group = info.get("type") == adapter.U.L.entities.Chat.GROUP
        if receipts := self.receipts.fetch(chat, info, window, bool(before), group=group):
            history["group_reads" if group else "peer_reads"] = receipts
        if topic_mode or before:
            return window, topic_mode, history
        with self.lock:
            replies = [
                (None, dict(m, text=RECALLED_TEXT, preview=RECALLED_TEXT, view=_recalled_view()))
                if m.get("id") in self.recalled_ids and (m.get("view") or {}).get("kind") != "recalled"
                else (msg, m)
                for msg, m in self.topic_replies.get(chat, ())
            ]
        ids = {m["id"] for _, m in window}
        window += [(msg, m) for msg, m in replies if m["id"] not in ids]
        window.sort(key=lambda item: item[1]["at"])
        # Keep the full positional window so pushed replies cannot open a gap.
        return window, False, history

    def _normal_topic_counts(self, chat, window):
        roots = {m["thread_id"]: m for _, m in window
                 if m.get("thread_id") and m.get("root_id") == m["id"]}
        if not roots:
            return
        try:
            result = require_client(self.adapter).api("thread.PullThreadsByIDsRequest", {
                "threadIds": list(roots), "lastMessageCount": TOPIC_PREVIEW_REPLIES,
            }) or {}
        except Exception as e:
            log.warning("ordinary chat topic metadata: %s", e)
            return
        for tid, thread in (result.get("threads") or {}).items():
            root = roots.get(str(tid))
            if root and str(thread.get("channelId")) == chat and str(thread.get("rootMessageId")) == root["id"]:
                root["reply_count"] = int(thread.get("replyCount") or 0)

    def render_rows(self, chat, raws, *, resolve_recalled=True, cache_gen=None):
        if cache_gen is None and hasattr(self.adapter, "_session_cache_gen"):
            cache_gen = self.adapter._session_cache_gen()
        return self._shown(
            self._render(chat, sorted(raws, key=_raw_time_key), cache_gen=cache_gen),
            resolve_recalled=resolve_recalled,
        )

    def _render(self, chat, raws, topic_counts=False, *, cache_gen=None):
        adapter = self.adapter
        messages = []
        authors = []
        cal_pairs = []
        forwards = {}
        links = {}
        for raw in raws:
            msg = message_view.decode(adapter.U, raw, chat)
            if not msg["msg_id"] or str(msg["chat_id"]) != chat:
                continue
            sender = str(msg["from_id"] or "")
            recalled = raw.get("status") == adapter.U.L.entities.Message.DELETED
            if recalled:
                text = preview = RECALLED_TEXT
                view = _recalled_view()
            else:
                view, preview = adapter.describe_message(msg, forwards)
                text = preview
                if msg["msg_type"] in (message_view.TEXT, message_view.POST):
                    text = adapter._written(sender, msg["content_data"] or {})[0]
                if hasattr(adapter, "cache_for_recall"):
                    adapter.cache_for_recall(
                        chat, str(msg["msg_id"]), msg,
                        text=text, view=view, preview=preview, gen=cache_gen,
                    )
            is_system = msg["msg_type"] == message_view.SYSTEM
            entry = dict(id=str(msg["msg_id"]), chat_id=chat, sender=sender, text=text, preview=preview,
                         sender_name="",
                         owner=not is_system and bool(adapter.me) and sender == adapter.me,
                         at=message_at(msg), view=view)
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
            if sender and not is_system:
                authors.append(entry)
            M = adapter.U.L.entities.Message
            thread_type = msg["thread_message_type"]
            root = raw_id(raw.get("_root")) or message_view.topic_root(M, entry["id"], raw_id(msg["root_id"]), thread_type)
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
        calendars = READ_POOL.submit(actions.enrich_calendars, adapter, cal_pairs) if cal_pairs else None
        topics = READ_POOL.submit(self._normal_topic_counts, chat, messages) if topic_counts else None
        pictures = adapter.user_pictures(chat, {m["sender"] for m in authors})
        for entry in authors:
            sender = entry["sender"]
            entry["sender_name"] = adapter.user_name(sender, chat)
            if entry["sender_name"] and pictures.get(sender):
                entry["sender_avatar"] = pictures[sender]
        adapter.fill_forward_authors(forwards)
        reply_view.enrich(adapter, chat, links, messages)
        if calendars is not None:
            calendars.result()
        if topics is not None:
            topics.result()
        return messages

    def media(self, chat, mid, key, max_bytes=MEDIA_MOST):
        if not chat.isdigit() or not mid.isdigit() or not message_view.media_key(key):
            raise ValueError("无效的飞书附件")
        adapter = self.adapter
        auth, media = require_client(adapter).auth, adapter.U.media
        url = media.message_resource_url(mid, key, chat, host=auth.region.file_host)

        try:
            buf, mime = media.download(auth, url, max_bytes=max_bytes)
        except ValueError as exc:
            if "过大" in str(exc):
                raise Error("media_too_large", "飞书附件超过当前大小上限") from exc
            raise
        except HTTPError as exc:
            status = exc.response.status_code if exc.response is not None else None
            if status in (401, 403):
                raise Error("media_forbidden", "当前飞书账号没有此资源的访问权限") from exc
            if status in (404, 410):
                raise Error("media_unavailable", "飞书资源已失效或已被移除") from exc
            raise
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
                raise ValueError("飞书附件内容无效")
            os.chmod(tmp, 0o600)
            os.replace(tmp, target)
        except ValueError as exc:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            if "过大" in str(exc):
                raise Error("media_too_large", "飞书附件超过 100 MB 大小上限") from exc
            raise
        except HTTPError as exc:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            status = exc.response.status_code if exc.response is not None else None
            if status in (401, 403):
                raise Error("media_forbidden", "当前飞书账号没有此资源的访问权限") from exc
            if status in (404, 410):
                raise Error("media_unavailable", "飞书资源已失效或已被移除") from exc
            raise
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise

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
