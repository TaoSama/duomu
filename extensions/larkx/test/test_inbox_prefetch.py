"""Reading a chat ahead of its opening leaves nothing on this computer; opening it does what it always did."""
import sys
import threading
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import recall_cache  # noqa: E402
import test_recall_cache  # noqa: E402

CHAT = "31"
TEXT = "预读到的原文"
REPLY = "预读到的话题回复"
METHOD = "connector.inbox.recent"


class FakeFeishu:
    """One chat with two messages, the first of them starting a topic with one reply."""

    def __init__(self, U):
        self.text = lambda value: U.L.entities.TextContent(text=value).SerializeToString()
        self.root = U.L.entities.Message.THREAD_ROOT_MESSAGE
        self.reads = 0
        self.gate = None

    def raw(self, mid, value, **fields):
        return dict(id=mid, chatId=CHAT, fromId="19", type=4, createTime=1796112000 + int(mid),
                    content=self.text(value), **fields)

    def api(self, method, params):
        if method == "chats.PullChatsByIdsRequest":
            return {"chats": {CHAT: {"id": CHAT, "lastVisibleMessagePosition": 2, "lastMessagePosition": 2,
                                     "firstChatMessagePosition": 1}}}
        if method == "messages.PullMessagesByPositionsRequest":
            self.reads += 1
            if self.gate:
                self.started.set()
                self.gate.wait(5)
            return {"messages": {"1": self.raw("80", TEXT, threadId="500", threadMessageType=self.root),
                                 "2": self.raw("81", TEXT + "二")}}
        if method == "thread.PullThreadsByIDsRequest":
            root = self.raw("80", TEXT, threadId="500", threadMessageType=self.root)
            reply = self.raw("82", REPLY, threadId="500", rootId="80")
            return {"threads": {"500": {"id": "500", "channelId": CHAT, "rootMessageId": "80", "replyCount": 1}},
                    "threadMessages": {"500": {"rootMessage": root, "lastMessages": [reply]}}}
        return {}


@unittest.skipUnless(test_recall_cache.UPSTREAM, "LARKX_UPSTREAM not set")
class PrefetchTest(unittest.TestCase):
    def setUp(self):
        import main
        test_recall_cache.HistoryTest.setUp(self)
        self.data = Path(self.adapter.recall_cache.db.execute("PRAGMA database_list").fetchone()[2]).parent
        self.feishu = FakeFeishu(self.U)
        self.adapter.client = SimpleNamespace(api=self.feishu.api)
        self.adapter.emojis = lambda: {}
        self.ext = main.Extension()
        self.ext.data, self.ext.backend, self.ext.account = str(self.data), self.adapter, "示例账号"
        self.ext.loaded.set()

    def files(self):
        return {str(path.relative_to(self.data)): path.read_bytes()
                for path in sorted(self.data.rglob("*")) if path.is_file() and "__pycache__" not in path.parts}

    def saved(self):
        return {row[0] for row in self.adapter.recall_cache.db.execute("SELECT id FROM seen")}

    def read(self, **params):
        return self.ext.handle(METHOD, {"chat_id": CHAT, **params})

    def test_reading_ahead_writes_nothing_whether_or_not_recalled_messages_are_shown(self):
        for shown in (True, False):
            self.adapter.show_recalled = shown
            for lang in ("", "zh"):
                before = self.files()
                messages = self.read(prefetch=True, lang=lang)["messages"]
                self.assertIn(TEXT, [m["text"] for m in messages])
                self.assertEqual(self.files(), before)
        self.assertEqual(self.saved(), set())
        for name, content in self.files().items():
            self.assertNotIn(TEXT.encode(), content, name)

    def test_the_same_read_for_an_opening_writes_as_before(self):
        messages = self.read()["messages"]
        self.assertEqual(self.saved(), {m["id"] for m in messages})
        self.assertEqual(self.saved(), {"80", "81", "82"}, "the topic's reply too")
        self.assertIn(TEXT, self.adapter.recall_cache.get("12", "80")["nodes"][0]["text"])

    def test_opening_right_after_reading_ahead_saves_what_it_shows(self):
        self.read(prefetch=True)
        self.assertEqual(self.saved(), set())
        messages = self.read()["messages"]
        self.assertEqual(self.feishu.reads, 1, "the window read ahead is used")
        self.assertEqual(self.saved(), {m["id"] for m in messages})
        self.assertFalse(self.adapter.history.unkept)

    def test_opening_while_reading_ahead_saves_too(self):
        self.feishu.started, self.feishu.gate = threading.Event(), threading.Event()
        ahead = threading.Thread(target=self.read, kwargs={"prefetch": True})
        ahead.start()
        self.assertTrue(self.feishu.started.wait(5))
        opened = threading.Thread(target=self.read)
        opened.start()
        opened.join(0.1)
        self.assertTrue(opened.is_alive())
        self.feishu.gate.set()
        ahead.join(5)
        opened.join(5)
        self.assertEqual(self.feishu.reads, 1)
        self.assertGreaterEqual(self.saved(), {"80", "81"})

    def test_a_message_recalled_before_the_opening_is_not_saved(self):
        self.read(prefetch=True)
        with patch.object(self.adapter, "is_known_recalled", lambda chat, mid: mid == "80"):
            self.read()
        self.assertNotIn("80", self.saved())
        self.assertIn("81", self.saved())

    def test_an_older_window_read_ahead_is_not_saved_over_a_newer_one(self):
        self.read(prefetch=True)
        self.adapter.history.invalidate(CHAT)
        with patch.object(self.adapter.recall_cache, "put") as put:
            self.read()
            self.read()
        self.assertEqual(sorted(call.args[1] for call in put.call_args_list), ["80", "81", "82"])

    def test_originals_are_let_go_with_their_window(self):
        history = self.adapter.history
        for gone in (lambda: history.invalidate(CHAT), lambda: history.cache.update(
                {key: (0, *record[1:]) for key, record in history.cache.items()})):
            self.read(prefetch=True)
            self.assertEqual(list(history.unkept), [(CHAT, "")])
            gone()
            history.page("32")  # any other read
            self.assertNotIn((CHAT, ""), history.unkept)
            history.invalidate(CHAT)
        self.assertEqual(self.saved(), set())

    def test_what_fails_while_reading_ahead_is_logged_without_the_chat(self):
        import io
        import logging
        import peer
        from read_ahead import LogFilter
        out = io.StringIO()
        handler = logging.StreamHandler(out)
        handler.addFilter(LogFilter())
        root = logging.getLogger()
        root.addHandler(handler)
        self.addCleanup(root.removeHandler, handler)
        api = self.feishu.api

        def failing(method, params):
            if method in ("reactions.PullReactionsRequest", "thread.PullThreadsByIDsRequest"):
                raise ValueError("bad answer: " + TEXT)
            return api(method, params)
        self.adapter.client.api = failing
        self.read(prefetch=True)
        self.assertIn("reading ahead: lark_inbox:", out.getvalue())
        self.assertIn("reading ahead: history:", out.getvalue())
        self.assertIn("ValueError", out.getvalue())
        self.assertNotIn(TEXT, out.getvalue())
        self.assertNotIn(" %s:" % CHAT, out.getvalue())
        self.adapter.native_inbox.invalidate(CHAT)  # a failure stands for a second
        self.read()
        self.assertIn("reactions in %s: bad answer" % CHAT, out.getvalue(), "an opening logs as before")

        self.adapter.history.invalidate(CHAT)
        self.adapter.chats_now = Mock(side_effect=ValueError("bad answer: " + TEXT))
        with self.assertRaises(peer.Error) as caught:
            self.read(prefetch=True)
        self.assertEqual((caught.exception.code, caught.exception.message), ("internal", "ValueError"))

    def test_a_limit_on_part_of_a_read_is_reported(self):
        import requests
        api = self.feishu.api
        client = self.U.client.LarkClient.__new__(self.U.client.LarkClient)
        client.auth = SimpleNamespace(region=self.U.region.get_region("feishu"), gateway_app_id="1", cookies={})
        self.adapter.native_inbox._recent_emoji = lambda: []

        def read(ahead, limited, answer):
            self.adapter.client.api = lambda method, params: (
                client.api(method, params) if method == limited else api(method, params))
            self.adapter.history.invalidate(CHAT)
            self.adapter.native_inbox.invalidate(CHAT)
            with patch("feishu_reads.post", return_value=answer):
                return self.read(prefetch=ahead)

        by_http = requests.Response()
        by_http.status_code = 429
        in_packet, fine = requests.Response(), requests.Response()
        in_packet.status_code = fine.status_code = 200
        in_packet._content = self.U.P.Packet(status=429).SerializeToString()
        fine._content = self.U.P.Packet().SerializeToString()
        # One is asked for in this thread, the other in the pool's.
        for method in ("reactions.PullReactionsRequest", "thread.PullThreadsByIDsRequest"):
            for ahead in (True, False):
                for answer in (by_http, in_packet):
                    result = read(ahead, method, answer)
                    self.assertIs(result.get("rate_limited"), True, (method, ahead, answer))
                    self.assertTrue(result["messages"], "what was read stands")
                self.assertNotIn("rate_limited", read(ahead, method, fine))

    def test_only_the_latest_window_is_read_ahead(self):
        import peer
        with self.assertRaises(peer.Error):
            self.read(prefetch=True, before="m:1")

    def test_the_running_program_says_it_can(self):
        import main
        ext = main.Extension()
        with patch.object(ext, "start"), patch.object(ext, "_flush_loop"):
            answer = ext.handle("initialize", {"protocol": main.PROTOCOL, "config": {},
                                               "extension": {"id": "larkx", "data_dir": str(self.data)}})
        self.assertIn("inbox_prefetch", answer["capabilities"])


if __name__ == "__main__":
    unittest.main()
