"""Locale projection for Feishu messages using only synthetic payloads."""

import json
import unittest

from test_adapter import U
import message_view


def describe(card, locale, **data):
    return message_view.describe(U, {
        "msg_type": message_view.CARD,
        "content_data": {"jsonCard": json.dumps(card), **data},
    }, locale=locale)


class InboxCardLocaleTest(unittest.TestCase):
    def test_requested_elements_and_header_override_default(self):
        def button(label):
            return {"tag": "button", "text": {"content": label}, "url": "https://example.com/details"}

        card = {
            "header": {
                "title": {"content": "Default title", "i18n_content": {"zH-cN": "巡检", "eN_uS": "Inspection"}},
                "subtitle": {"content": "Default subtitle"},
                "i18n_subtitle": {"ZH_CN": {"content": "合成数据"}, "EN-US": {"content": "Synthetic data"}},
            },
            "body": {"elements": [button("Default button")]},
            "i18n_elements": {"ZH_CN": [button("查看详情")], "eN-Us": [button("View details")]},
        }
        zh, preview = describe(card, "zh_CN")
        en, english_preview = describe(card, "EN-us")
        self.assertEqual((zh["title"], zh["subtitle"], zh["nodes"][0]["text"]), ("巡检", "合成数据", "查看详情"))
        self.assertEqual((en["title"], en["subtitle"], en["nodes"][0]["text"]), ("Inspection", "Synthetic data", "View details"))
        self.assertEqual((preview, english_preview), ("[卡片] 巡检", "[Card] Inspection"))

    def test_packed_card_controls_use_locale_and_preserve_action(self):
        card = {"newBody": {"property": {"elements": [
            {"tag": "button", "property": {
                "text": {"tag": "plain_text", "property": {
                    "content": "Default action", "i18nContent": {"ZH-CN": "打开", "en_us": "Open"},
                }},
                "confirm": {"title": {"i18n_content": {"zh_CN": "确认", "en_US": "Confirm"}}},
                "actions": [{"type": "open_url", "action": {"url": "https://example.com/action"}}],
            }},
            {"tag": "markdown", "property": {"elements": [
                {"tag": "plain_text", "property": {"content": "Default body",
                                                  "i18n_content": {"ZH_CN": "正文", "EN_us": "Body"}}},
            ]}},
            {"tag": "button", "property": {
                "actionType": "action_request",
                "text": {"i18nContent": {"ZH-CN": "审批", "en_us": "Approve"}},
                "actions": [{"type": "action_request", "action": {"actionID": "opaque", "value": {"id": "sample"}}}],
            }},
        ]}}}
        view, _ = describe(card, "en_US")
        button, paragraph, unsupported = view["nodes"]
        self.assertEqual((button["text"], button["url"], button["confirm_title"]),
                         ("Open", "https://example.com/action", "Confirm"))
        self.assertEqual(paragraph["children"][0]["text"], "Body")
        self.assertEqual(unsupported, {"kind": "button", "text": "Approve", "disabled": True})

    def test_missing_locale_preserves_only_available_original(self):
        view, preview = describe({
            "header": {"title": {"en_US": {"content": "Original only"}}},
            "i18n_elements": {"EN_US": [{"tag": "markdown", "content": "Only available in English."}]},
        }, "zh_CN")
        self.assertEqual(view["title"], "Original only")
        self.assertEqual(view["nodes"][0]["text"], "Only available in English.")
        self.assertEqual(preview, "[卡片] Original only")

    def test_gateway_packed_cards_and_legacy_preview_maps(self):
        def packed(text):
            return json.dumps({"elements": [{"tag": "markdown", "content": text}]})

        card = U.L.entities.CardContent(jsonCard=packed("Original body"))
        card.jsonCardI18nInfo.locale = "en_us"
        card.jsonCardI18nInfo.i18nJsonCard["zH_CN"] = packed("原始中文")
        card.jsonCardI18nInfo.i18nJsonCard["eN-US"] = packed("Original English")
        card.cardHeader.mainTitle = "Original title"
        card.cardHeader.mainTitleI18n["zh-CN"] = "巡检"
        card.cardHeader.mainTitleI18n["en_US"] = "Inspection"
        msg = message_view.decode(U, {"type": message_view.CARD, "content": card.SerializeToString()})
        view, _ = message_view.describe(U, msg, locale="zh_CN")
        self.assertEqual((view["title"], view["nodes"][0]["text"]), ("巡检", "原始中文"))
        view, _ = message_view.describe(U, msg, locale="en_US")
        self.assertEqual((view["title"], view["nodes"][0]["text"]), ("Inspection", "Original English"))

        summary = U.L.entities.CardContent(cardDesc="Original summary")
        summary.cardDescI18n["ZH-cn"] = "中文摘要"
        msg = message_view.decode(U, {"type": message_view.CARD, "content": summary.SerializeToString()})
        view, _ = message_view.describe(U, msg, locale="zh_CN")
        self.assertEqual(view["nodes"][0]["text"], "中文摘要")

    def test_localized_system_template_uses_localized_values(self):
        view, preview = message_view.describe(U, {
            "msg_type": message_view.SYSTEM,
            "content_data": {
                "messageTemplate": "{item} was updated.",
                "i18nMessageTemplate": {"ZH-CN": "{item}已更新。", "en_US": "{item} was updated."},
                "contents": {"item": {"i18n_content": {"zh_cn": "合成记录", "en_us": "Sample record"}}},
            },
        }, locale="zh_CN")
        self.assertEqual(view["nodes"][0]["text"], "合成记录已更新。")
        self.assertEqual(preview, "合成记录已更新。")

    def test_gateway_system_message_localizes_structured_item(self):
        card = U.L.entities.SystemContent(messageTemplate="{item}!")
        item = card.sysContentValues["item"].items.add(text="Demo")
        item.i18nText["zh_CN"] = "示例"
        item.i18nText["eN-Us"] = "Sample"
        msg = message_view.decode(U, {"type": message_view.SYSTEM, "content": card.SerializeToString()})
        self.assertEqual(message_view.describe(U, msg, locale="zh_CN")[1], "示例!")
        self.assertEqual(message_view.describe(U, msg, locale="en_US")[1], "Sample!")

    def test_file_label_changes_without_changing_original_name(self):
        file = U.L.entities.FileContent(name="示例.pdf", key="file_sample")
        msg = message_view.decode(U, {"type": message_view.FILE, "content": file.SerializeToString()})
        for locale, label in (("zh_CN", "文件"), ("en_US", "File")):
            view, preview = message_view.describe(U, msg, locale=locale)
            self.assertEqual(view["nodes"][0]["text"], "示例.pdf")
            self.assertEqual(preview, f"[{label}] 示例.pdf")
