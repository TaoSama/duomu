"""Tests for larkx reaction push handling and channel.reaction forwarding."""
import os
import sys
import threading
import types
import unittest
from unittest.mock import MagicMock

ADAPTER = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "pkg", "adapter"))
if ADAPTER not in sys.path:
    sys.path.insert(0, ADAPTER)

import lark_ws  # noqa: E402
import main as larkx_main  # noqa: E402


class _FakeProto:
    def __init__(self, data):
        self._data = data

    @classmethod
    def FromString(cls, payload):
        return cls(payload)


class ReactionPushStreamTests(unittest.TestCase):
    def test_push_dispatches_cmd_27_directly_and_from_sid(self):
        received = []
        U = types.SimpleNamespace(
            gateway=types.SimpleNamespace(resolve_type=lambda name: _FakeProto),
            decoders=types.SimpleNamespace(protobuf_to_dict=lambda msg: {"decoded": msg._data}),
        )
        client = MagicMock()
        client.api.return_value = {
            "packets": {
                "1": {"cmd": lark_ws.CMD_PUSH_REACTIONS, "payload": b"from-sid"},
            }
        }
        stream = lark_ws.PushStream(
            U, threading.Lock(), lambda: client,
            deliver=lambda *a: None, deliver_doc_comments=lambda *a: None,
            on_reactions=received.append,
        )
        stream._push(lark_ws.CMD_PUSH_REACTIONS, b"direct", None, lambda m: None)
        pkt = types.SimpleNamespace(sid="s1", compactedSids=[])
        stream._push(lark_ws.CMD_PUSH_SID, b"", pkt, lambda m: None)
        self.assertEqual(received, [{"decoded": b"direct"}, {"decoded": b"from-sid"}])


class ReactionSettingsAndForwardTests(unittest.TestCase):
    def test_channel_settings_updates_watch_reactions_and_forwards_event(self):
        ext = larkx_main.Extension()
        calls = []
        ext.peer = types.SimpleNamespace(call=lambda method, params: calls.append((method, params)) or {})
        ext.backend = types.SimpleNamespace(
            _mu=threading.Lock(),
            trigger="", ignored=False, working_reaction="",
            other_trigger="", other_trigger_enabled=False, defer_group=False,
            watch_reactions={},
        )
        ext.handle("channel.settings", {
            "trigger": "/ai",
            "watch_reactions": {"THUMBSUP": 3, "BAD": 0},
        })
        self.assertEqual(ext.watch_reactions, {"THUMBSUP": 3})
        self.assertEqual(ext.backend.watch_reactions, {"THUMBSUP": 3})

        ev = {"chat_id": "100", "message_id": "200", "key": "THUMBSUP", "count": 3}
        self.assertTrue(ext._reaction_received(ev))
        self.assertEqual(calls, [("channel.reaction", {"contribution": "larkx", "event": ev})])

        stop = threading.Event()
        stop.set()
        self.assertFalse(ext._reaction_received(ev, stop))
        self.assertEqual(len(calls), 1)


UPSTREAM = os.environ.get("LARKX_UPSTREAM")
if UPSTREAM:
    DEPS = os.environ.get("LARKX_DEPS")
    if DEPS and DEPS not in sys.path:
        sys.path.insert(0, DEPS)
    import lark  # noqa: E402

    class FeishuReactionFlowTests(unittest.TestCase):
        def _make_feishu(self):
            U = lark.load_upstream(UPSTREAM, "/tmp", "feishu")
            f = lark.Feishu(U, "feishu", lambda saved: None)
            client = MagicMock()
            client.get_chat_info.return_value = {"type": 2, "name": "Team Group", "isRemind": True}
            client.get_user_name.side_effect = lambda uid, chat: {"u1": "Alice", "u2": "Bob", "u3": "Carol", "u_pm": "PM"}.get(uid, "")

            def api(method, params):
                if method == "reactions.PullReactionsRequest":
                    return {
                        "messageReactions": [{
                            "messageId": "7001",
                            "reactions": [{
                                "type": "THUMBSUP",
                                "count": 3,
                                "userIds": ["101", "102", "103"],
                                "chatterIds": [],
                            }],
                        }],
                        "selfReactionStatus": [],
                    }
                if method == "chats.PullChatChattersByIDsRequest":
                    return {
                        "chatters": {
                            "101": {"localizedName": "Alice"},
                            "102": {"localizedName": "Bob"},
                            "103": {"localizedName": "Carol"},
                        }
                    }
                if method == "feed.PullFeedCardsByIdsRequest":
                    return {"cards": {}}
                return {}

            client.api.side_effect = api
            f._set_client(client, "999")
            f._remember_meta("7001", {
                "chat_id": "5001", "p2p": False, "sender": "u_pm", "sender_name": "PM",
                "owner": False, "preview": "Release ready", "root_id": "", "thread": "7001", "at": "2026-12-15T08:00:00Z",
            })
            return f, client

        def test_filters_cancelled_self_below_threshold_and_emits_on_match(self):
            f, client = self._make_feishu()
            emitted = []
            f.on_reaction = emitted.append

            # Empty watch_reactions -> zero RPCs.
            f._on_reactions({"messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 5}]}]})
            f._reaction_event_pool.shutdown(wait=True)
            self.assertEqual(emitted, [])
            client.api.assert_not_called()

            # Re-open pool with watch_reactions={"THUMBSUP": 3}.
            from concurrent.futures import ThreadPoolExecutor
            f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
            f.watch_reactions = {"THUMBSUP": 3}

            # Cancelled -> ignored.
            f._on_reactions({
                "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3}]}],
                "reactionExtraInfos": {"7001": {"isCancelled": True, "type": "THUMBSUP", "reactionChatterId": "101"}},
            })
            # Self actor -> ignored.
            f._on_reactions({
                "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3}]}],
                "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "999"}},
            })
            # Below threshold -> ignored.
            f._on_reactions({
                "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 2}]}],
                "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "102"}},
            })
            # Threshold reached -> emits full event with reactor names.
            f._on_reactions({
                "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3, "userIds": ["101"]}]}],
                "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
            })
            f._reaction_event_pool.shutdown(wait=True)

            self.assertEqual(len(emitted), 1)
            ev = emitted[0]
            self.assertEqual(ev["chat_id"], "5001")
            self.assertEqual(ev["chat"], "Team Group")
            self.assertEqual(ev["chat_kind"], "group")
            self.assertEqual(ev["message_id"], "7001")
            self.assertEqual(ev["key"], "THUMBSUP")
            self.assertEqual(ev["count"], 3)
            self.assertFalse(ev["mine"])
            self.assertEqual(ev["reactors"], [
                {"id": "101", "name": "Alice"},
                {"id": "102", "name": "Bob"},
                {"id": "103", "name": "Carol"},
            ])


if __name__ == "__main__":
    unittest.main()
