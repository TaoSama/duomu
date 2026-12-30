"""Read-only card projection, gateway degradation and session cache."""
import json
import os
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Event
from types import SimpleNamespace
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import lark  # noqa: F401
import lark_inbox
from user_profile import (LARK_PROFILE, PROFILE_ENRICH_TIMEOUT, PROFILE_NEW_LAYOUT, PROFILE_WEB_VERSION, ProfileAction,
                          ProfileCards, ProfileDenied, profile_request, project_profile)


class UserProfileTest(unittest.TestCase):
    def setUp(self):
        self.fetch = Mock(return_value={"name": "示例甲", "email": "alpha@example.invalid",
                                        "leader": {"id": "42", "name": "示例乙"}})
        self.now = 100
        self.cards = ProfileCards(self.fetch, clock=lambda: self.now)

    def test_signature_keeps_all_plain_links_and_separators(self):
        value = "https://example.invalid/a\u200b | http://example.invalid/b\u200b | mail@example.invalid"
        reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": value}}
        result = project_profile(reply, "41", "zh_cn", lambda _: "", self.now)
        self.assertEqual(result, {"signature": value})

    def test_signature_preserves_bracketed_plain_text(self):
        for value in ("[基础架构](深圳) | [值班](周一至周五)", "[联系](mail@example.invalid)"):
            with self.subTest(signature=value):
                reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": value}}
                self.assertEqual(project_profile(reply, "41", "zh_cn", lambda _: "", self.now), {"signature": value})

    def test_signature_preserves_plain_text_around_titled_links(self):
        value = "[基础架构](深圳) [Email](mailto:mail@example.invalid) [联系](mail@example.invalid)"
        reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": value}}
        self.assertEqual(project_profile(reply, "41", "en_us", lambda _: "", self.now), {
            "signature": "[基础架构](深圳) Email [联系](mail@example.invalid)",
            "signature_parts": [
                {"text": "[基础架构](深圳) "},
                {"text": "Email", "url": "mailto:mail@example.invalid"},
                {"text": " [联系](mail@example.invalid)"},
            ],
        })

    def test_signature_projects_localized_titled_links_and_respects_visibility(self):
        reply = {
            "profile": {"userInfo": {"showDescription": True}},
            "chatter": {"description": "Fallback", "i18nDescriptions": {
                "zh-cn": "读 [接口 <规范>](https://example.invalid/spec_(v2)) ｜ [无效](javascript:alert(1))",
                "en-us": "[API spec](http://example.invalid/spec) or mail@example.invalid",
            }},
        }
        zh = project_profile(reply, "41", "zh_cn", lambda _: "", self.now)
        self.assertEqual(zh["signature_parts"], [
            {"text": "读 "}, {"text": "接口 <规范>", "url": "https://example.invalid/spec_(v2)"},
            {"text": " ｜ "}, {"text": "无效"},
        ])
        self.assertEqual(zh["signature"], "读 接口 <规范> ｜ 无效")
        en = project_profile(reply, "41", "en_us", lambda _: "", self.now)
        self.assertEqual(en["signature_parts"], [
            {"text": "API spec", "url": "http://example.invalid/spec"},
            {"text": " or mail@example.invalid"},
        ])
        reply["profile"]["userInfo"]["showDescription"] = False
        self.assertEqual(project_profile(reply, "41", "en_us", lambda _: "", self.now), {})

    def test_trailing_url_stays_with_the_original_text(self):
        value = "Read https://example.invalid/spec"
        reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": value}}
        self.assertEqual(project_profile(reply, "41", "en_us", lambda _: "", self.now), {"signature": value})

    def test_reuses_profile_until_expiry(self):
        expected = {"name": "示例甲", "email": "alpha@example.invalid", "leader": {"id": "42", "name": "示例乙"}}
        self.assertEqual(self.cards.get("41", "zh_cn"), expected)
        self.assertEqual(self.cards.get("41", "zh_cn"), expected)
        self.fetch.assert_called_once_with("41", "zh_cn")
        self.now += 61
        self.cards.get("41", "zh_cn")
        self.assertEqual(self.fetch.call_count, 2)

    def test_legacy_layout_has_shorter_retry_window(self):
        self.fetch.side_effect = [
            {"name": "示例甲", "_legacy_layout": True},
            {"name": "示例甲", "city": "示例地点"},
        ]
        self.assertEqual(self.cards.get("41", "zh_cn"), {"name": "示例甲"})
        self.assertNotIn("city", self.cards.get("41", "zh_cn"))
        self.now += 6
        self.assertEqual(self.cards.get("41", "zh_cn")["city"], "示例地点")
        self.assertEqual(self.fetch.call_count, 2)

    def test_status_expires_before_profile_ttl(self):
        self.fetch.side_effect = [{"name": "示例甲", "status": "会议中", "_status_until": 102}, {"name": "示例甲"}]
        self.cards.wall_clock = lambda: self.now
        self.assertEqual(self.cards.get("41", "zh_cn")["status"], "会议中")
        self.now += 3
        self.assertNotIn("status", self.cards.get("41", "zh_cn"))

    def test_failure_is_generic_and_backs_off(self):
        self.fetch.side_effect = ValueError("synthetic")
        for _ in range(2):
            with self.assertRaisesRegex(ValueError, "^飞书名片暂不可用$"):
                self.cards.get("41", "zh_cn")
        self.fetch.assert_called_once_with("41", "zh_cn")

    def test_same_user_requests_share_read(self):
        release = Event()
        started = Event()

        def primary(_uid, _locale):
            started.set()
            if not release.wait(2):
                raise AssertionError("read was not released")
            return {"name": "示例甲"}

        self.fetch.side_effect = primary
        with ThreadPoolExecutor(2) as pool:
            first = pool.submit(self.cards.get, "41", "zh_cn")
            self.assertTrue(started.wait(2))
            second = pool.submit(self.cards.get, "41", "zh_cn")
            release.set()
            self.assertEqual(first.result(), second.result())
        self.fetch.assert_called_once_with("41", "zh_cn")

    def test_different_languages_do_not_join_a_pending_read(self):
        release_english = Event()
        started_english = Event()

        def fetch(_uid, locale):
            if locale == "en_us":
                started_english.set()
                if not release_english.wait(3):
                    raise AssertionError("English profile read was not released")
                return {"name": "Example Person"}
            return {"name": "示例甲"}

        self.fetch.side_effect = fetch
        with ThreadPoolExecutor(2) as pool:
            english = pool.submit(self.cards.get, "41", "en_us")
            try:
                self.assertTrue(started_english.wait(2))
                chinese = pool.submit(self.cards.get, "41", "zh_cn")
                self.assertEqual(chinese.result(timeout=2), {"name": "示例甲"})
            finally:
                release_english.set()
            self.assertEqual(english.result(), {"name": "Example Person"})


class ProfileSourceTest(unittest.TestCase):
    def test_manager_path_and_client_switch(self):
        client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="en_US")))
        adapter = SimpleNamespace(client=client)
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)
        action.profiles.get = Mock(side_effect=lambda uid, _locale: {
            "41": {"name": "示例甲", "leader": {"id": "42", "name": "示例乙"}},
            "42": {"name": "示例乙"},
        }[uid])
        roster = {"chatters": {"11": {"type": 1}, "41": {"type": 1}}}
        with patch.object(lark_inbox, "_request", side_effect=[roster, roster, {"chatterChatMap": {"42": "21"}}]) as rpc:
            with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                action.read("12", "", ["99"])
            action.profiles.get.assert_called_once_with("41", "en_us")
            self.assertEqual(action.read("12", "", ["42"])["profile"]["dm_id"], "21")
            self.assertTrue(all(call.kwargs["client"] is client for call in rpc.call_args_list))
            adapter.client = SimpleNamespace(auth=SimpleNamespace(user_id="13"))
            with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                action.read("12", "", [])
            self.assertEqual(rpc.call_count, 3)

    def test_anonymous_message_is_rejected_even_with_real_user_from_id(self):
        client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="zh_CN")))
        M = SimpleNamespace(DELETED=2, SYSTEM=6, USER=1, BOT=2)
        adapter = SimpleNamespace(client=client, U=SimpleNamespace(L=SimpleNamespace(entities=SimpleNamespace(Message=M))))
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)
        action.profiles.get = Mock(return_value={"name": "示例姓名"})
        for anon in (
            {"isAnonymous": True, "anonymousChatterId": "88"},
            {"anonymousChatterId": "88"},
        ):
            with self.subTest(anonymousInfo=anon):
                raw = {"id": "501", "chatId": "12", "fromId": "41", "fromType": M.USER,
                       "type": 4, "status": 1, "anonymousInfo": anon}
                with patch.object(lark_inbox, "pull_message", return_value=raw):
                    with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                        action.read("12", "501", [])
        action.profiles.get.assert_not_called()

        # Live Feishu sends field 54 bytes 08011000 -> {"isAnonymous": True, "isSender": False}
        # with no anonymousChatterId on 100% of normal messages (group, DM, self, topic reply).
        for normal_anon in (
            {"isAnonymous": True, "isSender": False},
            {"isAnonymous": True},
            {"isAnonymous": True, "isSender": False, "anonymousChatterId": "0"},
        ):
            action.profiles.get.reset_mock()
            with self.subTest(normal_anonymousInfo=normal_anon):
                raw = {"id": "501", "chatId": "12", "fromId": "41", "fromType": M.USER,
                       "type": 4, "status": 1, "anonymousInfo": normal_anon}
                with patch.object(lark_inbox, "pull_message", return_value=raw), \
                     patch.object(lark_inbox, "_request", return_value={"chatterChatMap": {"41": "21"}}):
                    res = action.read("12", "501", [])
                self.assertEqual(res["profile"]["name"], "示例姓名")
                self.assertEqual(res["profile"]["dm_id"], "21")
                action.profiles.get.assert_called_once_with("41", "zh_cn")

    def test_group_message_without_from_type_handles_int_keyed_chatter_without_type(self):
        client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="zh_CN")))
        M = SimpleNamespace(DELETED=2, SYSTEM=6, USER=1, BOT=2)
        adapter = SimpleNamespace(client=client, U=SimpleNamespace(L=SimpleNamespace(entities=SimpleNamespace(Message=M))))
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)
        action.profiles.get = Mock(return_value={"name": "示例甲", "department": "示例部门"})

        # PullMessagesByIdsRequest (cmd 8) omits deprecated fromType, and
        # PullChatChattersByIDsResponse (cmd 5023) decodes map<int64, Chatter> with int keys and no type.
        raw = {"id": "501", "chatId": "12", "fromId": "41", "type": 4, "status": 1}
        by_ids = {"chatters": {41: {"id": "41", "name": "示例甲", "avatar": {"thumbnail": {"urls": ["https://example.invalid/a.png"]}}}}}
        with patch.object(lark_inbox, "pull_message", return_value=raw), \
             patch.object(lark_inbox, "_request", side_effect=[by_ids, {"chatterChatMap": {"41": "21"}}]):
            res = action.read("12", "501", [])
        self.assertEqual(res["profile"]["name"], "示例甲")
        self.assertEqual(res["profile"]["dm_id"], "21")
        action.profiles.get.assert_called_once_with("41", "zh_cn")

        # Real protobuf wire check when LARKX_UPSTREAM is available:
        # decodes both PullMessagesByIdsResponse (cmd 8, no fromType) and PullChatChattersByIDsResponse (cmd 5023, int64 keys, no type).
        upstream = os.environ.get("LARKX_UPSTREAM", "")
        if upstream:
            with tempfile.TemporaryDirectory() as scratch:
                sdk = lark.load_upstream(upstream, scratch, "feishu")
                _, _, msg_resp_cls = sdk.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
                msg_pb = msg_resp_cls()
                pb_msg = msg_pb.messages["501"]
                pb_msg.id = "501"
                pb_msg.chatId = "12"
                pb_msg.fromId = "41"
                pb_msg.type = 4
                pb_msg.status = 1
                pb_msg.chatType = 2
                pb_msg.position = 12
                wire_raw = sdk.gateway.response_to_dict(msg_resp_cls, msg_pb.SerializeToString())["messages"]["501"]
                self.assertNotIn("fromType", wire_raw)

                _, _, resp_cls = sdk.gateway.resolve_cmd("chats.PullChatChattersByIDsRequest")
                pb = resp_cls()
                ch = pb.chatters[41]
                ch.id = "41"
                ch.name = "示例甲"
                ch.tenantId = "1001"
                decoded = sdk.gateway.response_to_dict(resp_cls, pb.SerializeToString())
                self.assertIn(41, decoded["chatters"])
                self.assertNotIn("type", decoded["chatters"][41])
                action.profiles.get.reset_mock()
                with patch.object(lark_inbox, "pull_message", return_value=wire_raw), \
                     patch.object(lark_inbox, "_request", side_effect=[decoded, {}]):
                    wire_res = action.read("12", "501", [])
                self.assertEqual(wire_res["profile"]["name"], "示例甲")
                action.profiles.get.assert_called_once_with("41", "zh_cn")

        # Absent, 0, and empty fromType / Chatter.type are treated as unknown and allowed for non-bot chatters.
        for msg_from_type, chatter_type in (
            (None, None),
            (0, 0),
            ("", ""),
            (0, None),
            (None, 0),
            (0, 1),
        ):
            with self.subTest(fromType=msg_from_type, chatter_type=chatter_type):
                msg_raw = {"id": "501", "chatId": "12", "fromId": "41", "type": 4, "status": 1}
                if msg_from_type is not None:
                    msg_raw["fromType"] = msg_from_type
                chatter = {"id": "41", "name": "示例甲"}
                if chatter_type is not None:
                    chatter["type"] = chatter_type
                action.profiles.get.reset_mock()
                with patch.object(lark_inbox, "pull_message", return_value=msg_raw), \
                     patch.object(lark_inbox, "_request", side_effect=[{"chatters": {41: chatter}}, {}]):
                    self.assertEqual(action.read("12", "501", [])["profile"]["name"], "示例甲")
                action.profiles.get.assert_called_once_with("41", "zh_cn")

        # Bots, AI, anonymous, system messages, and missing chatters must be rejected (including when type=0).
        rejected_replies = [
            {"chatters": {}},
            {"chatters": {41: {"id": "41", "name": "机器人", "type": 2}}},
            {"chatters": {41: {"id": "41", "name": "助手", "type": 3}}},
            {"chatters": {41: {"id": "41", "name": "匿名", "isAnonymous": True}}},
            {"chatters": {41: {"id": "41", "name": "匿名零", "type": 0, "isAnonymous": True}}},
            {"chatters": {41: {"id": "41", "name": "配置机器人", "type": 0, "botConfig": {"appId": "a"}}}},
            {"chatters": {41: {"id": "41", "name": "信息机器人", "type": 0}}, "botInfo": {41: {"botId": 41}}},
        ]
        for reply in rejected_replies:
            action.profiles.get.reset_mock()
            with self.subTest(reply=reply):
                with patch.object(lark_inbox, "pull_message", return_value=raw), \
                     patch.object(lark_inbox, "_request", return_value=reply):
                    with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                        action.read("12", "501", [])
                action.profiles.get.assert_not_called()

        # Explicit non-user fromType (BOT or unexpected enum) and SYSTEM messages are rejected even if chatter has type=0.
        for bad_raw in (
            {"id": "501", "chatId": "12", "fromId": "41", "fromType": M.BOT, "type": 4, "status": 1},
            {"id": "501", "chatId": "12", "fromId": "41", "fromType": 3, "type": 4, "status": 1},
            {"id": "501", "chatId": "12", "fromId": "41", "fromType": M.USER, "type": M.SYSTEM, "status": 1},
        ):
            action.profiles.get.reset_mock()
            with self.subTest(bad_raw=bad_raw):
                with patch.object(lark_inbox, "pull_message", return_value=bad_raw), \
                     patch.object(lark_inbox, "_request", return_value={"chatters": {41: {"id": "41", "type": 0}}}):
                    with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                        action.read("12", "501", [])
                action.profiles.get.assert_not_called()

        # P1 #1: Cross-tenant external contacts must not depend on cached me_tenant and remain openable.
        adapter.names = SimpleNamespace(peek=lambda k: "1001" if k == "tenant:11" else None)
        ext_reply = {"chatters": {41: {"id": "41", "name": "外部联系人", "tenantId": "2002"}}}
        action.profiles.get.reset_mock()
        with patch.object(lark_inbox, "pull_message", return_value=raw), \
             patch.object(lark_inbox, "_request", side_effect=[ext_reply, {}]):
            self.assertEqual(action.read("12", "501", [])["profile"]["name"], "示例甲")
        action.profiles.get.assert_called_once_with("41", "zh_cn")

        # P1 #2: Frozen/resigned and guest chatters keep main's DM header and group behavior.
        for special in (
            {"id": "41", "name": "已离职成员", "isFrozen": True},
            {"id": "41", "name": "访客成员", "isGuest": True},
            {"id": "41", "name": "未注册成员", "isRegistered": False},
        ):
            with self.subTest(special=special):
                projected = project_profile({"chatter": {**special, "type": 1}}, "41", "zh_cn", lambda _: "", 0)
                self.assertEqual(projected["name"], special["name"])
                action.profiles.get.reset_mock()
                with patch.object(lark_inbox, "pull_message", return_value=raw), \
                     patch.object(lark_inbox, "_request", side_effect=[{"chatters": {41: special}}, {}]):
                    self.assertEqual(action.read("12", "501", [])["profile"]["name"], "示例甲")
                action.profiles.get.assert_called_once_with("41", "zh_cn")
                dm_roster = {"chatters": {"11": {"type": 1}, "41": {**special, "type": 1}}}
                action.profiles.get.reset_mock()
                with patch.object(lark_inbox, "_request", return_value=dm_roster):
                    self.assertEqual(action.read("12", "", [])["profile"]["name"], "示例甲")
                action.profiles.get.assert_called_once_with("41", "zh_cn")

    def test_wire_format_type_matrix_for_profile_read(self):
        upstream = os.environ.get("LARKX_UPSTREAM", "")
        if not upstream:
            self.skipTest("LARKX_UPSTREAM not set")
        with tempfile.TemporaryDirectory() as scratch:
            sdk = lark.load_upstream(upstream, scratch, "feishu")
            _, _, msg_resp_cls = sdk.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
            _, _, by_ids_cls = sdk.gateway.resolve_cmd("chats.PullChatChattersByIDsRequest")

            def wire_msg(*, from_type=None, msg_type=4, anon_wire=b"\x08\x01\x10\x00", anon_chatter_id=""):
                pb = msg_resp_cls()
                m = pb.messages["501"]
                m.id = "501"
                m.chatId = "12"
                m.fromId = "41"
                m.type = msg_type
                m.status = 1
                m.chatType = 2
                if from_type is not None:
                    m.fromType = from_type
                if anon_wire:
                    m.anonymousInfo.ParseFromString(anon_wire)
                if anon_chatter_id:
                    m.anonymousInfo.anonymousChatterId = anon_chatter_id
                return sdk.gateway.response_to_dict(msg_resp_cls, pb.SerializeToString())["messages"]["501"]

            def wire_by_ids(*, chatter_type=None, in_bot_info=False, has_bot_config=False, anonymous=False):
                pb = by_ids_cls()
                ch = pb.chatters[41]
                ch.id = "41"
                ch.name = "示例甲"
                if chatter_type is not None:
                    ch.type = chatter_type
                if anonymous:
                    ch.isAnonymous = True
                if has_bot_config:
                    ch.botConfig.withBotTag = "bot"
                if in_bot_info:
                    pb.botInfo[41].botId = 41
                return sdk.gateway.response_to_dict(by_ids_cls, pb.SerializeToString())

            client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="zh_CN")))
            adapter = SimpleNamespace(client=client, U=sdk)
            inbox = SimpleNamespace(adapter=adapter)
            adapter.native_inbox = inbox
            action = ProfileAction(inbox)
            action.profiles.get = Mock(return_value={"name": "示例甲"})

            # Verify wire decoding preserves absent vs explicit 0.
            self.assertNotIn("fromType", wire_msg(from_type=None))
            self.assertEqual(wire_msg(from_type=0)["fromType"], 0)
            self.assertNotIn("type", wire_by_ids(chatter_type=None)["chatters"][41])
            self.assertEqual(wire_by_ids(chatter_type=0)["chatters"][41]["type"], 0)

            cases = [
                # Group 1: absent fromType & Chatter.type
                ("absent-human", wire_msg(from_type=None), wire_by_ids(chatter_type=None), True),
                ("absent-botInfo", wire_msg(from_type=None), wire_by_ids(chatter_type=None, in_bot_info=True), False),
                ("absent-botConfig", wire_msg(from_type=None), wire_by_ids(chatter_type=None, has_bot_config=True), False),
                ("absent-anon", wire_msg(from_type=None), wire_by_ids(chatter_type=None, anonymous=True), False),
                # Group 2: explicit 0 (FROMTYPE_UNSPECIFIED / UNKNOWN_CHATTER)
                ("zero-human", wire_msg(from_type=0), wire_by_ids(chatter_type=0), True),
                ("zero-botInfo", wire_msg(from_type=0), wire_by_ids(chatter_type=0, in_bot_info=True), False),
                ("zero-botConfig", wire_msg(from_type=0), wire_by_ids(chatter_type=0, has_bot_config=True), False),
                ("zero-anon", wire_msg(from_type=0), wire_by_ids(chatter_type=0, anonymous=True), False),
                # Group 3: explicit USER / BOT / AI / SYSTEM
                ("explicit-user-msg", wire_msg(from_type=1), wire_by_ids(chatter_type=1), True),
                ("explicit-user-chatter", wire_msg(from_type=0), wire_by_ids(chatter_type=1), True),
                ("explicit-bot-msg", wire_msg(from_type=2), wire_by_ids(chatter_type=0), False),
                ("explicit-bot-chatter", wire_msg(from_type=0), wire_by_ids(chatter_type=2), False),
                ("explicit-ai-chatter", wire_msg(from_type=0), wire_by_ids(chatter_type=3), False),
                ("explicit-system-msg", wire_msg(from_type=1, msg_type=6), wire_by_ids(chatter_type=1), False),
                # Live-captured field 54 wire bytes 08011000 on normal message vs real anonymousChatterId
                ("live-normal-anon-info", wire_msg(from_type=1), wire_by_ids(chatter_type=1), True),
                ("live-real-anon-chatter-id", wire_msg(from_type=1, anon_chatter_id="88"), wire_by_ids(chatter_type=1), False),
            ]
            for label, raw_msg, by_ids_resp, allowed in cases:
                action.profiles.get.reset_mock()
                with self.subTest(case=label):
                    with patch.object(lark_inbox, "pull_message", return_value=raw_msg), \
                         patch.object(lark_inbox, "_request", side_effect=[by_ids_resp, {}]):
                        if allowed:
                            self.assertEqual(action.read("12", "501", [])["profile"]["name"], "示例甲")
                            action.profiles.get.assert_called_once_with("41", "zh_cn")
                        else:
                            with self.assertRaisesRegex(ValueError, "名片暂不可用"):
                                action.read("12", "501", [])
                            action.profiles.get.assert_not_called()


class ProfileLayoutTest(unittest.TestCase):
    def test_new_layout_wire_switches(self):
        upstream = os.environ.get("LARKX_UPSTREAM", "")
        if not upstream:
            self.skipTest("LARKX_UPSTREAM not set")
        with tempfile.TemporaryDirectory() as scratch:
            sdk = lark.load_upstream(upstream, scratch, "feishu")
            cmd, request, _ = sdk.gateway.resolve_cmd(LARK_PROFILE)
            new = sdk.gateway.request_from_dict(request, profile_request("41", True))
            old = sdk.gateway.request_from_dict(request, profile_request("41", False))
            self.assertEqual(cmd, 5031)
            self.assertEqual(new.SerializeToString().hex(), "080112023431580160017001")
            self.assertEqual(old.SerializeToString().hex(), "080112023431580160007001")

    def test_version_headers_are_scoped_to_new_layout(self):
        with patch("requests.post") as request:
            header = {"x-command": "5031", "x-command-version": "5.7.0", "x-web-version": "3.9.32"}
            token = PROFILE_NEW_LAYOUT.set(True)
            try:
                lark.gateway_post("https://example.invalid/gateway", headers=header)
                new_headers = request.call_args.kwargs["headers"]
                self.assertEqual(new_headers["x-command-version"], PROFILE_WEB_VERSION)
                self.assertEqual(new_headers["x-web-version"], PROFILE_WEB_VERSION)
            finally:
                PROFILE_NEW_LAYOUT.reset(token)
            lark.gateway_post("https://example.invalid/gateway", headers=header)
            self.assertEqual(request.call_args.kwargs["headers"], header)

    def test_projection_combines_fields_tab_and_chatter(self):
        def field(key, kind, value, visible=True):
            return {"key": key, "visible": visible, "fieldValueType": kind, "strFieldVal": json.dumps(value)}

        tab_field = {"key": "CompanyMoments", "i18n_names": {"default_val": "社区"}, "field_value_type": 2, "visible": True,
                     "str_field_val": '{"link":{"default_val":"https://example.invalid/moments"}}'}
        reply = {
            "chatter": {"id": "41", "name": "示例甲", "email": "hidden@example.invalid"},
            "profile": {
                "userInfo": {"leaderId": "42", "topImage": {"url": "https://example.invalid/cover"}},
                "fields": [
                    field("Location", 1, {"text": {"default_val": "示例城市"}}),
                    field("Workforce Type", 1, {"text": {"default_val": "示例类型"}}),
                    field("Direct Manager", 2, {"title": {"default_val": "示例乙"}}),
                    field("Email", 1, {"text": "hidden@example.invalid"}, visible=False),
                    field("Calendar", 2, {"link": "https://example.invalid/calendar"}),
                    {"key": "Department", "visible": True, "fieldValueType": 100,
                     "fieldVal": b'{"department_paths":[{"department_nodes":[{"name":"Sample Dept"}]}]}'},
                ],
                "tabs": [{"tabType": 2, "content": json.dumps({"single_field": tab_field})}],
            },
        }
        profile = project_profile(reply, "41", "zh-CN", lambda _: "", 0)
        self.assertEqual(profile["city"], "示例城市")
        self.assertEqual(profile["employee_type"], "示例类型")
        self.assertEqual(profile["leader"], {"id": "42", "name": "示例乙"})
        self.assertEqual(profile["department"], "Sample Dept")
        self.assertEqual(profile["cover"], "https://example.invalid/cover")
        self.assertEqual([item["key"] for item in profile["links"]], ["calendar", "moments"])
        self.assertNotIn("email", profile)

    def test_external_links_and_chat_actions_require_https(self):
        for url in (
            "lark://client/calendar", "feishu://client/chat", "javascript:alert(1)",
            "http://example.invalid/calendar", "https://user:secret@example.invalid/calendar",
            "https://example.invalid/a\nb", "https:example.invalid/calendar",
            "https://example.invalid/calendar",
        ):
            with self.subTest(url=url):
                profile = project_profile({"chatter": {"id": "41"}, "profile": {
                    "fields": [{"key": "Calendar", "fieldValueType": 2, "visible": True,
                                "strFieldVal": json.dumps({"link": url})}],
                    "ctas": [{"enable": True, "ctaType": 10, "link": url}],
                }}, "41", "zh-CN", lambda _: "", 0)
                if url == "https://example.invalid/calendar":
                    self.assertEqual(profile["links"][0]["url"], url)
                    self.assertEqual(profile["open_url"], url)
                else:
                    self.assertNotIn("links", profile)
                    self.assertNotIn("open_url", profile)

    def test_fetch_falls_back_and_old_fields_can_be_sparse(self):
        action = ProfileAction(SimpleNamespace(adapter=SimpleNamespace(client=None)))
        with patch.object(action, "_fetch_layout", side_effect=[ValueError("synthetic"), {"name": "示例甲"}]) as fetch:
            self.assertEqual(action.fetch("41", "zh_cn"), {"name": "示例甲", "_legacy_layout": True})
            self.assertEqual([call.kwargs["new_layout"] for call in fetch.call_args_list], [True, False])
        with patch.object(action, "_fetch_layout", side_effect=ProfileDenied("synthetic")) as fetch:
            with self.assertRaises(ProfileDenied):
                action.fetch("41", "zh_cn")
            fetch.assert_called_once_with("41", "zh_cn", new_layout=True)
        self.assertEqual(project_profile({"chatter": {"id": "41", "name": "示例甲"}},
                                         "41", "zh-CN", lambda _: "", 0), {"name": "示例甲"})

    def test_builtin_work_status_follows_each_language(self):
        reply = {"chatter": {"workStatus": {
            "status": 1, "description": "On leave", "isOpenWithoutEndTime": True,
        }}}
        self.assertEqual(project_profile(reply, "41", "zh_cn", lambda _: "", 0)["status"], "休假中")
        self.assertEqual(project_profile(reply, "41", "en_us", lambda _: "", 0)["status"], "On leave")

    def test_fetch_projects_bilingual_5031_and_caches_each_language(self):
        def names(zh, en):
            return {"default_val": en, "i18n_vals": {"zh_cn": zh, "en_us": en}}

        def field(key, kind, value, labels=None):
            return {"key": key, "visible": True, "fieldValueType": kind, "i18nNames": labels,
                    "strFieldVal": json.dumps(value)}

        reply = {
            "chatter": {"id": "41", "displayName": names("示例甲", "Example Person"),
                        "i18nDescriptions": {"zh-cn": "示例签名", "en-us": "Example signature"},
                        "customStatuses": [{"title": "In a meeting", "i18nTitle": {"zh_CN": "会议中", "en_US": "In a meeting"},
                                            "effectiveInterval": {"isOpenWithoutEndTime": True}}]},
            "profile": {
                "userInfo": {"showDescription": True, "leaderId": "42"},
                "fields": [
                    field("Department", 100, {"department_paths": [{"department_nodes": [
                        {"department_name": names("示例部门", "Example Dept")},
                    ]}]}),
                    field("Workforce Type", 1, {"text": names("正式员工", "Employee")}),
                    field("Location", 1, {"text": names("示例城市", "Example City")}),
                    field("Direct Manager", 2, {"title": names("示例乙", "Example Manager")}),
                    field("custom_field", 2, {"link": "https://example.invalid/feedback"},
                          names("随时反馈", "Feedback")),
                ],
                "tabs": [{"content": json.dumps({"single_field": {
                    "key": "People Profile", "field_value_type": 2, "i18n_names": names("人事信息", "People Profile"),
                    "str_field_val": json.dumps({"link": "https://example.invalid/people"}),
                }})}],
            },
        }
        client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="en_US")))
        adapter = SimpleNamespace(client=client)
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)
        calls = []

        def request(_adapter, method, data, **_kwargs):
            if method == LARK_PROFILE:
                calls.append(data["userId"])
                return reply
            return {"chatters": {"11": {"type": 1}, "41": {"type": 1}}}

        with patch.object(lark_inbox, "_request", side_effect=request):
            english = action.read("12", "", [], "en")["profile"]
            chinese = action.read("12", "", [], "zh")["profile"]
            self.assertEqual(action.read("12", "", [], "en")["profile"], english)
            self.assertEqual(action.read("12", "", [], "zh")["profile"], chinese)
            self.assertEqual(action.read("12", "", [])["profile"], english)
        self.assertEqual(calls, ["41", "41"])
        self.assertEqual([chinese[key] for key in ("name", "department", "employee_type", "city", "status", "signature")],
                         ["示例甲", "示例部门", "正式员工", "示例城市", "会议中", "示例签名"])
        self.assertEqual([english[key] for key in ("name", "department", "employee_type", "city", "status", "signature")],
                         ["Example Person", "Example Dept", "Employee", "Example City", "In a meeting", "Example signature"])
        self.assertEqual(chinese["leader"]["name"], "示例乙")
        self.assertEqual(english["leader"]["name"], "Example Manager")
        self.assertEqual([link["label"] for link in chinese["links"]], ["随时反馈", "人事信息"])
        self.assertEqual([link["label"] for link in english["links"]], ["Feedback", "People Profile"])

    @staticmethod
    def _encode_b62(text):
        alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
        n = int.from_bytes(text.encode("utf-8"), "big")
        if n == 0:
            return "0"
        out = []
        while n:
            n, r = divmod(n, 62)
            out.append(alphabet[r])
        return "".join(reversed(out))

    def test_miaobi_signature_decodes_base62_mixed_with_markdown_and_separators(self):
        t2_main = self._encode_b62("体验活动（含 5 轮抽奖🎁）~")
        t2_plain = self._encode_b62("在线文档 SOP")
        raw = (
            f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_sample&t2={t2_main}"
            f"&u=https%3A%2F%2Fexample.feishu.cn%2Fwiki%2FWikiToken1\u200b"
            f" | [接口规范](https://example.invalid/spec)"
            f" | https://magic.solutionsuite.cn/r?t2={t2_plain}"
            f"&u=http%3A%2F%2Fexample.invalid%2Fsop\u200b"
            f" | 普通备注"
        )
        reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": raw}}
        result = project_profile(reply, "41", "zh_cn", lambda _: "", 0)
        self.assertEqual(result["signature_parts"], [
            {"text": "体验活动（含 5 轮抽奖🎁）~", "url": "https://example.feishu.cn/wiki/WikiToken1"},
            {"text": " | "},
            {"text": "接口规范", "url": "https://example.invalid/spec"},
            {"text": " | "},
            {"text": "在线文档 SOP", "url": "http://example.invalid/sop"},
            {"text": " | 普通备注"},
        ])
        self.assertEqual(result["signature"], "体验活动（含 5 轮抽奖🎁）~ | 接口规范 | 在线文档 SOP | 普通备注")

    def test_miaobi_signature_edge_cases_and_safety(self):
        t2_ok = self._encode_b62("安全文案")
        cases = [
            # Plain text t= param with safe https u=
            (
                "https://magic.solutionsuite.cn/r?t=%E6%98%8E%E6%96%87%E6%A0%87%E9%A2%98&u=https%3A%2F%2Fexample.invalid%2Fdoc",
                [{"text": "明文标题", "url": "https://example.invalid/doc"}],
            ),
            # Missing u= keeps decoded text without url
            (
                f"https://magic.solutionsuite.cn/r?t2={t2_ok}",
                [{"text": "安全文案"}],
            ),
            # Unsafe u= schemes (javascript:, data:, lark:, credentials) must be dropped, keeping text only
            (
                f"https://magic.solutionsuite.cn/r?t2={t2_ok}&u=javascript%3Aalert(1)",
                [{"text": "安全文案"}],
            ),
            (
                f"https://magic.solutionsuite.cn/r?t2={t2_ok}&u=https%3A%2F%2Fuser%3Asecret%40example.invalid%2Fp",
                [{"text": "安全文案"}],
            ),
            (
                f"https://magic.solutionsuite.cn/r?t2={t2_ok}&u=lark%3A%2F%2Fclient%2Fchat",
                [{"text": "安全文案"}],
            ),
        ]
        for raw, expected_parts in cases:
            with self.subTest(raw=raw):
                reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": raw}}
                result = project_profile(reply, "41", "zh_cn", lambda _: "", 0)
                self.assertEqual(result["signature_parts"], expected_parts)

        # Corrupted / non-Base62 / invalid UTF-8 / overlong t2 / empty params fall back cleanly to raw URL
        invalid_utf8_b62 = "4f"  # 0xff -> invalid UTF-8
        fallbacks = [
            "https://magic.solutionsuite.cn/r?t2=not_base62!@#&u=https%3A%2F%2Fexample.invalid%2Fa",
            f"https://magic.solutionsuite.cn/r?t2={invalid_utf8_b62}&u=https%3A%2F%2Fexample.invalid%2Fa",
            f"https://magic.solutionsuite.cn/r?t2={'A' * 1025}&u=https%3A%2F%2Fexample.invalid%2Fa",
            "https://magic.solutionsuite.cn/r?u=https%3A%2F%2Fexample.invalid%2Fa",
        ]
        for raw in fallbacks:
            with self.subTest(fallback=raw):
                reply = {"profile": {"userInfo": {"showDescription": True}}, "chatter": {"description": raw}}
                result = project_profile(reply, "41", "zh_cn", lambda _: "", 0)
                self.assertEqual(result, {"signature": raw})

    def test_fetch_enriches_miaobi_icons_and_feishu_doc_titles_with_cache(self):
        t2_promo = self._encode_b62("团队周年活动")
        miaobi_promo = (
            f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_promo&t2={t2_promo}"
            f"&u=https%3A%2F%2Fexample.feishu.cn%2Fwiki%2FWikiSample1"
        )
        miaobi_badge = "https://magic.solutionsuite.cn/r?k=img_v3_02e1_badge"
        doc_url = "https://example.feishu.cn/docx/DocTokenSample1"
        raw_sig = f"{miaobi_badge}\u200b{miaobi_promo}\u200b |{doc_url}\u200b"

        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": raw_sig},
            "profile": {"userInfo": {"showDescription": True}},
        }
        api_calls = []

        def fake_api(method, data):
            api_calls.append((method, data))
            if method == "docs.PullDocByURLsRequest":
                return {
                    "docs": {
                        doc_url: {
                            "docType": 8,
                            "name": "团队知识库合集",
                            "icon": {"type": 1, "Key": "1f525"},
                        }
                    }
                }
            if method == "url_preview.GetTempPreviewByBatchRequest":
                return {
                    "previewResultMap": {
                        miaobi_promo: {
                            "previewEntityV2": {
                                "icon": {
                                    "imageSetV2": {
                                        "imageKey": "img_v3_02e1_promo",
                                        "crypto": {
                                            "type": 1,
                                            "cipher": {
                                                "secret": b"\x01" * 32,
                                                "nonce": b"\x02" * 12,
                                                "additionalData": b"aad",
                                            },
                                        },
                                    }
                                }
                            }
                        }
                    },
                    "previewEntityMap": {
                        miaobi_badge: {
                            "unifiedHeader": {
                                "icon": {"faviconUrl": "https://s1-imfile.feishucdn.com/static-resource/v1/v3_badge.png"}
                            }
                        }
                    },
                }
            return {}

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=fake_api,
        )
        adapter = SimpleNamespace(client=client)
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)

        with patch.object(lark_inbox, "_request", return_value=profile_reply):
            first = action._fetch_layout("41", "zh_cn", new_layout=True)
            second = action._fetch_layout("41", "zh_cn", new_layout=True)

        self.assertEqual(first, second)
        self.assertEqual(len(api_calls), 2, "second fetch must reuse doc and icon preview caches")
        parts = first["signature_parts"]
        self.assertEqual(parts[0], {
            "text": "",
            "icon": "https://s1-imfile.feishucdn.com/static-resource/v1/v3_badge.png",
        })
        self.assertEqual(parts[1]["text"], "团队周年活动")
        self.assertEqual(parts[1]["url"], "https://example.feishu.cn/wiki/WikiSample1")
        self.assertEqual(parts[1]["icon"], "https://s1-imfile.feishucdn.com/static-resource/v1/img_v3_02e1_promo")
        self.assertEqual(parts[1]["icon_cipher"]["type"], 1)
        self.assertEqual(parts[2], {"text": " |"})
        self.assertEqual(parts[3], {"text": "🔥 团队知识库合集", "url": doc_url})

    def test_fetch_degrades_gracefully_when_doc_or_icon_lookup_fails(self):
        t2_promo = self._encode_b62("团队周年活动")
        miaobi_promo = (
            f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_promo&t2={t2_promo}"
            f"&u=https%3A%2F%2Fexample.feishu.cn%2Fwiki%2FWikiSample1"
        )
        miaobi_badge = "https://magic.solutionsuite.cn/r?k=img_v3_02e1_badge"
        doc_url = "https://example.feishu.cn/docx/NoPermDoc1"
        raw_sig = f"{miaobi_badge}\u200b{miaobi_promo}\u200b | {doc_url}\u200b"

        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": raw_sig},
            "profile": {"userInfo": {"showDescription": True}},
        }

        def failing_api(method, _data):
            raise TimeoutError("mock timeout")

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=failing_api,
        )
        adapter = SimpleNamespace(client=client)
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)

        with patch.object(lark_inbox, "_request", return_value=profile_reply):
            result = action._fetch_layout("41", "zh_cn", new_layout=True)

        # Pure icon-only unresolved badge is omitted; decoded Miaobi link stays clean without broken icon;
        # doc link degrades to its original URL without failing the profile card.
        self.assertEqual(result["signature_parts"], [
            {"text": "团队周年活动", "url": "https://example.feishu.cn/wiki/WikiSample1"},
            {"text": " | "},
            {"text": doc_url, "url": doc_url},
        ])

    def test_fetch_supports_ctr_cipher_udicon_v3_fallback_and_shared_doc_cache(self):
        import link_preview

        t2_ctr = self._encode_b62("加密图标链接")
        t2_ud = self._encode_b62("表情图标链接")
        t2_v3 = self._encode_b62("静态图标链接")
        miaobi_ctr = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_ctr&t2={t2_ctr}&u=https%3A%2F%2Fexample.invalid%2Fctr"
        miaobi_ud = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_ud&t2={t2_ud}&u=https%3A%2F%2Fexample.invalid%2Fud"
        miaobi_v3 = f"https://magic.solutionsuite.cn/r?k=v3_00ab_plain&t2={t2_v3}&u=https%3A%2F%2Fexample.invalid%2Fv3"
        doc_url = "https://example.feishu.cn/docx/SharedCachedDoc"
        raw_sig = f"{miaobi_ctr}\u200b {miaobi_ud}\u200b {miaobi_v3}\u200b {doc_url}\u200b"

        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": raw_sig},
            "profile": {"userInfo": {"showDescription": True}},
        }
        shared_cache = link_preview.LinkCache()
        shared_cache.put(link_preview._cache_key(doc_url, "zh_CN"), {"title": "🔥 已有表情标题", "icon_emoji": "🔥"})

        called_methods = []

        def fake_api(method, _data):
            called_methods.append(method)
            if method == "url_preview.GetTempPreviewByBatchRequest":
                return {
                    "previewResultMap": {
                        miaobi_ctr: {
                            "previewEntityV2": {
                                "icon": {
                                    "imageSetV2": {
                                        "imageKey": "img_v3_02e1_ctr",
                                        "crypto": {
                                            "type": 2,
                                            "cipher": {"secret": b"\x03" * 32, "nonce": b"\x04" * 16},
                                        },
                                    }
                                }
                            }
                        },
                        miaobi_ud: {
                            "previewEntityV2": {"icon": {"udIcon": {"unicode": "1f381"}}}
                        },
                    }
                }
            return {}

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=fake_api,
        )
        adapter = SimpleNamespace(client=client, _link_previews=SimpleNamespace(client=client, cache=shared_cache))
        inbox = SimpleNamespace(adapter=adapter)
        adapter.native_inbox = inbox
        action = ProfileAction(inbox)

        with patch.object(lark_inbox, "_request", return_value=profile_reply):
            result = action._fetch_layout("41", "zh_cn", new_layout=True)

        self.assertEqual(called_methods, ["url_preview.GetTempPreviewByBatchRequest"], "shared doc cache must avoid doc RPC")
        parts = result["signature_parts"]
        self.assertEqual(parts[0]["icon_cipher"]["type"], 2)
        self.assertEqual(parts[2]["text"], "🎁 表情图标链接")
        self.assertEqual(parts[4]["icon"], "https://s1-imfile.feishucdn.com/static-resource/v1/v3_00ab_plain")
        self.assertEqual(parts[6]["text"], "🔥 已有表情标题", "must not duplicate emoji already in doc title")

    def test_enrich_timeout_context_overrides_gateway_post_timeout(self):
        with patch("requests.post") as request:
            header = {"x-command": "14015"}
            token = PROFILE_ENRICH_TIMEOUT.set(2.0)
            try:
                lark.gateway_post("https://example.invalid/gateway", headers=header, timeout=15)
                self.assertEqual(request.call_args.kwargs["timeout"], 2.0)
            finally:
                PROFILE_ENRICH_TIMEOUT.reset(token)
            lark.gateway_post("https://example.invalid/gateway", headers=header, timeout=15)
            self.assertEqual(request.call_args.kwargs["timeout"], 15)

    def test_account_switch_blocks_inflight_private_doc_and_icon_cache_pollution(self):
        import link_preview
        import threading

        doc_url = "https://example.feishu.cn/docx/PrivateAccountADoc"
        t2 = self._encode_b62("账号A徽章")
        miaobi_url = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_acct_a&t2={t2}&u=https%3A%2F%2Fexample.invalid%2Fa"
        raw_sig = f"{miaobi_url}\u200b | {doc_url}\u200b"
        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": raw_sig},
            "profile": {"userInfo": {"showDescription": True}},
        }

        entered_doc = threading.Event()
        release_doc = threading.Event()

        def api_a(method, _data):
            if method == "docs.PullDocByURLsRequest":
                entered_doc.set()
                release_doc.wait(timeout=2.0)
                return {"docs": {doc_url: {"name": "账号A私有文档标题"}}}
            if method == "url_preview.GetTempPreviewByBatchRequest":
                return {
                    "previewResultMap": {
                        miaobi_url: {"previewEntityV2": {"icon": {"udIcon": {"unicode": "1f512"}}}}
                    }
                }
            return {}

        def api_b(method, _data):
            if method == "docs.PullDocByURLsRequest":
                return {"noPermUrls": [doc_url]}
            return {}

        client_a = SimpleNamespace(
            auth=SimpleNamespace(user_id="1001", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=api_a,
        )
        client_b = SimpleNamespace(
            auth=SimpleNamespace(user_id="2002", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=api_b,
        )
        cache_a = link_preview.LinkCache()
        cache_b = link_preview.LinkCache()
        previews_a = SimpleNamespace(client=client_a, cache=cache_a)
        previews_b = SimpleNamespace(client=client_b, cache=cache_b)

        # Case 1: switch occurs BEFORE _enrich_signature inspects adapter._link_previews.
        adapter = SimpleNamespace(client=client_a, _link_previews=previews_a)
        inbox_a = SimpleNamespace(adapter=adapter)
        action_a = ProfileAction(inbox_a)

        def switch_during_profile_read(*_args, **_kwargs):
            adapter.client = client_b
            adapter._link_previews = previews_b
            return profile_reply

        with patch.object(lark_inbox, "_request", side_effect=switch_during_profile_read):
            with self.assertRaises(ValueError):
                action_a._fetch_layout("41", "zh_cn", new_layout=True)
        self.assertIsNone(cache_b.get(link_preview._cache_key(doc_url, "zh_CN")),
                          "switched account cache must never receive old account's private doc title")

        # Case 2: switch occurs WHILE account A's doc RPC is already in flight.
        adapter2 = SimpleNamespace(client=client_a, _link_previews=previews_a)
        inbox_a2 = SimpleNamespace(adapter=adapter2)
        action_a2 = ProfileAction(inbox_a2)
        errors = []

        def run_a():
            try:
                with patch.object(lark_inbox, "_request", return_value=profile_reply):
                    action_a2._fetch_layout("41", "zh_cn", new_layout=True)
            except Exception as exc:
                errors.append(exc)

        t = threading.Thread(target=run_a)
        t.start()
        self.assertTrue(entered_doc.wait(timeout=2.0), "account A doc lookup never started")
        adapter2.client = client_b
        adapter2._link_previews = previews_b
        release_doc.set()
        t.join(timeout=3.0)
        self.assertFalse(t.is_alive())
        self.assertTrue(errors and isinstance(errors[0], ValueError), "stale fetch must fail after account switch")
        self.assertIsNone(cache_a.get(link_preview._cache_key(doc_url, "zh_CN")),
                          "in-flight doc result after account switch must not write into old cache")
        self.assertIsNone(cache_b.get(link_preview._cache_key(doc_url, "zh_CN")),
                          "in-flight doc result after account switch must not write into new cache")

    def test_single_and_dual_enrichment_enforce_hard_wall_clock_budget(self):
        import threading
        import time
        import user_profile

        doc_url = "https://example.feishu.cn/docx/SlowDoc1"
        t2 = self._encode_b62("慢速图标")
        miaobi_url = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_slow&t2={t2}&u=https%3A%2F%2Fexample.invalid%2Fslow"
        release = threading.Event()

        def slow_api(_method, _data):
            release.wait(timeout=3.0)
            return {}

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=slow_api,
        )
        adapter = SimpleNamespace(client=client)
        inbox = SimpleNamespace(adapter=adapter)
        action = ProfileAction(inbox)

        try:
            with patch.object(user_profile, "SIGNATURE_ENRICH_TIMEOUT", 0.25):
                # Single-class enrichment (docs only)
                single_reply = {
                    "chatter": {"id": "41", "name": "示例甲", "description": doc_url},
                    "profile": {"userInfo": {"showDescription": True}},
                }
                with patch.object(lark_inbox, "_request", return_value=single_reply):
                    t0 = time.monotonic()
                    single_out = action._fetch_layout("41", "zh_cn", new_layout=True)
                    single_elapsed = time.monotonic() - t0
                self.assertLess(single_elapsed, 0.7, f"single-class enrich blocked {single_elapsed:.2f}s")
                self.assertEqual(single_out["signature"], doc_url)
                self.assertNotIn("signature_parts", single_out)

                # Dual-class enrichment (docs + icons)
                dual_reply = {
                    "chatter": {"id": "42", "name": "示例乙", "description": f"{miaobi_url} | {doc_url}"},
                    "profile": {"userInfo": {"showDescription": True}},
                }
                with patch.object(lark_inbox, "_request", return_value=dual_reply):
                    t0 = time.monotonic()
                    dual_out = action._fetch_layout("42", "zh_cn", new_layout=True)
                    dual_elapsed = time.monotonic() - t0
                self.assertLess(dual_elapsed, 0.7, f"dual-class enrich blocked {dual_elapsed:.2f}s")
                self.assertEqual(dual_out["signature_parts"][0]["text"], "慢速图标")
                self.assertEqual(dual_out["signature_parts"][2]["text"], doc_url)
        finally:
            release.set()

        self.assertLessEqual(user_profile.SIGNATURE_ENRICH_TIMEOUT, 2.0)

    def test_concurrent_failed_doc_lookup_does_not_overwrite_cached_title(self):
        import link_preview
        import threading

        doc_url = "https://example.feishu.cn/docx/RaceDoc1"
        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": doc_url},
            "profile": {"userInfo": {"showDescription": True}},
        }
        started_fail = threading.Event()
        allow_fail_return = threading.Event()
        call_num = 0
        call_lock = threading.Lock()

        def racing_api(method, _data):
            nonlocal call_num
            if method != "docs.PullDocByURLsRequest":
                return {}
            with call_lock:
                call_num += 1
                idx = call_num
            if idx == 1:
                started_fail.set()
                allow_fail_return.wait(timeout=2.0)
                raise TimeoutError("late failure")
            return {"docs": {doc_url: {"name": "并发成功文档标题"}}}

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=racing_api,
        )
        shared_cache = link_preview.LinkCache()
        adapter = SimpleNamespace(client=client, _link_previews=SimpleNamespace(client=client, cache=shared_cache))
        inbox = SimpleNamespace(adapter=adapter)
        action = ProfileAction(inbox)

        with patch.object(lark_inbox, "_request", return_value=profile_reply):
            t_fail = threading.Thread(target=action._fetch_layout, args=("41", "zh_cn"), kwargs={"new_layout": True})
            t_fail.start()
            self.assertTrue(started_fail.wait(timeout=2.0))
            ok_out = action._fetch_layout("41", "zh_cn", new_layout=True)
            self.assertEqual(ok_out["signature_parts"], [{"text": "并发成功文档标题", "url": doc_url}])
            allow_fail_return.set()
            t_fail.join(timeout=3.0)

        cached = shared_cache.get(link_preview._cache_key(doc_url, "zh_CN"))
        self.assertIsNotNone(cached)
        self.assertEqual(cached.get("title"), "并发成功文档标题",
                         "late concurrent failure must not overwrite cached doc title")

    def test_late_enrichment_workers_cannot_write_cache_after_timeout_degrade(self):
        import link_preview
        import threading
        import user_profile

        doc_url = "https://example.feishu.cn/docx/LateWriteDoc"
        t2 = self._encode_b62("迟到图标")
        miaobi_url = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_late&t2={t2}&u=https%3A%2F%2Fexample.invalid%2Flate"
        profile_reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": f"{miaobi_url} | {doc_url}"},
            "profile": {"userInfo": {"showDescription": True}},
        }

        doc_started = threading.Event()
        icon_started = threading.Event()
        release_rpc = threading.Event()
        doc_entered_put = threading.Event()
        allow_doc_put = threading.Event()

        class HookedCache(link_preview.LinkCache):
            def put(self, key, value, *, ttl=None):
                doc_entered_put.set()
                allow_doc_put.wait(timeout=2.0)
                return super().put(key, value, ttl=ttl)

        def delayed_api(method, _data):
            if method == "docs.PullDocByURLsRequest":
                doc_started.set()
                release_rpc.wait(timeout=2.0)
                return {"docs": {doc_url: {"name": "超时后迟到标题"}}}
            if method == "url_preview.GetTempPreviewByBatchRequest":
                icon_started.set()
                release_rpc.wait(timeout=2.0)
                return {
                    "previewResultMap": {
                        miaobi_url: {"previewEntityV2": {"icon": {"udIcon": {"unicode": "1f525"}}}}
                    }
                }
            return {}

        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=delayed_api,
        )
        shared_cache = HookedCache()
        adapter = SimpleNamespace(client=client, _link_previews=SimpleNamespace(client=client, cache=shared_cache))
        inbox = SimpleNamespace(adapter=adapter)
        action = ProfileAction(inbox)

        # Case 1: RPC paused until AFTER timeout degrade; late results must not write doc or icon cache.
        allow_doc_put.set()
        with patch.object(user_profile, "SIGNATURE_ENRICH_TIMEOUT", 0.15):
            with patch.object(lark_inbox, "_request", return_value=profile_reply):
                degraded = action._fetch_layout("41", "zh_cn", new_layout=True)
        self.assertTrue(doc_started.is_set() and icon_started.is_set())
        self.assertEqual(degraded["signature_parts"][0]["text"], "迟到图标")
        self.assertEqual(degraded["signature_parts"][2]["text"], doc_url)
        release_rpc.set()
        # Give background worker threads a brief moment to finish unwinding.
        import time
        time.sleep(0.1)
        self.assertIsNone(shared_cache.get(link_preview._cache_key(doc_url, "zh_CN")),
                          "late doc worker after timeout must not write doc cache")
        self.assertIsNone(action._icon_cache.get((action._scope, "img_v3_02e1_late", "zh_CN")),
                          "late icon worker after timeout must not write icon cache")

        # Case 2: TOCTOU window — worker passes initial timed_out check, pauses right before cache write
        # while timeout degrades, then resumes; atomic write gate must prevent late cache pollution.
        doc_url2 = "https://example.feishu.cn/docx/LateWriteToctouDoc"
        profile_reply2 = {
            "chatter": {"id": "41", "name": "示例甲", "description": doc_url2},
            "profile": {"userInfo": {"showDescription": True}},
        }
        orig_parse = link_preview._parse_doc_entry
        entered_parse = threading.Event()
        release_parse = threading.Event()

        def slow_parse(doc_obj, base):
            entered_parse.set()
            release_parse.wait(timeout=2.0)
            return orig_parse(doc_obj, base)

        client2 = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=lambda m, _d: {"docs": {doc_url2: {"name": "窗口期迟到标题"}}} if m == "docs.PullDocByURLsRequest" else {},
        )
        shared_cache2 = link_preview.LinkCache()
        adapter2 = SimpleNamespace(client=client2, _link_previews=SimpleNamespace(client=client2, cache=shared_cache2))
        action2 = ProfileAction(SimpleNamespace(adapter=adapter2))
        with patch.object(user_profile, "SIGNATURE_ENRICH_TIMEOUT", 0.15), \
             patch.object(link_preview, "_parse_doc_entry", side_effect=slow_parse), \
             patch.object(lark_inbox, "_request", return_value=profile_reply2):
            out2 = action2._fetch_layout("41", "zh_cn", new_layout=True)
        self.assertTrue(entered_parse.is_set())
        self.assertEqual(out2["signature"], doc_url2)
        release_parse.set()
        time.sleep(0.1)
        self.assertIsNone(shared_cache2.get(link_preview._cache_key(doc_url2, "zh_CN")),
                          "worker paused between timed_out check and cache put must not pollute cache after timeout")

        # Case 3: Icon TOCTOU window — worker passes initial check, pauses in _extract_preview_icon
        # while timeout degrades, then resumes; atomic write gate must prevent late icon cache pollution.
        miaobi_url3 = f"https://magic.solutionsuite.cn/r?k=img_v3_02e1_toctou&t2={t2}&u=https%3A%2F%2Fexample.invalid%2Ftoctou"
        profile_reply3 = {
            "chatter": {"id": "41", "name": "示例甲", "description": miaobi_url3},
            "profile": {"userInfo": {"showDescription": True}},
        }
        orig_extract = user_profile._extract_preview_icon
        entered_icon_extract = threading.Event()
        release_icon_extract = threading.Event()

        def slow_extract(res, ent, region_name):
            entered_icon_extract.set()
            release_icon_extract.wait(timeout=2.0)
            return orig_extract(res, ent, region_name)

        client3 = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=lambda m, _d: {
                "previewResultMap": {
                    miaobi_url3: {"previewEntityV2": {"icon": {"udIcon": {"unicode": "1f525"}}}}
                }
            } if m == "url_preview.GetTempPreviewByBatchRequest" else {},
        )
        action3 = ProfileAction(SimpleNamespace(adapter=SimpleNamespace(client=client3)))
        with patch.object(user_profile, "SIGNATURE_ENRICH_TIMEOUT", 0.15), \
             patch.object(user_profile, "_extract_preview_icon", side_effect=slow_extract), \
             patch.object(lark_inbox, "_request", return_value=profile_reply3):
            out3 = action3._fetch_layout("41", "zh_cn", new_layout=True)
        self.assertTrue(entered_icon_extract.is_set())
        self.assertEqual(out3["signature_parts"], [{"text": "迟到图标", "url": "https://example.invalid/toctou"}])
        release_icon_extract.set()
        time.sleep(0.1)
        self.assertIsNone(action3._icon_cache.get((action3._scope, "img_v3_02e1_toctou", "zh_CN")),
                          "late icon worker paused before cache put must not pollute icon cache after timeout")

    def test_link_preview_late_no_perm_does_not_overwrite_signature_cached_title(self):
        import link_preview
        import link_preview_fetch
        import threading

        doc_url = "https://example.feishu.cn/docx/SharedRaceDoc"
        shared_cache = link_preview.LinkCache()
        base = link_preview.classify_url(doc_url)
        ck = link_preview._cache_key(doc_url, "zh_CN")

        preview_started = threading.Event()
        release_preview = threading.Event()

        def preview_api(method, _data):
            if method == "docs.PullDocByURLsRequest":
                preview_started.set()
                release_preview.wait(timeout=2.0)
                return {"noPermUrls": [doc_url]}
            return {}

        preview_client = SimpleNamespace(api=preview_api)
        t = threading.Thread(
            target=link_preview_fetch._resolve,
            args=(None, preview_client, shared_cache, [({}, [(doc_url, "", base)])], {ck}, lambda _u: "", "zh_CN"),
        )
        t.start()
        self.assertTrue(preview_started.wait(timeout=2.0))

        # Signature enrichment succeeds and caches the doc title while LinkPreviews is still in flight.
        shared_cache.put(ck, dict(base, title="签名已解析标题"))
        release_preview.set()
        t.join(timeout=2.0)
        self.assertFalse(t.is_alive())

        cached = shared_cache.get(ck)
        self.assertIsNotNone(cached)
        self.assertEqual(cached.get("title"), "签名已解析标题",
                         "late link_preview noPermUrls must not overwrite cached title")
        self.assertFalse(cached.get("no_perm"))

    def test_non_http_markdown_signature_degrades_to_plain_label(self):
        raw = "[标签](ftp://example.invalid/file)"
        reply = {
            "chatter": {"id": "41", "name": "示例甲", "description": raw},
            "profile": {"userInfo": {"showDescription": True}},
        }
        projected = project_profile(reply, "41", "zh_cn", lambda k: k, now=1000)
        self.assertEqual(projected["signature"], "标签")
        self.assertEqual(projected["signature_parts"], [{"text": "标签"}])

        # Same through ProfileAction._fetch_layout (include_docs=True path).
        client = SimpleNamespace(
            auth=SimpleNamespace(user_id="11", region=SimpleNamespace(name="feishu", locale="zh_CN")),
            api=lambda *_a, **_k: {},
        )
        adapter = SimpleNamespace(client=client)
        action = ProfileAction(SimpleNamespace(adapter=adapter))
        with patch.object(lark_inbox, "_request", return_value=reply):
            fetched = action._fetch_layout("41", "zh_cn", new_layout=True)
        self.assertEqual(fetched["signature"], "标签")
        self.assertEqual(fetched["signature_parts"], [{"text": "标签"}])
