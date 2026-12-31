import json
import os
import stat
import sys
import tempfile
import threading
import time
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest.mock import patch

from test_adapter import U, answer
from test_send_images import backend, blob, extension

import lark_badge
import lark_badge_ids
import lark_cli
import richtext
from lark_conversations import NotSent
from google.protobuf.message import DecodeError
from peer import Error

APP, READER = "cli_example_badge", "cli_example_reader"
ME, CHAT, SELF = "987", "7001", "7002"
CREATED = "1767168000123"
BEFORE = "1767167990456", "1767167980789"  # two messages that were there already
# What lark-cli answers, by the state file beside it; every call is noted there too, with
# where it would keep its sign-ins.
CLI = """#!%s -I
import json, os, sys, time
here = os.path.dirname(os.path.abspath(__file__))
args = sys.argv[1:]
state = json.load(open(here + "/state.json"))
data = b"" if sys.stdin.isatty() else sys.stdin.buffer.read()
with open(here + "/calls.jsonl", "a") as f:
    f.write(json.dumps({"args": args, "stdin": data.decode("latin-1"),
                        "kept": [os.environ.get("LARKSUITE_CLI_CONFIG_DIR"), os.environ.get("LARKSUITE_CLI_DATA_DIR")]}) + "\\n")
if args == ["--version"]:
    print("lark-cli version " + state["version"]); sys.exit()
profile = args[args.index("--profile") + 1] if "--profile" in args else ""
if args[:2] == ["profile", "list"]:
    print(json.dumps([{"name": n, "appId": p["app"]} for n, p in state["profiles"].items()])); sys.exit()
if args[:2] == ["auth", "status"]:
    print(json.dumps({"identities": {"user": state["profiles"][profile]["user"]}})); sys.exit()
if args[0] in ("contact", "im"):  # a shortcut; people by what was searched for
    key = " ".join(args[:2]) + (" " + args[3] if args[0] == "contact" else "")
else:
    key = args[1] + " " + args[2] + (" thread" if '"thread"' in " ".join(args) else "")
reply = state["replies"].get(profile + " " + key, state["replies"].get(key))
if reply is None:
    reply = {"error": {"type": "api", "code": 99992402, "message": "no reply for " + key}}
if "sleep" in reply: time.sleep(reply["sleep"])
if "raw" in reply: sys.stdout.write(reply["raw"]); sys.exit(reply.get("exit", 0))
if "error" in reply: sys.stderr.write(json.dumps({"ok": False, "error": reply["error"]})); sys.exit(1)
print(json.dumps({"ok": True, "data": reply}))
""" % sys.executable
OUTSIDE = ("isCrossTenant", "isCrossTenantV1", "isCrossWithKa")
# What Feishu answers for a chat, cut down to a shape seen live. It never says the oc_ ID,
# and only a chat without topics has positions of messages.
DIRECT = {"type": 1, "chatMode": 1, "isCrypto": False, "isPrivateMode": False, "isP2pAi": False,
          **dict.fromkeys(OUTSIDE, False), "lastMessagePosition": 3}
GROUP = {"type": 2, "chatMode": 1, "name": "示例群", "isCrypto": False, "isPrivateMode": False,
         **dict.fromkeys(OUTSIDE, False), "lastMessagePosition": 3}
TOPICS = {**{k: v for k, v in GROUP.items() if k != "lastMessagePosition"}, "chatMode": 3, "lastThreadPosition": 3}
OTHER = "654"
READ = lark_badge_ids.READ_SCOPES
SEND = "POST /open-apis/im/v1/messages"
REPLY = SEND + "/om_parent/reply"
SENT = {"message_id": "om_sent", "create_time": CREATED}
ALL = " ".join(lark_badge.SEND_SCOPES)


def user(scope=ALL, **more):
    return {"available": True, "tokenStatus": "valid", "scope": scope, "openId": "ou_example",
            "refreshExpiresAt": "2999-01-01T00:00:00+08:00", **more}


def person(name, chat, shown="示例同事"):
    return {"open_id": "ou_" + name, "localized_name": shown, "email": name + "@mail.example.com", "enterprise_email": name + "@example.com", "p2p_chat_id": chat}


def listed(mid, created, sender, text):
    """A message as the open platform lists it: whom it is from only by ID."""
    return {"message_id": mid, "create_time": created, "msg_type": "text", "sender": {"id": sender, "id_type": "open_id", "sender_type": "user"},
            "body": {"content": json.dumps({"text": text}, ensure_ascii=False)}}


def shown(mid, created, sender, text, owner=False):
    """The same as history.page gives it."""
    at = datetime.fromtimestamp(int(created) / 1000, timezone.utc).isoformat().replace("+00:00", "Z")
    return {"id": mid, "at": at, "sender_name": sender, "text": text, "owner": owner}


def unreadable(*_, **__):
    raise DecodeError("garbled")


class Badge(unittest.TestCase):
    def setUp(self):
        self.dir = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.home, self.usual = self.dir / "lark-cli", self.dir / "usual"
        for place in (self.home / "bin", self.usual):
            place.mkdir(parents=True)
            cli = place / "lark-cli"
            cli.write_text(CLI)
            cli.chmod(cli.stat().st_mode | stat.S_IXUSR)
        self.enterContext(patch.dict(os.environ, {"PATH": str(self.usual)}))
        self.enterContext(patch.object(lark_badge, "ECHO_WAIT", 0.3))
        self.state = {"version": "1.0.102", "profiles": {
            "badge": {"app": APP, "user": user()},
        }, "usual": {"version": "1.0.95", "profiles": {
            "reader": {"app": READER, "user": user(" ".join(READ))},
        }}, "replies": {
            "GET /open-apis/authen/v1/user_info": {"union_id": "on_me", "name": "示例账号"},
            "badge GET /open-apis/bot/v3/info": {"app_name": "示例机器人"},
            "contact +search-user me": {"users": [person("me", "oc_self", "示例账号")], "has_more": False},
            "contact +search-user other@example.com": {"users": [person("other", "oc_direct")], "has_more": False},
            "im +chat-search": {"chats": [{"chat_id": "oc_chat", "name": "示例群", "chat_mode": "DEFAULT"},
                                          {"chat_id": "oc_other", "name": "示例群二", "chat_mode": "DEFAULT"}], "has_more": False},
            "im +chat-messages-list": {"messages": [
                {"message_id": "om_a", "create_time": "2025-12-31 16:00", "sender": {"id": "ou_other", "name": "示例同事"}}], "has_more": False},
            "reader GET /open-apis/im/v1/messages": {"items": [
                listed("om_parent", CREATED, "ou_me", "你好"), listed("om_a", BEFORE[0], "ou_other", "明天上线？"),
                listed("om_b", BEFORE[1], "ou_me", "收到")]},
            SEND: SENT, REPLY: SENT,
        }}
        self.reader = self.state["usual"]["profiles"]["reader"]["user"]
        self.f = f = backend(answer("123"))
        f.me, f.self_chat = ME, SELF
        f.user_name = lambda *_: "示例账号"
        self.chat = dict(GROUP)
        f.chats_now = lambda ids: {i: dict(self.chat) for i in ids}
        f.chatters = lambda chat: {ME: ("示例账号", "", False), OTHER: ("示例同事", "", False)}
        self.people = [{"id": ME, "name": "示例账号", "email": "me@example.com"},
                       {"id": OTHER, "name": "示例同事", "email": "other@example.com"}, {"id": "655", "name": "示例同事"}]
        f.native_inbox.search_users = lambda name, limit: {"users": [u for u in self.people if u["name"] == name]}
        self.window = [shown("53", BEFORE[1], "示例账号", "收到", owner=True), shown("54", BEFORE[0], "示例同事", "明天 上线？")]
        f.history.page = lambda chat, keep=True: ([*self.window, *(
            shown(raw["id"], raw["createTimeMs"], "", "", owner=raw["fromId"] == ME) for raw in self.raws.values())], {}, False)
        f.emojis = lambda: {"OK": ("OK", "")}
        self.raws = {"55": {"id": "55", "chatId": CHAT, "fromId": ME, "createTimeMs": CREATED}}
        self.enterContext(patch.object(lark_badge.lark_inbox, "pull_message", lambda a, c, chat, mid: self.raws[mid]))
        f._deliver_body = lambda msg, *_, **k: self.heard.append(msg["msg_id"])
        self.heard = []
        f.badge.own = lark_cli.Cli(str(self.home))
        self.ext = extension(self.dir, f)

    def write(self):
        (self.home / "bin/state.json").write_text(json.dumps(self.state))
        (self.usual / "state.json").write_text(json.dumps({**self.state, **self.state["usual"]}))

    def send(self, text="你好", ref="r1", **more):
        self.write()
        return self.ext.send({"ref": ref, "chat": CHAT, "text": text, "badge_app": APP, **more})

    def calls(self, start="", place="lark-cli/bin"):
        """What the lark-cli that sends was asked, or the one in place."""
        try:
            lines = (self.dir / place / "calls.jsonl").read_text().splitlines()
        except FileNotFoundError:
            return []
        return [c for c in map(json.loads, lines) if " ".join(c["args"][1:3]).startswith(start)]

    def posted(self):
        call, = self.calls("POST /open-apis/im/v1/messages")
        body = json.loads(call["stdin"].encode("latin-1"))
        return call["args"], body, json.loads(body["content"])["zh_cn"]["content"]

    def assertNative(self, result, why):
        self.assertEqual(result["message_id"], "123")
        self.assertIn(why, result["no_badge"])
        self.assertEqual(len(self.f.client.sent), 1)
        self.assertEqual(self.calls("POST /open-apis/im/v1/messages"), [])

    def test_sends_as_you_through_the_chosen_app_only(self):
        self.assertEqual(self.send("**好** [OK]"), {"message_id": "55"})
        args, body, content = self.posted()
        self.assertEqual(args[args.index("--as") + 1], "user")
        self.assertEqual(args[args.index("--profile") + 1], "badge")
        self.assertEqual((body["receive_id"], body["msg_type"]), ("oc_chat", "post"))
        self.assertNotIn("好", " ".join(args))
        self.assertEqual(content, [[{"tag": "text", "text": "好", "style": ["bold"]}, {"tag": "text", "text": " ", "style": []},
                                    {"tag": "emotion", "emoji_type": "OK"}]])
        self.assertEqual(self.f.client.sent, [])
        self.assertEqual(self.send(), {"message_id": "55"})  # the same ref again
        self.assertEqual(len(self.calls(SEND)), 1)

    def test_without_the_badge_lark_cli_is_never_run(self):
        self.write()
        self.assertEqual(self.ext.send({"ref": "r1", "chat": CHAT, "text": "你好"}), {"message_id": "123"})
        self.assertEqual(self.calls(), [])

    def test_badge_and_footer_go_together_in_both_colors(self):
        for rainbow in (False, True):
            with self.subTest(rainbow=rainbow):
                self.f.rainbow_footer = rainbow
                (self.home / "bin/calls.jsonl").unlink(missing_ok=True)
                self.send("正文\n\n来自 Duomu", ref="f%d" % rainbow, footer="来自 Duomu")
                content = self.posted()[2]
                self.assertEqual(content[0], [{"tag": "text", "text": "正文", "style": []}])
                mark, = content[-1]
                self.assertEqual(mark["tag"], "md")
                self.assertTrue(mark["text"].startswith("> "))
                self.assertEqual("<span style" in mark["text"], rainbow)
                shown = richtext.rainbow_text(mark["text"][2:]) if rainbow else mark["text"][2:]
                self.assertEqual(shown, "来自 Duomu")

    def test_keeps_the_look_of_a_post(self):
        self.send("跑 `a*b` 吧\n> 引用 **重点**\n```go\nx := 1\n```\n[链接](https://example.com)")
        self.assertEqual(self.posted()[2], [
            [{"tag": "md", "text": "跑 `a*b` 吧"}],
            [{"tag": "md", "text": "> 引用 **重点**"}],
            [{"tag": "code_block", "language": "GO", "text": "x := 1"}],
            [{"tag": "a", "text": "链接", "href": "https://example.com"}],
        ])

    def test_images_are_uploaded_then_sent_in_the_post(self):
        self.state["replies"]["POST /open-apis/im/v1/images"] = {"image_key": "img_1"}
        self.send("附图", images=[blob()])
        upload, = self.calls("POST /open-apis/im/v1/images")
        self.assertIn("image=-", upload["args"])
        self.assertTrue(upload["stdin"].encode("latin-1").startswith(b"\x89PNG"))
        self.assertEqual(self.posted()[2][-1], [{"tag": "img", "image_key": "img_1"}])

    def test_answers_the_same_message_the_same_way(self):
        self.f.native_inbox.message = lambda chat, mid: {
            "id": mid, "chatId": CHAT, "createTimeMs": CREATED, "chatType": U.L.entities.Message.GROUP}
        for mode, topic_group, in_thread in (("quote", False, False), ("create_topic", False, True), ("comment", True, True)):
            with self.subTest(mode=mode):
                self.f.client.thread = topic_group
                (self.home / "bin/calls.jsonl").unlink(missing_ok=True)
                self.assertEqual(self.send(ref=mode, reply_to="55", reply_mode=mode)["message_id"], "55")
                args, body, _ = self.posted()
                self.assertTrue(args[2].endswith("/om_parent/reply"))
                self.assertIs(body["reply_in_thread"], in_thread)

    def test_a_comment_is_found_in_its_topic(self):
        at = {"60": CREATED, "61": "1767168009999"}
        self.f.native_inbox.message = lambda chat, mid: {
            "id": mid, "chatId": CHAT, "createTimeMs": at[mid], "rootId": "60", "chatType": U.L.entities.Message.GROUP}
        replies = self.state["replies"]
        items = replies["reader GET /open-apis/im/v1/messages"]["items"]
        items[0] = {"message_id": "om_root", "create_time": CREATED, "thread_id": "omt_1"}
        replies["reader GET /open-apis/im/v1/messages thread"] = {"items": [
            {"message_id": "om_parent", "create_time": at["61"]}]}
        self.assertEqual(self.send(reply_to="61", reply_mode="quote")["message_id"], "55")
        self.assertTrue(self.posted()[0][2].endswith("/om_parent/reply"))

    def test_mentions_use_the_id_every_app_knows(self):
        self.people += [{"id": "42", "name": "示例", "email": "a@example.com"}, {"id": "43", "name": "示例", "email": "b@example.com"}]
        self.state["replies"].update({
            "contact +search-user a@example.com": {"users": [person("a", "oc_a", "示例"), person("aa", "oc_aa", "示例")]},
            "GET /open-apis/contact/v3/users/ou_a": {"user": {"union_id": "on_a"}}})
        self.send('<at user_id="42">示例</at> 看下')
        self.assertEqual(self.posted()[2][0][0], {"tag": "at", "user_id": "on_a"})

    def test_what_cannot_carry_it_goes_out_as_always_and_says_why(self):
        def profile(**change):
            self.state["profiles"]["badge"]["user"].update(change)
        cases = {
            **{"outside by " + mark: (lambda mark=mark: self.chat.update({mark: True}), "公司外部") for mark in OUTSIDE},
            **{mark + " not said": (lambda mark=mark: self.chat.pop(mark), mark) for mark in OUTSIDE},
            "chat not known": (lambda: setattr(self.f, "chats_now", lambda ids: {}), "公司外部"),
            "chat unreadable": (lambda: setattr(self.f, "chats_now", unreadable), "garbled"),
            "not Linux": (lambda: self.enterContext(patch.object(sys, "platform", "darwin")), "Linux"),
            "not signed in to read": (lambda: self.reader.update(refreshExpiresAt="2020-01-01T00:00:00+08:00"), "认不出本人和会话"),
            "nothing to read with": (lambda: (self.usual / "lark-cli").unlink(), "认不出本人和会话"),
            "someone else reads": (lambda: self.state["replies"].update({"contact +search-user me": {"users": [person("other", "oc_x")]}}), "认不出本人和会话"),
            "only the name is the same": (lambda: self.state["replies"].update(
                {"badge GET /open-apis/authen/v1/user_info": {"name": "示例账号"}}), "账号"),
            "not installed": (lambda: (self.home / "bin/lark-cli").unlink(), "没有角标专用的 lark-cli"),
            "old": (lambda: self.state.update(version="1.0.95"), "版本太旧"),
            "expired": (lambda: profile(refreshExpiresAt="2020-01-01T00:00:00+08:00"), "过期"),
            "not authorized": (lambda: profile(available=False, tokenStatus="missing"), "没有授权"),
            "scope": (lambda: profile(scope="im:message"), "im:message.send_as_user"),
            "another person": (lambda: self.state["replies"].update(
                {"badge GET /open-apis/authen/v1/user_info": {"union_id": "on_other"}}), "账号"),
            "app not here": (lambda: self.state["profiles"].pop("badge"), "没有配置"),
        }
        for name, (change, why) in cases.items():
            with self.subTest(name):
                self.doCleanups()
                self.setUp()
                change()
                self.assertNative(self.send(), why)

    def test_messages_the_api_cannot_carry_go_out_as_always(self):
        self.f.native_inbox.message = lambda chat, mid: {
            "id": mid, "chatId": CHAT, "createTimeMs": "1", "chatType": U.L.entities.Message.GROUP}
        long = "字" * 11000
        for name, params, why in (("mention", {"text": '<at user_id="42">示例</at>'}, "示例的公司邮箱"),
                                  ("quote", {"reply_to": "55", "reply_mode": "quote"}, "原消息"),
                                  ("long", {"text": long}, "30 KB"),
                                  # Where only Markdown keeps the look, Feishu shows an emoji as its name.
                                  ("emoji in a quote", {"text": "> 收到 [OK]"}, "表情"),
                                  ("emoji beside code", {"text": "跑 `x` [OK]"}, "表情"),
                                  ("emoji in the footer", {"text": "好\n\n尾标 [OK]", "footer": "尾标 [OK]"}, "表情")):
            with self.subTest(name):
                self.f.client.sent.clear()
                self.assertNative(self.send(ref=name, **params), why)

    def test_a_failed_image_upload_goes_out_as_always(self):
        with patch("lark_send.upload_images", return_value=[("img_native", 1, 1)]):
            self.assertNative(self.send(images=[blob()]), "no reply")

    def test_a_direct_chat_is_found_by_the_person_and_the_messages(self):
        self.chat = dict(DIRECT)
        self.assertEqual(self.send(), {"message_id": "55"})
        args, body, _ = self.posted()
        self.assertIn('{"receive_id_type": "chat_id"}', args)
        self.assertEqual(body["receive_id"], "oc_direct")
        self.f.self_chat, self.f.badge.known = CHAT, {}
        self.state["replies"]["contact +search-user me@example.com"] = self.state["replies"]["contact +search-user me"]
        (self.home / "bin/calls.jsonl").unlink()
        self.send(ref="self")
        self.assertEqual(self.posted()[1]["receive_id"], "oc_self")

    def test_an_answer_to_a_person_is_looked_up_in_that_chat(self):
        self.chat = dict(DIRECT)
        self.f.native_inbox.message = lambda chat, mid: {
            "id": mid, "chatId": CHAT, "createTimeMs": CREATED, "chatType": U.L.entities.Message.P2P}
        self.send(reply_to="55", reply_mode="quote")
        self.assertTrue(self.posted()[0][2].endswith("/om_parent/reply"))
        asked = [" ".join(c["args"]) for c in self.calls(place="usual") if "/open-apis/im/v1/messages" in c["args"]]
        self.assertEqual([('"container_id": "oc_direct"' in one) for one in asked], [True, True])

    def test_a_direct_chat_it_cannot_be_sure_of_goes_out_as_always(self):
        found = lambda *people: self.state["replies"].update({"contact +search-user other@example.com": {"users": list(people)}})
        rows = lambda *items: self.state["replies"].update({"reader GET /open-apis/im/v1/messages": {"items": list(items)}})
        for name, change, why in (
                *((mark, lambda mark=mark: self.chat.update({mark: True}), "普通的单聊") for mark in ("isCrypto", "isPrivateMode", "isP2pAi")),
                ("not said", lambda: self.chat.pop("isCrypto"), "普通的单聊"),
                ("a bot", lambda: setattr(self.f, "chatters", lambda c: {OTHER: ("示例同事", "", True)}), "对方"),
                ("not known", lambda: setattr(self.f, "chatters", lambda c: {}), "对方"),
                ("no email", lambda: self.people.pop(1), "邮箱"),
                ("two people", lambda: found(person("other", "oc_direct"), person("other", "oc_x")), "示例同事"),
                ("someone else now", lambda: found(person("other", "oc_x", "示例新人")), "示例同事"),
                ("someone else of the same name", lambda: (found(person("other", "oc_x")), rows(
                    listed("om_x", "1", "ou_x", "明天上线"), listed("om_y", "2", "ou_me", "收到"))), "哪个会话"),
                ("nobody", lambda: found(), "示例同事"),
                ("a private email only", lambda: found({**person("other", "oc_direct"), "enterprise_email": "", "email": "other@example.com"}), "示例同事"),
                ("no chat ID", lambda: found(person("other", "")), "哪个会话"),
                ("one message only", lambda: rows(listed("om_a", BEFORE[0], "ou_other", "明天上线")), "哪个会话")):
            with self.subTest(name):
                self.doCleanups()
                self.setUp()
                self.chat = dict(DIRECT)
                change()
                self.assertNative(self.send(), why)

    def group(self, rows, name="示例群", mode="DEFAULT", **more):
        self.state["replies"]["im +chat-search"] = {"chats": [{"chat_id": oc, "name": name, "chat_mode": mode} for oc in rows], "has_more": False, **more}

    def test_a_group_it_cannot_be_sure_of_goes_out_as_always(self):
        same = lambda *rows: self.state["replies"].update({"reader GET /open-apis/im/v1/messages": {"items": list(rows)}})
        mine, theirs = listed("om_b", BEFORE[1], "ou_me", "收到"), listed("om_a", BEFORE[0], "ou_other", "明天上线")
        for name, change in {
                "another chat of that name": lambda: same(listed("om_x", "1", "ou_other", "明天上线"), listed("om_y", "2", "ou_me", "收到")),
                "two with the same moment": lambda: self.group(["oc_chat", "oc_twin"]),
                "one message only": lambda: same(theirs),
                "two at one moment": lambda: same(mine, theirs, {**theirs, "message_id": "om_c"}),
                "other words": lambda: same(mine, listed("om_a", BEFORE[0], "ou_other", "别的话")),
                "another sender": lambda: same(mine, {**theirs, "sender": {"id": "ou_stranger"}}),
                "no words": lambda: same(mine, {**theirs, "body": {"content": "Merged and Forwarded Message"}}),
                "a topic group": lambda: self.group(["oc_chat"], mode="THREAD"),
                "an unknown mode": lambda: self.chat.update(chatMode=9),
                "none of that name": lambda: self.group(["oc_chat"], name="示例群二"),
                "more than shown": lambda: self.group(["oc_chat"], has_more=True),
                "no messages": lambda: self.window.clear()}.items():
            with self.subTest(name):
                self.doCleanups()
                self.setUp()
                same(mine, theirs)
                change()
                self.raws.clear()
                self.assertNative(self.send(), "哪个会话")

    def test_a_card_is_known_by_its_title(self):
        card = listed("om_a", BEFORE[0], "ou_other", "")
        card["body"]["content"] = json.dumps({"title": "构建 完成", "elements": [[{"tag": "text", "text": "只在一边有的一长段文字"}]]})
        self.state["replies"]["reader GET /open-apis/im/v1/messages"]["items"][1] = card
        self.window[1]["text"] = "构建完成"
        self.assertEqual(self.send(), {"message_id": "55"})

    def test_a_group_is_looked_up_once_for_each_sign_in(self):
        def looked():
            return sum(c["args"][:2] == ["im", "+chat-search"] for c in self.calls(place="usual"))
        self.send()
        self.send(ref="r2")
        self.assertEqual(looked(), 1)
        self.f.client = type(self.f.client)(answer("123"))
        self.send(ref="r3")
        self.assertEqual(looked(), 2)

    def test_a_chat_out_of_reach_goes_out_as_always_once_and_is_looked_up_again(self):
        for code in (230002, 230013, 230034):
            with self.subTest(code):
                self.doCleanups()
                self.setUp()
                self.ext._announce_sending = lambda *a: self.heard.append(a)
                self.send(ref="before")
                self.state["replies"][SEND] = {"error": {"type": "api", "code": code, "message": "not in chat"}}
                self.heard.clear()
                result = self.send(ref="gone")
                self.assertEqual(result["message_id"], "123")
                self.assertIn("not in chat", result["no_badge"])
                self.assertEqual((len(self.heard), len(self.f.client.sent)), (1, 1))
                self.assertEqual(self.send(ref="gone"), {"message_id": "123"})
                self.assertEqual((len(self.calls(SEND)), len(self.f.client.sent)), (2, 1))
                with patch.object(self.f, "_post_rich", side_effect=NotSent("群已禁言")), self.assertRaisesRegex(Error, "群已禁言"):
                    self.send(ref="neither")
                self.state["replies"][SEND] = SENT
                self.send(ref="after")
                self.assertEqual(sum(c["args"][:2] == ["im", "+chat-search"] for c in self.calls(place="usual")), 3)

    def test_it_is_off_where_two_lark_cli_cannot_be_kept_apart(self):
        self.write()
        with patch.object(sys, "platform", "darwin"):
            self.assertEqual(self.ext.handle("connector.badge.status", {}), {"code": "unsupported", "bots": []})
            self.assertNative(self.send(), "Linux")
        self.assertEqual(self.calls() + self.calls(place="usual"), [])

    def test_a_topic_group_shows_what_was_just_sent(self):
        self.chat = dict(TOPICS)
        self.group(["oc_chat"], mode="THREAD")
        self.assertEqual(self.send(), {"message_id": "55"})

    def test_an_indented_line_with_code_stays_a_line(self):
        self.send("- 一\n    - 二\n        - 跑 `x`")
        text = self.posted()[2][-1][0]["text"]
        self.assertEqual(text, "\u00a0" * 8 + "• 跑 `x`")

    def test_a_refusal_is_not_sent_and_may_be_sent_again(self):
        self.state["replies"][SEND] = {"error": {"type": "api", "code": 230018, "message": "muted"}}
        with self.assertRaises(Error) as e:
            self.send()
        self.assertEqual(e.exception.code, "cannot_send")
        self.assertIn("muted", e.exception.message)
        self.assertEqual(self.f.client.sent, [])  # nor through the other channel
        self.state["replies"][SEND] = SENT
        self.assertEqual(self.send(), {"message_id": "55"})

    def test_an_unknown_result_is_never_sent_again_by_either_channel(self):
        for name, reply in {"network": {"error": {"type": "network", "message": "reset"}},
                            "answer held back": {"error": {"type": "policy", "subtype": "content_safety", "message": "blocked"}},
                            "server fault": {"error": {"type": "api", "subtype": "server_error", "code": 1663, "message": "internal"}},
                            "still sending": {"error": {"type": "api", "code": 230049, "message": "being sent"}},
                            "garbled": {"raw": "<html>", "exit": 1}, "killed": {"raw": "", "exit": 137},
                            "no id": {}, "slow": {"sleep": 5}}.items():
            with self.subTest(name), patch.object(lark_badge, "SUBMIT_WAIT", 0.5 if name == "slow" else 12):
                (self.home / "bin/calls.jsonl").unlink(missing_ok=True)
                self.state["replies"][SEND] = reply
                for _ in range(2):
                    with self.assertRaises(Error) as e:
                        self.send(ref=name)
                    self.assertEqual(e.exception.code, "uncertain")
                self.assertEqual(len(self.calls(SEND)), 1)
                self.assertEqual(self.f.client.sent, [])

    def test_a_sent_message_stays_sent_when_looking_for_it_fails(self):
        page = self.f.history.page

        def lost(chat, keep=True):
            if self.calls(SEND):
                raise RuntimeError("cannot be drawn")
            return page(chat)
        for name, broken in (("list", patch.object(self.f.history, "page", lost)),
                             ("echo", patch.object(lark_badge.lark_inbox, "pull_message", unreadable))):
            with self.subTest(name), broken:
                if name == "echo":
                    self.state["replies"][SEND] = dict(SENT, sleep=0.3)

                    def echo(until=time.monotonic() + 10):
                        while not self.f.badge.hold({"chat_id": CHAT, "from_id": ME, "msg_id": "55"}, None, 0) and time.monotonic() < until:
                            time.sleep(0.01)
                    threading.Thread(target=echo).start()
                self.assertEqual(self.send(ref=name)["message_id"], "55" if name == "echo" else "om_sent")
        self.assertEqual(len(self.calls(SEND)), 2)

    def push(self, mid, created=CREATED, sender=ME):
        self.raws[mid] = {"id": mid, "chatId": CHAT, "fromId": sender, "createTimeMs": created}
        self.f._deliver_push({"msg_id": mid, "chat_id": CHAT, "from_id": sender}, None)

    def own(self, mid):
        with self.f._mu:
            return self.f.sent_by_me({"msg_id": mid})

    def test_its_echo_is_told_from_your_other_messages_and_none_is_lost(self):
        self.raws.clear()
        self.state["replies"][SEND] = dict(SENT, sleep=0.5)
        done = []
        t = threading.Thread(target=lambda: done.append(self.send("同样的话")))
        t.start()
        until = time.monotonic() + 10
        while CHAT not in self.f.badge.sending and time.monotonic() < until:
            time.sleep(0.01)
        self.push("70", created="1767168000100")  # yours, typed meanwhile with the same words
        self.push("71")
        self.push("72", sender="1")  # someone else's never waits
        self.assertEqual(self.heard, ["72"])
        t.join()
        self.assertEqual(done, [{"message_id": "71"}])
        self.assertEqual(self.heard, ["72", "70", "71"])  # normalize drops 71 as its own
        self.assertEqual((self.own("70"), self.own("71")), (False, True))

    def test_an_echo_that_comes_late_is_still_its_own(self):
        self.raws.clear()
        self.assertEqual(self.send(), {"message_id": "om_sent"})
        self.push("80", created="1")
        self.push("81")
        self.assertEqual((self.own("80"), self.own("81")), (False, True))

    def test_several_at_once_each_get_their_own_id(self):
        self.raws.clear()
        with patch.object(lark_badge.Badge, "_send", side_effect=lambda *a: SENT_BY[a[4]]):
            SENT_BY = {}
            build = lark_badge.post_content
            texts = ["一", "二", "三"]
            for i, text in enumerate(texts):
                content = json.dumps({"zh_cn": {"title": "", "content": build(text, "", {}, {}, False)}}, ensure_ascii=False)
                SENT_BY[content] = {"message_id": "om_%d" % i, "create_time": str(100 + i)}
                self.raws[str(90 + i)] = {"id": str(90 + i), "chatId": CHAT, "fromId": ME, "createTimeMs": str(100 + i)}
            self.write()
            got = {}
            ts = [threading.Thread(target=lambda i=i, t=t: got.update({i: self.ext.send(
                {"ref": "q%d" % i, "chat": CHAT, "text": t, "badge_app": APP})["message_id"]}))
                  for i, t in enumerate(texts)]
            [t.start() for t in ts]
            [t.join() for t in ts]
        self.assertEqual(got, {0: "90", 1: "91", 2: "92"})

    def test_status_names_each_app_and_what_it_lacks(self):
        self.state["profiles"]["bare"] = {"app": "cli_bare", "user": {"available": False, "tokenStatus": "missing"}}
        self.state["profiles"]["narrow"] = {"app": "cli_narrow", "user": user("im:message")}
        self.write()
        status = self.ext.handle("connector.badge.status", {})
        self.assertEqual(status["code"], "")
        by = {b["app"]: b for b in status["bots"]}
        self.assertEqual(set(by), {APP, "cli_bare", "cli_narrow"})  # none of the usual lark-cli's
        self.assertEqual((by[APP]["name"], by[APP]["code"]), ("示例机器人", ""))
        self.assertEqual((by["cli_narrow"]["code"], by["cli_bare"]["code"]), ("scope", "not_authorized"))
        self.assertIn("im:message.send_as_user", by["cli_narrow"]["missing"])
        # Each command names both directories, and asks for sending as you by name.
        kept = "env LARKSUITE_CLI_CONFIG_DIR={0} LARKSUITE_CLI_DATA_DIR={0} {0}/bin/lark-cli ".format(self.home)
        self.assertEqual(by["cli_bare"]["login"], kept + "auth login --profile bare --scope '%s'" % ALL)
        self.assertEqual(status["setup"], kept + "config init --name badge2")  # not over one that is there
        self.state["version"] = "1.0.95"
        self.write()
        by_hand = {"program": str(self.home / "bin/lark-cli"), "setup": kept + "config init --name badge"}
        self.assertEqual(self.ext.handle("connector.badge.status", {}),
                         {"code": "old_cli", "version": "1.0.95", "oldest": "1.0.102", **by_hand, "bots": []})
        (self.home / "bin/lark-cli").unlink()
        self.assertEqual(self.ext.handle("connector.badge.status", {}),
                         {"code": "no_cli", "oldest": "1.0.102", **by_hand, "bots": []})

    def test_status_says_when_messages_cannot_be_read(self):
        """Every message then goes out without the badge."""
        login = "lark-cli auth login --profile reader --scope '%s'" % " ".join(READ)

        def lacks():
            self.write()
            status = self.ext.handle("connector.badge.status", {})
            self.assertEqual([b["code"] for b in status["bots"]], ["reader" if "reading" in status else ""])
            return status.get("reading")
        self.assertIsNone(lacks())
        self.reader["refreshExpiresAt"] = "2020-01-01T00:00:00+08:00"
        self.assertEqual(lacks(), {"code": "expired", "profile": "reader", "login": login})
        self.reader.update(refreshExpiresAt="2999-01-01T00:00:00+08:00", scope="docs:doc " + " ".join(READ[1:]))
        self.assertEqual(lacks(), {"code": "scope", "profile": "reader", "login": login, "missing": [READ[0]]})
        self.reader["scope"] = " ".join(READ)
        me = self.state["replies"].pop("contact +search-user me")
        self.assertEqual(lacks(), {"code": "unreachable", "profile": "reader", "login": login, "error": "no reply for contact +search-user me"})
        self.state["replies"]["contact +search-user me"] = {"users": [person("other", "oc_x")]}
        self.assertEqual(lacks(), {"code": "other_account", "profile": "reader", "login": login})
        self.state["replies"]["contact +search-user me"] = me
        self.reader["refreshExpiresAt"] = "2020-01-01T00:00:00+08:00"
        # The nearest to working is named, not merely the last.
        self.state["usual"]["profiles"]["other"] = {"app": "cli_other", "user": user("docs:doc")}
        self.assertEqual(lacks()["profile"], "reader")
        self.state["usual"]["profiles"].clear()
        self.assertEqual(lacks(), {"code": "no_bot"})
        (self.usual / "lark-cli").unlink()
        self.assertEqual(lacks(), {"code": "no_cli"})

    def test_neither_lark_cli_gets_the_files_of_the_other(self):
        self.f.native_inbox.message = lambda chat, mid: {
            "id": mid, "chatId": CHAT, "createTimeMs": CREATED, "chatType": U.L.entities.Message.GROUP}
        with patch.dict(os.environ, {"LARKSUITE_CLI_DATA_DIR": "/elsewhere"}):  # the usual one's own choice
            self.send(reply_to="55", reply_mode="quote")
            self.ext.handle("connector.badge.status", {})
        own, usual = self.calls(), self.calls(place="usual")
        self.assertEqual({tuple(c["kept"]) for c in own}, {(str(self.home), str(self.home))})
        self.assertEqual({tuple(c["kept"]) for c in usual}, {(None, "/elsewhere")})
        self.assertEqual({tuple(c["args"][:2]) for c in usual}, {("profile", "list"), ("auth", "status"), ("api", "GET"),
                                                                ("contact", "+search-user"), ("im", "+chat-search"), ("im", "+chat-messages-list")})
        self.assertNotIn("reader", json.dumps([c["args"] for c in own]))

    def test_a_confirmed_action_can_carry_it(self):
        self.write()
        self.f.personal_account = lambda: "feishu:" + ME
        out = self.ext.handle("connector.actions.do", {
            "name": "run_confirmed", "request_id": "c1", "badge_app": APP, "footer": "尾标",
            "args": {"action": "send_message", "account": "feishu:" + ME, "args": {"chat": CHAT, "text": "你好"}}})
        self.assertEqual(out["items"], [{"message_id": "55"}])
        self.assertEqual(self.posted()[2][-1], [{"tag": "md", "text": "> 尾标"}])


if __name__ == "__main__":
    unittest.main()
