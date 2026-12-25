"""Tests for concurrent batched mark_read, 429 retry backoff, and topic boundaries."""
import threading
import types
import unittest
from unittest import mock

import requests

from test_adapter import U, lark
import lark_conversations


def _make_feishu(chats, post_fn):
    f = lark.Feishu(U, "feishu", lambda d: None)

    def api(name, data):
        if name == "chats.PullChatsByIdsRequest":
            return {"chats": {k: v for k, v in chats.items() if k in data["chatIds"]}}
        return {}

    f.client = types.SimpleNamespace(api=api, _gateway_post=post_fn)
    f.me = "123"
    return f


def _ok_packet(pos):
    _, _, response = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
    return U.P.Packet(payload=response(readPosition=pos).SerializeToString()).SerializeToString()


class MarkReadBatchTest(unittest.TestCase):
    def test_concurrent_execution_is_bounded(self):
        chats = {
            str(i): {
                "chatMode": 1,
                "lastMessagePosition": 20,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 20,
                "readPositionBadgeCount": 10,
            }
            for i in range(1, 9)
        }
        lock = threading.Lock()
        active = 0
        peak = 0
        both_in = threading.Event()

        def post(packet):
            nonlocal active, peak
            _, request, _ = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
            read = U.gateway.response_to_dict(request, packet.payload)
            with lock:
                active += 1
                if active > peak:
                    peak = active
                if active >= 2:
                    both_in.set()
            both_in.wait(timeout=1.5)
            with lock:
                active -= 1
            return _ok_packet(read["maxPosition"])

        f = _make_feishu(chats, post)
        res = f.mark_read_batch(list(chats))
        self.assertEqual(set(res["marked"]), set(chats))
        self.assertEqual(res["failed"], {})
        self.assertEqual(res["skipped"], {})
        self.assertGreaterEqual(peak, 2, "mark_read_batch should run chats concurrently")
        self.assertLessEqual(peak, lark_conversations.MARK_READ_WORKERS)

    def test_429_retries_with_backoff_and_surfaces_persistent_failure(self):
        chats = {
            "101": {
                "chatMode": 1,
                "lastMessagePosition": 15,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 15,
                "readPositionBadgeCount": 10,
            },
            "102": {
                "chatMode": 1,
                "lastMessagePosition": 15,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 15,
                "readPositionBadgeCount": 10,
            },
        }
        attempts = {"101": 0, "102": 0}
        lock = threading.Lock()

        def post(packet):
            _, request, _ = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
            read = U.gateway.response_to_dict(request, packet.payload)
            cid = read["chatId"]
            with lock:
                attempts[cid] += 1
                n = attempts[cid]
            if cid == "101" and n == 1:
                err = requests.exceptions.HTTPError("429 Too Many Requests")
                err.response = types.SimpleNamespace(status_code=429)
                raise err
            if cid == "102":
                err = requests.exceptions.HTTPError("429 Too Many Requests")
                err.response = types.SimpleNamespace(status_code=429)
                raise err
            return _ok_packet(read["maxPosition"])

        f = _make_feishu(chats, post)
        with mock.patch.object(lark_conversations, "MARK_READ_429_WAITS", (0.001, 0.001)):
            res = f.mark_read_batch(["101", "102"])
        self.assertEqual(res["marked"], ["101"])
        self.assertIn("102", res["failed"])
        self.assertIn("429", res["failed"]["102"])
        self.assertEqual(attempts["101"], 2)
        self.assertEqual(attempts["102"], 3)
        # Boundary must still be returned for failed chat so Hub can advance local ReadThrough.
        self.assertEqual(res["boundaries"]["102"]["last_badge"], 15)

    def test_topic_group_is_skipped_with_latest_boundary_and_legacy_mark_read_compat(self):
        chats = {
            "201": {
                "chatMode": 3,
                "lastThreadPosition": 12,
                "readThreadPosition": 10,
                "lastThreadPositionBadgeCount": 26,
                "readThreadPositionBadgeCount": 15,
            },
            "202": {
                "chatMode": 1,
                "lastMessagePosition": 30,
                "readPosition": 28,
                "lastMessagePositionBadgeCount": 30,
                "readPositionBadgeCount": 28,
            },
        }
        f = _make_feishu(chats, lambda packet: _ok_packet(30))
        res = f.mark_read_batch(["201", "202", "203"])
        self.assertEqual(res["marked"], ["202"])
        self.assertEqual(res["skipped"], {"201": "话题群不支持"})
        self.assertEqual(set(res["failed"]), {"203"})
        self.assertEqual(res["boundaries"]["201"]["stream"], "t")
        self.assertEqual(res["boundaries"]["201"]["last_badge"], 26)
        self.assertEqual(res["boundaries"]["202"]["badge"], 30)
        self.assertEqual(res["boundaries"]["202"]["last_badge"], 30)

        # Legacy 2-tuple mark_read still returns (marked, failed_including_skipped)
        marked, failed = f.mark_read(["201", "202", "203"])
        self.assertEqual(marked, ["202"])
        self.assertEqual(set(failed), {"201", "203"})


if __name__ == "__main__":
    unittest.main()
