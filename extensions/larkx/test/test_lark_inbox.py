"""Verify native inbox operations with the pinned Web Gateway message types."""

import os
import sys
import tempfile
import threading
import unittest
from concurrent.futures import Future, ThreadPoolExecutor
from types import SimpleNamespace
from unittest.mock import patch

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))
UPSTREAM = os.environ.get("LARKX_UPSTREAM", "")
if not UPSTREAM:
    raise unittest.SkipTest("LARKX_UPSTREAM not set")

import lark  # noqa: E402
import lark_inbox  # noqa: E402
import main  # noqa: E402
import peer  # noqa: E402


class NativeInbox(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.U = lark.load_upstream(UPSTREAM, work.name, "feishu")
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.adapter.client = self
        self.adapter.me = "12"
        self.auth = SimpleNamespace(user_id="12")
        self.adapter.user_name = lambda uid, chat: {"12": "我", "19": "小张"}.get(uid, "")
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.emojis = lambda: {"THUMBSUP": ("赞", "https://example.com/like")}
        self.inbox = self.adapter.native_inbox
        self.calls = []
        self.posts = []
        self.status = 0
        self.forward_receipt = None

    def api(self, method, params):
        self.calls.append((method, params))
        if method == "chats.PullChatsByIdsRequest":
            return {"chats": {chat: {"chatMode": 3 if chat == "32" else 1} for chat in params["chatIds"]}}
        if method == "messages.PullMessagesByIdsRequest":
            mid = params["messageIds"][0]
            M = self.U.L.entities.Message
            chat, chat_type, metadata = {
                "90": ("31", M.GROUP, {"rootId": "91", "threadId": "92", "threadMessageType": M.THREAD_REPLY_MESSAGE}),
                "96": ("31", M.GROUP, {}),
                "97": ("31", M.GROUP, {"rootId": "91", "parentId": "90", "threadId": "97"}),
                "98": ("33", M.P2P, {"rootId": "91", "parentId": "90"}),
                "99": ("32", M.GROUP, {"rootId": "93", "parentId": "93", "threadId": "94"}),
            }.get(mid, ("32", M.GROUP, {}))
            return {"messages": {mid: {"id": mid, "chatId": chat, "chatType": chat_type, "type": 4, **metadata}}}
        if method == "thread.PullThreadsByIDsRequest":
            self.assertGreater(params["lastMessageCount"], 0, "Feishu rejects zero for this request")
            tid = params["threadIds"][0]
            return {"threads": {tid: {"id": tid, "rootMessageId": "90", "channelId": "31",
                                      "replyCount": 2, "lastMessagePosition": 2, "readPosition": 0,
                                      "readPositionBadgeCount": 1, "lastMessagePositionBadgeCount": 2}},
                    "rootMessages": {"90": self.raw_message("90", chat="31")},
                    "settings": {tid: {"threadId": tid, "isFollowV2": True}}}
        if method == "thread.PullThreadMessagesByPositionsRequest":
            self.assertNotIn("onlyVisibleMessages", params, "the filter drops actual Feishu replies")
            return {"messages": {
                "1": {**self.raw_message("93", chat="31", thread="92", root="90"), "threadBadgeCount": 2, "isBadged": True},
                "2": self.raw_message("94", chat="32", thread="92", root="90"),
            }}
        if method == "reactions.PullUserMRUReactionsRequest":
            return {"userMruReactions": ["THUMBSUP"]}
        if method == "chats.PullChatChattersByIDsRequest":
            return {"chatters": {str(uid): {"localizedName": "成员 " + str(uid), "avatar": {
                "thumbnail": {"urls": ["https://example.com/avatar/" + str(uid)]},
            }} for uid in params["chatterIds"]}}
        if method == "reactions.PullReactionsRequest":
            return {"messageReactions": [
                {"messageId": "90", "reactions": [
                    {"type": "THUMBSUP", "count": 2, "userIds": ["12"], "chatterIds": ["12", "19"]},
                    {"type": "HEART", "count": 5, "chatterIds": ["19"]},
                    {"type": "SMILE", "count": 2, "chatterIds": ["19", "20"]},
                ]},
                {"messageId": "92", "reactions": [{"type": "HEART", "count": 6}]},
            ], "selfReactionStatus": [
                {"userId": "12", "messageId": "90", "reactionType": "THUMBSUP", "isCancelled": True},
                {"userId": "12", "messageId": "90", "reactionType": "HEART"},
            ]}
        raise AssertionError(method)

    def recall_gateway(self, *, sender="12", chat="31", write_status=0, delete=True, failure=None, fields=None):
        deleted = False

        def post(packet):
            nonlocal deleted
            method = {8: "messages.PullMessagesByIdsRequest", 9: "messages.DeleteMessageRequest"}[packet.cmd]
            _, request, response = self.U.gateway.resolve_cmd(method)
            request = request.FromString(packet.payload)
            self.posts.append(request)
            self.assertEqual(request.id if packet.cmd == 9 else list(request.messageIds), "90" if packet.cmd == 9 else ["90"])
            if packet.cmd == 9:
                if failure:
                    failure()
                if not write_status:
                    deleted = delete
                return self.U.P.Packet(cmd=9, status=write_status).SerializeToString()
            raw = {**self.raw_message("90", chat), "fromId": sender, "createTime": 1700000000, **(fields or {})}
            raw["status"] = self.U.L.entities.Message.DELETED if deleted else self.U.L.entities.Message.NORMAL
            payload = self.U.gateway.request_from_dict(response, {"messages": {"90": raw}}).SerializeToString()
            return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()

        return patch.object(self, "_gateway_post", side_effect=post)

    def test_recall_checks_sender_chat_and_real_id_before_writing(self):
        for fields, chat, mid in (({"sender": "19"}, "31", "90"), ({"chat": "32"}, "31", "90"),
                                  ({}, "31", "out:pending")):
            with self.subTest(fields=fields, mid=mid), self.recall_gateway(**fields):
                self.posts.clear()
                with self.assertRaisesRegex(ValueError, "只能撤回本人|找不到当前会话|尚未从飞书回读"):
                    self.inbox.recall(chat, mid)
                self.assertLessEqual(len(self.posts), 1)

    def test_recall_rejects_ineligible_message_returned_by_feishu(self):
        entities = self.U.L.entities
        message = entities.Message
        disabled = message.DisabledAction
        announcement = entities.PostContent(isGroupAnnouncement=True).SerializeToString()
        for fields in (
            dict(type=message.POST, content=announcement),
            dict(type=message.POST, content=b"\xff"),
            dict(type=message.POST, content=b""),
            dict(isRemoved=True),
            dict(isNoTraceRemoved=True),
            dict(disabledAction={"actions": {disabled.ALL_ACTION: {"displayMode": disabled.DISABLE}}}),
            dict(disabledAction={"actions": {disabled.RECALL: {"displayMode": disabled.INVISIBLE}}}),
        ):
            with self.subTest(fields=fields), self.recall_gateway(fields=fields):
                self.posts.clear()
                self.inbox.recall_requested.clear()
                with self.assertRaisesRegex(ValueError, "这条飞书消息暂不可撤回"):
                    self.action("recall")
                self.assertEqual([p.DESCRIPTOR.name for p in self.posts], ["PullMessagesByIdsRequest"])

    def test_only_confirmed_recall_updates_the_cached_topic_reply(self):
        history = self.adapter.history
        for mid in ("90", "91"):
            history.saw_topic_reply("31", None, {"id": mid, "text": "话题回复 " + mid, "at": "2026-11-29T12:00:00Z"})
        with patch.object(history, "_pull_raw", return_value=([], {})):
            with self.recall_gateway(delete=False), patch.object(lark_inbox, "RECALL_READBACK_WAITS", (0,)):
                with self.assertRaisesRegex(peer.Error, "撤回结果不确定"):
                    self.action("recall")
            self.assertEqual(history.recent("31")[0]["text"], "话题回复 90")
            self.inbox.recall_requested.clear()
            with self.recall_gateway():
                self.action("recall")
            recalled, other = history.recent("31")
        self.assertEqual((recalled["id"], recalled["text"]), ("90", "撤回了一条消息"))
        self.assertEqual(recalled["view"]["kind"], "recalled")
        self.assertEqual((other["id"], other["text"]), ("91", "话题回复 91"))

    def test_recall_requires_readback_and_does_not_repeat_the_write(self):
        for delete in (True, False):
            with self.subTest(delete=delete), self.recall_gateway(delete=delete), \
                    patch.object(lark_inbox, "RECALL_READBACK_WAITS", (0,)):
                self.posts.clear()
                for _ in range(2):
                    if delete:
                        self.assertEqual(self.action("recall"), {})
                    else:
                        with self.assertRaisesRegex(peer.Error, "撤回结果不确定") as result:
                            self.action("recall")
                        self.assertEqual(result.exception.code, "uncertain")
                self.assertEqual([p.DESCRIPTOR.name for p in self.posts].count("DeleteMessageRequest"), 1)
                self.assertEqual(len(self.posts), 4)
                self.inbox.recall_requested.clear()

    def test_recall_gateway_reports_refusal_and_transport_timeout(self):
        import requests

        with self.recall_gateway(write_status=403):
            with self.assertRaisesRegex(ValueError, "状态 403"):
                self.action("recall")

        def timeout():
            raise requests.exceptions.ReadTimeout()

        with self.recall_gateway(failure=timeout), patch.object(lark_inbox, "RECALL_READBACK_WAITS", (0,)):
            with self.assertRaisesRegex(peer.Error, "撤回结果不确定"):
                self.action("recall")

    def test_concurrent_recall_only_writes_once(self):
        entered, release = threading.Event(), threading.Event()

        def hold():
            entered.set()
            self.assertTrue(release.wait(2))

        with self.recall_gateway(failure=hold), ThreadPoolExecutor(max_workers=1) as pool:
            first = pool.submit(self.action, "recall")
            try:
                self.assertTrue(entered.wait(2))
                with self.assertRaisesRegex(peer.Error, "正在撤回"):
                    self.action("recall")
            finally:
                release.set()
            self.assertEqual(first.result(timeout=2), {})
            self.assertEqual([p.DESCRIPTOR.name for p in self.posts].count("DeleteMessageRequest"), 1)

    def test_reaction_lookup_also_caches_avatars(self):
        del self.adapter.user_pictures
        names = self.inbox._reaction_names("31", {"12", "19"})
        self.assertEqual(names, {"12": "你", "19": "成员 19"})
        pictures = self.adapter.user_pictures("31", {"19"})
        self.assertEqual(pictures, {"19": "https://example.com/avatar/19"})
        self.assertEqual(self.calls, [("chats.PullChatChattersByIDsRequest", {
            "chatId": "31", "chatterIds": [19], "needChatters": True,
        })])

    def test_history_error_cancels_queued_inbox_reads(self):
        emojis, mru = Future(), Future()
        with patch.object(lark_inbox.READ_POOL, "submit", side_effect=[emojis, mru]), \
             patch.object(self.adapter.history, "page", side_effect=RuntimeError("history failed")):
            with self.assertRaisesRegex(RuntimeError, "history failed"):
                self.inbox.recent("31")
        self.assertTrue(emojis.cancelled())
        self.assertTrue(mru.cancelled())

    def _gateway_post(self, pkt):
        calls = {
            5: ("messages.PutMessageRequest", dict(message=dict(id="95"))),
            25: ("reactions.PutReactionRequest", dict(count=2)),
            26: ("reactions.DeleteReactionRequest", dict(count=1)),
            51: ("messages.PutTransmitMessageRequest", dict(messages={"32": dict(id="95", chatId="32")})),
            91: ("thread.PatchThreadSettingRequest", {}),
            8125: ("thread.PutThreadShareRequest", dict(messages={"33": dict(id="95", chatId="33")})),
        }
        method, body = calls[pkt.cmd]
        if pkt.cmd in (51, 8125) and self.forward_receipt is not None:
            body = self.forward_receipt
        _, req_type, resp_type = self.U.gateway.resolve_cmd(method)
        self.posts.append(req_type.FromString(pkt.payload))
        resp = self.U.gateway.request_from_dict(resp_type, body)
        return self.U.P.Packet(cmd=pkt.cmd, status=self.status, payload=resp.SerializeToString()).SerializeToString()

    @staticmethod
    def is_thread_chat(chat):
        return chat == "32"

    def raw_message(self, mid, chat, **metadata):
        raw = {"id": mid, "chatId": chat, "type": 4,
               "content": self.U.L.entities.TextContent(text="测试话题").SerializeToString()}
        if "root" in metadata:
            raw["rootId"] = metadata["root"]
        if "thread" in metadata:
            raw["threadId"] = metadata["thread"]
        return raw

    def test_history_mentions_are_bound_to_the_signed_in_identity(self):
        e = self.U.L.entities
        raws = []
        for mid, sender, target in (("90", "19", "12"), ("91", "19", "all"),
                                    ("92", "19", "99"), ("93", "12", "12"), ("94", "19", None)):
            raw = self.raw_message(mid, "31")
            raw["fromId"] = sender
            body = e.TextContent(text="@我 只是显示文字")
            if target:
                at = body.richText.elements.dictionary["at"]
                at.tag = e.RichTextElement.AT
                at.property = e.RichTextElement.AtProperty(userId=target, content="@同名").SerializeToString()
                body.richText.elementIds.append("at")
            raw["content"] = body.SerializeToString()
            raws.append(raw)
        found = self.adapter.history.render_rows("31", raws)
        self.assertEqual({m["id"] for m in found if m.get("at_me")}, {"90", "91"})

    def action(self, action, **params):
        return self.inbox.action({"chat_id": "31", "action": action, "message_id": "90", **params})

    def test_batch_reactions_and_self_status(self):
        messages = [{"id": "90"}, {"id": "91", "view": {"kind": "recalled"}}]
        self.inbox.enrich_reactions("31", messages)
        self.assertEqual(messages[0]["reactions"], [
            {"key": "THUMBSUP", "count": 2, "mine": False},
            {"key": "HEART", "count": 5, "mine": True},
            {"key": "SMILE", "count": 2, "mine": False, "names": ["成员 19", "成员 20"]},
        ])
        self.assertNotIn("reactions", messages[1])
        self.assertEqual(self.calls[0][1]["messageIds"], ["90"])
        self.assertEqual(self.calls[1][0], "chats.PullChatChattersByIDsRequest")
        self.assertEqual(self.calls[1][1]["chatterIds"], [19, 20])

    def test_inbox_reads_expire_and_writes_invalidate(self):
        def calls(method):
            return sum(name == method for name, _ in self.calls)

        reactions = "reactions.PullReactionsRequest"
        comments = "thread.PullThreadMessagesByPositionsRequest"
        with patch.object(lark_inbox.time, "monotonic", return_value=100) as clock:
            for _ in range(2):
                self.inbox.enrich_reactions("31", [{"id": "90"}])
                self.action("topic", thread_id="92")
            self.assertEqual((calls(reactions), calls(comments)), (2, 1))
            self.action("reaction", key="THUMBSUP", active=True)
            self.inbox.enrich_reactions("31", [{"id": "90"}])
            self.action("topic", thread_id="92")
            self.assertEqual((calls(reactions), calls(comments)), (4, 2))
            clock.return_value += lark_inbox.INBOX_READ_TTL
            self.inbox.enrich_reactions("31", [{"id": "90"}])
            self.action("topic", thread_id="92")
            self.assertEqual((calls(reactions), calls(comments)), (6, 3))

    def test_reaction_success_and_refused_gateway_packet(self):
        self.action("reaction", key="THUMBSUP", active=True)
        self.action("reaction", key="THUMBSUP", active=False)
        self.assertEqual([r.DESCRIPTOR.name for r in self.posts], ["PutReactionRequest", "DeleteReactionRequest"])
        self.assertTrue(all(r.messageId == "90" and r.reactionType == "THUMBSUP" for r in self.posts))
        self.status = 403
        with self.assertRaisesRegex(ValueError, "403"):
            self.action("reaction", key="THUMBSUP", active=False)

    def test_native_forward_and_follow(self):
        self.action("forward", target="32")
        self.action("forward", thread_id="92", target="33")
        self.action("subscribe", thread_id="92", active=True)
        self.action("subscribe", thread_id="92", active=False)
        send, share, follow, unfollow = self.posts
        self.assertEqual((send.messageId, list(send.chatIds), send.immutableMessage.chatId), ("90", ["32"], 31))
        self.assertIn(send.cids["32"], self.adapter.own_cids)
        self.assertEqual((share.channelId, share.threadId, share.targets[0].toChat.chatId), ("31", "92", "33"))
        self.assertEqual(list(follow.updateFields), [follow.UPDATE_FIELD_IS_FOLLOW])
        self.assertEqual(follow.setting.threadId, "92")
        self.assertTrue(follow.setting.isFollowV2)
        self.assertFalse(unfollow.setting.isFollowV2)
        self.assertTrue(unfollow.setting.HasField("isFollowV2"))

    def test_forward_uncertainty_reaches_extension_caller(self):
        from requests import Response
        from requests.exceptions import HTTPError, ReadTimeout

        extension = main.Extension()
        extension.backend, extension.account = self.adapter, "用户"
        params = {"chat_id": "31", "action": "forward", "message_id": "90", "target": "32"}
        method = "connector.inbox.lark_action"
        timeout = Response()
        timeout.status_code = 408
        for error in (None, ReadTimeout(), HTTPError(response=timeout)):
            with self.subTest(error=error), patch.object(self, "_gateway_post", return_value=b"", side_effect=error):
                with self.assertRaises(peer.Error) as result:
                    extension.handle(method, params)
                self.assertEqual(result.exception.code, "uncertain")
                self.assertEqual(str(result.exception), "没有收到转发回执，消息可能已经转发，请到飞书确认")

        self.status = 403
        with self.assertRaises(peer.Error) as result:
            extension.handle(method, params)
        self.assertNotEqual(result.exception.code, "uncertain")
        self.assertIn("403", str(result.exception))

    def test_forward_receipt_in_topic_group(self):
        info = {"chatId": "32", "message": {"id": "95", "chatId": "32"}}
        self.forward_receipt = {"threadMessages": {"32": info}}
        self.assertEqual(self.action("forward", target="32"), {})
        info["failed"] = True
        with self.assertRaisesRegex(ValueError, "拒绝"):
            self.action("forward", target="32")

        self.forward_receipt = {}
        with self.assertRaises(peer.Error) as result:
            self.action("forward", target="32")
        self.assertEqual(result.exception.code, "uncertain")

    def test_thread_share_receipt_requires_target_and_both_ids(self):
        thread = {"channelId": "33", "id": "95", "rootMessageId": "96"}
        self.forward_receipt = {"threads": {"33": thread}}
        self.assertEqual(self.action("forward", thread_id="92", target="33"), {})
        for field, value in {"channelId": "31", "id": "0", "rootMessageId": "0"}.items():
            with self.subTest(field=field):
                self.forward_receipt["threads"]["33"] = {**thread, field: value}
                with self.assertRaises(peer.Error) as result:
                    self.action("forward", thread_id="92", target="33")
                self.assertEqual(result.exception.code, "uncertain")

    def test_ordinary_group_topic_share_to_topic_group_is_blocked(self):
        with self.assertRaisesRegex(ValueError, "普通群的话题暂时无法转发到话题群"):
            self.action("forward", thread_id="92", target="32")
        self.assertEqual(self.posts, [])

    def test_offline_inbox_returns_sign_in_error(self):
        extension = main.Extension()
        extension.backend, extension.account = self.adapter, "用户"
        self.adapter.client = None
        calls = [
            lambda: extension.handle("connector.inbox.recent", {"chat_id": "31"}),
            lambda: extension.handle("connector.inbox.lark_action", {"chat_id": "31", "action": "topic"}),
            lambda: self.inbox.reaction("90", "THUMBSUP", True),
        ]
        for call in calls:
            with self.assertRaises(peer.Error) as result:
                call()
            self.assertEqual(result.exception.code, "not_signed_in")
            self.assertIn("飞书尚未登录", str(result.exception))

    def test_emoji_key_accepts_tenant_keys_without_whitespace(self):
        self.action("reaction", key="tenant.custom-😀", active=True)
        self.assertEqual(self.posts[0].reactionType, "tenant.custom-😀")
        for key in ("", "a" * 257, "a b", "a\x80b", "a\u00a0b", "a\ud800"):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, "表情"):
                self.action("reaction", key=key, active=True)
        self.assertEqual(len(self.posts), 1)

    def test_foreign_message_and_topic_are_rejected(self):
        with self.assertRaisesRegex(ValueError, "不属于"):
            self.inbox.action(dict(chat_id="32", message_id="90", action="reaction", key="THUMBSUP", active=True))
        with self.assertRaisesRegex(ValueError, "不属于"):
            self.inbox.action(dict(chat_id="32", thread_id="92", action="topic"))
        with self.assertRaisesRegex(ValueError, "不一致"):
            self.inbox.action(dict(chat_id="31", thread_id="92", message_id="95", action="subscribe", active=True))
        self.assertEqual(self.posts, [])

    def test_topic_comments_preserve_root_and_exclude_other_chats(self):
        rows = self.action("topic", thread_id="92")["messages"]
        self.assertEqual([r["id"] for r in rows], ["90", "93"])
        self.assertTrue(all(r["thread_id"] == "92" and r["root_id"] == "90" for r in rows))
        self.assertEqual(rows[0]["reply_count"], 2)
        self.assertTrue(rows[0]["subscribed"])
        self.assertEqual(rows[0]["comment_boundary"]["stream"], "r:92")
        self.assertEqual(rows[1]["inbox_position"], {"stream": "r:92", "position": 1, "badge": 2, "badged": True})

    def test_topic_lookup_by_root_message(self):
        rows = self.action("topic")["messages"]
        self.assertEqual(rows[0]["root_id"], "90")
        self.assertEqual(rows[0]["thread_id"], "92")
        with self.assertRaisesRegex(ValueError, "不属于"):
            self.action("topic", chat_id="32")
        with self.assertRaisesRegex(ValueError, "没有可打开"):
            self.action("topic", message_id="96")

    def test_explicit_send_modes_keep_legacy_thread_reply(self):
        self.adapter._remember("90", "91", "父消息")
        self.adapter.post("31", "测试内容", reply_to="90")
        self.adapter.post("31", "测试内容", reply_to="90", reply_mode="quote")
        self.adapter.post("31", "测试内容", reply_to="96", reply_mode="create_topic")
        self.adapter.post("31", "测试内容", reply_to="90", reply_mode="comment")
        self.adapter.post("31", "测试内容", reply_to="97", reply_mode="create_topic")
        self.adapter.post("31", "测试内容", reply_to="97", reply_mode="comment")
        self.adapter.post("33", "测试内容", reply_to="98", reply_mode="quote")
        self.adapter.post("32", "测试内容", reply_to="99", reply_mode="comment")
        self.adapter.post("32", "测试内容", reply_mode="publish")
        self.assertEqual([(r.rootId, r.parentId, r.isReplyInThread, r.isThreadGroupTopic) for r in self.posts], [
            ("91", "91", True, False), ("91", "90", False, False), ("96", "96", True, False),
            ("91", "90", True, False), ("97", "97", True, False), ("97", "97", True, False),
            ("91", "98", False, False), ("93", "99", False, False), ("", "", False, True),
        ])
        with self.assertRaises(lark.NotSent):
            self.adapter.post("31", "测试内容", reply_mode="publish")

    def test_automatic_reply_reads_anchor_on_cache_miss(self):
        for chat, mid, root, in_thread in (("31", "90", "91", True), ("31", "97", "97", True),
                                          ("32", "99", "93", False)):
            with self.subTest(chat=chat, mid=mid):
                self.assertNotIn(mid, self.adapter.recent)
                self.adapter.post(chat, "测试内容", reply_to=mid)
                req = self.posts[-1]
                self.assertEqual((req.rootId, req.parentId, req.isReplyInThread), (root, root, in_thread))
        with self.assertRaisesRegex(lark.NotSent, "不属于当前会话"):
            self.adapter.post("31", "测试内容", reply_to="99")
        self.assertEqual(len(self.posts), 3)

    def test_normal_group_topics_preserve_native_id_without_guessing_standalone(self):
        root = self.raw_message("90", chat="31", thread="92")
        root["threadMessageType"] = self.U.L.entities.Message.THREAD_ROOT_MESSAGE
        root["_thread"] = "0"
        standalone = self.raw_message("96", chat="31", thread="96")
        quote = self.raw_message("97", chat="31", thread="97", root="90")
        window = self.adapter.history._render("31", [root, standalone, quote])
        self.adapter.history._normal_topic_counts("31", window)
        rows = self.adapter.history._shown(window)
        self.assertEqual(rows[0]["reply_count"], 2)
        self.assertNotIn("reply_count", rows[1])
        self.assertEqual([(r["id"], r.get("thread_id"), r.get("root_id")) for r in rows],
                         [("90", "92", "90"), ("96", None, None), ("97", None, None)])
        with self.assertRaisesRegex(lark.NotSent, "已属于话题"):
            self.adapter.post("31", "测试内容", reply_to="90", reply_mode="create_topic")

    def test_history_merges_positional_and_pushed_comments_by_id(self):
        history = self.adapter.history
        for chat in ("31", "32"):
            with self.subTest(chat=chat):
                comment = self.raw_message("93", chat=chat, thread="92", root="90")
                comment.update(position=-3, parentId="90")
                quote = self.raw_message("96", chat=chat, thread="96", root="90")
                quote.update(position=6, parentId="90")
                history.saw_topic_reply(chat, None, {"id": "93", "at": "2026-01-01", "text": "push"})
                history.saw_topic_reply(chat, None, {"id": "94", "at": "2026-01-02", "root_id": "90", "thread_id": "92"})
                raws = [comment, quote] if chat == "31" else [comment]
                with patch.object(history, "_pull_raw", return_value=(raws, {})):
                    rows = history.recent(chat)
                by_id = {row["id"]: row for row in rows}
                self.assertEqual(len(by_id), len(rows))
                self.assertEqual((by_id["93"]["root_id"], by_id["93"]["thread_id"]), ("90", "92"))
                self.assertEqual((by_id["94"]["root_id"], by_id["94"]["thread_id"]), ("90", "92"))
                self.assertNotIn("reply_quote", by_id["93"])
                if chat == "31":
                    self.assertNotIn("thread_id", by_id["96"])

    def test_topic_target_outside_recent_comments_is_verified(self):
        pull = self.inbox.message
        target = self.raw_message("95", chat="31", thread="92", root="90")
        target["position"] = -3
        for thread, visible in (("92", True), ("98", False)):
            with self.subTest(thread=thread), patch.object(self.inbox, "message", side_effect=lambda chat, mid: (
                    dict(target, threadId=thread) if mid == "95" else pull(chat, mid))):
                rows = self.inbox.comments("31", "92", "90", "95")
                self.assertEqual(any(row["id"] == "95" for row in rows), visible)
                self.assertTrue(any(row["id"] == "93" for row in rows))
