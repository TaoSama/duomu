"""Read receipts for the signed-in account’s outgoing messages."""
import collections
import logging
import threading

from lark_inbox import raw_id, require_client
from read_ahead import same_sign_in

log = logging.getLogger("larkx")
READ_REQUEST = "messages.PullMessageReadStateRequest"
READ_PUSH = "messages.PushMessageReadCountNotice"
READ_PUSH_CMD = 41
WATCH_CHATS = 16
WATCH_MESSAGES = 48


def peer_state(state, other):
    last = state.get("lastUserReadInfo") or {}
    read = (other in (state.get("readUserIds") or [])
            or last.get("userId") == other and int(last.get("readTime") or 0) > 0)
    unread = other in (state.get("unreadUserIds") or [])
    return read if read != unread else None


def group_members(state, owner):
    read = state.get("readUserIds") or []
    unread = state.get("unreadUserIds") or []
    if (len(read) != state.get("readCount", 0) or len(unread) != state.get("unreadCount", 0)
            or len(set(read + unread)) != len(read) + len(unread)):
        return None
    read, unread = ([uid for uid in users if uid != owner] for users in (read, unread))
    return (read, unread) if read or unread else None


class Receipts:
    def __init__(self, adapter):
        self.adapter = adapter
        self.lock = threading.Lock()
        self.watched = collections.OrderedDict()
        self.context = {}
        self.dirty = {}

    def is_group(self, info):
        return (info.get("type") == self.adapter.U.L.entities.Chat.GROUP
                and not info.get("isSuper") and not self.adapter.U.decoders.is_thread_chat(info))

    def fetch(self, chat, info, window, older, *, group=False):
        adapter = self.adapter
        owner, client = adapter.me, adapter.client
        same_sign_in()
        eligible = self.is_group(info) if group else info.get("type") == adapter.U.L.entities.Chat.P2P
        if not owner or client is None or chat == adapter.self_chat or not eligible:
            self.forget(chat)
            return {}
        ids = [row["id"] for _, row in window if row["owner"] and raw_id(row["id"])
               and (row.get("view") or {}).get("kind") != "recalled"]
        with self.lock:
            watched = self.watched.get(chat, ())
        if not (ids or watched) or (older and not ids):
            return {}
        if not group:
            people = adapter.chatters(chat)
            others = [uid for uid, (_, _, bot) in people.items() if uid != owner and bot is False]
            if len(people) != 2 or owner not in people or len(others) != 1:
                self.forget(chat)
                return {}
            other = others[0]
        else:
            other = None
        with self.lock:
            existing = self.watched.get(chat, ())
            # Pages are fetched backwards. Appending their IDs keeps the live
            # window subscribed when browsing beyond the watch limit.
            priority = [*existing, *reversed(ids)] if older else [*reversed(ids), *existing]
            watched = list(dict.fromkeys(priority))[:WATCH_MESSAGES]
            self.watched[chat] = watched
            self.context[chat] = (owner, other, client)
            self.watched.move_to_end(chat)
            if (changed := self.dirty.get(chat)) is not None:
                changed.intersection_update(watched)
            if len(self.watched) > WATCH_CHATS:
                evicted, _ = self.watched.popitem(last=False)
                self.context.pop(evicted)
                self.dirty.pop(evicted, None)
        return self.read(chat, ids if older else watched, owner, other, client)

    def read(self, chat, batch, owner, other, client):
        try:
            states = self._states(chat, batch, client)
            if other is not None:
                return {mid: peer_state(states.get(mid) or {}, other) for mid in batch}
            results = {}
            for mid in batch:
                members = group_members(states.get(mid) or {}, owner)
                results[mid] = {"read": len(members[0]), "unread": len(members[1])} if members else None
            return results
        except Exception as exc:
            log.warning("outgoing read receipts: %s", exc)
            return dict.fromkeys(batch)

    def _states(self, chat, ids, client):
        reply = client.api(READ_REQUEST, {
            "pairs": [{"chatId": chat, "messageId": mid} for mid in ids],
            "needUsers": True,
        }) or {}
        if reply.get("status"):
            raise ValueError("gateway status %s" % reply["status"])
        return reply.get("readStates") or {}

    def readers(self, chat, mid):
        adapter = self.adapter
        owner, client = adapter.me, require_client(adapter)
        raw = adapter.native_inbox.message(chat, mid)
        if (not owner or str(raw.get("fromId")) != owner
                or raw.get("fromType") == adapter.U.L.entities.Message.BOT
                or not self.is_group(adapter.chats_now([chat]).get(chat, {}))):
            raise ValueError("这条飞书消息无法查看阅读状态")
        members = group_members(self._states(chat, [mid], client).get(mid) or {}, owner)
        if not members:
            return {}
        read, unread = members
        names = adapter.names
        adapter.cache_chat_profiles(chat, (uid for uid in read + unread if
                                            names.peek("user:" + uid) is None or names.peek("pic:" + uid) is None))

        def profiles(users):
            return [{"name": names.peek("user:" + uid) or "飞书用户", "avatar": names.peek("pic:" + uid) or ""}
                    for uid in users]

        if adapter.client is not client:
            return {}
        return {"group_readers": {"read": profiles(read), "unread": profiles(unread)}}

    def forget(self, chat):
        with self.lock:
            self.watched.pop(chat, None)
            self.context.pop(chat, None)
            self.dirty.pop(chat, None)

    def changed(self, pairs):
        with self.lock:
            for pair in pairs:
                chat = raw_id(pair.get("chatId"))
                mid = raw_id(pair.get("messageId"))
                if mid in self.watched.get(chat, ()):
                    self.dirty.setdefault(chat, set()).add(mid)

    def take_changes(self, chat):
        with self.lock:
            if changed := self.dirty.pop(chat, None):
                return sorted(changed), *self.context[chat]
        return None
