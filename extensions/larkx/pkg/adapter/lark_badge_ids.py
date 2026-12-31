"""The web client's numbers as what Feishu's open platform knows, for 角标发送 (lark_badge.py).

The web client never says a chat's or a message's open ID. A person is found by their work
email and name, a chat by that person or the group's name, and then by recent messages that
both sides show at the same millisecond.
Anything short of certain counts as not found: a message must never reach another chat.
"""
import json
import logging
import re
import time
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone

from google.protobuf.message import DecodeError

import lark_cli
import lark_inbox
import peer
from lark_cli import CliError
from lark_conversations import CHAT_P2P, CHAT_TOPICS

# For groups, for what is answered, for people, and for the names of senders.
READ_SCOPES = ("im:message.group_msg:get_as_user", "im:message.p2p_msg:get_as_user", "im:chat:read",
               "contact:user:search", "contact:contact.base:readonly", "contact:user.basic_profile:readonly")
KNOWN_FOR = 60 * 60  # names and people's IDs hardly change
MISSING_FOR = 60  # what was not found may turn up soon
THREAD_PAGES = 4
SEARCH_MOST = 50  # characters Feishu takes to search by
SAME_MESSAGES = 2  # to take two groups for one
UNREADABLE = (OSError, ValueError, DecodeError, peer.Error)  # what reading from the web client's gateway raises
# From the nearest to working to the farthest, for naming one sign-in that should read messages.
NEAREST = ("expired", "unreachable", "scope", "not_authorized", "other_account")
CHAT_MODES = {1: "DEFAULT", CHAT_TOPICS: "THREAD"}  # a group's mode as each side writes it
ASIDE = ("isCrypto", "isPrivateMode", "isP2pAi")  # chats with a person beside the ordinary one

log = logging.getLogger("larkx")


class Skip(Exception):
    """This message cannot carry the badge; nothing was sent. code is for the settings page."""

    def __init__(self, message, code="", **detail):
        super().__init__(message)
        self.code, self.detail = code, detail


def _created(raw):
    """When a message was sent, in milliseconds, as both sides write it."""
    return str(raw.get("createTimeMs") or raw.get("create_time") or "")


def _millis(at):
    return str(round(datetime.fromisoformat(at.replace("Z", "+00:00")).timestamp() * 1000))


def _by_moment(rows, moment):
    """The rows that are alone at their moment."""
    out = {}
    for row in rows:
        out.setdefault(moment(row), []).append(row)
    return {at: same[0] for at, same in out.items() if at and len(same) == 1}


def _words(text):
    return re.sub(r"[\W_]+", "", text)


def _says(row):
    """A message's title and the longest stretch of its words: the rest is laid out differently on each side."""
    try:
        content = json.loads(row["body"]["content"])
    except (KeyError, TypeError, ValueError):  # e.g. a merged forward, whose content is a sentence
        return []
    left, found = [content], []
    while left:
        node = left.pop()
        if isinstance(node, list):
            left += node
        elif isinstance(node, dict):
            left += [v for v in node.values() if isinstance(v, (dict, list))]
            if isinstance(text := node.get("text"), str):
                for one in row.get("mentions") or []:
                    text = text.replace(one["key"], "@" + one["name"])
                found.append(_words(text))
    title = content.get("title") if isinstance(content, dict) else ""
    return [words for words in (_words(title or ""), max(found, key=len, default="")) if words]


class OpenIDs:
    """Mixed into Badge. Everything here only reads, through the computer's usual lark-cli."""

    def __init__(self, adapter):
        self.adapter = adapter
        self.usual = lark_cli.Cli()  # the computer's, for reading what only it may read
        self.known = {}  # (account, what) -> (until, value)
        self._signed = None  # the sign-in it was learnt with

    def _keep(self, key, look):
        if self.adapter.client is not self._signed:
            self._signed, self.known = self.adapter.client, {}
        known, key = self.known, (self.adapter.me, key)
        hit = known.get(key)
        if hit and time.monotonic() < hit[0]:
            return hit[1]
        value = look()
        known[key] = (time.monotonic() + (MISSING_FOR if value is None else KNOWN_FOR), value)
        return value

    def _forget_chat(self, chat):
        self.known.pop((self.adapter.me, "chat:" + chat), None)

    # Sign-ins of a lark-cli.

    @staticmethod
    def _sign_in(cli, profile, scopes, left):
        """The profile's user sign-in with these scopes, which lark-cli reads without asking Feishu."""
        user = (cli.run(["auth", "status", "--profile", profile], timeout=left()).get("identities") or {}).get("user") or {}
        until = user.get("refreshExpiresAt")  # lark-cli renews the sign-in itself up to then
        if until and datetime.fromisoformat(until) <= datetime.now(timezone.utc):
            raise Skip("机器人的授权已过期", "expired")
        if not user.get("available"):
            raise Skip("机器人还没有授权", "not_authorized")
        if missing := [s for s in scopes if s not in user.get("scope", "").split()]:
            raise Skip("机器人缺少权限：" + "、".join(missing), "scope", missing=missing)
        return user

    @staticmethod
    def _lack(error):
        """What the settings page is told of it."""
        if isinstance(error, Skip) and error.code:
            return {"code": error.code, **error.detail}
        return {"code": "unreachable", "error": str(error)}

    @staticmethod
    def _list(cli, left):
        listed = cli.run(["profile", "list"], timeout=left())
        return {p["appId"]: p["name"] for p in reversed(listed if isinstance(listed, list) else [])
                if p.get("appId") and p.get("name")}

    def _reader(self, left):
        """The profile of the usual lark-cli that _find_reader finds."""
        profile = self._keep("reader", lambda: self._find_reader(left)[0])
        if not profile:
            raise Skip("没有能读你消息的 lark-cli 登录，认不出本人和会话", "reader")
        return profile

    def _find_reader(self, left):
        """A profile of the usual lark-cli that may read messages and is signed in to by the
        person larkx is. Without one, None and what the nearest to it lacks."""
        if not self.usual.installed():
            return None, {"code": "no_cli"}
        try:
            mine = self._native(self.adapter.me, self.adapter.user_name(self.adapter.me, self.adapter.self_chat))["email"]
            profiles = self._list(self.usual, left)
        except (Skip, CliError, *UNREADABLE) as e:
            return None, self._lack(e)
        lacks = []
        for profile in profiles.values():
            login = self.usual.command("auth", "login", "--profile", profile, "--scope", " ".join(READ_SCOPES))
            try:
                self._sign_in(self.usual, profile, READ_SCOPES, left)
                if not self._people(profile, mine, left, "--user-ids", "me"):
                    raise Skip("登录的是别的账号", "other_account")
                return profile, None
            except (Skip, CliError, KeyError) as e:
                log.debug("lark-cli profile %s cannot read messages: %s", profile, e)
                lacks.append({"profile": profile, "login": login, **self._lack(e)})
        return None, min(lacks, key=lambda lack: NEAREST.index(lack["code"]), default={"code": "no_bot"})

    # People.

    def _native(self, uid, name):
        """What the web client shows for this very person, with an email."""
        def look():
            found = self.adapter.native_inbox.search_users(name, lark_inbox.SEARCH_USERS_MAX_RETURN)["users"]
            return next((u for u in found if u["id"] == uid and u.get("email")), None)
        person = name and self._keep("native:" + uid, look)
        if not person:
            raise Skip("查不到%s的公司邮箱" % (name or "对方"))
        return person

    def _people(self, reader, email, left, *by):
        """Those of the people searched for whose work email this is; a private one proves nothing."""
        found = self.usual.run(["contact", "+search-user", *by, "--as", "user", "--profile", reader], timeout=left())
        return [u for u in found["data"].get("users") or [] if email.lower() == str(u.get("enterprise_email")).lower()]

    def _contact(self, reader, uid, name, left):
        """The same person on the open platform. An email may be someone else's by now, so the name must agree too."""
        def look():
            found = self._people(reader, native["email"], left, "--query", native["email"])
            return found[0] if len(found) == 1 and found[0].get("localized_name") == native["name"] else None
        native = self._native(uid, name)
        person = self._keep("contact:" + uid, look)
        if not person:
            raise Skip("换不出%s的 ID" % name)
        return person

    def _union(self, reader, uid, name, left):
        """A mentioned person's union ID, the same for every app of the company."""
        if uid == "all":
            return uid

        def look():
            return (self.usual.api(reader, "GET", "/open-apis/contact/v3/users/" + self._contact(reader, uid, name, left)["open_id"],
                                   params={"user_id_type": "open_id"}, timeout=left()).get("user") or {}).get("union_id")
        union = self._keep("user:" + uid, look)
        if not union:
            raise Skip("换不出 @%s 的 ID" % name)
        return union

    # Chats.

    def _other(self, chat, info):
        """(number, name) of the person a direct chat is with, or yourself."""
        adapter = self.adapter
        if any(info.get(mark) is not False for mark in ASIDE):
            raise Skip("不是普通的单聊")  # a person's chat ID is that of the ordinary one
        if chat == adapter.self_chat:
            return adapter.me, adapter.user_name(adapter.me, chat)
        others = [(uid, name) for uid, (name, _, bot) in adapter.chatters(chat).items() if uid != adapter.me and bot is False]
        if len(others) != 1:
            raise Skip("认不出单聊的对方")
        return others[0]

    def _open_chat(self, reader, chat, info, left):
        """A chat's oc_ ID, the same for every app."""
        def look():
            if info.get("type") == CHAT_P2P:
                found = [self._contact(reader, *self._other(chat, info), left).get("p2p_chat_id")]
            else:
                found = self._groups_like(reader, info.get("name"), CHAT_MODES.get(info.get("chatMode")), left)
            return self._same_chat(reader, chat, [one for one in found if one], left)
        open_chat = self._keep("chat:" + chat, look)
        if not open_chat:
            raise Skip("没能确认这是哪个会话")
        return open_chat

    def _groups_like(self, reader, name, mode, left):
        """Your groups of exactly that name and mode; none when there may be more than shown."""
        if not name or not mode:
            return []
        found = self.usual.run(["im", "+chat-search", "--query", name[:SEARCH_MOST], "--disable-search-by-user",
                                "--page-size", "100", "--search-types", "private,public_joined", "--as", "user", "--profile", reader], timeout=left())["data"]
        return [] if found.get("has_more") else [c["chat_id"] for c in found.get("chats") or []
                                                if c.get("name") == name and c.get("chat_mode") == mode]

    def _same_chat(self, reader, chat, candidates, left):
        """The only one of them with the same recent messages, or None."""
        if not candidates:
            log.info("chat %s: nothing on the open platform to compare it with", chat)
            return None
        mine = _by_moment((m for m in self.adapter.history.page(chat, keep=False)[0] if m.get("at")), lambda m: _millis(m["at"]))
        near = []
        for one in candidates:  # hardly ever more than one
            with ThreadPoolExecutor(max_workers=2) as pool:
                names = pool.submit(self._sender_names, reader, one, left)
                rows = self._messages(reader, left, container_id_type="chat", container_id=one,
                                      sort_type="ByCreateTimeDesc").get("items") or []
                names = names.result()
            theirs = _by_moment(rows, _created)
            if both := [(mine[at], theirs[at]) for at in mine if at in theirs]:
                near.append((one, both, names))
        if len(near) != 1:
            log.info("chat %s: %d share a message with it", chat, len(near))
            return None
        (one, both, names), = near
        alike = sum(self._alike(m, row, names) for m, row in both)
        if len(both) < SAME_MESSAGES or not alike:
            log.info("chat %s: %d messages at the same time, %d of them alike", chat, len(both), alike)
            return None
        return one

    @staticmethod
    def _alike(mine, theirs, names):
        """The same sender and the same words."""
        sender, text = names.get((theirs.get("sender") or {}).get("id")), _words(mine.get("text") or "")
        return bool(sender) and sender == mine.get("sender_name") and any(words in text for words in _says(theirs))

    def _sender_names(self, reader, open_chat, left):
        found = self.usual.run(["im", "+chat-messages-list", "--chat-id", open_chat, "--page-size", "50", "--no-reactions",
                                "--as", "user", "--profile", reader], timeout=left())["data"]
        return {m["sender"].get("id"): m["sender"].get("name") for m in found.get("messages") or [] if m.get("sender")}

    # Messages.

    def _messages(self, reader, left, **params):
        return self.usual.api(reader, "GET", "/open-apis/im/v1/messages", params={"page_size": 50, **params}, timeout=left())

    def _open_message(self, reader, chat, open_chat, mid, left):
        """A message's om_ ID, the same for every app, found by the moment it was sent."""
        def named(raw, rows):
            return _by_moment(rows, _created).get(_created(raw))

        def in_chat(raw):
            second = int(_created(raw) or 0) // 1000
            return named(raw, self._messages(reader, left, container_id_type="chat", container_id=open_chat,
                                             start_time=str(second), end_time=str(second + 1)).get("items") or [])

        inbox = self.adapter.native_inbox
        raw = inbox.message(chat, mid)
        row = in_chat(raw)
        root = lark_inbox.raw_id(raw.get("rootId"))
        if row is None and root and root != mid:  # a comment: listed only in its topic
            topic, page = in_chat(inbox.message(chat, root)) or {}, ""
            for _ in range(THREAD_PAGES if topic.get("thread_id") else 0):
                got = self._messages(reader, left, container_id_type="thread", container_id=topic["thread_id"],
                                     sort_type="ByCreateTimeDesc", **({"page_token": page} if page else {}))
                row, page = named(raw, got.get("items") or []), got.get("page_token")
                if row or not (got.get("has_more") and page):
                    break
        if row is None:
            raise Skip("换不出原消息的 ID")
        return row["message_id"]
