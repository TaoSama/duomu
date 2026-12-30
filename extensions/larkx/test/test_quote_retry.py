"""Bounded recovery of chosen replies, independent of the context window."""
import threading
import time
import unittest
from unittest.mock import Mock, patch

import requests

import test_request_context
from test_adapter import U
from lark_inbox import GatewayStatusError


class QuoteRetryTests(unittest.TestCase):
    msg = test_request_context.RequestContextTests.msg

    def setUp(self):
        test_request_context.RequestContextTests.setUp(self)
        self.adapter.chatters = lambda chat: {}
        self.adapter.history.recent = Mock(return_value=[])
        self.adapter.history.render_rows = Mock(return_value=[{"id": "92", "text": "sample"}])
        self.raw = dict(self.msg("summary", root="0", tid="0"), chat_type=U.L.entities.Message.P2P)
        self.parent = {"id": "92", "chatId": "31", "type": U.L.entities.Message.TEXT}

    def test_retry_once(self):
        for i, first in enumerate((TimeoutError(), ValueError(), {})):
            with self.subTest(first=first):
                read = self.adapter.native_inbox.quote_message = Mock(side_effect=[first, self.parent])
                out = self.adapter.normalize(dict(self.raw, msg_id=str(100 + i)))
                self.assertEqual(out.get("quote"), "sample")
                self.assertEqual(read.call_count, 2)

    def test_empty_history_row_gets_one_direct_read(self):
        self.adapter.history.recent.return_value = [{"id": "92", "text": ""}]
        read = self.adapter.native_inbox.quote_message = Mock(return_value=self.parent)
        out = self.adapter.normalize(self.raw)
        read.assert_called_once_with("31", "92")
        self.assertEqual(out["quote"], "sample")

    def test_unreadable_keeps_id(self):
        read = self.adapter.native_inbox.quote_message = Mock(side_effect=OSError())
        out = self.adapter.normalize(self.raw)
        self.assertEqual(read.call_count, 2)
        self.assertEqual(out["quoted_id"], "92")
        self.assertNotIn("quote", out)

    def test_rate_limited_quote_is_not_retried(self):
        response = requests.Response()
        response.status_code = 429
        for i, error in enumerate((GatewayStatusError(429), requests.HTTPError(response=response))):
            with self.subTest(error=type(error).__name__):
                read = self.adapter.native_inbox.quote_message = Mock(side_effect=[error, self.parent])
                out = self.adapter.normalize(dict(self.raw, msg_id=str(100 + i)))
                read.assert_called_once_with("31", "92")
                self.assertEqual(out["quoted_id"], "92")
                self.assertNotIn("quote", out)

    def test_late_push_reads_only_the_parent(self):
        read = self.adapter.native_inbox.quote_message = Mock(return_value=self.parent)
        delivered, done = [], threading.Event()

        def receive(out):
            delivered.append(out)
            done.set()

        self.adapter._deliver_push(self.raw, receive, time.monotonic() - 20)
        self.assertTrue(done.wait(2))
        self.adapter.history.recent.assert_not_called()
        read.assert_called_once_with("31", "92")
        self.assertTrue(delivered[0]["context_unavailable"])
        self.assertEqual(delivered[0]["quote"], "sample")

    def test_late_cache_hit_needs_no_lookup(self):
        self.adapter._remember("92", "", "cached")
        read = self.adapter.native_inbox.quote_message = Mock()
        out = self.adapter.normalize(self.raw, deadline=time.monotonic() - 20)
        self.assertEqual(out["quote"], "cached")
        self.adapter.history.recent.assert_not_called()
        read.assert_not_called()

    def test_slow_retry_does_not_block_an_unquoted_push(self):
        started, release, done = threading.Event(), threading.Event(), threading.Event()
        delivered = []

        def slow_read(*args):
            started.set()
            release.wait(3)
            return self.parent

        def receive(out):
            delivered.append(out)
            done.set()

        self.adapter.native_inbox.quote_message = slow_read
        try:
            with patch("request_context.QUOTE_RETRY_TIMEOUT", 0.1):
                self.adapter._deliver_push(self.raw, receive, time.monotonic() - 20)
                self.assertTrue(started.wait(2))
                normal = dict(self.raw, msg_id="94", parent_id="0")
                other = []
                self.adapter._deliver_push(normal, other.append, time.monotonic() - 20)
                self.assertEqual(other[0]["id"], "94")
                self.assertTrue(done.wait(1))
                self.assertEqual(delivered[0]["quoted_id"], "92")
                self.assertNotIn("quote", delivered[0])
        finally:
            release.set()
