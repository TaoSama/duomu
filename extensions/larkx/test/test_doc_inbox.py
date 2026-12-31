"""Document protocol and action tests with fictional inputs and no network."""
import copy
import json
import logging
import pathlib
import sys
import tempfile
import threading
import time
import types
import unittest
from unittest.mock import patch

REAL_MONOTONIC = time.monotonic

sys.path.insert(0, str(pathlib.Path(__file__).parents[1] / "pkg" / "adapter"))

import doc_comments
import doc_feed
import doc_inbox
import doc_web_payload
import lark_ws
import main
import peer
from test_adapter import U

ACCOUNT = "feishu:1001"
MID = "7000000000000000012"
OTHER = "7000000000000000013"
FEED = "1002"
TOKEN = "example_doc"
SOURCE = {"account": ACCOUNT, "feed_id": FEED, "token": TOKEN, "type": 8}


class MockFeed:
    def __init__(self):
        self.unread = [MID, OTHER]
        self.calls = []
        self.read_only = set()
        self.self_chat = "1000"
        self.client = types.SimpleNamespace(_gateway_post=self.gateway_post)
        self.U = U
        self.gateway_failure = None
        self.feed_missing = False
        self.doc_feed = doc_feed.DocFeed(self)

    def emojis(self):
        return {"FROWN": ("皱眉", "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/emoji_frown.png")}

    def _personal_account(self, client):
        return self.personal_account() if client else ""

    def personal_account(self):
        return ACCOUNT

    def gateway_post(self, packet):
        from google.protobuf.json_format import MessageToDict
        outer = packet
        methods = {1000: "feed.PullFeedCardsRequest", 14005: "docs.PullDocFeedsByIdsRequest",
                   14014: "docs.PutReadDocMessagesRequest"}
        method = methods[outer.cmd]
        _, request, response = U.gateway.resolve_cmd(method)
        params = MessageToDict(request.FromString(outer.payload), use_integers_for_enums=True)
        if self.gateway_failure == method:
            self.calls.append((method, params))
            return U.P.Packet(status=429).SerializeToString()
        raw = self.api(method, params)
        return U.P.Packet(cmd=outer.cmd, payload=U.gateway.request_from_dict(response, raw).SerializeToString()).SerializeToString()

    def user_name(self, user, chat):
        return "示例作者"

    def user_pictures(self, chat, users):
        return {uid: "https://images.feishucdn.com/fixture.png" for uid in users}

    def api(self, method, params):
        self.calls.append((method, copy.deepcopy(params)))
        feed = {"id": FEED, "token": TOKEN, "type": 8, "title": "示例文档",
                "unreadMessageIds": list(self.unread), "lastMessageId": MID}
        msg = {"type": 2, "id": MID, "docFeedId": FEED, "content": "示例评论", "fromId": "1009", "isAtMe": True}
        if method == "feed.PullFeedCardsRequest":
            return {"docFeeds": {FEED: feed}, "docMessages": {MID: msg},
                    "nextCursor": 7000000000000000014 if not params.get("cursor") else 0, "userId": "1001"}
        if method == "docs.PullDocFeedsByIdsRequest":
            missed = {OTHER: {**msg, "id": OTHER, "type": 3}}
            if self.feed_missing:
                return {"docFeeds": {}, "missedDocMessages": missed}
            return {"docFeeds": {FEED: feed}, "missedDocMessages": missed}
        if method == "docs.PutReadDocMessagesRequest":
            self.unread = [mid for mid in self.unread if mid not in params["messageIds"] or mid in self.read_only]
            return {}
        raise AssertionError(method)


class DocumentFeedTest(unittest.TestCase):
    def test_page_delivered_before_checkpoint_and_recovers_missing_ids(self):
        backend = MockFeed()
        events, checkpoints, state = [], [], {}

        def fail(event):
            events.append(event)
            return False

        def save(snapshot):
            checkpoints.append(copy.deepcopy(snapshot))

        backend.doc_feed.scan(fail, state, save, threading.Event())
        self.assertEqual(state, {})
        self.assertEqual(checkpoints, [])
        backend.doc_feed.scan(events.append, state, save, threading.Event())
        self.assertEqual({event["id"] for event in events}, {"doc:" + MID, "doc:" + OTHER})
        self.assertTrue(all(event["at_me"] for event in events))
        self.assertTrue(all(event["chat_id"] == doc_feed.document_chat(SOURCE) for event in events))
        pages = [params for method, params in backend.calls if method == "feed.PullFeedCardsRequest"]
        self.assertEqual({params["pullFeedType"] for params in pages}, {2, 3})
        self.assertEqual({params["businessType"] for params in pages}, {2})
        self.assertIn("7000000000000000014", [params.get("cursor") for params in pages])
        self.assertTrue(checkpoints[-1][ACCOUNT + ":done"]["complete"])

    def test_delivered_notice_keeps_sender_picture_and_structured_mentions(self):
        backend = MockFeed()
        push = U.L.docs.PushDocFeedRequest()
        message = push.docMessages[MID]
        message.id, message.type, message.fromId, message.isAtMe = MID, 2, "1009", True
        rich = U.L.entities.RichText()
        element = U.L.entities.RichTextElement
        for mid, uid, name in (("a", "1001", "读者"), ("b", "1002", "@同事")):
            rich.elementIds.append(mid)
            rich.elements.dictionary[mid].tag = element.AT
            rich.elements.dictionary[mid].property = element.AtProperty(userId=uid, content=name).SerializeToString()
        rich.elementIds.append("c")
        rich.elements.dictionary["c"].tag = element.A
        link = "https://team.feishu.cn/docx/fixture"
        rich.elements.dictionary["c"].property = element.AnchorProperty(
            textContent="@发布手册", href=link).SerializeToString()
        rich.elementIds.append("d")
        rich.elements.dictionary["d"].tag = element.EMOTION
        rich.elements.dictionary["d"].property = element.EmotionProperty(key="FROWN").SerializeToString()
        message.richText.CopyFrom(rich)
        events = []
        backend.doc_feed.deliver(backend.client, ACCOUNT, {FEED: {"token": TOKEN, "type": 8}},
                                 {MID: U.decoders.protobuf_to_dict(message)}, events.append)
        event, = events
        self.assertEqual(event["sender_avatar"], "https://images.feishucdn.com/fixture.png")
        self.assertIn("读者", event["text"])
        self.assertEqual(event["doc"]["notice"]["parts"], [
            {"text": "读者", "mention": "self"},
            {"text": "@同事", "mention": "person"},
            {"text": "@发布手册", "url": link},
            {"text": "[皱眉]"},
        ])

    def test_delivery_indexes_unread_once_per_feed_and_batch(self):
        backend = MockFeed()
        alternate, unused = "1003", "1004"
        alternate_mid = "7000000000000000014"
        feeds = {FEED: {"token": TOKEN, "type": 8, "unreadMessageIds": [MID]},
                 alternate: {"token": "alternate", "type": 8, "unreadMessageIds": [alternate_mid]},
                 unused: {"token": "unused", "type": 8}}
        messages = {
            OTHER: {"id": OTHER, "docFeedId": FEED, "type": 2, "createTime": 3},
            alternate_mid: {"id": alternate_mid, "docFeedId": alternate, "type": 2, "createTime": 2},
            MID: {"id": MID, "docFeedId": FEED, "type": 2, "createTime": 1},
            "7000000000000000015": {"docFeedId": unused, "type": 0},
        }

        def deliver():
            events = []
            self.assertEqual(backend.doc_feed.deliver(backend.client, ACCOUNT, feeds, messages, events.append), 3)
            return [(notice["feed_id"], notice["id"], notice["unread"])
                    for notice in (event["doc"]["notice"] for event in events)]

        with patch.object(doc_feed, "_unread", wraps=doc_feed._unread) as unread:
            self.assertEqual(deliver(), [(FEED, MID, True), (alternate, alternate_mid, True), (FEED, OTHER, False)])
            self.assertEqual(unread.call_count, 2)
            self.assertEqual([call.args[0] for call in unread.call_args_list], [feeds[FEED], feeds[alternate]])
            feeds[FEED]["unreadMessageIds"] = [OTHER]
            del feeds[alternate]["unreadMessageIds"]
            self.assertEqual(deliver(), [(FEED, MID, False), (alternate, alternate_mid, False), (FEED, OTHER, True)])
            self.assertEqual(unread.call_count, 4)

    def test_incomplete_push_hydrates_source_and_filters_known_ids(self):
        backend = MockFeed()
        request = U.L.docs.PushDocFeedRequest(status=1)
        request.docFeed.id = FEED
        request.docFeed.lastMessageId = OTHER
        request.docFeed.docMessageIds.append("not_decimal")
        request.docFeed.unreadMessageIds.append(int(MID))
        event = request.docMessages[MID]
        event.id, event.type, event.content = MID, 2, "示例正文"
        got = []
        backend.doc_feed.push(request.SerializeToString(), got.append)
        self.assertEqual({item["id"] for item in got}, {"doc:" + MID, "doc:" + OTHER})
        self.assertTrue(all(item["doc"]["live"] for item in got))
        method, params = backend.calls[0]
        self.assertEqual(method, "docs.PullDocFeedsByIdsRequest")
        self.assertEqual(params["missedMessageIds"][FEED]["messageIds"], [MID, OTHER])
        backend.calls.clear()
        request.docFeed.type, request.docFeed.token = 8, TOKEN
        request.docFeed.ClearField("unreadMessageIds")
        backend.doc_feed.push(request.SerializeToString(), got.append)
        self.assertEqual(backend.calls, [])
        request.status = 4
        backend.unread = [OTHER]
        got.clear()
        backend.doc_feed.push(request.SerializeToString(), got.append)
        self.assertEqual({item["doc"]["notice"]["id"]: item["doc"]["notice"]["unread"] for item in got},
                         {MID: False, OTHER: True})
        self.assertEqual([method for method, _ in backend.calls], ["docs.PullDocFeedsByIdsRequest"])

    def test_read_push_missing_feed_falls_back_or_skips_at_info(self):
        backend = MockFeed()
        backend.feed_missing = True
        stream = lark_ws.PushStream(U, threading.Lock(), lambda: backend.client, lambda *args: None,
                                    backend.doc_feed.push)
        self.addCleanup(stream._pool.shutdown, wait=False)

        def build_push(status=4, *, feed_id=FEED, msg_feed_id="", source=True, mids=(MID,), unread=(), new_count=0):
            req = U.L.docs.PushDocFeedRequest(status=status)
            if feed_id:
                req.docFeed.id = feed_id
            if source:
                req.docFeed.type, req.docFeed.token, req.docFeed.title = 8, TOKEN, "示例文档"
            if new_count:
                req.docFeed.newMessageCount = new_count
            for uid in unread:
                req.docFeed.unreadMessageIds.append(int(uid))
            for mid in mids:
                msg = req.docMessages[mid]
                msg.id, msg.type, msg.content = mid, 2, "示例正文"
                if msg_feed_id:
                    msg.docFeedId = msg_feed_id
            return req.SerializeToString()

        # Complete status=4 (READ) pushes fall back without warning, preserving exact read/unread state.
        for label, payload, want in (
            ("all_read_feed_id", build_push(), {MID: False}),
            ("all_read_msg_feed_id", build_push(feed_id="", msg_feed_id=FEED), {MID: False}),
            ("mixed_read_complete_unread", build_push(mids=(MID, OTHER), unread=(OTHER,), new_count=1),
             {MID: False, OTHER: True}),
        ):
            with self.subTest(case=label):
                backend.calls.clear()
                got = []
                with self.assertLogs("larkx", level="INFO") as logs:
                    stream._push(lark_ws.CMD_PUSH_DOC_FEED, payload, None, got.append)
                self.assertEqual([method for method, _ in backend.calls], ["docs.PullDocFeedsByIdsRequest"])
                self.assertEqual({item["doc"]["notice"]["id"]: item["doc"]["notice"]["unread"] for item in got}, want)
                self.assertTrue(all(item["chat_id"] == doc_feed.document_chat(SOURCE) and item["doc"]["live"] for item in got))
                self.assertTrue(all(rec.levelno == logging.INFO for rec in logs.records))

        # Incomplete payloads (missing entities/source/id or omitted unread IDs) skip at INFO without clobbering unread.
        for label, payload, want_calls in (
            ("no_messages", build_push(mids=()), ["docs.PullDocFeedsByIdsRequest"]),
            ("no_source", build_push(source=False), ["docs.PullDocFeedsByIdsRequest"]),
            ("no_feed_id", build_push(feed_id=""), []),
            ("new_omitted_unread", build_push(status=1, new_count=1), ["docs.PullDocFeedsByIdsRequest"]),
            ("new_partial_unread", build_push(status=1, mids=(MID, OTHER), unread=(OTHER,), new_count=2),
             ["docs.PullDocFeedsByIdsRequest"]),
            ("read_omitted_unread", build_push(mids=(MID, OTHER), new_count=1), ["docs.PullDocFeedsByIdsRequest"]),
            ("read_partial_unread", build_push(mids=(MID, OTHER), unread=(OTHER,), new_count=2),
             ["docs.PullDocFeedsByIdsRequest"]),
        ):
            with self.subTest(case=label):
                backend.calls.clear()
                got = []
                with self.assertLogs("larkx", level="INFO") as logs:
                    stream._push(lark_ws.CMD_PUSH_DOC_FEED, payload, None, got.append)
                self.assertEqual(got, [])
                self.assertEqual([method for method, _ in backend.calls], want_calls)
                self.assertTrue(all(rec.levelno == logging.INFO for rec in logs.records))

        # Partial unread NEW push hydrates full unread IDs when refresh succeeds.
        backend.feed_missing = False
        backend.calls.clear()
        got = []
        backend.doc_feed.push(build_push(status=1, mids=(MID, OTHER), unread=(OTHER,), new_count=2), got.append)
        self.assertEqual([method for method, _ in backend.calls], ["docs.PullDocFeedsByIdsRequest"])
        self.assertEqual({item["doc"]["notice"]["id"]: item["doc"]["notice"]["unread"] for item in got},
                         {MID: True, OTHER: True})

        # Non-missing gateway errors still propagate rather than being swallowed.
        backend.gateway_failure = "docs.PullDocFeedsByIdsRequest"
        with self.assertRaises(peer.Error) as exc:
            backend.doc_feed.push(build_push(), lambda event: True)
        self.assertEqual(exc.exception.code, "unavailable")

    def test_retryable_gateway_failure_does_not_abort_other_stream_or_checkpoint_failed_page(self):
        backend = MockFeed()
        backend.gateway_failure = "docs.PullDocFeedsByIdsRequest"
        post = backend.client._gateway_post

        def recover_for_done(packet):
            outer = packet
            if outer.cmd == 1000 and U.L.feed.PullFeedCardsRequest.FromString(outer.payload).type == 2:
                backend.gateway_failure = None
            raw = post(packet)
            if U.P.Packet.FromString(raw).status:
                return U.P.Packet(status=503).SerializeToString()
            return raw

        backend.client._gateway_post = recover_for_done
        state = {}
        backend.doc_feed.scan(lambda event: True, state, lambda snapshot: None, threading.Event())
        self.assertNotIn(ACCOUNT + ":inbox", state)
        self.assertTrue(state[ACCOUNT + ":done"]["complete"])
        backend.client._gateway_post = lambda packet: U.P.Packet(cmd=14005).SerializeToString()
        with self.assertRaises(peer.Error) as exc:
            backend.doc_feed.refresh(backend.client, FEED)
        self.assertEqual(exc.exception.code, "unavailable")

    def test_stale_cursor_restarts_once_without_committing_a_failed_page(self):
        backend = MockFeed()
        key = ACCOUNT + ":inbox"
        for fail_head in (False, True):
            with self.subTest(fail_head=fail_head):
                checkpoint = {"cursor": "7000000000000000020", "remaining": 3}
                state, saved, attempts, events = {key: checkpoint}, [], [], []

                def page(client, feed_type, cursor):
                    attempts.append(cursor)
                    if cursor or fail_head:
                        raise peer.Error("unavailable", "示例网关错误")
                    return {}, {}, "7000000000000000021"

                with patch.object(backend.doc_feed, "_page", side_effect=page), patch.object(
                        backend.doc_feed, "deliver", side_effect=lambda *args: events.append("delivered")):
                    with self.assertRaises(peer.Error):
                        backend.doc_feed._scan_stream(backend.client, ACCOUNT, "inbox", 1, None,
                                                       state, saved.append, threading.Event())
                if fail_head:
                    self.assertEqual(attempts, [checkpoint["cursor"], ""])
                    self.assertEqual(state[key], checkpoint)
                    self.assertEqual(saved, [])
                else:
                    self.assertEqual(attempts, [checkpoint["cursor"], "", "7000000000000000021"])
                    self.assertEqual(events, ["delivered"])
                    self.assertEqual(len(saved), 1)
                    self.assertEqual(state[key]["cursor"], "7000000000000000021")

    def test_batch_read_checks_gateway_and_reconciles_only_requested_ids(self):
        backend = MockFeed()
        method = "docs.PutReadDocMessagesRequest"
        cmd, request, _ = U.gateway.resolve_cmd(method)
        self.assertEqual(cmd, 14014)
        self.assertEqual([(field.camelcase_name, field.number, field.type, field.label) for field in request.DESCRIPTOR.fields],
                         [("messageIds", 1, 3, 3), ("token", 2, 9, 1), ("type", 3, 14, 1)])

        def writes():
            return [params for name, params in backend.calls if name == method]

        third = "7000000000000000014"
        backend.unread.append(third)
        self.assertEqual(backend.doc_feed.mark_read(SOURCE, [OTHER, MID, OTHER], backend.client), {"status": "read"})
        self.assertEqual(writes(), [{"messageIds": [MID, OTHER], "token": TOKEN, "type": 8}])
        self.assertEqual(backend.unread, [third])
        self.assertEqual(backend.doc_feed.mark_read(SOURCE, [MID, OTHER], backend.client), {"status": "read"})
        self.assertEqual(len(writes()), 1)
        self.assertEqual(backend.calls[-1], ("docs.PullDocFeedsByIdsRequest", {"docFeedIds": [FEED]}))

    def test_read_failure_keeps_unconfirmed_ids_retryable(self):
        backend = MockFeed()
        method = "docs.PutReadDocMessagesRequest"
        backend.gateway_failure = method
        with self.assertRaisesRegex(peer.Error, "状态 429"):
            backend.doc_feed.mark_read(SOURCE, [MID, OTHER], backend.client)
        self.assertEqual(backend.unread, [MID, OTHER])
        backend.gateway_failure = None
        backend.read_only.add(OTHER)
        with self.assertRaisesRegex(peer.Error, "暂未确认"):
            backend.doc_feed.mark_read(SOURCE, [MID, OTHER], backend.client)
        self.assertEqual(backend.unread, [OTHER])
        backend.read_only.clear()
        self.assertEqual(backend.doc_feed.mark_read(SOURCE, [MID, OTHER], backend.client), {"status": "read"})
        self.assertEqual(backend.unread, [])
        self.assertEqual([p["messageIds"] for name, p in backend.calls if name == method], [[MID, OTHER], [MID, OTHER], [OTHER]])

    def test_read_cannot_confirm_when_the_feed_omits_unread_ids(self):
        backend = MockFeed()
        feed = {"token": TOKEN, "type": 8, "newMessageCount": 2, "unreadMessageIds": [MID, OTHER]}
        incomplete = {**feed, "newMessageCount": 1, "unreadMessageIds": []}
        with patch.object(backend.doc_feed, "refresh", side_effect=[(feed, {}), (incomplete, {})]):
            with self.assertRaisesRegex(peer.Error, "未返回完整"):
                backend.doc_feed.mark_read(SOURCE, [MID, OTHER], backend.client)



class MockDocs:
    def __init__(self):
        self.identity = {"name": "示例账号", "can_reply": True, "can_resolve": True}
        self.calls = []
        self.uncertain = False

    def comment(self, token, cid, identity):
        return {"id": cid, "solved": False, "whole": False}

    def reply_result(self, token, cid, text, identity):
        self.calls.append((token, cid, text))
        if self.uncertain:
            raise peer.Error("uncertain", "未确认回复")
        return {"reply": {"id": "example_reply", "text": text}}


class DocumentActionTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.ext, self.backend, self.docs = main.Extension(), MockFeed(), MockDocs()
        self.ext.data = temp.name
        self.inbox = doc_inbox.DocumentInbox(self.ext, {})

    def test_replies_are_claimed_before_write_across_restart(self):
        request = {"action": "reply", "comment": "example_comment", "text": "示例回复", "ref": "example_ref"}

        def post(inbox, data=request):
            return inbox._comments(self.backend, ACCOUNT, self.docs, TOKEN, self.docs.identity, data)

        result = post(self.inbox)
        self.assertEqual(result, post(doc_inbox.DocumentInbox(self.ext, {})))
        self.assertEqual(self.docs.calls, [(TOKEN, "example_comment", "示例回复")])
        with self.assertRaisesRegex(peer.Error, "操作目标已变更"):
            post(self.inbox, {**request, "text": "变更正文"})
        self.docs.uncertain = True
        failed = {**request, "ref": "example_uncertain"}
        with self.assertRaisesRegex(peer.Error, "未确认"):
            post(self.inbox, failed)
        with self.assertRaisesRegex(peer.Error, "可能已经发出"):
            post(doc_inbox.DocumentInbox(self.ext, {}), failed)
        self.assertEqual(len(self.docs.calls), 2)

    def test_read_setting_defaults_to_on(self):
        request = {"action": "read_many", "source": SOURCE, "notices": [MID, OTHER]}
        for config in ({}, {"doc_read_back": None}, {"doc_read_back": True}):
            with self.subTest(config=config):
                backend = MockFeed()
                with tempfile.TemporaryDirectory() as data:
                    self.ext.data = data
                    inbox = doc_inbox.DocumentInbox(self.ext, config)
                    self.assertEqual(inbox.action(backend, request), {"status": "read"})
                self.assertEqual(backend.unread, [])

    def test_disabled_read_and_wrong_account_block_before_network(self):
        disabled = doc_inbox.DocumentInbox(self.ext, {"doc_read_back": False})
        with self.assertRaisesRegex(peer.Error, "未开启"):
            disabled.action(self.backend, {"action": "read_many", "source": SOURCE, "notices": [MID]})
        with self.assertRaisesRegex(peer.Error, "账号已变更"):
            self.inbox.action(self.backend, {"action": "read", "source": {**SOURCE, "account": "feishu:1009"}, "notice": MID})
        self.assertFalse(self.backend.calls)


class WebDocsContractTest(unittest.TestCase):
    def test_wrapped_display_names_become_reply_authors(self):
        users = {
            "reader-alias": {"uid": "reader", "display_name": {"value": "示例作者"}, "name": "备用名字"},
            "plain": {"display_name": "纯文本名字"},
            "nested": {"display_name": {"value": {"value": "嵌套名字"}}},
            "fallback": {"display_name": {"value": {"unknown": "无效"}}, "name": "备用名字"},
            "unknown": {"display_name": {"value": 42}},
        }
        reply_rows = [
            {"reply_id": f"reply-{i}", "user_id": user, "create_timestamp": 1712345678000 + i * 1000,
             "content": "正文"}
            for i, user in enumerate(("reader", "plain", "nested", "fallback", "unknown"))
        ]
        reply_rows[0]["content"] = (
            '<at type="0" token="reader-alias">读者</at> '
            '<at type="22" href="https://example.test/docx/reference">示例链接</at>'
        )
        public = {"entities": {"users": users}, "comments": {"thread": {
            "comment_id": "thread", "quote": "示例引文", "position": '{"blockID":"example_block"}',
            "is_whole": 0, "finish": 1, "comment_list": reply_rows,
        }}}
        private = {"users": users, "comments": {"thread": {
            "comment_id": "thread", "comment_list": [{"reply_id": "reply-0", "user_id": "reader"}],
        }}}
        thread, = doc_web_payload.threads(public, private, TOKEN, {"ids": {"reader"}})
        self.assertEqual((thread["title"], thread["quote"], thread["block"]),
                         ("示例引文", "示例引文", "example_block"))
        self.assertIs(thread["whole"], False)
        self.assertIs(thread["solved"], True)
        self.assertEqual([reply["author"] for reply in thread["replies"]],
                         ["示例作者", "纯文本名字", "嵌套名字", "备用名字", "文档成员"])
        self.assertEqual(thread["replies"][0], {
            "id": "reply-0", "author": "示例作者", "text": "@读者 示例链接", "at": 1712345678,
            "parts": [{"text": "@读者", "mention": "self"}, {"text": " "},
                      {"text": "示例链接", "url": "https://example.test/docx/reference", "mention": "link"}],
            "at_me": True, "mine": True,
        })


class DocumentURLTest(unittest.TestCase):
    def test_document_links_reject_raw_whitespace_and_controls(self):
        for char in (" ", "\t", "\n", "\x00", "\x7f", "\x9f", "\u00a0", "\ufeff"):
            with self.subTest(char=repr(char)):
                self.assertEqual(doc_comments._web_url(f"https://example.test/raw{char}path"), "")
        encoded = "https://example.test/encoded%20space"
        self.assertEqual(doc_comments._web_url(encoded), encoded)


class DocumentReconcileRetryTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.ext = main.Extension()
        self.ext.data = temp.name
        self.ext.account = "示例账号"
        self.ext.link = "up"
        self.backend = MockFeed()
        self.ext.backend = self.backend
        self.inbox = doc_inbox.DocumentInbox(self.ext, {})
        self.ext.documents = self.inbox

    def _wait_until(self, predicate, timeout=2.0):
        deadline = REAL_MONOTONIC() + timeout
        while REAL_MONOTONIC() < deadline:
            if predicate():
                return True
            time.sleep(0.01)
        return predicate()

    def test_reconcile_recovers_missed_notices_after_hub_unavailable_with_debounce(self):
        offline = [True]
        delivered = []
        scan_runs = []
        scan_done = threading.Event()
        orig_scan = self.backend.doc_feed.scan

        def tracked_scan(*args, **kwargs):
            scan_runs.append(1)
            try:
                return orig_scan(*args, **kwargs)
            finally:
                if len(scan_runs) >= 2:
                    scan_done.set()

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            if offline[0]:
                raise peer.Error("hub_unavailable", "restarting")
            delivered.append(params["message"])

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend.doc_feed, "scan", side_effect=tracked_scan):
            with self.assertLogs("larkx", level="INFO") as logs:
                self.inbox.reconcile(self.backend, self.ext.stop)
            self.assertTrue(any("hub_unavailable" in line for line in logs.output))
            self.assertEqual(delivered, [])
            self.assertEqual(self.inbox.checkpoints, {})
            self.assertEqual(len(scan_runs), 1)

            # While link is down or receiving only local ping, do not retry.
            offline[0] = False
            self.ext.link = "down"
            self.ext.handle("connector.status", {})
            self.ext.link = "up"
            self.ext.handle("ping", {})
            self.assertEqual(len(scan_runs), 1)
            self.assertEqual(delivered, [])

            # Hub recovers and sends a burst of RPCs: debounce to a single async retry that delivers missed notices.
            self.ext.handle("connector.status", {})
            self.ext.handle("channel.interest", {})
            self.ext.handle("connector.status", {})
            self.assertTrue(scan_done.wait(2.0), "missed notices were not retried after hub recovery")
            self.assertTrue(self._wait_until(lambda: {ev["id"] for ev in delivered} == {"doc:" + MID, "doc:" + OTHER}),
                            "hub recovery must deliver missed document notices")
            self.assertEqual(len(scan_runs), 2)
            self.assertTrue(all("live" not in ev["doc"] for ev in delivered),
                            "scan events must never carry live=True")
            self.assertTrue(self.inbox.checkpoints[ACCOUNT + ":done"]["complete"])

            # Subsequent RPCs after completion do not re-run reconcile.
            self.ext.handle("connector.status", {})
            self.ext.handle("channel.interest", {})
            self.assertEqual(len(scan_runs), 2)

    def test_reconcile_exponential_backoff_cap_and_stop_on_hub_rejection(self):
        # 1. Persistent Feishu gateway failure (429) after hub recovery must back off exponentially and hit a retry cap.
        fail_hub = ["hub_unavailable"]
        scan_times = []
        active = threading.Event()
        active.set()
        orig_scan = self.backend.doc_feed.scan
        clock = [100.0]

        def tracked_scan(*args, **kwargs):
            active.clear()
            scan_times.append(clock[0])
            try:
                return orig_scan(*args, **kwargs)
            finally:
                active.set()

        def call(method, params):
            if method == "channel.receive" and fail_hub[0]:
                raise peer.Error(fail_hub[0], "hub error")

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend.doc_feed, "scan", side_effect=tracked_scan), \
                patch.object(doc_inbox.time, "monotonic", side_effect=lambda: clock[0]):
            self.inbox.reconcile(self.backend, self.ext.stop)
            self.assertEqual(len(scan_times), 1)

            # Hub recovers, but Feishu starts failing with 429 for an entire simulated hour (RPC every 30s).
            fail_hub[0] = None
            self.backend.gateway_failure = "feed.PullFeedCardsRequest"
            for step in range(1, 121):
                clock[0] = 100.0 + step * 30.0
                before = len(scan_times)
                self.ext.handle("connector.status", {})
                # Wait briefly if a retry thread was started.
                self._wait_until(lambda b=before: len(scan_times) > b, timeout=0.05)
                self.assertTrue(active.wait(2.0))

            retry_times = scan_times[1:]
            self.assertGreaterEqual(len(retry_times), 4, "should retry several times with backoff")
            self.assertLessEqual(len(retry_times), 10,
                                 f"persistent Feishu errors over 1h must follow backoff + slow cadence (got {len(retry_times)} retries)")
            gaps = [b - a for a, b in zip(retry_times, retry_times[1:])]
            self.assertGreater(gaps[-1], gaps[0],
                               f"retry intervals must grow exponentially instead of flat 10s (gaps={gaps})")

            # 2. Non-retryable hub rejection (invalid_params) must stop rescanning immediately (no 1h retry loop).
            self.backend.gateway_failure = None
            fail_hub[0] = "hub_unavailable"
            clock[0] = 5000.0
            self.inbox.reconcile(self.backend, self.ext.stop)
            before_reject = len(scan_times)
            fail_hub[0] = "invalid_params"
            for step in range(1, 121):
                clock[0] = 5000.0 + step * 30.0
                self.ext.handle("connector.status", {})
                self._wait_until(lambda b=before_reject: len(scan_times) > b, timeout=0.05)
                self.assertTrue(active.wait(2.0))
            self.assertEqual(len(scan_times) - before_reject, 1,
                             "non-retryable hub rejection must not trigger repeated rescans")

            # 3. Timeout failure enforces backoff before retrying, and logout cancels pending retries.
            fail_hub[0] = "timeout"
            clock[0] = 10000.0
            self.inbox.reconcile(self.backend, self.ext.stop)
            after_timeout = len(scan_times)
            fail_hub[0] = None
            clock[0] = 10005.0
            self.ext.handle("connector.status", {})
            self.assertEqual(len(scan_times), after_timeout, "must wait backoff after timeout")
            clock[0] = 10010.5
            self.ext.handle("connector.status", {})
            self.assertTrue(self._wait_until(lambda: len(scan_times) == after_timeout + 1))
            self.assertTrue(active.wait(2.0))

            fail_hub[0] = "hub_unavailable"
            clock[0] = 11000.0
            self.inbox.reconcile(self.backend, self.ext.stop)
            after_logout_prep = len(scan_times)
            self.backend.logout = lambda: None
            self.ext.handle("connector.logout", {})
            self.ext.link = "up"
            fail_hub[0] = None
            clock[0] = 11030.0
            self.ext.handle("connector.status", {})
            self.assertEqual(len(scan_times), after_logout_prep, "logout must stop any pending reconcile retries")

    def test_reconnect_during_active_reconcile_runs_followup_scan_without_losing_comments(self):
        new_mid = "7000000000000000015"
        offline = [True]
        include_new = [False]
        delivered = []
        paused_once = [False]
        in_delivery = threading.Event()
        release_delivery = threading.Event()
        threads = []
        orig_api = self.backend.api
        orig_thread = doc_inbox.threading.Thread

        def tracked_thread(*args, **kwargs):
            t = orig_thread(*args, **kwargs)
            threads.append(t)
            return t

        def dynamic_api(method, params):
            res = orig_api(method, params)
            if include_new[0] and method == "feed.PullFeedCardsRequest" and params.get("type") == 1 and not params.get("cursor"):
                feed = res["docFeeds"][FEED]
                if new_mid not in feed["unreadMessageIds"]:
                    feed["unreadMessageIds"].append(new_mid)
                res["docMessages"][new_mid] = {
                    "type": 2, "id": new_mid, "docFeedId": FEED,
                    "content": "断线重连期间的新评论", "fromId": "1009", "isAtMe": True,
                }
            return res

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            if offline[0]:
                raise peer.Error("hub_unavailable", "restarting")
            if not paused_once[0]:
                paused_once[0] = True
                in_delivery.set()
                release_delivery.wait(2.0)
            delivered.append(params["message"]["id"])

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend, "api", side_effect=dynamic_api), \
                patch.object(doc_inbox.threading, "Thread", side_effect=tracked_thread):
            try:
                # Initial reconcile fails on hub_unavailable.
                self.inbox.reconcile(self.backend, self.ext.stop)
                self.assertEqual(delivered, [])

                # Hub recovers -> starts retry scan, fetches page 1 (without new_mid), and pauses mid-delivery holding scan_lock.
                offline[0] = False
                self.ext.handle("connector.status", {})
                self.assertTrue(in_delivery.wait(2.0), "retry scan should reach delivery while holding scan_lock")
                self.assertTrue(self.backend.doc_feed.scan_lock.locked())

                # While retry scan holds scan_lock, a new comment arrives and Feishu reconnects (linked("up") -> reconcile).
                include_new[0] = True
                reconnect_thread = orig_thread(target=self.inbox.reconcile, args=(self.backend, self.ext.stop))
                reconnect_thread.start()
                reconnect_thread.join(timeout=1.0)
                self.assertFalse(reconnect_thread.is_alive())

                # Release active scan -> follow-up scan must run automatically and deliver new_mid.
                release_delivery.set()
                self.assertTrue(self._wait_until(lambda: ("doc:" + new_mid) in delivered, timeout=2.0),
                                f"comment arriving during reconnect while reconcile held scan_lock was lost (delivered={delivered})")
                for t in list(threads):
                    t.join(timeout=2.0)
                    self.assertFalse(t.is_alive(), "background reconcile thread must finish before cleanup")
                self.assertIn("doc:" + MID, delivered)
                self.assertIn("doc:" + OTHER, delivered)
            finally:
                release_delivery.set()
                for t in list(threads):
                    t.join(timeout=2.0)

    def test_reconcile_retry_recovers_partial_page_without_duplicate_comment_reply(self):
        fail_other = [True]
        received_ids = []

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            mid = params["message"]["id"]
            if fail_other[0] and mid == "doc:" + OTHER:
                raise peer.Error("hub_unavailable", "restarting")
            received_ids.append(mid)

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        self.inbox.reconcile(self.backend, self.ext.stop)
        self.assertIn("doc:" + MID, received_ids)
        self.assertNotIn("doc:" + OTHER, received_ids)

        # Hub recovers -> retry delivers missed OTHER notice and completes checkpoints.
        fail_other[0] = False
        self.ext.handle("connector.status", {})
        self.assertTrue(self._wait_until(lambda: ("doc:" + OTHER) in received_ids and self.inbox.checkpoints.get(ACCOUNT + ":done", {}).get("complete")),
                        "hub recovery must deliver missed OTHER notice from partial page")

        # Comment reply ledger still guarantees at-most-once reply for the same ref.
        docs = MockDocs()
        req = {"action": "reply", "comment": "example_comment", "text": "示例回复", "ref": "reconcile_ref"}
        first = self.inbox._comments(self.backend, ACCOUNT, docs, TOKEN, docs.identity, req)
        second = self.inbox._comments(self.backend, ACCOUNT, docs, TOKEN, docs.identity, req)
        self.assertEqual(first, second)
        self.assertEqual(len(docs.calls), 1)

    def test_reconcile_recovers_after_30min_feishu_outage_and_stops_on_account_switch(self):
        fail_hub = [True]
        delivered = []
        scan_times = []
        threads = []
        orig_scan = self.backend.doc_feed.scan
        orig_thread = doc_inbox.threading.Thread
        clock = [100.0]

        def tracked_scan(*args, **kwargs):
            scan_times.append(clock[0])
            return orig_scan(*args, **kwargs)

        def tracked_thread(*args, **kwargs):
            t = orig_thread(*args, **kwargs)
            threads.append(t)
            return t

        def drain():
            while threads:
                threads.pop().join(timeout=2.0)

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            if fail_hub[0]:
                raise peer.Error("hub_unavailable", "restarting")
            delivered.append(params["message"]["id"])

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend.doc_feed, "scan", side_effect=tracked_scan), \
                patch.object(doc_inbox.threading, "Thread", side_effect=tracked_thread), \
                patch.object(doc_inbox.time, "monotonic", side_effect=lambda: clock[0]):
            # Initial reconcile fails during hub restart.
            self.inbox.reconcile(self.backend, self.ext.stop)
            self.assertEqual(delivered, [])

            # Hub recovers, but Feishu fails for 35 minutes without reconnecting (past the 8 fast retries).
            fail_hub[0] = False
            self.backend.gateway_failure = "feed.PullFeedCardsRequest"
            for step in range(1, 71):  # 35 minutes in 30s steps
                clock[0] = 100.0 + step * 30.0
                self.ext.handle("connector.status", {})
                drain()
            self.assertEqual(delivered, [])

            # Feishu recovers at 35 min (still no reconnect): slow 30-min cadence must eventually recover all notices.
            self.backend.gateway_failure = None
            for step in range(71, 141):  # up to 70 minutes
                clock[0] = 100.0 + step * 30.0
                self.ext.handle("connector.status", {})
                drain()
                if {"doc:" + MID, "doc:" + OTHER}.issubset(delivered):
                    break
            self.assertEqual(set(delivered), {"doc:" + MID, "doc:" + OTHER},
                             "missed notices must recover after 30+ min Feishu outage without reconnect")

            # Continuous 24h failure stays bounded (~55 scans: 8 fast + 47 every 30 min).
            self.inbox.checkpoints.clear()
            fail_hub[0] = True
            clock[0] = 10000.0
            self.inbox.reconcile(self.backend, self.ext.stop)
            start_24h = len(scan_times)
            fail_hub[0] = False
            self.backend.gateway_failure = "feed.PullFeedCardsRequest"
            for step in range(1, 2881):  # 24 hours in 30s steps
                clock[0] = 10000.0 + step * 30.0
                self.ext.handle("connector.status", {})
                drain()
            retries_24h = len(scan_times) - start_24h
            self.assertGreaterEqual(retries_24h, 50, f"expected slow retries over 24h, got {retries_24h}")
            self.assertLessEqual(retries_24h, 60, f"24h retries must stay bounded at 30m cadence, got {retries_24h}")

            # Switching to another account stops pending slow retries for the old account.
            before_switch = len(scan_times)
            self.backend.personal_account = lambda: "lark:9002"
            for step in range(1, 13):  # 2 hours in 10m steps
                clock[0] = 100000.0 + step * 600.0
                self.ext.handle("connector.status", {})
                drain()
            self.assertEqual(len(scan_times), before_switch,
                             "account switch must stop pending slow retries for old account")

    def test_reconcile_skips_single_rejected_notice_and_delivers_others(self):
        fail_hub = [True]
        delivered = []
        scan_runs = []
        threads = []
        orig_scan = self.backend.doc_feed.scan
        orig_thread = doc_inbox.threading.Thread
        clock = [100.0]

        def tracked_scan(*args, **kwargs):
            scan_runs.append(1)
            return orig_scan(*args, **kwargs)

        def tracked_thread(*args, **kwargs):
            t = orig_thread(*args, **kwargs)
            threads.append(t)
            return t

        def drain():
            while threads:
                threads.pop().join(timeout=2.0)

        def call(method, params):
            self.assertEqual(method, "channel.receive")
            if fail_hub[0]:
                raise peer.Error("hub_unavailable", "restarting")
            mid = params["message"]["id"]
            if mid == "doc:" + MID:
                raise peer.Error("invalid_params", "malformed notice")
            delivered.append(mid)

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend.doc_feed, "scan", side_effect=tracked_scan), \
                patch.object(doc_inbox.threading, "Thread", side_effect=tracked_thread), \
                patch.object(doc_inbox.time, "monotonic", side_effect=lambda: clock[0]):
            self.inbox.reconcile(self.backend, self.ext.stop)
            self.assertEqual(delivered, [])

            # Hub recovers: MID is rejected with invalid_params, but OTHER in the same scan must still be delivered.
            fail_hub[0] = False
            clock[0] = 130.0
            with self.assertLogs("larkx", level="INFO") as logs:
                self.ext.handle("connector.status", {})
                drain()
            self.assertEqual(set(delivered), {"doc:" + OTHER},
                             "rejecting one notice must skip only that notice and still deliver other notices")
            self.assertTrue(any("invalid_params" in line for line in logs.output))
            self.assertTrue(self.inbox.checkpoints[ACCOUNT + ":done"]["complete"])

            # Subsequent RPCs over 1 hour must not rescan.
            for step in range(1, 121):
                clock[0] = 130.0 + step * 30.0
                self.ext.handle("connector.status", {})
                drain()
            self.assertEqual(len(scan_runs), 2, "completed scan with skipped rejected notice must not keep rescanning")

    def test_reconcile_unexpected_error_respects_backoff(self):
        fail_hub = [True]
        scan_runs = []
        threads = []
        orig_scan = self.backend.doc_feed.scan
        orig_thread = doc_inbox.threading.Thread
        clock = [100.0]

        def failing_scan(*args, **kwargs):
            scan_runs.append(clock[0])
            if not fail_hub[0]:
                raise RuntimeError("unexpected decode bug")
            return orig_scan(*args, **kwargs)

        def tracked_thread(*args, **kwargs):
            t = orig_thread(*args, **kwargs)
            threads.append(t)
            return t

        def drain():
            while threads:
                threads.pop().join(timeout=2.0)

        def call(method, params):
            if method == "channel.receive" and fail_hub[0]:
                raise peer.Error("hub_unavailable", "restarting")

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *a, **kw: None, closed=threading.Event())
        with patch.object(self.backend.doc_feed, "scan", side_effect=failing_scan), \
                patch.object(doc_inbox.threading, "Thread", side_effect=tracked_thread), \
                patch.object(doc_inbox.time, "monotonic", side_effect=lambda: clock[0]):
            self.inbox.reconcile(self.backend, self.ext.stop)
            self.assertEqual(len(scan_runs), 1)

            fail_hub[0] = False
            for step in range(1, 121):  # 1 hour in 30s steps
                clock[0] = 100.0 + step * 30.0
                self.ext.handle("connector.status", {})
                drain()
            retries = len(scan_runs) - 1
            self.assertLessEqual(retries, 10,
                                 f"unexpected scan exceptions must count toward backoff instead of spinning (got {retries})")
