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

    def test_recall_status_is_read_only_and_distinguishes_present_recalled_and_transient(self):
        import requests

        # 1. Present message -> returns present, zero DeleteMessageRequest writes.
        with self.recall_gateway(delete=False):
            self.posts.clear()
            self.assertEqual(self.action("recall_status"), {"recall_status": "present"})
            self.assertEqual([p.DESCRIPTOR.name for p in self.posts], ["PullMessagesByIdsRequest"])

        # 2. Deleted message -> returns recalled, clears recall_requested, zero DeleteMessageRequest writes.
        self.inbox.recall_requested.add(("31", "90"))
        with self.recall_gateway(fields={"isRemoved": True}):
            self.posts.clear()
            self.assertEqual(self.action("recall_status"), {"recall_status": "recalled"})
            self.assertEqual([p.DESCRIPTOR.name for p in self.posts], ["PullMessagesByIdsRequest"])
            self.assertNotIn(("31", "90"), self.inbox.recall_requested)

        # 3. Missing message (no-trace removed / empty map) -> returns recalled.
        def empty_messages(pkt):
            response = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")[2]
            payload = self.U.gateway.request_from_dict(response, {"messages": {}}).SerializeToString()
            return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()

        with patch.object(self, "_gateway_post", side_effect=empty_messages):
            self.assertEqual(self.action("recall_status"), {"recall_status": "recalled"})

        # 4. Gateway timeout on a fresh message -> raises uncertain (transient), never writes DeleteMessageRequest.
        with patch.object(self, "_gateway_post", side_effect=requests.exceptions.ReadTimeout()):
            with self.assertRaises(peer.Error) as err:
                self.inbox.action({"chat_id": "31", "message_id": "99", "action": "recall_status"})
            self.assertEqual(err.exception.code, "uncertain")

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
        with self.assertRaisesRegex(ValueError, "没有可打开"):
            self.action("topic", message_id="97")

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
        rows = self.adapter.history._shown("31", window)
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

    def test_chat_members_and_at_all_permission(self):
        C = self.U.L.entities.Chat
        orig_api = self.api

        def api_with_members(method, params):
            if method == "chats.PullChatsByIdsRequest":
                return {"chats": {
                    "31": {"id": "31", "type": C.GROUP, "ownerId": "19", "isAdmin": False,
                           "chatEntitySetting": {"atAllPermissionSetting": 1}},
                    "34": {"id": "34", "type": C.GROUP, "ownerId": "19", "isAdmin": False,
                           "chatEntitySetting": {"atAllPermissionSetting": 2}},
                    "35": {"id": "35", "type": C.P2P},
                }}
            if method == "chatters.PullWantedAtChatterRequest":
                return {"wantedChatterIds": {"31": {"chatterIds": ["20"]}}}
            if method == "chats.PullChatChattersRequest":
                return {
                    "chatters": {
                        "12": {"id": "12", "name": "我", "type": 1},
                        "19": {"id": "19", "name": "张明", "namePinyin": "zhangming", "type": 1, "acceptSmsPhoneUrgent": True},
                        "20": {"id": "20", "name": "林溪", "namePinyin": "linxi", "type": 1, "acceptSmsPhoneUrgent": False},
                    },
                    "groupNicknames": {"19": "明哥"},
                }
            return orig_api(method, params)

        with patch.object(self, "api", side_effect=api_with_members):
            res = self.inbox.chat_members("31")
            self.assertTrue(res["can_at_all"])
            self.assertEqual([m["id"] for m in res["members"]], ["20", "19"])
            self.assertTrue(res["members"][0]["recent"])
            self.assertFalse(res["members"][0]["sms_phone"])
            self.assertEqual(res["members"][1]["name"], "明哥")
            filtered = self.inbox.chat_members("31", query="zhang")
            self.assertEqual([m["id"] for m in filtered["members"]], ["19"])
            restricted = self.inbox.chat_members("34")
            self.assertFalse(restricted["can_at_all"])
            with self.assertRaisesRegex(ValueError, "私聊不支持"):
                self.inbox.chat_members("35")

    def test_urgent_targets_and_put_urgent_gateway_and_cli_gates(self):
        import agent_actions
        C = self.U.L.entities.Chat
        orig_api = self.api

        def api_urgent(method, params):
            if method == "chats.PullChatsByIdsRequest":
                return {"chats": {
                    "31": {"id": "31", "type": C.GROUP, "ownerId": "12",
                           "chatEntitySetting": {"createUrgentSetting": 1}},
                    "35": {"id": "35", "type": C.P2P},
                }}
            if method == "messages.PullMessageReadStateRequest":
                return {"readStates": {"90": {
                    "readUserIds": ["19"], "unreadUserIds": ["20", "21"],
                    "readCount": 1, "unreadCount": 2,
                }}}
            if method == "chatters.PullWantedAtChatterRequest":
                return {}
            if method == "chats.PullChatChattersRequest":
                return {"chatters": {
                    "12": {"id": "12", "name": "我", "type": 1},
                    "19": {"id": "19", "name": "陈明", "type": 1, "acceptSmsPhoneUrgent": True},
                    "20": {"id": "20", "name": "林溪", "type": 1, "acceptSmsPhoneUrgent": True},
                    "21": {"id": "21", "name": "苏航", "type": 1, "acceptSmsPhoneUrgent": True},
                }}
            return orig_api(method, params)

        urgent_calls = []

        def post_urgent(packet):
            if packet.cmd == 8:
                _, _, resp = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                raw = {**self.raw_message("90", "31"), "fromId": "12", "atUserIdList": [20, 19]}
                payload = self.U.gateway.request_from_dict(resp, {"messages": {"90": raw}}).SerializeToString()
                return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()
            if packet.cmd == 30009:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PullSelectUrgentChattersRequest")
                req = req_cls.FromString(packet.payload)
                self.assertEqual((req.chatId, req.messageId, req.selectType), ("31", "90", 1))
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "successChatterIds": [19, 20],
                    "userSettingNotSmsPhoneChatterIds": [21],
                }).SerializeToString()
                return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
            if packet.cmd == 30000:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PutUrgentRequest")
                req = req_cls.FromString(packet.payload)
                urgent_calls.append(req)
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                    "chatterIds": list(req.chatterIds),
                }).SerializeToString()
                return self.U.P.Packet(cmd=30000, payload=payload).SerializeToString()
            raise AssertionError(packet.cmd)

        with patch.object(self, "api", side_effect=api_urgent), patch.object(self, "_gateway_post", side_effect=post_urgent):
            t_res = self.inbox.urgent_targets("31", "90")["urgent_targets"]
            self.assertEqual(t_res["kind"], "group")
            by_id = {m["id"]: m for m in t_res["members"]}
            self.assertTrue(by_id["20"]["mentioned"] and by_id["20"]["unread"] and by_id["20"]["sms_phone"])
            self.assertTrue(by_id["19"]["mentioned"] and not by_id["19"]["unread"])
            self.assertFalse(by_id["21"]["sms_phone"])
            self.assertEqual(by_id["21"]["sms_phone_reason"], "setting_off")

            ext = main.Extension()
            ext.account = "feishu:12"
            ext.backend = self.adapter
            # SMS without confirm_disturb is rejected before calling gateway
            with self.assertRaises(peer.Error) as ctx:
                agent_actions.execute(ext, "urgent_message", {"chat": "31", "message_id": "90", "users": "20", "type": "sms"}, "r1")
            self.assertEqual(ctx.exception.code, "invalid_params")
            self.assertEqual(len(urgent_calls), 0)

            # users=at sends to mentioned users
            res = agent_actions.execute(ext, "urgent_message", {"chat": "31", "message_id": "90", "users": "at", "type": "app"}, "r2")
            self.assertIn("2 人", res["text"])
            self.assertEqual(list(urgent_calls[-1].chatterIds), ["20", "19"])
            self.assertEqual(urgent_calls[-1].urgentType, 1)

            # users=unread with sms + confirm_disturb=true filters out sms_phone=False (21)
            res2 = agent_actions.execute(ext, "urgent_message", {
                "chat": "31", "message_id": "90", "users": "unread", "type": "sms", "confirm_disturb": True,
            }, "r3")
            self.assertIn("短信加急", res2["text"])
            self.assertEqual(list(urgent_calls[-1].chatterIds), ["20"])
            self.assertEqual(urgent_calls[-1].urgentType, 2)

            # list_chat_members CLI works
            mres = agent_actions.execute(ext, "list_chat_members", {"chat": "31", "query": "林"}, "r4")
            self.assertIn("支持 @所有人", mres["text"])
            self.assertEqual(len(mres["items"][0]["members"]), 1)

        # Timeout on PutUrgentRequest returns uncertain and never retries
        call_count = 0
        def post_timeout(packet):
            nonlocal call_count
            if packet.cmd == 8:
                _, _, resp = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                raw = {**self.raw_message("90", "31"), "fromId": "12"}
                payload = self.U.gateway.request_from_dict(resp, {"messages": {"90": raw}}).SerializeToString()
                return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()
            if packet.cmd == 30009:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PullSelectUrgentChattersRequest")
                req = req_cls.FromString(packet.payload)
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "successChatterIds": [19, 20],
                    "userSettingNotSmsPhoneChatterIds": [21],
                }).SerializeToString()
                return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
            call_count += 1
            return b""

        with patch.object(self, "api", side_effect=api_urgent), patch.object(self, "_gateway_post", side_effect=post_timeout):
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.urgent("31", "90", ["20"], "app")
            self.assertEqual(ctx.exception.code, "uncertain")
            self.assertEqual(call_count, 1)

    def test_urgent_r1_p1_receipts_eligibility_partial_and_limit(self):
        import agent_actions
        C = self.U.L.entities.Chat
        orig_api = self.api
        read_state_mode = {"mode": "incomplete"}
        restrictions_mode = {"fail": False}
        urgent_reply_mode = {"mode": "ok"}
        roster_size = {"n": 3}

        def api_r1(method, params):
            if method == "chats.PullChatsByIdsRequest":
                if read_state_mode.get("missing_chat"):
                    return {"chats": {}}
                return {"chats": {
                    "31": {"id": "31", "type": C.GROUP, "ownerId": "12",
                           "chatEntitySetting": {"createUrgentSetting": 1}},
                    "35": {"id": "35", "type": C.P2P},
                }}
            if method == "messages.PullMessageReadStateRequest":
                m = read_state_mode["mode"]
                if m == "incomplete":
                    # readCount mismatch -> inbox_receipts.group_members returns None
                    return {"readStates": {"90": {"readUserIds": ["19"], "unreadUserIds": ["20"], "readCount": 2, "unreadCount": 1}}}
                if m == "error":
                    raise RuntimeError("receipt down")
                if m == "dm_read":
                    return {"readStates": {"91": {"readUserIds": ["20"], "unreadUserIds": []}}}
                if m == "dm_unread":
                    return {"readStates": {"91": {"readUserIds": [], "unreadUserIds": ["20"]}}}
                return {"readStates": {}}
            if method == "chatters.PullWantedAtChatterRequest":
                return {}
            if method == "chats.PullChatChattersRequest":
                if params.get("chatId") == "35":
                    return {"chatters": {
                        "12": {"id": "12", "name": "我", "type": 1},
                        "20": {"id": "20", "name": "林溪", "type": 1, "acceptSmsPhoneUrgent": True},
                    }}
                chatters = {"12": {"id": "12", "name": "我", "type": 1},
                            "99": {"id": "99", "name": "机器人", "type": 2}}
                for idx in range(roster_size["n"]):
                    uid = str(20 + idx)
                    chatters[uid] = {"id": uid, "name": "成员" + uid, "type": 1, "acceptSmsPhoneUrgent": uid != "21"}
                return {"chatters": chatters}
            return orig_api(method, params)

        def post_r1(packet):
            if packet.cmd == 8:
                _, _, resp = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                mid = "91" if read_state_mode["mode"].startswith("dm_") else "90"
                cid = "35" if mid == "91" else "31"
                raw = {**self.raw_message(mid, cid), "fromId": "12", "atUserIdList": [20] if cid == "31" else []}
                payload = self.U.gateway.request_from_dict(resp, {"messages": {mid: raw}}).SerializeToString()
                return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()
            if packet.cmd == 30009:
                if restrictions_mode["fail"]:
                    raise RuntimeError("restrictions down")
                _, _, resp_cls = self.U.gateway.resolve_cmd("urgent.PullSelectUrgentChattersRequest")
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "successChatterIds": [20, 22],
                    "userSettingNotSmsPhoneChatterIds": [21],
                }).SerializeToString()
                return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
            if packet.cmd == 30000:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PutUrgentRequest")
                req = req_cls.FromString(packet.payload)
                um = urgent_reply_mode["mode"]
                if um == "partial_unconfirmed":
                    d = {"urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                         "chatterIds": [req.chatterIds[0]]}
                elif um == "zero_confirmed_skipped":
                    d = {"urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                         "invisibleChatterIds": list(req.chatterIds)}
                elif um == "empty_receipt":
                    d = {"urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"}}
                else:
                    d = {"urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                         "chatterIds": list(req.chatterIds)}
                payload = self.U.gateway.request_from_dict(resp_cls, d).SerializeToString()
                return self.U.P.Packet(cmd=30000, payload=payload).SerializeToString()
            raise AssertionError(packet.cmd)

        ext = main.Extension()
        ext.account = "feishu:12"
        ext.backend = self.adapter

        with patch.object(self, "api", side_effect=api_r1), patch.object(self, "_gateway_post", side_effect=post_r1):
            # P1-2: incomplete group receipt -> read_state_known=False, no unread key, CLI users=unread rejected
            t_inc = self.inbox.urgent_targets("31", "90")["urgent_targets"]
            self.assertFalse(t_inc["read_state_known"])
            self.assertTrue(all("unread" not in m for m in t_inc["members"]))
            with self.assertRaisesRegex(peer.Error, "已读回执"):
                agent_actions.execute(ext, "urgent_message", {"chat": "31", "message_id": "90", "users": "unread"}, "r-inc")

            # P1-2: DM read receipt -> unread=False; CLI users=unread and users=at rejected on read/unmentioned DM
            read_state_mode["mode"] = "dm_read"
            t_dm = self.inbox.urgent_targets("35", "91")["urgent_targets"]
            self.assertTrue(t_dm["read_state_known"])
            self.assertIs(t_dm["peer"]["unread"], False)
            with self.assertRaisesRegex(peer.Error, "已读"):
                agent_actions.execute(ext, "urgent_message", {"chat": "35", "message_id": "91", "users": "unread"}, "r-dm-u")
            with self.assertRaisesRegex(peer.Error, "未 @"):
                agent_actions.execute(ext, "urgent_message", {"chat": "35", "message_id": "91", "users": "at"}, "r-dm-a")

            # P1-3: missing chat info rejected
            read_state_mode["mode"] = "incomplete"
            read_state_mode["missing_chat"] = True
            with self.assertRaisesRegex(ValueError, "没有这个会话"):
                self.inbox.urgent("31", "90", ["20"], "app")
            read_state_mode["missing_chat"] = False

            # P1-3: non-member, owner, bot, and sms_phone=False rejected on write
            with self.assertRaisesRegex(ValueError, "不在当前群"):
                self.inbox.urgent("31", "90", ["888888"], "app")
            with self.assertRaisesRegex(ValueError, "不能对自己"):
                self.inbox.urgent("31", "90", ["12"], "app")
            with self.assertRaisesRegex(ValueError, "不在当前群"):
                self.inbox.urgent("31", "90", ["99"], "app")
            with self.assertRaisesRegex(ValueError, "不支持短信加急"):
                self.inbox.urgent("31", "90", ["21"], "sms")

            # P1-3: restriction query failure marks restrictions_unknown and blocks SMS/phone write
            restrictions_mode["fail"] = True
            t_unk = self.inbox.urgent_targets("31", "90")["urgent_targets"]
            self.assertTrue(t_unk.get("restrictions_unknown"))
            self.assertTrue(all(m["sms_phone"] is False for m in t_unk["members"]))
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.urgent("31", "90", ["20"], "sms")
            self.assertEqual(ctx.exception.code, "restrictions_unavailable")
            restrictions_mode["fail"] = False

            # P1-7: partial receipt (confirmed subset without invisible -> unconfirmed_ids)
            urgent_reply_mode["mode"] = "partial_unconfirmed"
            p1 = self.inbox.urgent("31", "90", ["20", "22"], "app")["urgent"]
            self.assertEqual(p1["status"], "partial")
            self.assertEqual(p1["chatter_ids"], ["20"])
            self.assertEqual(p1.get("unconfirmed_ids"), ["22"])
            self.assertNotIn("skipped_ids", p1)

            # P1-7: 0 confirmed + skipped -> chatter_ids stays [], never backfills targets
            urgent_reply_mode["mode"] = "zero_confirmed_skipped"
            p2 = self.inbox.urgent("31", "90", ["20", "22"], "app")["urgent"]
            self.assertEqual(p2["status"], "partial")
            self.assertEqual(p2["chatter_ids"], [])
            self.assertEqual(p2["skipped_ids"], ["20", "22"])

            # P1-7: urgent present but empty confirmed & empty invisible -> uncertain
            urgent_reply_mode["mode"] = "empty_receipt"
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.urgent("31", "90", ["20"], "app")
            self.assertEqual(ctx.exception.code, "uncertain")
            urgent_reply_mode["mode"] = "ok"

            # P1-8: 200 allowed, 201 rejected
            roster_size["n"] = 205
            self.inbox.invalidate("31")
            ids_200 = [str(20 + i) for i in range(200)]
            ids_201 = [str(20 + i) for i in range(201)]
            ok_200 = self.inbox.urgent("31", "90", ids_200, "app")["urgent"]
            self.assertEqual(len(ok_200["chatter_ids"]), 200)
            with self.assertRaisesRegex(ValueError, "200"):
                self.inbox.urgent("31", "90", ids_201, "app")
            with self.assertRaisesRegex(peer.Error, "200"):
                agent_actions.execute(ext, "urgent_message", {"chat": "31", "message_id": "90", "users": ",".join(ids_201)}, "r-201")

    def test_urgent_r2_p1_restrictions_fail_closed_and_unified_eligibility(self):
        C = self.U.L.entities.Chat
        orig_api = self.api
        r30009_mode = {"mode": "normal"}
        dm_source = {"mode": "roster_bot"}
        write_calls = []

        def api_r2(method, params):
            if method == "chats.PullChatsByIdsRequest":
                return {"chats": {
                    "31": {"id": "31", "type": C.GROUP, "ownerId": "12",
                           "chatEntitySetting": {"createUrgentSetting": 1}},
                    "35": {"id": "35", "type": C.P2P},
                }}
            if method == "messages.PullMessageReadStateRequest":
                return {"readStates": {"90": {
                    "readUserIds": [],
                    "unreadUserIds": ["20", "99", "42", "500", "599"],
                    "readCount": 0,
                    "unreadCount": 5,
                }}}
            if method == "chatters.PullWantedAtChatterRequest":
                return {}
            if method == "chats.PullChatChattersRequest":
                if params.get("chatId") == "35":
                    if dm_source["mode"] == "roster_bot":
                        return {"chatters": {
                            "12": {"id": "12", "name": "我", "type": 1},
                            "88": {"id": "88", "name": "助手机器人", "type": 2},
                        }}
                    return {"chatters": {}}
                return {"chatters": {
                    "12": {"id": "12", "name": "我", "type": 1},
                    "20": {"id": "20", "name": "林溪", "type": 1, "acceptSmsPhoneUrgent": True},
                    "99": {"id": "99", "name": "群内机器人", "type": 2, "acceptSmsPhoneUrgent": True},
                }}
            if method == "chats.PullChatChattersByIDsRequest":
                by_id = {
                    "500": {"id": "500", "name": "大群成员", "type": 1, "acceptSmsPhoneUrgent": True},
                    "599": {"id": "599", "name": "大群机器人", "type": 2, "acceptSmsPhoneUrgent": True},
                }
                return {"chatters": {str(uid): by_id[str(uid)] for uid in params.get("chatterIds") or () if str(uid) in by_id}}
            return orig_api(method, params)

        def post_r2(packet):
            if packet.cmd == 8:
                _, _, resp = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                mid = "91" if dm_source.get("active_dm") else "90"
                cid = "35" if mid == "91" else "31"
                raw = {**self.raw_message(mid, cid), "fromId": "12",
                       "atUserIdList": [20, 99, 42, 500, 599] if cid == "31" else []}
                payload = self.U.gateway.request_from_dict(resp, {"messages": {mid: raw}}).SerializeToString()
                return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()
            if packet.cmd == 30009:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PullSelectUrgentChattersRequest")
                req = req_cls.FromString(packet.payload)
                m = r30009_mode["mode"]
                if m == "empty_payload":
                    return self.U.P.Packet(cmd=30009, payload=b"").SerializeToString()
                if m == "stalled_cursor":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "hasMore": True,
                        "nextCursor": req.cursor,
                        "pageToken": req.pageToken,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "exhaust_pages":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "hasMore": True,
                        "nextCursor": (req.cursor or 0) + 1,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "successChatterIds": [20, 99, 500, 599],
                    "hasMore": False,
                }).SerializeToString()
                return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
            if packet.cmd == 30000:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PutUrgentRequest")
                req = req_cls.FromString(packet.payload)
                write_calls.append((req.urgentType, list(req.chatterIds)))
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                    "chatterIds": list(req.chatterIds),
                }).SerializeToString()
                return self.U.P.Packet(cmd=30000, payload=payload).SerializeToString()
            raise AssertionError(packet.cmd)

        with patch.object(self, "api", side_effect=api_r2), patch.object(self, "_gateway_post", side_effect=post_r2):
            # P1-1: empty payload, stalled cursor, and exhausted pagination x (sms, phone) all fail closed with 0 writes
            for bad_mode in ("empty_payload", "stalled_cursor", "exhaust_pages"):
                r30009_mode["mode"] = bad_mode
                write_calls.clear()
                t_bad = self.inbox.urgent_targets("31", "90")["urgent_targets"]
                self.assertTrue(t_bad.get("restrictions_unknown"), f"{bad_mode} must set restrictions_unknown")
                self.assertTrue(all(m["sms_phone"] is False for m in t_bad["members"]), f"{bad_mode} must disable sms_phone")
                for utype in ("sms", "phone"):
                    with self.assertRaises(peer.Error) as ctx:
                        self.inbox.urgent("31", "90", ["20"], utype)
                    self.assertEqual(ctx.exception.code, "restrictions_unavailable")
                self.assertEqual(write_calls, [], f"{bad_mode} must produce 0 write calls")

            # P1-2: group read/write eligibility parity:
            # - known bot 99 (@ + unread + in 30009) excluded from read and rejected on write
            # - historical @ member 42 (not in roster, not in 30009) excluded from read and rejected on write
            # - large-group human 500 (not in roster, in 30009 + PullChatChattersByIDs type=1) included in read and allowed on write
            # - large-group bot 599 (not in roster, in 30009, PullChatChattersByIDs type=2) excluded from read and rejected on write
            r30009_mode["mode"] = "normal"
            write_calls.clear()
            t_ok = self.inbox.urgent_targets("31", "90")["urgent_targets"]
            ids = [m["id"] for m in t_ok["members"]]
            self.assertEqual(ids, ["20", "500"])
            m500 = next(m for m in t_ok["members"] if m["id"] == "500")
            self.assertEqual(m500["name"], "大群成员")
            self.assertTrue(m500["mentioned"] and m500["unread"] and m500["sms_phone"])
            for rejected_id in ("99", "42", "599"):
                with self.assertRaisesRegex(ValueError, "不在当前群"):
                    self.inbox.urgent("31", "90", [rejected_id], "app")
            self.assertEqual(write_calls, [])
            res500 = self.inbox.urgent("31", "90", ["500"], "sms")["urgent"]
            self.assertEqual(res500["chatter_ids"], ["500"])
            self.assertEqual(write_calls, [(2, ["500"])])

            # P1-2: DM bot rejected in both primary roster source and chatters() fallback (0 writes)
            dm_source["active_dm"] = True
            write_calls.clear()
            dm_source["mode"] = "roster_bot"
            with self.assertRaisesRegex(ValueError, "机器人"):
                self.inbox.urgent_targets("35", "91")
            with self.assertRaisesRegex(ValueError, "机器人"):
                self.inbox.urgent("35", "91", [], "app")
            self.assertEqual(write_calls, [])

            dm_source["mode"] = "fallback_bot"
            with patch.object(self.adapter, "chatters", return_value={"12": ("我", "", False), "88": ("助手机器人", "", True)}):
                with self.assertRaisesRegex(ValueError, "机器人"):
                    self.inbox.urgent_targets("35", "91")
                with self.assertRaisesRegex(ValueError, "机器人"):
                    self.inbox.urgent("35", "91", [], "app")
            self.assertEqual(write_calls, [])

    def test_urgent_r3_p1_byids_fail_closed_malformed_30009_and_account_switch(self):
        C = self.U.L.entities.Chat
        orig_api = self.api
        byids_mode = {"mode": "missing"}
        r30009_mode = {"mode": "normal"}
        write_calls = []

        def api_r3(method, params):
            if method == "chats.PullChatsByIdsRequest":
                return {"chats": {
                    "31": {"id": "31", "type": C.GROUP, "ownerId": "12",
                           "chatEntitySetting": {"createUrgentSetting": 1}},
                }}
            if method == "messages.PullMessageReadStateRequest":
                return {"readStates": {"90": {
                    "readUserIds": [],
                    "unreadUserIds": ["20", "599", "500"],
                    "readCount": 0,
                    "unreadCount": 3,
                }}}
            if method == "chatters.PullWantedAtChatterRequest":
                return {}
            if method == "chats.PullChatChattersRequest":
                return {"chatters": {
                    "12": {"id": "12", "name": "我", "type": 1},
                    "20": {"id": "20", "name": "林溪", "type": 1, "acceptSmsPhoneUrgent": True},
                }}
            if method == "chats.PullChatChattersByIDsRequest":
                bm = byids_mode["mode"]
                if bm == "missing":
                    return {"chatters": {}}
                if bm == "timeout":
                    raise RuntimeError("byids timeout")
                if bm == "no_type":
                    return {"chatters": {"599": {"id": "599", "name": "无类型成员", "acceptSmsPhoneUrgent": True}}}
                if bm == "unknown_type":
                    return {"chatters": {"599": {"id": "599", "name": "未知类型", "type": 0, "acceptSmsPhoneUrgent": True}}}
                if bm == "switch_account":
                    new_client = SimpleNamespace(auth=SimpleNamespace(user_id="13"))
                    self.adapter._set_client(new_client, "13")
                    return {"chatters": {"500": {
                        "id": "500", "name": "旧号大群成员", "type": 1,
                        "avatar": {"thumbnail": {"urls": ["https://example.com/old-12.png"]}},
                    }}}
                return {"chatters": {}}
            return orig_api(method, params)

        def post_r3(packet):
            if packet.cmd == 8:
                _, _, resp = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                raw = {**self.raw_message("90", "31"), "fromId": "12", "atUserIdList": [20, 599, 500]}
                payload = self.U.gateway.request_from_dict(resp, {"messages": {"90": raw}}).SerializeToString()
                return self.U.P.Packet(cmd=8, payload=payload).SerializeToString()
            if packet.cmd == 30009:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PullSelectUrgentChattersRequest")
                req = req_cls.FromString(packet.payload)
                m = r30009_mode["mode"]
                if m == "unknown_fields_only":
                    # Non-empty protobuf bytes with only unknown field #127 varint=1 -> decodes to {}
                    return self.U.P.Packet(cmd=30009, payload=b"\xf8\x07\x01").SerializeToString()
                if m == "cursor_without_flag":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "nextCursor": 2,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "token_without_flag":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "pageToken": "page-2",
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "unattributed_count":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "emptyPhoneCount": 1,
                        "hasMore": False,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "partial_attributed_count":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "successChatterIds": [20],
                        "crossFailedCount": 2,
                        "crossChatterIds": [21],
                        "hasMore": False,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "bare_has_more_false":
                    payload = self.U.gateway.request_from_dict(resp_cls, {
                        "hasMore": False,
                    }).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                if m == "two_pages_valid":
                    if not req.cursor:
                        d = {"successChatterIds": [20], "hasMore": True, "nextCursor": 2}
                    else:
                        d = {"emptyPhoneCount": 1, "emptyPhoneChatterIds": [21], "hasMore": False}
                    payload = self.U.gateway.request_from_dict(resp_cls, d).SerializeToString()
                    return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "successChatterIds": [20, 599, 500],
                    "hasMore": False,
                }).SerializeToString()
                return self.U.P.Packet(cmd=30009, payload=payload).SerializeToString()
            if packet.cmd == 30000:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("urgent.PutUrgentRequest")
                req = req_cls.FromString(packet.payload)
                write_calls.append((req.urgentType, list(req.chatterIds)))
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "urgent": {"messageId": req.messageId, "type": req.urgentType, "fromId": "12"},
                    "chatterIds": list(req.chatterIds),
                }).SerializeToString()
                return self.U.P.Packet(cmd=30000, payload=payload).SerializeToString()
            raise AssertionError(packet.cmd)

        with patch.object(self, "api", side_effect=api_r3), patch.object(self, "_gateway_post", side_effect=post_r3):
            # R3 P1-1: ByIDs missing profile, timeout, missing type, or UNKNOWN_CHATTER(0) must all fail closed (0 writes across app/sms/phone)
            for bm in ("missing", "timeout", "no_type", "unknown_type"):
                byids_mode["mode"] = bm
                write_calls.clear()
                t_res = self.inbox.urgent_targets("31", "90")["urgent_targets"]
                self.assertNotIn("599", [m["id"] for m in t_res["members"]], f"ByIDs={bm} must exclude unverified 599")
                for utype in ("app", "sms", "phone"):
                    with self.assertRaisesRegex(ValueError, "不在当前群"):
                        self.inbox.urgent("31", "90", ["599"], utype)
                self.assertEqual(write_calls, [], f"ByIDs={bm} must produce 0 writes")

            # R3 P1-2: non-empty malformed 30009 frames must mark restrictions_unknown and block SMS/phone (0 writes)
            byids_mode["mode"] = "missing"
            for bad_30009 in (
                "unknown_fields_only",
                "cursor_without_flag",
                "token_without_flag",
                "unattributed_count",
                "partial_attributed_count",
                "bare_has_more_false",
            ):
                r30009_mode["mode"] = bad_30009
                write_calls.clear()
                t_bad = self.inbox.urgent_targets("31", "90")["urgent_targets"]
                self.assertTrue(t_bad.get("restrictions_unknown"), f"30009={bad_30009} must set restrictions_unknown")
                self.assertTrue(all(m["sms_phone"] is False for m in t_bad["members"]), f"30009={bad_30009} must disable sms_phone")
                for utype in ("sms", "phone"):
                    with self.assertRaises(peer.Error) as ctx:
                        self.inbox.urgent("31", "90", ["20"], utype)
                    self.assertEqual(ctx.exception.code, "restrictions_unavailable")
                self.assertEqual(write_calls, [], f"30009={bad_30009} must produce 0 writes")

            # Positive control: valid 2-page 30009 with attributed restriction count succeeds
            r30009_mode["mode"] = "two_pages_valid"
            t_two = self.inbox.urgent_targets("31", "90")["urgent_targets"]
            self.assertFalse(t_two.get("restrictions_unknown"))
            res_two = self.inbox.urgent("31", "90", ["20"], "sms")["urgent"]
            self.assertEqual(res_two["chatter_ids"], ["20"])

            # R3 P1-3: account switch during ByIDs must NOT pollute the new account's names cache
            r30009_mode["mode"] = "normal"
            byids_mode["mode"] = "switch_account"
            write_calls.clear()
            old_inbox = self.inbox
            old_names = self.adapter.names
            with self.assertRaises(peer.Error) as ctx:
                old_inbox.urgent_targets("31", "90")
            self.assertEqual(ctx.exception.code, "not_signed_in")
            self.assertIsNot(self.adapter.names, old_names)
            self.assertIsNone(self.adapter.names.peek("pic:500"), "new account cache must not receive old account avatar")
            self.assertIsNone(self.adapter.names.peek("user:500"), "new account cache must not receive old account name")
            self.assertIsNone(self.adapter.names.peek("sender_type:500"), "new account cache must not receive old account type")

            # Also verify account switch during urgent() write path leaves new cache clean with 0 writes
            self.adapter._set_client(self, "12")
            self.inbox = self.adapter.native_inbox
            old_inbox2 = self.inbox
            old_names2 = self.adapter.names
            with self.assertRaises(peer.Error) as ctx:
                old_inbox2.urgent("31", "90", ["500"], "app")
            self.assertEqual(ctx.exception.code, "not_signed_in")
            self.assertIsNot(self.adapter.names, old_names2)
            self.assertIsNone(self.adapter.names.peek("pic:500"))
            self.assertIsNone(self.adapter.names.peek("user:500"))
            self.assertEqual(write_calls, [])

    def test_read_message_distinguishes_recalled_not_found_and_unreadable(self):
        M = self.U.L.entities.Message
        _, _, response = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")

        for label, payload, want_code in (
            ("isRemoved", {"messages": {"90": {"id": "90", "chatId": "31", "type": M.TEXT, "isRemoved": True}}}, "message_recalled"),
            ("isNoTraceRemoved", {"messages": {"90": {"id": "90", "chatId": "31", "type": M.TEXT, "isNoTraceRemoved": True}}}, "message_recalled"),
            ("deleted_status", {"messages": {"90": {"id": "90", "chatId": "31", "type": M.TEXT, "status": M.DELETED}}}, "message_recalled"),
            ("missing_no_trace", {"messages": {}}, "message_not_found"),
            ("wrong_chat", {"messages": {"90": {"id": "90", "chatId": "99", "type": M.TEXT}}}, "message_unreadable"),
            ("system_msg", {"messages": {"90": {"id": "90", "chatId": "31", "type": M.SYSTEM}}}, "message_unreadable"),
        ):
            with self.subTest(label=label):
                self.adapter.recalled_msgs.clear()
                encoded = self.U.gateway.request_from_dict(response, payload).SerializeToString()
                pkt = self.U.P.Packet(cmd=8, status=0, payload=encoded or b"\x08\x00").SerializeToString()
                with patch.object(self, "_gateway_post", return_value=pkt):
                    with self.assertRaises(peer.Error) as ctx:
                        self.inbox.action({"action": "read_message", "chat_id": "31", "message_id": "90"})
                    self.assertEqual(ctx.exception.code, want_code)
                    if want_code == "message_recalled":
                        self.assertTrue(self.adapter.is_known_recalled("31", "90"))

        # Gateway non-zero status must raise ValueError (not authoritative message_not_found) and never create tombstone.
        self.adapter.recalled_msgs.clear()
        err_pkt = self.U.P.Packet(cmd=8, status=500, payload=b"").SerializeToString()
        with patch.object(self, "_gateway_post", return_value=err_pkt):
            with self.assertRaises(ValueError) as ctx:
                self.inbox.action({"action": "read_message", "chat_id": "31", "message_id": "90"})
            self.assertNotIsInstance(ctx.exception, peer.Error)
            self.assertFalse(self.adapter.is_known_recalled("31", "90"))

    def test_search_users_cleans_highlights_filters_users_and_caps_limit(self):
        import agent_actions

        seen_reqs = []

        def post_search(packet):
            self.assertEqual(packet.cmd, 11021)
            _, req_cls, resp_cls = self.U.gateway.resolve_cmd("usearch.UniversalSearchRequest")
            req = req_cls.FromString(packet.payload)
            seen_reqs.append(req)
            payload = self.U.gateway.request_from_dict(resp_cls, {
                "results": [
                    {
                        "id": "2001",
                        "type": 1,
                        "titleHighlighted": "<h>林溪</h>",
                        "summaryHighlighted": "研发部门 · <em>终端</em>",
                        "resultMeta": {
                            "userMeta": {
                                "id": "2001",
                                "enterpriseMailAddress": "linxi@example.com",
                                "tenantId": "t1",
                                "isCrossTenant": False,
                                "description": "客户端",
                            },
                        },
                        "extraInfos": [{
                            "blockSegments": [{"textHighlighted": "<h>基础设施</h>"}, {"textHighlighted": "平台"}],
                            "segmentSeparator": "/",
                        }],
                    },
                    {
                        "id": "2001",  # duplicate id must be deduplicated
                        "type": 1,
                        "titleHighlighted": "林溪重复",
                    },
                    {
                        "id": "9001",  # GROUP_CHAT must be ignored
                        "type": 3,
                        "titleHighlighted": "<h>林溪</h>讨论群",
                    },
                    {
                        "id": "2002",
                        "type": 1,
                        "titleHighlighted": "<b>林溪</b>(外)",
                        "resultMeta": {
                            "userMeta": {
                                "id": "2002",
                                "mailAddress": "ext@partner.example",
                                "isCrossTenant": True,
                                "blockStatus": 6,  # NO_FRIENDSHIP
                            },
                        },
                    },
                ],
            }).SerializeToString()
            return self.U.P.Packet(cmd=11021, status=0, payload=payload).SerializeToString()

        with patch.object(self, "_gateway_post", side_effect=post_search):
            res = self.inbox.search_users("林溪", limit=1)
            self.assertEqual(seen_reqs[-1].header.query, "林溪")
            self.assertEqual([e.type for e in seen_reqs[-1].header.searchContext.entityItems], [1])
            self.assertEqual(res["total"], 2)
            self.assertTrue(res["truncated"])
            self.assertEqual(len(res["users"]), 1)
            u0 = res["users"][0]
            self.assertEqual(u0["id"], "2001")
            self.assertEqual(u0["name"], "林溪")
            self.assertEqual(u0["email"], "linxi@example.com")
            self.assertEqual(u0["summary"], "研发部门 · 终端")
            self.assertEqual(u0["extra"], "基础设施/平台")
            self.assertEqual(u0["description"], "客户端")
            self.assertNotIn("cross_tenant", u0)

            ext = main.Extension()
            ext.account = "feishu:12"
            ext.backend = self.adapter
            full = agent_actions.execute(ext, "search_users", {"query": "林溪", "limit": 10}, "su1")
            users = full["items"][0]["users"]
            self.assertEqual([u["id"] for u in users], ["2001", "2002"])
            self.assertTrue(users[1]["cross_tenant"])
            self.assertEqual(users[1]["block_status"], "no_friendship")
            self.assertIn("林溪(2001)", full["text"])

        err_pkt = self.U.P.Packet(cmd=11021, status=403, payload=b"").SerializeToString()
        with patch.object(self, "_gateway_post", return_value=err_pkt):
            with self.assertRaises(ValueError):
                self.inbox.search_users("林溪")

        # P1-3 regression: header.total=2 & hasMore=True with 1 returned user MUST report total=2, truncated=True, incomplete=True
        _, _, resp_cls = self.U.gateway.resolve_cmd("usearch.UniversalSearchRequest")
        paged_payload = self.U.gateway.request_from_dict(resp_cls, {
            "header": {"total": 2, "hasMore": True},
            "results": [{"id": "2001", "type": 1, "titleHighlighted": "<h>林溪</h>"}],
        }).SerializeToString()
        paged_pkt = self.U.P.Packet(cmd=11021, status=0, payload=paged_payload).SerializeToString()
        with patch.object(self, "_gateway_post", return_value=paged_pkt):
            ext = main.Extension()
            ext.account = "feishu:12"
            ext.backend = self.adapter
            paged_res = agent_actions.execute(ext, "search_users", {"query": "林溪", "limit": 10}, "su-paged")
            item = paged_res["items"][0]
            self.assertEqual(item["total"], 2)
            self.assertTrue(item["has_more"])
            self.assertTrue(item["truncated"])
            self.assertTrue(item["incomplete"])
            self.assertIn("结果不全", paged_res["text"])
            self.assertIn("禁止据此判定唯一候选", paged_res["text"])

        # P1-3 regression: inner header.errorCode=1 MUST raise search_failed (never report "未找到")
        biz_err_payload = self.U.gateway.request_from_dict(resp_cls, {
            "header": {"errorCode": 1, "errorMessage": "rate limited"},
        }).SerializeToString()
        biz_err_pkt = self.U.P.Packet(cmd=11021, status=0, payload=biz_err_payload).SerializeToString()
        with patch.object(self, "_gateway_post", return_value=biz_err_pkt):
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.search_users("林溪")
            self.assertEqual(ctx.exception.code, "search_failed")
            self.assertIn("rate limited", ctx.exception.message)

        # P1-3 regression: failedEntityInfos for USER raises search_failed; partialFailureEntities marks incomplete=True
        fail_ent_payload = self.U.gateway.request_from_dict(resp_cls, {
            "failedEntityInfos": [{"entityType": 1}],
        }).SerializeToString()
        fail_ent_pkt = self.U.P.Packet(cmd=11021, status=0, payload=fail_ent_payload).SerializeToString()
        with patch.object(self, "_gateway_post", return_value=fail_ent_pkt):
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.search_users("林溪")
            self.assertEqual(ctx.exception.code, "search_failed")

        partial_ent_payload = self.U.gateway.request_from_dict(resp_cls, {
            "partialFailureEntities": [{"entityType": 1}],
            "results": [{"id": "2001", "type": 1, "titleHighlighted": "林溪"}],
        }).SerializeToString()
        partial_ent_pkt = self.U.P.Packet(cmd=11021, status=0, payload=partial_ent_payload).SerializeToString()
        with patch.object(self, "_gateway_post", return_value=partial_ent_pkt):
            ext = main.Extension()
            ext.account = "feishu:12"
            ext.backend = self.adapter
            part_res = agent_actions.execute(ext, "search_users", {"query": "林溪"}, "su-part")
            self.assertTrue(part_res["items"][0]["partial_failure"])
            self.assertTrue(part_res["items"][0]["incomplete"])
            self.assertIn("部分搜索失败", part_res["text"])
            self.assertIn("禁止据此判定唯一候选", part_res["text"])

    def test_add_chat_members_routing_guards_cache_and_uncertain(self):
        import agent_actions
        C = self.U.L.entities.Chat
        orig_api = self.api
        chat_defs = {
            "31": {"id": "31", "type": C.GROUP, "chatMode": C.DEFAULT, "ownerId": "99", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 1, "addMemberApplySetting": 1}},
            "32": {"id": "32", "type": C.GROUP, "chatMode": C.THREAD_V2, "ownerId": "99", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 1, "addMemberApplySetting": 1}},
            "33": {"id": "33", "type": C.TOPIC_GROUP, "ownerId": "99", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 1, "addMemberApplySetting": 1}},
            "34": {"id": "34", "type": C.P2P},
            "35": {"id": "35", "type": C.GROUP, "ownerId": "99", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 2, "addMemberApplySetting": 1}},
            "36": {"id": "36", "type": C.GROUP, "ownerId": "12", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 2, "addMemberApplySetting": 2}},
            "37": {"id": "37", "type": C.GROUP, "ownerId": "99", "isAdmin": False,
                   "chatEntitySetting": {"addMemberPermissionSetting": 1, "addMemberApplySetting": 2}},
        }
        member_pulls = [0]

        def api_chats(method, params):
            if method == "chats.PullChatsByIdsRequest":
                ids = params.get("chatIds") or []
                return {"chats": {cid: chat_defs[cid] for cid in ids if cid in chat_defs}}
            if method == "chatters.PullWantedAtChatterRequest":
                return {}
            if method == "chats.PullChatChattersRequest":
                member_pulls[0] += 1
                return {"chatters": {"12": {"id": "12", "name": "我", "type": 1}, "20": {"id": "20", "name": "林溪", "type": 1}}}
            return orig_api(method, params)

        calls = []
        readback_mode = {"confirmed": None, "fail": False}

        def post_add(packet):
            calls.append(packet.cmd)
            if packet.cmd == 47:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("chats.PutChatChatterRequest")
                req = req_cls.FromString(packet.payload)
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "chat": {"id": req.chatId, "userCount": 5},
                }).SerializeToString()
                return self.U.P.Packet(cmd=47, status=0, payload=payload).SerializeToString()
            if packet.cmd == 1604:
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("topic_group.PutTopicGroupMemberRequest")
                req = req_cls.FromString(packet.payload)
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "chat": {"id": req.topicGroupId, "userCount": 6},
                }).SerializeToString()
                return self.U.P.Packet(cmd=1604, status=0, payload=payload).SerializeToString()
            if packet.cmd == 5023:
                if readback_mode["fail"]:
                    return b""
                _, req_cls, resp_cls = self.U.gateway.resolve_cmd("chats.PullChatChattersByIDsRequest")
                req = req_cls.FromString(packet.payload)
                ids = [int(uid) for uid in req.chatterIds]
                confirmed = ids if readback_mode["confirmed"] is None else [
                    uid for uid in ids if str(uid) in readback_mode["confirmed"]
                ]
                payload = self.U.gateway.request_from_dict(resp_cls, {
                    "chatters": {uid: {"id": str(uid), "name": f"成员{uid}", "type": 1} for uid in ids},
                    "joinTimesSec": {uid: 1793000000 for uid in confirmed},
                    "orderedWeight": {uid: 7700000000 + uid for uid in confirmed},
                }).SerializeToString()
                return self.U.P.Packet(cmd=5023, status=0, payload=payload).SerializeToString()
            raise AssertionError(f"unexpected cmd {packet.cmd}")

        with patch.object(self, "api", side_effect=api_chats), patch.object(self, "_gateway_post", side_effect=post_add):
            # Prime members cache on chat 31 so we can verify add_chat_members invalidates it.
            self.inbox.chat_members("31")
            self.assertEqual(member_pulls[0], 1)

            ext = main.Extension()
            ext.account = "feishu:12"
            ext.backend = self.adapter

            # Normal group -> cmd 47 + readback cmd 5023, invalidates member cache
            res = agent_actions.execute(ext, "add_chat_members", {"chat": "31", "users": "2001,2002"}, "a1")
            self.assertEqual(calls[-2:], [47, 5023])
            added = res["items"][0]["added"]
            self.assertEqual(added["status"], "ok")
            self.assertEqual(added["added_ids"], ["2001", "2002"])
            self.assertEqual(added["unconfirmed_ids"], [])
            self.assertEqual(added["member_count"], 5)
            self.inbox.chat_members("31")
            self.assertEqual(member_pulls[0], 2, "add_chat_members must invalidate chat_members cache")

            # P1-2 regression: partial readback confirms ONLY 2001, reports 2002 unconfirmed (per-user results)
            readback_mode["confirmed"] = {"2001"}
            res_part = agent_actions.execute(ext, "add_chat_members", {"chat": "31", "users": "2001,2002"}, "a-part")
            part_added = res_part["items"][0]["added"]
            self.assertEqual(part_added["status"], "partial")
            self.assertEqual(part_added["added_ids"], ["2001"])
            self.assertEqual(part_added["unconfirmed_ids"], ["2002"])
            self.assertEqual([(r["id"], r["confirmed"]) for r in part_added["results"]],
                             [("2001", True), ("2002", False)])
            self.assertIn("已确认入群 1 人", res_part["text"])
            self.assertIn("未确认入群 1 人", res_part["text"])

            # P1-2 regression: zero confirmed on readback reports unconfirmed (never echoes requested IDs as added)
            readback_mode["confirmed"] = set()
            res_none = agent_actions.execute(ext, "add_chat_members", {"chat": "31", "users": "2001,2002"}, "a-none")
            none_added = res_none["items"][0]["added"]
            self.assertEqual(none_added["status"], "unconfirmed")
            self.assertEqual(none_added["added_ids"], [])
            self.assertEqual(none_added["unconfirmed_ids"], ["2001", "2002"])
            self.assertIn("未确认任何目标成员入群", res_none["text"])

            # P1-2 regression: readback failure after write raises uncertain and NEVER retries cmd 47
            readback_mode["confirmed"] = None
            readback_mode["fail"] = True
            writes_before = calls.count(47)
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.add_chat_members("31", ["2001"])
            self.assertEqual(ctx.exception.code, "uncertain")
            self.assertEqual(calls.count(47), writes_before + 1)
            readback_mode["fail"] = False

            # New-style topic group (type=GROUP, chatMode=THREAD_V2) -> cmd 47
            res_tg_new = self.inbox.add_chat_members("32", ["2003"])
            self.assertEqual(calls[-2:], [47, 5023])
            self.assertEqual(res_tg_new["added"]["method"], "chats.PutChatChatterRequest")

            # Legacy topic group (type=TOPIC_GROUP) -> cmd 1604
            res_tg_old = self.inbox.add_chat_members("33", ["2004"])
            self.assertEqual(calls[-2:], [1604, 5023])
            self.assertEqual(res_tg_old["added"]["method"], "topic_group.PutTopicGroupMemberRequest")

            # Group owner bypasses ONLY_OWNER and NEED_APPLY prechecks
            res_owner = self.inbox.add_chat_members("36", ["2005"])
            self.assertEqual(calls[-2:], [47, 5023])
            self.assertEqual(res_owner["added"]["added_ids"], ["2005"])

            # Prechecks block before sending any gateway write
            calls_before = len(calls)
            for chat, uids, msg in (
                ("34", ["2001"], "私聊不支持"),
                ("35", ["2001"], "仅群主和管理员"),
                ("37", ["2001"], "入群确认"),
                ("31", ["12"], "本人已在当前群中"),
                ("31", ["ou_abc"], "纯数字"),
            ):
                with self.subTest(chat=chat, uids=uids):
                    with self.assertRaisesRegex(ValueError, msg):
                        self.inbox.add_chat_members(chat, uids)
            self.assertEqual(len(calls), calls_before, "blocked add_chat_members must not hit gateway")

        # P1-2 regression: serialized cmd 47 with status=0 and EMPTY payload MUST return uncertain (NO retry, NO false success)
        empty_payload_attempts = [0]

        def post_empty_payload(packet):
            empty_payload_attempts[0] += 1
            return self.U.P.Packet(cmd=47, status=0, payload=b"").SerializeToString()

        with patch.object(self, "api", side_effect=api_chats), patch.object(self, "_gateway_post", side_effect=post_empty_payload):
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.add_chat_members("31", ["2001", "2002"])
            self.assertEqual(ctx.exception.code, "uncertain")
            self.assertEqual(empty_payload_attempts[0], 1)

        # Empty HTTP body / timeout -> uncertain with NO automatic retry
        attempts = [0]

        def post_empty(packet):
            attempts[0] += 1
            return b""

        with patch.object(self, "api", side_effect=api_chats), patch.object(self, "_gateway_post", side_effect=post_empty):
            with self.assertRaises(peer.Error) as ctx:
                self.inbox.add_chat_members("31", ["2001"])
            self.assertEqual(ctx.exception.code, "uncertain")
            self.assertEqual(attempts[0], 1)
