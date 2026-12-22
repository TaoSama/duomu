"""Native inbox operations on the logged-in Feishu Web Gateway."""

from collections import OrderedDict
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from contextvars import ContextVar
import logging
import threading
import time
import unicodedata

import message_view
import peer
import user_profile

log = logging.getLogger("larkx")

RECENT_EMOJI_TTL = 60
REACTION_NAMES_MAX = 2
REACTION_BATCH = 50
INBOX_READ_TTL = 10
INBOX_READ_MAX = 64
TOPIC_WINDOW = 50
TOPIC_PREVIEW_REPLIES = 3
UNCERTAIN_RECALL = "撤回结果不确定，请到飞书确认"
RECALL_READBACK_WAITS = (0, 0.25, 0.5)
UNCERTAIN_FORWARD = "没有收到转发回执，消息可能已经转发，请到飞书确认"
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


def _count(value):
    try:
        return max(0, int(value or 0))
    except (TypeError, ValueError):
        return 0


def require_client(adapter):
    client = adapter.client
    if client is None:
        raise peer.Error("not_signed_in", "飞书尚未登录，请在接入页检查连接状态")
    return client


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
            raise ValueError("飞书拒绝操作（状态 %s）" % reply.status)
        if require_payload and not reply.payload:
            raise uncertain
        return gateway.response_to_dict(response, reply.payload) if reply.payload else {}
    except DecodeError as e:
        raise uncertain from e


def _matches_chat(raw, chat):
    ids = [str(raw[key]) for key in ("chatId", "channelId") if raw.get(key) not in (None, "", 0, "0")]
    return bool(ids) and all(value == chat for value in ids)


def pull_message(adapter, client, chat, mid):
    reply = _request(adapter, "messages.PullMessagesByIdsRequest", {"messageIds": [mid]}, client=client)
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
        with self.lock:
            # A write that occurred during this read may have already invalidated it.
            if generation == self.read_generation:
                self.reads[key] = (time.monotonic() + INBOX_READ_TTL, found)
                self.reads.move_to_end(key)
                while len(self.reads) > INBOX_READ_MAX:
                    self.reads.popitem(last=False)
        return found

    def recent(self, chat, before="", lang=""):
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
        emojis = READ_POOL.submit(adapter.emojis)
        mru = READ_POOL.submit(self._recent_emoji)
        try:
            with gateway_locale(locale):
                messages, history, topic_mode = adapter.history.page(chat, locale=locale)
            self.enrich_reactions(chat, messages)
            result = {"messages": messages, "history": history,
                      "lark": self.emoji_catalog(emojis.result(), mru.result(), topic_mode)}
            if history and (name := history.get("chat_name")):
                result["history"] = {key: value for key, value in history.items() if key != "chat_name"}
                result["chat"] = {"name": name}
            return result
        except Exception:
            emojis.cancel()
            mru.cancel()
            raise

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

    def enrich_reactions(self, chat, messages):
        by_id = {row["id"]: row for row in messages if raw_id(row["id"])
                 and (row.get("view") or {}).get("kind") not in ("system", "recalled")}
        ids = sorted(by_id)
        for i in range(0, len(ids), REACTION_BATCH):
            batch = ids[i:i + REACTION_BATCH]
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

    def message(self, chat, mid):
        if not raw_id(chat) or not raw_id(mid):
            raise ValueError("无效的飞书消息")
        reply = require_client(self.adapter).api("messages.PullMessagesByIdsRequest", {"messageIds": [mid]}) or {}
        raw = (reply.get("messages") or {}).get(mid)
        M = self.adapter.U.L.entities.Message
        if (not raw or str(raw.get("id") or "") != mid or not _matches_chat(raw, chat)
                or raw.get("status") == M.DELETED or raw.get("type") in (None, M.SYSTEM)):
            raise ValueError("该消息不可操作或不属于当前会话")
        return raw

    def topic(self, chat, tid, mid=""):
        if not raw_id(chat) or not raw_id(tid):
            raise ValueError("无效的飞书话题")
        reply = require_client(self.adapter).api("thread.PullThreadsByIDsRequest", {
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
        rows = history.thread_rows(chat, reply, self.adapter.me)
        start = _count(topic.get("messageStartPosition"))
        last = _count(topic.get("lastVisibleMessagePosition", topic.get("lastMessagePosition")))
        positions = list(range(max(start, last - TOPIC_WINDOW + 1), last + 1))
        if positions and (_count(topic.get("replyCount")) or last > start):
            response = require_client(self.adapter).api("thread.PullThreadMessagesByPositionsRequest", {
                "threadId": tid, "positions": positions, "channelId": chat, "channelType": 1,
            }) or {}
            if "status" in response and response["status"]:
                raise ValueError("飞书未能读取话题评论")
            for position, raw in (response.get("messages") or {}).items():
                if _matches_chat(raw, chat) and (str(raw.get("threadId") or "") == tid or
                                                str(raw.get("rootId") or "") == root):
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
            if raw_tid == tid or (not raw_tid and raw_root == root and int(raw.get("position") or 0) < 0):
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
        if action == "get_user_departments":
            return self.profile_action.read_departments(params.get("user_id") or "")
        if action == "readers":
            return self.adapter.history.receipts.readers(chat, mid)
        if action == "read_message":
            history = self.adapter.history
            locale = inbox_locale(params.get("lang"))
            with gateway_locale(locale):
                raw = self.message(chat, mid)
                if raw.get("isRemoved") or raw.get("isNoTraceRemoved"):
                    raise ValueError("该消息不可读取")
                messages = history.render_rows(chat, [raw], locale=locale)
            if self.adapter.client is not client or self.adapter.history is not history:
                raise ValueError("飞书登录账号已变更")
            return {"messages": messages}
        if action == "recall":
            return self.recall(chat, mid)
        if action == "topic":
            locale = inbox_locale(params.get("lang"))
            with gateway_locale(locale):
                if not tid and mid:
                    raw = self.message(chat, mid)
                    tid = raw_id(raw.get("threadId"))
                    if not tid:
                        raise ValueError("这条消息还没有可打开的话题")
                comment_id = params.get("comment_id") or ""
                return {"messages": self._cached(("comments", chat, tid, mid, comment_id, locale),
                                                 lambda: self.comments(chat, tid, mid, comment_id, locale=locale))}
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
            history.invalidate(chat, recalled_id=mid if confirmed else "")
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
