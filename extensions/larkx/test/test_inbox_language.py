"""Verify the language of native inbox reads, including the warm read caches."""

import json
import os
from pathlib import Path
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import lark
import main
import peer
import forward_view
from recall_cache import RecallCache

UPSTREAM = os.environ.get("LARKX_UPSTREAM")


@unittest.skipUnless(UPSTREAM, "LARKX_UPSTREAM not set")
class InboxLanguageTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.U = lark.load_upstream(UPSTREAM, directory.name, "feishu")
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.gateway = Mock(side_effect=self.api)
        self.bot_profile = {}
        self.directory = directory.name
        self.adapter._set_client(SimpleNamespace(api=self.gateway, _gateway_post=self.gateway_post), "12")
        self.adapter.emojis = lambda: {}
        self.adapter.user_name = lambda uid, chat: "Fixture Bot"
        self.adapter.user_pictures = lambda chat, uids: {}
        self.ext = main.Extension()
        self.ext.backend, self.ext.account = self.adapter, "Fixture"

    def raw(self, mid="90", **extra):
        e = self.U.L.entities
        card = {"i18n_elements": {
            "ZH-cn": [{"tag": "markdown", "content": "示例内容"}],
            "EN_us": [{"tag": "markdown", "content": "Example content"}],
        }}
        return {
            "id": mid, "chatId": "31", "fromId": "19", "fromType": e.Message.BOT,
            "type": e.Message.CARD, "content": e.CardContent(jsonCard=json.dumps(card)).SerializeToString(),
            **extra,
        }

    def api(self, method, params):
        if method == "chats.PullChatsByIdsRequest":
            info = {"lastMessagePosition": 20}
            if self.bot_profile:
                info["type"] = self.U.L.entities.Chat.P2P
            return {"chats": {"31": info}}
        if method in ("chats.PullChatChattersRequest", "chats.PullChatChattersByIDsRequest"):
            return {"chatters": self.bot_profile}
        if method == "messages.PullMessagesByPositionsRequest":
            return {"messages": {str(params["positions"][0]): self.raw()}}
        if method == "messages.PullMessagesByIdsRequest":
            return {"messages": {mid: self.raw(mid) for mid in params["messageIds"]}}
        if method == "thread.PullThreadsByIDsRequest":
            return {"threads": {"92": {"id": "92", "channelId": "31", "rootMessageId": "90"}},
                    "rootMessages": {"90": self.raw()}}
        if method in ("reactions.PullReactionsRequest", "reactions.PullUserMRUReactionsRequest"):
            return {}
        raise AssertionError(method)

    def gateway_post(self, packet):
        method = "messages.PullMessagesByIdsRequest"
        gateway = self.U.gateway
        command, request, response = gateway.resolve_cmd(method)
        self.assertEqual(packet.cmd, command)
        params = gateway.response_to_dict(request, packet.payload)
        body = response()
        for mid, raw in self.gateway(method, params)["messages"].items():
            body.messages[mid].CopyFrom(self.U.L.entities.Message(**raw))
        return self.U.P.Packet(cmd=command, payload=body.SerializeToString()).SerializeToString()

    def window(self, lang, before=""):
        return self.ext.handle("connector.inbox.recent", {"chat_id": "31", "before": before, "lang": lang})

    def topic(self, lang):
        return self.ext.handle("connector.inbox.lark_action", {"chat_id": "31", "thread_id": "92", "message_id": "90",
                                                              "action": "topic", "lang": lang})

    def assert_message(self, result, expected):
        message, = result["messages"]
        self.assertEqual(message["view"]["nodes"][0]["text"], expected)

    def calls(self, method):
        return sum(call.args[0] == method for call in self.gateway.call_args_list)

    def test_recent_selects_language_and_reuses_only_its_own_window(self):
        self.assert_message(self.window("zh"), "示例内容")
        self.assert_message(self.window("en"), "Example content")
        self.assert_message(self.window("zh"), "示例内容")
        self.assertEqual(self.calls("messages.PullMessagesByPositionsRequest"), 2)
        self.adapter.history.invalidate("31")
        self.assert_message(self.window("zh"), "示例内容")
        self.assert_message(self.window("en"), "Example content")
        self.assertEqual(self.calls("messages.PullMessagesByPositionsRequest"), 4)

    def test_locale_header_is_scoped_to_native_message_reads(self):
        url = "https://example.invalid/gateway"
        calls = []

        def gateway(method, params):
            if method == "messages.PullMessagesByPositionsRequest":
                lark.gateway_post(url, headers={"x-command": "43"})
                calls.append(request.call_args.kwargs["headers"].get("locale"))
                lark.gateway_post(url, headers={"x-command": "6001"})
                self.assertNotIn("locale", request.call_args.kwargs["headers"])
            return self.api(method, params)

        self.gateway.side_effect = gateway
        with patch("feishu_reads.post") as request, patch("requests.post", request):
            self.window("zh")
            self.window("en")
            self.window("zh")
            lark.gateway_post(url, headers={"x-command": "8"})
            self.assertNotIn("locale", request.call_args.kwargs["headers"])
        self.assertEqual(calls, ["zh_CN", "en_US"])

    def test_older_preview_retry_stays_in_its_language(self):
        self.adapter.history.previews.enrich = Mock(return_value=True)
        for lang, body in [("zh", "示例内容"), ("en", "Example content"), ("zh", "示例内容")]:
            result = self.window(lang, "m:9")
            self.assertTrue(result["history"]["preview_pending"])
            self.assert_message(result, body)
        self.assertEqual(self.calls("messages.PullMessagesByPositionsRequest"), 2)

    def test_topic_selects_language_and_reuses_only_its_own_response(self):
        self.assert_message(self.topic("en"), "Example content")
        self.assert_message(self.topic("zh"), "示例内容")
        self.assert_message(self.topic("en"), "Example content")
        self.assertEqual(self.calls("thread.PullThreadsByIDsRequest"), 2)

    def test_reader_gets_native_message_in_requested_language_and_chat(self):
        req = {"action": "read_message", "chat_id": "31", "message_id": "90", "lang": "en"}
        self.assert_message(self.ext.handle("connector.inbox.lark_action", req), "Example content")
        with self.assertRaisesRegex(peer.Error, "不属于当前会话"):
            self.ext.handle("connector.inbox.lark_action", dict(req, chat_id="32"))

    def test_reply_quote_uses_requested_language(self):
        result = self.adapter.history.render_rows("31", [self.raw("91", parentId="90")], locale="en_US")
        message, = result
        self.assertEqual(message["reply_quote"]["summary"], "[Card] Example content")

    def test_bot_display_name_comes_from_source_localizations(self):
        self.bot_profile = {"19": {"type": 2, "name": "Default bot", "displayName": {
            "defaultVal": "Default", "i18nVals": {"ZH-Cn": "示例机器人", "EN_us": "Example bot"},
        }}}
        for lang, name in [("zh", "示例机器人"), ("en", "Example bot"), ("zh", "示例机器人")]:
            window = self.window(lang)
            self.assertEqual(window["chat"]["name"], name)
            self.assertEqual(window["messages"][0]["sender_name"], name)

    def test_push_only_topic_reply_is_projected_for_both_languages(self):
        from message_view import decode

        msg = decode(self.U, self.raw("91"), "31")
        self.adapter.history.saw_topic_reply("31", msg, {
            "chat_id": "31", "id": "91", "text": "旧预览", "preview": "旧预览", "at": "2026-01-01",
        })
        for lang, expected, preview in [
            ("en", "Example content", "[Card] Example content"), ("zh", "示例内容", "[卡片] 示例内容"),
        ]:
            message = next(m for m in self.window(lang)["messages"] if m["id"] == "91")
            self.assertEqual(message["view"]["nodes"][0]["text"], expected)
            self.assertEqual(message["preview"], preview)

    def test_cold_second_language_does_not_leave_read_receipts_stale(self):
        history = self.adapter.history
        receipts = history.receipts
        states = Mock(side_effect=[{"90": False}, {"90": True}])
        receipts.fetch = states
        self.assertEqual(self.window("zh")["history"]["peer_reads"], {"90": False})
        self.assertEqual(self.window("en")["history"]["peer_reads"], {"90": True})
        self.assertEqual(self.window("zh")["history"]["peer_reads"], {"90": True})

    def test_recalled_original_keeps_existing_language_variants(self):
        self.adapter.recall_cache = RecallCache(self.directory)
        self.addCleanup(self.adapter.recall_cache.db.close)
        self.adapter.show_recalled = True
        history = self.adapter.history
        for locale in ("zh_CN", "en_US"):
            history.render_rows("31", [self.raw()], locale=locale)
        deleted = self.raw(status=self.U.L.entities.Message.DELETED)
        for locale, body in [("zh_CN", "示例内容"), ("en_US", "Example content")]:
            message, = history.render_rows("31", [deleted], locale=locale)
            self.assertEqual(message["view"]["original"]["nodes"][0]["text"], body)

    def test_merged_forward_projects_embedded_card_and_topic_title(self):
        data = {"messages": [self.raw()], "thread": {"topic": "默认标题"},
                "i18nThreadTitle": {"ZH-cn": "示例话题", "EN_us": "Example topic"}}
        view = forward_view.render(self.U, data, locale="en_US")
        self.assertEqual(view["title"], "Example topic")
        (entry,) = view["forward"]["entries"]
        self.assertEqual(entry["text"], "[Card] Example content")
        self.assertEqual(entry["view"]["nodes"][0]["text"], "Example content")
