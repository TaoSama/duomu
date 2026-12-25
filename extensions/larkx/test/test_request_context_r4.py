"""Regression cases for recall, topic ownership and push handoff."""
from concurrent.futures import ThreadPoolExecutor
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

import test_recall_cache
from test_adapter import U, protobuf_to_dict, richtext
import test_request_context
from main import Extension


@unittest.skipUnless(test_recall_cache.UPSTREAM, "LARKX_UPSTREAM not set")
class RecallCommitTests(unittest.TestCase):
    setUp = test_recall_cache.HistoryTest.setUp
    raw = test_recall_cache.HistoryTest.raw
    render = test_recall_cache.HistoryTest.render

    def push(self, mid, **fields):
        return dict(msg_id=mid, chat_id="31", from_id="19", msg_type=4, chat_type=1,
                    content_data={"text": "缓存原文"}, **fields)

    def test_recall_during_render_blocks_original_cache_write(self):
        started, release = threading.Event(), threading.Event()
        describe = self.adapter.describe_message

        def delayed(msg, *args, **kwargs):
            started.set()
            if not release.wait(3):
                raise TimeoutError("render was not released")
            return describe(msg, *args, **kwargs)

        self.adapter.describe_message = delayed
        with ThreadPoolExecutor() as pool:
            original = pool.submit(self.adapter.normalize, self.push("91"))
            try:
                self.assertTrue(started.wait(2))
                self.adapter.normalize(self.push("91", is_no_trace_removed=True))
            finally:
                release.set()
            self.assertIsNone(original.result(timeout=2))
        self.assertIsNone(self.adapter.recall_cache.get("12", "91"))

    def test_parent_recall_cannot_overtake_child_commit(self):
        delivered = []
        self.adapter.normalize(self.push("91"))
        started, release = threading.Event(), threading.Event()
        remember = self.adapter._remember

        def delayed(mid, *args, **kwargs):
            if mid == "92":
                started.set()
                if not release.wait(3):
                    raise TimeoutError("commit was not released")
            return remember(mid, *args, **kwargs)

        self.adapter._remember = delayed
        with ThreadPoolExecutor() as pool:
            child = pool.submit(self.adapter.normalize, self.push("92", parent_id="91"), _on_message=delivered.append)
            try:
                self.assertTrue(started.wait(2))
                recall_started = threading.Event()
                recall_finished = threading.Event()

                def recall_parent():
                    recall_started.set()
                    self.adapter.normalize(self.push("91", is_no_trace_removed=True), _on_message=delivered.append)
                    recall_finished.set()

                recall = pool.submit(recall_parent)
                self.assertTrue(recall_started.wait(2))
                self.assertFalse(recall_finished.wait(0.1))
            finally:
                release.set()
            child.result(timeout=2)
            recall.result(timeout=2)
        self.assertEqual([m["id"] for m in delivered], ["92", "91"])
        self.assertEqual(delivered[0]["quote"], "缓存原文")

    def test_known_recall_blocks_missing_parent_lookup(self):
        parent = self.raw("91", "旧正文")
        self.adapter.client.api.return_value = {"messages": {"91": parent}}
        self.adapter.user_name = lambda uid, chat: "甲"
        self.adapter._forget_recalled("31", "91", no_trace=True)
        row = self.render(self.raw("92", parentId="91"))
        self.assertNotIn("reply_quote", row)
        self.assertFalse(any(c.args[0] == "messages.PullMessagesByIdsRequest"
                             for c in self.adapter.client.api.call_args_list))

    def test_no_trace_upgrade_invalidates_and_sanitizes_old_pages(self):
        hist = self.adapter.history
        self.render(self.raw("91"))
        deleted = self.raw("91", "", status=U.L.entities.Message.DELETED)
        window = hist._render("31", [deleted])
        self.assertIn("original", window[0][1]["view"])
        hist.cache[("31", "")] = (float("inf"), window, False, {})
        hist.older_previews[("31", "90", "")] = (float("inf"), window, False, {})
        self.render({**deleted, "isNoTraceRemoved": True})
        self.assertFalse(hist.cache)
        self.assertFalse(hist.older_previews)
        hist._read = Mock(return_value=(window, False, {}))
        for before in ("", "90"):
            with self.subTest(before=before):
                self.assertNotIn("original", hist.page("31", before)[0][0]["view"])


class ContextPushTests(unittest.TestCase):
    setUp = test_request_context.RequestContextTests.setUp
    msg = test_request_context.RequestContextTests.msg

    def test_comments_reject_explicit_conflicts_for_quote_context_and_media(self):
        self.adapter.native_inbox.comments = lambda *args: [
            {"id": "92", "chat_id": "31", "root_id": "88", "thread_id": "79", "text": "其他根帖"},
            {"id": "91", "chat_id": "31", "root_id": "77", "thread_id": "89", "text": "其他线程",
             "view": {"nodes": [{"kind": "image", "key": "other-image"}]}},
            {"id": "90", "chat_id": "31", "root_id": "77", "thread_id": "79", "text": "同一话题"},
        ]
        out = self.adapter.normalize(self.msg("请分析"))
        self.assertNotIn("quote", out)
        self.assertEqual([row["id"] for row in out["context"]], ["90"])
        self.assertNotIn("media_refs", out)

    def test_native_comments_keep_only_rows_from_the_requested_topic(self):
        original = self.adapter.client
        self.adapter._set_client(original, "u_me")
        self.adapter.user_pictures = lambda chat, ids: {}
        self.adapter.cache_chat_profiles = Mock()
        self.adapter.native_inbox.enrich_reactions = Mock()

        def raw(mid, root, tid):
            return {"id": mid, "chatId": "31", "fromId": "u_a", "type": 4,
                    "rootId": root, "threadId": tid,
                    "content": U.L.entities.TextContent(text="消息 " + mid).SerializeToString()}

        def api(method, params):
            if method == "thread.PullThreadsByIDsRequest":
                return {"threads": {"79": {"id": "79", "rootMessageId": "77", "channelId": "31"}},
                        "rootMessages": {"77": raw("77", "77", "79")},
                        "lastReplyMessages": {"91": raw("91", "77", "79"), "92": raw("92", "88", "89"),
                                              "90": raw("90", "77", "89")}}
            return {}

        original.api = api
        self.adapter.chatters = lambda chat: {}
        out = self.adapter.normalize(self.msg("请分析"))
        self.assertNotIn("quote", out)
        self.assertEqual([row["id"] for row in out["context"]], ["77", "91"])

    def test_push_queue_time_counts_against_context_deadline(self):
        self.adapter.history.recent = Mock(return_value=[{"id": "90", "text": "旧记录"}])
        msg = self.msg("请分析", root="0", parent="0", tid="0")
        delivered, done = [], threading.Event()

        def receive(out):
            delivered.append(out)
            done.set()

        self.adapter._deliver_push(msg, receive, time.monotonic() - 3)
        self.assertTrue(done.wait(2))
        self.adapter.history.recent.assert_not_called()
        self.assertNotIn("context", delivered[0])

    def test_sync_normal_and_request_fallback_only_read_cached_emojis(self):
        self.adapter.emojis = Mock(return_value={})
        self.adapter.other_trigger_enabled = True
        self.adapter.other_trigger = "/aiq"
        self.adapter._request_pool.shutdown()
        delivered = []
        for mid, text in [("90", "普通消息"), ("91", "/aiq 帮忙")]:
            rich = richtext.build(U.L, text)
            emoji = rich.elements.dictionary["emoji"]
            emoji.tag = U.L.entities.RichTextElement.EMOTION
            emoji.property = U.L.entities.RichTextElement.EmotionProperty(key="SMILE").SerializeToString()
            rich.elementIds.append("emoji")
            msg = dict(self.msg(text, mid=mid, root="0", parent="0", tid="0", request=False),
                       from_id="u_a", chat_type=U.L.entities.Message.P2P,
                       content_data={"richText": protobuf_to_dict(rich)})
            self.adapter._deliver_push(msg, delivered.append, time.monotonic())
        self.assertEqual([out["id"] for out in delivered], ["90", "91"])
        self.adapter.emojis.assert_not_called()


class ListenerHandoffTests(unittest.TestCase):
    def test_listener_drains_before_old_callback_is_closed(self):
        ext = Extension()
        old_stop = ext.stop
        ext.peer = SimpleNamespace(call=Mock(), notify=Mock())
        ext.backend = SimpleNamespace(stop=lambda: ext._received({"id": "91"}, old_stop), listen=Mock())
        ext._signed_in("same account")
        ext.peer.call.assert_called_once_with("channel.receive", {"contribution": "larkx", "message": {"id": "91"}})
        self.assertTrue(old_stop.is_set())

    def test_shutdown_waits_for_inflight_delivery_to_hub(self):
        fixture = ContextPushTests()
        fixture.setUp()
        adapter = fixture.adapter
        started, release = threading.Event(), threading.Event()
        ext = Extension()
        ext.backend = adapter
        ext.peer = SimpleNamespace(call=Mock())
        old = ext.stop

        def blocked_history(chat):
            started.set()
            release.wait(3)
            return [{"id": "90", "text": "回源记录"}]

        adapter.history.recent = blocked_history
        msg = fixture.msg("请分析", root="0", parent="0", tid="0")
        try:
            adapter._deliver_push(msg, lambda m: ext._received(m, old), time.monotonic())
            self.assertTrue(started.wait(2))
            ext.shutdown()
            self.assertTrue(old.is_set())
            ext.peer.call.assert_called_once()
            out = ext.peer.call.call_args.args[1]["message"]
            self.assertEqual(out["id"], msg["msg_id"])
            self.assertNotIn("context", out)
        finally:
            release.set()

    def test_main_stops_backend_before_closing_protocol_output(self):
        import main

        ext, output = Mock(), Mock()
        calls = Mock()
        calls.attach_mock(ext.peer.serve, "serve")
        calls.attach_mock(ext.shutdown, "shutdown")
        calls.attach_mock(output.close, "close")
        with patch.object(main, "Extension", return_value=ext), patch.object(main, "_isolate_protocol_stdout", return_value=output):
            main.main()
        self.assertEqual([c[0] for c in calls.mock_calls], ["serve", "shutdown", "close"])
