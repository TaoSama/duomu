"""Native inbox operations on the logged-in Feishu Web Gateway."""

from collections import OrderedDict
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from contextvars import ContextVar
import logging
import re
import threading
import time
import unicodedata

import asker_department
import message_view
import peer
import richtext
import user_profile
from read_ahead import beside, one_read, same_sign_in

log = logging.getLogger("larkx")

RECENT_EMOJI_TTL = 60
REACTION_NAMES_MAX = 2
REACTION_BATCH = 50
INBOX_READ_TTL = 10
FAILED_READ_TTL = 1
INBOX_READ_MAX = 64
TOPIC_WINDOW = 50
TOPIC_PREVIEW_REPLIES = 3
UNCERTAIN_RECALL = "撤回结果不确定，请到飞书确认"
RECALL_READBACK_WAITS = (0, 0.25, 0.5)
UNCERTAIN_FORWARD = "没有收到转发回执，消息可能已经转发，请到飞书确认"
UNCERTAIN_URGENT = "未收到加急回执，可能已发送，请到飞书确认"
UNCERTAIN_ADD_MEMBERS = "未收到拉人进群回执，部分或全部成员可能已加入群聊，请到飞书确认"
ADD_MEMBERS_READBACK_WAITS = (0, 0.25)
SEARCH_USERS_DEFAULT_LIMIT = 10
SEARCH_USERS_MAX_RETURN = 20
ADD_CHAT_MEMBERS_MAX = 20
SEARCH_ENTITY_USER = 1  # usearch.SearchEntityType.USER
SEARCH_ABNORMAL_NOTICE = {
    1: "请求已取消",
    2: "版本切换",
    3: "搜索词过长",
}
HIGHLIGHT_TAG_RE = re.compile(r"</?(?:h|em|b|mark)>", re.IGNORECASE)
USER_BLOCK_STATUS = {
    1: "be_blocked",
    2: "cross_tenant_deny",
    3: "same_tenant_deny",
    4: "crypto_chat_deny",
    5: "blocked",
    6: "no_friendship",
    7: "privacy_setting",
    8: "target_privacy_setting",
    10: "external_coordinate_ctl",
    11: "target_external_coordinate_ctl",
}
URGENT_TYPES = {"app": 1, "sms": 2, "phone": 3}  # entities.Urgent.Type
URGENT_SELECT_SOME = 1  # urgent.PutUrgentRequest.SelectType.SELECT_SOME_CHATTER
PULL_URGENT_SELECT_ALL = 1  # urgent.PullSelectUrgentChattersRequest.SelectType.SELECT_ALL_CHATTER
CHAT_MEMBERS_MAX_PAGES = 10
CHAT_MEMBERS_PAGE_LIMIT = 100
CHAT_MEMBERS_MAX_RETURN = 200
URGENT_USERS_MAX = 200
CHATTER_TYPE_USER = 1  # entities.ChatterType.USER
CHATTER_TYPE_BOT = 2  # entities.ChatterType.BOT
URGENT_RESTRICTION_FIELDS = (
    ("emptyPhoneCount", "emptyPhoneChatterIds", "empty_phone"),
    ("emptyNameCount", "emptyNameChatterIds", "empty_name"),
    ("userSettingNotSmsPhoneCount", "userSettingNotSmsPhoneChatterIds", "setting_off"),
    ("crossFailedCount", "crossChatterIds", "cross_tenant"),
    ("externalNotFriendCount", "externalNotFriendChatterIds", "external"),
)
EMOJI_KEY_MAX = 256
READ_POOL = ThreadPoolExecutor(max_workers=8)
INBOX_LOCALES = {"zh": "zh_CN", "en": "en_US"}
INBOX_GATEWAY_LOCALE = ContextVar("inbox_gateway_locale", default="")


def inbox_locale(lang):
    return INBOX_LOCALES.get(lang, "") if isinstance(lang, str) else ""


@contextmanager
def gateway_locale(locale):
    token = INBOX_GATEWAY_LOCALE.set(locale)
    try:
        yield
    finally:
        INBOX_GATEWAY_LOCALE.reset(token)


def raw_id(value):
    value = str(value or "")
    return value if value.isascii() and value.isdecimal() and value != "0" and len(value) <= 20 else ""


def topic_ids_match(root, tid, row_root, row_tid):
    return not ((row_root and row_root != root) or (row_tid and tid and row_tid != tid))


def _topic_member(raw, chat, root, tid):
    row_root, row_tid = raw_id(raw.get("rootId")), raw_id(raw.get("threadId"))
    return (_matches_chat(raw, chat) and topic_ids_match(root, tid, row_root, row_tid)
            and (str(raw.get("id") or "") == root or row_root == root or row_tid == tid
                 or raw_id(raw.get("_root")) == root or raw_id(raw.get("_thread")) == tid))


def _count(value):
    try:
        return max(0, int(value or 0))
    except (TypeError, ValueError):
        return 0


def _urgent_context(adapter, chat, mid):
    client = require_client(adapter)
    owner = str(client.auth.user_id or adapter.me or "")
    raw = pull_message(adapter, client, chat, mid)
    if not owner or str(raw.get("fromId") or "") != owner:
        raise ValueError("只能加急本人发送的飞书消息")
    if not urgentable(adapter, raw, owner):
        raise ValueError("这条飞书消息暂不可加急")
    info = (adapter.chats_now([chat]) or {}).get(chat) or {}
    if not info:
        raise ValueError("飞书里没有这个会话或当前账号无权查看")
    if not _can_create_urgent(info, owner):
        raise ValueError("当前群设置仅群主和管理员可发起加急")
    return client, owner, raw, info


def require_client(adapter):
    client = adapter.client
    if client is None:
        raise peer.Error("not_signed_in", "飞书尚未登录，请在接入页检查连接状态")
    same_sign_in()
    return client


class GatewayRefused(ValueError):
    def __init__(self, status):
        super().__init__("飞书拒绝操作（状态 %s）" % status)
        self.status = status


def _request(adapter, method, data, *, forwarding=False, uncertain_message="", client=None, require_payload=False):
    """Decode the status before the payload so a gateway refusal can't look like success."""
    import requests
    from google.protobuf.message import DecodeError
    if client is None:
        client = require_client(adapter)
    U = adapter.U
    gateway = U.gateway
    cmd, req, response = gateway.resolve_cmd(method)
    message = data if isinstance(data, req) else gateway.request_from_dict(req, data)
    pkt = gateway.build_packet(cmd, U.ids.generate_long_request_id(), req_msg=message)
    message_if_uncertain = UNCERTAIN_FORWARD if forwarding else uncertain_message
    uncertain = (peer.Error("uncertain", message_if_uncertain) if message_if_uncertain
                 else ValueError("飞书网关没有确认操作"))
    try:
        raw = client._gateway_post(pkt)
    except requests.exceptions.HTTPError as e:
        status = e.response.status_code if e.response is not None else 0
        if method == user_profile.LARK_PROFILE and status in (401, 403):
            raise user_profile.ProfileDenied(user_profile.UNAVAILABLE) from e
        if 400 <= status < 500 and not (message_if_uncertain and status == 408):
            if forwarding and status == 403:
                raise ValueError("飞书拒绝转发，请检查这条消息和目标会话的转发权限（HTTP 403）") from e
            raise ValueError("飞书拒绝操作（HTTP %s）" % status) from e
        raise uncertain from e
    except requests.exceptions.RequestException as e:
        raise uncertain from e
    if not raw:
        raise uncertain
    try:
        reply = U.P.Packet.FromString(raw)
        if reply.status:
            if method == user_profile.LARK_PROFILE and reply.status in (401, 403):
                raise user_profile.ProfileDenied(user_profile.UNAVAILABLE)
            if forwarding and reply.status == 403:
                raise ValueError("飞书拒绝转发，请检查这条消息和目标会话的转发权限（状态 403）")
            raise GatewayRefused(reply.status)
        if require_payload and not reply.payload:
            raise uncertain
        return gateway.response_to_dict(response, reply.payload) if reply.payload else {}
    except DecodeError as e:
        raise uncertain from e


class GatewayStatusError(peer.Error):
    def __init__(self, status):
        super().__init__("gateway_read_failed", "gateway status %s" % status)
        self.status = status


def gateway_api(adapter, client, method, params):
    """Calls a gateway RPC while checking outer Packet.status before decoding payload on real LarkClient."""
    lark_client_cls = getattr(getattr(getattr(adapter, "U", None), "client", None), "LarkClient", None)
    if (lark_client_cls is not None
            and getattr(type(client), "api", None) is lark_client_cls.api
            and "api" not in getattr(client, "__dict__", {})):
        cmd, req_cls, resp_cls = adapter.U.gateway.resolve_cmd(method)
        req_msg = adapter.U.gateway.request_from_dict(req_cls, params or {}) if req_cls is not None else None
        pkt = adapter.U.gateway.build_packet(cmd, adapter.U.ids.generate_long_request_id(), req_msg=req_msg)
        raw = client._gateway_post(pkt)
        if not raw:
            raise peer.Error("gateway_read_failed", "飞书网关返回空响应")
        resp_pkt = adapter.U.P.Packet.FromString(raw)
        if resp_pkt.status:
            raise GatewayStatusError(resp_pkt.status)
        if resp_cls is not None and resp_pkt.payload:
            return adapter.U.gateway.response_to_dict(resp_cls, resp_pkt.payload)
        return adapter.U.decoders.protobuf_to_dict(resp_pkt)
    reply = client.api(method, params) or {}
    if isinstance(reply, dict) and reply.get("status"):
        raise GatewayStatusError(reply["status"])
    return reply


def _matches_chat(raw, chat):
    ids = [str(raw[key]) for key in ("chatId", "channelId") if raw.get(key) not in (None, "", 0, "0")]
    return bool(ids) and all(value == chat for value in ids)


def pull_message(adapter, client, chat, mid):
    reply = _request(adapter, "messages.PullMessagesByIdsRequest", {"messageIds": [mid]},
                     client=client, require_payload=True)
    raw = (reply.get("messages") or {}).get(mid)
    if not raw or str(raw.get("id") or "") != mid or not _matches_chat(raw, chat):
        raise ValueError("找不到当前会话里的这条飞书消息")
    return raw


def recallable(adapter, raw, owner):
    from google.protobuf.message import DecodeError

    entities = adapter.U.L.entities
    message = entities.Message
    if (not owner or str(raw.get("fromId") or "") != owner or raw.get("fromType") == message.BOT
            or raw.get("type") not in (message.TEXT, message.POST)
            or raw.get("status", message.NORMAL) not in (message.NORMAL, message.MODIFIED)
            or not raw_id(raw.get("id")) or raw.get("isRemoved") or raw.get("isNoTraceRemoved")):
        return False

    disabled = message.DisabledAction
    actions = (raw.get("disabledAction") or {}).get("actions") or {}
    for key, action in actions.items():
        if (str(key) in (str(disabled.ALL_ACTION), str(disabled.RECALL))
                and action.get("displayMode") in (disabled.DISABLE, disabled.INVISIBLE)):
            return False

    if raw["type"] == message.TEXT:
        return True
    content = raw.get("content")
    if not content:
        return False
    try:
        return not entities.PostContent.FromString(content).isGroupAnnouncement
    except (DecodeError, TypeError):
        return False


def urgentable(adapter, raw, owner):
    entities = adapter.U.L.entities
    message = entities.Message
    system_type = getattr(message, "SYSTEM", 6)
    if (not owner or str(raw.get("fromId") or "") != owner or raw.get("fromType") == message.BOT
            or raw.get("type") in (None, system_type)
            or raw.get("status", message.NORMAL) not in (message.NORMAL, message.MODIFIED)
            or not raw_id(raw.get("id")) or raw.get("isRemoved") or raw.get("isNoTraceRemoved")):
        return False
    disabled = getattr(message, "DisabledAction", None)
    actions = (raw.get("disabledAction") or {}).get("actions") or {}
    if disabled and actions:
        for key, action in actions.items():
            if (str(key) in (str(disabled.ALL_ACTION), str(disabled.SEND_URGENT))
                    and action.get("displayMode") in (disabled.DISABLE, disabled.INVISIBLE)):
                return False
    return True


def message_at_ids(adapter, raw, content_data=None):
    owner = str(raw.get("fromId") or "")
    seen = []
    for uid in raw.get("atUserIdList") or ():
        s = raw_id(uid)
        if s and s != owner and s not in seen:
            seen.append(s)
    rich = (content_data or {}).get("richText") if isinstance(content_data, dict) else None
    if rich is None and raw.get("content"):
        try:
            decoded = message_view.decode(adapter.U, raw, str(raw.get("chatId") or ""))
            rich = (decoded.get("content_data") or {}).get("richText")
        except Exception:
            rich = None
    if isinstance(rich, dict):
        for uid in richtext.at_users(adapter.U.L, rich) or ():
            s = raw_id(uid)
            if s and s != owner and s not in seen:
                seen.append(s)
    return seen


def _avatar_url(image):
    if not isinstance(image, dict):
        return ""
    for part in ("thumbnail", "origin"):
        for url in (image.get(part) or {}).get("urls") or ():
            if str(url).startswith("https://"):
                return str(url)
    return ""


def _chatter_row(sid, person, *, nick="", recent=False):
    chatter_bot = 2
    name = str(person.get("localizedName") or person.get("name") or "").strip()
    display = nick or name or "飞书用户"
    pinyin = " ".join(filter(None, (
        str(person.get("namePinyin") or "").strip(),
        str(person.get("namePy") or "").strip(),
        str(person.get("enUsName") or "").strip(),
        name if nick and name != nick else "",
    )))
    accept_sms = person.get("acceptSmsPhoneUrgent")
    return {
        "id": sid,
        "name": display,
        **({"nickname": nick} if nick and nick != name else {}),
        **({"pinyin": pinyin} if pinyin else {}),
        **({"avatar": url} if (url := _avatar_url(person.get("avatar") or person.get("avatarImage"))) else {}),
        **({"recent": True} if recent else {}),
        **({"bot": True} if person.get("type") == chatter_bot else {}),
        "sms_phone": True if accept_sms is None else bool(accept_sms),
    }


def _can_manage_chat(info, owner):
    return bool(owner) and (str(info.get("ownerId") or "") == owner or bool(info.get("isAdmin")))


def _can_at_all(info, owner, chat_entity):
    if not info or info.get("type") == chat_entity.P2P:
        return False
    setting = (info.get("chatEntitySetting") or {}).get("atAllPermissionSetting")
    only_owner = chat_entity.ChatEntitySetting.AtAllPermissionSetting.ONLY_OWNER if hasattr(chat_entity, "ChatEntitySetting") else 2
    return setting != only_owner or _can_manage_chat(info, owner)


def _can_create_urgent(info, owner):
    setting = (info.get("chatEntitySetting") or {}).get("createUrgentSetting")
    # entities.ChatEntitySetting.CreateUrgentSetting.ONLY_MANAGER == 2
    return setting != 2 or _can_manage_chat(info, owner)


class Inbox:
    def __init__(self, adapter):
        self.adapter = adapter
        self.lock = threading.Lock()
        self.mru_lock = threading.Lock()
        self.mru = (0, [])
        self.reads = OrderedDict()
        self.read_generation = 0
        self.profile_action = user_profile.ProfileAction(self)
        self.recall_pending = set()
        self.recall_requested = set()  # A write that may have arrived is never sent again in this session.

    def invalidate(self, chat):
        with self.lock:
            self.read_generation += 1
            for key in list(self.reads):
                if key[1] == chat:
                    del self.reads[key]

    def _cached(self, key, read):
        with self.lock:
            hit = self.reads.get(key)
            if hit and hit[0] > time.monotonic():
                self.reads.move_to_end(key)
                return hit[1]
            generation = self.read_generation
        found = read()
        self._keep(key, found, INBOX_READ_TTL, generation)
        return found

    def _keep(self, key, found, ttl, generation):
        same_sign_in()
        with self.lock:
            # A write that occurred during this read may have already invalidated it.
            if generation == self.read_generation:
                self.reads[key] = (time.monotonic() + ttl, found)
                self.reads.move_to_end(key)
                while len(self.reads) > INBOX_READ_MAX:
                    self.reads.popitem(last=False)

    @one_read()
    def recent(self, chat, before="", lang="", keep=True):
        adapter = self.adapter
        locale = inbox_locale(lang)
        require_client(adapter)
        if not raw_id(chat):
            return {"messages": adapter.history.recent(chat, locale=locale)}
        if before:
            with gateway_locale(locale):
                messages, history, _ = adapter.history.page(chat, before, locale=locale)
            self.enrich_reactions(chat, messages)
            return {"messages": messages, "history": history}
        # One after the other, beside the chat and the messages, which have to be: after those,
        # the rest of the chat has the room.
        picker = beside(READ_POOL, lambda: (adapter.emojis(), self._recent_emoji()))
        with gateway_locale(locale):
            messages, history, topic_mode = adapter.history.page(chat, locale=locale, keep=keep, reactions=True)
        self.enrich_reactions(chat, messages)
        result = {"messages": messages, "history": history, "lark": self.emoji_catalog(*picker(), topic_mode)}
        if history and (name := history.get("chat_name")):
            result["history"] = {key: value for key, value in history.items() if key != "chat_name"}
            result["chat"] = {"name": name}
        return result

    @staticmethod
    def emoji_catalog(emojis, recent, topic_mode=False):
        return {"topic_mode": topic_mode, "recent_emoji": recent,
                "emoji": [{"key": key, "label": label, "url": url} for key, (label, url) in emojis.items()]}

    def emoji_picker(self):
        return self.emoji_catalog(self.adapter.emojis(), self._recent_emoji())

    def _recent_emoji(self):
        with self.mru_lock:
            expires, previous = self.mru
            if expires > time.monotonic():
                return list(previous)
            try:
                out = require_client(self.adapter).api("reactions.PullUserMRUReactionsRequest", {}) or {}
                keys = list(dict.fromkeys(key for key in out.get("userMruReactions", []) if key))
            except peer.Error:
                raise
            except Exception as e:
                log.warning("recent emoji: %s", e)
                keys = previous
            self.mru = (time.monotonic() + RECENT_EMOJI_TTL, keys)
            return list(keys)

    @staticmethod
    def _reaction_batches(messages):
        by_id = {row["id"]: row for row in messages if raw_id(row["id"])
                 and (row.get("view") or {}).get("kind") not in ("system", "recalled")}
        ids = sorted(by_id)
        return by_id, [ids[i:i + REACTION_BATCH] for i in range(0, len(ids), REACTION_BATCH)]

    def prime_reactions(self, chat, messages):
        """Reads what enrich_reactions is about to use, for everyone waiting for this window."""
        for batch in self._reaction_batches(messages)[1]:
            key = ("reactions", chat, tuple(batch))
            with self.lock:
                generation = self.read_generation
            try:
                try:
                    self._cached(key, lambda: self._reactions(chat, batch))
                except peer.Error:
                    raise
                except Exception as e:
                    log.warning("reactions in %s: %s", chat, e)
                    # None this time, rather than the same request again at once.
                    self._keep(key, {}, FAILED_READ_TTL, generation)
            except peer.Error:
                return  # signed out, or as someone else: enrich_reactions says so

    def enrich_reactions(self, chat, messages):
        by_id, batches = self._reaction_batches(messages)
        for batch in batches:
            try:
                rows = self._cached(("reactions", chat, tuple(batch)), lambda: self._reactions(chat, batch))
                for mid, reactions in rows.items():
                    by_id[mid]["reactions"] = reactions
            except peer.Error:
                raise
            except Exception as e:
                log.warning("reactions in %s: %s", chat, e)

    def _reactions(self, chat, ids):
        adapter = self.adapter
        response = require_client(adapter).api("reactions.PullReactionsRequest", {
            "messageIds": ids, "fetchUsers": True, "fetchChatters": True,
        }) or {}
        if response.get("status"):
            raise ValueError("飞书未能返回表情回应")
        own = {}
        for item in response.get("selfReactionStatus") or []:
            if not item.get("userId") or str(item["userId"]) == adapter.me:
                identity = str(item.get("messageId")), item.get("reactionType")
                stamp = _count(item.get("nanoUpdateTime"))
                if identity not in own or stamp >= own[identity][0]:
                    own[identity] = (stamp, not item.get("isCancelled", False))
        reactions = {mid: [] for mid in ids}
        with_names = []
        for entry in response.get("messageReactions") or []:
            mid = str(entry.get("messageId"))
            if mid not in reactions:
                continue
            for item in entry.get("reactions") or []:
                key, count = item.get("type"), _count(item.get("count"))
                if not key or not count:
                    continue
                ids_seen = list(dict.fromkeys(str(uid) for users in (item.get("userIds"), item.get("chatterIds"))
                                              for uid in users or [] if uid))
                status = own.get((mid, key))
                mine = status[1] if status else bool(adapter.me) and adapter.me in ids_seen
                if status and not mine:
                    ids_seen = [uid for uid in ids_seen if uid != adapter.me]
                row = {"key": key, "count": count, "mine": mine}
                if count <= REACTION_NAMES_MAX and len(ids_seen) == count:
                    with_names.append((row, ids_seen))
                reactions[mid].append(row)
        names = self._reaction_names(chat, {uid for _, uids in with_names for uid in uids})
        for row, ids_seen in with_names:
            display = [names.get(uid, "") for uid in ids_seen]
            if all(display):
                row["names"] = display
        return reactions

    def _reaction_names(self, chat, users):
        adapter = self.adapter
        names = adapter.names
        adapter.cache_chat_profiles(chat, (uid for uid in users if uid != adapter.me and not names.peek("user:" + uid)))
        return {uid: ("你" if uid == adapter.me else names.peek("user:" + uid)) for uid in users}

    def _resolve_topic_thread_id(self, chat, mid):
        raw = self.message(chat, mid)
        M = self.adapter.U.L.entities.Message
        topic_mode = require_client(self.adapter).is_thread_chat(chat)
        root = message_view.topic_root(M, mid, raw_id(raw.get("rootId")), raw.get("threadMessageType"),
                                       topic_mode=topic_mode, position=raw.get("position"))
        tid = raw_id(raw.get("threadId")) if (topic_mode or root) else ""
        if not tid:
            raise ValueError("这条消息还没有可打开的话题")
        return tid

    def quote_message(self, chat, mid):
        """Read a same-chat message, including removal markers and system messages."""
        if not raw_id(chat) or not raw_id(mid):
            raise ValueError("无效的飞书消息")
        reply = gateway_api(self.adapter, require_client(self.adapter), "messages.PullMessagesByIdsRequest", {"messageIds": [mid]}) or {}
        raw = (reply.get("messages") or {}).get(mid)
        if not raw or str(raw.get("id") or "") != mid or not _matches_chat(raw, chat):
            raise ValueError("该消息不可操作或不属于当前会话")
        return raw

    def message(self, chat, mid):
        raw = self.quote_message(chat, mid)
        M = self.adapter.U.L.entities.Message
        if raw.get("status") == M.DELETED or raw.get("type") in (None, M.SYSTEM):
            raise ValueError("该消息不可操作或不属于当前会话")
        return raw

    def topic(self, chat, tid, mid=""):
        if not raw_id(chat) or not raw_id(tid):
            raise ValueError("无效的飞书话题")
        reply = gateway_api(self.adapter, require_client(self.adapter), "thread.PullThreadsByIDsRequest", {
            "threadIds": [tid], "lastMessageCount": TOPIC_PREVIEW_REPLIES,
        }) or {}
        topic = (reply.get("threads") or {}).get(tid)
        if not topic or str(topic.get("id") or "") != tid or str(topic.get("channelId") or "") != chat:
            raise ValueError("该话题不可操作或不属于当前会话")
        root = raw_id(topic.get("rootMessageId"))
        if not root or (mid and mid != root):
            raise ValueError("飞书话题与所选消息不一致")
        return root, topic, reply

    def comments(self, chat, tid, mid, comment_id="", *, locale=""):
        root, topic, reply = self.topic(chat, tid, mid)
        history = self.adapter.history
        rows = {rid: {**raw, "_root": root, "_thread": tid}
                for rid, raw in history.thread_rows(chat, reply, self.adapter.me).items()
                if _topic_member(raw, chat, root, tid)}
        start = _count(topic.get("messageStartPosition"))
        last = _count(topic.get("lastVisibleMessagePosition", topic.get("lastMessagePosition")))
        positions = list(range(max(start, last - TOPIC_WINDOW + 1), last + 1))
        if positions and (_count(topic.get("replyCount")) or last > start):
            response = gateway_api(self.adapter, require_client(self.adapter), "thread.PullThreadMessagesByPositionsRequest", {
                "threadId": tid, "positions": positions, "channelId": chat, "channelType": 1,
            }) or {}
            if response.get("status"):
                raise GatewayStatusError(response["status"])
            for position, raw in (response.get("messages") or {}).items():
                if _topic_member(raw, chat, root, tid):
                    rid = str(raw.get("id") or "")
                    if rid != root:
                        rows[rid] = {**raw, "_root": root, "_thread": tid,
                                     "_inbox_position": history.inbox_position("r:" + tid, position, raw)}
        if comment_id and comment_id != root and comment_id not in rows:
            try:
                raw = self.message(chat, comment_id)
            except ValueError as err:
                log.debug("topic target %s: %s", comment_id, err)
                raw = {}
            raw_tid, raw_root = raw_id(raw.get("threadId")), raw_id(raw.get("rootId"))
            if _topic_member(raw, chat, root, tid) and (raw_tid == tid or (
                    raw_root == root and int(raw.get("position") or 0) < 0)):
                rows[comment_id] = {**raw, "_root": root, "_thread": tid}
        if root not in rows:
            raw = self.message(chat, root)
            setting = (reply.get("settings") or {}).get(tid) or {}
            rows[root] = history.topic_root(raw, tid, root, topic, setting)
        rows[root]["_comment_boundary"] = history.read_boundary(topic, "r:" + tid, self.adapter.me)
        messages = history.render_rows(chat, rows.values(), locale=locale)
        self.enrich_reactions(chat, messages)
        return messages

    def action(self, params):
        client = require_client(self.adapter)
        chat, mid, tid = (params.get(key) or "" for key in ("chat_id", "message_id", "thread_id"))
        action = params.get("action")
        if action == "get_user_profile":
            return self.profile_action.read(chat, mid, params.get("leaders", []), params.get("lang", ""))
        if action == "asker_in_department":
            uid = next(iter(params.get("user_ids") or []), "")
            return {"in_department": asker_department.includes(
                self.adapter, chat, uid, params.get("departments"))}
        if action == "readers":
            return self.adapter.history.receipts.readers(chat, mid)
        if action == "members":
            return self.chat_members(chat, query=params.get("query") or "", limit=params.get("limit") or 0)
        if action == "search_users":
            return self.search_users(query=params.get("query") or "", limit=params.get("limit") or 0)
        if action == "add_members":
            return self.add_chat_members(chat, params.get("user_ids") or [])
        if action == "urgent_targets":
            return self.urgent_targets(chat, mid)
        if action == "urgent":
            return self.urgent(chat, mid, params.get("user_ids") or [], params.get("urgent_type") or "app")
        if action == "read_message":
            history = self.adapter.history
            locale = inbox_locale(params.get("lang"))
            with gateway_locale(locale):
                if not raw_id(chat) or not raw_id(mid):
                    raise peer.Error("invalid_params", "无效的飞书消息")
                is_known_recalled = getattr(self.adapter, "is_known_recalled", None)
                if callable(is_known_recalled) and is_known_recalled(chat, mid):
                    raise peer.Error("message_recalled", "该消息已撤回或移除")
                reply = _request(self.adapter, "messages.PullMessagesByIdsRequest", {"messageIds": [mid]},
                                 client=client, require_payload=True)
                raw = (reply.get("messages") or {}).get(mid)
                M = self.adapter.U.L.entities.Message
                if not raw:
                    raise peer.Error("message_not_found", "该消息不存在或已被移除")
                if str(raw.get("id") or "") != mid or not _matches_chat(raw, chat):
                    raise peer.Error("message_unreadable", "该消息不属于当前会话或不可读取")
                no_trace = bool(raw.get("isNoTraceRemoved") or raw.get("is_no_trace_removed"))
                if message_view.is_removed(M, raw) or raw.get("status") == M.DELETED:
                    forget = getattr(self.adapter, "_forget_recalled", None)
                    if callable(forget):
                        forget(chat, mid, no_trace=no_trace)
                    raise peer.Error("message_recalled", "该消息已撤回或移除")
                if raw.get("type") in (None, M.SYSTEM):
                    raise peer.Error("message_unreadable", "该消息不可读取")
                messages = history.render_rows(chat, [raw], locale=locale)
            if self.adapter.client is not client or self.adapter.history is not history:
                raise ValueError("飞书登录账号已变更")
            for msg in messages:
                if (msg.get("view") or {}).get("kind") == "recalled":
                    raise peer.Error("message_recalled", "该消息已撤回或移除")
            return {"messages": messages}
        if action == "recall":
            return self.recall(chat, mid)
        if action == "recall_status":
            return self.recall_status(chat, mid)
        if action == "topic":
            locale = inbox_locale(params.get("lang"))
            with gateway_locale(locale):
                # Distinguish root-message placeholders (thread_id == message_id) from real native thread IDs.
                if tid and mid and tid == mid:
                    tid = ""
                if not tid and mid:
                    tid = self._resolve_topic_thread_id(chat, mid)
                comment_id = params.get("comment_id") or ""
                try:
                    return {"messages": self._cached(("comments", chat, tid, mid, comment_id, locale),
                                                     lambda: self.comments(chat, tid, mid, comment_id, locale=locale))}
                except ValueError:
                    # If a stale/placeholder thread_id was supplied alongside a root message_id,
                    # re-resolve the authoritative native thread_id from the root message once.
                    if mid and tid and tid == raw_id(params.get("thread_id")):
                        resolved_tid = self._resolve_topic_thread_id(chat, mid)
                        if resolved_tid and resolved_tid != tid:
                            return {"messages": self._cached(("comments", chat, resolved_tid, mid, comment_id, locale),
                                                             lambda: self.comments(chat, resolved_tid, mid, comment_id, locale=locale))}
                    raise
        if action == "reaction":
            self.message(chat, mid)
            try:
                self.reaction(mid, params.get("key"), params.get("active"))
            finally:
                self.invalidate(chat)
        elif action == "subscribe":
            self.topic(chat, tid, mid)
            try:
                self.subscribe(tid, params.get("active"))
            finally:
                self.adapter.history.invalidate(chat)
                self.invalidate(chat)
        elif action == "forward":
            target = params.get("target") or ""
            if not raw_id(target):
                raise ValueError("无效的转发会话")
            try:
                if tid:
                    self.topic(chat, tid, mid)
                    self.forward_topic(chat, tid, target)
                else:
                    raw = self.message(chat, mid)
                    self.forward_message(chat, mid, raw, target)
            finally:
                self.adapter.history.invalidate(target)
                self.invalidate(target)
        else:
            raise ValueError("未知的飞书收件箱操作")
        return {}

    def recall_status(self, chat, mid):
        """Read-only check for whether a message is already recalled or still present.

        Never sends DeleteMessageRequest or mutates remote Feishu state.
        """
        if not raw_id(chat) or not raw_id(mid):
            raise peer.Error("invalid_params", "无效的飞书消息")
        adapter = self.adapter
        client = require_client(adapter)
        history = adapter.history
        is_known_recalled = getattr(adapter, "is_known_recalled", None)
        if callable(is_known_recalled) and is_known_recalled(chat, mid):
            return {"recall_status": "recalled"}
        reply = _request(adapter, "messages.PullMessagesByIdsRequest", {"messageIds": [mid]},
                         uncertain_message="暂时无法向飞书确认消息撤回状态", client=client, require_payload=True)
        if adapter.client is not client:
            raise peer.Error("not_signed_in", "飞书登录账号已变更")
        raw = (reply.get("messages") or {}).get(mid)
        M = adapter.U.L.entities.Message
        if not raw:
            with self.lock:
                self.recall_requested.discard((chat, mid))
            return {"recall_status": "recalled"}
        if str(raw.get("id") or "") != mid or not _matches_chat(raw, chat):
            raise peer.Error("message_unreadable", "该消息不属于当前会话或不可读取")
        no_trace = bool(raw.get("isNoTraceRemoved") or raw.get("is_no_trace_removed"))
        if message_view.is_removed(M, raw) or raw.get("status") == M.DELETED:
            with self.lock:
                self.recall_requested.discard((chat, mid))
            if adapter.history is history:
                forget = getattr(adapter, "_forget_recalled", None)
                if callable(forget):
                    forget(chat, mid, no_trace=no_trace)
                else:
                    history.invalidate(chat)
            self.invalidate(chat)
            return {"recall_status": "recalled"}
        return {"recall_status": "present"}

    def recall(self, chat, mid):
        if not raw_id(chat) or not raw_id(mid):
            raise ValueError("消息尚未从飞书回读，暂时无法撤回")
        adapter = self.adapter
        client = require_client(adapter)
        owner = str(client.auth.user_id or "")
        history = adapter.history
        key = (chat, mid)
        with self.lock:
            if key in self.recall_pending:
                raise peer.Error("uncertain", "这条消息正在撤回，请等待飞书确认")
            self.recall_pending.add(key)
            already_requested = key in self.recall_requested

        write_may_have_arrived = already_requested
        confirmed = False
        try:
            raw = pull_message(adapter, client, chat, mid)
            if not owner or str(raw.get("fromId") or "") != owner:
                raise ValueError("只能撤回本人发送的飞书消息")
            deleted = adapter.U.L.entities.Message.DELETED
            if raw.get("status") == deleted:
                confirmed = True
                return {}
            if already_requested:
                raise peer.Error("uncertain", UNCERTAIN_RECALL)
            if not recallable(adapter, raw, owner):
                raise ValueError("这条飞书消息暂不可撤回")
            if adapter.client is not client:
                raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
            try:
                _request(adapter, "messages.DeleteMessageRequest", {"id": mid},
                         uncertain_message=UNCERTAIN_RECALL, client=client)
            except peer.Error as err:
                if err.code != "uncertain":
                    raise
            write_may_have_arrived = True
            for delay in RECALL_READBACK_WAITS:
                if delay:
                    time.sleep(delay)
                if pull_message(adapter, client, chat, mid).get("status") == deleted:
                    confirmed = True
                    return {}
            raise peer.Error("uncertain", UNCERTAIN_RECALL)
        except Exception as err:
            if write_may_have_arrived and not isinstance(err, peer.Error):
                log.warning("recall readback: %s", err)
                raise peer.Error("uncertain", UNCERTAIN_RECALL) from err
            raise
        finally:
            with self.lock:
                if write_may_have_arrived:
                    self.recall_requested.add(key)
                self.recall_pending.remove(key)
            if confirmed and adapter.history is history:
                adapter._forget_recalled(chat, mid)
            else:
                history.invalidate(chat)
            self.invalidate(chat)

    def recall_just_sent(self, client, mid):
        """Recall a message this adapter posted in the same send and read it
        back as deleted.

        Rollback cannot use the interactive recall() gate: file messages are
        neither TEXT nor POST. It still needs the gateway's business status
        though -- an HTTP 200 frame carrying a non-zero Packet.status is a
        refusal, not a success. Anything not confirmed deleted raises, so the
        caller settles the ref as uncertain instead of clearing its claim.
        """
        adapter = self.adapter
        _request(adapter, "messages.DeleteMessageRequest", {"id": mid},
                 uncertain_message=UNCERTAIN_RECALL, client=client)
        deleted = adapter.U.L.entities.Message.DELETED
        mid = str(mid)
        for delay in RECALL_READBACK_WAITS:
            if delay:
                time.sleep(delay)
            reply = _request(adapter, "messages.PullMessagesByIdsRequest",
                             {"messageIds": [mid]}, client=client)
            raw = (reply.get("messages") or {}).get(mid)
            if raw and raw.get("status") == deleted:
                return
        raise peer.Error("uncertain", UNCERTAIN_RECALL)

    def prepare_reply(self, req, chat, mid, mode):
        adapter = self.adapter
        if not raw_id(chat):
            raise ValueError("无效的飞书会话")
        if mode == "publish":
            info = adapter.chats_now([chat]).get(chat)
            if mid or not info or not adapter.U.decoders.is_thread_chat(info):
                raise ValueError("只能在话题群发布话题")
            req.isThreadGroupTopic = True
            return
        if mode not in ("quote", "create_topic", "comment"):
            raise ValueError("无效的飞书回复方式")
        raw = self.message(chat, mid)
        topic_mode = require_client(adapter).is_thread_chat(chat)
        root = raw_id(raw.get("rootId"))
        M = adapter.U.L.entities.Message
        thread_type = raw.get("threadMessageType")
        topic_root = message_view.topic_root(M, mid, root, thread_type, topic_mode=topic_mode, position=raw.get("position"))
        if mode == "create_topic":
            if topic_mode or raw.get("chatType") == M.P2P:
                raise ValueError("请在普通群消息上创建话题")
            if topic_root:
                raise ValueError("该消息已属于话题，请进入话题发表评论")
        # PutMessage accepts message ids rather than the separately assigned thread id.
        req.rootId = (root if mode == "quote" else topic_root) or mid
        req.parentId = mid
        if not topic_mode:
            req.isReplyInThread = mode != "quote"

    def reaction(self, mid, key, active):
        if (not isinstance(key, str) or not 1 <= len(key) <= EMOJI_KEY_MAX or not isinstance(active, bool)
                or any(c.isspace() or unicodedata.category(c) in ("Cc", "Cs") for c in key)):
            raise ValueError("无效的表情回应")
        method = "reactions.PutReactionRequest" if active else "reactions.DeleteReactionRequest"
        _request(self.adapter, method, {"messageId": mid, "reactionType": key})

    def subscribe(self, tid, active):
        if not isinstance(active, bool):
            raise ValueError("无效的订阅状态")
        _request(self.adapter, "thread.PatchThreadSettingRequest", {
            "setting": {"threadId": tid, "isFollow": active, "isFollowV2": active},
            "updateFields": ["UPDATE_FIELD_IS_FOLLOW"],
        })

    def forward_topic(self, chat, tid, target):
        adapter = self.adapter
        chats = adapter.chats_now([chat, target])
        if chat not in chats or target not in chats:
            raise ValueError("飞书无法读取原会话或目标会话，请检查会话权限")
        is_topic_group = adapter.U.decoders.is_thread_chat
        if not is_topic_group(chats[chat]) and is_topic_group(chats[target]):
            raise ValueError("普通群的话题暂时无法转发到话题群，请选择普通群或私聊")
        reply = _request(self.adapter, "thread.PutThreadShareRequest", {
            "channelId": chat, "threadId": tid, "targets": [{"toChat": {"chatId": target}}],
        }, forwarding=True)
        self._forward_receipt(reply, target)

    def forward_message(self, chat, mid, raw, target):
        adapter = self.adapter
        cid = adapter.U.ids.generate_request_cid()
        adapter._record_own_cid(cid)
        try:
            reply = _request(adapter, "messages.PutTransmitMessageRequest", {
                "messageId": mid, "chatIds": [target], "cids": {target: cid},
                "immutableMessage": {"messageId": mid, "chatId": chat, "messageType": raw["type"]},
            }, forwarding=True)
            self._forward_receipt(reply, target)
        except ValueError as e:
            if raw["type"] == adapter.U.L.entities.Message.IMAGE:
                raise ValueError("图片转发失败。%s" % e) from e
            raise

    @staticmethod
    def _forward_receipt(reply, target):
        denied = reply.get("filePermCheck") or {}
        if denied:
            raise ValueError(denied.get("toast") or "飞书限制了这条消息的转发")
        for key, raw in (reply.get("messages") or {}).items():
            if raw_id(raw.get("id")) and (str(key) == target or _matches_chat(raw, target)):
                return
        for info in (reply.get("threadMessages") or {}).values():
            raw = info.get("message") or {}
            if str(info.get("chatId") or "") != target and not _matches_chat(raw, target):
                continue
            if info.get("failed"):
                raise ValueError("飞书拒绝了向这个会话转发消息")
            if raw_id(raw.get("id")):
                return
        for thread in (reply.get("threads") or {}).values():
            if (str(thread.get("channelId") or "") == target
                    and raw_id(thread.get("id")) and raw_id(thread.get("rootMessageId"))):
                return
        raise peer.Error("uncertain", UNCERTAIN_FORWARD)

    def _pull_chat_members(self, chat, client):
        adapter = self.adapter
        wanted_order = []
        wanted_map = {}
        try:
            wanted = client.api("chatters.PullWantedAtChatterRequest", {"chatIds": [chat]}) or {}
            ids_entry = (wanted.get("wantedChatterIds") or {}).get(chat) or {}
            for uid in ids_entry.get("chatterIds") or ():
                sid = raw_id(uid)
                if sid and sid not in wanted_order:
                    wanted_order.append(sid)
            chatters_entry = (wanted.get("wantedChatters") or {}).get(chat) or {}
            for person in chatters_entry.get("chatters") or ():
                sid = raw_id(person.get("id"))
                if sid:
                    wanted_map[sid] = person
                    if sid not in wanted_order:
                        wanted_order.append(sid)
        except Exception as exc:
            log.debug("wanted @ chatters in %s: %s", chat, exc)

        people = {}
        nicknames = {}
        weights = {}
        cursor = 0
        offset = ""
        order_cursor = 0
        for _ in range(CHAT_MEMBERS_MAX_PAGES):
            req = {"chatId": chat, "needChatters": True, "limit": CHAT_MEMBERS_PAGE_LIMIT}
            if cursor:
                req["cursor"] = cursor
            if offset:
                req["offset"] = offset
            if order_cursor:
                req["orderCursor"] = order_cursor
            reply = client.api("chats.PullChatChattersRequest", req) or {}
            if reply.get("status"):
                raise ValueError("gateway status %s" % reply["status"])
            batch = reply.get("chatters") or {}
            added = 0
            for uid, person in batch.items():
                sid = raw_id(uid)
                if sid and sid not in people:
                    people[sid] = person
                    added += 1
            for uid, nick in (reply.get("groupNicknames") or {}).items():
                sid = raw_id(uid)
                if sid and nick:
                    nicknames[sid] = str(nick)
            for uid, weight in (reply.get("orderedWeight") or {}).items():
                sid = raw_id(uid)
                if sid:
                    weights[sid] = _count(weight)
            next_cursor = _count(reply.get("nextCursor"))
            next_offset = str(reply.get("nextOffset") or "")
            next_order = _count(reply.get("nextOrderCursor"))
            if not added or (not next_cursor and not next_offset and not next_order):
                break
            if next_cursor == cursor and next_offset == offset and next_order == order_cursor:
                break
            cursor, offset, order_cursor = next_cursor, next_offset, next_order

        for sid, person in wanted_map.items():
            people.setdefault(sid, person)

        wanted_rank = {uid: idx for idx, uid in enumerate(wanted_order)}
        rows = []
        for sid, person in people.items():
            row = _chatter_row(sid, person, nick=nicknames.get(sid, ""), recent=sid in wanted_rank)
            row["_sort"] = (0 if sid in wanted_rank else 1, wanted_rank.get(sid, 0), -weights.get(sid, 0), row["name"].lower(), sid)
            rows.append(row)
        rows.sort(key=lambda item: item["_sort"])
        for item in rows:
            item.pop("_sort", None)
        return rows

    def chat_members(self, chat, query="", limit=0):
        if not raw_id(chat):
            raise ValueError("无效的飞书会话")
        adapter = self.adapter
        client = require_client(adapter)
        owner = str(client.auth.user_id or adapter.me or "")
        info = (adapter.chats_now([chat]) or {}).get(chat) or {}
        if not info:
            raise ValueError("飞书里没有这个会话或当前账号无权查看")
        chat_entity = adapter.U.L.entities.Chat
        if info.get("type") == chat_entity.P2P:
            raise ValueError("私聊不支持群成员列表")
        rows = self._cached(("members", chat, owner, id(client)), lambda: self._pull_chat_members(chat, client))
        if adapter.client is not client:
            raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开会话")
        members = [dict(row) for row in rows if row["id"] != owner]
        total = len(members)
        q = str(query or "").strip().lower()
        if q:
            members = [m for m in members if (
                q in m["name"].lower()
                or q in (m.get("nickname") or "").lower()
                or q in (m.get("pinyin") or "").lower()
                or q in m["id"]
            )]
        cap = min(max(0, int(limit or 0)), CHAT_MEMBERS_MAX_RETURN)
        if cap:
            members = members[:cap]
        return {"members": members, "can_at_all": _can_at_all(info, owner, chat_entity), "total": total}

    @staticmethod
    def _clean_highlight(value):
        return HIGHLIGHT_TAG_RE.sub("", str(value or "")).strip()

    def search_users(self, query, limit=0):
        q = str(query or "").strip()
        if not q:
            raise ValueError("搜索关键词不能为空")
        cap = SEARCH_USERS_DEFAULT_LIMIT if not limit else min(max(1, int(limit)), SEARCH_USERS_MAX_RETURN)
        adapter = self.adapter
        client = require_client(adapter)
        locale = getattr(getattr(getattr(client, "auth", None), "region", None), "locale", None) or "zh_CN"
        req = {
            "header": {
                "searchSession": adapter.U.ids.generate_request_cid(),
                "sessionSeqId": 1,
                "query": q,
                "searchContext": {
                    "tagName": "SMART_SEARCH",
                    "entityItems": [{"type": SEARCH_ENTITY_USER}],
                    "commonFilter": {"includeOuterTenant": True},
                    "sourceKey": "messenger",
                },
                "locale": locale,
                "extraParam": {},
                "pageSize": cap,
            },
        }
        reply = _request(adapter, "usearch.UniversalSearchRequest", req, client=client, require_payload=True)
        if adapter.client is not client:
            raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新操作")
        header = reply.get("header") or {}
        err_code = header.get("errorCode")
        if err_code:
            err_msg = str(header.get("errorMessage") or "").strip()
            raise peer.Error("search_failed", "飞书全员搜人失败（错误码 %s%s）" % (
                err_code, ("：" + err_msg) if err_msg else ""))
        abnormal = header.get("invokeAbnormalNotice")
        if abnormal:
            raise peer.Error("search_failed", "飞书全员搜人异常（%s）" % SEARCH_ABNORMAL_NOTICE.get(abnormal, str(abnormal)))
        if any(info.get("entityType") == SEARCH_ENTITY_USER for info in (reply.get("failedEntityInfos") or ())):
            raise peer.Error("search_failed", "飞书全员用户搜索服务失败，请稍后重试")
        partial_failure = any(
            info.get("entityType") == SEARCH_ENTITY_USER
            for info in (reply.get("partialFailureEntities") or ())
        )
        seen = set()
        rows = []
        for item in reply.get("results") or ():
            if item.get("type") != SEARCH_ENTITY_USER:
                continue
            uid = raw_id(item.get("id"))
            if not uid or uid in seen:
                continue
            seen.add(uid)
            name = self._clean_highlight(item.get("titleHighlighted"))
            summary = self._clean_highlight(item.get("summaryHighlighted"))
            meta = (item.get("resultMeta") or {}).get("userMeta") or {}
            email = str(meta.get("enterpriseMailAddress") or meta.get("mailAddress") or "").strip()
            description = str(meta.get("description") or "").strip()
            extra_parts = []
            for block in item.get("extraInfos") or ():
                sep = str(block.get("segmentSeparator") or " ")
                segs = [
                    self._clean_highlight(seg.get("textHighlighted"))
                    for seg in (block.get("blockSegments") or ())
                ]
                joined = sep.join(part for part in segs if part).strip()
                if joined and joined not in extra_parts and joined != summary and joined != email:
                    extra_parts.append(joined)
            row = {
                "id": uid,
                "name": name or "飞书用户",
            }
            if email:
                row["email"] = email
            if summary:
                row["summary"] = summary
            if extra_parts:
                row["extra"] = " · ".join(extra_parts)
            if description and description != summary:
                row["description"] = description
            if meta.get("isCrossTenant"):
                row["cross_tenant"] = True
            tenant_id = str(meta.get("tenantId") or "").strip()
            if tenant_id:
                row["tenant_id"] = tenant_id
            block_status = meta.get("blockStatus")
            if block_status:
                row["block_status"] = USER_BLOCK_STATUS.get(block_status, str(block_status))
            rows.append(row)
        returned = rows[:cap]
        server_total = _count(header.get("total"))
        has_more = bool(header.get("hasMore"))
        total = max(len(rows), server_total)
        truncated = len(rows) > cap or has_more or server_total > len(returned)
        incomplete = truncated or partial_failure
        return {
            "users": returned,
            "total": total,
            "has_more": has_more,
            "truncated": truncated,
            "partial_failure": partial_failure,
            "incomplete": incomplete,
        }

    def _readback_chat_membership(self, chat, targets, client):
        """Read back target users via PullChatChattersByIDsRequest to confirm actual group membership."""
        confirmed = {}
        names = {}
        for delay in ADD_MEMBERS_READBACK_WAITS:
            if delay:
                time.sleep(delay)
            rb = _request(self.adapter, "chats.PullChatChattersByIDsRequest", {
                "chatId": int(chat),
                "chatterIds": [int(uid) for uid in targets],
                "needChatters": True,
            }, client=client, require_payload=True)
            join_times = {str(k): _count(v) for k, v in (rb.get("joinTimesSec") or {}).items()}
            weights = {str(k): _count(v) for k, v in (rb.get("orderedWeight") or {}).items()}
            metas = {str(k): v for k, v in (rb.get("metas") or {}).items() if isinstance(v, dict)}
            chatters = {str(k): v for k, v in (rb.get("chatters") or {}).items() if isinstance(v, dict)}
            for uid in targets:
                person = chatters.get(uid) or {}
                display = str(person.get("localizedName") or person.get("name") or "").strip()
                if display:
                    names[uid] = display
                meta_weight = _count(((metas.get(uid) or {}).get("tagInfo") or {}).get("chatChatterOrderedWeight"))
                if join_times.get(uid, 0) > 0 or weights.get(uid, 0) > 0 or meta_weight > 0:
                    confirmed[uid] = True
            if len(confirmed) == len(targets):
                break
        return confirmed, names

    def add_chat_members(self, chat, user_ids):
        if not raw_id(chat):
            raise ValueError("无效的飞书会话")
        targets = []
        for uid in user_ids or ():
            raw_uid = str(uid or "").strip()
            if not raw_uid:
                continue
            sid = raw_id(raw_uid)
            if not sid:
                raise ValueError("无效的用户 ID（必须为纯数字 user_id，勿填 ou_）：%s" % raw_uid)
            if sid not in targets:
                targets.append(sid)
        if not targets:
            raise ValueError("请至少提供一位要拉入的成员数字 user_id")
        if len(targets) > ADD_CHAT_MEMBERS_MAX:
            raise ValueError("单次最多拉入 %d 人，当前已选 %d 人，请分批操作" % (ADD_CHAT_MEMBERS_MAX, len(targets)))
        adapter = self.adapter
        client = require_client(adapter)
        owner = str(client.auth.user_id or adapter.me or "")
        if owner and owner in targets:
            raise ValueError("本人已在当前群中，无需重复拉入")
        info = (adapter.chats_now([chat]) or {}).get(chat) or {}
        if not info:
            raise ValueError("飞书里没有这个会话或当前账号无权查看")
        chat_entity = adapter.U.L.entities.Chat
        chat_type = info.get("type")
        if chat_type == chat_entity.P2P:
            raise ValueError("私聊不支持拉人进群")
        setting = info.get("chatEntitySetting") or {}
        # entities.ChatEntitySetting.AddMemberPermissionSetting.ONLY_OWNER == 2
        if setting.get("addMemberPermissionSetting") == 2 and not _can_manage_chat(info, owner):
            raise ValueError("当前群设置仅群主和管理员可添加成员")
        # entities.ChatEntitySetting.AddMemberApplySetting.NEED_APPLY == 2
        if setting.get("addMemberApplySetting") == 2 and not _can_manage_chat(info, owner):
            raise ValueError("当前群已开启入群确认，普通成员拉人需要群主或管理员审批，请到飞书提交入群申请")
        if adapter.client is not client or str(client.auth.user_id or adapter.me or "") != owner:
            raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新操作")
        topic_group_type = getattr(chat_entity, "TOPIC_GROUP", 3)
        if chat_type == topic_group_type:
            method = "topic_group.PutTopicGroupMemberRequest"
            req_data = {"topicGroupId": chat, "memberIds": targets}
        else:
            method = "chats.PutChatChatterRequest"
            req_data = {"chatId": chat, "chatterIds": targets}
        reply = _request(adapter, method, req_data, uncertain_message=UNCERTAIN_ADD_MEMBERS,
                         client=client, require_payload=True)
        self.invalidate(chat)
        if not isinstance(reply, dict) or not any(
            reply.get(k) for k in ("chat", "topicGroup", "chatChatterVersion", "syncCursor")
        ):
            raise peer.Error("uncertain", UNCERTAIN_ADD_MEMBERS)
        try:
            confirmed, names = self._readback_chat_membership(chat, targets, client)
        except Exception as exc:
            log.warning("add_chat_members readback failed for %s: %s", chat, exc)
            raise peer.Error("uncertain", UNCERTAIN_ADD_MEMBERS) from exc
        if adapter.client is not client:
            raise peer.Error("uncertain", UNCERTAIN_ADD_MEMBERS)
        added_ids = [uid for uid in targets if confirmed.get(uid)]
        unconfirmed_ids = [uid for uid in targets if not confirmed.get(uid)]
        results = [
            {
                "id": uid,
                **({"name": names[uid]} if uid in names else {}),
                "confirmed": bool(confirmed.get(uid)),
            }
            for uid in targets
        ]
        if len(added_ids) == len(targets):
            status = "ok"
        elif added_ids:
            status = "partial"
        else:
            status = "unconfirmed"
        chat_obj = reply.get("chat") or {}
        member_count = _count(chat_obj.get("userCount") or chat_obj.get("memberCount"))
        result = {
            "status": status,
            "chat": chat,
            "added_ids": added_ids,
            "unconfirmed_ids": unconfirmed_ids,
            "results": results,
            "method": method,
        }
        if member_count:
            result["member_count"] = member_count
        return {"added": result}

    def _pull_urgent_restrictions(self, chat, mid, owner, client):
        # Supported terminal page shapes:
        # 1. Explicit hasMore=False (proto2 presence) with valid business fields.
        # 2. Omitted hasMore only when no continuation cursor/pageToken is present
        #    and valid chatter ID/count fields were decoded.
        # Any empty/unknown-field-only decode, continuation pointer without hasMore,
        # stalled/looping/exhausted pagination, or unattributed count fails closed.
        reasons = {}
        allowed_ids = set()
        fields = (("successCount", "successChatterIds", None), *URGENT_RESTRICTION_FIELDS)
        cat_ids = {key: set() for _, key, _ in fields}
        cat_max_count = dict.fromkeys(cat_ids, 0)
        saw_chatter_data = False
        cursor = 0
        page_token = ""
        seen_pages = {(0, "")}
        completed = False
        for _ in range(CHAT_MEMBERS_MAX_PAGES):
            req = {
                "userId": owner,
                "messageId": mid,
                "selectType": PULL_URGENT_SELECT_ALL,
                "chatId": chat,
            }
            if cursor:
                req["cursor"] = cursor
            if page_token:
                req["pageToken"] = page_token
            reply = _request(
                self.adapter,
                "urgent.PullSelectUrgentChattersRequest",
                req,
                client=client,
                require_payload=True,
            )
            if not isinstance(reply, dict) or not reply:
                raise ValueError("飞书未返回有效的加急限制信息")
            for count_field, ids_field, reason in fields:
                if count_field in reply:
                    saw_chatter_data = True
                    cat_max_count[ids_field] = max(cat_max_count[ids_field], _count(reply.get(count_field)))
                if ids_field in reply:
                    saw_chatter_data = True
                    for uid in reply.get(ids_field) or ():
                        sid = raw_id(uid)
                        if sid:
                            if reason is not None:
                                reasons[sid] = reason
                            allowed_ids.add(sid)
                            cat_ids[ids_field].add(sid)
            has_more = reply.get("hasMore")
            next_cursor = _count(reply.get("nextCursor"))
            next_token = str(reply.get("pageToken") or "")
            if has_more is False:
                completed = True
                break
            if has_more is None:
                if next_cursor or next_token:
                    raise ValueError("飞书加急限制响应缺少分页完成标志")
                completed = True
                break
            page_key = (next_cursor, next_token)
            if page_key in seen_pages:
                raise ValueError("飞书加急限制分页游标停滞")
            seen_pages.add(page_key)
            cursor, page_token = next_cursor, next_token
        if not completed:
            raise ValueError("飞书加急限制分页未完整返回")
        if not saw_chatter_data:
            raise ValueError("飞书加急限制响应缺少有效名单数据")
        for ids_field, count in cat_max_count.items():
            if len(cat_ids[ids_field]) < count:
                raise ValueError("飞书加急限制计数与返回名单不一致")
        return reasons, allowed_ids

    def _resolve_dm_peer(self, chat, owner, client):
        adapter = self.adapter
        with adapter._mu:
            if adapter.client is not client:
                raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
            names = adapter.names
        rows = self._pull_chat_members(chat, client)
        peer_row = next((r for r in rows if r["id"] != owner), None) or next((r for r in rows if r["id"] == owner), None)
        if peer_row is not None:
            return dict(peer_row)
        people = adapter.chatters(chat)
        pid = next((uid for uid in people if uid != owner), None) or (owner if owner in people else "")
        if not pid:
            raise ValueError("暂时无法识别私聊接收人")
        pname, ppic, is_bot = people[pid]
        if is_bot is None:
            is_bot = names.peek("sender_type:" + pid) == CHATTER_TYPE_BOT
        return {
            "id": pid,
            "name": pname or "飞书用户",
            **({"avatar": ppic} if ppic else {}),
            **({"bot": True} if is_bot else {}),
            "sms_phone": True,
        }

    def _resolve_group_extras(self, chat, candidate_ids, owner, roster_by_id, allowed_ids, client):
        adapter = self.adapter
        missing = [
            uid for uid in dict.fromkeys(candidate_ids)
            if uid != owner and uid not in roster_by_id and uid in allowed_ids
        ]
        if not missing:
            return {}
        with adapter._mu:
            if adapter.client is not client:
                raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
            names = adapter.names
        fetched = {}
        bot_seen = set()
        for _, people, bot_ids in adapter._chat_profile_batches(client, chat, missing, required=True):
            bot_seen.update(bot_ids)
            for uid, person in people.items():
                if not person:
                    continue
                is_bot = uid in bot_ids
                fetched[uid] = person
                if is_bot:
                    names.put("sender_type:" + uid, CHATTER_TYPE_BOT)
                elif "type" in person:
                    names.put("sender_type:" + uid, 0 if person.get("isAnonymous") else person["type"])
                names.put("profile_sender:" + uid, user_profile.chatter_profile_eligible(person, is_bot=is_bot))
                name = person.get("localizedName") or person.get("name")
                if name and not names.peek("user:" + uid):
                    names.put("user:" + uid, name)
                pic = _avatar_url(person.get("avatar") or person.get("avatarImage"))
                if pic or names.peek("pic:" + uid) is None:
                    names.put("pic:" + uid, pic)
        verified = {}
        for uid in missing:
            person = fetched.get(uid)
            # Fail closed unless current-chat ByIDs readback explicitly proves a human USER.
            if uid in bot_seen or person is None or person.get("type") != CHATTER_TYPE_USER:
                continue
            verified[uid] = _chatter_row(uid, person)
        return verified

    def urgent_targets(self, chat, mid):
        if not raw_id(chat) or not raw_id(mid):
            raise ValueError("消息尚未从飞书回读，暂时无法加急")
        import inbox_receipts
        adapter = self.adapter
        client, owner, raw, info = _urgent_context(adapter, chat, mid)

        chat_entity = adapter.U.L.entities.Chat
        reasons, allowed_ids = {}, set()
        restrictions_unknown = False
        try:
            reasons, allowed_ids = self._pull_urgent_restrictions(chat, mid, owner, client)
        except Exception as exc:
            restrictions_unknown = True
            log.warning("urgent restrictions unavailable for %s/%s: %s", chat, mid, exc)

        at_ids = message_at_ids(adapter, raw)
        at_set = set(at_ids)

        is_dm = info.get("type") == chat_entity.P2P
        if is_dm:
            peer_row = self._resolve_dm_peer(chat, owner, client)
            if peer_row.get("bot"):
                raise ValueError("不支持对机器人发起加急")
            peer_id = peer_row["id"]

        read_ids, unread_ids = [], []
        read_state_known = False
        try:
            state = (adapter.history.receipts._states(chat, [mid], client) or {}).get(mid) or {}
            if is_dm:
                pstate = inbox_receipts.peer_state(state, peer_id)
                if pstate is not None:
                    read_state_known = True
                    (read_ids if pstate else unread_ids).append(peer_id)
            else:
                parsed = inbox_receipts.group_members(state, owner)
                if parsed is not None:
                    read_ids, unread_ids = parsed
                    read_state_known = True
        except Exception as exc:
            fmt = "urgent dm read state for %s/%s: %s" if is_dm else "urgent read state for %s/%s: %s"
            log.debug(fmt, chat, mid, exc)
        unread_set = set(unread_ids)
        read_set = set(read_ids)

        def build_item(row):
            uid = row["id"]
            item = dict(row)
            item["mentioned"] = uid in at_set
            if read_state_known and (uid in read_set or uid in unread_set):
                item["unread"] = uid in unread_set
            reason = "restriction_unknown" if restrictions_unknown else reasons.get(uid)
            if reason is not None:
                item["sms_phone"] = False
                item["sms_phone_reason"] = reason
            return item

        members = []
        if is_dm:
            peer_row = build_item(peer_row)
        else:
            rows = self._cached(("members", chat, owner, id(client)), lambda: self._pull_chat_members(chat, client))
            roster_by_id = {row["id"]: row for row in rows}
            verified_extras = self._resolve_group_extras(
                chat, (*at_ids, *unread_ids, *read_ids), owner, roster_by_id, allowed_ids, client
            )
            members = [build_item(row) for row in rows if row["id"] != owner and not row.get("bot")]
            members.extend(build_item(row) for row in verified_extras.values())

        if adapter.client is not client:
            raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
        return {"urgent_targets": {
            "kind": "dm" if is_dm else "group",
            "can_urgent": True,
            "read_state_known": read_state_known,
            **({"restrictions_unknown": True} if restrictions_unknown else {}),
            **({"peer": peer_row} if is_dm else {}),
            "members": members,
            "at_user_ids": at_ids,
            "unread_ids": unread_ids,
            "read_ids": read_ids,
        }}

    def urgent(self, chat, mid, user_ids, urgent_type="app"):
        if not raw_id(chat) or not raw_id(mid):
            raise ValueError("消息尚未从飞书回读，暂时无法加急")
        utype = str(urgent_type or "app").strip().lower()
        if utype not in URGENT_TYPES:
            raise ValueError("加急方式必须是 app、sms 或 phone")
        adapter = self.adapter
        client, owner, raw, info = _urgent_context(adapter, chat, mid)

        chat_entity = adapter.U.L.entities.Chat
        is_dm = info.get("type") == chat_entity.P2P
        targets = []
        for uid in user_ids or ():
            sid = raw_id(uid)
            if not sid:
                raise ValueError("无效的加急接收人 ID：%s" % uid)
            if sid not in targets:
                targets.append(sid)

        if len(targets) > URGENT_USERS_MAX:
            raise ValueError("单次加急最多选择 %d 人，当前已选 %d 人，请缩小范围" % (URGENT_USERS_MAX, len(targets)))

        reasons, allowed_ids = {}, set()
        try:
            reasons, allowed_ids = self._pull_urgent_restrictions(chat, mid, owner, client)
        except Exception as exc:
            if utype in ("sms", "phone"):
                raise peer.Error("restrictions_unavailable", "暂时无法校验短信/电话加急限制，已阻止发送强打扰") from exc
            log.warning("urgent restrictions check failed for app urgent %s/%s: %s", chat, mid, exc)

        if is_dm:
            peer_row = self._resolve_dm_peer(chat, owner, client)
            if peer_row.get("bot"):
                raise ValueError("不支持对机器人发起加急")
            peer_id = peer_row["id"]
            if not targets:
                targets = [peer_id]
            elif targets != [peer_id]:
                raise ValueError("接收人不是当前私聊对方")
            if utype in ("sms", "phone") and (peer_id in reasons or peer_row.get("sms_phone") is False):
                noun = "短信" if utype == "sms" else "电话"
                raise ValueError("私聊对方当前不支持%s加急" % noun)
        else:
            if not targets:
                raise ValueError("请至少选择一位加急对象")
            if owner in targets:
                raise ValueError("不能对自己发起群加急")
            rows = self._cached(("members", chat, owner, id(client)), lambda: self._pull_chat_members(chat, client))
            roster_by_id = {r["id"]: r for r in rows}
            eligible_rows = {r["id"]: r for r in rows if r["id"] != owner and not r.get("bot")}
            eligible_rows.update(self._resolve_group_extras(chat, targets, owner, roster_by_id, allowed_ids, client))
            invalid = [uid for uid in targets if uid not in eligible_rows]
            if invalid:
                raise ValueError("接收人不在当前群的可加急成员列表中：%s" % ", ".join(invalid[:5]))
            if utype in ("sms", "phone"):
                blocked = [uid for uid in targets
                           if uid in reasons or eligible_rows[uid].get("sms_phone") is False]
                if blocked:
                    noun = "短信" if utype == "sms" else "电话"
                    raise ValueError("所选成员不支持%s加急：%s" % (noun, ", ".join(blocked[:5])))

        if adapter.client is not client or str(client.auth.user_id or adapter.me or "") != owner:
            raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
        reply = _request(adapter, "urgent.PutUrgentRequest", {
            "messageId": mid,
            "chatId": chat,
            "chatterIds": targets,
            "urgentType": URGENT_TYPES[utype],
            "selectType": URGENT_SELECT_SOME,
        }, uncertain_message=UNCERTAIN_URGENT, client=client, require_payload=True)

        confirmed = list(dict.fromkeys(str(uid) for uid in (reply.get("chatterIds") or ()) if str(uid)))
        invisible = list(dict.fromkeys(str(uid) for uid in (reply.get("invisibleChatterIds") or ()) if str(uid)))
        confirmed_set = set(confirmed)
        invisible_set = set(invisible)
        unconfirmed = [uid for uid in targets if uid not in confirmed_set and uid not in invisible_set]
        if not confirmed and not invisible:
            raise peer.Error("uncertain", UNCERTAIN_URGENT)
        status = "partial" if (invisible or unconfirmed) else "ok"
        self.invalidate(chat)
        return {"urgent": {
            "status": status,
            "type": utype,
            "chatter_ids": confirmed,
            **({"skipped_ids": invisible} if invisible else {}),
            **({"unconfirmed_ids": unconfirmed} if unconfirmed else {}),
        }}
