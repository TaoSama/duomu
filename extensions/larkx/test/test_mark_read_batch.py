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
        targets = {k: {"account": "123", "position": 20, "max_badge": 20} for k in chats}
        res = f.mark_read_batch(list(chats), targets=targets)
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
        targets = {k: {"account": "123", "position": 15, "max_badge": 15} for k in ("101", "102")}
        with mock.patch.object(lark_conversations, "MARK_READ_429_WAITS", (0.001, 0.001)):
            res = f.mark_read_batch(["101", "102"], targets=targets)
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
        res = f.mark_read_batch(
            ["201", "202", "203"],
            targets={"202": {"account": "123", "position": 30, "max_badge": 30}},
        )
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

    def test_target_position_caps_write_and_preserves_post_click_message(self):
        chats = {
            "301": {
                "chatMode": 1,
                "lastMessagePosition": 17,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 17,
                "readPositionBadgeCount": 10,
            },
            "302": {
                "chatMode": 1,
                "lastMessagePosition": 20,
                "readPosition": 18,
                "lastMessagePositionBadgeCount": 20,
                "readPositionBadgeCount": 18,
            },
            "303": {
                "chatMode": 1,
                "lastMessagePosition": 17,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 17,
                "readPositionBadgeCount": 10,
            },
            "304": {
                "chatMode": 1,
                "lastMessagePosition": 17,
                "readPosition": 11,
                "lastMessagePositionBadgeCount": 17,
                "readPositionBadgeCount": 11,
            },
        }
        written = {}

        def post(packet):
            _, request, _ = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
            read = U.gateway.response_to_dict(request, packet.payload)
            written[read["chatId"]] = int(read["maxPosition"])
            return _ok_packet(int(read["maxPosition"]))

        f = _make_feishu(chats, post)
        res = f.mark_read_batch(
            ["301", "302", "303", "304"],
            max_unread={"301": 6, "302": 2, "303": 6, "304": 6},
            targets={
                "301": {"account": "123", "position": 16, "max_badge": 16},
                "302": {"account": "123", "position": 16, "max_badge": 16},
                "303": {"account": "other-account", "position": 16, "max_badge": 16},
                # 304 has max_badge=16 (no exact position); mobile read moved readPosition to 11
                # while post-click msg #17 arrived so unread_of(info) is still 6, but last_badge=17 > 16!
                "304": {"account": "123", "max_badge": 16},
            },
        )
        # 301 must write click-time position 16 (not live tail 17); 304 must refuse to write 17.
        self.assertEqual(written, {"301": 16})
        self.assertEqual(res["marked"], ["301", "302"])
        self.assertIn("303", res["failed"])
        self.assertEqual(res["failed"]["304"], "会话有新的未读消息")
        b301 = res["boundaries"]["301"]
        self.assertEqual(b301["position"], 16)
        self.assertEqual(b301["last_position"], 17)
        self.assertEqual(b301["last_badge"], 17)
        self.assertLess(b301["badge"], 17, "partial write must not claim post-click badge 17 was read")

    def test_unbounded_chat_is_skipped_in_mark_read_batch_without_writing_feishu(self):
        chats = {
            "401": {
                "chatMode": 1,
                "lastMessagePosition": 17,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 17,
                "readPositionBadgeCount": 10,
            },
        }
        writes = []

        def post(packet):
            writes.append(packet)
            return _ok_packet(17)

        f = _make_feishu(chats, post)
        res = f.mark_read_batch(["401"])
        self.assertEqual(writes, [], "mark_read_batch must not blindly write live tail without a click-time boundary")
        self.assertEqual(res["marked"], [])
        self.assertIn("401", res["skipped"])
        self.assertEqual(res["failed"], {})

    def test_stale_prewrite_boundary_keeps_prewrite_sample_timestamp(self):
        chats = {
            "402": {
                "chatMode": 1,
                "lastMessagePosition": 16,
                "readPosition": 10,
                "lastMessagePositionBadgeCount": 16,
                "readPositionBadgeCount": 10,
            },
        }
        samples = iter([
            {"sample_source": "s1", "sampled_ms": 1000},
            {"sample_source": "s1", "sampled_ms": 2000},
        ])
        f = _make_feishu(chats, lambda packet: _ok_packet(16))
        with mock.patch.object(lark_conversations.history, "read_sample", side_effect=lambda: next(samples)):
            res = f.mark_read_batch(
                ["402"],
                max_unread={"402": 6},
                targets={"402": {"account": "123", "position": 16, "max_badge": 16}},
            )
        self.assertEqual(res["marked"], ["402"])
        self.assertEqual(
            res["boundaries"]["402"]["sampled_ms"],
            1000,
            "boundary sampled before write must not be re-stamped with post-write completion time",
        )


if __name__ == "__main__":
    unittest.main()
