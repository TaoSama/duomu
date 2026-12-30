"""Exercise CLI action dispatch against the pinned Feishu protobufs, offline."""
import base64
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))
UPSTREAM = os.environ.get("LARKX_UPSTREAM")
if not UPSTREAM:
    raise unittest.SkipTest("LARKX_UPSTREAM not set")

import agent_actions
import lark
import lark_edit
import peer
import richtext

NOW = 1_800_000_000
CHAT, MID, OWNER = "31", "90", "12"


class EditMessage(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.U = lark.load_upstream(UPSTREAM, work.name, "feishu")
        self.M = self.U.L.entities.Message
        self.raw = dict(id=MID, chatId=CHAT, fromId=OWNER, fromType=self.M.USER,
                        type=self.M.TEXT, status=self.M.NORMAL, createTime=NOW - 30)
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.auth = SimpleNamespace(user_id=OWNER)
        self.adapter.client = self
        self.ext = SimpleNamespace(_backend=lambda: self.adapter)
        self.writes = []
        self.partial_reply = None
        self.ack = {"message": {"id": MID}}
        self.status = 0
        self.on_pull = lambda: None

    def _gateway_post(self, packet):
        if packet.cmd == 8:
            _, request, response = self.U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")
            self.assertEqual(list(request.FromString(packet.payload).messageIds), [MID])
            raw = dict(self.raw)
            if "content" in raw:
                raw["content"] = base64.b64encode(raw["content"]).decode("ascii")
            data = {"messages": {MID: raw}}
            self.on_pull()
        else:
            self.assertEqual(packet.cmd, 900010)
            _, request, response = self.U.gateway.resolve_cmd(lark_edit.EDIT_REQUEST)
            self.writes.append(request.FromString(packet.payload))
            data = self.ack
        reply = self.U.gateway.request_from_dict(response, data)
        if packet.cmd == 8 and self.partial_reply is not None:
            reply.messages[MID].partialReplyInfo.CopyFrom(self.partial_reply)
        return self.U.P.Packet(cmd=packet.cmd, status=self.status if packet.cmd != 8 else 0,
                               payload=reply.SerializeToString()).SerializeToString()

    def edit(self, footer=None, footer_prefix=None, recorded_footer=None, **params):
        args = {"chat": CHAT, "message_id": MID, "text": "改到周一", **params}
        with patch.object(lark_edit.time, "time", return_value=NOW):
            if footer is None and footer_prefix is None and recorded_footer is None:
                return agent_actions.execute(self.ext, "edit_message", args, "ref")
            return agent_actions.execute(
                self.ext, "edit_message", args, "ref",
                footer=footer, footer_prefix=footer_prefix,
                recorded_footer=recorded_footer,
            )

    def test_edit_uses_host_rendered_footer_verbatim(self):
        custom = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒"
        self.edit(text="编辑正文", footer=custom)
        self.assertEqual(self.writes[0].content.richText.innerText, "编辑正文\n\n" + custom)

        self.writes.clear()
        old = self.U.L.entities.PostContent(text="原文")
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.edit(text="富文本正文\n\n" + custom, footer=custom)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText.count(custom), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

        self.writes.clear()
        self.edit(text="无尾标", ai_footer=False, footer=custom)
        self.assertEqual(self.writes[0].content.richText.innerText, "无尾标")

    def test_edit_replaces_only_recorded_or_builtin_fixed_footers(self):
        new_default = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 13秒"
        # 1. Built-in default footer elapsed changed from 12秒 -> 13秒 (must replace, 1 footer)
        self.edit(text="更新内容\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", footer=new_default)
        self.assertEqual(self.writes[0].content.richText.innerText, "更新内容\n\n" + new_default)

        # 2. Legacy built-in footer replaced by new unified footer (both Duomu and Collie)
        for legacy in ("AI 代发（Duomu）", "AI 代发（Collie）"):
            self.writes.clear()
            self.edit(text="旧消息正文\n\n" + legacy, footer=new_default)
            self.assertEqual(self.writes[0].content.richText.innerText, "旧消息正文\n\n" + new_default)

        # 3. Styled / rainbow HTML tags or blockquote around built-in footer are matched by plain text
        self.writes.clear()
        styled_old = '> <font color="#DC3B65">🤖</font> <font color="#C95A24">AI 代答</font>，仅供参考 · Codex · 12秒'
        self.edit(text="正文\n\n" + styled_old, footer=new_default)
        self.assertEqual(self.writes[0].content.richText.innerText, "正文\n\n" + new_default)

        # 4. Custom template with recorded_footer replaces the exact recorded line (and rich POST)
        self.writes.clear()
        old = self.U.L.entities.PostContent(text="原文")
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        old_custom = "✨ 飞书代答 · Claude Code · 12秒"
        new_custom = "✨ 飞书代答 · Codex · 13秒"
        self.edit(text="富文本更新\n\n" + old_custom,
                  footer=new_custom, recorded_footer=old_custom)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText, "富文本更新\n" + new_custom)
        self.assertEqual(rt.innerText.count("✨ 飞书代答"), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

    def test_edit_never_deletes_user_body_and_never_guesses_from_templates(self):
        old_post = self.U.L.entities.PostContent(text="原文")
        for msg_type in (self.M.TEXT, self.M.POST):
            def reset_raw():
                self.writes.clear()
                if msg_type == self.M.TEXT:
                    self.raw.pop("content", None)
                    self.raw.update(type=self.M.TEXT)
                else:
                    self.raw.update(type=self.M.POST, content=old_post.SerializeToString())

            # Case 1: "变更说明\n🤖 AI 代答功能下周上线" — MUST NOT delete user's last line!
            reset_raw()
            new_default = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 13秒"
            self.edit(text="变更说明\n🤖 AI 代答功能下周上线", footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertIn("🤖 AI 代答功能下周上线", got)
            self.assertIn(new_default, got)

            # Case 1b: Built-in head followed by non-metadata prose MUST NOT be deleted!
            reset_raw()
            self.edit(text="说明\n🤖 AI 代答，仅供参考 · 周五前提交预算", footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertIn("🤖 AI 代答，仅供参考 · 周五前提交预算", got)
            self.assertIn(new_default, got)

            # Case 2: "备注：周五前提交预算" and "备注 · 周五前提交预算" MUST NOT be deleted!
            for body_line in ("备注：周五前提交预算", "备注 · 周五前提交预算"):
                reset_raw()
                self.edit(text="预算通知\n" + body_line, footer="备注 · Codex", footer_prefix="备注")
                got = self.writes[0].content.richText.innerText
                self.assertIn(body_line, got)
                self.assertIn("备注 · Codex", got)

            # Case 3: Pure-variable template "{agent} · {model}" — "会议纪要\n周五前提交预算"
            # and single-line "周五前提交预算" MUST NOT lose user text!
            reset_raw()
            self.edit(text="会议纪要\n周五前提交预算", footer="Codex · GPT-5.4")
            got = self.writes[0].content.richText.innerText
            self.assertIn("会议纪要", got)
            self.assertIn("周五前提交预算", got)
            self.assertIn("Codex · GPT-5.4", got)

            reset_raw()
            self.edit(text="周五前提交预算", footer="Codex · GPT-5.4")
            got = self.writes[0].content.richText.innerText
            self.assertIn("周五前提交预算", got)
            self.assertIn("Codex · GPT-5.4", got)

            # Case 4: Unrecorded custom template old message is NOT guessed/deleted (keeps old line + new footer)
            reset_raw()
            self.edit(text="进展更新\n\nClaude Code 为你代答", footer="Codex 为你代答")
            got = self.writes[0].content.richText.innerText
            self.assertIn("Claude Code 为你代答", got)
            self.assertIn("Codex 为你代答", got)

            # Case 4b: Human prose ending in "为你代答" is never deleted
            reset_raw()
            self.edit(text="翻译下面这句话\n我可以为你代答", footer="Codex 为你代答")
            got = self.writes[0].content.richText.innerText
            self.assertIn("翻译下面这句话", got)
            self.assertIn("我可以为你代答", got)
            self.assertIn("Codex 为你代答", got)

            # Case 5: Verbatim recorded_footer from send time IS cleanly replaced
            reset_raw()
            self.edit(text="进展更新\n\nClaude Code 为你代答",
                      footer="Codex 为你代答",
                      recorded_footer="Claude Code 为你代答")
            got = self.writes[0].content.richText.innerText
            self.assertNotIn("Claude Code 为你代答", got)
            self.assertIn("进展更新", got)
            self.assertEqual(got.count("Codex 为你代答"), 1)

    def test_text_stays_plain_and_uses_default_footer(self):
        result = self.edit(text="**原样**\n下一行")
        self.assertEqual(result["items"], [{"message_id": MID}])
        self.assertEqual(len(self.writes), 1)
        req = self.writes[0]
        self.assertEqual((req.msgId, req.type), (int(MID), self.M.TEXT))
        rt = req.content.richText
        self.assertEqual(rt.innerText, "**原样**\n下一行\n\n" + agent_actions.AI_FOOTER)
        node = rt.elements.dictionary[rt.elementIds[0]]
        self.assertEqual(node.tag, richtext.TAG_TEXT)
        self.assertEqual(self.U.L.entities.RichTextElement.TextProperty.FromString(node.property).content, rt.innerText)
        self.assertIn(req.cid, self.adapter.own_cids)

    def test_edit_preserves_binary_partial_reply(self):
        self.partial_reply = self.U.L.entities.PartialReplyInfo()
        rich = richtext.build_plain(self.U.L, "引用的原文")
        element = rich.elements.dictionary[rich.elementIds[0]]
        element.upgradeElement = b"QUJD"
        self.partial_reply.content.CopyFrom(rich)

        self.edit(ai_footer=False)

        reply = self.writes[0].partialReplyInfo
        self.assertEqual(reply, self.partial_reply)
        actual = reply.content.elements.dictionary[rich.elementIds[0]]
        self.assertEqual(actual.property, element.property)
        self.assertEqual(actual.upgradeElement, b"QUJD")

    def test_post_preserves_type_and_title_and_encodes_native_strike(self):
        old = self.U.L.entities.PostContent(title="原来的标题")
        self.raw.update(type=self.M.POST, content=old.SerializeToString(), createTime=0,
                        createTimeMs=NOW * 1000 - 30_000, status=self.M.MODIFIED)
        self.edit(text="~~取消~~，**改期**", ai_footer=False)
        req = self.writes[0]
        self.assertEqual((req.type, req.content.title), (self.M.POST, old.title))
        rt = req.content.richText
        self.assertEqual(rt.innerText, "取消，改期")
        nodes = [rt.elements.dictionary[key] for key in rt.elements.dictionary[rt.elementIds[0]].childIds]
        self.assertEqual(dict(nodes[0].style), {"textDecoration": "line-through"})
        self.assertEqual(dict(nodes[2].style), {"fontWeight": "bold"})

    def test_post_explicit_footer_is_a_single_quote(self):
        old = self.U.L.entities.PostContent(text="原文")
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.edit(text="正文\n\n" + agent_actions.AI_FOOTER, ai_footer=True)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText.count(agent_actions.AI_FOOTER), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

    def test_post_edit_serializes_native_mention(self):
        old = self.U.L.entities.PostContent(title="示例标题")
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.edit(text='请 <at user_id="123">示例成员</at> 核对', ai_footer=False)

        req, = self.writes
        self.assertEqual((req.type, req.content.title), (self.M.POST, old.title))
        rt = req.content.richText
        self.assertEqual(rt.innerText, "请 @示例成员 核对")
        element_id, = rt.atIds
        node = rt.elements.dictionary[element_id]
        self.assertEqual(node.tag, richtext.TAG_AT)
        at = self.U.L.entities.RichTextElement.AtProperty.FromString(node.property)
        self.assertEqual((at.userId, at.content), ("123", "@示例成员"))

    def test_ineligible_messages_fail_before_edit(self):
        disabled = self.M.DisabledAction
        announcement = self.U.L.entities.PostContent(isGroupAnnouncement=True)
        for fields, code, message in (
            ({"fromId": "19"}, "forbidden", "只能编辑本人"),
            ({"fromType": self.M.BOT}, "forbidden", "只能编辑本人"),
            ({"channelId": "32"}, "invalid_params", "找不到当前会话"),
            ({"type": self.M.IMAGE}, "invalid_params", "只支持编辑"),
            ({"createTime": NOW - 86400, "editTimeMs": NOW * 1000}, "invalid_params", "24 小时"),
            ({"createTime": 0}, "invalid_params", "无法确认"),
            ({"status": self.M.DELETED}, "invalid_params", "撤回"),
            ({"type": self.M.POST, "content": announcement.SerializeToString()}, "invalid_params", "群公告"),
            ({"type": self.M.POST}, "invalid_params", "无法读取原富文本"),
            ({"disabledAction": {"actions": {str(disabled.EDIT_MESSAGE): {"displayMode": disabled.DISABLE}}}},
             "forbidden", "禁止编辑"),
        ):
            with self.subTest(fields=fields), patch.dict(self.raw, fields):
                with self.assertRaisesRegex(peer.Error, message) as error:
                    self.edit(ai_footer=False)
                self.assertEqual(error.exception.code, code)
        self.assertEqual(self.writes, [])

    def test_account_switch_stops_edit(self):
        self.on_pull = lambda: setattr(self.adapter, "client", None)
        with self.assertRaisesRegex(peer.Error, "登录会话已变更"):
            self.edit()
        self.assertEqual(self.writes, [])

    def test_business_error_with_payload_is_a_failure(self):
        self.status = 403
        with self.assertRaisesRegex(peer.Error, "状态 403"):
            self.edit()
        self.assertEqual(len(self.writes), 1)

    def test_missing_or_wrong_ack_is_uncertain_without_retry(self):
        for ack in ({}, {"message": {"id": "91"}}):
            with self.subTest(ack=ack):
                self.ack = ack
                with self.assertRaises(peer.Error) as error:
                    self.edit()
                self.assertEqual(error.exception.code, "uncertain")
        self.assertEqual(len(self.writes), 2)

    def test_edit_push_is_an_update_even_when_first_seen(self):
        self.adapter.me = OWNER
        self.adapter.trigger = "/ai"
        self.raw.update(status=self.M.MODIFIED, chatType=self.M.P2P,
                        content=self.U.L.entities.TextContent(text="/ai 变更正文").SerializeToString())
        history = self.adapter.history
        history.saw_topic_reply(CHAT, None, {"id": MID, "text": "旧正文"})
        history.saw_topic_reply(CHAT, None, {"id": "91", "text": "另一条回复"})
        old_preview, other_preview = (CHAT, "cursor"), ("32", "cursor")
        history.older_previews[old_preview] = ()
        history.older_previews[other_preview] = ()
        push = []
        with patch.object(self.adapter, "mark_working") as mark:
            self.adapter._deliver(lark.message_view.decode(self.U, self.raw), push.append)
            mark.assert_not_called()
        self.assertTrue(push[0]["updated"])
        self.assertEqual(list(history.topic_replies[CHAT]), ["91"])
        self.assertNotIn(old_preview, history.older_previews)
        self.assertIn(other_preview, history.older_previews)
