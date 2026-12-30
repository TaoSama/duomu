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
        f.describe_message = lambda msg, **kwargs: (None, msg.get("content_data", {}).get("text", ""))
        f._written_details = lambda sender, data, **kwargs: (data.get("text", ""), False, [])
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

    def test_message_level_anonymous_flag_disables_profile_sender_on_live_and_history(self):
        import lark

        fake_decoders = types.SimpleNamespace(
            enum_to_int=lambda v: int(v or 0),
            decode_message_content=lambda kind, body: ("", {"text": "匿名内容"}),
            is_thread_chat=lambda info: False,
            protobuf_to_dict=lambda parsed: {},
        )
        fake_entities = types.SimpleNamespace(
            Message=types.SimpleNamespace(
                NORMAL=1, DELETED=2, MODIFIED=3, USER=1, BOT=2,
                THREAD_ROOT_MESSAGE=1, THREAD_REPLY_MESSAGE=2,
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

        raw_anon_group = {
            "id": "601", "chatId": "99", "chatType": 2, "fromId": "41",
            "fromType": fake_entities.Message.USER, "type": message_view.TEXT,
            "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_010,
            "anonymousInfo": {"isAnonymous": True, "anonymousChatterId": "88"},
        }
        raw_anon_topic = {
            **raw_anon_group,
            "id": "602", "rootId": "600", "threadId": "700",
            "threadMessageType": fake_entities.Message.THREAD_REPLY_MESSAGE,
            "anonymousInfo": {"anonymousChatterId": "89"},
        }
        raw_live_normal = {
            **raw_anon_group,
            "id": "603",
            "anonymousInfo": {"isAnonymous": True, "isSender": False},
        }
        decoded_group = message_view.decode(fake_U, raw_anon_group)
        decoded_topic = message_view.decode(fake_U, raw_anon_topic)
        decoded_normal = message_view.decode(fake_U, raw_live_normal)
        self.assertTrue(decoded_group.get("anonymous"))
        self.assertTrue(decoded_topic.get("anonymous"))
        self.assertFalse(decoded_normal.get("anonymous"))

        f = lark.Feishu(fake_U, "feishu", lambda _: None)
        f.me = "11"
        f.names.put("sender_type:41", 1)
        f.names.put("pic:41", "https://example.invalid/41.png")
        f.names.put("user:41", "真实用户")
        f.chat_info = lambda chat: {"name": "示例群", "type": 2}
        f.group_picture = lambda info: ""
        f.folded = lambda chat: None
        f.describe_message = lambda msg, forwards=None, **kw: (None, "匿名内容")
        f._written = lambda sender, data: ("匿名内容", False)
        f._written_details = lambda sender, data, **kwargs: ("匿名内容", False, [])
        f._at_me = lambda data: False
        f.history.previews = types.SimpleNamespace(enrich=lambda pairs, **kw: False)

        with patch.object(lark.richtext, "at_users", return_value=set()), \
             patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
             patch.object(lark.request_context, "enrich", return_value=None):
            live_group = f.normalize(decoded_group)
            live_topic = f.normalize(decoded_topic)
            live_normal = f.normalize(decoded_normal)
            self.assertFalse(live_group.get("profile_sender", False))
            self.assertFalse(live_topic.get("profile_sender", False))
            self.assertTrue(live_normal.get("profile_sender", False))

        with patch.object(history.reply_view, "parent_id", return_value=""), \
             patch.object(history.reply_view, "enrich", return_value=None), \
             patch.object(history, "recallable", return_value=False), \
             patch.object(history, "remember", return_value=None):
            rendered = f.history.render_rows("99", [raw_anon_group, raw_anon_topic, raw_live_normal])
        self.assertEqual(len(rendered), 3)
        by_id = {row["id"]: row for row in rendered}
        self.assertFalse(by_id["601"].get("profile_sender", False))
        self.assertFalse(by_id["602"].get("profile_sender", False))
        self.assertTrue(by_id["603"].get("profile_sender", False))

    def test_live_recall_push_emits_recalled_view_and_clears_profile_sender(self):
        import lark

        fake_decoders = types.SimpleNamespace(
            enum_to_int=lambda v: int(v or 0),
            decode_message_content=lambda kind, body: ("", {"text": ""}),
            is_thread_chat=lambda info: False,
            protobuf_to_dict=lambda parsed: {},
        )
        fake_entities = types.SimpleNamespace(
            Message=types.SimpleNamespace(
                NORMAL=1, DELETED=2, MODIFIED=3, USER=1, BOT=2,
                THREAD_ROOT_MESSAGE=1, THREAD_REPLY_MESSAGE=2,
            ),
            GeneralCalendarContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            ShareCalendarEventContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
            MergeForwardContent=lambda: types.SimpleNamespace(ParseFromString=lambda b: None),
        )
        fake_U = types.SimpleNamespace(
            decoders=fake_decoders,
            L=types.SimpleNamespace(entities=fake_entities),
        )
        f = lark.Feishu(fake_U, "feishu", lambda _: None)
        f.me = "11"
        f.names.put("sender_type:41", 1)
        f.names.put("pic:41", "https://example.invalid/41.png")
        f.names.put("user:41", "示例甲")
        f.chat_info = lambda chat: {"name": "示例私聊", "type": 1}
        f.peer = lambda chat, known="": ("41", "示例甲")
        f.dm_tags = lambda chat: []
        f.dm_picture = lambda chat: ""
        f.folded = lambda chat: None
        f.describe_message = lambda msg, **kwargs: (None, msg.get("content_data", {}).get("text", ""))
        f._written_details = lambda sender, data, **kwargs: (data.get("text", ""), False, [])
        f._at_me = lambda data: False
        f.history.previews = types.SimpleNamespace(enrich=lambda pairs: False)

        # Even if the original message wasn't in self.recent (e.g. after restart),
        # a real-time DELETED push for plain TEXT must emit updated=True, recalled view, and no profile_sender.
        with patch.object(lark.richtext, "at_users", return_value=set()), \
             patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
             patch.object(lark.request_context, "enrich", return_value=None):
            recalled = f.normalize({
                "msg_id": "701", "chat_id": "88", "chat_type": 1, "from_id": "41",
                "from_type": fake_entities.Message.USER, "msg_type": message_view.TEXT,
                "status": fake_entities.Message.DELETED, "content_data": {"text": ""},
                "create_time": 1_700_000_020,
            })
        self.assertTrue(recalled.get("updated"))
        self.assertEqual(recalled.get("text"), history.RECALLED_TEXT)
        self.assertEqual((recalled.get("view") or {}).get("kind"), "recalled")
        self.assertFalse(recalled.get("profile_sender", False))

        # Topic reply live recall invalidates cached topic_replies entry.
        f.history.saw_topic_reply("99", None, {"id": "702", "sender": "41", "profile_sender": True, "text": "原回复"})
        f.chat_info = lambda chat: {"name": "示例群", "type": 2}
        f.group_picture = lambda info: ""
        with patch.object(lark.richtext, "at_users", return_value=set()), \
             patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
             patch.object(lark.request_context, "enrich", return_value=None):
            recalled_reply = f.normalize({
                "msg_id": "702", "chat_id": "99", "chat_type": 2, "from_id": "41",
                "from_type": fake_entities.Message.USER, "msg_type": message_view.TEXT,
                "status": fake_entities.Message.DELETED, "root_id": "700", "thread_id": "700",
                "thread_message_type": fake_entities.Message.THREAD_REPLY_MESSAGE,
                "content_data": {"text": ""}, "create_time": 1_700_000_021,
            })
        self.assertTrue(recalled_reply.get("updated"))
        self.assertEqual((recalled_reply.get("view") or {}).get("kind"), "recalled")
        self.assertFalse(recalled_reply.get("profile_sender", False))
        _, cached = f.history.topic_replies["99"]["702"]
        self.assertEqual((cached.get("view") or {}).get("kind"), "recalled")
        self.assertFalse(cached.get("profile_sender", False))

    def test_group_history_without_from_type_and_chatter_type_marks_profile_sender(self):
        import forward_view
        import lark

        fake_decoders = types.SimpleNamespace(
            enum_to_int=lambda v: int(v or 0),
            decode_message_content=lambda kind, body: ("", {"text": "群消息"}),
            is_thread_chat=lambda info: False,
            protobuf_to_dict=lambda parsed: {},
        )
        stub = lambda: types.SimpleNamespace(ParseFromString=lambda b: None)
        fake_entities = types.SimpleNamespace(
            Message=types.SimpleNamespace(
                NORMAL=1, DELETED=2, MODIFIED=3, USER=1, BOT=2,
                THREAD_ROOT_MESSAGE=1, THREAD_REPLY_MESSAGE=2,
            ),
            TextContent=stub,
            PostContent=stub,
            CardContent=stub,
            FileContent=stub,
            MediaContent=stub,
            AudioContent=stub,
            GeneralCalendarContent=stub,
            ShareCalendarEventContent=stub,
            MergeForwardContent=stub,
        )
        fake_U = types.SimpleNamespace(
            decoders=fake_decoders,
            L=types.SimpleNamespace(entities=fake_entities),
        )
        by_ids_reply = {
            "chatters": {
                11: {"id": "11", "name": "我自己", "tenantId": "1001", "avatar": {"thumbnail": {"urls": ["https://example.invalid/11.png"]}}},
                41: {"id": "41", "name": "示例甲", "tenantId": "1001", "avatar": {"thumbnail": {"urls": ["https://example.invalid/41.png"]}}},
                42: {"id": "42", "name": "示例机器人", "type": 2},
                43: {"id": "43", "name": "配置机器人", "botConfig": {"appId": "app1"}},
                44: {"id": "44", "name": "匿名成员", "isAnonymous": True},
                46: {"id": "46", "name": "已离职成员", "isFrozen": True, "tenantId": "1001"},
                47: {"id": "47", "name": "外部访客", "isGuest": True},
                48: {"id": "48", "name": "跨租户外部", "tenantId": "2002"},
                49: {"id": "49", "name": "信息机器人"},
                # 45 intentionally absent (unconfirmed sender)
            },
            "botInfo": {
                49: {"botId": 49},
            },
        }
        by_ids_calls = []

        def fake_api(method, params):
            if method == "chats.PullChatChattersByIDsRequest":
                by_ids_calls.append(params)
                return by_ids_reply
            return {}

        f = lark.Feishu(fake_U, "feishu", lambda _: None)
        f.me = "11"
        f.client = types.SimpleNamespace(
            api=fake_api,
            get_user_name=lambda uid, chat: {
                "11": "我自己", "41": "示例甲", "42": "示例机器人", "43": "配置机器人",
                "44": "匿名成员", "45": "未知", "46": "已离职成员", "47": "外部访客",
                "48": "跨租户外部", "49": "信息机器人",
            }.get(uid, ""),
        )
        f.chat_info = lambda chat: {"name": "示例群", "type": 2}
        f.group_picture = lambda info: ""
        f.folded = lambda chat: None
        f.describe_message = lambda msg, forwards=None, **kw: (None, "群消息")
        f._written = lambda sender, data: ("群消息", False)
        f._written_details = lambda sender, data, **kwargs: ("群消息", False, [])
        f._at_me = lambda data: False
        f.history.previews = types.SimpleNamespace(enrich=lambda pairs, **kw: False)

        # PullMessagesByPositionsRequest omits deprecated fromType; cmd 5023 omits Chatter.type for humans.
        # Multiple messages from the same sender (801 & 801b + topic reply 801t) must share a single batched lookup.
        raws = [
            {"id": "800", "chatId": "99", "fromId": "11", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_000},
            {"id": "801", "chatId": "99", "fromId": "41", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_001},
            {"id": "801b", "chatId": "99", "fromId": "41", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_002},
            {"id": "801t", "chatId": "99", "fromId": "41", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_003,
             "rootId": "801", "threadId": "900", "threadMessageType": fake_entities.Message.THREAD_REPLY_MESSAGE},
            {"id": "802", "chatId": "99", "fromId": "42", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_004},
            {"id": "803", "chatId": "99", "fromId": "43", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_005},
            {"id": "804", "chatId": "99", "fromId": "44", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_006},
            {"id": "805", "chatId": "99", "fromId": "45", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_007},
            {"id": "806", "chatId": "99", "fromId": "46", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_008},
            {"id": "807", "chatId": "99", "fromId": "47", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_009},
            {"id": "808", "chatId": "99", "fromId": "48", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_010},
            {"id": "809", "chatId": "99", "fromId": "49", "type": message_view.TEXT,
             "status": fake_entities.Message.NORMAL, "content": b"", "createTime": 1_700_000_011},
        ]
        with patch.object(history.reply_view, "parent_id", return_value=""), \
             patch.object(history.reply_view, "enrich", return_value=None), \
             patch.object(history, "recallable", return_value=False), \
             patch.object(history, "remember", return_value=None):
            rendered = f.history.render_rows("99", raws)

        # Single batched ByIDs call for the whole history window (no per-message requests).
        self.assertEqual(len(by_ids_calls), 1)
        by_id = {m["id"]: m for m in rendered}
        # Same-tenant, frozen, guest, and cross-tenant external humans all stay clickable (matching read() & main DM header).
        for mid in ("801", "801b", "801t", "806", "807", "808"):
            with self.subTest(human_mid=mid):
                self.assertTrue(by_id[mid].get("profile_sender"))
        self.assertEqual(by_id["801"].get("sender_avatar"), "https://example.invalid/41.png")
        # sender_type:41 must remain unset (strict) so human_sender/urgent checks stay fail-closed.
        self.assertIsNone(f.names.peek("sender_type:41"))
        # Bots (type=2, botConfig, botInfo-only), anonymous, and unconfirmed senders stay non-clickable.
        for mid in ("802", "803", "804", "805", "809"):
            with self.subTest(excluded_mid=mid):
                self.assertFalse(by_id[mid].get("profile_sender", False))

        # Re-rendering or live normalize for cached senders reuses the cache (0 extra ByIDs calls).
        with patch.object(lark.richtext, "at_users", return_value=set()), \
             patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
             patch.object(lark.request_context, "enrich", return_value=None):
            live_human = f.normalize({
                "msg_id": "811", "chat_id": "99", "chat_type": 2, "from_id": "41",
                "msg_type": message_view.TEXT, "status": fake_entities.Message.NORMAL,
                "content_data": {"text": "你好"}, "create_time": 1_700_000_012,
            })
            live_bot_cfg = f.normalize({
                "msg_id": "812", "chat_id": "99", "chat_type": 2, "from_id": "43",
                "msg_type": message_view.TEXT, "status": fake_entities.Message.NORMAL,
                "content_data": {"text": "通知"}, "create_time": 1_700_000_013,
            })
            live_ext = f.normalize({
                "msg_id": "813", "chat_id": "99", "chat_type": 2, "from_id": "48",
                "msg_type": message_view.TEXT, "status": fake_entities.Message.NORMAL,
                "content_data": {"text": "外部"}, "create_time": 1_700_000_014,
            })
            live_bot_info = f.normalize({
                "msg_id": "814", "chat_id": "99", "chat_type": 2, "from_id": "49",
                "msg_type": message_view.TEXT, "status": fake_entities.Message.NORMAL,
                "content_data": {"text": "机器人推送"}, "create_time": 1_700_000_015,
            })
            self.assertTrue(live_human.get("profile_sender"))
            self.assertFalse(live_bot_cfg.get("profile_sender", False))
            self.assertTrue(live_ext.get("profile_sender"))
            self.assertFalse(live_bot_info.get("profile_sender", False))
        self.assertEqual(len(by_ids_calls), 1)

        # Forward author lookup warming pic: without Chatter.type also warms profile_sender cache and respects botInfo.
        f2 = lark.Feishu(fake_U, "feishu", lambda _: None)
        f2.client = f.client
        entries = [
            {"sender": "41", "sender_name": "", "sender_avatar": ""},
            {"sender": "49", "sender_name": "", "sender_avatar": ""},
        ]
        forward_view.authors(f2, {"99": entries}, lark.picture_url)
        self.assertTrue(f2.names.peek("profile_sender:41"))
        self.assertFalse(f2.names.peek("profile_sender:49"))
        self.assertIsNone(f2.names.peek("sender_type:41"))

    def test_wire_format_type_matrix_for_history_and_live(self):
        import os
        import tempfile
        import lark

        upstream = os.environ.get("LARKX_UPSTREAM", "")
        if not upstream:
            self.skipTest("LARKX_UPSTREAM not set")

        with tempfile.TemporaryDirectory() as scratch:
            sdk = lark.load_upstream(upstream, scratch, "feishu")
            _, _, pos_resp_cls = sdk.gateway.resolve_cmd("messages.PullMessagesByPositionsRequest")
            _, _, by_ids_cls = sdk.gateway.resolve_cmd("chats.PullChatChattersByIDsRequest")

            # Build real cmd 5023 protobuf response with absent, 0 (UNKNOWN_CHATTER), and explicit USER/BOT/AI chatters.
            ch_pb = by_ids_cls()
            specs = [
                (41, "示例缺失", None, False, False, False),
                (42, "示例零", 0, False, False, False),
                (43, "示例用户", 1, False, False, False),
                (44, "示例机器人", 2, False, False, False),
                (45, "示例助手", 3, False, False, False),
                (46, "零信息机器人", 0, True, False, False),
                (47, "零配置机器人", 0, False, True, False),
                (48, "零匿名成员", 0, False, False, True),
            ]
            for uid, name, ctype, in_bot_info, has_bot_config, anon in specs:
                ch = ch_pb.chatters[uid]
                ch.id = str(uid)
                ch.name = name
                if ctype is not None:
                    ch.type = ctype
                if has_bot_config:
                    ch.botConfig.withBotTag = "bot"
                if anon:
                    ch.isAnonymous = True
                if in_bot_info:
                    ch_pb.botInfo[uid].botId = uid
            by_ids_decoded = sdk.gateway.response_to_dict(by_ids_cls, ch_pb.SerializeToString())
            self.assertNotIn("type", by_ids_decoded["chatters"][41])
            self.assertEqual(by_ids_decoded["chatters"][42]["type"], 0)
            self.assertEqual(by_ids_decoded["chatters"][43]["type"], 1)
            self.assertEqual(by_ids_decoded["chatters"][44]["type"], 2)

            # Build real cmd 43 protobuf response covering absent, 0 (FROMTYPE_UNSPECIFIED), and explicit USER/BOT/SYSTEM,
            # with live-captured field 54 wire bytes (08011000 -> {"isAnonymous": True, "isSender": False}) on normal rows.
            msg_pb = pos_resp_cls()
            msg_specs = [
                # (pos, mid, from_id, from_type, msg_type, expected_clickable)
                (1, "901", "41", None, 4, True),   # absent fromType + absent Chatter.type
                (2, "902", "42", 0, 4, True),      # 0 fromType + 0 Chatter.type
                (3, "903", "43", 1, 4, True),      # explicit USER + explicit USER
                (4, "904", "43", 0, 4, True),      # 0 fromType + explicit USER
                (5, "905", "42", 2, 4, False),     # explicit BOT fromType + 0 Chatter.type
                (6, "906", "44", 0, 4, False),     # 0 fromType + explicit BOT Chatter.type
                (7, "907", "45", 0, 4, False),     # 0 fromType + explicit AI Chatter.type
                (8, "908", "46", 0, 4, False),     # 0 fromType + 0 Chatter.type + botInfo
                (9, "909", "47", 0, 4, False),     # 0 fromType + 0 Chatter.type + botConfig
                (10, "910", "48", 0, 4, False),    # 0 fromType + 0 Chatter.type + isAnonymous
                (11, "911", "43", 1, 6, False),    # explicit SYSTEM message
                (12, "912", "44", 1, 14, False),   # live-observed bot card with fromType=1 but Chatter.type=2
            ]
            for pos, mid, uid, ftype, mtype, _ in msg_specs:
                m = msg_pb.messages[pos]
                m.id = mid
                m.chatId = "99"
                m.fromId = uid
                m.type = mtype
                m.status = 1
                m.chatType = 2
                m.position = pos
                m.createTime = 1_700_000_000 + pos
                m.anonymousInfo.ParseFromString(b"\x08\x01\x10\x00")
                if ftype is not None:
                    m.fromType = ftype
            pos_decoded = sdk.gateway.response_to_dict(pos_resp_cls, msg_pb.SerializeToString())
            raws = [pos_decoded["messages"][pos] for pos, *_ in msg_specs]
            self.assertEqual(raws[0]["anonymousInfo"], {"isAnonymous": True, "isSender": False})
            self.assertNotIn("fromType", raws[0])
            self.assertEqual(raws[1]["fromType"], 0)
            self.assertEqual(raws[2]["fromType"], 1)
            self.assertEqual(raws[4]["fromType"], 2)

            f = lark.Feishu(sdk, "feishu", lambda _: None)
            f.me = "11"
            f.client = types.SimpleNamespace(
                api=lambda method, params: by_ids_decoded if method == "chats.PullChatChattersByIDsRequest" else {},
                get_user_name=lambda uid, chat: {str(u): n for u, n, *_ in specs}.get(uid, ""),
            )
            f.chat_info = lambda chat: {"name": "示例群", "type": 2}
            f.group_picture = lambda info: ""
            f.folded = lambda chat: None
            f.describe_message = lambda msg, forwards=None, **kw: (None, "群消息")
            f._written = lambda sender, data: ("群消息", False)
            f._written_details = lambda sender, data, **kwargs: ("群消息", False, [])
            f._at_me = lambda data: False
            f.history.previews = types.SimpleNamespace(enrich=lambda pairs, **kw: False)

            with patch.object(history.reply_view, "parent_id", return_value=""), \
                 patch.object(history.reply_view, "enrich", return_value=None), \
                 patch.object(history, "recallable", return_value=False), \
                 patch.object(history, "remember", return_value=None):
                rendered = f.history.render_rows("99", raws)

            by_id = {m["id"]: m for m in rendered}
            for _, mid, _, _, _, expected in msg_specs:
                with self.subTest(history_mid=mid):
                    self.assertEqual(bool(by_id[mid].get("profile_sender")), expected)
            # sender_type for type=0 chatter stays 0 (fail-closed for human_sender/urgent), while profile_sender is True.
            self.assertEqual(f.names.peek("sender_type:42"), 0)
            self.assertTrue(f.names.peek("profile_sender:42"))

            # Live normalize also matches for from_type=0 / "" / None with cached type=0 human vs bot.
            with patch.object(lark.richtext, "at_users", return_value=set()), \
                 patch.object(lark.request_context, "collect_own_media_refs", return_value=None), \
                 patch.object(lark.request_context, "enrich", return_value=None):
                for mid, uid, ftype, expected in (
                    ("921", "41", None, True),
                    ("922", "42", 0, True),
                    ("923", "42", "", True),
                    ("924", "42", 2, False),
                    ("925", "46", 0, False),
                ):
                    with self.subTest(live_mid=mid):
                        out = f.normalize({
                            "msg_id": mid, "chat_id": "99", "chat_type": 2, "from_id": uid,
                            "from_type": ftype, "msg_type": message_view.TEXT,
                            "status": sdk.L.entities.Message.NORMAL, "content_data": {"text": "你好"},
                            "create_time": 1_700_000_100,
                        })
                        self.assertEqual(bool(out.get("profile_sender")), expected)


if __name__ == "__main__":
    unittest.main()
