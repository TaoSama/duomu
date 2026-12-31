"""角标发送: your messages sent through a Feishu app, which Feishu then names under the bubble.

A lark-cli kept for this alone sends them, as you, on this computer; the usual one only
reads (lark_badge_ids.py). Whatever turns out impossible before anything is sent raises
Skip, and the message goes out the usual way. Once a send is submitted nothing is sent twice.
"""
import contextlib
import hashlib
import json
import logging
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from itertools import cycle

import lark_cli
import lark_inbox
import richtext
from lark_badge_ids import UNREADABLE, OpenIDs, Skip, _created, _millis
from lark_cli import CliError
from lark_conversations import NotSent, Unsure

SEND_SCOPES = ("im:message.send_as_user", "im:message", "im:resource")
PREPARE_MOST = 10  # seconds before a message gives up on the badge; the host allows for it
UPLOAD_MOST = 60  # the same with images
SUBMIT_WAIT = 12
STATUS_WAIT = 8  # each question the settings page asks
ECHO_WAIT = 3  # for Feishu to push a sent message back, which tells its number
LATE_FOR = 60  # how long to look out for one that was not pushed by then
POST_MOST = 30 << 10
OUTSIDE = ("isCrossTenant", "isCrossTenantV1", "isCrossWithKa")  # each marks a chat with people of another company
# You are not in that chat, the app may not write to that person (or they left), there is no such chat.
# Feishu documents each as a refusal, so the message may still go out the usual way.
CANNOT_REACH = (230002, 230013, 230034)

log = logging.getLogger("larkx")


# The post as the open platform takes it.

def _markdown(pieces, people, labels):
    """A line that needs a Markdown element: inline code or a quote."""
    _no_emojis(pieces, labels)
    out = []
    for kind, *rest in pieces:
        if kind == "code":
            tick = "``" if "`" in rest[0] else "`"
            out.append(tick + rest[0] + tick)
        elif kind == "a":
            out.append("[%s](%s)" % (richtext.escape_markdown(rest[0]), rest[1]))
        elif kind == "at":
            out.append('<at user_id="%s">%s</at>' % (people[rest[1]], richtext.escape_markdown(rest[0][1:])))
        else:
            text, style = richtext.escape_markdown(rest[0]), rest[1]
            for mark, on in (("~~", "textDecoration"), ("*", "fontStyle"), ("**", "fontWeight")):
                if on in style:
                    text = mark + text + mark
            out.append(text)
    line = "".join(out)
    words = line.lstrip(" \t")
    return "\u00a0" * len(line[:len(line) - len(words)].expandtabs(4)) + words  # plain spaces would make it a code block


def _no_emojis(pieces, labels):
    if any(key for p in pieces if p[0] == "text" for _, key in richtext.split_emojis(p[1], labels)):
        raise Skip("引用、尾标或行内代码旁有飞书表情，这样发只会显示成文字")


def _line(pieces, people, labels):
    if any(p[0] == "code" for p in pieces):
        return [{"tag": "md", "text": _markdown(pieces, people, labels)}]
    out = []
    for kind, *rest in pieces or [("text", " ", {})]:
        if kind == "a":
            out.append({"tag": "a", "text": rest[0], "href": rest[1]})
        elif kind == "at":
            out.append({"tag": "at", "user_id": people[rest[1]]})
        else:
            style = [name for name, on in (("bold", "fontWeight"), ("italic", "fontStyle"),
                                           ("lineThrough", "textDecoration")) if on in rest[1]]
            for text, key in richtext.split_emojis(rest[0], labels):
                out.append({"tag": "emotion", "emoji_type": key} if key else {"tag": "text", "text": text, "style": style})
    return out


def with_images(lines, keys, footer):
    """The pictures follow the text, a paragraph each, above the footer."""
    end = len(lines) - bool(footer.strip())
    return lines[:end] + [[{"tag": "img", "image_key": key}] for key in keys] + lines[end:]


def post_content(markdown, footer, people, labels, rainbow):
    """The paragraphs of the same post that richtext.build makes for the web client."""
    lines = []
    body = richtext.blocks(markdown)
    for kind, *rest in body:
        if kind == "p":
            lines.append(_line(rest[0], people, labels))
        elif kind == "quote":
            lines.append([{"tag": "md", "text": "\n".join("> " + _markdown(p, people, labels) for p in rest[0])}])
        else:
            lines.append([{"tag": "code_block", "language": richtext.LANGUAGES.get(rest[0], ""),
                           "text": "\n".join(rest[1])}])
    if footer.strip():
        colors = cycle(richtext.RAINBOW_COLORS)
        quoted = richtext.blocks("", footer)[-1][1]
        lines.append([{"tag": "md", "text": "\n".join(
            "> " + (richtext.rainbow_line(richtext.pieces_text(p), colors) if rainbow and richtext.colorable(p)
                    else _markdown(p, people, labels)) for p in quoted)}])
    return lines


class Badge(OpenIDs):
    def __init__(self, adapter, home):
        super().__init__(adapter)
        self.own = lark_cli.Cli(home)  # sends, with files of its own in home
        self.arrived = threading.Condition()
        self.sending = {}  # chat -> sends in it right now
        self.held = {}  # chat -> your own messages pushed meanwhile
        self.late = {}  # chat -> [(until, created)] of sends whose message was not seen yet

    # Which apps can send.

    def _profiles(self, left):
        """The apps that may send and the lark-cli profile of each."""
        return self._keep("profiles", lambda: self._read_profiles(left))

    def _read_profiles(self, left):
        found, oldest = self.own.version(timeout=left()), ".".join(map(str, lark_cli.OLDEST))
        if found is None:
            raise Skip("这台电脑没有角标专用的 lark-cli", "no_cli", oldest=oldest)
        if found < lark_cli.OLDEST:
            raise Skip("lark-cli 版本太旧", "old_cli", version=".".join(map(str, found)), oldest=oldest)
        return self._list(self.own, left)

    def _check_person(self, app, profile, user, left):
        """The app must be signed in to by the person larkx is signed in as."""
        def union(cli, name):
            return cli.api(name, "GET", "/open-apis/authen/v1/user_info", timeout=left()).get("union_id")

        def look():
            mine = self._keep("union", lambda: union(self.usual, self._reader(left)))
            return bool(mine) and union(self.own, profile) == mine
        # By who is signed in there, so another sign-in is looked at again.
        if not self._keep("person:%s:%s" % (app, user.get("openId")), look):
            raise Skip("机器人授权的不是飞书扩展登录的账号", "other_account")

    def _check(self, app, profiles, left):
        profile = profiles.get(app)
        if not profile:
            raise Skip("这台电脑没有配置所选的机器人", "no_bot")
        user = self._sign_in(self.own, profile, SEND_SCOPES, left)
        self._check_person(app, profile, user, left)
        return profile

    def status(self):
        """What the settings page shows: the apps that may send, and what each still needs."""
        lark_inbox.require_client(self.adapter)
        if not lark_cli.apart():
            return {"code": "unsupported", "bots": []}
        self.known = {}  # the page asks after something was changed

        def left():
            return STATUS_WAIT

        def by_hand(names=()):
            name = next(n for n in map("badge{}".format, ["", *range(2, len(names) + 3)]) if n not in names)  # or it is replaced
            return {"program": self.own.program, "setup": self.own.command("config", "init", "--name", name)}

        try:
            profiles = self._profiles(left)
        except (Skip, CliError) as e:
            return {**self._lack(e), **by_hand(), "bots": []}

        def look(one):
            app, profile = one
            bot = {"app": app, "name": self._bot_name(app, profile), "code": "",
                   # lark-cli leaves out sending as you unless it is asked for by name
                   "login": self.own.command("auth", "login", "--profile", profile, "--scope", " ".join(SEND_SCOPES))}
            try:
                self._check(app, profiles, left)
            except (Skip, CliError, *UNREADABLE) as e:
                bot.update(self._lack(e))
            return bot

        reader, lacks = self._find_reader(left)
        self._keep("reader", lambda: reader)  # before every app asks for it
        with ThreadPoolExecutor(max_workers=4) as pool:
            return {"code": "", **({"reading": lacks} if lacks else {}), **by_hand(profiles.values()), "bots": list(pool.map(look, profiles.items()))}

    def _bot_name(self, app, profile):
        def look():
            try:
                return self.own.api(profile, "GET", "/open-apis/bot/v3/info", identity="bot", timeout=STATUS_WAIT).get("app_name")
            except CliError as e:
                log.warning("name of app %s: %s", app, e)
                return None
        return self._keep("name:" + app, look) or profile

    # Sending.

    def prepare(self, app, client, chat, markdown, footer, anchor, images):
        """Everything up to the send itself, or Skip. anchor is the web client's own
        request for the same message, which says what it answers and how."""
        until = time.monotonic() + (UPLOAD_MOST if images else PREPARE_MOST)

        def left():
            rest = until - time.monotonic()
            if rest <= 0:
                raise Skip("准备角标发送超时")
            return rest

        if not lark_cli.apart():
            raise Skip("飞书扩展所在的电脑不是 Linux，分不开两份 lark-cli 登录")
        adapter = self.adapter
        try:
            info = adapter.chats_now([chat]).get(chat) or {}
            if any(info.get(mark) for mark in OUTSIDE):
                raise Skip("会话里有公司外部的人")
            if unsaid := [mark for mark in OUTSIDE if info.get(mark) is not False]:
                raise Skip("确认不了会话里有没有公司外部的人：飞书没说明 " + "、".join(unsaid))
            profiles = self._profiles(left)
            mentions = {p[2]: p[1][1:] for b in richtext.blocks(markdown) if b[0] == "p" for p in b[1] if p[0] == "at"}
            reader = self._reader(left)

            def place():
                open_chat = self._open_chat(reader, chat, info, left)
                return open_chat, anchor.parentId and self._open_message(reader, chat, open_chat, anchor.parentId, left)
            with ThreadPoolExecutor(max_workers=6) as pool:
                checked, placed = pool.submit(self._check, app, profiles, left), pool.submit(place)
                people = pool.map(lambda one: self._union(reader, *one, left), mentions.items())
                profile, (open_chat, parent) = checked.result(), placed.result()
                people = dict(zip(mentions, people))
            labels = richtext.emoji_keys(adapter.emojis()) if "[" in markdown + footer else {}
            text = post_content(markdown, footer, people, labels, adapter.rainbow_footer)
            if len(json.dumps(text, ensure_ascii=False).encode()) > POST_MOST - 200 * len(images):
                raise Skip("内容超过 30 KB")  # before any picture is uploaded for nothing
            keys = [self.own.api(profile, "POST", "/open-apis/im/v1/images", body={"image_type": "message"},
                                 upload=("image", i.content), timeout=left())["image_key"] for i in images]
            content = json.dumps({"zh_cn": {"title": "", "content": with_images(text, keys, footer)}}, ensure_ascii=False)
            in_thread = bool(anchor.isReplyInThread) or bool(parent) and client.is_thread_chat(chat)
            left()
        except Skip:
            raise
        except Exception as e:  # nothing has gone out, whatever it is
            if getattr(e, "code", None) in CANNOT_REACH:
                self._forget_chat(chat)
            raise Skip(str(e) or type(e).__name__) from e
        return profile, open_chat, parent, in_thread, content

    def submit(self, ready, client, chat, ref):
        """Sends what prepare made, once, and returns the web client's message id. Skip when
        Feishu answers that the app cannot reach the chat: it surely did not go out."""
        with self._holding(chat):
            if self.adapter.client is not client:
                raise NotSent("飞书登录会话已变更")
            try:
                data = self._send(*ready, hashlib.sha256((ref or uuid.uuid4().hex).encode()).hexdigest()[:32])
                return self._native_id(client, chat, data)
            except Skip:
                self._forget_chat(chat)
                raise
            finally:
                self.adapter.history.invalidate(chat)
                self.adapter.native_inbox.invalidate(chat)

    def _send(self, profile, open_chat, parent, in_thread, content, key):
        path, params = "/open-apis/im/v1/messages", None
        body = {"msg_type": "post", "content": content, "uuid": key}
        if parent:
            path += "/%s/reply" % parent
            body["reply_in_thread"] = in_thread
        else:
            params, body["receive_id"] = {"receive_id_type": "chat_id"}, open_chat
        try:
            data = self.own.api(profile, "POST", path, params=params, body=body, timeout=SUBMIT_WAIT)
        except CliError as e:
            if e.refused and e.code in CANNOT_REACH:
                raise Skip("飞书说这个应用发不到这个会话：%s" % e) from e
            if e.refused:
                raise NotSent("飞书没有接受：%s" % e) from e
            raise Unsure("没收到飞书的答复，可能已经发出：%s" % e) from e
        if not data.get("message_id"):
            raise Unsure("飞书收下了但没给消息 id，可能已经发出")
        return data

    @contextlib.contextmanager
    def _holding(self, chat):
        with self.arrived:
            self.sending[chat] = self.sending.get(chat, 0) + 1
        try:
            yield
        finally:
            held = []
            with self.arrived:
                self.sending[chat] -= 1
                if not self.sending[chat]:
                    del self.sending[chat]
                    held = self.held.pop(chat, [])
            for msg, on_message, got in held:
                self.adapter._deliver_push(msg, on_message, got)

    def hold(self, msg, on_message, got):
        """Keeps your own message until the sends going on in its chat are over: only then
        is it known whether it is the echo of one. True when it was taken."""
        chat = str(msg.get("chat_id") or "")
        if chat not in self.sending and chat not in self.late or str(msg.get("from_id") or "") != self.adapter.me:
            return False
        with self.arrived:
            if chat in self.sending:
                self.held.setdefault(chat, []).append((msg, on_message, got))
                self.arrived.notify_all()
                return True
            late = [one for one in self.late.pop(chat, []) if one[0] > time.monotonic()]
            if late:
                self.late[chat] = late
        mid = str(msg.get("msg_id") or "")
        if late and self._is(self.adapter.client, chat, mid, *(created for _, created in late)):
            self.adapter._record_own_mid(mid)
        return False

    def _matches(self, raw, *created):
        return bool(_created(raw)) and _created(raw) in created and str(raw.get("fromId") or "") == self.adapter.me

    def _is(self, client, chat, mid, *created):
        try:
            return self._matches(lark_inbox.pull_message(self.adapter, client, chat, mid), *created)
        except UNREADABLE as e:
            log.warning("reading message %s to match a send: %s", mid, e)
            return False

    def _native_id(self, client, chat, data):
        """The number of the message just sent; its om_ ID when Feishu does not show it in time.
        Feishu has taken the message by now, so nothing that fails here may say otherwise."""
        created, looked = _created(data), set()
        until = time.monotonic() + ECHO_WAIT
        while (rest := until - time.monotonic()) > 0:
            with self.arrived:
                new = {str(m.get("msg_id")) for m, _, _ in self.held.get(chat, [])} - looked
                if not new:
                    self.arrived.wait(rest)
                    continue
            looked |= new
            for mid in new:
                if self._is(client, chat, mid, created):
                    self.adapter._record_own_mid(mid)
                    return mid
        try:
            self.adapter.history.invalidate(chat)
            for row in self.adapter.history.page(chat, keep=False)[0]:  # topics have no positions of messages
                if row.get("owner") and row.get("at") and _millis(row["at"]) == created:
                    self.adapter._record_own_mid(row["id"])
                    return row["id"]
        except Exception as e:
            log.warning("finding a message just sent with the badge: %s", e)
        with self.arrived:
            self.late.setdefault(chat, []).append((time.monotonic() + LATE_FOR, created))
        return data["message_id"]
