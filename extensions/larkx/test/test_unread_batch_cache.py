"""Regression test for s24#5: sharing account-level unread @ snapshot across batches."""

import collections
import os
import sys
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ADAPTER = os.path.join(os.path.dirname(HERE), "pkg", "adapter")
if ADAPTER not in sys.path:
    sys.path.insert(0, ADAPTER)

import lark_conversations  # noqa: E402


class FakeClient:
    def __init__(self):
        self.calls = []
        self.unread_at_ids = ["m1", "m2"]
        self.msg_map = {
            "m1": {"chatId": "101"},
            "m2": {"chatId": "102"},
        }

    def api(self, method, params):
        self.calls.append((method, params))
        if method == "messages.PullUnreadAtMessageIdsRequest":
            return {"messageIds": list(self.unread_at_ids)}
        if method == "messages.PullMessagesByIdsRequest":
            return {
                "messages": {
                    mid: self.msg_map[mid]
                    for mid in params.get("messageIds") or []
                    if mid in self.msg_map
                }
            }
        raise AssertionError(f"unexpected api call: {method}")


class FakeConvHarness(lark_conversations.FeishuConversations):
    def __init__(self, client, me="u1"):
        self._mu = threading.RLock()
        self.client = client
        self.me = me
        self.msg_chat = collections.OrderedDict()


class UnreadAtBatchCacheTest(unittest.TestCase):
    def test_at_chats_reused_across_consecutive_batches(self):
        client = FakeClient()
        conv = FakeConvHarness(client)

        first = conv.at_chats()
        second = conv.at_chats()
        third = conv.at_chats()

        self.assertEqual(first, {"101", "102"})
        self.assertEqual(second, {"101", "102"})
        self.assertEqual(third, {"101", "102"})

        at_calls = [m for m, _ in client.calls if m == "messages.PullUnreadAtMessageIdsRequest"]
        self.assertEqual(
            len(at_calls),
            1,
            f"expected PullUnreadAtMessageIdsRequest once across batch calls, got {len(at_calls)}",
        )

    def test_at_chats_invalidates_on_account_or_client_change(self):
        client1 = FakeClient()
        conv = FakeConvHarness(client1, me="u1")
        self.assertEqual(conv.at_chats(), {"101", "102"})

        # Switch signed-in account: must not serve previous account's snapshot.
        client1.unread_at_ids = ["m1"]
        conv.me = "u2"
        self.assertEqual(conv.at_chats(), {"101"})

        # Switch client instance: must refresh.
        client2 = FakeClient()
        client2.unread_at_ids = ["m2"]
        conv.client = client2
        self.assertEqual(conv.at_chats(), {"102"})


if __name__ == "__main__":
    unittest.main()
