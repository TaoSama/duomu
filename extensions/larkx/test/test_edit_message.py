"""Exercise CLI action dispatch against the pinned Feishu protobufs, offline."""
import base64
import os
import sys
import tempfile
import threading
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
        old = self.U.L.entities.PostContent(text="原文\n\n" + custom)
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.edit(text="富文本正文\n\n" + custom, footer=custom)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText.count(custom), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

        self.writes.clear()
        self.edit(text="无尾标", ai_footer=False, footer=custom)
        self.assertEqual(self.writes[0].content.richText.innerText, "无尾标")

    def test_edit_strips_only_verbatim_recorded_or_original_last_footer_once(self):
        old_default = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒"
        new_default = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 13秒"

        # 1. Recorded footer from send history matches new text's last line verbatim -> stripped once.
        self.raw.update(
            type=self.M.TEXT,
            content=self.U.L.entities.TextContent(text="旧内容\n\n" + old_default).SerializeToString(),
        )
        self.edit(text="更新内容\n\n" + old_default, footer=new_default, recorded_footer=old_default)
        self.assertEqual(self.writes[0].content.richText.innerText, "更新内容\n\n" + new_default)

        # 1b. Strips at most ONE trailing matching line (duplicate lines keep the earlier one).
        self.writes.clear()
        self.edit(
            text="更新内容\n" + old_default + "\n" + old_default,
            footer=new_default,
            recorded_footer=old_default,
        )
        self.assertEqual(
            self.writes[0].content.richText.innerText,
            "更新内容\n" + old_default + "\n\n" + new_default,
        )

        # 2. Original POST message's last line equals footer verbatim (no recorded_footer) -> stripped once.
        self.writes.clear()
        old_post = self.U.L.entities.PostContent(text="原文")
        old_post.richText.CopyFrom(richtext.build(self.U.L, "原文", new_default, emojis=self.adapter.emojis))
        self.raw.update(type=self.M.POST, content=old_post.SerializeToString())
        self.edit(text="富文本更新\n\n" + new_default, footer=new_default)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText, "富文本更新\n" + new_default)
        self.assertEqual(rt.innerText.count(new_default), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

        # 3. Custom template with recorded_footer replaces the exact recorded line on POST.
        self.writes.clear()
        old_custom = "✨ 飞书代答 · Claude Code · 12秒"
        new_custom = "✨ 飞书代答 · Codex · 13秒"
        old_custom_post = self.U.L.entities.PostContent(text="原文\n\n" + old_custom)
        self.raw.update(type=self.M.POST, content=old_custom_post.SerializeToString())
        self.edit(text="富文本更新\n\n" + old_custom, footer=new_custom, recorded_footer=old_custom)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText, "富文本更新\n" + new_custom)
        self.assertEqual(rt.innerText.count("✨ 飞书代答"), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

    def test_edit_never_deletes_user_body_quotes_code_blocks_or_unreadable_messages(self):
        old_post = self.U.L.entities.PostContent(text="普通正文")
        new_default = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 13秒"
        for msg_type in (self.M.TEXT, self.M.POST):
            def reset_raw(orig_text="普通正文"):
                self.writes.clear()
                if msg_type == self.M.TEXT:
                    self.raw.update(
                        type=self.M.TEXT,
                        content=self.U.L.entities.TextContent(text=orig_text).SerializeToString(),
                    )
                else:
                    p = self.U.L.entities.PostContent(text=orig_text)
                    self.raw.update(type=self.M.POST, content=p.SerializeToString())

            # Counterexample 1: "请翻译下列文字\n🤖 AI 代答，仅供参考 · GPT-5 下周上线"
            reset_raw()
            self.edit(text="请翻译下列文字\n🤖 AI 代答，仅供参考 · GPT-5 下周上线", footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertIn("请翻译下列文字", got)
            self.assertIn("🤖 AI 代答，仅供参考 · GPT-5 下周上线", got)
            self.assertIn(new_default, got)

            # Counterexample 2: Full footer inside a blockquote MUST NOT be touched
            # even when recorded_footer or original_last matches the unquoted footer.
            reset_raw(orig_text="原文\n\n" + new_default)
            self.edit(text="引用示例\n> " + new_default, footer=new_default, recorded_footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertIn("引用示例", got)
            self.assertEqual(got.count(new_default), 2)

            # Counterexample 3: "🤖 AI 代答，仅供参考 · 12秒 · 12秒" MUST NOT be deleted
            reset_raw()
            self.edit(text="计时说明\n🤖 AI 代答，仅供参考 · 12秒 · 12秒", footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertIn("🤖 AI 代答，仅供参考 · 12秒 · 12秒", got)
            self.assertIn(new_default, got)

            # Counterexample 4: Full footer inside a fenced code block (closed or unclosed)
            # or in the middle of the body MUST NOT be touched.
            for body in (
                "示例：\n```\n" + new_default + "\n```",
                "示例：\n```\n" + new_default,
                "第一段\n" + new_default + "\n第二段",
            ):
                reset_raw(orig_text="原文\n\n" + new_default)
                self.edit(text=body, footer=new_default, recorded_footer=new_default)
                got = self.writes[0].content.richText.innerText
                self.assertEqual(got.count(new_default), 2)

            # Unrecorded built-in/legacy/custom lines on an ordinary message are NOT guessed/deleted.
            for body in (
                "变更说明\n🤖 AI 代答功能下周上线",
                "说明\n🤖 AI 代答，仅供参考 · 周五前提交预算",
                "预算通知\n备注：周五前提交预算",
                "预算通知\n备注 · 周五前提交预算",
                "会议纪要\n周五前提交预算",
                "周五前提交预算",
                "进展更新\n\nClaude Code 为你代答",
                "翻译下面这句话\n我可以为你代答",
                "历史正文\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
                "旧消息正文\n\nAI 代发（Duomu）",
            ):
                reset_raw()
                self.edit(text=body, footer=new_default)
                got = self.writes[0].content.richText.innerText
                self.assertIn(body.splitlines()[-1], got)
                self.assertIn(new_default, got)

        # Counterexample 5: Unreadable original TEXT message (no content / invalid bytes)
        # MUST NOT strip trailing line even if it equals footer.
        for bad_content in (None, b"\xff\xff\xff\xff"):
            self.writes.clear()
            self.raw.update(type=self.M.TEXT)
            if bad_content is None:
                self.raw.pop("content", None)
            else:
                self.raw["content"] = bad_content
            self.edit(text="正文\n\n" + new_default, footer=new_default)
            got = self.writes[0].content.richText.innerText
            self.assertEqual(got.count(new_default), 2)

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
        old = self.U.L.entities.PostContent(text="原文\n\n" + agent_actions.AI_FOOTER)
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.edit(text="正文\n\n" + agent_actions.AI_FOOTER, ai_footer=True)
        rt = self.writes[0].content.richText
        self.assertEqual(rt.innerText.count(agent_actions.AI_FOOTER), 1)
        self.assertEqual(rt.elements.dictionary[rt.elementIds[-1]].tag, richtext.TAG_QUOTE)

    def test_post_edit_draws_the_same_rainbow_footer(self):
        old = self.U.L.entities.PostContent(text="原文")
        self.raw.update(type=self.M.POST, content=old.SerializeToString())
        self.adapter.rainbow_footer = True
        self.edit(text="正文", ai_footer=True)
        edited = self.writes[0].content.richText
        want = richtext.build(self.U.L, "正文", agent_actions.AI_FOOTER, rainbow_footer=True)
        self.assertEqual(edited, want)
        self.assertEqual(len(edited.markdownIds), 1)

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


class ChannelSendingRenderedTests(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.data = work.name
        self.U = lark.load_upstream(UPSTREAM, work.name, "feishu")
        self.M = self.U.L.entities.Message
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.adapter.me = OWNER
        self.adapter.client = SimpleNamespace(auth=SimpleNamespace(user_id=OWNER))

    def test_channel_sending_reports_exact_rendered_markdown_before_submit(self):
        self.check_rendered("Codex 为你代答")

    def test_rainbow_footer_reports_the_text_its_echo_decodes_to(self):
        # The host tells an echo by this text alone, so coloring each character
        # must leave it as the plain footer's.
        for footer in ("Codex 为你代答", "🤖 AI 代答 · Codex · 1分2秒"):
            plain = self.check_rendered(footer)
            self.adapter.rainbow_footer = True
            self.assertEqual(self.check_rendered(footer, colored=True), plain)
            self.adapter.rainbow_footer = False
            self.assertEqual(plain[0], "/ai 请核对预算\n> " + footer)

    def test_channel_send_draws_each_rainbow_footer_line_as_one_element(self):
        import main as ext_main

        ext = ext_main.Extension()
        ext.data, ext.backend, ext.account = self.data, self.adapter, "示例本人"
        ext.loaded.set()
        ext.peer = SimpleNamespace(call=lambda *_args, **_kw: {}, serving=True, closed=threading.Event())
        self.adapter.rainbow_footer = True
        lines = ["AI · A*B <C> · Codex", "第二行 · 1分"]
        with patch.object(self.adapter, "_submit_post", return_value="91") as submit:
            ext.handle("channel.send", {"ref": "r1", "chat": CHAT, "text": "正文\n\n" + "\n".join(lines),
                                        "footer": "\n".join(lines)})
        rich = next(a for a in submit.call_args.args if hasattr(a, "content")).content.richText
        property_type = self.U.L.entities.RichTextElement.MarkdownProperty
        drawn = [property_type.FromString(rich.elements.dictionary[eid].property).content for eid in rich.markdownIds]
        self.assertEqual([richtext.rainbow_text(line) for line in drawn], lines)
        self.assertEqual(list(rich.elements.dictionary[rich.elementIds[-1]].childIds), list(rich.markdownIds))

    def check_rendered(self, footer, colored=False):
        """Sends each kind of Markdown and returns the texts announced."""
        import main as ext_main

        ref_prefix = "%s_%s" % (footer, colored)
        announced = []
        cases = [
            ("bold", "/ai **请核对预算**"),
            ("link_named", "/ai 查看[预算表](https://example.com/budget)"),
            ("link_same_url", "/ai 查看[https://example.com/budget](https://example.com/budget)"),
            ("list", "/ai 待办：\n- 第一项\n- [x] 第二项"),
            ("code", "/ai 检查 `go test`：\n```go\nfmt.Println(1)\n```"),
            ("quote", "/ai 处理一下：\n> 原始需求说明\n补充结论"),
        ]
        for idx, (name, md) in enumerate(cases, 1):
            with self.subTest(name=name):
                events = []
                sent_reqs = []

                ext = ext_main.Extension()
                ext.data = self.data
                ext.backend = self.adapter
                ext.account = "示例本人"
                ext.loaded.set()

                def fake_peer_call(method, params, wait):
                    events.append(("peer", method, params))
                    return {}

                ext.peer = SimpleNamespace(call=fake_peer_call, serving=True, closed=threading.Event())

                def fake_submit(client, U, chat, req, reply_mode):
                    events.append(("submit", chat))
                    sent_reqs.append(req)
                    return f"m_md_{idx}"

                with patch.object(self.adapter, "_submit_post", side_effect=fake_submit):
                    out = ext.handle("connector.actions.do", {
                        "name": "send_message",
                        "args": {"chat": CHAT, "text": md},
                        "footer": footer,
                        "request_id": f"{ref_prefix}_{idx}",
                    })

                self.assertEqual(out["items"][0]["message_id"], f"m_md_{idx}")
                self.assertEqual(len(sent_reqs), 1)
                self.assertEqual(len(events), 2)
                self.assertEqual(events[0][0], "peer")
                self.assertEqual(events[0][1], "channel.sending")
                self.assertEqual(events[1][0], "submit")

                self.assertEqual(len(sent_reqs[0].content.richText.markdownIds), int(colored))

                sending_params = events[0][2]
                announced.append(sending_params["text"])
                self.assertEqual(sending_params["ref"], f"{ref_prefix}_{idx}")
                self.assertEqual(sending_params["chat_id"], CHAT)

                # Decode the EXACT protobuf submitted to Feishu through the
                # real receive pipeline and verify byte-for-byte identity.
                raw_echo = dict(
                    id=f"m_md_{idx}", chatId=CHAT, fromId=OWNER, fromType=self.M.USER,
                    chatType=self.M.GROUP, type=self.M.POST, status=self.M.NORMAL,
                    createTime=NOW,
                    content=self.U.L.entities.PostContent(
                        richText=sent_reqs[0].content.richText
                    ).SerializeToString(),
                )
                decoded = lark.message_view.decode(self.U, raw_echo)
                echoed_text, _ = self.adapter._written(OWNER, decoded["content_data"])
                self.assertEqual(sending_params["text"], echoed_text)
        return announced
