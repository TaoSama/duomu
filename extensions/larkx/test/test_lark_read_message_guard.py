"""Verify lark_inbox read_message gateway handling, topic placeholder re-resolution, and agent_actions original stripping."""

import json
import os
import sys
import unittest
from types import SimpleNamespace

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))

import agent_actions  # noqa: E402
import lark_inbox  # noqa: E402
import peer  # noqa: E402


class _FakeMessage:
    DELETED = 2
    SYSTEM = 6
    NORMAL = 1
    MODIFIED = 3
    TEXT = 4
    GROUP = 2
    P2P = 1
    THREAD_ROOT_MESSAGE = 1
    THREAD_REPLY_MESSAGE = 2


class _FakePacket:
    def __init__(self, cmd=0, status=0, payload=b""):
        self.cmd = cmd
        self.status = status
        self.payload = payload

    def SerializeToString(self):
        return json.dumps({
            "cmd": self.cmd,
            "status": self.status,
            "payload": self.payload.decode("utf-8") if isinstance(self.payload, bytes) else self.payload,
        }).encode("utf-8")

    @classmethod
    def FromString(cls, raw):
        data = json.loads(raw.decode("utf-8"))
        return cls(cmd=data.get("cmd", 0), status=data.get("status", 0), payload=data.get("payload", "").encode("utf-8"))


class _FakeGateway:
    def resolve_cmd(self, method):
        return (8, dict, dict)

    def request_from_dict(self, req_cls, data):
        return dict(data)

    def build_packet(self, cmd, req_id, req_msg=None):
        return _FakePacket(cmd=cmd, payload=json.dumps(req_msg or {}).encode("utf-8"))

    def response_to_dict(self, resp_cls, payload):
        return json.loads(payload.decode("utf-8"))


class ReadMessageAndTopicGuardTests(unittest.TestCase):
    def setUp(self):
        self.gateway_response = None
        self.recalled = set()
        self.api_calls = []
        self.messages = {
            "90": {
                "id": "90", "chatId": "31", "chatType": _FakeMessage.GROUP, "type": _FakeMessage.TEXT,
                "rootId": "90", "threadId": "92", "threadMessageType": _FakeMessage.THREAD_ROOT_MESSAGE,
            },
        }
        self.client = SimpleNamespace(
            _gateway_post=lambda pkt: self.gateway_response,
            api=self._api,
            is_thread_chat=lambda chat: False,
            auth=SimpleNamespace(user_id="12"),
        )
        self.adapter = SimpleNamespace(
            client=self.client,
            me="12",
            U=SimpleNamespace(
                L=SimpleNamespace(entities=SimpleNamespace(Message=_FakeMessage)),
                P=SimpleNamespace(Packet=_FakePacket),
                gateway=_FakeGateway(),
                ids=SimpleNamespace(generate_long_request_id=lambda: "req-1"),
            ),
            is_known_recalled=lambda chat, mid: (chat, mid) in self.recalled,
            _forget_recalled=lambda chat, mid, no_trace=False: self.recalled.add((chat, mid)),
            history=SimpleNamespace(
                thread_rows=lambda chat, reply, me: {},
                topic_root=lambda raw, tid, root, topic, setting: {**raw, "_root": root, "_thread": tid},
                read_boundary=lambda topic, stream, me: None,
                render_rows=lambda chat, rows, locale="": [
                    {"id": str(r["id"]), "root_id": r.get("_root", ""), "thread_id": r.get("_thread", ""), "text": r.get("text", "hi")}
                    for r in rows
                ],
            ),
        )
        self.inbox = lark_inbox.Inbox(self.adapter)
        self.inbox.enrich_reactions = lambda chat, msgs: None

    def _api(self, method, params):
        self.api_calls.append((method, params))
        if method == "messages.PullMessagesByIdsRequest":
            mid = params["messageIds"][0]
            raw = self.messages.get(mid)
            return {"messages": {mid: raw}} if raw else {"messages": {}}
        if method == "thread.PullThreadsByIDsRequest":
            tid = params["threadIds"][0]
            if tid == "92":
                return {
                    "threads": {"92": {"id": "92", "rootMessageId": "90", "channelId": "31", "replyCount": 0}},
                    "settings": {"92": {"isFollowV2": True}},
                }
            return {"threads": {}}
        raise AssertionError(method)

    def test_gateway_nonzero_status_and_empty_payload_never_raise_message_not_found(self):
        for label, pkt in (
            ("nonzero_status", _FakePacket(cmd=8, status=500, payload=b"")),
            ("empty_payload", _FakePacket(cmd=8, status=0, payload=b"")),
        ):
            with self.subTest(label=label):
                self.recalled.clear()
                self.gateway_response = pkt.SerializeToString()
                with self.assertRaises(ValueError) as ctx:
                    self.inbox.action({"action": "read_message", "chat_id": "31", "message_id": "90"})
                self.assertNotIsInstance(ctx.exception, peer.Error)
                self.assertFalse(self.recalled, "gateway error must not record recall tombstone")

    def test_authoritative_ok_payload_distinguishes_not_found_and_recalled(self):
        # Empty messages map with status=0 and valid payload IS authoritative message_not_found.
        self.gateway_response = _FakePacket(cmd=8, status=0, payload=json.dumps({"messages": {}}).encode("utf-8")).SerializeToString()
        with self.assertRaises(peer.Error) as ctx:
            self.inbox.action({"action": "read_message", "chat_id": "31", "message_id": "90"})
        self.assertEqual(ctx.exception.code, "message_not_found")

        # isRemoved=True records recall and raises message_recalled.
        self.recalled.clear()
        recalled_body = {"messages": {"90": {"id": "90", "chatId": "31", "type": _FakeMessage.TEXT, "isRemoved": True}}}
        self.gateway_response = _FakePacket(cmd=8, status=0, payload=json.dumps(recalled_body).encode("utf-8")).SerializeToString()
        with self.assertRaises(peer.Error) as ctx:
            self.inbox.action({"action": "read_message", "chat_id": "31", "message_id": "90"})
        self.assertEqual(ctx.exception.code, "message_recalled")
        self.assertIn(("31", "90"), self.recalled)

    def test_topic_action_clears_root_placeholder_and_retries_stale_thread_id(self):
        # Root placeholder: thread_id == message_id ("90") -> must re-resolve to native "92".
        self.api_calls.clear()
        res = self.inbox.action({"action": "topic", "chat_id": "31", "thread_id": "90", "message_id": "90"})
        self.assertEqual(res["messages"][0]["thread_id"], "92")

        # Stale thread_id ("999") alongside valid root message_id ("90") -> retries by re-resolving "92".
        self.inbox.invalidate("31")
        self.api_calls.clear()
        res2 = self.inbox.action({"action": "topic", "chat_id": "31", "thread_id": "999", "message_id": "90"})
        self.assertEqual(res2["messages"][0]["thread_id"], "92")

    def test_agent_actions_strip_view_original(self):
        fake_backend = SimpleNamespace(
            inbox_recent=lambda chat, before="": {
                "messages": [{
                    "id": "m1",
                    "text": "已撤回",
                    "view": {"kind": "recalled", "original": {"kind": "post", "nodes": [{"kind": "text", "text": "SECRET_ORIG"}]}},
                }],
            },
            inbox_lark_action=lambda params: {
                "messages": [{
                    "id": "m2",
                    "text": "已撤回",
                    "view": {"kind": "recalled", "original": {"kind": "post", "nodes": [{"kind": "text", "text": "SECRET_TOPIC_ORIG"}]}},
                }],
            },
        )
        fake_ext = SimpleNamespace(_backend=lambda: fake_backend)

        res_msgs = agent_actions._read_messages(fake_ext, {"chat": "31"}, "req-1")
        self.assertNotIn("original", res_msgs["items"][0]["messages"][0]["view"])

        res_topic = agent_actions._read_topic(fake_ext, {"chat": "31", "thread_id": "92"}, "req-2")
        self.assertNotIn("original", res_topic["items"][0]["messages"][0]["view"])


if __name__ == "__main__":
    unittest.main()
