"""Feishu sign-in, message normalization and sending through LarkAgentX."""
import collections
import doc_feed
import importlib
import logging
import os
import re
import sys
import threading
import time
import types
from concurrent.futures import ThreadPoolExecutor, wait as wait_futures
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import urlparse

import actions
import history
import lark_badge
import lark_inbox
from user_profile import (
    PROFILE_ENRICH_TIMEOUT, PROFILE_GATEWAY_COMMAND, PROFILE_NEW_LAYOUT, PROFILE_WEB_VERSION, is_profile_sender,
)
from lark_send import FeishuSending
import feishu_reads
import message_view
import peer
import reply_view
from read_ahead import asking, note_status, signed_in_anew
import request_context
import richtext
from lark_conversations import (
    CHAT_P2P, CHAT_STATE_TTL, CHAT_TOPICS, CHATTER_USER, MSG_FILE, MSG_IMAGE, MSG_SYSTEM, MSG_TEXT, READ_BATCH,
    RECENT_MOST, WORKING_REACTION, FeishuConversations, NotSent, Unsure, is_request, picture_url, unread_of,
)
from lark_ws import PushStream
from link_preview import MEEGO_HOST_RE
from link_preview_fetch import LinkPreviews

log = logging.getLogger("larkx")

QR_WAITING, QR_SCANNED, QR_DONE, QR_EXPIRED, QR_FAILED = "waiting", "scanned", "done", "expired", "failed"
QR_STATUS = {1: QR_WAITING, 2: QR_SCANNED, 3: QR_FAILED, 4: QR_FAILED, 5: QR_EXPIRED}

CARD_HISTORY_COMMANDS = {"8", "43", "8108", "8109", "8111"}  # Message and thread history reads.
CARD_HISTORY_VERSION = "7.20.0"
SIGNED_OUT_RECHECK = 2  # seconds before asking Feishu again whether a session is really gone
HISTORY_FIELDS = ("id", "chat_id", "sender", "text", "preview", "sender_name", "owner", "at", "view",
                  "thread_id", "root_id", "sender_avatar", "reply_quote", "profile_sender")  # a history.recent entry
DM_LOOKUPS_A_SYNC = 10  # direct chats whose people one read-state answer may look up
NAME_TTL = 3600
NAME_ERROR_TTL = 20  # short backoff after transient lookup errors; avoids 1h/2m negative cache
# A group Meego (飞书项目) opened for one story or issue: its description is the
# item's link, and its name ends in a tag Feishu cuts off when the name is long.
MEEGO_LINK = re.compile(r"https?://(?:meego|project)\.[\w.-]+/[\w.-]+/(story|issue)/detail/\d+\S*")
CHAT_LINK_CANDIDATE = re.compile(r"https?://[^\s<>()\[\]\"'`\\，。；：！？）】」』]+")
MEEGO_SPACE_SEG = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
MEEGO_ITEM_KINDS = frozenset(("story", "issue", "bug", "feature"))
MEEGO_ITEM_ID = re.compile(r"^[0-9]{1,32}$")
CHAT_LINK_BAD_CHARS = frozenset("<>\"'`\\")
MEEGO_NAME = {"story": "[需求同步群]", "issue": "[缺陷同步群]"}
CHAT_LINK_MAX = 512
CREDENTIAL_FIELDS = ("cookies", "saved_at", "device_id", "app_key", "user_id", "csrf_token", "web_app_id")


class Expired(Exception):
    """Feishu signed this session out: scan again."""


class Unreachable(OSError):
    """Feishu could not be reached (a timeout, no connection, a server error): try again, the sign-in stands."""


def _store_recent(cache, key, value):
    cache[key] = value
    cache.move_to_end(key)
    while len(cache) > RECENT_MOST:
        cache.popitem(last=False)


def network_failure(msg):
    """Upstream tells a network failure from a signed-out session only in its message."""
    return "网络" in msg


def short_reason(msg):
    """Upstream's message without its advice to import cookies again, which a network failure doesn't need."""
    first = (msg or "").strip().splitlines()[0] if (msg or "").strip() else ""
    return first.replace("凭证已过期或无效: ", "").replace("(先检查网络,不一定是凭证问题)", "")


def gateway_post(url, *, headers, **kwargs):
    import requests

    # Older command versions receive the upgrade placeholder instead of Card JSON 2.0.
    if headers["x-command"] in CARD_HISTORY_COMMANDS:
        headers = {**headers, "x-command-version": CARD_HISTORY_VERSION}
        if locale := lark_inbox.INBOX_GATEWAY_LOCALE.get():
            headers["locale"] = locale
    if headers["x-command"] == PROFILE_GATEWAY_COMMAND and PROFILE_NEW_LAYOUT.get():
        headers = {**headers, "x-command-version": PROFILE_WEB_VERSION, "x-web-version": PROFILE_WEB_VERSION}
    if (timeout := PROFILE_ENRICH_TIMEOUT.get()) is not None:
        kwargs = {**kwargs, "timeout": timeout}
    send = feishu_reads.post if headers["x-command"] in feishu_reads.READ_COMMANDS else requests.post
    return send(url, headers=headers, **kwargs)


def packet_status(packet, raw):
    from google.protobuf.message import DecodeError
    try:
        return packet.FromString(raw).status
    except DecodeError:
        return 0  # whoever asked says what is wrong with it


def load_upstream(root, data_dir, region):
    """LarkAgentX's modules, without its package __init__ (which pulls in its agent and database)."""
    os.environ["LARKX_HOME"] = data_dir
    os.environ["LARKX_REGION"] = region
    pkg = types.ModuleType("larkx")
    pkg.__path__ = [os.path.join(root, "larkx")]
    sys.modules["larkx"] = pkg
    mod = importlib.import_module
    client = mod("larkx.client")
    packet = mod("larkx.proto.proto_pb2").Packet

    def post(url, **kwargs):
        """Every request to the gateway ends here, so this is where a limit is seen: in the HTTP status or the packet's."""
        with asking():
            response = gateway_post(url, **kwargs)
            note_status(response.status_code)
        if response.status_code == 200:
            note_status(packet_status(packet, response.content))
        return response

    # Replace only the pinned client's HTTP transport, keeping its request and protobuf handling.
    client.requests = types.SimpleNamespace(post=post)
    return types.SimpleNamespace(
        auth=mod("larkx.auth"), client=client, region=mod("larkx.region"), media=mod("larkx.media"),
        builders=mod("larkx.proto.builders"), decoders=mod("larkx.proto.decoders"), ids=mod("larkx.proto.ids"),
        P=mod("larkx.proto.proto_pb2"), L=mod("larkx.proto.lark_all_pb2"), gateway=mod("larkx.proto.gateway"))


def chat_tags(info):
    """What a group is besides a group, for Duomu's 收件箱 rules: meego-story, meego-issue."""
    link = MEEGO_LINK.fullmatch((info.get("description") or "").strip())
    name = info.get("name") or ""
    return ["meego-" + kind for kind, tag in MEEGO_NAME.items() if link and link.group(1) == kind or tag in name]


def sanitize_chat_link(raw):
    """Validate and return a whitelisted Meego/Project item link, or ''."""
    s = (raw or "").strip()
    if not s or len(s) > CHAT_LINK_MAX:
        return ""
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F or ch.isspace() or ch in CHAT_LINK_BAD_CHARS for ch in s):
        return ""
    try:
        u = urlparse(s)
        port = u.port
    except ValueError:
        return ""
    scheme = (u.scheme or "").lower()
    if scheme not in ("http", "https") or u.params or u.username is not None or u.password is not None or "@" in u.netloc:
        return ""
    if port is not None and not ((scheme == "https" and port == 443) or (scheme == "http" and port == 80)):
        return ""
    host = (u.hostname or "").lower()
    if not MEEGO_HOST_RE.fullmatch(host):
        return ""
    raw_path = u.path or ""
    low_path = raw_path.lower()
    if not raw_path.startswith("/") or "//" in raw_path or "%2f" in low_path or "%5c" in low_path:
        return ""
    trimmed = raw_path[1:-1] if raw_path.endswith("/") else raw_path[1:]
    segs = trimmed.split("/")
    if len(segs) != 4:
        return ""
    space, kind, action, item_id = segs
    if (
        space in (".", "..")
        or not MEEGO_SPACE_SEG.fullmatch(space)
        or kind not in MEEGO_ITEM_KINDS
        or action != "detail"
        or not MEEGO_ITEM_ID.fullmatch(item_id)
    ):
        return ""
    return s


def chat_link(info):
    """A whitelisted Meego/Project item link from a group's description, or ''."""
    desc = (info.get("description") or "").strip()
    if not desc:
        return ""
    for match in CHAT_LINK_CANDIDATE.finditer(desc):
        candidate = match.group(0).rstrip(".,;:!?")
        if url := sanitize_chat_link(candidate):
            return url
    return ""


def make_auth(U, region, saved, on_save):
    """A LarkAuth whose credentials come from and go to the host."""

    class Auth(U.auth.LarkAuth):
        def load(self):
            d = saved or {}
            if not d.get("cookies"):
                return False
            self.region = U.region.get_region(d.get("region") or region)
            for k in CREDENTIAL_FIELDS:
                setattr(self, k, d.get(k, {} if k == "cookies" else 0 if k == "saved_at" else ""))
            return True

        def save(self):
            on_save(dump(self))

    return Auth(path=Path(os.devnull))


def dump(auth):
    """What is kept of a sign-in."""
    d = {k: getattr(auth, k) for k in CREDENTIAL_FIELDS}
    d["region"] = auth.region.name
    return d


class _Names:
    """Looked-up names and chat state, kept in memory with per-prefix TTL."""

    def __init__(self):
        self._m = {}
        self._mu = threading.Lock()

    @staticmethod
    def _ttl_for(key, ttl):
        if ttl is not None:
            return ttl
        if key.startswith(("chatinfo:", "feedcard:")):
            return CHAT_STATE_TTL
        return NAME_TTL

    @staticmethod
    def _fresh(hit, now, ttl):
        return bool(hit and now < hit[2] and now - hit[1] < ttl)

    def _set_locked(self, key, value, now, ttl):
        self._m[key] = (value, now, now + ttl)
        if len(self._m) > RECENT_MOST:
            self._m = {k: v for k, v in self._m.items() if v[2] > now}

    def get(self, key, look, ttl=None):
        ttl = self._ttl_for(key, ttl)
        now = time.time()
        with self._mu:
            hit = self._m.get(key)
        if self._fresh(hit, now, ttl):
            return hit[0]
        try:
            name = look() or ""
        except Exception as e:
            log.warning("name of %s: %s", key, e)
            now = time.time()
            err_ttl = min(ttl, NAME_ERROR_TTL)
            with self._mu:
                cur = self._m.get(key)
                if self._fresh(cur, now, ttl):
                    return cur[0]
                prev = cur if cur is not None else hit
                value = prev[0] if prev and prev[0] else ""
                self._set_locked(key, value, now, err_ttl)
            return value
        self.put(key, name, ttl=ttl)
        return name

    def put(self, key, value, ttl=None):
        now = time.time()
        entry_ttl = self._ttl_for(key, ttl)
        with self._mu:
            self._set_locked(key, value, now, entry_ttl)

    def peek(self, key, ttl=None):
        """What is kept for key, still fresh; None when nothing is."""
        ttl = self._ttl_for(key, ttl)
        now = time.time()
        with self._mu:
            hit = self._m.get(key)
        return hit[0] if self._fresh(hit, now, ttl) else None


class Feishu(FeishuConversations, FeishuSending):
    recall_cache = None  # recall_cache.RecallCache: what messages showed before a recall
    show_recalled = False  # 「显示已撤回的消息」: recalled messages carry their cached original

    def __init__(self, U, region, on_save, data="."):
        self.U = U
        self.region = region
        self.on_save = on_save
        self._link_previews = None
        self.self_chat = ""
        self.qr = None
        self.qr_status = QR_WAITING
        self.recent = collections.OrderedDict()  # message id -> (topic root id, text)
        self.doc_feed = doc_feed.DocFeed(self)
        self.own_cids = collections.OrderedDict()  # what this adapter sent: its echo is not news
        self.own_mids = collections.OrderedDict()  # the same by message id, for what lark-cli sent
        self.badge = lark_badge.Badge(self, os.path.join(data, "lark-cli"))
        self._mu = threading.Lock()
        self._emoji_lock = threading.Lock()
        self._set_client(None)
        self._pushes = PushStream(U, self._mu, lambda: self.client, self._deliver_push, self._deliver_doc_comments,
                                  self.signed_out, on_calendar_change=lambda: self.history.invalidate_calendars(),
                                  on_read_change=lambda pairs: self.history.changed_receipts(pairs),
                                  on_reactions=self._on_reactions)
        self._request_pool = ThreadPoolExecutor(max_workers=4)  # request context reads never block push delivery
        self._request_slots = threading.BoundedSemaphore(16)
        self._stopping = threading.Event()
        self._inflight_requests = set()
        self._commit_locks = {}
        self._react_pool = ThreadPoolExecutor(max_workers=2)  # reactions never wait behind a push
        self._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        self._reaction_slots = threading.BoundedSemaphore(64)
        self._reaction_seen = collections.OrderedDict()  # (mid, key) -> push signature (count, actor_id, sorted_push_ids)
        self._reaction_emitted = collections.OrderedDict()  # (mid, key) -> emitted snapshot (count, sorted_ids, mine)
        self._reaction_seen_cfg = None
        self.on_reaction = None
        self.watch_reactions = {}  # emoji key -> min count threshold from channel.settings
        self.watch_reaction_scope = None  # optional conservative chat-scope pre-filter from channel.settings
        self.trigger = ""  # Duomu's trigger word (channel.settings): your own request is marked at once
        self.working_reaction = ""  # empty keeps WORKING_REACTION
        self.other_trigger_enabled = False
        self.other_trigger = ""
        self.defer_group = False
        self.self_mention = True  # @自己唤起: @-mentioning yourself is a request
        self.ignored = False  # 来源策略 ignores this extension: nothing gets marked
        self.group_topics = True  # 群话题各开对话: each group topic is a conversation of its own
        self.marked = collections.OrderedDict()  # message ids already marked as being worked on
        self.msg_chat = collections.OrderedDict()  # message id -> its chat, for the unread @ list
        self.msg_meta = collections.OrderedDict()  # message id -> lightweight metadata for reaction pushes
        self.recalled_msgs = collections.OrderedDict()  # (chat_id, message_id) -> True for known recalled/removed msgs
        self._primary_cal = None  # cached primary calendar id

    # Signing in.

    def _set_client(self, client, account=""):
        with self._mu:
            signed_in_anew()  # first: whoever sees the new client then knows that it is not the one it began with
            if self._link_previews is not None:
                self._link_previews.close()
            self.client = client
            self.me = account
            self._chat_profiles_retry_at = 0
            self._invalidate_at_chats_locked()
            self.names = _Names()
            self._emojis = None  # (expires, {emoji_key: (label, url)})
            self._link_previews = LinkPreviews(self, client)
            self.history = history.History(self, self._link_previews)
            self.native_inbox = lark_inbox.Inbox(self)

    def link_cards(self, urls):
        """Inbox link cards for standalone Feishu links (chat artifacts), by this sign-in."""
        with self._mu:
            previews = self._link_previews
        if previews is None or previews.client is None:
            raise peer.Error("not_signed_in", "飞书尚未登录")
        return {"cards": previews.cards(urls)}

    def restore(self, saved):
        """Signs in with kept credentials; the account's name. Raises Expired, or OSError for the network."""
        auth = make_auth(self.U, self.region, saved, self.on_save)
        try:
            client = self.U.client.LarkClient(auth)  # checks the session first
        except self.U.auth.AuthExpired as e:
            if not network_failure(str(e)) and self.signed_out(auth):
                raise Expired(str(e))
            raise Unreachable(short_reason(str(e)))
        self._set_client(client, str(auth.user_id))
        try:
            self.self_chat = str(self.client.create_chat(self.me) or "")
        except Exception as e:
            log.warning("own chat: %s", e)
        return self.user_name(self.me, self.self_chat) or self.me

    def signed_out(self, auth=None):
        """Feishu says, asked a second time a moment later, that the session is gone. A failure to reach it is no."""
        auth = auth or (self.client.auth if self.client else None)
        if auth is None:
            return False
        time.sleep(SIGNED_OUT_RECHECK)
        ok, msg = auth.validate()
        return not ok and not network_failure(msg)

    def login_begin(self):
        self.qr = self.U.auth.QrLogin(self.U.region.get_region(self.region))
        self.qr_status = QR_WAITING
        return self.qr.qr_content

    def login_poll(self):
        """One poll of the QR code: QR_WAITING, QR_SCANNED, QR_DONE, QR_EXPIRED or QR_FAILED."""
        def seen(status, step):
            self.qr_status = QR_STATUS.get(status, self.qr_status)

        ok, _ = self.qr.wait(timeout=1, interval=1, on_status=seen)
        return QR_DONE if ok else self.qr_status

    def login_finish(self):
        """The account's name; its credentials have gone to on_save."""
        auth = make_auth(self.U, self.region, None, self.on_save)
        self.qr.finish(auth)  # validates and saves
        self.qr = None
        return self.restore(dump(auth))

    def logout(self):
        self.stop()
        self._set_client(None)
        self.self_chat, self._emojis, self._primary_cal = "", None, None

    # Receiving.

    def listen(self, on_message, on_link, stop):
        with self._mu:
            if stop.is_set():
                return
            self._stopping.clear()
        self._pushes.listen(on_message, on_link, stop)

    def _remember_meta(self, mid, meta):
        if not mid or not meta or not meta.get("chat_id"):
            return
        with self._mu:
            _store_recent(self.msg_chat, mid, meta["chat_id"])
            _store_recent(self.msg_meta, mid, meta)

    def _reaction_cfg_sig(self, watched, scope):
        w_sig = tuple(sorted(watched.items()))
        if not scope:
            return (w_sig, None)
        s_sig = (
            bool(scope.get("dm")),
            bool(scope.get("all_groups")),
            tuple(sorted(str(c) for c in (scope.get("chats") or []))),
            bool(scope.get("include_muted")),
            bool(scope.get("include_folded")),
            bool(scope.get("include_topic_groups")),
        )
        return (w_sig, s_sig)

    def _sync_reaction_seen_locked(self, watched, scope):
        sig = self._reaction_cfg_sig(watched, scope)
        if sig != self._reaction_seen_cfg:
            self._reaction_seen.clear()
            self._reaction_emitted.clear()
            self._reaction_seen_cfg = sig

    def _chat_in_reaction_scope(self, chat, p2p, info, scope):
        if not scope:
            return True
        info = info or {}
        if not scope.get("include_muted") and "isRemind" in info and not info["isRemind"]:
            return False
        chats = scope.get("chats") or []
        if p2p is True:
            if scope.get("dm"):
                return True
            return bool(chats) and (chat in chats or ("larkx:" + chat) in chats)
        if p2p is False:
            if scope.get("all_groups"):
                if not scope.get("include_topic_groups") and info and ("chatMode" in info or "type" in info):
                    if self.U.decoders.is_thread_chat(info):
                        return False
                if not scope.get("include_folded"):
                    if self.names.peek("feedcard:" + chat, ttl=CHAT_STATE_TTL) == "folded":
                        return False
                return True
            if not chats:
                return False
            if chat in chats or ("larkx:" + chat) in chats:
                return True
            name = (info.get("name") or "").strip().lower()
            if not name:
                return True
            return name in {str(c).strip().lower() for c in chats}
        return True

    def _on_reactions(self, data):
        if not isinstance(data, dict):
            return
        watched = dict(self.watch_reactions) if self.watch_reactions else {}
        scope = dict(self.watch_reaction_scope) if isinstance(self.watch_reaction_scope, dict) else None
        on_reaction = self.on_reaction
        if not watched or on_reaction is None:
            return
        with self._mu:
            me = self.me
            self._sync_reaction_seen_locked(watched, scope)
        extra_map = data.get("reactionExtraInfos") or {}
        for entry in data.get("messageReactions") or []:
            mid = lark_inbox.raw_id(entry.get("messageId"))
            if not mid:
                continue
            extra = extra_map.get(mid) or {}
            if extra.get("isCancelled"):
                cancelled_type = extra.get("type") or ""
                with self._mu:
                    if cancelled_type:
                        self._reaction_seen.pop((mid, cancelled_type), None)
                    else:
                        for k in [key for key in self._reaction_seen if key[0] == mid]:
                            self._reaction_seen.pop(k, None)
                continue
            actor_id = lark_inbox.raw_id(extra.get("reactionChatterId"))
            if actor_id and me and actor_id == me:
                continue
            if scope:
                with self._mu:
                    cached_meta = self.msg_meta.get(mid)
                    known_chat = cached_meta["chat_id"] if cached_meta else self.msg_chat.get(mid)
                if known_chat:
                    cached_info = self.names.peek("chatinfo:" + known_chat, ttl=CHAT_STATE_TTL)
                    p2p = cached_meta.get("p2p") if cached_meta else (
                        cached_info.get("type") == CHAT_P2P if isinstance(cached_info, dict) and "type" in cached_info else None
                    )
                    if cached_info is not None and not self._chat_in_reaction_scope(known_chat, p2p, cached_info, scope):
                        continue
            changed_type = extra.get("type") or ""
            candidates = []
            with self._mu:
                for item in entry.get("reactions") or []:
                    key = item.get("type") or ""
                    if not key or key not in watched:
                        continue
                    if changed_type and key != changed_type:
                        continue
                    count = lark_inbox._count(item.get("count"))
                    if count < watched[key]:
                        continue
                    ids_seen = list(dict.fromkeys(
                        str(uid) for users in (item.get("userIds"), item.get("chatterIds"))
                        for uid in users or [] if uid
                    ))
                    push_sig = (count, actor_id, tuple(sorted(ids_seen)))
                    if (actor_id or ids_seen) and self._reaction_seen.get((mid, key)) == push_sig:
                        continue
                    candidates.append((key, count, ids_seen, push_sig))
            if not candidates:
                continue
            if not self._reaction_slots.acquire(blocking=False):
                log.warning("reaction push queue full, dropping %s", mid)
                continue
            try:
                self._reaction_event_pool.submit(self._run_emit_reactions, mid, candidates, actor_id, on_reaction)
            except Exception:
                self._reaction_slots.release()
                raise

    def _run_emit_reactions(self, mid, candidates, actor_id, on_reaction):
        try:
            self._emit_reactions(mid, candidates, actor_id, on_reaction)
        finally:
            self._reaction_slots.release()

    def _message_meta(self, client, mid):
        with self._mu:
            cached = self.msg_meta.get(mid)
            me = self.me
        if cached is not None:
            return cached
        reply = client.api("messages.PullMessagesByIdsRequest", {"messageIds": [mid]}) or {}
        raw = (reply.get("messages") or {}).get(mid)
        M = self.U.L.entities.Message
        if not raw or str(raw.get("id") or "") != mid or message_view.is_removed(M, raw) or raw.get("type") in (None, M.SYSTEM):
            return None
        decoded = message_view.decode(self.U, raw)
        chat = str(decoded.get("chat_id") or "")
        if not chat:
            return None
        sender = str(decoded.get("from_id") or "")
        p2p = decoded.get("chat_type") == CHAT_P2P
        info = self.chat_info(chat)
        topic_mode = not p2p and self.U.decoders.is_thread_chat(info)
        root = message_view.topic_root(M, mid, lark_inbox.raw_id(decoded.get("root_id")),
                                       decoded.get("thread_message_type"), topic_mode=topic_mode, position=decoded.get("position"))
        _, preview = self.describe_message(decoded)
        if not preview and decoded.get("msg_type") in (richtext.MSG_POST, MSG_TEXT):
            preview, _, _ = self._written_details(sender, decoded.get("content_data") or {})
        meta = {
            "chat_id": chat,
            "p2p": p2p,
            "sender": sender,
            "sender_name": self.user_name(sender, chat) if sender else "",
            "owner": bool(me) and sender == me,
            "preview": (preview or "")[:500],
            "root_id": root,
            "thread": (root or mid) if (self.group_topics and not p2p) else "",
            "at": history.message_at(decoded) or "",
        }
        self._remember_meta(mid, meta)
        return meta

    def _pull_reactions_detail(self, client, mid, me):
        try:
            response = client.api("reactions.PullReactionsRequest", {
                "messageIds": [mid], "fetchUsers": True, "fetchChatters": True,
            }) or {}
        except Exception as e:
            log.warning("pull reactions %s: %s", mid, e)
            return None
        if response.get("status"):
            return None
        own = {}
        for item in response.get("selfReactionStatus") or []:
            if not item.get("userId") or str(item["userId"]) == me:
                identity = (str(item.get("messageId") or ""), item.get("reactionType") or "")
                stamp = lark_inbox._count(item.get("nanoUpdateTime"))
                if identity not in own or stamp >= own[identity][0]:
                    own[identity] = (stamp, not item.get("isCancelled", False))
        for entry in response.get("messageReactions") or []:
            if lark_inbox.raw_id(entry.get("messageId")) != mid:
                continue
            out = {}
            for item in entry.get("reactions") or []:
                key, count = item.get("type") or "", lark_inbox._count(item.get("count"))
                if not key or not count:
                    continue
                ids_seen = list(dict.fromkeys(
                    str(uid) for users in (item.get("userIds"), item.get("chatterIds"))
                    for uid in users or [] if uid
                ))
                status = own.get((mid, key))
                mine = status[1] if status else bool(me) and me in ids_seen
                if status and not mine:
                    ids_seen = [uid for uid in ids_seen if uid != me]
                out[key] = (count, ids_seen, mine)
            return out
        return None

    def _emit_reactions(self, mid, candidates, actor_id, on_reaction):
        try:
            watched = dict(self.watch_reactions) if self.watch_reactions else {}
            scope = dict(self.watch_reaction_scope) if isinstance(self.watch_reaction_scope, dict) else None
            with self._mu:
                client = self.client
                me = self.me
                self._sync_reaction_seen_locked(watched, scope)
            if client is None or not watched:
                return
            meta = self._message_meta(client, mid)
            if not meta:
                return
            chat = meta["chat_id"]
            info = self.chat_info(chat)
            p2p = meta.get("p2p")
            if p2p is None:
                p2p = info.get("type") == CHAT_P2P
            if scope and not self._chat_in_reaction_scope(chat, p2p, info, scope):
                return
            pulled = self._pull_reactions_detail(client, mid, me)
            resolved = []
            for key, count, ids_seen, push_sig in candidates:
                if key not in watched:
                    continue
                if pulled is not None:
                    if key not in pulled:
                        continue
                    count, ids_seen, mine = pulled[key]
                else:
                    mine = bool(me) and me in ids_seen
                if count < watched[key]:
                    continue
                emitted_sig = (count, tuple(sorted(ids_seen)), bool(mine))
                with self._mu:
                    if self._reaction_emitted.get((mid, key)) == emitted_sig:
                        continue
                resolved.append((key, count, ids_seen, mine, push_sig, emitted_sig))
            if not resolved:
                return
            all_uids = {uid for _, _, ids_seen, _, _, _ in resolved for uid in ids_seen if uid and uid != me}
            missing = [uid for uid in all_uids if not self.names.peek("user:" + uid)]
            if missing:
                self.cache_chat_profiles(chat, missing)
                for uid in missing:
                    if not self.names.peek("user:" + uid):
                        self.user_name(uid, chat)
            event_base = {
                "chat_id": chat,
                "message_id": mid,
                "sender": meta.get("sender") or "",
                "sender_name": meta.get("sender_name") or "",
                "message_owner": bool(meta.get("owner")),
                "preview": meta.get("preview") or "",
                "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            }
            if meta.get("at"):
                event_base["message_at"] = meta["at"]
            if meta.get("thread"):
                event_base["thread"] = meta["thread"]
            if meta.get("root_id"):
                event_base["root_id"] = meta["root_id"]
            if actor_id:
                event_base["actor_id"] = actor_id
            topic_mode = (not p2p and info and ("chatMode" in info or "type" in info)
                          and self.U.decoders.is_thread_chat(info))
            self._add_chat_identity(event_base, meta, chat, p2p, info, topic_mode)
            self._add_chat_flags(event_base, chat, info)
            for key, count, ids_seen, mine, push_sig, emitted_sig in resolved:
                reactors = [{"id": uid, "name": self.names.peek("user:" + uid) or ""} for uid in ids_seen if uid]
                ev = {**event_base, "key": key, "count": count, "mine": mine, "reactors": reactors}
                if on_reaction(ev) is not False and pulled is not None:
                    with self._mu:
                        if push_sig[1] or push_sig[2]:
                            _store_recent(self._reaction_seen, (mid, key), push_sig)
                        _store_recent(self._reaction_emitted, (mid, key), emitted_sig)
        except Exception as e:
            log.warning("reaction push %s: %s", mid, e)

    def _add_chat_identity(self, out, source, chat, p2p, info, topic_mode):
        if p2p:
            owner = source.get("owner")
            peer = self.peer(chat, "" if owner else (source.get("sender") or ""))
            out["chat_kind"] = "self" if peer is None or chat == self.self_chat else "dm"
            out["chat"] = self.dm_name(chat, peer, "" if owner else source.get("sender_name"))
            tags = self.dm_tags(chat)
            if tags is not None:
                out["chat_tags"] = tags
        else:
            out["chat_kind"] = "group"
            out["chat"] = info.get("name") or ""
            if info and ("chatMode" in info or "type" in info):
                out["topic_group"] = bool(topic_mode)
            tags = chat_tags(info)
            if tags:
                out["chat_tags"] = tags
            if link := chat_link(info):
                out["chat_link"] = link

    def _add_chat_flags(self, out, chat, info):
        if "isRemind" in info:
            out["muted"] = not info["isRemind"]  # 免打扰 is isRemind off
        folded = self.folded(chat)
        if folded is not None:
            out["folded"] = folded

    def stop(self):
        with self._mu:
            self._stopping.set()
        self._pushes.stop()
        with self._mu:
            inflight = tuple(self._inflight_requests)
        # A future finishes only after its receive callback returns (or queues the message).
        wait_futures(inflight)

    def _deliver_doc_comments(self, payload, on_message):
        self.doc_feed.push(payload, on_message)

    def is_known_recalled(self, chat, mid):
        if not chat or not mid:
            return False
        with self._mu:
            return (chat, str(mid)) in self.recalled_msgs

    def is_no_trace_recalled(self, chat, mid):
        if not chat or not mid:
            return False
        with self._mu:
            return self.recalled_msgs.get((chat, str(mid))) == "no_trace"

    def _forget_recalled(self, chat, mid, *, no_trace=False):
        if not mid:
            return
        mid = str(mid)
        with self._chat_commit_lock(chat):
            changed = False
            with self._mu:
                if chat:
                    key = (chat, mid)
                    previous = self.recalled_msgs.get(key)
                    kind = "no_trace" if (no_trace or previous == "no_trace") else "recalled"
                    changed = previous != kind
                    _store_recent(self.recalled_msgs, key, kind)
                if mid in self.recent:
                    self.recent[mid] = (self.recent[mid][0], "")
                self.msg_meta.pop(mid, None)
            if changed:
                self.history.invalidate(chat, recalled_id=mid, no_trace=kind == "no_trace")

    @contextmanager
    def _chat_commit_lock(self, chat):
        with self._mu:
            entry = self._commit_locks.get(chat)
            if entry is None:
                entry = [threading.RLock(), 0]
                self._commit_locks[chat] = entry
            entry[1] += 1
        try:
            with entry[0]:
                yield
        finally:
            with self._mu:
                entry[1] -= 1
                if entry[1] == 0 and self._commit_locks.get(chat) is entry:
                    del self._commit_locks[chat]

    def _watch_inflight_request(self, fut):
        def done(f):
            with self._mu:
                self._inflight_requests.discard(f)
            if not f.cancelled() and (exc := f.exception()) is not None:
                log.warning("async request worker failed: %s", exc)
        fut.add_done_callback(done)

    def _deliver_body(self, msg, on_message, enrich_context=True, release_slot=False, deadline=None,
                      allow_emoji_fetch=True, context_unavailable=False):
        try:
            if self._stopping.is_set():
                enrich_context = False
            self.normalize(msg, enrich_context=enrich_context, deadline=deadline, _on_message=on_message,
                           allow_emoji_fetch=allow_emoji_fetch, context_unavailable=context_unavailable)
        except Exception as e:
            log.warning("message %s: %s", msg.get("msg_id"), e)
        finally:
            if release_slot:
                self._request_slots.release()

    def _deliver(self, msg, on_message, got=None):
        try:
            self._quick(msg, got)
        except Exception as e:
            log.warning("marking %s: %s", msg.get("msg_id"), e)
        self._deliver_body(msg, on_message)

    def _deliver_push(self, msg, on_message, got=None):
        if self.badge.hold(msg, on_message, got):
            return
        deadline = (got if got is not None else time.monotonic()) + request_context.REQUEST_CONTEXT_TIMEOUT
        try:
            self._quick(msg, got)
        except Exception as e:
            log.warning("marking %s: %s", msg.get("msg_id"), e)
        is_candidate = request_context.may_enrich(self, msg)
        if is_candidate and (time.monotonic() < deadline or lark_inbox.raw_id(msg.get("parent_id"))):
            future = None
            with self._mu:
                if not self._stopping.is_set():
                    if self._request_slots.acquire(blocking=False):
                        try:
                            future = self._request_pool.submit(self._deliver_body, msg, on_message, True, True, deadline)
                        except RuntimeError as exc:
                            self._request_slots.release()
                            log.warning("request context pool unavailable mid=%s: %s; delivering without context",
                                        msg.get("msg_id"), exc)
                        else:
                            self._inflight_requests.add(future)
                    else:
                        log.warning("request context queue saturated mid=%s; delivering without context", msg.get("msg_id"))
            if future is not None:
                self._watch_inflight_request(future)
                return
        self._deliver_body(
            msg, on_message, enrich_context=False, allow_emoji_fetch=False,
            context_unavailable=is_candidate and not self._stopping.is_set(),
        )

    def normalize(self, msg, *, enrich_context=True, deadline=None, _on_message=None, allow_emoji_fetch=True,
                  context_unavailable=False):
        """An upstream push message as the host's channel.receive message, or None."""
        mid, chat, sender = str(msg.get("msg_id") or ""), str(msg.get("chat_id") or ""), str(msg.get("from_id") or "")
        mtype = msg.get("msg_type")
        if not mid or not chat:
            return None
        with self._mu:
            inbox = self.history
        M = self.U.L.entities.Message
        no_trace_removed = bool(msg.get("isNoTraceRemoved") or msg.get("is_no_trace_removed"))
        recalled = message_view.is_removed(M, msg)
        edited = msg.get("status") == M.MODIFIED
        anonymous = bool(msg.get("anonymous") or message_view.is_anonymous(msg))
        if not recalled and self.is_known_recalled(chat, mid):
            return None
        if mtype == MSG_SYSTEM:
            if recalled:
                self._forget_recalled(chat, mid, no_trace=no_trace_removed)
            else:
                inbox.invalidate(chat)
            return None  # system notices appear in history without increasing the unread count
        with self._mu:
            if not edited and not recalled and self.sent_by_me(msg):
                return None
            seen_before = mid in self.recent
        p2p = msg.get("chat_type") == CHAT_P2P
        info = self.chat_info(chat)
        topic_mode = not p2p and self.U.decoders.is_thread_chat(info)
        root = message_view.topic_root(M, mid, lark_inbox.raw_id(msg.get("root_id")),
                                       msg.get("thread_message_type"), topic_mode=topic_mode, position=msg.get("position"))
        out = {"id": mid, "chat_id": chat, "sender": sender, "owner": bool(self.me) and sender == self.me}
        if anonymous or msg.get("from_type") not in (None, "", 0, M.USER):
            out["not_person"] = True
        if root:
            out["root_id"] = root
            out["thread_id"] = lark_inbox.raw_id(msg.get("thread_id")) or root
        if not topic_mode:
            if pos := history.inbox_position("m", msg.get("position"),
                                             {"badgeCount": msg.get("badge_count"), "isBadged": msg.get("is_badged")}):
                out["inbox_position"] = pos
        created, updated = int(msg.get("create_time") or 0), int(msg.get("update_time") or 0)
        if edited or recalled or seen_before or (mtype == message_view.CARD and created and updated > created):
            out["updated"] = True
        data = msg.get("content_data") or {}
        if recalled:
            view = history._recalled_view()
            text = preview = history.RECALLED_TEXT
            out["view"] = view
            out["preview"] = preview
        else:
            view, preview = self.describe_message(msg, allow_emoji_fetch=allow_emoji_fetch)
            if view:
                out["view"] = view
                if view.get("kind") == "calendar":
                    actions.enrich_calendars(self, [(msg, out)])
            if preview:
                out["preview"] = preview
            if mtype in (richtext.MSG_POST, MSG_TEXT):
                text, mention, mentions = self._written_details(sender, data, allow_emoji_fetch=allow_emoji_fetch)
                if mentions:
                    out["mentions"] = mentions
                if not p2p and self.me:
                    users = richtext.at_users(self.U.L, data.get("richText"), complete=True)
                    if users is not None:
                        out["other_mention"] = bool(users - {self.me})
                    directed = self.other_trigger_enabled and any(m.get("target") == "self" for m in mentions)
                    if (sender != self.me and sender and not out.get("updated")
                            and not out.get("other_mention", True) and (directed or is_request(text, self.trigger or "/ai"))):
                        key = "sender_type:" + sender
                        if self.names.peek(key) is None:
                            self.cache_chat_profiles(chat, [sender], required=True)
                        if (sender_type := self.names.peek(key)) is not None:
                            out["human_sender"] = sender_type == CHATTER_USER
                if mention:
                    out["mention"] = True
                    # A self @-mention is also an @me event, so Duomu-side
                    # "only @me" rules match it when the switch is on.
                    out["at_me"] = True
                elif sender != self.me and self._at_me(data):
                    out["at_me"] = True
            elif mtype in (MSG_IMAGE, MSG_FILE):
                text = ""
                if not out.get("updated") and not self.ignored and not request_context.is_stale(msg):
                    key = message_view.resource_key(self.U.media, mtype, data)
                    if key:
                        ref = {"message_id": mid, "kind": "image" if mtype == MSG_IMAGE else "file", "key": key}
                        if mtype == MSG_FILE and data.get("name"):
                            ref["name"] = str(data["name"])
                        out["media_refs"] = [ref]
                    elif data:
                        out["unsupported"] = ["图片（没能下载）" if mtype == MSG_IMAGE else "文件 %s（没能下载）" % data.get("name", "")]
            else:
                text = preview
        out["text"] = text
        parent_raw = str(msg.get("parent_id") or "")
        if parent_raw == "0":
            parent_raw = ""
        in_topic = bool(root and root != mid and self.group_topics)
        parent = "" if recalled else reply_view.parent_id(
            msg, {"threadMessageType": msg.get("thread_message_type"), "_thread": topic_mode, "_root": root}, M)
        if parent:  # from the push itself: the quoted text below may be missing or recalled
            out["quoted_id"] = parent
        if not recalled:
            quoted = None
            original = None
            cached_chat = ""
            if parent_raw:
                with self._mu:
                    if (chat, parent_raw) not in self.recalled_msgs:
                        original = self.msg_meta.get(parent_raw)
                        cached_chat = (original or {}).get("chat_id") or self.msg_chat.get(parent_raw) or ""
                        if not cached_chat or cached_chat == chat:
                            quoted = self.recent.get(parent_raw)
            if quoted and quoted[1]:
                cached_row = {
                    "id": parent_raw,
                    "chat_id": cached_chat,
                    "root_id": (original or {}).get("root_id") or quoted[0] or "",
                    "thread_id": (original or {}).get("thread_id") or "",
                    "at": (original or {}).get("at") or "",
                    "text": quoted[1],
                }
                verdict = request_context.quote_verdict(
                    cached_row, M=M, adapter=self, chat=chat, in_topic=in_topic, root=root,
                    tid=str(out.get("thread_id") or ""), p2p=p2p, topic_mode=topic_mode,
                    cur_ms=history.message_at_ms(msg), cur_id=mid, cur_pos=int(msg.get("position") or 0),
                    allow_missing_at=not bool((original or {}).get("at")),
                )
                if verdict == "ok":
                    out["quote"] = quoted[1]
                    if parent and original and original.get("chat_id") == chat:
                        quote = reply_view.quotation(parent, original["sender_name"], quoted[1], original["preview"])
                        if quote:
                            out["reply_quote"] = quote
        if self.group_topics and not p2p:
            # A group topic is a conversation of its own: the one it is in, or the one its answer opens under it.
            out["thread"] = root or mid
        if not recalled:
            media_seen = None
            if mtype in (richtext.MSG_POST, MSG_TEXT, message_view.forward_view.MERGE_FORWARD):
                media_seen = request_context.collect_own_media_refs(self, msg, out)
            if enrich_context and mtype in (richtext.MSG_POST, MSG_TEXT):
                request_context.enrich(
                    self, msg, out, media_seen, topic_mode=topic_mode,
                    deadline=deadline, stop_event=self._stopping,
                )
            elif context_unavailable and mtype in (richtext.MSG_POST, MSG_TEXT) and request_context.is_candidate_request(self, msg, out):
                out["context_unavailable"] = True
        if sender and (avatar := self.user_pictures(chat, [sender]).get(sender)):
            out["sender_avatar"] = avatar
        out["sender_name"] = self.user_name(sender, chat)
        self._add_chat_identity(out, out, chat, p2p, info, topic_mode)
        pic = self.dm_picture(chat) if p2p else self.group_picture(info)
        if is_profile_sender(self.names, M, sender, msg.get("from_type"), recalled=recalled, anonymous=anonymous):
            out["profile_sender"] = True
        if pic:
            out["chat_avatar"] = pic
        self._add_chat_flags(out, chat, info)
        if at := history.message_at(msg):
            out["at"] = at
        link_msg = msg if not recalled and mtype in (richtext.MSG_POST, MSG_TEXT) else None
        if link_msg is not None:
            if out.get("view") is not None:
                out["view"] = dict(out["view"])
            inbox.previews.enrich([(link_msg, out)])
        with self._chat_commit_lock(chat):
            if inbox is not self.history:
                return None
            if not recalled:
                if self.is_known_recalled(chat, mid):
                    return None
                if parent_raw and self.is_known_recalled(chat, parent_raw):
                    out.pop("quote", None)
                    out.pop("reply_quote", None)
                for field, id_key in (("context", "id"), ("media_refs", "message_id")):
                    if not out.get(field):
                        continue
                    kept = [r for r in out[field] if not self.is_known_recalled(chat, str(r.get(id_key) or ""))]
                    if kept:
                        out[field] = kept
                    else:
                        out.pop(field, None)
                inbox.invalidate(chat, edited_id=mid if edited else "")
                history.remember(self, mid, view, text)
                self._remember(mid, root, text, again=True)
                self._remember_meta(mid, {
                    "chat_id": chat,
                    "p2p": p2p,
                    "sender": sender,
                    "sender_name": out.get("sender_name") or "",
                    "owner": bool(out.get("owner")),
                    "preview": (out.get("preview") or out.get("text") or "")[:500],
                    "root_id": out.get("root_id") or "",
                    "thread_id": out.get("thread_id") or "",
                    "thread": out.get("thread") or "",
                    "at": out.get("at") or "",
                })
                if root and root != mid:
                    entry = {k: out[k] for k in HISTORY_FIELDS if k in out}
                    inbox.saw_topic_reply(chat, msg, entry)
                    self.native_inbox.invalidate(chat)
            else:
                self._forget_recalled(chat, mid, no_trace=no_trace_removed)
                self.native_inbox.invalidate(chat)
                self._remember(mid, root, "", again=True)
            if _on_message is not None:
                try:
                    _on_message(out)
                except Exception as exc:
                    log.warning("deliver message %s: %s", mid, exc)
        return out

    def _remember(self, mid, root, text, again=False):
        """Keeps a message's topic root and text; False when it was kept already (unless again)."""
        with self._mu:
            if mid in self.recent and not again:
                return False
            self.recent[mid] = (root, text)
            while len(self.recent) > RECENT_MOST:
                self.recent.popitem(last=False)
            return True

    def chats_now(self, chats):
        """Chats as Feishu has them right now (not the hour-old ones names use), by id."""
        out = {}
        ids = [c for c in chats if str(c).isdigit()]
        for i in range(0, len(ids), READ_BATCH):
            r = self._gateway_api(lark_inbox.require_client(self), "chats.PullChatsByIdsRequest", {"chatIds": ids[i:i + READ_BATCH]}) or {}
            out.update(r.get("chats") or {})
        return out

    def unread(self, chats, known=None):
        """Each chat's unread count in Feishu, and whether an unread message there @-mentions you or
        everyone; chats it doesn't know are left out. When the @ list can't be read, at_me isn't said."""
        try:
            at, at_token = self._at_chats_snapshot()
        except Exception as e:
            log.warning("unread @ messages: %s", e)
            at, at_token = None, None
        known_chats = self.chats_now(chats) if known is None else known
        stale_groups = [k for k, v in known_chats.items()
                        if v.get("type") != CHAT_P2P and self.names.peek("feedcard:" + k, ttl=CHAT_STATE_TTL) is None]
        if stale_groups:
            self.refresh_folded(stale_groups)
        out, looked = {}, 0
        sample = history.read_sample()
        for k, v in known_chats.items():
            self.names.put("chatinfo:" + k, v)
            out[k] = {"unread": unread_of(v)}
            stream = "t" if v.get("chatMode") == CHAT_TOPICS else "m"
            if boundary := history.read_boundary(v, stream, self.me):
                out[k]["boundary"] = {**boundary, **sample}
            if at is not None:
                out[k]["at_me"] = k in at
            if "isRemind" in v:
                out[k]["muted"] = not v["isRemind"]
            if v.get("type") == CHAT_P2P:
                # A direct chat's name and picture are the other person's: a call each, so a few an answer.
                if k != self.self_chat and self.names.peek("chatters:" + k) is None:
                    if looked >= DM_LOOKUPS_A_SYNC:
                        continue
                    looked += 1
                peer = self.peer(k)
                if peer is None or peer[0]:
                    out[k]["name"] = self.dm_name(k, peer)
                tags = self.dm_tags(k)
                if tags is not None:
                    out[k]["tags"] = tags
                pic = self.dm_picture(k)
            else:
                if v.get("name"):
                    out[k]["name"] = v["name"]
                if "chatMode" in v or "type" in v:
                    out[k]["topic_group"] = bool(self.U.decoders.is_thread_chat(v))
                folded = self.names.peek("feedcard:" + k, ttl=CHAT_STATE_TTL)
                if folded in ("folded", "open"):
                    out[k]["folded"] = folded == "folded"
                pic = self.group_picture(v)
            if pic:
                out[k]["avatar"] = pic
        if at is not None and not self._at_chats_token_current(at_token):
            # A read-position write or account/client switch invalidated the @
            # snapshot while unread() was blocked in chats_now/refresh_folded/chatters.
            # Refresh against the current generation or omit at_me so stale at_me=True
            # never reaches the Hub.
            try:
                fresh_at, fresh_token = self._at_chats_snapshot()
            except Exception as e:
                log.warning("unread @ messages refresh: %s", e)
                fresh_at, fresh_token = None, None
            if fresh_at is not None and self._at_chats_token_current(fresh_token):
                for k, item in out.items():
                    item["at_me"] = k in fresh_at
            else:
                for item in out.values():
                    item.pop("at_me", None)
        return out

    def personal_account(self):
        client = self.client
        return self._personal_account(client)

    def _personal_account(self, client):
        user = client.auth.user_id if client is not None else ""
        return f"{self.region}:{user}" if user else ""

    def verify_bot_dm(self, account, chat, code):
        if not (account and self.personal_account() == account and chat.isdigit() and code):
            return False
        if self.chat_info(chat).get("type") != CHAT_P2P or chat == self.self_chat:
            return False
        people = self.chatters(chat)
        peers = [entry for uid, entry in people.items() if uid != self.me]
        if len(peers) != 1 or not peers[0][2]:
            return False
        self.history.invalidate(chat)
        self.native_inbox.invalidate(chat)
        rows = self.inbox_recent(chat).get("messages", [])
        return self.personal_account() == account and any(
            row.get("chat_id") == chat and row.get("owner") is True
            and row.get("sender") == self.me and row.get("text") == code for row in rows)

    def post_bot_dm_text(self, account, chat, text):
        client = self.client
        if not (account and self._personal_account(client) == account and chat.isdigit() and text):
            raise NotSent("飞书本人账号或私聊已变更")
        U = self.U
        packet = U.builders.build_send_message_packet(text, chat, U.ids.generate_long_request_id())
        req = U.P.PutMessageRequest()
        req.ParseFromString(packet.payload)
        self._record_own_cid(req.cid)
        return self._put(packet, client=client)
