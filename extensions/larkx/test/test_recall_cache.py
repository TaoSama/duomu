"""「显示已撤回的消息」: the local copy kept before a recall, and how history shows it."""
import os
import stat
import sys
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import recall_cache  # noqa: E402


class CacheTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.dir = work.name

    def test_rows_are_per_account_private_and_expire(self):
        cache = recall_cache.RecallCache(self.dir)
        view = {"kind": "post", "nodes": [{"kind": "text", "text": "原文"}]}
        cache.put("u1", "m1", view)
        self.assertEqual(cache.get("u1", "m1"), view)
        self.assertIsNone(cache.get("u2", "m1"), "another account never sees it")
        self.assertEqual(stat.S_IMODE(os.stat(Path(self.dir) / recall_cache.FILE).st_mode), 0o600)
        with patch.object(recall_cache.time, "time", return_value=time.time() + recall_cache.KEEP + 1):
            self.assertIsNone(cache.get("u1", "m1"))
            cache.prune()
        self.assertIsNone(cache.get("u1", "m1"))

    def test_prune_keeps_the_newest_rows(self):
        cache = recall_cache.RecallCache(self.dir)
        with patch.object(recall_cache, "MOST", 2):
            for i in range(3):
                cache.put("u1", "m%d" % i, {"kind": "post", "n": i})
            cache.prune()
        self.assertIsNone(cache.get("u1", "m0"))
        self.assertIsNotNone(cache.get("u1", "m2"))

    def test_a_broken_database_only_loses_the_original(self):
        cache = recall_cache.RecallCache(self.dir)
        cache.db.close()
        with self.assertLogs("larkx", "WARNING"):
            cache.put("u1", "m1", {"kind": "post"})
            self.assertIsNone(cache.get("u1", "m1"))



UPSTREAM = os.environ.get("LARKX_UPSTREAM")


@unittest.skipUnless(UPSTREAM, "LARKX_UPSTREAM not set")
class HistoryTest(unittest.TestCase):
    def setUp(self):
        import lark
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.U = lark.load_upstream(UPSTREAM, work.name, "feishu")
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.adapter.me = "12"
        self.adapter.client = SimpleNamespace(api=Mock(return_value={}))
        self.adapter.user_name = lambda uid, chat: ""
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.chat_info = lambda chat: {}
        self.adapter.folded = lambda chat: False
        self.adapter.recall_cache = recall_cache.RecallCache(work.name)
        self.adapter.show_recalled = True

    def raw(self, mid, text="原文", **fields):
        return dict(id=mid, chatId="31", fromId="19", type=4, createTime=1796112000,
                    content=self.U.L.entities.TextContent(text=text).SerializeToString(), **fields)

    def render(self, raw):
        row, = self.adapter.history.render_rows("31", [raw])
        return row

    def test_recalled_message_carries_its_cached_original(self):
        self.assertEqual(self.render(self.raw("80"))["text"], "原文")
        row = self.render(self.raw("80", "", status=self.U.L.entities.Message.DELETED))
        self.assertEqual((row["text"], row["preview"], row["view"]["kind"]), ("撤回了一条消息",) * 2 + ("recalled",))
        self.assertEqual(row["view"]["original"], {"kind": "post", "nodes": [{"kind": "text", "text": "原文"}]})

    def test_unseen_or_other_account_or_switch_off_shows_the_placeholder(self):
        self.render(self.raw("80"))
        deleted = self.raw("80", "", status=self.U.L.entities.Message.DELETED)
        self.assertNotIn("original", self.render({**deleted, "id": "81"})["view"])
        self.adapter.me = "13"
        self.assertNotIn("original", self.render(deleted)["view"])
        self.adapter.me = "12"
        self.adapter.show_recalled = False
        self.assertNotIn("original", self.render(deleted)["view"])
        self.adapter.recall_cache = None
        self.adapter.show_recalled = True
        self.assertNotIn("original", self.render(deleted)["view"])

    def test_switched_off_keeps_caching_for_when_it_is_back_on(self):
        self.adapter.show_recalled = False
        self.render(self.raw("82", "关着时发的"))
        deleted = self.raw("82", "", status=self.U.L.entities.Message.DELETED)
        self.assertNotIn("original", self.render(deleted)["view"])
        self.adapter.show_recalled = True
        self.assertEqual(self.render(deleted)["view"]["original"]["nodes"][0]["text"], "关着时发的")

    def test_push_is_cached_and_the_recall_push_does_not_overwrite_it(self):
        self.adapter.normalize({"msg_id": "90", "chat_id": "31", "from_id": "19", "msg_type": 4, "chat_type": 1,
                                "content_data": {"text": "推送原文"}})
        self.adapter.normalize({"msg_id": "90", "chat_id": "31", "from_id": "19", "msg_type": 4, "chat_type": 1,
                                "status": self.U.L.entities.Message.DELETED, "content_data": {"text": "x"}})
        original = self.adapter.recall_cache.get("12", "90")
        self.assertEqual(original["nodes"][0]["text"], "推送原文")

    def test_live_reply_does_not_quote_recalled_text(self):
        message_type = self.U.L.entities.Message
        original = {"msg_id": "90", "chat_id": "31", "from_id": "19", "chat_type": 1,
                    "from_type": message_type.USER, "msg_type": message_type.TEXT,
                    "content_data": {"text": "推送原文"}}
        live = self.adapter.normalize(original)
        self.assertEqual(live["text"], "推送原文")
        self.assertTrue(live["profile_sender"])

        recalled = self.adapter.normalize({**original, "status": message_type.DELETED, "content_data": {}})
        self.assertTrue(recalled["updated"])
        self.assertEqual(recalled["view"]["kind"], "recalled")
        self.assertFalse(recalled.get("profile_sender", False))

        reply = self.adapter.normalize({**original, "msg_id": "91", "parent_id": "90",
                                        "content_data": {"text": "新回复"}})
        self.assertEqual(reply.get("quote", ""), "")


if __name__ == "__main__":
    unittest.main()
