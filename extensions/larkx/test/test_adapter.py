"""The larkx adapter without a Feishu account (extensions/larkx/README.md, 测试).

LARKX_UPSTREAM is a folder holding LarkAgentX's larkx/ at the pinned
commit; the Python running this has requirements.txt installed.
"""
import itertools
import os
import re
import sys
import tempfile
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ADAPTER = os.path.join(os.path.dirname(HERE), "pkg", "adapter")
UPSTREAM = os.environ.get("LARKX_UPSTREAM", "")
sys.path.insert(0, ADAPTER)

import richtext  # noqa: E402

if not UPSTREAM:
    raise unittest.SkipTest("LARKX_UPSTREAM not set")

import lark  # noqa: E402

U = lark.load_upstream(UPSTREAM, tempfile.mkdtemp(), "feishu")
from protobuf_to_dict import protobuf_to_dict  # noqa: E402

E = U.L.entities.RichTextElement
FOOTER = "🤖 AI 代答，仅供参考 · Claude Code · Opus 5.5 · 12秒"


def tree(rt):
    """The post as nested (tag, text, children) for checking."""
    els = rt.elements.dictionary

    def node(eid):
        el = els[eid]
        text = ""
        if el.tag == richtext.TAG_TEXT:
            p = E.TextProperty()
            p.ParseFromString(el.property)
            text = p.content
        elif el.tag == richtext.TAG_A:
            p = E.AnchorProperty()
            p.ParseFromString(el.property)
            text = p.href
        return (el.tag, text, [node(k) for k in el.childIds])

    return [node(e) for e in rt.elementIds]


def recording_backend(posts):
    def post(*args, before_submit, **kw):
        before_submit("")
        posts.append(args)
        return "sent-id"

    return types.SimpleNamespace(post=post)


class Outbox(unittest.TestCase):
    def test_failed_claim_can_retry_the_same_ref(self):
        from main import Extension
        from peer import Error
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as data:
            ext = Extension()
            ext.data, ext.account, ext.lark = data, "test-account", lark
            posts = []
            ext.backend = recording_backend(posts)
            request = {"ref": "test-ref", "chat": "test-chat", "text": "answer"}

            with patch.object(ext, "_write_json_locked", side_effect=OSError("disk unavailable")):
                with self.assertRaises(Error) as exc:
                    ext.send(request)
                self.assertEqual(exc.exception.code, "not_ready")
                self.assertEqual(posts, [])
            self.assertEqual(ext.send(request), {"message_id": "sent-id"})
            self.assertEqual(ext.send(request), {"message_id": "sent-id"})
            self.assertEqual(ext._read_sent()["test-ref"]["id"], "sent-id")
            self.assertEqual(len(posts), 1)


    def test_send_status_during_durable_claim(self):
        from concurrent.futures import ThreadPoolExecutor
        from threading import Event
        from unittest.mock import patch

        from main import Extension
        from peer import Error

        with tempfile.TemporaryDirectory() as data:
            ext = Extension()
            ext.data, ext.account, ext.lark = data, "test-account", lark
            posts = []
            ext.backend = recording_backend(posts)
            request = {"ref": "progress", "chat": "chat", "text": "working"}
            before_claim, allow_claim = Event(), Event()
            after_claim, allow_send = Event(), Event()
            claim = ext._claim_send

            def gated_claim(ref):
                before_claim.set()
                self.assertTrue(allow_claim.wait(5))
                claim(ref)
                after_claim.set()
                self.assertTrue(allow_send.wait(5))

            self.assertEqual(ext.send_status(request), {"state": "not_found"})
            with patch.object(ext, "_claim_send", side_effect=gated_claim), ThreadPoolExecutor(1) as pool:
                original = pool.submit(ext.send, request)
                try:
                    self.assertTrue(before_claim.wait(5))
                    self.assertEqual(ext.send_status(request), {"state": "pending"})
                    self.assertFalse(os.path.exists(ext._sent_file()))
                    allow_claim.set()
                    self.assertTrue(after_claim.wait(5))
                    self.assertNotIn("id", ext._read_sent()["progress"])
                    self.assertEqual(ext.send_status(request), {"state": "pending"})
                    with self.assertRaises(Error) as duplicate:
                        ext.send(request)
                    self.assertEqual(duplicate.exception.code, "not_ready")
                    self.assertEqual(posts, [])
                finally:
                    allow_claim.set()
                    allow_send.set()
                self.assertEqual(original.result(timeout=5), {"message_id": "sent-id"})
            self.assertEqual(ext.send_status(request), {"state": "sent", "message_id": "sent-id"})
            self.assertEqual(ext._read_sent()["progress"]["id"], "sent-id")
            self.assertEqual(len(posts), 1)


class Blocks(unittest.TestCase):
    def test_markdown(self):
        md = "# 标题\n\n第一段 `x = 1` 和 **粗** 与 *斜*\n> 引用一\n> 引用二\n```py\nprint(1)\n\n```\n- 项目\n见 [文档](https://example.com/d) 或 https://example.com/x。"
        b = richtext.blocks(md, FOOTER)
        self.assertEqual(b[0], ("p", [("text", "标题", richtext.BOLD)]))
        self.assertEqual(b[1], ("p", []))
        self.assertEqual(b[2][1][1], ("code", "x = 1"))
        self.assertIn(("text", "粗", richtext.BOLD), b[2][1])
        self.assertIn(("text", "斜", richtext.ITALIC), b[2][1])
        self.assertEqual(b[3][0], "quote")
        self.assertEqual(len(b[3][1]), 2)
        self.assertEqual(b[4], ("code", "py", ["print(1)", ""]))
        self.assertEqual(b[5], ("p", [("text", "• 项目", {})]))
        self.assertIn(("a", "文档", "https://example.com/d"), b[6][1])
        self.assertIn(("a", "https://example.com/x", "https://example.com/x"), b[6][1])
        self.assertEqual(b[-1], ("quote", [[("text", FOOTER, {})]]))

    def test_plain_stays(self):
        for s in ["a * b * c", "snake_case_name", "2*3=6", "| a | b |"]:
            self.assertEqual(richtext.pieces_text(richtext.blocks(s)[0][1]), s)

    def test_unclosed_fence(self):
        b = richtext.blocks("```\nx")
        self.assertEqual(b, [("code", "", ["x"])])


class Build(unittest.TestCase):
    def test_proto(self):
        rt = richtext.build(U.L, "看 `go test` 和 [链接](https://example.com)\n```go\nfmt.Println()\n```", FOOTER)
        t = tree(rt)
        self.assertEqual([n[0] for n in t], [richtext.TAG_P, richtext.TAG_CODE_BLOCK_V2, richtext.TAG_QUOTE])
        p = t[0][2]
        self.assertEqual(p[1][0], richtext.TAG_CODE)
        self.assertEqual(p[1][2][0][1], "go test")
        self.assertEqual(p[3], (richtext.TAG_A, "https://example.com", []))
        self.assertEqual(len(rt.anchorIds), 1)
        cb = E.CodeBlockV2Property()
        cb.ParseFromString(rt.elements.dictionary[rt.elementIds[1]].property)
        self.assertEqual(cb.language, E.CodeBlockV2Property.Language.Value("GO"))
        self.assertEqual(cb.contents[0].contents[0].content, "fmt.Println()")
        quote = t[2][2]
        self.assertEqual(quote[0][2][0][1], FOOTER)
        self.assertTrue(rt.innerText.endswith(FOOTER))

    def test_inline_emoji_round_trip(self):
        catalog = {"Lark_Emoji_Frown_0": ("皱眉", "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/emoji_frown.png")}
        text = "前[皱眉][未知]后 `[皱眉]`\n```\n[皱眉]\n```"
        rt = richtext.build(U.L, text, emojis=lambda: catalog)
        encoded = [E.EmotionProperty.FromString(el.property).key for el in rt.elements.dictionary.values()
                   if el.tag == E.EMOTION]
        self.assertEqual(encoded, ["Lark_Emoji_Frown_0"])
        self.assertEqual(rt.innerText, "前[皱眉][未知]后 [皱眉]\n[皱眉]")
        self.assertEqual(richtext.to_text(U.L, protobuf_to_dict(rt), emojis=catalog), text)

    def test_back_to_text(self):
        rt = richtext.build(U.L, "第一行 `c`\n> 引\n```\nx\n```", FOOTER)
        text = richtext.to_text(U.L, protobuf_to_dict(rt))
        self.assertEqual(text, "第一行 `c`\n> 引\n```\nx\n```\n> " + FOOTER)

    def test_mention_spans_track_final_text(self):
        rich = at_between("🙂 /ai   ", "u_me", "我", " 问题")
        text, mentions = richtext.to_text_with_mentions(U.L, rich)
        self.assertEqual(text, "🙂 /ai   @我 问题")
        self.assertEqual(len(mentions), 1)
        span = mentions[0]
        self.assertEqual(text[span["start"]:span["end"]], "@我")
        self.assertEqual(span["start"], len("🙂 /ai   "))

        typed = "@我 手打 "
        rich = at_between(typed, "u_me", "我", " /ai")
        text, mentions = richtext.to_text_with_mentions(U.L, rich)
        self.assertEqual(mentions[0]["start"], len(typed), "typed display text is not the structured mention")
        self.assertEqual(text[mentions[0]["start"]:mentions[0]["end"]], "@我")
        text, dropped = richtext.to_text_with_mentions(U.L, rich, drop_at="u_me")
        self.assertEqual((text, dropped), (typed + " /ai", []))

        rich = at_between("@我 前", "u_b", "乙", "\n\n\n后")
        text, mentions = richtext.to_text_with_mentions(U.L, rich)
        self.assertEqual(text, "@我 前@乙\n\n后")
        self.assertEqual(text[mentions[0]["start"]:mentions[0]["end"]], "@乙")

    def test_mention_after_trigger_only_at_immediate_position(self):
        span = {"target": "other", "start": len("/ai   "), "end": len("/ai   @乙")}
        self.assertTrue(richtext.mention_after_trigger("/ai   @乙 问题", [span], "/ai"))
        self.assertFalse(richtext.mention_after_trigger("/ai 帮我回 @乙", [{"target": "other", "start": 8, "end": 10}], "/ai"))
        self.assertFalse(richtext.mention_after_trigger("/ai   @所有人", [dict(span, target="all")], "/ai"))

    def test_docs_container_and_list(self):
        """Feishu's rich editor wraps posts in a DOCS (22) root element; it must not prepend [文档] or glue list items."""
        rt = U.L.entities.RichText()
        els = rt.elements.dictionary
        els["1"].tag = E.DOCS
        els["1"].childIds.extend(["2", "4"])
        els["2"].tag = E.P
        els["2"].childIds.append("3")
        els["3"].tag, els["3"].property = E.TEXT, E.TextProperty(content="/ai 整理文档").SerializeToString()
        els["4"].tag = E.UL
        els["4"].childIds.extend(["5", "7"])
        els["5"].tag = E.LI
        els["5"].childIds.append("6")
        els["6"].tag, els["6"].property = E.A, E.AnchorProperty(href="https://example.com/1", textContent="https://example.com/1").SerializeToString()
        els["7"].tag = E.LI
        els["7"].childIds.append("8")
        els["8"].tag, els["8"].property = E.A, E.AnchorProperty(href="https://example.com/2", textContent="https://example.com/2").SerializeToString()
        rt.elementIds.append("1")

        text = richtext.to_text(U.L, protobuf_to_dict(rt))
        self.assertEqual(text, "/ai 整理文档\n- https://example.com/1\n- https://example.com/2")
        self.assertTrue(lark.is_request(text, "/ai"))


class FakeClient:
    def __init__(self, answer):
        self.answer = answer
        self.sent = []
        self.thread = False

    def _gateway_post(self, packet):
        self.sent.append(packet)
        if isinstance(self.answer, Exception):
            raise self.answer
        return self.answer

    def is_thread_chat(self, chat):
        return self.thread


def answer(mid="", status=0):
    resp = U.P.PutMessageResponse()
    if mid:
        resp.message.id = mid
    pkt = U.P.Packet()
    pkt.status = status
    if mid:
        pkt.payload = resp.SerializeToString()
    return pkt.SerializeToString()


class Post(unittest.TestCase):
    def feishu(self, ans):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.client = FakeClient(ans)
        return f

    def sent(self, f):
        pkt = f.client.sent[-1]
        req = U.L.messages.PutMessageRequest()
        req.ParseFromString(pkt.payload)
        return pkt, req

    def test_verified_bot_dm_uses_literal_text_and_bound_account(self):
        f = self.feishu(answer("7010"))
        f.client.auth = types.SimpleNamespace(user_id="987")
        text = "**原样发送**"
        self.assertEqual(f.post_bot_dm_text("feishu:987", "123", text), "7010")
        _, req = self.sent(f)
        self.assertEqual(req.type, lark.MSG_TEXT)
        self.assertEqual(req.chatId, "123")
        self.assertEqual(req.content.richText.innerText, text)
        self.assertIn(req.cid, f.own_cids)
        with self.assertRaises(lark.NotSent):
            f.post_bot_dm_text("feishu:changed", "123", text)
        self.assertEqual(len(f.client.sent), 1)

    def test_bot_dm_proof_requires_a_private_robot_chat_and_the_account_sender(self):
        f = self.feishu(answer())
        f.client.auth = types.SimpleNamespace(user_id="987")
        f.me = "987"
        f.chat_info = lambda _: {"type": lark.CHAT_P2P}
        f.chatters = lambda _: {"987": ("本人", "", False), "bot": ("机器人", "", True)}
        row = {"chat_id": "123", "owner": True, "sender": "987", "text": "code"}
        f.inbox_recent = lambda *_: {"messages": [row]}
        self.assertTrue(f.verify_bot_dm("feishu:987", "123", "code"))
        self.assertFalse(f.verify_bot_dm("feishu:wrong", "123", "code"))
        self.assertFalse(f.verify_bot_dm("feishu:987", "321", "code"))
        row["sender"] = "bot"
        self.assertFalse(f.verify_bot_dm("feishu:987", "123", "code"))
        row["sender"] = "987"
        f.chat_info = lambda _: {"type": 2}
        self.assertFalse(f.verify_bot_dm("feishu:987", "123", "code"))

    def test_a_ref_fixes_the_client_id(self):
        cids = []
        for ref in ("o1", "o1", "o2", "", ""):  # two computers send o1; "" is a send without a ref
            f = self.feishu(answer("7001"))
            f.post("oc_1", "好", ref=ref)
            cids.append(self.sent(f)[1].cid)
        self.assertEqual(cids[0], cids[1])
        self.assertEqual(len(set(cids)), 4)
        self.assertTrue(all(len(cid) == 10 for cid in cids))

    def test_post(self):
        f = self.feishu(answer("7001"))
        self.assertEqual(f.post("oc_1", "**好**", FOOTER), "7001")
        pkt, req = self.sent(f)
        self.assertEqual((pkt.cmd, req.type, req.chatId), (5, 2, "oc_1"))
        self.assertFalse(req.rootId)
        self.assertEqual(tree(req.content.richText)[-1][0], richtext.TAG_QUOTE)
        self.assertIn(req.cid, f.own_cids)
        self.assertIsNone(f.normalize({"msg_id": "7001", "chat_id": "oc_1", "from_id": "u", "msg_type": 2, "cid": req.cid}))

    def test_post_rainbow_colors_only_footer_and_preserves_text(self):
        body = "**正文**\n> 引用"
        footer = "👩‍💻 **AI** 代答 é 123"
        expected = "👩‍💻 AI 代答 é 123"
        for enabled, suffix in [(False, footer), (True, footer), (True, "")]:
            with self.subTest(enabled=enabled, footer=bool(suffix)):
                feishu = self.feishu(answer("7001"))
                feishu.rainbow_footer = enabled
                feishu.post("oc_1", body, suffix)
                _, request = self.sent(feishu)
                rich = request.content.richText
                elements = rich.elements.dictionary
                quotes = [elements[eid] for eid in rich.elementIds if elements[eid].tag == E.QUOTE]
                self.assertEqual(len(quotes), 1 + bool(suffix))
                self.assertEqual(elements[elements[quotes[0].childIds[0]].childIds[0]].style, {})
                self.assertFalse([element for element in elements.values() if "color" in element.style])
                self.assertEqual(rich.innerText, "正文\n引用" + ("\n" + expected if suffix else ""))
                markdown = [E.MarkdownProperty.FromString(element.property).content
                            for element in elements.values() if element.tag == E.MARKDOWN]
                self.assertEqual(len(rich.markdownIds), len(markdown))
                if enabled and suffix:
                    self.assertEqual(list(quotes[-1].childIds), list(rich.markdownIds))
                    colors = re.findall(r'<span style="color:(#[0-9A-F]{6})">', markdown[0])
                    self.assertEqual(colors, list(richtext.RAINBOW_COLORS) + [richtext.RAINBOW_COLORS[0]])
                    # An HTML block or <font> shows its tags on one of the clients.
                    self.assertTrue(markdown[0].startswith('👩‍💻 <span style="color:#DC3B65">A</span>'))
                    self.assertNotIn("\n", markdown[0])
                    self.assertNotIn("<font", markdown[0])
                else:
                    self.assertFalse(markdown)
                rendered = richtext.to_text(U.L, protobuf_to_dict(rich))
                self.assertEqual(rendered, "正文\n> 引用" + ("\n> " + expected if suffix else ""))

    def test_rainbow_footer_round_trips_special_text_and_keeps_native_elements(self):
        footer = "a_b *c* <x> & `d`\n[文档](https://example.com) AI\n1 [OK]\n———\n末行 | $x$"
        plain = richtext.build(U.L, "正文", footer, emojis={"OK": ("OK", "")})
        rich = richtext.build(U.L, "正文", footer, emojis={"OK": ("OK", "")}, rainbow_footer=True)
        quote = rich.elements.dictionary[rich.elementIds[-1]]
        self.assertEqual([rich.elements.dictionary[eid].tag for eid in quote.childIds],
                         [E.P, E.P, E.P, E.P, E.MARKDOWN])
        self.assertEqual(rich.innerText, plain.innerText)
        emojis = {"OK": ("OK", "")}
        self.assertEqual(richtext.to_text(U.L, protobuf_to_dict(rich), emojis=emojis),
                         richtext.to_text(U.L, protobuf_to_dict(plain), emojis=emojis))
        for line in ("a_b * <x> & ~ [y] \\ | $x$", "&lt;b&gt;", "- 甲", "# 1", "🤖 AI 代答，仅供参考 · Codex · GPT-6.2 Sol · 1分"):
            made = richtext._rainbow_line(line, itertools.cycle(richtext.RAINBOW_COLORS))
            self.assertEqual(richtext.rainbow_text(made), line)
        for other in ("**正文**", '<span style="color:#DC3B65"><b>x</b></span>', "<font color='red'>x</font>"):
            self.assertIsNone(richtext.rainbow_text(other))

    def test_rainbow_footer_escapes_names_and_stays_on_one_line(self):
        for name in ("a_b*c`d", "<b>x</b>", "</span><font color='red'>", "[甲](乙)", "~~x~~ $y$ |z|", "a\\b &lt;",
                     "x\r# y", "x\u2028y"):
            footer = "    AI 代答 · " + name + " · 1分"
            with self.subTest(name=name):
                content = richtext._rainbow_line(footer, itertools.cycle(richtext.RAINBOW_COLORS))
                self.assertEqual(content.splitlines(), [content])
                self.assertFalse(content[0].isspace())
                visible = re.sub(r'<span style="color:#[0-9A-F]{6}">|</span>', "", content)
                self.assertNotRegex(re.sub(r"&#[0-9]+;", "", visible), r"[\\`*_~\[\]<>&$|]")
                self.assertEqual(richtext.rainbow_text(content), " ".join(footer.split()))

    def test_footers_already_sent_with_text_colors_read_the_same(self):
        rich = richtext.build(U.L, "正文", FOOTER)
        want = richtext.to_text(U.L, protobuf_to_dict(rich))
        elements = rich.elements.dictionary
        paragraph = elements[elements[rich.elementIds[-1]].childIds[0]]
        del paragraph.childIds[:]
        for index, run in enumerate(richtext.RAINBOW_RUN.findall(FOOTER)):
            paragraph.childIds.append("old%d" % index)
            element = elements["old%d" % index]
            element.tag = E.TEXT
            element.property = E.TextProperty(content=run).SerializeToString()
            element.style["color"] = richtext.RAINBOW_COLORS[index % 7]
        self.assertEqual(richtext.to_text(U.L, protobuf_to_dict(rich)), want)
        self.assertEqual(want, richtext.to_text(U.L, protobuf_to_dict(
            richtext.build(U.L, "正文", FOOTER, rainbow_footer=True))))

    def test_post_serializes_only_explicit_mentions_outside_code(self):
        import agent_actions
        from main import Extension

        f = self.feishu(answer("7001"))
        tag = '<at user_id="123">示例成员</at>'
        other = "<at user_id='456'>演示同事</at>"
        at_all = '<at user_id="all">所有人</at>'
        plain = ('@人 user@example.test @property <at user_id="abc">非数字</at> '
                 '<at user_id="9223372036854775808">无效 ID</at>')
        escaped = "\\" + tag
        body = f"请 {tag}、{at_all} 和 **{other}** 核对\n{plain}\n{escaped}\n`{tag}`\n```html\n{tag}\n```"

        with tempfile.TemporaryDirectory() as folder:
            ext = Extension()
            ext.data, ext.account, ext.lark, ext.backend = folder, "example", lark, f
            ext.sent = ext._read_sent()
            result = agent_actions.execute(ext, "send_message",
                                           {"chat": "42", "text": body, "ai_footer": False}, "ref")
        self.assertEqual(result["items"], [{"message_id": "7001"}])

        _, req = self.sent(f)
        rt = req.content.richText
        self.assertTrue(req.isNotified)
        self.assertEqual(list(req.atUserIdList), [123, 456])
        self.assertEqual(rt.innerText, f"请 @示例成员、@所有人 和 @演示同事 核对\n{plain}\n{escaped}\n{tag}\n{tag}")
        self.assertEqual(len(rt.atIds), 3)
        props = []
        for element_id in rt.atIds:
            node = rt.elements.dictionary[element_id]
            self.assertEqual(node.tag, richtext.TAG_AT)
            at = E.AtProperty.FromString(node.property)
            props.append((at.userId, at.content))
        self.assertEqual(props, [("123", "@示例成员"), ("all", "@所有人"), ("456", "@演示同事")])
        decoded = protobuf_to_dict(rt)
        self.assertEqual(richtext.at_users(U.L, decoded), {"123", "all", "456"})
        text, spans = richtext.to_text_with_mentions(U.L, decoded)
        self.assertEqual([(m["user_id"], text[m["start"]:m["end"]]) for m in spans], props)

    def test_post_mentions_preserve_special_chars_via_reversible_encoding(self):
        cases = [
            ("123", "A &lt; B", "@A < B"),
            ("124", "A &gt; B", "@A > B"),
            ("125", "R&amp;D", "@R&D"),
            ("126", "&#64;Ops", "@@Ops"),
            ("127", "A&lt;/at&gt;B", "@A</at>B"),
            ("128", 'A &lt;at user_id="999"&gt;B&lt;/at&gt;', '@A <at user_id="999">B</at>'),
            ("all", "所有人", "@所有人"),
        ]
        body = " ".join(f'<at user_id="{uid}">{enc}</at>' for uid, enc, _ in cases)
        rich = richtext.build(U.L, body)
        self.assertEqual(len(rich.atIds), len(cases))
        props = []
        for element_id in rich.atIds:
            node = rich.elements.dictionary[element_id]
            self.assertEqual(node.tag, richtext.TAG_AT)
            at = E.AtProperty.FromString(node.property)
            props.append((at.userId, at.content))
        self.assertEqual(props, [(uid, expected) for uid, _, expected in cases])

    def test_mention_tags_inside_nested_and_indented_code_stay_literal(self):
        tag = '<at user_id="123">示例成员</at>'
        for body in (f"**样例 `文本** {tag}`**", f"> ```html\n> {tag}\n> ```", f"    {tag}"):
            with self.subTest(body=body):
                rich = richtext.build(U.L, body)
                self.assertIn(tag, rich.innerText)
                self.assertFalse(rich.atIds)

    def test_react(self):
        f = self.feishu(answer("1"))
        asked = []
        f.client.api = lambda name, data: asked.append((name, data))
        f.react("7001")
        f.react("doc:d1")
        self.assertEqual(asked, [("reactions.PutReactionRequest", {"messageId": "7001", "reactionType": "OnIt"})])

    def test_mark_working_uses_configured_reaction_then_default(self):
        import threading

        f = self.feishu(answer("1"))
        asked, reacted = [], threading.Event()

        def api(_, data):
            asked.append((data["messageId"], data["reactionType"]))
            reacted.set()

        f.client.api = api
        f.working_reaction = "DONE"
        f.mark_working("7001")
        self.assertTrue(reacted.wait(2), "configured reaction was not sent")
        reacted.clear()
        f.working_reaction = ""
        f.mark_working("7002")
        self.assertTrue(reacted.wait(2), "default reaction was not sent")
        self.assertEqual(asked, [("7001", "DONE"), ("7002", "OnIt")])

    def test_folded(self):
        f = self.feishu(answer("1"))
        f.client.api = lambda name, data: {"cards": {"c1": {"parentCardId": 1000000000000000001}, "c2": {"parentCardId": 0}}}
        self.assertEqual((f.folded("c1"), f.folded("c2"), f.folded("c3")), (True, False, None))

    def test_is_request(self):
        for text, ok in [("/ai 总结一下", True), ("  /AI：查查", True), ("/ai", True), ("/ai\n第二行", True),
                         ("/aide 不算", False), ("说 /ai", False), ("/a", False)]:
            self.assertEqual(lark.is_request(text, "/ai"), ok, text)
        self.assertFalse(lark.is_request("/ai 你好", ""))

    def test_own_request_marked_at_once(self):
        import threading
        import time

        f = self.feishu(answer("1"))
        f.me, f.trigger = "u_me", "/ai"
        f.user_name = lambda uid, chat: ""
        f.names.get = lambda key, look: ""
        asked, done = [], threading.Event()

        def api(name, data):
            asked.append((time.monotonic(), name, data))
            done.set()

        f.client.api = api
        rt = protobuf_to_dict(richtext.build(U.L, "/ai 今天有什么会"))
        msg = {"msg_id": "9", "chat_id": "c", "from_id": "u_me", "msg_type": 4, "chat_type": 1, "content_data": {"richText": rt},
               "create_time": int(time.time())}
        got = time.monotonic()
        f._deliver(dict(msg), lambda m: None, got)
        self.assertTrue(done.wait(2))
        self.assertLess((asked[0][0] - got) * 1000, 20, "the reaction request goes out within 20ms")
        self.assertEqual(asked[0][1:], ("reactions.PutReactionRequest", {"messageId": "9", "reactionType": "OnIt"}))
        f.mark_working("9")  # Collie's own channel.working afterwards
        time.sleep(0.05)
        self.assertEqual(len(asked), 1, "marked once")
        f._deliver(dict(msg, msg_id="10", from_id="u_other"), lambda m: None, got)
        time.sleep(0.05)
        self.assertEqual(len(asked), 1, "someone else's /ai waits for Collie's decision")

    def test_marked_only_when_taken(self):
        """Marked 在做了 only where Collie will take the request: as strict as the hub."""
        import time

        f = self.feishu(answer("1"))
        f.me, f.trigger = "u_me", "/ai"
        asked = []
        f.client.api = lambda name, data: asked.append(data["messageId"])
        f.react = lambda mid, *_args: asked.append(mid)
        now = int(time.time())

        def msg(mid, text, **kw):
            rt = protobuf_to_dict(richtext.build(U.L, text))
            m = {"msg_id": mid, "chat_id": "c", "from_id": "u_me", "msg_type": 4, "chat_type": 1,
                 "content_data": {"richText": rt}, "create_time": now}
            m.update(kw)
            return m

        f._quick(msg("1", "/ai 好"), None)
        f._quick(msg("2", "/ai 旧的", create_time=now - 3600), None)  # history
        f.own_cids["c-ours"] = True
        f._quick(msg("3", "/ai 回声", cid="c-ours"), None)  # this adapter's own post
        post = msg("4", "/ai 帖子", msg_type=2)
        post["content_data"]["title"] = "标题"  # Collie reads "**标题**\n/ai …": no request
        f._quick(post, None)
        f.ignored = True
        f._quick(msg("5", "/ai 被忽略"), None)
        time.sleep(0.1)
        self.assertEqual(asked, ["1"])

    def test_reply_in_topic(self):
        f = self.feishu(answer("7002"))
        f.recent["m_child"] = ("m_root", "问")
        f.post("oc_1", "答", "", "m_child")
        _, req = self.sent(f)
        self.assertEqual((req.rootId, req.parentId, req.isReplyInThread), ("m_root", "m_root", True))
        f.client.thread = True
        f.recent["m_new"] = ("", "新话题")
        f.post("oc_1", "答", "", "m_new")
        _, req = self.sent(f)
        self.assertEqual((req.rootId, req.isReplyInThread), ("m_new", False))

    def test_outcomes(self):
        import requests

        with self.assertRaises(lark.NotSent):
            self.feishu(answer(status=10008)).post("c", "x")
        with self.assertRaises(lark.Unsure):
            self.feishu(answer()).post("c", "x")
        with self.assertRaises(lark.Unsure):
            self.feishu(requests.exceptions.ReadTimeout("slow")).post("c", "x")
        with self.assertRaises(lark.NotSent):
            self.feishu(requests.exceptions.ConnectTimeout("no route")).post("c", "x")


class Normalize(unittest.TestCase):
    def test_text(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.me, f.self_chat = "u_me", "c_self"
        f.user_name = lambda uid, chat: {"u_me": "我", "u_a": "甲"}.get(uid, "")
        f.chat_info = lambda chat: {"name": "示例群", "isRemind": chat != "c_g"}
        f.folded = lambda chat: chat == "c_g"
        rt = richtext.build(U.L, "你好 `x`")
        content = {"richText": protobuf_to_dict(rt)}
        m = f.normalize({"msg_id": "1", "chat_id": "c_g", "from_id": "u_a", "msg_type": 4, "chat_type": 2,
                         "content_data": content, "root_id": "0", "create_time": 1764000000})
        self.assertEqual((m["text"], m["chat_kind"], m["chat"], m["owner"], m["sender_name"]), ("你好 `x`", "group", "示例群", False, "甲"))
        self.assertEqual(m["at"], "2025-11-24T16:00:00Z")
        self.assertTrue(m["muted"], "isRemind off is 免打扰")
        self.assertTrue(m["folded"])
        f.normalize({"msg_id": "10", "chat_id": "c_self", "from_id": "u_me", "msg_type": 4, "chat_type": 1,
                     "content_data": content})
        m = f.normalize({"msg_id": "2", "chat_id": "c_self", "from_id": "u_me", "msg_type": 4, "chat_type": 1,
                         "content_data": content, "parent_id": "10"})
        self.assertEqual((m["chat_kind"], m["owner"], m["quote"]), ("self", True, "你好 `x`"))
        self.assertFalse(m["muted"])
        self.assertFalse(m["folded"])
        self.assertIsNone(f.normalize({"msg_id": "3", "chat_id": "c", "from_id": "u", "msg_type": 6}))
        card = {"cardHeader": {"title": "分析中"}, "jsonCard": '{"body":{}}'}
        m = f.normalize({"msg_id": "4", "chat_id": "c_g", "from_id": "u_a", "msg_type": 14, "chat_type": 2, "content_data": card})
        self.assertEqual(m["text"], "[卡片] 分析中", "a card shows its title, not its JSON")
        self.assertNotIn("chat_tags", m, "a plain group has no tags")
        self.assertNotIn("chat_link", m, "a plain group has no chat_link")
        f.chat_info = lambda chat: {"name": "[纸飞机][测试版] 预览画布调整尺寸后，缩略图仍显示调整前的比例 - [缺...",
                                    "description": "https://meego.example/paper-plane/issue/detail/1001?panel=summary"}
        m = f.normalize({"msg_id": "5", "chat_id": "c_m", "from_id": "u_a", "msg_type": 14, "chat_type": 2, "content_data": card})
        self.assertEqual(m["chat_tags"], ["meego-issue"], "a Meego group whose cut name lost its tag")
        self.assertNotIn("chat_link", m, "arbitrary domain must not be passed as chat_link")
        f.chat_info = lambda chat: {"name": "[纸飞机][测试版] 预览画布调整尺寸后，缩略图仍显示调整前的比例 - [缺...",
                                    "description": "https://meego.feishu.cn/paper-plane/issue/detail/1001?panel=summary"}
        m = f.normalize({"msg_id": "5b", "chat_id": "c_m2", "from_id": "u_a", "msg_type": 14, "chat_type": 2, "content_data": card})
        self.assertEqual(m["chat_tags"], ["meego-issue"])
        self.assertEqual(m["chat_link"], "https://meego.feishu.cn/paper-plane/issue/detail/1001?panel=summary")
        f.chat_info = lambda chat: {"name": "话题测试群", "chatMode": 3, "type": 2, "isRemind": True}
        m = f.normalize({"msg_id": "6", "chat_id": "c_topic", "from_id": "u_a", "msg_type": 4, "chat_type": 2,
                         "content_data": content, "root_id": "0"})
        self.assertTrue(m["topic_group"], "chatMode 3 group emits topic_group=True")
        self.assertFalse(m["muted"])
        f.chat_info = lambda chat: {"name": "普通测试群", "chatMode": 1, "type": 2, "isRemind": True}
        m = f.normalize({"msg_id": "7", "chat_id": "c_plain", "from_id": "u_a", "msg_type": 4, "chat_type": 2,
                         "content_data": content, "root_id": "0"})
        self.assertFalse(m["topic_group"], "ordinary group emits topic_group=False")


class ChatTags(unittest.TestCase):
    def test_meego(self):
        story = "https://meego.example/paper-plane/story/detail/1002?panel=summary"
        for info, want in [
            ({"name": "纸飞机画布增加网格线 - [需求同步群]", "description": story}, ["meego-story"]),
            ({"name": "纸飞机画布增加网格线", "description": story}, ["meego-story"]),
            ({"name": "闪退 - [缺陷同步群]"}, ["meego-issue"]),
            ({"name": "[纸飞机][测试版][1003] 缩略图...", "description": " https://project.feishu.cn/space/issue/detail/42 "}, ["meego-issue"]),
            # A link someone wrote into a description among other words is not Meego's.
            ({"name": "纸飞机画布体验反馈", "description": "需求见 " + story}, []),
            ({"name": "纸飞机演示反馈群", "description": "https://meego.example/paper-plane/issue/homepage"}, []),
            ({"name": "示例读书群", "description": ""}, []),
        ]:
            self.assertEqual(lark.chat_tags(info), want, info["name"])

    def test_chat_link(self):
        story = "https://meego.feishu.cn/paper-plane/story/detail/1002?panel=summary&from=chat"
        issue = "https://project.feishu.cn/space/issue/detail/42"
        lark_office = "https://meego.larkoffice.com/paper-plane/bug/detail/99?returnTo=%2Fpaper-plane"
        lark_suite = "https://project.larksuite.com/team_a/feature/detail/7"
        internal_meego = "https://meego.bytedance.net/demo-space/issue/detail/12345?tab=summary"
        upper_host = "https://MEEGO.FEISHU.CN/paper-plane/issue/detail/88?tab=overview"
        default_port = "https://meego.feishu.cn:443/paper-plane/issue/detail/89"
        for desc, want in [
            # Approved hosts, kinds, queries, and boundary punctuation
            (story, story),
            (" " + issue + " ", issue),
            ("工单链接：" + story + "）", story),
            ("需求见 (" + issue + ")，请及时跟进。", issue),
            ("详情见 " + issue + ".", issue),
            ("先看文档 https://team.feishu.cn/docx/abc 再看工单 " + lark_office, lark_office),
            (lark_suite, lark_suite),
            (internal_meego, internal_meego),
            (upper_host, upper_host),
            (default_port, default_port),
            # Arbitrary / spoofed domains MUST be rejected
            ("https://meego.example.org/demo/issue/detail/42?tab=summary", ""),
            ("https://meego.example/paper-plane/issue/detail/1001?panel=summary", ""),
            ("https://project.evil.com/space/story/detail/1", ""),
            ("https://meego.feishu.cn.evil.com/space/issue/detail/42", ""),
            ("https://sub.meego.feishu.cn/space/issue/detail/42", ""),
            ("https://example.com/space/issue/detail/42", ""),
            ("https://meego.feishu.cn@evil.com/space/issue/detail/42", ""),
            # Malformed paths, ports, schemes, control/injection chars
            ("https://meego.feishu.cn:8443/space/issue/detail/42", ""),
            ("https://meego.feishu.cn/paper-plane/issue/homepage", ""),
            ("https://meego.feishu.cn/space/issue/detail/42/extra", ""),
            ("https://meego.feishu.cn/space/issue/detail/42abc", ""),
            ("https://meego.feishu.cn/space/issue/detail/42;evil", ""),
            ("https://meego.feishu.cn//space/issue/detail/42", ""),
            ("https://meego.feishu.cn/space%2fother/issue/detail/42", ""),
            ("https://meego.feishu.cn/../issue/detail/42", ""),
            ("https://meego.feishu.cn/space/view/detail/42", ""),
            ("ftp://meego.feishu.cn/space/issue/detail/42", ""),
            ("https://meego.feishu.cn/space/issue/detail/42?x=" + "a" * 520, ""),
            ("", ""),
        ]:
            self.assertEqual(lark.chat_link({"description": desc}), want, desc)
        # Direct sanitize_chat_link rejects control characters and embedded angle/quote chars.
        for bad in [
            "https://meego.feishu.cn/space/issue/detail/42\nignore",
            "https://meego.feishu.cn/space/issue/detail/42?a=<script>",
            "https://meego.feishu.cn/space/issue/detail/42?a=\"quote\"",
            "https://meego.feishu.cn/space/issue/detail/42?a=1 2",
        ]:
            self.assertEqual(lark.sanitize_chat_link(bad), "", bad)


def at_rich(uid, name, text):
    """A received rich text: an @ (a real AT element) and then text."""
    rt = U.L.entities.RichText()
    para = rt.elements.dictionary["1"]
    para.tag, para.property = richtext.TAG_P, E.ParagraphProperty().SerializeToString()
    at = rt.elements.dictionary["2"]
    at.tag, at.property = richtext.TAG_AT, E.AtProperty(userId=uid, content="@" + name).SerializeToString()
    tx = rt.elements.dictionary["3"]
    tx.tag, tx.property = richtext.TAG_TEXT, E.TextProperty(content=text).SerializeToString()
    para.childIds.extend(["2", "3"])
    rt.elementIds.append("1")
    return protobuf_to_dict(rt)


def at_between(prefix, uid, name, suffix):
    """A real AT element between two plain-text elements."""
    rt = U.L.entities.RichText()
    para = rt.elements.dictionary["1"]
    para.tag, para.property = richtext.TAG_P, E.ParagraphProperty().SerializeToString()
    before = rt.elements.dictionary["2"]
    before.tag, before.property = richtext.TAG_TEXT, E.TextProperty(content=prefix).SerializeToString()
    at = rt.elements.dictionary["3"]
    at.tag, at.property = richtext.TAG_AT, E.AtProperty(userId=uid, content="@" + name).SerializeToString()
    after = rt.elements.dictionary["4"]
    after.tag, after.property = richtext.TAG_TEXT, E.TextProperty(content=suffix).SerializeToString()
    para.childIds.extend(["2", "3", "4"])
    rt.elementIds.append("1")
    return protobuf_to_dict(rt)


class Methods(unittest.TestCase):
    def test_used_methods_exist(self):
        """Every method the adapter calls on itself is there: tests that stub some must not hide a lost one."""
        import ast
        import inspect

        classes = [ast.parse(inspect.getsource(cls)).body[0] for cls in lark.Feishu.__mro__ if cls is not object]
        defined = {node.name for cls in classes for node in cls.body if isinstance(node, ast.FunctionDef)}
        called = {node.func.attr for cls in classes for node in ast.walk(cls)
                  if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute)
                  and isinstance(node.func.value, ast.Name) and node.func.value.id == "self"}
        self.assertEqual(called - defined - {"names", "client"}, set())

    def test_real_names_unstubbed(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        f.me = "u_me"

        class Client:
            def get_user_name(self, uid, chat):
                return {"u_me": "示例甲"}.get(uid)

            def api(self, name, data):
                return {"chatters": {"u_me": {"name": "示例甲"}}}

        f.client = Client()
        self.assertEqual(f.user_name("u_me", "c"), "示例甲")
        self.assertEqual(f.dm_name("c", f.peer("c")), "示例甲（我）")


class SendStatus(unittest.TestCase):
    def _ext(self, folder, backend=None):
        from main import Extension

        ext = Extension()
        ext.data = folder
        ext.account = "example"
        ext.lark = lark
        ext.backend = backend
        ext.sent = ext._read_sent()
        return ext

    def test_send_status_is_read_only_and_reports_persisted_receipts(self):
        import threading

        with tempfile.TemporaryDirectory() as folder:
            f = lark.Feishu(U, "feishu", lambda d: None)
            f.client = FakeClient(answer("7099"))
            ext = self._ext(folder, f)

            # 1. Unknown ref returns not_found without mutating sent.json or posting.
            res = ext.handle("channel.send_status", {"ref": "ref_never_sent"})
            self.assertEqual(res, {"state": "not_found"})
            self.assertEqual(len(f.client.sent), 0)
            self.assertNotIn("ref_never_sent", ext.sent)
            self.assertFalse(os.path.exists(os.path.join(folder, "sent.json")))

            # 2. Sent ref returns message_id both before and after reload from sent.json.
            sent = ext.handle("channel.send", {"ref": "ref_sent_1", "chat": "42", "text": "处理中…"})
            self.assertEqual(sent, {"message_id": "7099"})
            self.assertEqual(len(f.client.sent), 1)

            reloaded = self._ext(folder, f)
            status = reloaded.handle("channel.send_status", {"ref": "ref_sent_1"})
            self.assertEqual(status, {"state": "sent", "message_id": "7099"})
            self.assertEqual(len(f.client.sent), 1)

            # 3. Claimed-without-id ref (prior crash/uncertain) reports uncertain without re-posting.
            import time as _time
            reloaded._mark("ref_uncertain", {"at": _time.time()})
            uncertain = reloaded.handle("channel.send_status", {"ref": "ref_uncertain"})
            self.assertEqual(uncertain["state"], "uncertain")
            self.assertEqual(len(f.client.sent), 1)

            # 4. Actively in-flight send reports pending until post completes.
            entered, release = threading.Event(), threading.Event()
            orig_post = f.post

            def blocking_post(*args, **kwargs):
                entered.set()
                self.assertTrue(release.wait(2))
                return orig_post(*args, **kwargs)

            f.post = blocking_post
            out = {}

            def run_send():
                out["res"] = reloaded.handle("channel.send", {"ref": "ref_inflight", "chat": "42", "text": "in flight"})

            t = threading.Thread(target=run_send)
            t.start()
            try:
                self.assertTrue(entered.wait(2))
                self.assertEqual(reloaded.handle("channel.send_status", {"ref": "ref_inflight"}), {"state": "pending"})
            finally:
                release.set()
            t.join(timeout=2)
            self.assertEqual(out.get("res"), {"message_id": "7099"})
            self.assertEqual(reloaded.handle("channel.send_status", {"ref": "ref_inflight"}),
                             {"state": "sent", "message_id": "7099"})
