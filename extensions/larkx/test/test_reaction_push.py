"""Tests for larkx reaction push handling and channel.reaction forwarding."""
from concurrent.futures import ThreadPoolExecutor
import os
import sys
import threading
import types
import unittest
from unittest.mock import MagicMock

ADAPTER = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", "pkg", "adapter"))
if ADAPTER not in sys.path:
    sys.path.insert(0, ADAPTER)

import lark  # noqa: E402
import lark_ws  # noqa: E402
import main as larkx_main  # noqa: E402


class _FakeProto:
    def __init__(self, data):
        self._data = data

    @classmethod
    def FromString(cls, payload):
        return cls(payload)


def _stub_upstream():
    return types.SimpleNamespace(
        L=types.SimpleNamespace(
            entities=types.SimpleNamespace(
                Message=types.SimpleNamespace(DELETED=2, SYSTEM=5),
            )
        ),
        decoders=types.SimpleNamespace(
            is_thread_chat=lambda info: bool(info and info.get("chatMode") == 3),
        ),
        gateway=types.SimpleNamespace(resolve_type=lambda name: _FakeProto),
    )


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
            trigger="", ignored=False, working_reaction="",
            other_trigger="", other_trigger_enabled=False, defer_group=False,
            watch_reactions={}, watch_reaction_scope=None,
        )
        ext.handle("channel.settings", {
            "trigger": "/ai",
            "watch_reactions": {"THUMBSUP": 3, "BAD": 0},
            "watch_reaction_scope": {"dm": True, "chats": ["Team Group"]},
        })
        self.assertEqual(ext.watch_reactions, {"THUMBSUP": 3})
        self.assertEqual(ext.backend.watch_reactions, {"THUMBSUP": 3})
        self.assertEqual(ext.backend.watch_reaction_scope, {"dm": True, "chats": ["Team Group"]})

        ev = {"chat_id": "100", "message_id": "200", "key": "THUMBSUP", "count": 3}
        self.assertTrue(ext._reaction_received(ev))
        self.assertEqual(calls, [("channel.reaction", {"contribution": "larkx", "event": ev})])

        stop = threading.Event()
        stop.set()
        self.assertFalse(ext._reaction_received(ev, stop))
        self.assertEqual(len(calls), 1)


class FeishuReactionFlowTests(unittest.TestCase):
    def _make_feishu(self, *, chat_name="Team Group", chat_info=None, pull_count=3, self_reacted=False):
        f = lark.Feishu(_stub_upstream(), "feishu", lambda saved: None)
        client = MagicMock()
        info = chat_info if chat_info is not None else {"type": 2, "name": chat_name, "isRemind": True}
        client.get_chat_info.return_value = info
        client.get_user_name.side_effect = lambda uid, chat: {"u1": "Alice", "u2": "Bob", "u3": "Carol", "u_pm": "PM"}.get(uid, "")

        def api(method, params):
            if method == "reactions.PullReactionsRequest":
                return {
                    "messageReactions": [{
                        "messageId": "7001",
                        "reactions": [{
                            "type": "THUMBSUP",
                            "count": pull_count,
                            "userIds": ["101", "102", "103"],
                            "chatterIds": [],
                        }],
                    }],
                    "selfReactionStatus": (
                        [{"messageId": "7001", "reactionType": "THUMBSUP", "userId": "999", "isCancelled": False, "nanoUpdateTime": 1}]
                        if self_reacted else []
                    ),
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

    def test_empty_watch_reactions_does_not_invalidate_inbox_or_pull(self):
        f, client = self._make_feishu()
        inbox = MagicMock()
        f.native_inbox = inbox
        emitted = []
        f.on_reaction = emitted.append

        f._on_reactions({"messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 5}]}]})
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(emitted, [])
        client.api.assert_not_called()
        inbox.invalidate.assert_not_called()

    def test_filters_cancelled_self_below_threshold_dedups_and_emits_on_match(self):
        f, client = self._make_feishu()
        emitted = []
        f.on_reaction = emitted.append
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
        self.assertFalse(ev["topic_group"])
        self.assertEqual(ev["reactors"], [
            {"id": "101", "name": "Alice"},
            {"id": "102", "name": "Bob"},
            {"id": "103", "name": "Carol"},
        ])

        # Duplicate push with the same signature is deduplicated without another PullReactionsRequest.
        calls_before = client.api.call_count
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3, "userIds": ["101"]}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 1)
        self.assertEqual(client.api.call_count, calls_before)

    def test_emits_again_when_count_grows_after_mine_or_reactors_change_at_same_count(self):
        state = {"count": 3, "users": ["999", "101", "102"]}
        f, client = self._make_feishu(self_reacted=True)
        base_api = client.api.side_effect

        def dynamic_api(method, params):
            if method == "reactions.PullReactionsRequest":
                return {
                    "messageReactions": [{
                        "messageId": "7001",
                        "reactions": [{"type": "THUMBSUP", "count": state["count"], "userIds": list(state["users"]), "chatterIds": []}],
                    }],
                    "selfReactionStatus": [
                        {"messageId": "7001", "reactionType": "THUMBSUP", "userId": "999", "isCancelled": False, "nanoUpdateTime": 1}
                    ],
                }
            if method == "chats.PullChatChattersByIDsRequest":
                return {
                    "chatters": {
                        "101": {"localizedName": "Alice"},
                        "102": {"localizedName": "Bob"},
                        "103": {"localizedName": "Carol"},
                        "104": {"localizedName": "Dave"},
                    }
                }
            return base_api(method, params)

        client.api.side_effect = dynamic_api
        emitted = []
        f.on_reaction = emitted.append
        f.watch_reactions = {"THUMBSUP": 3}

        # 1. First hit with mine=True at count=3.
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "102"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 1)
        self.assertTrue(emitted[0]["mine"])
        self.assertEqual(emitted[0]["count"], 3)

        # 2. Same count=3, but another reactor (103) replaced 102 -> must still emit.
        state["users"] = ["999", "101", "103"]
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 2)
        self.assertEqual([r["id"] for r in emitted[1]["reactors"]], ["999", "101", "103"])

        # 3. Count grows to 5 after mine=True -> must still emit for higher-threshold / allowlist rules.
        state["count"] = 5
        state["users"] = ["999", "101", "103", "102", "104"]
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 5}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "104"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 3)
        self.assertEqual(emitted[2]["count"], 5)

    def test_scope_prefilter_skips_unmatched_group_without_pulling_reactions(self):
        f, client = self._make_feishu(chat_name="Other Random Group")
        emitted = []
        f.on_reaction = emitted.append
        f.watch_reactions = {"THUMBSUP": 3}
        f.watch_reaction_scope = {"dm": True, "all_groups": False, "chats": ["Team Group"]}

        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(emitted, [])
        # PullReactionsRequest must never be called for an out-of-scope chat.
        for call in client.api.call_args_list:
            self.assertNotEqual(call.args[0], "reactions.PullReactionsRequest")

    def test_cancel_clears_push_seen_so_re_react_back_to_threshold_emits(self):
        state = {"count": 2, "users": ["101", "102"]}
        f, client = self._make_feishu(pull_count=2)
        base_api = client.api.side_effect

        def dynamic_api(method, params):
            if method == "reactions.PullReactionsRequest":
                return {
                    "messageReactions": [{
                        "messageId": "7001",
                        "reactions": [{"type": "THUMBSUP", "count": state["count"], "userIds": list(state["users"]), "chatterIds": []}],
                    }],
                    "selfReactionStatus": [],
                }
            return base_api(method, params)

        client.api.side_effect = dynamic_api
        emitted = []
        f.on_reaction = emitted.append
        f.watch_reactions = {"THUMBSUP": 2}

        # 1. Push with count=2, actor=102, no userIds in push payload -> emits [101, 102].
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 2}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "102"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 1)

        # 2. 101 cancels, 103 reacts, then 102 cancels and re-reacts back to count=2 ->
        #    same push_sig (2, "102", ()) must not be swallowed because cancel cleared _reaction_seen.
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 1}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": True, "type": "THUMBSUP", "reactionChatterId": "102"}},
        })
        state["users"] = ["103", "102"]
        f._on_reactions({
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 2}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "102"}},
        })
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 2)
        self.assertEqual([r["id"] for r in emitted[1]["reactors"]], ["103", "102"])

    def test_failed_delivery_does_not_mark_seen_or_emitted(self):
        f, client = self._make_feishu()
        emitted = []
        fail_first = {"fail": True}

        def on_reaction(ev):
            if fail_first["fail"]:
                fail_first["fail"] = False
                return False
            emitted.append(ev)
            return True

        f.on_reaction = on_reaction
        f.watch_reactions = {"THUMBSUP": 3}

        payload = {
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3, "userIds": ["101"]}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
        }
        # First delivery fails (returns False): must NOT commit _reaction_seen or _reaction_emitted.
        f._on_reactions(payload)
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(emitted, [])

        # Retry push with the identical signature must still deliver once the hub is back.
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions(payload)
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 1)
        self.assertEqual(emitted[0]["count"], 3)

    def test_failed_pull_detail_does_not_commit_seen_so_retry_pulls_full_reactors(self):
        f, client = self._make_feishu()
        base_api = client.api.side_effect
        pull_state = {"fail": True}

        def flaky_api(method, params):
            if method == "reactions.PullReactionsRequest" and pull_state["fail"]:
                pull_state["fail"] = False
                raise RuntimeError("transient network error")
            return base_api(method, params)

        client.api.side_effect = flaky_api
        emitted = []
        f.on_reaction = lambda ev: emitted.append(ev) or True
        f.watch_reactions = {"THUMBSUP": 3}

        payload = {
            "messageReactions": [{"messageId": "7001", "reactions": [{"type": "THUMBSUP", "count": 3, "userIds": ["101"]}]}],
            "reactionExtraInfos": {"7001": {"isCancelled": False, "type": "THUMBSUP", "reactionChatterId": "103"}},
        }
        # First attempt fails PullReactionsRequest: emits fallback without locking _reaction_seen.
        f._on_reactions(payload)
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 1)
        self.assertEqual([r["id"] for r in emitted[0]["reactors"]], ["101"])

        # Same push arriving again must retry PullReactionsRequest and emit full reactors.
        f._reaction_event_pool = ThreadPoolExecutor(max_workers=2)
        f._on_reactions(payload)
        f._reaction_event_pool.shutdown(wait=True)
        self.assertEqual(len(emitted), 2)
        self.assertEqual([r["id"] for r in emitted[1]["reactors"]], ["101", "102", "103"])


if __name__ == "__main__":
    unittest.main()
