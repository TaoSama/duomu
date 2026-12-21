"""Regression test for s24#5: sharing account-level unread @ snapshot across batches."""

import collections
import os
import sys
import threading
import unittest
from unittest import mock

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

    def test_at_chats_stale_inflight_not_written_back_after_write_read_position(self):
        started = threading.Event()
        release = threading.Event()

        class BlockingClient(FakeClient):
            def __init__(self):
                super().__init__()
                self.at_call_count = 0

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "messages.PullUnreadAtMessageIdsRequest":
                    self.at_call_count += 1
                    if self.at_call_count == 1:
                        snapshot = list(self.unread_at_ids)
                        started.set()
                        release.wait(timeout=5)
                        return {"messageIds": snapshot}
                    return {"messageIds": list(self.unread_at_ids)}
                if method == "messages.PullMessagesByIdsRequest":
                    return {
                        "messages": {
                            mid: self.msg_map[mid]
                            for mid in params.get("messageIds") or []
                            if mid in self.msg_map
                        }
                    }
                if method == "messages.PutReadMessagesRequest":
                    return {"readPosition": params["maxPosition"]}
                raise AssertionError(f"unexpected api call: {method}")

        class StubCache:
            def invalidate(self, chat):
                pass

        client = BlockingClient()
        conv = FakeConvHarness(client)
        conv.history = StubCache()
        conv.native_inbox = StubCache()

        t1_res = []

        def run_stale():
            t1_res.append(conv.at_chats())

        th = threading.Thread(target=run_stale)
        th.start()
        self.assertTrue(started.wait(timeout=5))

        # Mark chat 101 read while stale at_chats() request is still in flight.
        with mock.patch.object(
            lark_conversations.lark_inbox,
            "_request",
            side_effect=lambda adapter, method, params, **kw: client.api(method, params),
        ):
            conv._write_read_position(client, "101", 9)
        client.unread_at_ids = ["m2"]

        release.set()
        th.join(timeout=5)
        self.assertFalse(th.is_alive())

        # Subsequent at_chats() must observe only {"102"}, not the stale {"101", "102"}.
        got = conv.at_chats()
        self.assertEqual(got, {"102"})

    def test_at_chats_coalesces_concurrent_same_generation_reads(self):
        entered = threading.Event()
        release = threading.Event()

        class SlowClient(FakeClient):
            def api(self, method, params):
                self.calls.append((method, params))
                if method == "messages.PullUnreadAtMessageIdsRequest":
                    entered.set()
                    release.wait(timeout=5)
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

        client = SlowClient()
        conv = FakeConvHarness(client)
        results = [None, None]

        def worker(idx):
            results[idx] = conv.at_chats()

        t1 = threading.Thread(target=worker, args=(0,))
        t1.start()
        self.assertTrue(entered.wait(timeout=5))
        t2 = threading.Thread(target=worker, args=(1,))
        t2.start()
        # Give t2 a moment to join the in-flight read.
        import time as _time
        _time.sleep(0.05)
        release.set()
        t1.join(timeout=5)
        t2.join(timeout=5)

        self.assertEqual(results, [{"101", "102"}, {"101", "102"}])
        at_calls = [m for m, _ in client.calls if m == "messages.PullUnreadAtMessageIdsRequest"]
        self.assertEqual(len(at_calls), 1, f"expected coalesced single upstream call, got {len(at_calls)}")

    def test_at_chats_generation_bump_wakes_old_follower_and_discards_stale_leader(self):
        import time as _time

        stale_started = threading.Event()
        stale_release = threading.Event()

        class StaleBlockClient(FakeClient):
            def __init__(self):
                super().__init__()
                self.at_calls = 0

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "messages.PullUnreadAtMessageIdsRequest":
                    self.at_calls += 1
                    if self.at_calls == 1:
                        snap = list(self.unread_at_ids)
                        stale_started.set()
                        stale_release.wait(timeout=5)
                        return {"messageIds": snap}
                    return {"messageIds": list(self.unread_at_ids)}
                if method == "messages.PullMessagesByIdsRequest":
                    return {
                        "messages": {
                            mid: self.msg_map[mid]
                            for mid in params.get("messageIds") or []
                            if mid in self.msg_map
                        }
                    }
                if method == "messages.PutReadMessagesRequest":
                    return {"readPosition": params["maxPosition"]}
                raise AssertionError(f"unexpected api call: {method}")

        class StubCache:
            def invalidate(self, chat):
                pass

        client = StaleBlockClient()
        conv = FakeConvHarness(client)
        conv.history = StubCache()
        conv.native_inbox = StubCache()

        leader_res = []
        follower_res = []
        follower_done = threading.Event()

        def run_leader():
            leader_res.append(conv.at_chats())

        def run_follower():
            follower_res.append(conv.at_chats())
            follower_done.set()

        t_leader = threading.Thread(target=run_leader)
        t_leader.start()
        self.assertTrue(stale_started.wait(timeout=5))

        t_follower = threading.Thread(target=run_follower)
        t_follower.start()
        # Give follower time to join gen-0 inflight ev.wait().
        _time.sleep(0.05)

        # Advance generation via _write_read_position while gen-0 leader is STILL blocked.
        client.unread_at_ids = ["m2"]
        with mock.patch.object(
            lark_conversations.lark_inbox,
            "_request",
            side_effect=lambda adapter, method, params, **kw: client.api(method, params),
        ):
            conv._write_read_position(client, "101", 9)

        # Follower MUST wake up immediately and return gen-1 {"102"} WITHOUT waiting for stale leader!
        woke = follower_done.wait(timeout=0.4)
        try:
            self.assertTrue(woke, "old-generation follower remained blocked on stale leader after _write_read_position")
            self.assertEqual(follower_res, [{"102"}])
        finally:
            stale_release.set()
            t_leader.join(timeout=5)
            t_follower.join(timeout=5)

        # Old leader must discard its stale {"101", "102"} response and return fresh {"102"}
        # so unread() never emits stale at_me=true after _write_read_position.
        self.assertEqual(leader_res, [{"102"}])

    def test_unread_refreshes_at_me_when_read_position_written_during_chats_now(self):
        import types
        import lark

        chats_started = threading.Event()
        chats_release = threading.Event()

        class InterleavedUnreadClient(FakeClient):
            def __init__(self):
                super().__init__()
                self.unread_at_ids = ["m1"]
                self.read_pos = 0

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
                if method == "chats.PullChatsByIdsRequest":
                    chats_started.set()
                    chats_release.wait(timeout=5)
                    return {
                        "chats": {
                            "101": {
                                "type": 2,
                                "chatMode": 1,
                                "name": "Group 101",
                                "lastMessagePosition": 10,
                                "readPosition": self.read_pos,
                                "lastMessagePositionBadgeCount": 10,
                                "readPositionBadgeCount": self.read_pos,
                            }
                        }
                    }
                if method == "messages.PutReadMessagesRequest":
                    self.read_pos = params["maxPosition"]
                    return {"readPosition": self.read_pos}
                raise AssertionError(f"unexpected api call: {method}")

        class StubNames:
            def __init__(self):
                self._d = {"feedcard:101": "open"}

            def peek(self, k, ttl=None):
                return self._d.get(k)

            def put(self, k, v):
                self._d[k] = v

        class StubCache:
            def invalidate(self, chat):
                pass

        class UnreadHarness(lark.Feishu):
            def __init__(self, client, me="u1"):
                self._mu = threading.RLock()
                self.client = client
                self.me = me
                self.region = "feishu"
                self.self_chat = ""
                self.msg_chat = collections.OrderedDict()
                self.names = StubNames()
                self.history = StubCache()
                self.native_inbox = StubCache()
                self.U = types.SimpleNamespace(
                    decoders=types.SimpleNamespace(is_thread_chat=lambda v: False),
                )

        client = InterleavedUnreadClient()
        conv = UnreadHarness(client)
        unread_out = []

        def run_unread():
            unread_out.append(conv.unread(["101"]))

        th = threading.Thread(target=run_unread)
        th.start()
        self.assertTrue(chats_started.wait(timeout=5))

        # at_chats() already returned {"101"} before unread() entered chats_now().
        # Now mark chat 101 read up to position 9 (1 normal unread left, no @ left).
        client.unread_at_ids = []
        with mock.patch.object(
            lark_conversations.lark_inbox,
            "_request",
            side_effect=lambda adapter, method, params, **kw: client.api(method, params),
        ):
            conv._write_read_position(client, "101", 9)

        chats_release.set()
        th.join(timeout=5)
        self.assertFalse(th.is_alive())

        self.assertEqual(len(unread_out), 1)
        chat_state = unread_out[0]["101"]
        self.assertEqual(chat_state["unread"], 1)
        self.assertNotEqual(
            chat_state.get("at_me"),
            True,
            f"unread() returned stale at_me=True after _write_read_position during chats_now(): {chat_state}",
        )


if __name__ == "__main__":
    unittest.main()
