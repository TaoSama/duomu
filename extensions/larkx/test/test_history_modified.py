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

    def test_render_skips_anonymous_and_invalidate_clears_profile_sender(self):
        adapter = _FakeAdapter()
        cache = {"sender_type:u_anon": 0, "sender_type:u_human": 1, "sender_type:u_bot": 2}
        adapter.names = types.SimpleNamespace(peek=lambda k: cache.get(k))
        previews = types.SimpleNamespace(enrich=lambda pairs, **options: False)
        hist = history.History(adapter, previews)
        raws = [
            {"id": "201", "chatId": "c1", "fromId": "u_anon", "type": message_view.TEXT,
             "status": _FakeMessage.NORMAL, "fromType": _FakeMessage.USER, "createTime": 1_700_000_001, "_text": "匿名"},
            {"id": "202", "chatId": "c1", "fromId": "u_human", "type": message_view.TEXT,
             "status": _FakeMessage.NORMAL, "createTime": 1_700_000_002, "_text": "真人"},
            {"id": "203", "chatId": "c1", "fromId": "u_bot", "type": message_view.TEXT,
             "status": _FakeMessage.NORMAL, "createTime": 1_700_000_003, "_text": "机器人"},
        ]

        def fake_decode(_U, raw, chat=""):
            return {
                "msg_id": raw["id"],
                "msg_type": raw["type"],
                "status": raw["status"],
                "from_id": raw["fromId"],
                "from_type": raw.get("fromType"),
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
        self.assertNotIn("profile_sender", by_id["201"])
        self.assertTrue(by_id["202"]["profile_sender"])
        self.assertNotIn("profile_sender", by_id["203"])

        hist.saw_topic_reply("c1", None, {"id": "301", "sender": "u_human", "profile_sender": True, "text": "评论"})
        with patch.object(history, "recalled_view", return_value={"kind": "recalled"}):
            hist.invalidate("c1", recalled_id="301")
        _, recalled_entry = hist.topic_replies["c1"]["301"]
        self.assertNotIn("profile_sender", recalled_entry)

    def test_live_normalize_and_forward_cache_propagate_profile_sender(self):
        import forward_view
        import lark

        self.assertIn("profile_sender", lark.HISTORY_FIELDS)
        fake_decoders = types.SimpleNamespace(
            enum_to_int=lambda v: int(v or 0),
            decode_message_content=lambda kind, body: ("", {"text": "hello"}),
            is_thread_chat=lambda info: False,
            protobuf_to_dict=lambda parsed: {},
        )
        fake_entities = types.SimpleNamespace(
            Message=types.SimpleNamespace(
                NORMAL=0, DELETED=1, MODIFIED=2, USER=1, BOT=2,
                THREAD_ROOT_MESSAGE=10, THREAD_REPLY_MESSAGE=11,
            ),
            TextContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            PostContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            CardContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            FileContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            MediaContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            AudioContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            GeneralCalendarContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            ShareCalendarEventContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            MergeForwardContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
        )
        fake_U = types.SimpleNamespace(
            decoders=fake_decoders,
            L=types.SimpleNamespace(entities=fake_entities),
        )
        decoded = message_view.decode(fake_U, {
            "id": "501", "chatId": "99", "fromId": "41", "fromType": fake_entities.Message.USER,
            "type": message_view.TEXT, "content": b"",
        })
        self.assertEqual(decoded.get("from_type"), fake_entities.Message.USER)

        f = lark.Feishu(fake_U, "feishu", lambda _: None)
        f.me = "11"
        f.client = types.SimpleNamespace(
            api=lambda method, params: {"chatters": {
                "41": {"type": 1, "name": "示例甲", "avatar": {"thumbnail": {"urls": ["https://example.invalid/41.png"]}}},
                "42": {"type": 2, "name": "示例机器人"},
                "43": {"type": 1, "isAnonymous": True, "name": "匿名"},
            }} if method == "chats.PullChatChattersByIDsRequest" else {},
            get_user_name=lambda uid, chat: {"41": "示例甲", "42": "示例机器人", "43": "匿名"}.get(uid, ""),
        )
        f.chat_info = lambda chat: {"name": "示例群", "type": 2}
        f.group_picture = lambda info: ""
        f.folded = lambda chat: None
        f.describe_message = lambda msg: (None, msg.get("content_data", {}).get("text", ""))
        f._written_details = lambda sender, data: (data.get("text", ""), False, [])
        f._at_me = lambda data: False
        f.history.previews = types.SimpleNamespace(enrich=lambda pairs: False)

        with patch.object(lark.richtext, "at_users", return_value=set()), \
             patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
             patch.object(lark.request_context, "enrich", return_value=None):
            human_msg = f.normalize({
                "msg_id": "501", "chat_id": "99", "chat_type": 2, "from_id": "41",
                "from_type": fake_entities.Message.USER, "msg_type": message_view.TEXT,
                "status": fake_entities.Message.NORMAL, "content_data": {"text": "你好"}, "create_time": 1_700_000_001,
            })
            self.assertTrue(human_msg.get("profile_sender"))

            bot_msg = f.normalize({
                "msg_id": "502", "chat_id": "99", "chat_type": 2, "from_id": "42",
                "from_type": fake_entities.Message.BOT, "msg_type": message_view.TEXT,
                "status": fake_entities.Message.NORMAL, "content_data": {"text": "通知"}, "create_time": 1_700_000_002,
            })
            self.assertNotIn("profile_sender", bot_msg)

            anon_msg = f.normalize({
                "msg_id": "503", "chat_id": "99", "chat_type": 2, "from_id": "43",
                "from_type": 0, "msg_type": message_view.TEXT,
                "status": fake_entities.Message.NORMAL, "content_data": {"text": "匿名发言"}, "create_time": 1_700_000_003,
            })
            self.assertNotIn("profile_sender", anon_msg)

        # Forward author lookup warming pic: must also warm sender_type: so history._render marks profile_sender.
        f2 = lark.Feishu(fake_U, "feishu", lambda _: None)
        f2.client = f.client
        entries = [{"sender": "41", "sender_name": "", "sender_avatar": ""}]
        forward_view.authors(f2, {"99": entries}, lark.picture_url)
        self.assertEqual(f2.names.peek("pic:41"), "https://example.invalid/41.png")
        self.assertEqual(f2.names.peek("sender_type:41"), 1)


if __name__ == "__main__":
    unittest.main()
