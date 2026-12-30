"""Quotations and private read receipts through the pinned Feishu protobufs."""
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock

UPSTREAM = os.environ.get("LARKX_UPSTREAM")
if not UPSTREAM:
    raise unittest.SkipTest("LARKX_UPSTREAM not set")
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import lark  # noqa: E402
import richtext  # noqa: E402
from inbox_receipts import READ_PUSH, READ_PUSH_CMD, READ_REQUEST, WATCH_MESSAGES  # noqa: E402
from lark_ws import CMD_PUSH_SID  # noqa: E402


class ReplyReceiptsTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.U = lark.load_upstream(UPSTREAM, work.name, "feishu")
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.history = self.adapter.history
        self.adapter.me = "12"
        self.adapter.client = SimpleNamespace(api=Mock())
        self.api = self.adapter.client.api
        self.adapter.user_name = lambda uid, chat: {"12": "甲", "19": "乙"}.get(uid, "")
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.cache_chat_profiles = Mock()
        self.adapter.chatters = Mock(return_value={"12": ("甲", "", False), "19": ("乙", "", False)})
        self.info = {"type": self.U.L.entities.Chat.P2P}

    def raw(self, mid, text="原文", sender="19", **fields):
        return dict(id=mid, chatId="31", fromId=sender, type=4, createTime=1796112000,
                    content=self.U.L.entities.TextContent(text=text).SerializeToString(), **fields)

    def test_reply_reuses_loaded_original_and_batches_missing_parents_in_same_chat(self):
        self.api.return_value = {"messages": {
            "70": self.raw("70", "另一行\n原文"),
            "71": {**self.raw("71"), "chatId": "32"},
            "72": self.raw("72", status=self.U.L.entities.Message.DELETED),
            "73": {**self.raw("73"), "type": self.U.L.entities.Message.SYSTEM},
        }}
        rows = self.history.render_rows("31", [
            self.raw("80", "窗口中的原文"),
            self.raw("81", "回复 A", parentId="80", rootId="79"),
            self.raw("82", "回复 B", parentId="70"),
            self.raw("83", "回复 C", parentId="70"),
            self.raw("84", parentId="71"),
            self.raw("85", parentId="72"),
            self.raw("86", rootId="80"),
            self.raw("87", parentId="87"),
            self.raw("88", parentId="80", rootId="80", threadMessageType=self.U.L.entities.Message.THREAD_REPLY_MESSAGE),
            self.raw("89", parentId="73"),
        ])
        self.api.assert_called_once_with("messages.PullMessagesByIdsRequest", {"messageIds": ["70", "71", "72", "73"]})
        self.assertEqual({m["id"]: m["reply_quote"] for m in rows if "reply_quote" in m}, {
            "81": {"message_id": "80", "sender_name": "乙", "summary": "窗口中的原文"},
            "82": {"message_id": "70", "sender_name": "乙", "summary": "另一行 原文"},
            "83": {"message_id": "70", "sender_name": "乙", "summary": "另一行 原文"},
        })

    def test_rich_text_only_parent_has_the_same_summary_outside_the_window(self):
        original = self.raw("70")
        content = self.U.L.entities.TextContent(richText=richtext.build(self.U.L, "只有富文本的原文"))
        self.assertFalse(content.HasField("text"))
        original["content"] = content.SerializeToString()
        reply = self.raw("82", parentId="70")
        self.api.return_value = {"messages": {"70": original}}

        expected = {"message_id": "70", "sender_name": "乙", "summary": "只有富文本的原文"}
        self.assertEqual(self.history.render_rows("31", [original, reply])[-1]["reply_quote"], expected)
        self.api.assert_not_called()
        self.assertEqual(self.history.render_rows("31", [reply])[0]["reply_quote"], expected)
        self.api.assert_called_once_with("messages.PullMessagesByIdsRequest", {"messageIds": ["70"]})

    def test_rich_quote_preserves_emoji_and_code_boundaries(self):
        text = "[皱眉] `[皱眉]`\n```\n[皱眉]\n```"
        original = self.raw("70")
        rich = richtext.build(self.U.L, text, emojis={"FROWN": ("皱眉", "")})
        original["content"] = self.U.L.entities.TextContent(richText=rich).SerializeToString()
        self.adapter.emojis = lambda: {"FROWN": ("皱眉", "")}
        self.api.return_value = {"messages": {"70": original}}
        row, = self.history.render_rows("31", [self.raw("82", parentId="70")])
        self.assertEqual(row["reply_quote"]["summary"], text)

    def test_known_names_of_quoted_authors_are_not_looked_up_again(self):
        self.api.return_value = {"messages": {"70": self.raw("70"), "71": self.raw("71", sender="20")}}
        self.adapter.names.put("user:19", "乙")
        self.history.render_rows("31", [self.raw("80", parentId="70"), self.raw("81", parentId="71")])
        asked = [set(call.args[1]) for call in self.adapter.cache_chat_profiles.call_args_list]
        self.assertIn({"20"}, asked)
        self.assertNotIn({"19", "20"}, asked)

    def test_lookup_failure_leaves_reply_body_intact(self):
        self.api.side_effect = OSError("gateway unavailable")
        with self.assertLogs("larkx", "WARNING"):
            row, = self.history.render_rows("31", [self.raw("82", "保留正文", parentId="70")])
        self.assertEqual(row["text"], "保留正文")
        self.assertNotIn("reply_quote", row)

    def receipt_response(self, pairs):
        cmd, request, response = self.U.gateway.resolve_cmd(READ_REQUEST)
        self.assertEqual(cmd, 12)
        proto = self.U.gateway.request_from_dict(request, pairs)
        self.assertTrue(proto.needUsers)
        out = response()
        out.readStates["81"].readUserIds.append("19")
        out.readStates["82"].unreadUserIds.append("19")
        out.readStates["83"].readCount = 1
        out.readStates["83"].readUserIds.append("12")
        out.readStates["84"].lastUserReadInfo.CopyFrom(
            response.ReadState.UserReadInfo(userId="19", readTime=1796112000))
        out.readStates["85"].readUserIds.append("19")
        out.readStates["85"].unreadUserIds.append("19")
        return self.U.gateway.response_to_dict(response, out.SerializeToString())

    def test_only_explicit_peer_receipts_on_own_private_messages(self):
        rows = [self.raw(mid, sender="12") for mid in ("81", "82", "83", "84", "85")]
        rows += [self.raw("86"), self.raw("87", sender="12", status=self.U.L.entities.Message.DELETED)]
        self.api.side_effect = lambda method, payload: self.receipt_response(payload)
        window = self.history._render("31", rows)
        fetch = self.history.receipts.fetch
        self.assertEqual(fetch("31", self.info, window, False),
                         {"81": True, "82": False, "83": None, "84": True, "85": None})
        self.api.assert_called_once_with(READ_REQUEST, {"needUsers": True, "pairs": [
            {"chatId": "31", "messageId": mid} for mid in ("85", "84", "83", "82", "81")
        ]})
        self.api.reset_mock()
        self.assertEqual(fetch("31", {"type": self.U.L.entities.Chat.GROUP}, window, False), {})
        for bot in (True, None):
            self.adapter.chatters.return_value["19"] = ("乙", "", bot)
            self.assertEqual(fetch("31", self.info, window, False), {})
        self.adapter.self_chat = "31"
        self.assertEqual(fetch("31", self.info, window, False), {})
        self.api.assert_not_called()

    def test_group_history_uses_complete_per_message_lists_without_sender(self):
        M, C = self.U.L.entities.Message, self.U.L.entities.Chat
        window = self.history._render("31", [self.raw("80"), self.raw("84", sender="12", status=M.DELETED),
                                             *(self.raw(mid, sender="12") for mid in ("81", "82", "83"))])
        info = {"type": C.GROUP, "memberCount": 5000}
        self.api.return_value = {"readStates": {
            "81": {"readCount": 2, "unreadCount": 1, "readUserIds": ["12", "19"], "unreadUserIds": ["20"]},
            "82": {"readCount": 4, "readUserIds": ["12", "19"]},
        }}
        fetch = self.history.receipts.fetch
        self.assertEqual(fetch("31", info, window, False, group=True), {
            "81": {"read": 1, "unread": 1}, "82": None, "83": None,
        })
        self.assertEqual({p["messageId"] for p in self.api.call_args.args[1]["pairs"]}, {"81", "82", "83"})
        self.adapter.chatters.assert_not_called()
        self.adapter.cache_chat_profiles.assert_not_called()
        self.api.reset_mock()
        for opts in ({"isSuper": True}, {"chatMode": C.THREAD_V2}):
            self.assertEqual(fetch("31", {**info, **opts}, window, False, group=True), {})
        self.api.assert_not_called()

    def test_group_read_notice_refreshes_only_the_matched_receipt(self):
        chat, mid = "31", "81"
        self.adapter.chats_now = Mock(return_value={chat: {"type": self.U.L.entities.Chat.GROUP}})
        self.history._pull_raw = Mock(side_effect=lambda *_: ([self.raw(mid, sender="12")], {}))
        self.history._render = Mock(wraps=self.history._render)
        self.api.return_value = {"readStates": {mid: {
            "readCount": 1, "unreadCount": 1, "readUserIds": ["12"], "unreadUserIds": ["19"],
        }}}
        group_reads = lambda: self.history.page(chat)[1]["group_reads"]
        self.assertEqual(group_reads(), {mid: {"read": 0, "unread": 1}})

        self.api.return_value = {"readStates": {mid: {"readCount": 2, "readUserIds": ["12", "19"]}}}
        self.assertEqual(group_reads(), {mid: {"read": 0, "unread": 1}})
        self.assertEqual(self.api.call_count, 1)

        push = self.U.gateway.resolve_type(READ_PUSH)()
        push.pairs.add(chatId=chat, messageId=mid)
        self.adapter._pushes._push(READ_PUSH_CMD, push.SerializeToString(), None, None)

        self.assertEqual(group_reads(), {mid: {"read": 1, "unread": 0}})
        self.assertEqual(self.api.call_count, 2)
        self.history._pull_raw.assert_called_once()
        self.history._render.assert_called_once()
        self.adapter.chats_now.assert_called_once()

        self.history.invalidate(chat, recalled_id=mid)
        group_reads()
        self.assertEqual(self.history._pull_raw.call_count, 2)
        self.assertEqual(self.history._render.call_count, 2)
        self.assertEqual(self.adapter.chats_now.call_count, 2)

    def test_group_reader_action_checks_chat_and_owner_and_reuses_profiles(self):
        group = self.U.L.entities.Chat.GROUP
        self.adapter.cache_chat_profiles = lark.Feishu.cache_chat_profiles.__get__(self.adapter)
        author = "12"
        raw_chat = "31"

        def answer(method, params):
            if method == "messages.PullMessagesByIdsRequest":
                return {"messages": {"81": {**self.raw("81", sender=author), "chatId": raw_chat}}}
            if method == "chats.PullChatsByIdsRequest":
                return {"chats": {"31": {"type": group}}}
            if method == READ_REQUEST:
                return {"readStates": {"81": {"readCount": 2, "unreadCount": 1,
                                              "readUserIds": ["12", "19"], "unreadUserIds": ["20"]}}}
            self.assertEqual(method, "chats.PullChatChattersByIDsRequest")
            self.assertEqual(params["chatterIds"], [19, 20])
            return {"chatters": {
                "19": {"name": "乙", "avatar": {"thumbnail": {"urls": ["https://example.com/profile"]}}},
                "20": {"name": "丙"},
            }}

        self.api.side_effect = answer
        action = lambda: self.adapter.inbox_lark_action({"action": "readers", "chat_id": "31", "message_id": "81"})
        expected = {"group_readers": {
            "read": [{"name": "乙", "avatar": "https://example.com/profile"}],
            "unread": [{"name": "丙", "avatar": ""}],
        }}
        self.assertEqual(action(), expected)
        self.assertEqual(action(), expected)
        self.assertEqual(sum(name == "chats.PullChatChattersByIDsRequest" for (name, _), _ in self.api.call_args_list), 1)
        for author, raw_chat in (("19", "31"), ("12", "32")):
            self.api.reset_mock()
            with self.assertRaises(ValueError):
                action()
            self.assertEqual(self.api.call_count, 1)

    def test_existing_history_refresh_updates_watched_older_receipts_after_direct_or_sid_push(self):
        window = self.history._render("31", [self.raw("82", sender="12")])
        recent = self.history._render("31", [self.raw("83", sender="12")])
        read = False

        def answer(method, params):
            if method == "improto.PullPacketsBySidsRequest":
                return {"packets": {"5": {"cmd": READ_PUSH_CMD, "payload": payload}}}
            self.assertEqual(method, READ_REQUEST)
            return {"readStates": {pair["messageId"]: {
                ("readUserIds" if read and pair["messageId"] == "82" else "unreadUserIds"): ["19"],
            } for pair in params["pairs"]}}

        self.api.side_effect = answer
        receipts = self.history.receipts
        self.assertEqual(receipts.fetch("31", self.info, window, True), {"82": False})
        push = self.U.gateway.resolve_type(READ_PUSH)()
        push.pairs.add(chatId="31", messageId="82")
        payload = push.SerializeToString()

        def refresh(chat, *, locale):
            self.assertEqual(chat, "31")
            return recent, False, {"peer_reads": receipts.fetch(chat, self.info, recent, False)}

        self.history._read = Mock(side_effect=refresh)
        page = lambda: self.history.page("31")[1]["peer_reads"]
        self.assertEqual(page(), {"82": False, "83": False})
        read = True
        self.assertEqual(page(), {"82": False, "83": False})
        self.api.reset_mock()
        self.adapter._pushes._push(READ_PUSH_CMD, payload, None, None)
        self.adapter._pushes._push(READ_PUSH_CMD, payload, None, None)
        self.assertEqual(page(), {"82": True, "83": False})
        self.api.assert_called_once_with(READ_REQUEST, {
            "needUsers": True, "pairs": [{"chatId": "31", "messageId": "82"}],
        })
        self.assertEqual(page(), {"82": True, "83": False})
        self.assertEqual(self.api.call_count, 1)

        read = False
        self.adapter._pushes._push(CMD_PUSH_SID, b"", SimpleNamespace(sid="5", compactedSids=[]), None)
        self.assertEqual(page(), {"82": False, "83": False})
        self.assertEqual(self.api.call_count, 3)
        self.history._read.assert_called_once_with("31", locale="")


    def test_nonzero_gateway_status_warns_without_replacing_body_or_guessing_receipts(self):
        self.api.return_value = {"status": 403}
        with self.assertLogs("larkx", "WARNING") as logs:
            window = self.history._render("31", [self.raw("82", "保留正文", sender="12", parentId="70")])
            receipts = self.history.receipts.fetch("31", self.info, window, False)
        self.assertEqual(window[0][1]["text"], "保留正文")
        self.assertNotIn("reply_quote", window[0][1])
        self.assertEqual(receipts, {"82": None})
        self.assertIn("reply quotation lookup: gateway status 403", logs.output[0])
        self.assertIn("outgoing read receipts: gateway status 403", logs.output[1])

    def test_paging_beyond_watch_limit_keeps_latest_page_pushes_working(self):
        def window(start):
            return [(None, {"id": str(mid), "owner": True}) for mid in range(start, start + 12)]

        self.api.return_value = {}
        receipts = self.history.receipts
        self.history._read = Mock(side_effect=lambda chat, **options: (
            [], False, {"peer_reads": receipts.fetch(chat, self.info, window(100), False)}))
        self.history.page("31")
        for start in (88, 76, 64, 52, 40):
            older_page = receipts.fetch("31", self.info, window(start), True)
            self.assertEqual(set(older_page), {row["id"] for _, row in window(start)})
        self.assertEqual(len(receipts.watched["31"]), WATCH_MESSAGES)
        self.assertEqual(receipts.watched["31"][:12], [str(mid) for mid in range(111, 99, -1)])
        self.assertNotIn("51", receipts.watched["31"])
        self.history.page("31")
        self.history._read.assert_called_once_with("31", locale="")

        notice = self.U.gateway.resolve_type(READ_PUSH)()
        notice.pairs.add(chatId="31", messageId="100")
        self.adapter._pushes._push(READ_PUSH_CMD, notice.SerializeToString(), None, None)
        self.history.page("31")
        self.history._read.assert_called_once_with("31", locale="")
        self.assertEqual(self.api.call_args.args[1]["pairs"], [{"chatId": "31", "messageId": "100"}])

    def test_notice_during_receipt_read_is_refreshed_on_the_next_page(self):
        chat, mid = "31", "81"
        self.adapter.chats_now = Mock(return_value={chat: self.info})
        self.history._pull_raw = Mock(side_effect=lambda *_: ([self.raw(mid, sender="12")], {}))
        notice = {"chatId": chat, "messageId": mid}
        self.api.return_value = {"readStates": {mid: {"unreadUserIds": ["19"]}}}
        self.assertEqual(self.history.page(chat)[1]["peer_reads"], {mid: False})
        self.history.changed_receipts([notice])

        def update_during_read(*_):
            self.history.changed_receipts([notice])
            self.api.side_effect = None
            return {"readStates": {mid: {"readUserIds": ["19"]}}}

        self.api.side_effect = update_during_read
        self.assertEqual(self.history.page(chat)[1]["peer_reads"], {mid: True})
        self.assertEqual(self.history.page(chat)[1]["peer_reads"], {mid: False})
        self.assertEqual(self.api.call_count, 3)
        self.history._pull_raw.assert_called_once()

        self.history.changed_receipts([notice])
        client = SimpleNamespace(api=Mock())
        self.adapter._set_client(client, "19")
        self.assertEqual(self.history.page(chat), ([], None, False))
        self.adapter.history.changed_receipts([notice])
        self.assertIsNone(self.adapter.history.receipts.take_changes(chat))
        client.api.assert_not_called()
