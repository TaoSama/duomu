"""Gateway failures must not look like successful empty Feishu reads."""
import unittest
from types import SimpleNamespace
from unittest.mock import Mock

from test_adapter import U, lark
import agent_actions
import lark_inbox


class GatewayReadTests(unittest.TestCase):
    def setUp(self):
        self.adapter = lark.Feishu(U, "feishu", lambda _: None)
        self.adapter.client = object.__new__(U.client.LarkClient)
        self.adapter.me = "12"
        self.inbox = self.adapter.native_inbox

    def respond(self, replies, *, status=0):
        packets = {}
        for method, data in replies.items():
            cmd, _, response = U.gateway.resolve_cmd(method)
            payload = U.gateway.request_from_dict(response, data).SerializeToString()
            packets[cmd] = U.P.Packet(cmd=cmd, payload=payload).SerializeToString()
        fail = U.P.Packet(status=status, payload=b"invalid protobuf").SerializeToString()
        self.adapter.client._gateway_post = Mock(side_effect=lambda request: packets.get(request.cmd, fail))

    def test_read_endpoints_propagate_outer_gateway_status(self):
        ext = SimpleNamespace(_backend=lambda: self.adapter)
        for status in (429, 503):
            self.respond({}, status=status)
            for read in (
                    lambda: self.adapter.chats_now(["31"]),
                    lambda: self.adapter.history._pull_raw("31", {"lastMessagePosition": 42}, False, ""),
                    lambda: self.adapter.history._pull_raw("31", {"lastThreadPosition": 42}, True, ""),
                    lambda: self.inbox.message("31", "90"),
                    lambda: self.inbox.topic("31", "92"),
                    lambda: agent_actions.execute(ext, "read_message", {"chat": "31", "message_id": "90"}, ""),
            ):
                with self.subTest(status=status, read=read):
                    with self.assertRaisesRegex(lark_inbox.GatewayStatusError, f"gateway status {status}") as exc:
                        read()
                    self.assertEqual(exc.exception.code, "gateway_read_failed")

    def test_failed_comment_page_propagates_instead_of_returning_partial_topic(self):
        self.respond({"thread.PullThreadsByIDsRequest": {"threads": {"92": {
            "id": "92", "channelId": "31", "rootMessageId": "90", "replyCount": 2,
            "messageStartPosition": 1, "lastVisibleMessagePosition": 2,
        }}}}, status=503)
        with self.assertRaisesRegex(lark_inbox.GatewayStatusError, "gateway status 503"):
            self.inbox.comments("31", "92", "90")

    def test_failed_mentions_reads_never_cache_empty_results(self):
        self.respond({}, status=429)
        with self.assertRaisesRegex(lark_inbox.GatewayStatusError, "gateway status 429"):
            self.adapter.at_chats()
        unread = {"messages.PullUnreadAtMessageIdsRequest": {"messageIds": ["90"]}}
        self.respond(unread, status=503)
        with self.assertRaisesRegex(lark_inbox.GatewayStatusError, "gateway status 503"):
            self.adapter.at_chats()
        self.respond({**unread, "messages.PullMessagesByIdsRequest": {"messages": {"90": {"chatId": "31"}}}})
        self.assertEqual(self.adapter.at_chats(), {"31"})

    def test_failed_folded_read_keeps_cached_state_and_profile_rate_limit_backs_off(self):
        self.respond({}, status=429)
        self.adapter.names.put("feedcard:31", "folded")
        with self.assertLogs("larkx", "WARNING") as logs:
            self.adapter.refresh_folded(["31"])
            self.assertEqual(list(self.adapter.chat_profile_batches(self.adapter.client, "31", ["90"])), [])
        self.assertEqual(self.adapter.names.peek("feedcard:31"), "folded")
        self.assertEqual(len([line for line in logs.output if "gateway status 429" in line]), 2)
        self.adapter.client._gateway_post.reset_mock()
        self.assertEqual(list(self.adapter.chat_profile_batches(self.adapter.client, "31", ["90"])), [])
        self.adapter.client._gateway_post.assert_not_called()
