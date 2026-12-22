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
import user_profile
from user_profile import (LARK_PROFILE, PROFILE_NEW_LAYOUT, PROFILE_WEB_VERSION, ProfileAction, ProfileCards, ProfileDenied,
                          profile_request, project_profile)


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
        self.assertNotIn("_department_paths", chinese)

    def test_read_departments_extracts_all_paths_and_ids_fail_closed(self):
        def names(zh, en):
            return {"default_val": en, "i18n_vals": {"zh_cn": zh, "en_us": en}}

        reply = {
            "chatter": {"id": "41", "name": "示例甲"},
            "profile": {
                "fields": [{
                    "key": "Department",
                    "visible": True,
                    "fieldValueType": 100,
                    "strFieldVal": json.dumps({
                        "department_paths": [
                            {"department_nodes": [
                                {"department_id": "od-company", "department_name": names("示例公司", "Example Corp")},
                                {"open_department_id": "od-dept-root", "department_name": names("示例大部门", "Example Division")},
                                {"id": "7001", "name": "示例子团队"},
                            ]},
                            {"department_nodes": [
                                {"departmentId": "od-matrix", "departmentName": "矩阵组"},
                            ]},
                        ],
                    }),
                }],
            },
        }
        client = SimpleNamespace(auth=SimpleNamespace(user_id="11", region=SimpleNamespace(locale="zh_CN")))
        adapter = SimpleNamespace(client=client)
        inbox = lark_inbox.Inbox(adapter)
        adapter.native_inbox = inbox
        calls = []

        def request(_adapter, method, data, **_kwargs):
            self.assertEqual(method, LARK_PROFILE)
            calls.append(data["userId"])
            if data["userId"] == "41":
                return reply
            raise ValueError("directory error")

        with patch.object(lark_inbox, "_request", side_effect=request), \
                patch.object(user_profile.time, "time", side_effect=[1766400000.0, 1766400005.0, 1766400010.0, 1766400015.0]):
            res = inbox.action({"action": "get_user_departments", "user_id": "41"})
            self.assertEqual(res["departments"]["user_id"], "41")
            self.assertEqual(res["departments"]["department_ids"], ["od-company", "od-dept-root", "7001", "od-matrix"])
            self.assertGreater(res["departments"]["observed_at"], 0)
            for expected_name in ("示例公司", "Example Corp", "示例大部门", "Example Division", "示例子团队", "矩阵组"):
                self.assertIn(expected_name, res["departments"]["department_names"])
            # Department lookup must read fresh directory data (bypassing the 60s UI card cache).
            res2 = inbox.action({"action": "get_user_departments", "user_id": "41"})
            self.assertEqual(res2["departments"]["department_ids"], res["departments"]["department_ids"])
            self.assertGreaterEqual(res2["departments"]["observed_at"], res["departments"]["observed_at"])
            self.assertEqual(calls, ["41", "41"])
            # Invalid or failed lookups raise (fail-closed).
            for bad in ("", "not-a-num", "0", "99"):
                with self.assertRaises(ValueError):
                    inbox.action({"action": "get_user_departments", "user_id": bad})

