"""Verify History._render marks MODIFIED Feishu messages with updated=True (C18-01)."""
import sys
import types
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import history
import message_view


class _FakeMessage:
    NORMAL = 0
    DELETED = 1
    MODIFIED = 2
    USER = 1
    BOT = 2
    THREAD_ROOT_MESSAGE = 10
    THREAD_REPLY_MESSAGE = 11


class _FakeAdapter:
    def __init__(self):
        self.U = types.SimpleNamespace(
            L=types.SimpleNamespace(entities=types.SimpleNamespace(Message=_FakeMessage)),
        )
        self.me = "u_me"
        self.names = types.SimpleNamespace(peek=lambda _: None)
        self.recent = {}
        self.recall_cache = None

    def describe_message(self, msg, forwards=None, *, locale=""):
        return None, ""

    def _written(self, sender, data):
        return data.get("text", ""), False

    def _at_me(self, data):
        return False

    def user_pictures(self, chat, senders):
        return {}

    def user_name(self, sender, chat):
        return "我" if sender == self.me else sender

    def fill_forward_authors(self, forwards):
        pass


class HistoryModifiedTest(unittest.TestCase):
    def test_render_marks_modified_messages_as_updated(self):
        adapter = _FakeAdapter()
        previews = types.SimpleNamespace(enrich=lambda pairs, **options: False)
        hist = history.History(adapter, previews)
        raws = [
            {"id": "101", "chatId": "c1", "fromId": "u_me", "type": message_view.TEXT,
             "status": _FakeMessage.NORMAL, "createTime": 1_700_000_001, "_text": "原消息"},
            {"id": "102", "chatId": "c1", "fromId": "u_me", "type": message_view.TEXT,
             "status": _FakeMessage.MODIFIED, "fromType": _FakeMessage.USER, "createTime": 1_700_000_002, "_text": "编辑后的消息"},
            {"id": "103", "chatId": "c1", "fromId": "u_me", "type": message_view.TEXT,
             "status": _FakeMessage.DELETED, "createTime": 1_700_000_003, "_text": "已撤回"},
        ]

        def fake_decode(_U, raw, chat=""):
            return {
                "msg_id": raw["id"],
                "msg_type": raw["type"],
                "status": raw["status"],
                "from_id": raw["fromId"],
                "chat_id": raw["chatId"],
                "root_id": "",
                "parent_id": "",
                "thread_id": "",
                "thread_message_type": 0,
                "position": 1,
                "create_time": raw["createTime"],
                "update_time": raw["createTime"],
                "content_data": {"text": raw["_text"]},
            }

        with patch.object(history.message_view, "decode", side_effect=fake_decode), \
             patch.object(history.reply_view, "parent_id", return_value=""), \
             patch.object(history.reply_view, "enrich", return_value=None), \
             patch.object(history, "recallable", return_value=False), \
             patch.object(history, "remember", return_value=None), \
             patch.object(history, "recalled_view", return_value={"kind": "recalled"}):
            rendered = hist.render_rows("c1", raws)

        by_id = {m["id"]: m for m in rendered}
        self.assertNotIn("updated", by_id["101"])
        self.assertTrue(by_id["102"].get("updated"))
        self.assertNotIn("profile_sender", by_id["101"])
        self.assertTrue(by_id["102"]["profile_sender"])
        self.assertNotIn("profile_sender", by_id["103"])
        self.assertEqual(by_id["102"]["text"], "编辑后的消息")
        self.assertNotIn("updated", by_id["103"])
        self.assertEqual(by_id["103"]["view"]["kind"], "recalled")


if __name__ == "__main__":
    unittest.main()
