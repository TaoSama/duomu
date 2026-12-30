"""Synthetic Feishu system notices through the same paths as history and forwards."""
import unittest
from types import SimpleNamespace
from unittest.mock import patch

from test_adapter import U
import forward_view
import history
import message_view


def raw_notice(notice):
    return {"id": "101", "chatId": "12", "type": message_view.SYSTEM, "createTime": 1700000001,
            "content": notice.SerializeToString()}


class SystemMessageTest(unittest.TestCase):
    def test_history_and_forward_never_join_unlabelled_parameters(self):
        notice = U.L.entities.SystemContent(messageTemplate="Example_Notice_Key")
        notice.contents["first"] = "7"
        notice.sysContentValues["second"].items.add(text="0")
        notice.sysContentValues["third"].items.add(text="7")
        raw = raw_notice(notice)
        adapter = SimpleNamespace(U=U, me="31", user_pictures=lambda *_: {}, fill_forward_authors=lambda *_: None,
                                  describe_message=lambda msg, _, locale: message_view.describe(U, msg, locale=locale))
        reader = history.History(adapter, SimpleNamespace(enrich=lambda *args, **kwargs: False))
        for locale, expected in (("zh_CN", "[系统消息]"), ("en_US", "[System message]")):
            with self.subTest(locale=locale):
                row, = reader.render_rows("12", [raw], locale=locale)
                self.assertEqual(row["view"]["kind"], "system")
                self.assertEqual(row["view"]["nodes"][0]["text"], expected)
                self.assertEqual(row["preview"], expected)
                self.assertEqual(row["text"], expected)
                self.assertEqual(forward_view._body(U, raw, None, locale), (expected, row["view"]))

    def test_no_template_or_incomplete_template(self):
        for template in ("", " ", "{count}", "{count} · {count}", "42", "{missing} 已加入群聊", "%missing joined"):
            with self.subTest(template=template):
                data = {"messageTemplate": template, "contents": {"count": "7"}}
                self.assertEqual(message_view.system_text(data), "[系统消息]")
        self.assertEqual(message_view.system_text({}, "en_US"), "[System message]")

    def test_template_beats_fallback_and_preserves_numbers(self):
        data = {"i18nMessageTemplate": {"zh_CN": "共 {total} 人，新增 {new} 人", "en_US": "%total members, %new new"},
                "contents": {"total": "15"}, "newContentValues": {"new": {"text": "0"}}}
        self.assertEqual(message_view.system_text(data), "共 15 人，新增 0 人")
        self.assertEqual(message_view.system_text(data, "en_US"), "15 members, 0 new")
        data["i18nMessageTemplate"]["en_US"] = "Notice_Updated"
        data["messageTemplate"] = "There are {total} members."
        self.assertEqual(message_view.system_text(data, "en_US"), "There are 15 members.")

    def test_guide_title_is_readable_without_template(self):
        notice = U.L.entities.SystemContent()
        title = notice.systemExtraContent.guideContent.title
        title.text = "请查看群公告"
        title.i18nText["en_US"] = "Review the group announcement"
        msg = message_view.decode(U, raw_notice(notice))
        self.assertEqual(message_view.describe(U, msg)[1], "请查看群公告")
        self.assertEqual(message_view.describe(U, msg, locale="en_US")[1], "Review the group announcement")

    def test_gateway_template_uses_all_versions_of_parameter_maps(self):
        notice = U.L.entities.SystemContent(messageTemplate="{group}：新增 {new}，共 {total} 人")
        notice.contentValues["group"].text = "示例群"
        notice.newContentValues["new"].text = "0"
        notice.sysContentValues["total"].items.add(text="12")
        msg = message_view.decode(U, raw_notice(notice))
        self.assertEqual(message_view.describe(U, msg)[1], "示例群：新增 0，共 12 人")

    def test_known_event_without_template_does_not_guess_parameter_order(self):
        S = U.L.entities.SystemContent
        for event, zh, en in ((S.VC_MEETING_END_NOTIFY_DURATION_HR_MIN_SEC, "会议已结束", "Meeting ended"),
                              (S.USER_QUIT_GROUP, "有成员退出了群聊", "A member left the group")):
            notice = S(type=event)
            notice.contents["unknown"] = "7"
            msg = message_view.decode(U, raw_notice(notice))
            self.assertEqual(message_view.describe(U, msg)[1], zh)
            self.assertEqual(message_view.describe(U, msg, locale="en_US")[1], en)

    def test_type_number_fallback_and_template_precedence(self):
        S = U.L.entities.SystemContent
        notice = S(typeNum=S.VC_MEETING_STARTED)
        notice.contents["count"] = "3"
        msg = message_view.decode(U, raw_notice(notice))
        self.assertEqual(message_view.describe(U, msg)[1], "会议已开始")
        notice.messageTemplate = "会议已开始，已有 {count} 人参会"
        msg = message_view.decode(U, raw_notice(notice))
        self.assertEqual(message_view.describe(U, msg)[1], "会议已开始，已有 3 人参会")

    def test_percent_literals_and_named_placeholders(self):
        for template, expected in (
            ("存储空间已使用 {n}%以上", "存储空间已使用 80%以上"),
            ("Usage: 80%full", "Usage: 80%full"),
            ("Open https://example.org/a%20b?q=%E4%B8%AD", "Open https://example.org/a%20b?q=%E4%B8%AD"),
            ("共 %n人，新增 {added} 人", "共 80人，新增 2 人"),
            ("%n members, %added new", "80 members, 2 new"),
        ):
            with self.subTest(template=template):
                data = {"messageTemplate": template, "contents": {"n": "80", "added": "2"}}
                self.assertEqual(message_view.system_text(data), expected)

    def test_guide_keys_are_not_display_text(self):
        guide = {"title": {"text": "Guide_Title_Key"}, "subTitle": {"text": "请查看群公告"}}
        data = {"systemExtraContent": {"guideContent": guide}}
        self.assertEqual(message_view.system_text(data), "请查看群公告")
        guide["subTitle"]["text"] = "Guide.Subtitle"
        self.assertEqual(message_view.system_text(data, "en_US"), "[System message]")

    def test_unknown_type_uses_type_number_and_simplified_membership(self):
        S = U.L.entities.SystemContent
        for event in (S.SIMPLIFY_USER_JOIN_VIA_QR_CODE_NO_HISTORY, S.SIMPLIFY_USER_INVITE_OTHERS_JOIN,
                      S.SIMPLIFY_USER_JOIN_CHAT_BY_LINK_NO_HISTORY):
            data = {"type": -1, "typeNum": event}
            self.assertEqual(message_view.system_text(data, schema=S), "有新成员加入群聊")
            self.assertEqual(message_view.system_text(data, "en_US", S), "New members joined the group")

    def test_system_decode_skips_compact_decoder(self):
        raw = raw_notice(U.L.entities.SystemContent(messageTemplate="Group updated"))
        with patch.object(U.decoders, "decode_message_content", wraps=U.decoders.decode_message_content) as compact:
            msg = message_view.decode(U, raw)
            compact.assert_not_called()
        self.assertEqual(message_view.describe(U, msg)[1], "Group updated")
