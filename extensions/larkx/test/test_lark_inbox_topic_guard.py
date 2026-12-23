"""Verify lark_inbox.Inbox.action('topic') distinguishes ordinary group messages from foreign topics."""

import os
import sys
import unittest
from types import SimpleNamespace

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))

import lark  # noqa: E402,F401
import lark_inbox  # noqa: E402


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


class TopicLookupGuardTests(unittest.TestCase):
    def setUp(self):
        self.api_calls = []
        self.topic_chats = {"32"}
        self.messages = {
            "90": {
                "id": "90", "chatId": "31", "chatType": _FakeMessage.GROUP, "type": _FakeMessage.TEXT,
                "rootId": "90", "threadId": "92", "threadMessageType": _FakeMessage.THREAD_ROOT_MESSAGE,
            },
            "96": {"id": "96", "chatId": "31", "chatType": _FakeMessage.GROUP, "type": _FakeMessage.TEXT},
            "97": {
                "id": "97", "chatId": "31", "chatType": _FakeMessage.GROUP, "type": _FakeMessage.TEXT,
                "rootId": "91", "parentId": "90", "threadId": "97", "position": 12,
            },
            "98": {
                "id": "98", "chatId": "31", "chatType": _FakeMessage.GROUP, "type": _FakeMessage.TEXT,
                "threadId": "98", "position": 13,
            },
        }
        client = SimpleNamespace(
            api=self._api,
            is_thread_chat=lambda chat: chat in self.topic_chats,
            auth=SimpleNamespace(user_id="12"),
        )
        adapter = SimpleNamespace(
            client=client,
            me="12",
            U=SimpleNamespace(L=SimpleNamespace(entities=SimpleNamespace(Message=_FakeMessage))),
            history=SimpleNamespace(
                thread_rows=lambda chat, reply, me: {},
                topic_root=lambda raw, tid, root, topic, setting: {**raw, "_root": root, "_thread": tid},
                read_boundary=lambda topic, stream, me: None,
                render_rows=lambda chat, rows, locale="": [
                    {"id": str(r["id"]), "root_id": r.get("_root", ""), "thread_id": r.get("_thread", "")}
                    for r in rows
                ],
            ),
        )
        self.inbox = lark_inbox.Inbox(adapter)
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

    def test_ordinary_group_message_with_placeholder_thread_id_reports_no_topic_not_foreign(self):
        for mid in ("96", "97", "98"):
            with self.subTest(mid=mid):
                self.api_calls.clear()
                with self.assertRaisesRegex(ValueError, "这条消息还没有可打开的话题"):
                    self.inbox.action({"action": "topic", "chat_id": "31", "message_id": mid})
                self.assertEqual([m for m, _ in self.api_calls], ["messages.PullMessagesByIdsRequest"])

    def test_real_topic_root_still_opens_and_foreign_message_still_rejected(self):
        res = self.inbox.action({"action": "topic", "chat_id": "31", "message_id": "90"})
        self.assertEqual(res["messages"], [{"id": "90", "root_id": "90", "thread_id": "92"}])
        with self.assertRaisesRegex(ValueError, "该消息不可操作或不属于当前会话"):
            self.inbox.action({"action": "topic", "chat_id": "32", "message_id": "90"})
        with self.assertRaisesRegex(ValueError, "该话题不可操作或不属于当前会话"):
            self.inbox.action({"action": "topic", "chat_id": "32", "thread_id": "92"})


if __name__ == "__main__":
    unittest.main()
