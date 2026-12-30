"""Tests for Feishu read-receipt sync (seen messageIds + maxPosition), 429 retry, and reply cache invalidation."""
import types
import unittest
from unittest import mock

import requests

from test_adapter import U, lark
import lark_conversations
import lark_inbox


class FakeFeishuReadGateway:
    """Fake Feishu gateway separating chat readPosition from per-message read receipts.

    PutReadMessagesRequest with maxPosition alone advances chat.readPosition (own badge),
    while sender-visible read receipts only update for messageIds explicitly supplied.
    """

    def __init__(self, chats, messages_by_id, *, fail_puts=None, fail_pulls=None):
        self.chats = {cid: dict(info) for cid, info in chats.items()}
        self.messages_by_id = {str(mid): dict(msg) for mid, msg in messages_by_id.items()}
        self.peer_read_ids = set()
        self.put_calls = []
        self.pull_id_calls = []
        self.pull_pos_calls = []
        self.fail_puts = list(fail_puts or [])
        self.fail_pulls = list(fail_pulls or [])

    def api(self, name, data):
        if name == "chats.PullChatsByIdsRequest":
            return {"chats": {cid: dict(self.chats[cid]) for cid in data.get("chatIds") or [] if cid in self.chats}}
        if name == "messages.PullMessagesByIdsRequest":
            ids = [str(m) for m in data.get("messageIds") or []]
            self.pull_id_calls.append(ids)
            if self.fail_pulls:
                err = self.fail_pulls.pop(0)
                if err is not None:
                    raise err
            return {"messages": {mid: dict(self.messages_by_id[mid]) for mid in ids if mid in self.messages_by_id}}
        if name == "messages.PullMessagesByPositionsRequest":
            self.pull_pos_calls.append((str(data.get("chatId") or ""), list(data.get("positions") or [])))
            return {"messages": {}}
        return {}

    def gateway_post(self, packet):
        cmd_put, req_put, resp_put = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
        if packet.cmd == cmd_put:
            if self.fail_puts:
                err = self.fail_puts.pop(0)
                if err is not None:
                    raise err
            req = U.gateway.response_to_dict(req_put, packet.payload)
            cid = str(req.get("chatId") or "")
            max_pos = req.get("maxPosition")
            mids = [str(m) for m in req.get("messageIds") or []]
            self.put_calls.append({"chatId": cid, "maxPosition": max_pos, "messageIds": mids})
            chat = self.chats.setdefault(cid, {"chatMode": 1, "readPosition": -1, "lastMessagePosition": 0})
            if max_pos is not None:
                chat["readPosition"] = max(int(chat.get("readPosition", -1)), int(max_pos))
            for mid in mids:
                self.peer_read_ids.add(mid)
            return U.P.Packet(payload=resp_put(readPosition=chat["readPosition"]).SerializeToString()).SerializeToString()
        cmd_chats, req_chats, resp_chats = U.gateway.resolve_cmd("chats.PullChatsByIdsRequest")
        if packet.cmd == cmd_chats:
            req = U.gateway.response_to_dict(req_chats, packet.payload)
            found = {cid: dict(self.chats[cid]) for cid in req.get("chatIds") or [] if cid in self.chats}
            payload = U.gateway.request_from_dict(resp_chats, {"chats": found})
            return U.P.Packet(payload=payload.SerializeToString()).SerializeToString()
        raise AssertionError(f"unexpected gateway cmd {packet.cmd}")


def _make_adapter(gw, me="123"):
    f = lark.Feishu(U, "feishu", lambda d: None)
    f.client = types.SimpleNamespace(api=gw.api, _gateway_post=gw.gateway_post)
    f.me = me
    return f


def _msg(mid, chat, sender, pos, *, msg_type=4, status=1, removed=False, thread_type=0):
    row = {
        "id": str(mid),
        "chatId": str(chat),
        "fromId": str(sender),
        "position": int(pos),
        "type": msg_type,
        "status": status,
    }
    if removed:
        row["isRemoved"] = True
    if thread_type:
        row["threadMessageType"] = thread_type
    return row


class ReadSyncMessageIdsTest(unittest.TestCase):
    def test_mark_read_through_sends_only_seen_peer_ids_and_excludes_unseen_own_recalled_system_topic(self):
        chat = "6618084518127468814"
        M = U.L.entities.Message
        msgs = {
            "101": _msg("101", chat, "peer", 101),  # seen peer message #1
            "102": _msg("102", chat, "peer", 102),  # UNSEEN middle message — NOT passed in message_ids
            "103": _msg("103", chat, "123", 103),   # own reply (filtered out)
            "104": _msg("104", chat, "peer", 104, msg_type=lark_conversations.MSG_SYSTEM),  # system (filtered)
            "105": _msg("105", chat, "peer", 105, removed=True),  # recalled (filtered)
            "106": _msg("106", chat, "peer", 106),  # seen peer message #2 (target)
            "999": _msg("999", chat, "peer", -3, thread_type=M.THREAD_REPLY_MESSAGE),  # topic reply (filtered)
            "888": _msg("888", "other-chat", "peer", 101),  # wrong chat (filtered)
        }
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 100, "lastMessagePosition": 106}},
            msgs,
        )
        f = _make_adapter(gw)

        f.mark_read_through(
            chat,
            "123",
            106,
            message_ids=["101", "103", "104", "105", "106", "999", "888", "not-a-num"],
        )

        self.assertEqual(gw.chats[chat]["readPosition"], 106)
        self.assertEqual(gw.pull_pos_calls, [], "must never backfill unseen messages by position range")
        self.assertEqual(gw.peer_read_ids, {"101", "106"})
        self.assertNotIn("102", gw.peer_read_ids, "unseen middle message must not be marked read")
        self.assertEqual(len(gw.put_calls), 1)
        self.assertEqual(gw.put_calls[0]["maxPosition"], 106)
        self.assertEqual(gw.put_calls[0]["messageIds"], ["101", "106"])

    def test_mark_read_through_keeps_seen_ids_past_contiguous_position(self):
        # Offline merge: contiguous read reached 12 (111,112), then user viewed 14,15 (114,115) while 13 unseen.
        # Adapter must submit all 4 seen IDs without advancing maxPosition past 12 or dropping 114/115.
        chat = "7001"
        msgs = {str(100 + p): _msg(str(100 + p), chat, "peer", p) for p in range(11, 16)}
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 10, "lastMessagePosition": 15}},
            msgs,
        )
        f = _make_adapter(gw)

        f.mark_read_through(chat, "123", 12, message_ids=["111", "112", "114", "115"])

        self.assertEqual(gw.chats[chat]["readPosition"], 12)
        self.assertEqual(gw.peer_read_ids, {"111", "112", "114", "115"})
        self.assertNotIn("113", gw.peer_read_ids, "unseen middle message 113 must stay unread")
        self.assertEqual(gw.put_calls, [{"chatId": chat, "maxPosition": 12, "messageIds": ["111", "112", "114", "115"]}])

    def test_adapter_rpc_connector_read_seen_dispatches_without_max_position(self):
        import main as adapter_main
        ext = adapter_main.Extension(types.SimpleNamespace())
        calls = []
        ext.account = "user"
        ext.backend = types.SimpleNamespace(
            mark_read_through=lambda chat, account, pos, message_ids=None: calls.append((chat, account, pos, list(message_ids or [])))
        )
        res = ext.handle("connector.read.seen", {"chat": "7001", "account": "123", "message_ids": ["114", "115"]})
        self.assertEqual(res, {})
        self.assertEqual(calls, [("7001", "123", -1, ["114", "115"])])

    def test_mark_read_through_message_ids_only_keeps_max_position_unchanged(self):
        # Direct reply while unseen messages exist above: position=-1 reports only seen/replied IDs.
        chat = "7001"
        msgs = {
            "120": _msg("120", chat, "peer", 120),
            "121": _msg("121", chat, "peer", 121),
            "122": _msg("122", chat, "123", 122),
        }
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 100, "lastMessagePosition": 122}},
            msgs,
        )
        f = _make_adapter(gw)

        f.mark_read_through(chat, "123", -1, message_ids=["120", "121", "122"])

        self.assertEqual(gw.chats[chat]["readPosition"], 100, "must not advance maxPosition over unseen messages")
        self.assertEqual(gw.peer_read_ids, {"120", "121"})
        self.assertEqual(len(gw.put_calls), 1)
        self.assertIsNone(gw.put_calls[0]["maxPosition"])
        self.assertEqual(gw.put_calls[0]["messageIds"], ["120", "121"])

    def test_mark_read_batch_does_not_backfill_unseen_message_ids(self):
        chat = "7002"
        msgs = {str(p): _msg(str(p), chat, "peer", p) for p in range(11, 16)}
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 10, "lastMessagePosition": 15,
                    "readPositionBadgeCount": 10, "lastMessagePositionBadgeCount": 15}},
            msgs,
        )
        f = _make_adapter(gw)

        res = f.mark_read_batch([chat], targets={chat: {"account": "123", "position": 15, "max_badge": 15}})

        self.assertEqual(res["marked"], [chat])
        self.assertEqual(gw.pull_pos_calls, [])
        self.assertEqual(gw.pull_id_calls, [])
        self.assertEqual(gw.peer_read_ids, set(), "list mark-all-read must not report unseen messageIds")
        self.assertEqual(gw.put_calls, [{"chatId": chat, "maxPosition": 15, "messageIds": []}])

    def test_mark_read_through_chunks_over_batch_limit_without_advancing_max_position_early(self):
        chat = "7003"
        msgs = {str(pos): _msg(str(pos), chat, "peer", pos) for pos in range(1, 141)}
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 0, "lastMessagePosition": 140}},
            msgs,
        )
        f = _make_adapter(gw)

        f.mark_read_through(chat, "123", 140, message_ids=[str(pos) for pos in range(1, 141)])

        self.assertEqual(len(gw.put_calls), 2)
        self.assertEqual(len(gw.put_calls[0]["messageIds"]), 100)
        self.assertIsNone(gw.put_calls[0]["maxPosition"], "first chunk must not advance maxPosition early")
        self.assertEqual(len(gw.put_calls[1]["messageIds"]), 40)
        self.assertEqual(gw.put_calls[1]["maxPosition"], 140)
        self.assertEqual(len(gw.peer_read_ids), 140)

    def test_mark_read_through_retries_on_http_and_gateway_429(self):
        chat = "7004"
        http_429 = requests.exceptions.HTTPError("429 Too Many Requests")
        http_429.response = types.SimpleNamespace(status_code=429)
        gw_429 = lark_inbox.GatewayStatusError(429)
        msgs = {"11": _msg("11", chat, "peer", 11)}
        gw = FakeFeishuReadGateway(
            {chat: {"chatMode": 1, "readPosition": 10, "lastMessagePosition": 11}},
            msgs,
            fail_pulls=[gw_429],
            fail_puts=[http_429],
        )
        f = _make_adapter(gw)

        with mock.patch.object(lark_conversations, "MARK_READ_429_WAITS", (0.001, 0.001)):
            f.mark_read_through(chat, "123", 11, message_ids=["11"])

        self.assertEqual(gw.chats[chat]["readPosition"], 11)
        self.assertEqual(gw.peer_read_ids, {"11"})

    def test_plain_reply_invalidates_history_and_native_inbox_caches(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.client = types.SimpleNamespace(auth=types.SimpleNamespace(region=U.region.get_region("feishu")))
        f.me = "123"
        f.history = mock.MagicMock()
        f.native_inbox = mock.MagicMock()
        f._put = mock.MagicMock(return_value="sent-1")

        mid = f.post("7006", "hello", reply_mode="")

        self.assertEqual(mid, "sent-1")
        f.history.invalidate.assert_called_once_with("7006")
        f.native_inbox.invalidate.assert_called_once_with("7006")


if __name__ == "__main__":
    unittest.main()
