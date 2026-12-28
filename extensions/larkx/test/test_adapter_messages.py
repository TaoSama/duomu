"""Feishu chat names, mentions, and incoming pushes."""
import tempfile
import threading
import types
import unittest
from unittest.mock import patch

from test_adapter import FakeClient, U, answer, at_between, at_rich, lark, protobuf_to_dict, richtext
from test_pending_messages import read_pending


class Names(unittest.TestCase):
    """A direct chat is named as in Feishu: the other person, or you （我）; never 还不知道对方是谁."""

    def feishu(self, chatters):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.me, f.self_chat = "u_me", ""
        f.client = FakeClient(answer("1"))
        f.client.api = lambda name, data: {"chatters": chatters}
        f.user_name = lambda uid, chat: {"u_me": "示例甲", "u_b": "乙"}.get(uid, "")
        f.chat_info = lambda chat: {}
        f.folded = lambda chat: None
        return f

    def msg(self, mid, sender, chat="d1"):
        rt = protobuf_to_dict(richtext.build(U.L, "嗨"))
        return {"msg_id": mid, "chat_id": chat, "from_id": sender, "msg_type": 4, "chat_type": 1, "content_data": {"richText": rt}}

    def test_names(self):
        f = self.feishu({"u_me": {"name": "示例甲"}, "u_b": {"localizedName": "乙"}})
        m = f.normalize(self.msg("1", "u_me"))
        self.assertEqual((m["chat"], m["chat_kind"]), ("乙", "dm"), "your own message: the other person from the members")
        self.assertEqual(f.normalize(self.msg("2", "u_b", "d2"))["chat"], "乙", "theirs: the sender")
        m = self.feishu({"u_me": {"name": "示例甲"}}).normalize(self.msg("3", "u_me", "d3"))
        self.assertEqual((m["chat"], m["chat_kind"]), ("示例甲（我）", "self"), "only you in it: your chat with yourself")
        m = self.feishu({}).normalize(self.msg("4", "u_me", "1000000000000123456"))
        self.assertEqual(m["chat"], "私聊 123456", "nothing known: a short id, never 还不知道对方是谁")

    def test_bot_chat_tagged(self):
        """A direct chat with a bot or app (chatter type 2) is tagged bot, one with a person not."""
        m = self.feishu({"u_me": {"name": "示例甲", "type": 1}, "u_b": {"name": "智能纪要助手", "type": 2}}).normalize(self.msg("5", "u_b", "d5"))
        self.assertEqual((m["chat_kind"], m["chat_tags"]), ("dm", ["bot"]))
        m = self.feishu({"u_me": {"name": "示例甲", "type": 1}, "u_b": {"name": "乙", "type": 1}}).normalize(self.msg("6", "u_b", "d6"))
        self.assertEqual(m["chat_tags"], [])


    def test_nested_image_key_and_empty_update(self):
        f = self.feishu({})
        f.client.auth = types.SimpleNamespace(region=types.SimpleNamespace(file_host="https://files.example.test"))
        msg = {"msg_id": "1", "chat_id": "2", "from_id": "3", "msg_type": 5, "chat_type": 1}
        with patch.object(U.media, "download", side_effect=AssertionError("must not pre-download")) as download:
            received = f.normalize({**msg, "content_data": {"image": {"key": "img_nested"}}})
            self.assertNotIn("images", received)
            self.assertEqual(received["media_refs"], [{"message_id": "1", "kind": "image", "key": "img_nested"}])
            update = f.normalize({**msg, "content_data": {}})
            self.assertTrue(update["updated"])
            self.assertNotIn("unsupported", update)
            self.assertNotIn("images", update)
            self.assertNotIn("media_refs", update)
            bad = f.normalize({**msg, "msg_id": "2", "content_data": {"image": {"key": "invalid/key"}}})
            self.assertNotIn("media_refs", bad)
            self.assertEqual(bad["unsupported"], ["图片（没能下载）"])
            self.assertEqual(download.call_count, 0)

    def test_missing_key_keeps_unsupported_message_without_downloading(self):
        f = self.feishu({})
        f.client.auth = types.SimpleNamespace(region=types.SimpleNamespace(file_host="https://files.example.test"))
        msg = {"msg_id": "1", "chat_id": "2", "from_id": "3", "msg_type": 5, "chat_type": 1,
               "content_data": {"imageV2": {"imageKey": "bad/key"}}}
        with patch.object(U.media, "download", side_effect=AssertionError("must not pre-download")):
            out = f.normalize(msg)
            self.assertEqual(out["unsupported"], ["图片（没能下载）"])
            self.assertNotIn("media_refs", out)


class Mentions(unittest.TestCase):
    """@自己唤起 and 群话题各开对话."""

    def feishu(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.me, f.self_chat = "u_me", "c_self"
        f.user_name = lambda uid, chat: ""
        f.chat_info = lambda chat: {"name": "群", "isRemind": True}
        f.folded = lambda chat: False
        return f

    def msg(self, mid, sender, rich, chat_type=2, root="0"):
        return {"msg_id": mid, "chat_id": "c_g", "from_id": sender, "msg_type": 4, "chat_type": chat_type,
                "content_data": {"richText": rich}, "root_id": root}

    def test_self_mention(self):
        f = self.feishu()
        self.assertEqual(richtext.at_users(U.L, at_rich("u_me", "我", " 总结一下")), {"u_me"})
        m = f.normalize(self.msg("1", "u_me", at_rich("u_me", "我", " 总结一下")))
        self.assertEqual((m.get("mention"), m["text"]), (True, "总结一下"), "the @ taken out")
        self.assertTrue(m.get("at_me"), "self @-mention also counts as @me so @me-only rules match")
        m = f.normalize(self.msg("2", "u_a", at_rich("u_me", "我", " 看看")))
        self.assertFalse(m.get("mention"), "someone else @-ing you is no request")
        self.assertTrue(m.get("at_me"), "someone else @-ing you stays at_me")
        self.assertEqual(m["text"], "@我 看看")
        m = f.normalize(self.msg("3", "u_me", at_rich("u_b", "乙", " 你看")))
        self.assertFalse(m.get("mention"), "@-ing someone else")
        self.assertNotIn("at_me", m)
        f.self_mention = False
        off = f.normalize(self.msg("4", "u_me", at_rich("u_me", "我", " x")))
        self.assertFalse(off.get("mention"))
        self.assertNotIn("at_me", off, "switch off: self @-mention is neither a request nor @me")

    def test_at_me(self):
        f = self.feishu()
        self.assertTrue(f.normalize(self.msg("1", "u_a", at_rich("u_me", "我", " 看看")))["at_me"])
        self.assertTrue(f.normalize(self.msg("2", "u_a", at_rich("all", "所有人", " 开会")))["at_me"], "@所有人 too")
        self.assertNotIn("at_me", f.normalize(self.msg("3", "u_a", at_rich("u_b", "乙", " 你看"))))
        self.assertTrue(f.normalize(self.msg("4", "u_me", at_rich("u_me", "我", " x")))["at_me"],
                        "your own @ is a request and counts as @me while the switch is on")
        f.self_mention = False
        self.assertNotIn("at_me", f.normalize(self.msg("5", "u_me", at_rich("u_me", "我", " x"))),
                         "switch off: your own @ is not @me")

    def test_group_addressing_metadata(self):
        f = self.feishu()
        literal = protobuf_to_dict(richtext.build(U.L, "/ai @机器人"))
        people = {"10": {"type": 1, "name": "甲"}, "20": {"type": 2, "name": "机器人"}}
        f.client = types.SimpleNamespace(api=lambda method, params: {"chatters": people})
        for index, (sender, rich, other, human) in enumerate([
            ("u_me", literal, False, None),
            ("u_me", at_rich("u_me", "我", " x"), False, None),
            ("u_me", at_rich("u_bot", "机器人", " x"), True, None),
            ("u_me", at_rich("all", "所有人", " x"), True, None),
            ("10", literal, False, True),
            ("20", literal, False, False),
            ("30", literal, False, None),
            ("u_me", None, None, None),
        ], 10):
            msg = f.normalize(self.msg(str(index), sender, rich))
            self.assertIs(msg.get("other_mention"), other)
            self.assertIs(msg.get("human_sender"), human)

    def test_directed_mention_metadata(self):
        f = self.feishu()
        cases = [
            ("mention-first", at_rich("u_me", "我", " /ai 问题"), "self", "@我"),
            ("trigger-first", at_between("/ai   ", "u_me", "我", " 问题"), "self", "@我"),
            ("other", at_between("/ai", "u_b", "乙", " 问题"), "other", "@乙"),
            ("everyone", at_rich("all", "所有人", " /ai 问题"), "all", "@所有人"),
        ]
        for label, rich, target, token in cases:
            with self.subTest(label):
                m = f.normalize(self.msg(label, "u_a", rich))
                span, = m["mentions"]
                self.assertEqual(span["target"], target)
                self.assertEqual(m["text"][span["start"]:span["end"]], token)

        msg = self.msg("title", "u_a", at_rich("u_me", "我", " /ai 问题"))
        msg["content_data"]["title"] = "周报"
        m = f.normalize(msg)
        span, = m["mentions"]
        self.assertEqual(span["start"], len("**周报**\n"))
        self.assertEqual(m["text"][span["start"]:span["end"]], "@我")

    def test_directed_sender_is_checked_for_bot_coexistence(self):
        f = self.feishu()
        f.other_trigger_enabled = True
        f.client = types.SimpleNamespace(api=lambda method, params: {"chatters": {"10": {"type": 1, "name": "甲"}}})
        m = f.normalize(self.msg("directed", "10", at_rich("u_me", "我", " /ai 问题")))
        self.assertIs(m.get("other_mention"), False)
        self.assertIs(m.get("human_sender"), True)

    def test_quick_reaction_yields_only_to_immediate_other_mention(self):
        import time

        f = self.feishu()
        f.trigger, f.other_trigger_enabled = "/ai", True
        reacted = []
        f.mark_working = lambda message, got: reacted.append(message)
        cases = [
            ("immediate", at_between("/ai   ", "u_b", "乙", " 问题"), False),
            ("touching", at_between("/ai", "u_b", "乙", " 问题"), False),
            ("sentence", at_between("/ai 帮我回 ", "u_b", "乙", ""), True),
            ("everyone", at_between("/ai ", "all", "所有人", " 问题"), True),
        ]
        for mid, rich, expected in cases:
            f._quick(dict(self.msg(mid, "u_me", rich, chat_type=1), create_time=int(time.time())), None)
            self.assertEqual(mid in reacted, expected, mid)
        f.other_trigger_enabled = False
        f._quick(dict(self.msg("legacy", "u_me", at_between("/ai ", "u_b", "乙", " 问题"), chat_type=1),
                        create_time=int(time.time())), None)
        self.assertIn("legacy", reacted)

    def test_quick_reaction_with_leading_media(self):
        import time

        f = self.feishu()
        f.trigger, f.other_trigger_enabled = "/ai", True
        reacted = []
        f.mark_working = lambda message, got: reacted.append(message)
        for mid, text in (
            ("request", "： [图片]\n[视频]：/AI 问题"),
            ("prose", "[图片] 随便说句 /ai"),
            ("no-trigger", "[图片] 哈哈"),
            ("longer-word", "[图片] /aiq 问题"),
            ("colon-only", "：/ai 问题"),
        ):
            rich = protobuf_to_dict(richtext.build_plain(U.L, text))
            f._quick(dict(self.msg(mid, "u_me", rich, chat_type=1), create_time=int(time.time())), None)
        other = at_between("[图片] /ai ", "u_b", "乙", " 问题")
        f._quick(dict(self.msg("other", "u_me", other, chat_type=1), create_time=int(time.time())), None)
        self.assertEqual(reacted, ["request"])

    def test_group_quick_reaction_waits_in_coexistence(self):
        import time

        f = self.feishu()
        f.trigger, f.defer_group = "/ai", True
        reacted = []
        f.mark_working = lambda message, got: reacted.append(message)
        now = int(time.time())
        rich = protobuf_to_dict(richtext.build(U.L, "/ai x"))
        # Owner group /ai without other mentions and owner self-mention react at once.
        f._quick(dict(self.msg("1", "u_me", rich), create_time=now), None)
        f._quick(dict(self.msg("1_self", "u_me", at_rich("u_me", "我", " x")), create_time=now), None)
        # Owner group /ai mentioning another user/bot, @all, or missing richText yields.
        f._quick(dict(self.msg("1_bot", "u_me", at_between("/ai ", "u_bot", "机器人", " x")), create_time=now), None)
        f._quick(dict(self.msg("1_all", "u_me", at_between("/ai ", "all", "所有人", " x")), create_time=now), None)
        f._quick(dict(self.msg("1_norich", "u_me", None), create_time=now, content_data={"text": "/ai x"}), None)
        # Non-owner group /ai never quick-reacts.
        f._quick(dict(self.msg("1_other", "u_a", rich), create_time=now), None)
        # Owner DM still reacts at once.
        f._quick(dict(self.msg("2", "u_me", rich, chat_type=1), create_time=now), None)
        self.assertEqual(reacted, ["1", "1_self", "2"])

    def test_self_mention_marked_at_once(self):
        import threading
        import time

        f = self.feishu()
        f.client, f.trigger = FakeClient(answer("1")), "/ai"
        asked, done = [], threading.Event()
        f.client.api = lambda name, data: (asked.append(data["messageId"]), done.set())
        f._deliver(dict(self.msg("9", "u_me", at_rich("u_me", "我", " 看下")), create_time=int(time.time())), lambda m: None)
        self.assertTrue(done.wait(2))
        self.assertEqual(asked, ["9"])

    def test_topics_from_push_wire(self):
        M = U.L.entities.Message
        for label, chat_type, topic_group, fields, thread, root, tid in (
            ("ordinary group", M.GROUP, False, {"threadId": "100"}, "100", None, None),
            ("ordinary group quote", M.GROUP, False,
             {"rootId": "77", "parentId": "78", "threadId": "100"}, "100", None, None),
            ("real topic follow-up", M.GROUP, False,
             {"rootId": "77", "parentId": "78", "threadId": "79", "position": -3,
              "threadMessageType": M.THREAD_REPLY_MESSAGE}, "77", "77", "79"),
            ("comment outside chat positions without type", M.GROUP, False,
             {"rootId": "77", "parentId": "78", "threadId": "79", "position": -3}, "77", "77", "79"),
            ("topic opened on a quote", M.GROUP, False,
             {"rootId": "77", "parentId": "78", "threadId": "79",
              "threadMessageType": M.THREAD_ROOT_MESSAGE}, "100", "100", "79"),
            ("topic group follow-up without type", M.GROUP, True,
             {"rootId": "77", "parentId": "78", "threadId": "79"}, "77", "77", "79"),
            ("topic group follow-up with zero type and zero thread id", M.GROUP, True,
             {"rootId": "77", "parentId": "78", "threadId": "0",
              "threadMessageType": M.UNKNOWN_THREAD_MESSAGE}, "77", "77", "77"),
            ("private quote", M.P2P, False, {"rootId": "77", "parentId": "78"}, None, None, None),
        ):
            with self.subTest(label=label):
                f = self.feishu()
                f.me = "12"
                f.chat_info = lambda chat: {"chatMode": 3 if topic_group else 1}
                f._remember("78", root if (root and root != "100") else "", "被引用的内容")
                push = U.L.messages.PushMessagesRequest()
                content = U.L.entities.TextContent(text="/ai 你好").SerializeToString()
                push.messages["100"].CopyFrom(M(id="100", chatId="31", chatType=chat_type,
                                                 fromId="12", type=M.TEXT, content=content, **fields))
                payload = push.SerializeToString()
                if label == "ordinary group":
                    payload = U.P.PushMessagesRequest.FromString(payload).SerializeToString()
                decoded, = f._pushes._messages(payload)
                msg = f.normalize(decoded)
                self.assertEqual(msg["text"], "/ai 你好")
                self.assertEqual((msg.get("thread"), msg.get("root_id"), msg.get("thread_id")), (thread, root, tid))
                self.assertEqual(msg.get("quote"), "被引用的内容" if fields.get("parentId") else None)
                if fields.get("position") == -3:
                    f.normalize(decoded)  # A repeat delivery should update the same cached reply.
                    (cached_raw, cached), = f.history.topic_replies["31"].values()
                    self.assertEqual((cached_raw["position"], cached["root_id"]), (-3, "77"))
                if thread:
                    f.client = FakeClient(answer("101"))
                    f.client.thread = topic_group
                    f.post("31", "答复", reply_to=msg["id"])
                    req = U.L.messages.PutMessageRequest.FromString(f.client.sent[-1].payload)
                    self.assertEqual((req.rootId, req.parentId, req.isReplyInThread),
                                     (root or thread, root or thread, not topic_group))

    def test_group_topics_can_share_one_conversation(self):
        f = self.feishu()
        f.group_topics = False
        rich = protobuf_to_dict(richtext.build(U.L, "/ai 你好"))
        self.assertNotIn("thread", f.normalize(self.msg("4", "u_me", rich)))


class Pushes(unittest.TestCase):
    def feishu(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.me = "u_me"
        f.client = types.SimpleNamespace(auth=types.SimpleNamespace(user_id="1001"))
        f.user_name = lambda uid, chat: {"u_a": "甲"}.get(uid, "")
        return f

    @staticmethod
    def feed(status=1):
        req = U.L.docs.PushDocFeedRequest(status=status)
        req.docFeed.id, req.docFeed.title, req.docFeed.url = "1002", "示例周报", "https://docs.example.test/docx/sample"
        req.docFeed.type, req.docFeed.token = 8, "example_docx"
        req.docFeed.unreadMessageIds.append(7000000000000000012)
        dm = req.docMessages["7000000000000000012"]
        dm.id, dm.type, dm.fromId, dm.createTime = "7000000000000000012", 2, "u_a", 1764000000
        dm.richText.CopyFrom(richtext.build(U.L, "这里数字不对 `42`"))
        req.docMessages["7000000000000000011"].CopyFrom(U.L.entities.DocMessage(id="7000000000000000011", type=4, fromId="u_a"))  # solved: not news
        return req.SerializeToString()

    def test_doc_comment(self):
        f = self.feishu()
        out = []

        f._deliver_doc_comments(self.feed(), out.append)
        self.assertEqual(len(out), 1)
        m = out[0]
        self.assertEqual((m["id"], m["chat"], m["chat_kind"], m["sender_name"], m["owner"]),
                         ("doc:7000000000000000012", "示例周报", "doc", "甲", False))
        self.assertTrue(m["chat_id"].startswith("doc:v1:"))
        self.assertTrue(m["doc"]["notice"]["unread"])
        self.assertEqual(m["text"], "这里数字不对 `42`")
        f._deliver_doc_comments(self.feed(status=2), out.append)
        self.feishu()._deliver_doc_comments(self.feed(status=3), out.append)
        self.assertEqual(len(out), 2, "updates can reconcile read state, deleted feeds are ignored")
        with self.assertRaises(lark.NotSent):
            f.client = FakeClient(answer("1"))
            f.post("doc:f1", "收到")

    def test_doc_comment_survives_hub_unavailable(self):
        from main import Extension
        from peer import Error

        f = self.feishu()
        ext = Extension()
        ext.data = tempfile.mkdtemp()
        attempts, offline = [], [True]

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            attempts.append(params["message"]["id"])
            if offline[0]:
                raise Error("hub_unavailable", "offline")

        ext.peer = types.SimpleNamespace(call=call, closed=threading.Event())

        def listen(on_message, on_link, stop):
            f._pushes._push(14004, self.feed(), None, on_message)
            self.assertIn("feishu:1001:doc:7000000000000000012", ext.pending)
            # Replayed feed update while offline does not double-queue.
            f._pushes._push(14004, self.feed(status=2), None, on_message)
            offline[0] = False
            self.assertTrue(ext._flush_pending())

        ext.backend = types.SimpleNamespace(listen=listen)
        ext._listen(threading.Event())
        self.assertEqual(attempts, ["doc:7000000000000000012", "doc:7000000000000000012"], "queued once, replayed on flush")
        self.assertEqual(ext.pending, {})

    def test_messages_queued_to_disk_and_flushed_on_hub_recovery(self):
        from main import Extension
        from peer import Error

        for code in ("hub_unavailable", "timeout"):
            with self.subTest(code=code):
                data = tempfile.mkdtemp()
                ext = Extension()
                ext.data = data
                offline = [True]
                delivered = []

                def call(method, params):
                    self.assertEqual(method, "channel.receive")
                    if offline[0]:
                        raise Error(code, "offline")
                    delivered.append(params["message"])

                ext.peer = types.SimpleNamespace(call=call, closed=threading.Event())
                m1 = {"id": "m1", "chat_id": "c1", "chat_kind": "group", "text": "hello"}
                m2 = {"id": "m2", "chat_id": "c_self", "chat_kind": "self", "owner": True, "text": "/ai 查一下"}
                m1_upd = {"id": "m1", "chat_id": "c1", "chat_kind": "group", "text": "hello updated"}

                self.assertTrue(ext._received(m1))
                self.assertTrue(ext._received(m2))
                self.assertTrue(ext._received(m1_upd))  # same id deduplicated in pending
                disk = read_pending(data)
                self.assertEqual(list(disk.keys()), ["m1", "m2"])
                self.assertEqual(disk["m1"]["message"]["text"], "hello updated")

                # Simulate an extension restart loading the queue from disk.
                ext2 = Extension()
                ext2.data = data
                ext2.peer = types.SimpleNamespace(call=call, closed=threading.Event())
                ext2.pending = ext2._read_pending()
                self.assertEqual(list(ext2.pending.keys()), ["m1", "m2"])

                offline[0] = False
                self.assertTrue(ext2._flush_pending())
                self.assertEqual([m["id"] for m in delivered], ["m1", "m2"])
                self.assertEqual(delivered[0]["text"], "hello updated")
                self.assertEqual(delivered[1]["text"], "/ai 查一下")
                self.assertEqual(read_pending(data), {})

    def test_pending_repush_preserves_initial_delivery(self):
        """A re-push marked updated=True while the initial message is queued must not turn it into an update-only drop."""
        from main import Extension
        from peer import Error

        data = tempfile.mkdtemp()
        ext = Extension()
        ext.data = data
        offline = [True]
        delivered = []

        def call(method, params):
            if offline[0]:
                raise Error("hub_unavailable", "offline")
            delivered.append(params["message"])

        ext.peer = types.SimpleNamespace(call=call, closed=threading.Event())
        m1 = {"id": "m1", "chat_id": "c1", "chat_kind": "group", "text": "first"}
        m1_repush = {"id": "m1", "chat_id": "c1", "chat_kind": "group", "text": "first edited", "updated": True}
        m2_upd = {"id": "m2", "chat_id": "c1", "chat_kind": "group", "text": "card updated", "updated": True}

        self.assertTrue(ext._received(m1))
        self.assertTrue(ext._received(m1_repush))
        self.assertTrue(ext._received(m2_upd))

        offline[0] = False
        self.assertTrue(ext._flush_pending())
        self.assertEqual([m["id"] for m in delivered], ["m1", "m2"])
        self.assertEqual(delivered[0]["text"], "first edited")
        self.assertFalse(delivered[0].get("updated"), "initial queued message stays non-updated after re-push")
        self.assertTrue(delivered[1].get("updated"), "a message that first arrived as an update stays updated")

    def test_doc_comment_replay_while_handoff_is_pending(self):
        f = self.feishu()
        started, release = threading.Event(), threading.Event()
        attempts = []

        def blocked(m):
            attempts.append(m["id"])
            started.set()
            release.wait(2)

        thread = threading.Thread(target=f._deliver_doc_comments, args=(self.feed(), blocked))
        thread.start()
        try:
            self.assertTrue(started.wait(2))
            f._deliver_doc_comments(self.feed(status=2), lambda m: attempts.append(m["id"]))
        finally:
            release.set()
            thread.join()
        self.assertEqual(attempts, ["doc:7000000000000000012"])

    def test_frames(self):
        import gzip

        stream = self.feishu()._pushes
        pkt = U.P.Packet(sid="s1", cmd=14004, payload=self.feed()).SerializeToString()
        for frame in (U.P.Frame(payload=pkt), U.P.Frame(payloadEncoding="gzip", payload=gzip.compress(pkt))):
            p = stream._packet(frame.SerializeToString())
            self.assertEqual((p.sid, p.cmd), ("s1", 14004))
        self.assertIsNone(stream._packet(U.P.Frame(payloadEncoding="json", payload=b"{}").SerializeToString()))

    def test_sid_pull(self):
        f = self.feishu()

        class Pull:
            asked = None
            auth = types.SimpleNamespace(user_id="1001")

            def api(self, name, data):
                Pull.asked = (name, data)
                return {"packets": {"s1": {"cmd": 14004, "payload": Pushes.feed()}}}

        f.client = Pull()
        got = []
        f._pushes._push(6000, b"", U.L.improto.Packet(sid="s1", compactedSids=[7, 8]), got.append)
        self.assertEqual(Pull.asked, ("improto.PullPacketsBySidsRequest", {"sids": ["s1", "7", "8"]}))
        self.assertEqual([m["id"] for m in got], ["doc:7000000000000000012"])

    def test_sid_pull_sync_retries_transient_404(self):
        import lark_ws
        import requests

        f = self.feishu()
        calls = []

        def api(name, data):
            calls.append((name, data))
            if len(calls) == 1:
                err = requests.HTTPError("404 Client Error: Not Found")
                err.response = types.SimpleNamespace(status_code=404)
                raise err
            return {"packets": {"s1": {"cmd": 14004, "payload": Pushes.feed()}}}

        f.client = types.SimpleNamespace(auth=types.SimpleNamespace(user_id="1001"), api=api)
        got = []
        with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.0, 0.0)):
            f._pushes._push(6000, b"", U.L.improto.Packet(sid="s1", compactedSids=[7]), got.append)
        self.assertEqual(len(calls), 2)
        self.assertEqual([m["id"] for m in got], ["doc:7000000000000000012"])


class NamesCache(unittest.TestCase):
    """_Names.get() uses short backoff and preserves stale values on transient errors."""

    @staticmethod
    def _http_error(code):
        import requests

        err = requests.HTTPError(f"{code} gateway error")
        err.response = types.SimpleNamespace(status_code=code)
        return err

    def test_transient_error_uses_short_backoff_instead_of_long_cache(self):
        self.assertGreaterEqual(lark.NAME_ERROR_TTL, 15)
        self.assertLessEqual(lark.NAME_ERROR_TTL, 30)

        for key, code, recovered in (
            ("chatters:c1", 404, {"u_b": ("乙", "", False, {})}),
            ("chatinfo:c1", 404, {"name": "项目群", "isRemind": True}),
            ("feedcard:c1", 502, "open"),
            ("user:u_b", 502, "乙"),
        ):
            with self.subTest(key=key):
                names = lark._Names()
                now = [1000.0]
                calls = [0]

                def look(fail=True):
                    calls[0] += 1
                    if fail:
                        raise self._http_error(code)
                    return recovered

                with patch.object(lark.time, "time", side_effect=lambda: now[0]):
                    self.assertEqual(names.get(key, lambda: look(True)), "")
                    self.assertEqual(calls[0], 1)

                    # Inside short backoff window: no gateway retry storm.
                    now[0] += lark.NAME_ERROR_TTL - 1
                    self.assertEqual(names.get(key, lambda: look(False)), "")
                    self.assertEqual(calls[0], 1)
                    self.assertEqual(names.peek(key), "")

                    # Right after short backoff expires (well before 120s / 3600s): recovers.
                    now[0] += 2
                    self.assertIsNone(names.peek(key))
                    self.assertEqual(names.get(key, lambda: look(False)), recovered)
                    self.assertEqual(calls[0], 2)

                    # Recovered value stays cached for its normal TTL.
                    now[0] += lark.NAME_ERROR_TTL + 10
                    self.assertEqual(names.get(key, lambda: look(True)), recovered)
                    self.assertEqual(calls[0], 2)

    def test_transient_error_preserves_expired_stale_value(self):
        for key, normal_ttl, old_val, new_val, code in (
            ("chatters:c1", lark.NAME_TTL, {"u_b": ("旧名", "", False, {})}, {"u_b": ("新名", "", False, {})}, 502),
            ("chatinfo:c1", lark.CHAT_STATE_TTL, {"name": "旧群名", "chatMode": 3}, {"name": "新群名", "chatMode": 3}, 404),
            ("user:u_b", lark.NAME_TTL, "旧昵称", "新昵称", 404),
        ):
            with self.subTest(key=key):
                names = lark._Names()
                now = [1000.0]
                calls = [0]

                def fail_look():
                    calls[0] += 1
                    raise self._http_error(code)

                def ok_look():
                    calls[0] += 1
                    return new_val

                with patch.object(lark.time, "time", side_effect=lambda: now[0]):
                    names.put(key, old_val)
                    # Expire normal TTL, then hit a transient gateway error.
                    now[0] += normal_ttl + 1
                    self.assertEqual(names.get(key, fail_look), old_val)
                    self.assertEqual(calls[0], 1)

                    # Preserved value stays warm during short backoff.
                    now[0] += lark.NAME_ERROR_TTL - 1
                    self.assertEqual(names.get(key, ok_look), old_val)
                    self.assertEqual(calls[0], 1)

                    # Once short backoff expires, lookup retries and refreshes.
                    now[0] += 2
                    self.assertEqual(names.get(key, ok_look), new_val)
                    self.assertEqual(calls[0], 2)

    def test_concurrent_put_not_clobbered_by_failing_lookup(self):
        names = lark._Names()
        now = [1000.0]
        fresh = {"name": "并发刷新群名"}

        def failing_after_concurrent_put():
            names.put("chatinfo:c1", fresh)
            raise self._http_error(404)

        with patch.object(lark.time, "time", side_effect=lambda: now[0]):
            self.assertEqual(names.get("chatinfo:c1", failing_after_concurrent_put), fresh)
            # Must retain full CHAT_STATE_TTL rather than being downgraded to NAME_ERROR_TTL.
            now[0] += lark.NAME_ERROR_TTL + 10
            self.assertEqual(names.peek("chatinfo:c1"), fresh)

    def test_user_name_real_lark_client_502_triggers_short_backoff_and_keeps_stale(self):
        def user_info_packet(name):
            info = U.P.UserInfo()
            info.userInfoDetail.detail.nickname = name.encode("utf-8")
            return U.P.Packet(cmd=5023, status=0, payload=info.SerializeToString()).SerializeToString()

        f = lark.Feishu(U, "feishu", lambda d: None)
        c = object.__new__(U.client.LarkClient)
        c.auth = types.SimpleNamespace(region=types.SimpleNamespace(locale="zh_CN"))
        f.client = c
        now = [1000.0]
        calls = [0]
        outcome = ["502"]

        def gateway_post(pkt):
            calls[0] += 1
            if outcome[0] == "502":
                raise self._http_error(502)
            if outcome[0] == "status502":
                return U.P.Packet(cmd=5023, status=502, payload=b"").SerializeToString()
            return user_info_packet(outcome[0])

        c._gateway_post = gateway_post

        with patch.object(lark.time, "time", side_effect=lambda: now[0]):
            # Cold 502 must use 20s short backoff rather than 3600s negative cache.
            self.assertEqual(f.user_name("12345", "67890"), "")
            self.assertEqual(calls[0], 1)

            now[0] += lark.NAME_ERROR_TTL - 1
            outcome[0] = "真实昵称"
            self.assertEqual(f.user_name("12345", "67890"), "")
            self.assertEqual(calls[0], 1)

            now[0] += 2
            self.assertEqual(f.user_name("12345", "67890"), "真实昵称")
            self.assertEqual(calls[0], 2)

            # After normal 3600s TTL expires, 502 preserves non-empty stale value and retries after 20s.
            now[0] += lark.NAME_TTL + 1
            outcome[0] = "502"
            self.assertEqual(f.user_name("12345", "67890"), "真实昵称")
            self.assertEqual(calls[0], 3)

            now[0] += lark.NAME_ERROR_TTL + 1
            outcome[0] = "status502"
            self.assertEqual(f.user_name("12345", "67890"), "真实昵称")
            self.assertEqual(calls[0], 4)

            now[0] += lark.NAME_ERROR_TTL + 1
            outcome[0] = "更新昵称"
            self.assertEqual(f.user_name("12345", "67890"), "更新昵称")
            self.assertEqual(calls[0], 5)

    def test_real_lark_client_nonzero_status_with_nonempty_payload_preserves_stale_and_backs_off(self):
        from google.protobuf import json_format

        def ok_chatters(name):
            _, _, resp_cls = U.gateway.resolve_cmd("chats.PullChatChattersRequest")
            msg = json_format.ParseDict({"chatters": {"200": {"name": name, "type": 1}}}, resp_cls())
            return U.P.Packet(cmd=69, status=0, payload=msg.SerializeToString()).SerializeToString()

        def ok_chat_info(name):
            _, _, resp_cls = U.gateway.resolve_cmd("chats.PullChatsByIdsRequest")
            msg = json_format.ParseDict({"chats": {"100": {"id": "100", "name": name, "isRemind": True}}}, resp_cls())
            return U.P.Packet(cmd=63, status=0, payload=msg.SerializeToString()).SerializeToString()

        def ok_feedcard(parent_id):
            _, _, resp_cls = U.gateway.resolve_cmd("feed.PullFeedCardsByIdsRequest")
            msg = json_format.ParseDict({"cards": {"100": {"id": "100", "parentCardId": parent_id}}}, resp_cls())
            return U.P.Packet(cmd=12000, status=0, payload=msg.SerializeToString()).SerializeToString()

        def ok_user_name(name):
            info = U.P.UserInfo()
            info.userInfoDetail.detail.nickname = name.encode("utf-8")
            return U.P.Packet(cmd=5023, status=0, payload=info.SerializeToString()).SerializeToString()

        err_502_nonempty = U.P.Packet(cmd=0, status=502, payload=b"\x08\x01").SerializeToString()

        cases = [
            ("chatters", lark.NAME_TTL, lambda f: f.chatters("100"),
             ok_chatters("旧成员"), ok_chatters("新成员"),
             lambda v: (v.get("200") or ("",))[0], "旧成员", "新成员"),
            ("chat_info", lark.CHAT_STATE_TTL, lambda f: f.chat_info("100"),
             ok_chat_info("旧群名"), ok_chat_info("新群名"),
             lambda v: v.get("name"), "旧群名", "新群名"),
            ("folded", lark.CHAT_STATE_TTL, lambda f: f.folded("100"),
             ok_feedcard(9), ok_feedcard(0),
             lambda v: v, True, False),
            ("user_name", lark.NAME_TTL, lambda f: f.user_name("200", "100"),
             ok_user_name("旧昵称"), ok_user_name("新昵称"),
             lambda v: v, "旧昵称", "新昵称"),
        ]

        for label, normal_ttl, call_fn, first_raw, second_raw, extract, want_old, want_new in cases:
            with self.subTest(label=label):
                f = lark.Feishu(U, "feishu", lambda d: None)
                c = object.__new__(U.client.LarkClient)
                c.auth = types.SimpleNamespace(region=types.SimpleNamespace(locale="zh_CN"))
                f.client = c
                now = [1000.0]
                seq = [first_raw, err_502_nonempty, second_raw]
                calls = [0]

                def gateway_post(pkt, seq=seq, calls=calls):
                    idx = min(calls[0], len(seq) - 1)
                    calls[0] += 1
                    return seq[idx]

                c._gateway_post = gateway_post

                with patch.object(lark.time, "time", side_effect=lambda: now[0]):
                    self.assertEqual(extract(call_fn(f)), want_old)
                    self.assertEqual(calls[0], 1)

                    # Expire normal TTL, then hit real LarkClient Packet(status=502, payload=<non-empty>).
                    now[0] += normal_ttl + 1
                    self.assertEqual(extract(call_fn(f)), want_old, "stale value must survive 502 with non-empty payload")
                    self.assertEqual(calls[0], 2)

                    # Stay in 20s short backoff window without hammering gateway.
                    now[0] += lark.NAME_ERROR_TTL - 1
                    self.assertEqual(extract(call_fn(f)), want_old)
                    self.assertEqual(calls[0], 2)

                    # After 20s short backoff expires, retries gateway and refreshes.
                    now[0] += 2
                    self.assertEqual(extract(call_fn(f)), want_new)
                    self.assertEqual(calls[0], 3)
