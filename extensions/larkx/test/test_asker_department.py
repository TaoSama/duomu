"""Whether an other-trigger request comes from a department the owner named."""
import json
import time
import unittest
from unittest import mock

from test_adapter import FakeClient, U, answer, lark, protobuf_to_dict, richtext

import lark_inbox
import user_profile

OWNER, ASKER, CHAT = "1", "2", "31"
LISTED = ["研发中心-示例部门", "研发中心-示例部门-一组"]


def node(uid, name=LISTED[1], **names):
    return {"department_id": uid, "department_name": {"i18n_vals": {"zh_cn": name, **names}}}


def department_field(value, **said):
    return {"key": "Department", "visible": True, "strFieldVal": value if isinstance(value, str) else json.dumps(value),
            "fieldValueType": user_profile.PROFILE_FIELD_DEPARTMENT, **said}


def profile(uid, *paths, tenant="7", **chatter):
    value = {"department_paths": [{"department_nodes": path} for path in paths]}
    return {
        "chatter": {"id": uid, "type": 1, "tenantId": tenant, "isRegistered": True, "isAnonymous": False,
                    "isFrozen": False, "isGuest": False, **chatter},
        "profile": {"fields": [{"key": "City", "visible": True, "fieldValueType": 1, "strFieldVal": "示例市"},
                               department_field(value)]},
    }


INSIDE = [node("1003")]
ELSEWHERE = [node("2001", "研发中心-别的部门")]


class Departments(unittest.TestCase):
    def setUp(self):
        self.adapter = f = lark.Feishu(U, "feishu", lambda data: None)
        f._set_client(FakeClient(answer("1")), OWNER)
        self.chat = {"id": CHAT, "isCrossTenant": False}
        f.read_chat_info = lambda client, chat: self.chat
        self.profiles = {OWNER: profile(OWNER, ELSEWHERE, INSIDE), ASKER: profile(ASKER, INSIDE)}
        self.reads = []
        patch = mock.patch.object(lark_inbox, "_request", self.request)
        patch.start()
        self.addCleanup(patch.stop)

    def request(self, adapter, method, data, **kw):
        self.assertEqual(method, user_profile.LARK_PROFILE)
        self.reads.append(data["userId"])
        reply = self.profiles[data["userId"]]
        if isinstance(reply, Exception):
            raise reply
        return reply

    def ask(self, uid=ASKER, chat=CHAT, departments=LISTED):
        return self.adapter.inbox_lark_action({
            "action": "asker_in_department", "chat_id": chat, "user_ids": [uid] if uid else [],
            "departments": departments})["in_department"]

    def test_only_a_listed_full_name_counts(self):
        for name, want in ((LISTED[0], True), (LISTED[1], True), ("示例部门", False), ("示例部门-一组", False),
                           ("研发中心", False), (LISTED[0] + "-二组", False), (LISTED[0] + "二", False),
                           (LISTED[0][:-1], False), (LISTED[0] + " ", False), (" " + LISTED[0], False),
                           ("研发中心 - 示例部门", False), ("研发中心－示例部门", False), ("", False), (None, False),
                           ([LISTED[0]], False)):
            with self.subTest(name):
                self.profiles[ASKER] = profile(ASKER, [node("1001", name)])
                self.assertIs(self.ask(), want)
        for name, named, want in (
            ("renamed, the old name left in English", {"i18n_vals": {"zh_cn": "研发中心-新名字", "en_us": LISTED[0]}}, False),
            ("renamed, the old name left as the default", {"i18n_vals": {"zh_cn": "研发中心-新名字"}, "default_val": LISTED[0]}, False),
            ("only another language", {"i18n_vals": {"en_us": LISTED[0]}}, False),
            ("two Chinese names", {"i18n_vals": {"zh_cn": LISTED[0], "zh-CN": "研发中心-新名字"}}, False),
            ("spelled both ways, listed first", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": {"zh_cn": "研发中心-新名字"}}, False),
            ("spelled both ways, listed last", {"i18n_vals": {"zh_cn": "研发中心-新名字"}, "i18nVals": {"zh_cn": LISTED[0]}}, False),
            ("one spelling empty", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": {"zh_cn": ""}}, False),
            ("both spellings alike", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": {"zh_cn": LISTED[0]}}, True),
            ("defaults, listed first", {"default_val": LISTED[0], "defaultVal": "研发中心-新名字"}, False),
            ("defaults, listed last", {"default_val": "研发中心-新名字", "defaultVal": LISTED[0]}, False),
            ("defaults that differ beside a listed name", {"i18n_vals": {"zh_cn": LISTED[0]}, "default_val": "甲", "defaultVal": "乙"}, False),
            ("defaults alike", {"default_val": LISTED[0], "defaultVal": LISTED[0]}, True),
            ("the other spelling in English only", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": {"en_us": "A"}, "defaultVal": "研发中心-新名字"}, False),
            ("the same the other way round", {"i18nVals": {"zh_cn": LISTED[0]}, "i18n_vals": {"en_us": "A"}, "default_val": "研发中心-新名字"}, False),
            ("the other spelling null", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": None}, False),
            ("the other spelling without names", {"i18n_vals": {}, "i18nVals": {"zh_cn": LISTED[0]}}, False),
            ("both without Chinese", {"i18n_vals": {"en_us": "A"}, "i18nVals": {"en_us": "A"}, "default_val": LISTED[0]}, False),
            ("the other default empty", {"default_val": LISTED[0], "defaultVal": ""}, False),
            ("the other default null", {"default_val": None, "defaultVal": LISTED[0]}, False),
            ("one spelling", {"i18n_vals": {"zh_cn": LISTED[0], "en_us": "A"}, "default_val": "A"}, True),
            ("the other spelling alone", {"i18nVals": {"zh_cn": LISTED[0], "en_us": "A"}, "defaultVal": "A"}, True),
            ("one spelling, nothing as default", {"i18n_vals": {"zh_cn": LISTED[0]}, "default_val": ""}, True),
            ("English and the default", {"i18n_vals": {"en_us": "A"}, "default_val": LISTED[0]}, True),
            ("the default beside no translations", {"i18n_vals": {}, "default_val": LISTED[0]}, True),
            ("the other spelling unreadable", {"i18n_vals": {"zh_cn": LISTED[0]}, "i18nVals": [LISTED[0]]}, False),
            ("only the default", {"default_val": LISTED[0]}, True), ("plain", LISTED[0], True),
            ("unreadable", {"i18n_vals": [LISTED[0]], "default_val": LISTED[0]}, False), ("none", None, False),
        ):
            with self.subTest(name):
                self.profiles[ASKER] = profile(ASKER, [{"department_id": "1001", "department_name": named}])
                self.assertIs(self.ask(), want)
        for uid in ("", None, "0", "x"):
            self.profiles[ASKER] = profile(ASKER, [node(uid)])
            self.assertFalse(self.ask(), "without an id: %r" % uid)

    def test_the_name_is_the_one_the_card_shows(self):
        self.profiles[ASKER] = profile(ASKER, INSIDE)
        self.assertTrue(self.ask())
        with mock.patch.object(user_profile, "local_text", return_value="研发中心-新名字"):
            self.assertFalse(self.ask())

    def test_exactly_one_department(self):
        for name, paths in (("none", []), ("no nodes", [[]]), ("two posts", [INSIDE, ELSEWHERE]),
                            ("two posts inside", [INSIDE, INSIDE]), ("two nodes", [[node("1001"), *INSIDE]]),
                            ("an unreadable path", [INSIDE, None]), ("an unreadable node", [[*INSIDE, None]]),
                            ("an empty node", [[*INSIDE, {}]]), ("nodes of another type", ["1003"])):
            with self.subTest(name):
                self.profiles[ASKER] = profile(ASKER, *paths)
                self.assertFalse(self.ask())
        good = {"department_paths": [{"department_nodes": INSIDE}]}
        for name, value in (("null path", {"department_paths": [*good["department_paths"], None]}),
                            ("empty path", {"department_paths": [*good["department_paths"], {}]}),
                            ("paths of another type", {"department_paths": good["department_paths"][0]}),
                            ("no paths", {}), ("a list", [good]), ("broken", json.dumps(good)[:-2]), ("nothing", "")):
            with self.subTest(name):
                self.profiles[ASKER] = profile(ASKER)
                self.profiles[ASKER]["profile"]["fields"] = [department_field(value)]
                self.assertFalse(self.ask())

    def test_other_evidence_must_not_disagree(self):
        good = json.dumps({"department_paths": [{"department_nodes": INSIDE}]})
        other = json.dumps({"department_paths": [{"department_nodes": ELSEWHERE}]})
        for name, extra in (("empty", department_field("")), ("broken", department_field("{")),
                            ("another", department_field(other)), ("the same again", department_field(good)),
                            ("another, hidden", department_field(other, visible=False)),
                            ("another, as text", department_field(other, fieldValueType=1)),
                            ("not a field", None), ("an empty field", {})):
            with self.subTest("a second field: " + name):
                self.profiles[ASKER] = profile(ASKER, INSIDE)
                self.profiles[ASKER]["profile"]["fields"].append(extra)
                self.assertFalse(self.ask())
        for name, field in (("two values", department_field(other, jsonFieldVal=good)),
                            ("a text field", department_field(good, fieldValueType=1)),
                            ("a broken second value", department_field(good, fieldVal=b"{"))):
            with self.subTest(name):
                self.profiles[ASKER] = profile(ASKER)
                self.profiles[ASKER]["profile"]["fields"] = [field]
                self.assertFalse(self.ask())
        for name, listed, want in (("the same", [{"id": "1003"}], True), ("none", [], True), ("another", [{"id": "1001"}], False),
                                   ("one more", [{"id": "1003"}, {"id": "2001"}], False), ("no id", [{"name": "甲"}], False),
                                   ("unreadable", [{"id": "1003"}, None], False), ("another type", "1003", False)):
            with self.subTest("the person's record: " + name):
                self.profiles[ASKER] = profile(ASKER, INSIDE, department=listed)
                self.assertIs(self.ask(), want)
        for name, shown in (("no profile", None), ("fields of another type", {"fields": {}}), ("nothing", {})):
            with self.subTest(name):
                self.profiles[ASKER] = {**profile(ASKER, INSIDE), "profile": shown}
                self.assertFalse(self.ask())

    def test_only_a_colleagues_complete_profile_counts(self):
        for person in (ASKER, OWNER):
            sound = lambda **chatter: profile(person, INSIDE, **chatter)
            missing = {name: sound() for name in ("id", "type", "tenantId", "isRegistered", "isAnonymous", "isFrozen", "isGuest")}
            for name, reply in missing.items():
                del reply["chatter"][name]
            for name, reply in (
                *(("no " + name, reply) for name, reply in missing.items()),
                ("no record", {**sound(), "chatter": None}),
                ("not to be found", {**sound(), "permission": {"canNotFind": True}}),
                *(("canNotFind %r" % said, {**sound(), "permission": {"canNotFind": said}}) for said in (None, "", "是", 0)),
                ("empty id", sound(id="")),
                ("frozen", sound(isFrozen=True)),
                ("frozen, wrong type", sound(isFrozen=0)),
                ("guest", sound(isGuest=True)),
                ("not registered", sound(isRegistered=False)),
                ("bot", sound(type=2)),
                ("bot settings", sound(botConfig={"isAgent": True})),
                ("empty bot settings", sound(botConfig={})),
                ("anonymous", sound(isAnonymous=True)),
                ("someone else's reply", profile("3", INSIDE)),
                ("another organisation", sound(tenant="8")),
                ("lookup failed", ValueError("refused")),
            ):
                with self.subTest(name, person=person):
                    self.profiles[person] = reply
                    self.assertFalse(self.ask())
            for permission in ({}, {"permission": {}}, {"permission": {"canNotFind": False}}):
                self.profiles[person] = {**sound(), **permission}
                self.assertTrue(self.ask(), permission)

    def test_an_unknown_organisation_is_not_the_same_one(self):
        for person in (ASKER, OWNER):
            self.profiles[person] = profile(person, INSIDE, tenant=None)
        self.assertFalse(self.ask())

    def test_the_department_has_to_be_shown(self):
        def tab(**said):
            field = profile(ASKER, INSIDE)["profile"]["fields"][-1]
            return {"content": json.dumps({"single_field": {
                "key": "Department", "field_value_type": user_profile.PROFILE_FIELD_DEPARTMENT,
                "str_field_val": field["strFieldVal"], **said}})}

        self.profiles[ASKER]["profile"] = {"tabs": [tab(visible=True)]}
        self.assertTrue(self.ask())
        for name, tabs in (("hidden", [tab(visible=False)]), ("not said", [tab()]),
                           ("a second one hidden", [tab(visible=True), tab(visible=False)]),
                           ("an unreadable one", [tab(visible=True), {"content": "{"}]),
                           ("one without content", [tab(visible=True), {"key": "x"}]),
                           ("a broken field", [tab(visible=True), {"content": '{"single_field": null}'}]),
                           ("null", [tab(visible=True), None])):
            with self.subTest(name):
                self.profiles[ASKER]["profile"] = {"tabs": tabs}
                self.assertFalse(self.ask())
        for visible in (False, None):
            self.profiles[ASKER] = profile(ASKER, INSIDE)
            self.profiles[ASKER]["profile"]["fields"][-1]["visible"] = visible
            self.assertFalse(self.ask())

    def test_the_log_tells_why_but_not_who(self):
        for reply, why in ((profile(ASKER, INSIDE, isFrozen=True, name="甲"), "isFrozen"),
                           (profile(ASKER, ELSEWHERE, name="甲"), "department name not on the list")):
            self.profiles[ASKER] = reply
            with self.assertLogs("larkx.asker_department") as logs:
                self.assertFalse(self.ask())
            self.assertEqual([r.getMessage() for r in logs.records],
                             ["asker's department not confirmed: profile: " + why])

    def test_each_question_reads_afresh(self):
        self.assertTrue(self.ask())
        self.profiles[ASKER] = profile(ASKER, ELSEWHERE)
        self.assertFalse(self.ask(), "after a transfer")
        self.profiles[ASKER] = profile(ASKER, INSIDE)
        self.assertTrue(self.ask())
        self.chat = {**self.chat, "isCrossTenant": True}
        self.assertFalse(self.ask(), "after outsiders joined")

    def test_chat_is_read_afresh(self):
        del self.adapter.read_chat_info
        cached = self.adapter.names.put
        cached("chatinfo:" + CHAT, {"id": CHAT, "isCrossTenant": False})
        for name, info in (("outsiders joined", {"id": CHAT, "isCrossTenant": True}), ("not said", {"id": CHAT}),
                           ("another chat", {"id": "32", "isCrossTenant": False}), ("not found", None)):
            with self.subTest(name):
                self.adapter.client.get_chat_info = lambda chat: info
                self.assertFalse(self.ask())
        self.assertEqual(self.reads, [])
        self.adapter.client.get_chat_info = lambda chat: {"id": CHAT, "isCrossTenant": False}
        self.assertTrue(self.ask())

    def test_nothing_to_look_up(self):
        self.assertFalse(self.ask(""))
        for departments in (None, [], LISTED[1], {LISTED[1]: 1}):
            self.assertFalse(self.ask(departments=departments), departments)
        self.assertEqual(self.reads, [])

    def test_a_new_sign_in_meanwhile_is_no(self):
        request = self.request

        def signs_in(*args, **kw):
            self.adapter.client = FakeClient(answer("1"))
            return request(*args, **kw)

        with mock.patch.object(lark_inbox, "_request", signs_in):
            self.assertFalse(self.ask())

    def test_messages_look_nobody_up(self):
        f = self.adapter
        f.trigger, f.other_trigger, f.other_trigger_enabled = "/ai", "/aiq", True
        f.user_name = lambda uid, chat: "甲"
        f.chat_info = lambda chat: self.chat
        f.folded = lambda chat: False
        f.chatters = lambda chat: {}
        f._at_me = lambda data: True
        f.names.put("sender_type:" + ASKER, 1)  # the cache takes the sender for a person
        M = U.L.entities.Message
        for text in ("/aiq 问题", "/ai 问题", "随便聊聊"):
            for chat_type in (M.P2P, M.GROUP):
                for extra, vetoed in (({}, False), ({"from_type": M.USER}, False), ({"from_type": M.BOT}, True),
                                      ({"anonymous": True}, True)):
                    out = f.normalize({
                        "msg_id": "9%d" % len(text), "chat_id": CHAT, "from_id": ASKER, "msg_type": 4,
                        "chat_type": chat_type, "create_time": int(time.time()),
                        "content_data": {"richText": protobuf_to_dict(richtext.build(U.L, text))}, **extra})
                    self.assertEqual(out.get("not_person", False), vetoed)
        self.assertEqual(self.reads, [])


if __name__ == "__main__":
    unittest.main()
