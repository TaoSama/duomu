"""Rich inbox behavior with anonymized card/calendar JSON and real message protobufs."""
import json
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

from test_adapter import E, U, lark, protobuf_to_dict, richtext
import inbox_example
import message_view
from peer import Error
from requests import HTTPError, Response


class MessageViewTest(unittest.TestCase):
    def test_text_message_keeps_structured_mentions(self):
        raw = U.L.entities.TextContent(text="@小林 请看一下")
        rich = raw.richText
        rich.elementIds.extend(["at", "body"])
        rich.elements.dictionary["at"].tag = E.AT
        rich.elements.dictionary["at"].property = E.AtProperty(userId="5", content="@小林").SerializeToString()
        rich.elements.dictionary["body"].tag = E.TEXT
        rich.elements.dictionary["body"].property = E.TextProperty(content=" 请看一下").SerializeToString()
        msg = message_view.decode(U, {"type": message_view.TEXT, "content": raw.SerializeToString()})
        view, preview = message_view.describe(U, msg)
        self.assertEqual(view["nodes"][0]["children"], [
            {"kind": "mention", "text": "@小林"}, {"kind": "text", "text": " 请看一下"},
        ])
        self.assertEqual(preview, "@小林 请看一下")
        self.assertEqual(message_view.describe(U, {"msg_type": message_view.TEXT,
                                                   "content_data": {"text": "typed @小林"}}), (None, ""))

    def test_forwarded_rich_post_follows_nested_child_order(self):
        post = U.L.entities.PostContent(title="返程发车")
        rich = post.richText
        els = rich.elements.dictionary
        rich.elementIds.append("docs")
        els["docs"].tag = E.DOCS
        els["docs"].childIds.extend(["p-z", "ul", "p-a"])
        els["p-a"].tag = E.P
        els["p-a"].childIds.append("t-a")
        els["t-a"].tag = E.TEXT
        els["t-a"].property = E.TextProperty(content="最后一段").SerializeToString()
        els["ul"].tag = E.UL
        els["ul"].childIds.extend(["li-z", "li-a"])
        for key, content in [("a", "费用单程60"), ("z", "返程万龙")]:
            line, text = els["li-" + key], els["li-text-" + key]
            line.tag, text.tag = E.LI, E.TEXT
            line.childIds.append("li-text-" + key)
            text.property = E.TextProperty(content=content).SerializeToString()
        els["p-z"].tag = E.P
        els["p-z"].childIds.extend(["t-z", "anchor", "emoji", "image"])
        els["t-z"].tag = E.TEXT
        els["t-z"].property = E.TextProperty(content="先看 ").SerializeToString()
        els["anchor"].tag = E.A
        els["anchor"].property = E.AnchorProperty(href="https://example.com/route", textContent="路线").SerializeToString()
        els["emoji"].tag = E.EMOTION
        els["emoji"].property = E.EmotionProperty(key="LOL").SerializeToString()
        els["image"].tag = E.IMG
        els["image"].property = E.ImageProperty(originKey="img_v3_embedded").SerializeToString()

        forward = U.L.entities.MergeForwardContent()
        forward.messages.add(id="90", type=message_view.POST, content=post.SerializeToString())
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        f = lark.Feishu(U, "feishu", lambda _: None)
        with patch.object(f, "emojis", return_value={"LOL": ("笑哭", "")}):
            view, _ = f.describe_message(msg)
        self.assertEqual(view["forward"]["entries"][0]["text"],
                         "返程发车\n先看 [路线](https://example.com/route)[笑哭][图片]\n- 返程万龙\n- 费用单程60\n最后一段")
        rich_view = view["forward"]["entries"][0]["view"]
        self.assertEqual(rich_view["title"], "返程发车")
        self.assertIn("https://example.com/route", str(rich_view["nodes"]))
        self.assertIn("img_v3_embedded", str(rich_view["nodes"]))

    def test_forwarded_topic_reads_the_embedded_root_and_author(self):
        forward = U.L.entities.MergeForwardContent(groupChatName="滑雪群", originChatId=321)
        forward.thread.id = "91"
        forward.thread.rootMessageId = "90"
        forward.thread.topic = "周日拼车"
        forward.messages.add(id="92", fromId="4", type=message_view.TEXT,
                             content=U.L.entities.TextContent(text="还有位置吗？").SerializeToString())
        post = U.L.entities.PostContent(title="返程发车", text="周日下午三点。\n带板也可以。")
        forward.messages.add(id="90", fromId="3", type=message_view.POST, content=post.SerializeToString())
        image = U.L.entities.ImageContent()
        image.imageV2.imageKey = "img_v3_forward"
        forward.messages.add(id="93", fromId="3", type=message_view.IMAGE, content=image.SerializeToString())
        chatter = forward.chatters["3"]
        chatter.name = "原作者"
        chatter.avatarEntity.urls.append("https://example.com/avatar")
        forward.chatters["4"].name = "回复人"
        raw = {"id": "99", "chatId": "123", "type": 11, "content": forward.SerializeToString()}
        f = lark.Feishu(U, "feishu", lambda _: None)

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                return {"chatters": {"4": {"avatar": {"origin": {"urls": ["https://example.com/reply"]}}}}}

        f.client = Client()
        msg, = f.history.render_rows("123", [raw])
        self.assertEqual(f.client.calls, [("chats.PullChatChattersByIDsRequest", {"chatId": "321", "chatterIds": [4], "needChatters": True})])
        self.assertTrue(msg["text"].startswith("[合并转发] 滑雪群 共3条:\n  4: 还有位置吗？\n  3: [富文本] 返程发车"))
        self.assertEqual(msg["view"], {
            "kind": "forward", "title": "周日拼车", "subtitle": "滑雪群",
            "forward": {"type": "topic", "count": 3, "entries": [
                {"sender_name": "原作者", "sender_avatar": "https://example.com/avatar", "text": "返程发车\n周日下午三点。\n带板也可以。",
                 "view": {"kind": "post", "title": "返程发车", "nodes": [{"kind": "text", "text": "周日下午三点。\n带板也可以。"}]}},
                {"sender_name": "回复人", "sender_avatar": "https://example.com/reply", "text": "还有位置吗？"},
                {"sender_name": "原作者", "sender_avatar": "https://example.com/avatar", "text": "[图片]",
                 "view": {"kind": "media", "nodes": [{"kind": "image", "key": "img_v3_forward"}]}},
            ]},
        })

    def test_forwarded_message_list_is_distinct_from_a_forwarded_topic(self):
        forward = U.L.entities.MergeForwardContent(p2pCreatorName="甲", p2pPartnerName="乙",
                                                    p2pCreatorUserId=3, p2pPartnerUserId=4)
        root = forward.messages.add(id="90", fromId="3", type=message_view.POST,
                                    content=U.L.entities.PostContent(text="无标题正文").SerializeToString())
        root.threadMessageType = U.L.entities.Message.THREAD_ROOT_MESSAGE
        forward.messages.add(id="92", fromId="4", type=message_view.POST,
                             content=U.L.entities.PostContent().SerializeToString())
        f = lark.Feishu(U, "feishu", lambda _: None)
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        view, _ = f.describe_message(msg)
        self.assertEqual((view["subtitle"], view["title"], view["forward"]["type"]), ("甲与乙的会话", "", "messages"))
        self.assertEqual([(e["sender_name"], e["text"]) for e in view["forward"]["entries"]],
                         [("甲", "无标题正文"), ("乙", "[富文本]")])
        forward.i18nThreadTitle["zh_CN"] = "原话题标题"
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        view, _ = f.describe_message(msg)
        self.assertEqual((view["title"], view["forward"]["type"]), ("原话题标题", "topic"))

    def test_forwarded_topic_uses_the_account_locale_and_requires_a_root_id_for_owner(self):
        forward = U.L.entities.MergeForwardContent()
        forward.thread.ownerId = "3"
        forward.i18nThreadTitle["zh-CN"] = "周日拼车"
        forward.i18nThreadTitle["en-US"] = "Sunday ride"
        forward.chatters["3"].name = "话题创建人"
        forward.messages.add(id="", type=message_view.TEXT,
                             content=U.L.entities.TextContent(text="正文").SerializeToString())
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = SimpleNamespace(auth=SimpleNamespace(region=SimpleNamespace(locale="en_US")))
        view, _ = f.describe_message(msg)
        self.assertEqual(view["title"], "Sunday ride")
        self.assertEqual(view["forward"]["entries"], [{"sender_name": "", "sender_avatar": "", "text": "正文"}])

    def test_forwarded_author_fallback_batches_and_caches_names_and_avatars(self):
        forward = U.L.entities.MergeForwardContent(groupChatName="滑雪群", originChatId=321)
        for mid, uid in [("90", "3"), ("91", "4"), ("92", "3")]:
            forward.messages.add(id=mid, fromId=uid, type=message_view.TEXT,
                                 content=U.L.entities.TextContent(text="正文").SerializeToString())
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        f = lark.Feishu(U, "feishu", lambda _: None)

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                return {"chatters": {
                    uid: {"name": name, "avatar": {"origin": {"urls": ["https://example.com/" + uid]}}}
                    for uid, name in [("3", "甲"), ("4", "乙")]
                }}

        f.client = Client()
        for _ in range(2):
            view, _ = f.describe_message(msg)
            self.assertEqual([e["sender_name"] for e in view["forward"]["entries"]], ["甲", "乙", "甲"])
            self.assertEqual([e["sender_avatar"] for e in view["forward"]["entries"]],
                             ["https://example.com/3", "https://example.com/4", "https://example.com/3"])
        self.assertEqual(f.client.calls, [("chats.PullChatChattersByIDsRequest", {"chatId": "321", "chatterIds": [3, 4], "needChatters": True})])

    def test_history_batches_forward_authors_by_origin_and_profile_limit(self):
        def raw(index, chat, authors):
            forward = U.L.entities.MergeForwardContent(originChatId=chat)
            for uid in authors:
                forward.messages.add(id=str(uid + 10000), fromId=str(uid), type=message_view.TEXT,
                                     content=U.L.entities.TextContent(text="正文").SerializeToString())
            forward.chatters["3"].name = "快照作者"
            return {"id": str(index + 1000), "chatId": "123", "type": 11,
                    "content": forward.SerializeToString()}

        def profiles(method, params):
            self.assertEqual(method, "chats.PullChatChattersByIDsRequest")
            return {"chatters": {
                str(uid): {"name": "作者" + str(uid),
                           "avatar": {"origin": {"urls": ["https://example.com/" + str(uid)]}}}
                for uid in params["chatterIds"]
            }}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = SimpleNamespace(api=Mock(side_effect=profiles))
        raws = [raw(i, 321, [3, i + 4]) for i in range(12)]
        for _ in range(2):
            rows = f.history.render_rows("123", raws)
            self.assertEqual(len(rows), 12)
            for i, row in enumerate(rows):
                self.assertEqual(row["view"]["forward"]["entries"], [
                    {"sender_name": "快照作者", "sender_avatar": "https://example.com/3", "text": "正文"},
                    {"sender_name": "作者" + str(i + 4), "sender_avatar": "https://example.com/" + str(i + 4),
                     "text": "正文"},
                ])
        f.client.api.assert_called_once_with("chats.PullChatChattersByIDsRequest", {
            "chatId": "321", "chatterIds": list(range(3, 16)), "needChatters": True,
        })

        f.client.api.reset_mock()
        f.history.render_rows("123", [
            raw(i, 321, range(100 + i * 20, 120 + i * 20)) for i in range(3)
        ] + [raw(3, 456, [200, 201])])
        self.assertEqual([(call.args[1]["chatId"], call.args[1]["chatterIds"])
                          for call in f.client.api.call_args_list], [
            ("321", list(range(100, 150))), ("321", list(range(150, 160))), ("456", [200, 201]),
        ])

    def test_forwarded_author_lookup_caches_only_successful_misses_in_their_origin_chat(self):
        forward = U.L.entities.MergeForwardContent(originChatId=321)
        forward.messages.add(id="90", fromId="3", type=message_view.TEXT,
                             content=U.L.entities.TextContent(text="正文").SerializeToString())
        f = lark.Feishu(U, "feishu", lambda _: None)

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append(params["chatId"])
                if len(self.calls) == 1:
                    raise OSError("temporary failure")
                if params["chatId"] == "321":
                    return {}
                return {"chatters": {"3": {"name": "原作者"}}}

        f.client = Client()
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        for _ in range(3):
            view, _ = f.describe_message(msg)
            self.assertEqual(view["forward"]["entries"][0]["sender_name"], "")
        self.assertIsNone(f.names.peek("user:3"))
        forward.originChatId = 456
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        view, _ = f.describe_message(msg)
        self.assertEqual(view["forward"]["entries"][0]["sender_name"], "原作者")
        self.assertEqual(f.client.calls, ["321", "321", "456"])

    def test_forwarded_anonymous_author_keeps_the_snapshot_identity(self):
        forward = U.L.entities.MergeForwardContent()
        row = forward.messages.add(id="90", fromId="3", type=message_view.TEXT,
                                   content=U.L.entities.TextContent(text="匿名发言").SerializeToString())
        row.anonymousInfo.isAnonymous = True
        row.anonymousInfo.anonymousChatterId = "4"
        forward.chatters["4"].name = "匿名小雪人"
        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        f = lark.Feishu(U, "feishu", lambda _: None)
        f.names.get("user:3", lambda: "真实身份")
        view, _ = f.describe_message(msg)
        self.assertEqual(view["forward"]["entries"], [{"sender_name": "匿名小雪人", "sender_avatar": "", "text": "匿名发言"}])

    def test_card_body_and_preview(self):
        card = U.L.entities.CardContent(jsonCard=json.dumps(inbox_example.card()))
        wire = {"id": "1003", "type": 14, "content": card.SerializeToString(), "createTime": 1795764600}
        msg = message_view.decode(U, wire, "123")
        view, preview = message_view.describe(U, msg)
        self.assertEqual(preview, "[卡片] 数据库告警已恢复")
        self.assertEqual(view["subtitle"], "生产环境 · API 服务")
        md, columns, fields, rule, actions = view["nodes"]
        self.assertEqual((md["kind"], columns["kind"], fields["kind"], rule["kind"]), ("markdown", "columns", "fields", "rule"))
        self.assertEqual(fields["children"][0]["tone"], "short")
        self.assertEqual(actions["children"][0]["url"], "https://example.com/monitor")
        self.assertNotIn("url", actions["children"][1])

    def test_approval_card_uses_body_if_title_is_missing(self):
        card = {"elements": [
            {"tag": "div", "text": {"tag": "lark_md", "content": "**请假审批**\n申请人：示例员工"}},
            {"tag": "img", "img_key": "img_v3_example", "alt": {"content": "附件截图"}},
        ]}
        view, preview = message_view.describe(U, {"msg_type": 14, "content_data": {"openCardContent": json.dumps(card).encode()}})
        self.assertIn("请假审批", preview)
        self.assertNotIn("**", preview)
        self.assertEqual(view["nodes"][1], {"kind": "image", "key": "img_v3_example", "text": "附件截图"})

    def test_card_v2_history_requests_supported_command_version(self):
        with patch("requests.post") as post, patch("feishu_reads.post", post):
            for cmd in (8, 43, 8108, 8109, 8111, 5):
                with self.subTest(cmd=cmd):
                    headers = {"x-command": str(cmd), "x-command-version": "5.7.0", "x-web-version": "3.9.32"}
                    U.client.requests.post("https://example.com/im/gateway/", headers=headers, timeout=15)
                    self.assertEqual(post.call_args.kwargs["headers"], {
                        **headers, "x-command-version": "5.7.0" if cmd == 5 else "7.20.0",
                    })

    def test_packed_card_v2_uses_new_body(self):
        def packed(tag, **props):
            return {"tag": tag, "property": props}

        card = {
            "schema": "2.0",
            "header": packed("card_header", title=packed("plain_text", content="巡检")),
            "body": {"elements": [
                packed("img", imageID="24"),
                packed("markdown", elements=[
                    packed("plain_text", content="Upgrade to the latest app version to view the content"),
                ]),
            ]},
            "newBody": packed("body", elements=[
                packed("column_set", columns=[packed("column", elements=[
                    packed("markdown", elements=[
                        packed("plain_text", content="检查结果", textStyle={"attributes": ["bold"]}),
                        packed("br"),
                        packed("plain_text", content="任务已完成"),
                    ]),
                ])]),
            ]),
        }
        wire = U.L.entities.CardContent(jsonCard=json.dumps(card)).SerializeToString()
        view, preview = message_view.describe(U, message_view.decode(U, {"type": 14, "content": wire}))
        self.assertEqual(preview, "[卡片] 巡检")
        self.assertEqual(view["nodes"], [message_view.node("columns", children=[
            message_view.node("group", children=[
                message_view.node("paragraph", children=[message_view.node("text", "检查结果", tone="bold")]),
                message_view.node("paragraph", children=[message_view.node("text", "任务已完成")]),
            ]),
        ])])

    def test_rainbow_footer_shows_as_plain_text(self):
        footer = "🤖 AI 代答，仅供参考 · Codex · 1分"
        rt = richtext.build(U.L, "正文", footer, rainbow_footer=True)
        rt.innerText = ""  # Feishu does not store it.
        self.assertEqual(richtext.to_text(U.L, protobuf_to_dict(rt)), "正文\n> " + footer)
        view, preview = message_view.describe(U, {"msg_type": 2, "content_data": {"richText": protobuf_to_dict(rt)}})
        self.assertEqual(view["nodes"][-1], message_view.node("quote", children=[
            message_view.node("paragraph", children=[message_view.node("text", footer)])]))
        self.assertEqual(preview, "正文")

    def test_rainbow_footer_native_line_shares_view_budget_across_color_changes(self):
        footer = "代答" * (message_view.VIEW_NODES // 2)
        rt = richtext.build(U.L, "正文", footer + " **AI** `x`", rainbow_footer=True)
        view, _ = message_view.describe(U, {"msg_type": 2, "content_data": {"richText": protobuf_to_dict(rt)}})
        quote = view["nodes"][-1]
        self.assertEqual(quote["kind"], "quote")
        self.assertEqual(quote["children"][0]["children"][:2], [
            {"kind": "text", "text": footer + " "},
            {"kind": "text", "text": "AI", "tone": "bold"},
        ])

    def test_rich_text_marks_links_and_media(self):
        rt = richtext.build(U.L, "**处理结果**\n[记录](https://example.com/ticket)")
        rt.elementIds.append("pic")
        rt.elements.dictionary["pic"].tag = E.IMG
        rt.elements.dictionary["pic"].property = E.ImageProperty(token="img_v3_test").SerializeToString()
        view, preview = message_view.describe(U, {"msg_type": 2, "content_data": {"richText": protobuf_to_dict(rt)}})
        self.assertIn("处理结果", preview)
        self.assertIn("记录", preview)
        self.assertEqual(view["nodes"][0]["children"][0]["tone"], "bold")
        self.assertEqual(view["nodes"][1]["children"][0]["url"], "https://example.com/ticket")
        self.assertEqual(view["nodes"][2]["key"], "img_v3_test")

    def test_legacy_calendar_json_and_system_notice(self):
        messages = list(inbox_example.messages(U))
        cal = messages[-1]
        self.assertEqual(cal["preview"], "[日历] 发布复盘 · 11-27 15:00")
        self.assertEqual(cal["view"]["nodes"][0]["text"], "线上会议")
        self.assertEqual(messages[0]["view"]["kind"], "system")
        self.assertEqual(messages[0]["preview"], "值班同学加入了会话")
        self.assertEqual(messages[2]["preview"], "[文件] 复盘摘要.txt")

    def test_general_calendar_protobuf_and_read_only_history(self):
        event = U.L.entities.GeneralCalendarContent()
        event.eventCard.summary = "团队周会"
        event.eventCard.startTime = 1795764600
        event.eventCard.startTimezone = "Asia/Shanghai"
        body = event.SerializeToString()

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 23}}}
                return {"messages": {"23": {"id": "85", "chatId": "123", "type": 18, "content": body, "createTime": 1795764600}}}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = Client()
        rows = f.history.recent("123")
        self.assertEqual(f.client.calls[1][1]["positions"], list(range(12, 24)))
        self.assertEqual(rows[0]["view"]["title"], "团队周会")
        self.assertEqual(f.history.recent("123"), rows)
        self.assertEqual(len(f.client.calls), 2)
        f.history.invalidate("123")
        f.history.recent("123")
        self.assertEqual(len(f.client.calls), 4)


    def test_recalled_messages_in_history(self):
        message = U.L.entities.Message
        body = U.L.entities.TextContent(text="编辑后的消息").SerializeToString()

        class Client:
            def api(self, method, params):
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 3}}}
                return {"messages": {
                    "0": {"id": "1", "type": 4, "status": message.MODIFIED, "fromId": "12", "content": body, "createTime": 1795700000},
                    "1": {"id": "2", "type": 4, "status": message.DELETED, "fromId": "12", "createTime": 1795700001},
                    "2": {"id": "3", "type": 2, "status": message.DELETED, "createTime": 1795700002},
                    "3": {"id": "4", "type": 14, "status": message.DELETED, "createTime": 1795700003},
                }}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = Client()
        f.me = "12"
        f.user_pictures = lambda *args: {}
        f.user_name = lambda *args: ""
        edited, *recalled = f.history.recent("123")
        self.assertEqual(edited["text"], "编辑后的消息")
        self.assertIsNone(edited["view"])
        self.assertTrue(edited["can_recall"])
        for row in recalled:
            with self.subTest(id=row["id"]):
                self.assertNotIn("can_recall", row)
                self.assertEqual(row["text"], "撤回了一条消息")
                self.assertEqual(row["preview"], row["text"])
                self.assertEqual(row["view"], {"kind": "recalled", "nodes": [{"kind": "text", "text": row["text"]}]})

    def test_own_group_announcement_is_visible_but_not_recallable(self):
        f = lark.Feishu(U, "feishu", lambda _: None)
        f.me = "12"
        f.user_pictures = lambda *args: {}
        f.user_name = lambda *args: ""
        message = U.L.entities.Message

        def post(mid, announcement):
            body = U.L.entities.PostContent(title="测试公告" if announcement else "普通文字",
                                           isGroupAnnouncement=announcement)
            return {"id": mid, "type": message.POST, "fromId": f.me, "content": body.SerializeToString()}

        normal, announcement = f.history.render_rows("123", [post("1", False), post("2", True)])
        self.assertTrue(normal["can_recall"])
        self.assertTrue(announcement["owner"])
        self.assertEqual(announcement["view"]["title"], "测试公告")
        self.assertNotIn("can_recall", announcement)

    def test_first_message_is_at_position_0(self):
        """A chat whose only message is a bot's card has it at position 0: the window reads it."""
        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastMessagePosition": 0, "lastVisibleMessagePosition": 0}}}
                return {"messages": {str(p): {"id": "m%d" % p, "chatId": "123", "type": 4,
                                              "content": U.L.entities.TextContent(richText=richtext.build(U.L, "通知")).SerializeToString(),
                                              "createTime": 1795700000} for p in params["positions"]}}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = Client()
        self.assertEqual([r["id"] for r in f.history.recent("123")], ["m0"])
        self.assertEqual(f.client.calls[1][1]["positions"], [0])

    def test_topic_reply_joins_the_window(self):
        """A reply inside a topic isn't at a position of the chat: the latest one pushed still shows, in time order."""
        class Client:
            def api(self, method, params):
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 1}}}
                return {"messages": {str(p): {"id": str(80 + p), "chatId": "123", "type": 4, "fromId": "u_a",
                                              "content": U.L.entities.TextContent(richText=richtext.build(U.L, "主消息")).SerializeToString(),
                                              "createTime": 1795700000 + p} for p in params["positions"]}}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client, f.me = Client(), "u_me"
        f.user_name = lambda uid, chat: "甲"
        f.chat_info = lambda chat: {"name": "群"}
        f.folded = lambda chat: None
        f.group_picture = lambda info: ""
        reply = {"msg_id": "91", "chat_id": "123", "from_id": "u_b", "msg_type": 4, "chat_type": 2, "position": -3,
                 "root_id": "81", "thread_id": "81", "create_time": 1795710000, "content_data": {"richText": protobuf_to_dict(richtext.build(U.L, "话题里的回复"))}}
        f.normalize(reply)
        rows = f.history.recent("123")
        self.assertEqual([r["id"] for r in rows], ["80", "81", "91"], "the topic reply is the latest")
        self.assertEqual(rows[-1]["text"], "话题里的回复")
        f.normalize(dict(reply, msg_id="83", position=3, create_time=1795720000))
        self.assertEqual([r["id"] for r in f.history.recent("123")], ["80", "81", "91"], "a message of the chat's own stream comes from its positions")

    def test_topic_group_reads_threads_and_replies(self):
        """A topic group (chatMode 3) has no chat message positions: its window pulls recent topics and replies."""
        def text_wire(mid, text, at, root=""):
            w = {"id": mid, "chatId": "750", "type": 4, "fromId": "u1",
                 "content": U.L.entities.TextContent(richText=richtext.build(U.L, text)).SerializeToString(),
                 "createTime": at}
            if root:
                w["rootId"] = root
            return w

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"750": {"chatMode": 3, "lastVisibleThreadPosition": 757, "lastThreadPosition": 757,
                                              "readThreadPosition": 756, "readThreadPositionBadgeCount": 32,
                                              "lastThreadPositionBadgeCount": 33}}}
                if method == "thread.PullThreadsByPositionsRequest":
                    root = {**text_wire("101", "话题根消息", 1795795757), "threadPosition": 0}
                    r1 = text_wire("102", "第一条回复", 1795797024, root="101")
                    r2 = text_wire("103", "最后一条回复", 1795797174, root="101")
                    return {
                        "threads": {"501": {"id": "501", "position": 757, "rootMessageId": "101",
                                            "badgeCount": 33, "isBadged": True, "readPosition": 0,
                                            "lastVisibleMessagePosition": 2, "readPositionBadgeCount": 1,
                                            "lastMessagePositionBadgeCount": 2}},
                        "rootMessages": {"101": root},
                        "lastReplyMessages": {"101": r2},
                        "threadMessages": {"101": {"rootMessage": root, "lastMessages": [r1]}},
                    }
                if method == "chats.PullChatChattersByIDsRequest":
                    return {"chatters": {}}
                raise AssertionError("unexpected call: %s" % method)

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client, f.me = Client(), "u_me"
        f.user_name = lambda uid, chat: "甲"
        rows = f.history.recent("750")
        self.assertEqual([r["id"] for r in rows], ["101", "102", "103"])
        self.assertEqual([r["text"] for r in rows], ["话题根消息", "第一条回复", "最后一条回复"])
        pull = [c for c in f.client.calls if c[0] == "thread.PullThreadsByPositionsRequest"][0][1]
        self.assertEqual((pull["channelId"], pull["type"], pull["positions"]), ("750", 1, list(range(746, 758))))
        _, metadata, topic_mode = f.history.page("750")
        self.assertTrue(topic_mode)
        self.assertEqual(metadata["next"], "t:746")
        self.assertEqual(metadata["read"]["position"], 756)
        self.assertEqual(rows[0]["inbox_position"]["badge"], 33)
        self.assertTrue(rows[0]["unread_comments"])
        self.assertNotIn("inbox_position", rows[1])
        _, metadata, _ = f.history.page("750", "t:746")
        self.assertEqual([p for method, p in f.client.calls if method == "thread.PullThreadsByPositionsRequest"][-1]["positions"], list(range(734, 746)))
        self.assertEqual(metadata["next"], "t:734")
        with self.assertRaisesRegex(Error, "历史位置已失效"):
            f.history.page("750", "m:746")

    def test_unread_comments_require_both_a_read_root_and_unread_badges(self):
        source = {"readPosition": 1, "lastVisibleMessagePosition": 2,
                  "readPositionBadgeCount": 1, "lastMessagePositionBadgeCount": 2}
        root = {"threadPosition": 1}
        self.assertTrue(lark.history.unread_comments(source, root))
        for changed in ({"readPosition": 0}, {"lastMessagePositionBadgeCount": 1},
                        {"readPositionBadgeCount": None}, {"lastVisibleMessagePosition": "invalid"}):
            self.assertFalse(lark.history.unread_comments({**source, **changed}, root))

    def test_message_pages_keep_the_source_position_and_badge_boundary(self):
        class Client:
            def api(self, method, params):
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 0, "lastMessagePosition": 18, "firstChatMessagePosition": 4,
                                              "readPosition": 6, "readPositionBadgeCount": 5,
                                              "lastMessagePositionBadgeCount": 12}}}
                if method == "messages.PullMessagesByPositionsRequest":
                    return {"messages": {str(i): {"id": str(100 + i), "chatId": "123", "type": 6,
                                                  "createTime": 1795700000 + i, "content": b"",
                                                  "badgeCount": 6, "isBadged": i == 7} for i in params["positions"]}}
                return {}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client, f.me = Client(), "example-account"
        latest, metadata, _ = f.history.page("123")
        boundary = dict(metadata["read"])
        self.assertGreater(boundary.pop("sampled_ms"), 0)
        self.assertTrue(boundary.pop("sample_source"))
        self.assertEqual(boundary, {"stream": "m", "position": 6, "last_position": 18, "badge": 5,
                                    "last_badge": 12, "account": "example-account"})
        self.assertEqual(metadata["next"], "m:7")
        self.assertEqual(latest[0]["inbox_position"], {"stream": "m", "position": 7, "badge": 6, "badged": True})
        older, metadata, _ = f.history.page("123", "m:7")
        self.assertEqual([m["id"] for m in older], ["104", "105", "106"])
        self.assertEqual(metadata, {})
        self.assertIsNone(lark.history.read_boundary({"readPosition": 1, "readPositionBadgeCount": 1,
                                                     "lastMessagePositionBadgeCount": 2}, "m"))

    def test_topic_group_without_threads_falls_back_to_chat_messages(self):
        """A topic group without visible threads still reads its ordinary preview."""
        class Client:
            def __init__(self, last):
                self.last = last
                self.calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"751": {"chatMode": 3, "lastThreadPosition": self.last}}}
                if method == "messages.PullMessagesByPositionsRequest":
                    return {"messages": {"0": {"id": "1", "chatId": "751", "type": 6, "createTime": 1795700000, "content": b""}}}
                return {}

        for last in (-1, 0, 20):
            with self.subTest(last=last):
                f = lark.Feishu(U, "feishu", lambda _: None)
                f.client = Client(last)
                rows, metadata, topic_mode = f.history.page("751")
                self.assertEqual([r["id"] for r in rows], ["1"])
                self.assertEqual("thread.PullThreadsByPositionsRequest" in [m for m, _ in f.client.calls], last >= 0)
                self.assertTrue(topic_mode)
                self.assertEqual(metadata, {})

    def test_senders_have_their_pictures(self):
        """The window batches profiles, with individual fallback for a missing person."""
        class Client:
            calls = []

            def get_user_name(self, uid, chat):
                self.calls.append(("individual", uid))
                return "甲"

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 1}}}
                if method == "chats.PullChatChattersByIDsRequest":
                    if params["chatId"] == "321":
                        return {"chatters": {5: {"avatar": {"thumbnail": {"urls": ["https://cdn.example/5"]}}}}}
                    return {"chatters": {7: {"localizedName": "乙", "avatar": {
                        "thumbnail": {"urls": ["https://cdn.example/7"]}}}}}
                return {"messages": {str(p): {"id": "m%d" % p, "chatId": "123", "type": 4, "fromId": str(5 + 2 * p),
                                              "content": U.L.entities.TextContent(richText=richtext.build(U.L, "你好")).SerializeToString(),
                                              "createTime": 1795700000 + p} for p in params["positions"]}}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = Client()
        rows = f.history.recent("123")
        self.assertEqual([r["sender_name"] for r in rows], ["甲", "乙"])
        self.assertEqual([r.get("sender_avatar") for r in rows], [None, "https://cdn.example/7"])
        self.assertEqual(f.client.calls[-2][1]["chatterIds"], [5, 7])
        self.assertEqual(f.client.calls[-1], ("individual", "5"))
        f.history.invalidate("123")
        f.history.recent("123")
        self.assertEqual(f.client.calls[-1][1]["chatterIds"], [5], "only the known result is kept an hour")
        self.assertEqual(f.user_pictures("321", {"5"}), {"5": "https://cdn.example/5"})

    def test_chat_profile_rate_limit_stops_batch_and_cools_down(self):
        response = Response()
        response.status_code = 429
        avatar = "https://cdn.example/5"
        client = SimpleNamespace(api=Mock(side_effect=[
            {"chatters": {5: {"avatar": {"thumbnail": {"urls": [avatar]}}}}},
            HTTPError("Too Many Requests", response=response),
            {"chatters": {101: {"type": 1}}},
            {"chatters": {102: {"avatar": {"thumbnail": {"urls": [avatar]}}}}},
        ]))
        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = client
        ids = [str(uid) for uid in range(1, 103)]
        with patch("lark_conversations.time.monotonic", return_value=100) as clock:
            with self.assertLogs("larkx", level="WARNING"):
                pictures = f.user_pictures("321", ids)
            self.assertEqual(client.api.call_count, 2)
            self.assertEqual(pictures["5"], avatar)
            self.assertEqual(pictures["102"], "")

            clock.return_value = 144
            self.assertEqual(f.user_pictures("321", ["5", "102"]), {"5": avatar, "102": ""})
            self.assertEqual(client.api.call_count, 2)
            f.cache_chat_profiles("321", ["101"], required=True)
            self.assertEqual(f.names.peek("sender_type:101"), 1)

            clock.return_value = 145
            self.assertEqual(f.user_pictures("321", ["102"]), {"102": avatar})
            self.assertEqual(client.api.call_count, 4)

    def test_inline_emojis_and_stickers(self):
        """Inline emojis resolve to CDN URLs and Chinese labels; stickers become media image nodes."""
        rt = U.L.entities.RichText()
        rt.elementIds.extend(["1", "2", "3", "4"])
        rt.elements.dictionary["1"].tag = E.TEXT
        rt.elements.dictionary["1"].property = E.TextProperty(content="难哦 ").SerializeToString()
        rt.elements.dictionary["2"].tag = E.EMOTION
        rt.elements.dictionary["2"].property = E.EmotionProperty(key="Lark_Emoji_Sob_0").SerializeToString()
        rt.elements.dictionary["3"].tag = E.EMOTION
        rt.elements.dictionary["3"].property = E.EmotionProperty(key="custom_1").SerializeToString()
        rt.elements.dictionary["4"].tag = E.EMOTION
        rt.elements.dictionary["4"].property = E.EmotionProperty(key="UNKNOWN_KEY").SerializeToString()
        text_body = U.L.entities.TextContent(richText=rt).SerializeToString()
        sticker_body = U.L.entities.StickerContent(key="v3_00ng_sticker_key", stickerId="42").SerializeToString()

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 1}}}
                if method == "reactions.PullEmojiResourcesV2Request":
                    return {"emojiResourceSet": [{"emojiResources": [
                        {"key": "Lark_Emoji_Sob_0", "i18nText": {"i18nTexts": {"zh-CN": "流泪"}},
                         "imageKey": "emoji_sob.png"},
                        {"key": "custom_1", "i18nText": {"i18nTexts": {"zh-CN": "勇攀高峰"}},
                         "i18nImages": {"i18nImage": {"zh-CN": {"key": "v3_00ud_custom"}}}},
                    ]}]}
                if method == "chats.PullChatChattersByIDsRequest":
                    return {"chatters": {}}
                return {"messages": {
                    "0": {"id": "m0", "chatId": "123", "type": 4, "fromId": "5", "content": text_body, "createTime": 1795700000},
                    "1": {"id": "m1", "chatId": "123", "type": 10, "fromId": "5", "content": sticker_body, "createTime": 1795700001},
                }}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client = Client()
        f.user_name = lambda uid, chat: "甲"
        rows = f.history.recent("123")
        self.assertEqual(rows[0]["text"], "难哦 [流泪][勇攀高峰][表情]")
        self.assertEqual(rows[0]["preview"], "难哦 [流泪][勇攀高峰][表情]")
        self.assertEqual(rows[0]["view"]["kind"], "post")
        para = rows[0]["view"]["nodes"][0]
        self.assertEqual(para["kind"], "paragraph")
        self.assertEqual(para["children"], [
            {"kind": "text", "text": "难哦 "},
            {"kind": "emoji", "text": "流泪", "url": "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/emoji_sob.png"},
            {"kind": "emoji", "text": "勇攀高峰", "url": "https://s1-imfile.feishucdn.com/static-resource/v1/v3_00ud_custom"},
            {"kind": "emoji", "text": "表情"},
        ])
        self.assertEqual(rows[1]["preview"], "[表情包]")
        self.assertEqual(rows[1]["view"], {
            "kind": "media",
            "nodes": [{"kind": "image", "text": "表情包", "key": "v3_00ng_sticker_key", "tone": "sticker"}],
        })
        emoji_calls = [c for c in f.client.calls if c[0] == "reactions.PullEmojiResourcesV2Request"]
        self.assertEqual(len(emoji_calls), 1, "emoji map is cached across lookups")

    def test_richtext_card_buttons_select_overflow_picker_and_action_exec(self):
        """RichText cards expose POST callbacks, OPEN_URL buttons, select menus, pickers, and execute actionv2."""
        from unittest import mock
        import actions

        card = U.L.entities.CardContent(type=2, cardVersion=2)
        rt = card.richtext
        rt.elementIds.extend(["p1", "sel1", "sel2", "ov1", "dp1"])
        p1 = rt.elements.dictionary["p1"]
        p1.tag = E.P
        p1.childIds.extend(["b1", "b2"])
        b1 = rt.elements.dictionary["b1"]
        b1.tag = E.BUTTON
        b1.property = E.ButtonProperty(actionId="act_ok", mode="primary").SerializeToString()
        b1.childIds.append("t1")
        rt.elements.dictionary["t1"].tag = E.TEXT
        rt.elements.dictionary["t1"].property = E.TextProperty(content="Approve").SerializeToString()
        b2 = rt.elements.dictionary["b2"]
        b2.tag = E.BUTTON
        b2.property = E.ButtonProperty(actionId="act_url", mode="default").SerializeToString()
        b2.childIds.append("t2")
        rt.elements.dictionary["t2"].tag = E.TEXT
        rt.elements.dictionary["t2"].property = E.TextProperty(content="View Doc").SerializeToString()

        sel1 = rt.elements.dictionary["sel1"]
        sel1.tag = E.SELECTMENU
        sp1 = E.SelectMenuProperty(type=1, actionId="act_mute", placeHolder="Ack and Mute")
        sp1.options.add(text="Mute 30m", value="30")
        sel1.property = sp1.SerializeToString()

        sel2 = rt.elements.dictionary["sel2"]
        sel2.tag = E.SELECTMENU
        sel2.property = E.SelectMenuProperty(type=2, actionId="act_person", placeHolder="选人").SerializeToString()

        ov1 = rt.elements.dictionary["ov1"]
        ov1.tag = E.OVERFLOWMENU
        op = E.OverflowMenuProperty(actionId="act_ov")
        op.options.add(text="更多", value="m1", optionActionId="act_ok")
        ov1.property = op.SerializeToString()

        dp1 = rt.elements.dictionary["dp1"]
        dp1.tag = E.DATEPICKER
        dp1.property = E.DatePickerProperty(actionId="act_date", placeHolder="选日期", initialDate="2026-11-30").SerializeToString()

        a_ok = card.actions["act_ok"]
        a_ok.url = "https://cards.example.feishu.cn/lark/card/api/actionv2"
        a_ok.method = 2
        a_ok.requiredParameters.needUserId = True
        a_ok.requiredParameters.needMessageId = True
        a_ok.parameters.parameters["action_id"] = "act_ok"
        a_ok.parameters.parameters["refresh_token"] = "tok1"
        a_url = card.actions["act_url"]
        a_url.method = 4
        a_url.openUrl.url = "https://example.com/doc"
        for k in ("act_mute", "act_date"):
            a = card.actions[k]
            a.url = "https://cards.example.feishu.cn/lark/card/api/actionv2"
            a.method = 2
            a.parameters.parameters["action_id"] = k

        wire = {"id": "9001", "chatId": "123", "type": 14, "content": card.SerializeToString(), "createTime": 1795700000}
        msg = message_view.decode(U, wire, "123")
        view, _ = message_view.describe(U, msg)
        act_row, s_static, s_person, ov, dp = view["nodes"]
        self.assertEqual(act_row["kind"], "actions")
        self.assertEqual(act_row["children"][0], {"kind": "button", "text": "Approve", "action": "act_ok", "tone": "primary"})
        self.assertEqual(act_row["children"][1], {"kind": "button", "text": "View Doc", "url": "https://example.com/doc"})
        self.assertEqual((s_static["kind"], s_static["action"], s_static["options"]),
                         ("select", "act_mute", [{"text": "Mute 30m", "value": "30"}]))
        self.assertTrue(s_person["disabled"])
        self.assertEqual(s_person["tone"], "person")
        self.assertEqual(ov["options"][0]["action"], "act_ok")
        self.assertEqual((dp["kind"], dp["action"], dp["value"]), ("date", "act_date", "2026-11-30"))

        # Execute POST actionv2 and verify refreshed card
        done_card = U.L.entities.CardContent(type=2, cardVersion=2)
        done_card.richtext.CopyFrom(richtext.build(U.L, "You have approved the request."))
        done_wire = dict(wire, content=done_card.SerializeToString(), updateTime=1795700010)

        class Client:
            auth = type("A", (), {
                "cookies": {"session": "s"}, "csrf_token": "csrf1",
                "region": type("R", (), {"locale": "zh_CN", "web_origin": "https://open.feishu.cn"})(),
            })()
            pulls = 0

            def api(self, method, params):
                if method == "messages.PullMessagesByIdsRequest":
                    self.pulls += 1
                    return {"messages": {"9001": wire if self.pulls == 1 else done_wire}}
                return {}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client, f.me = Client(), "u_me"
        f.user_name = lambda uid, chat: "云文档助手"
        posted = {}

        class FakeResp:
            status_code = 200

            def raise_for_status(self): pass
            def json(self): return {"code": 0, "toast": {"content": "已批准"}}

        def fake_post(url, **kw):
            posted["url"] = url
            posted["json"] = kw["json"]
            return FakeResp()

        with mock.patch("requests.post", side_effect=fake_post), mock.patch.object(actions, "CARD_REFRESH_WAITS", (0,)):
            res = f.inbox_action({"chat_id": "123", "message_id": "9001", "action_id": "act_mute", "kind": "card", "value": "30"})
        self.assertEqual(posted["url"], "https://cards.example.feishu.cn/lark/card/api/actionv2")
        self.assertEqual(posted["json"]["common"], {"uid": "u_me", "mid": "9001"})
        self.assertEqual(posted["json"]["action"], {"action_id": "act_mute", "selected_option": "30"})
        self.assertEqual(res["toast"], "已批准")
        self.assertIn("approved", res["message"]["preview"])

    def test_calendar_conflict_rsvp_and_external_sync(self):
        """Calendar cards enrich live RSVP + conflict, reply via API, and invalidate on calendar WS push."""
        ev = U.L.entities.ShareCalendarEventContent()
        ev.calendarEvent.uniqueKey = "uk-1"
        ev.calendarEvent.summary = "纸飞机展览排期"
        ev.calendarEvent.start = 1796036400
        ev.calendarEvent.end = 1796040000
        ev.calendarEvent.startTimezone = "Asia/Shanghai"
        ev.calendarEvent.selfAttendeeStatus = 1
        wire = {"id": "7001", "chatId": "123", "type": 16, "fromId": "u1", "content": ev.SerializeToString(), "createTime": 1795700000}

        rsvp = U.L.entities.GeneralCalendarContent(calendarType=4)
        rsvp.rsvpCardInfo.basicEventInfo.summary = "纸飞机展台布置评审"
        rsvp.rsvpCardInfo.basicEventInfo.uid = "uk-2"
        rsvp.rsvpCardInfo.basicEventInfo.startTime = 1796043600
        rsvp.rsvpCardInfo.basicEventInfo.endTime = 1796047200
        rsvp_wire = {"id": "7002", "chatId": "123", "type": 18, "fromId": "u1", "content": rsvp.SerializeToString(), "createTime": 1795700001}

        class Client:
            status = 2
            replied = []

            def api(self, method, params):
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 1}}}
                if method == "messages.PullMessagesByPositionsRequest":
                    return {"messages": {"0": wire, "1": rsvp_wire}}
                if method == "messages.PullMessagesByIdsRequest":
                    return {"messages": {"7001": wire}}
                if method == "calendars.GetUserPrimaryCalendarRequest":
                    return {"calendar": {"id": "my_cal"}}
                if method == "calendarevents.MGetCalendarEventsWithKeyRequest":
                    return {"calendarEvents": [
                        {"uniqueKey": "uk-1", "originalTime": 0, "selfAttendeeStatus": self.status, "start": 1796036400, "end": 1796040000},
                        {"uniqueKey": "uk-2", "originalTime": 0, "selfAttendeeStatus": 1, "start": 1796043600, "end": 1796047200},
                    ]}
                if method == "calendarevents.QueryInstanceRequest":
                    return {
                        "calendarEventInstance": [
                            {"eventRefId": "e_other", "beginTime": 1796036400, "endTime": 1796040000},
                            {"eventRefId": "e_self", "beginTime": 1796036400, "endTime": 1796040000},
                        ],
                        "events": {
                            "e_other": {"uniqueKey": "uk-conflict", "selfAttendeeStatus": 2, "isFree": False},
                            "e_self": {"uniqueKey": "uk-1", "selfAttendeeStatus": self.status, "isFree": False},
                        },
                    }
                if method == "calendarevents.ReplyCalendarEventInvitationRequest":
                    self.replied.append(params)
                    self.status = 4  # DECLINE
                    return {}
                return {}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f.client, f.me = Client(), "u_me"
        f.user_name = lambda uid, chat: "示例丙"
        rows = f.history.recent("123")
        self.assertEqual(rows[0]["view"]["status"], "accept")
        self.assertTrue(rows[0]["view"]["conflict"])
        self.assertEqual(rows[0]["view"]["action"], "cal:uk-1:0")
        self.assertEqual(rows[1]["view"]["title"], "纸飞机展台布置评审")
        self.assertEqual(rows[1]["view"]["status"], "needs_action")
        self.assertNotIn("conflict", rows[1]["view"])

        # Reply via inbox_action
        res = f.inbox_action({"chat_id": "123", "message_id": "7001", "action_id": "cal:uk-1:0", "kind": "calendar", "value": "decline"})
        self.assertEqual(f.client.replied[0]["replyType"], 2)
        self.assertEqual(f.client.replied[0]["calendarEventKey"]["calendarId"], "my_cal")
        self.assertEqual(res["message"]["view"]["status"], "decline")

        # Calendar WS sync push invalidates cached chat
        f.history.recent("123")
        self.assertIn(("123", ""), f.history.cache)
        f._pushes._push(1020003, b"", None, lambda _: None)
        self.assertNotIn(("123", ""), f.history.cache)

        # Card update push marks updated=True
        f.chat_info = lambda c: {"name": "云文档助手"}
        f.folded = lambda c: None
        f.dm_picture = lambda c: ""
        f.peer = lambda c, k="": ("u1", "云文档助手")
        f.dm_name = lambda c, p, s="": "云文档助手"
        card_update = {"msg_id": "m_card", "chat_id": "123", "from_id": "u1", "msg_type": 14, "chat_type": 1,
                       "create_time": 1000, "update_time": 1020, "content_data": {"cardDesc": "已通过"}}
        out = f.normalize(card_update)
        self.assertTrue(out.get("updated"))

    def test_link_preview_embedded_doc_and_meego_cards_and_inline_list(self):
        """Feishu doc & Meego links prefer embedded data, batch-fetch read-only previews, cache, and preserve text."""
        def text_msg_with_links(items, mid, hang_points=None, doc_entity=None):
            rt = U.L.entities.RichText()
            for idx, (kind, val) in enumerate(items):
                eid = str(idx + 1)
                rt.elementIds.append(eid)
                el = rt.elements.dictionary[eid]
                if kind == "text":
                    el.tag = E.TEXT
                    el.property = E.TextProperty(content=val).SerializeToString()
                else:
                    el.tag = E.A
                    el.property = E.AnchorProperty(href=val, textContent=val, content=val).SerializeToString()
            tc = U.L.entities.TextContent(richText=rt)
            if doc_entity:
                for k, (title, dtype) in doc_entity.items():
                    ref = tc.docEntity.elementEntityRef[k]
                    ref.title = title
                    ref.docType = dtype
            wire = {"id": mid, "chatId": "123", "type": 4, "fromId": "5",
                    "content": tc.SerializeToString(), "createTime": 1795700000}
            if hang_points:
                wire["urlPreviewHangPointMap"] = hang_points
            return wire

        sheet_url = "https://example.larkoffice.com/sheets/DemoSheetToken?sheet=DemoTab"
        wiki_url = "https://example.larkoffice.com/wiki/DemoWikiToken"
        emb_url = "https://example.larkoffice.com/docx/DemoEmbeddedDocToken"
        emb_wiki_doc = "https://example.larkoffice.com/wiki/DemoEmbeddedWikiDoc"
        emb_wiki_sheet = "https://example.larkoffice.com/wiki/DemoEmbeddedWikiSheet"
        pages_url = "https://example.larkoffice.com/pages/DemoPagesToken"
        meego_issue = "https://meego.larkoffice.com/paper-plane/issue/detail/1001?returnTo=%2Fpaper-plane"
        meego_view = "https://meego.larkoffice.com/paper-plane/issueView/DemoIssueView?scope=sample"
        meego_list_urls = [f"https://meego.larkoffice.com/paper-plane/issue/detail/200{i}" for i in range(1, 5)]

        # m0: embedded DocEntity (should NOT call PullDocByURLsRequest for emb_url)
        m0 = text_msg_with_links([("link", emb_url)], "900", doc_entity={"1": ("消息自带标题", 8)})
        # m1: standalone Feishu sheet + wiki via PullDocByURLsRequest
        m1 = text_msg_with_links([("text", "请看进度 "), ("link", sheet_url), ("text", " 和 "), ("link", wiki_url)], "901")
        # m2: standalone Meego issueView via urlPreviewHangPointMap
        m2 = text_msg_with_links([("link", meego_view)], "902",
                                 hang_points={"1": {"url": meego_view, "previewId": "pid_view"}})
        # m3: 4 Meego issues in one message (> MAX_CARDS -> inline rich links, no card explosion)
        list_items = [("text", "待修复：\n")]
        list_hp = {}
        for i, u in enumerate(meego_list_urls):
            eid = str(len(list_items) + 1)
            list_items.append(("link", u))
            list_hp[eid] = {"url": u, "previewId": f"pid_i{i + 1}"}
            list_items.append(("text", "\n"))
        m3 = text_msg_with_links(list_items, "903", hang_points=list_hp)
        # m4: single Meego issue (card mode)
        m4 = text_msg_with_links([("link", meego_issue)], "904",
                                 hang_points={"1": {"url": meego_issue, "previewId": "pid_issue"}})

        m5 = text_msg_with_links([("link", emb_wiki_doc), ("text", " 与 "), ("link", emb_wiki_sheet)], "905",
                                 doc_entity={"1": ("知识库文档", 8), "3": ("知识库表格", 2)})
        m6 = text_msg_with_links([("link", pages_url)], "906")
        messages = {str(i): msg for i, msg in enumerate((m0, m1, m2, m3, m4, m5, m6))}

        class Client:
            calls = []

            def api(self, method, params):
                self.calls.append((method, params))
                if method == "chats.PullChatsByIdsRequest":
                    return {"chats": {"123": {"lastVisibleMessagePosition": 6}}}
                if method == "messages.PullMessagesByPositionsRequest":
                    return {"messages": messages}
                if method == "chats.PullChatChattersByIDsRequest":
                    return {"chatters": {}}
                if method == "docs.PullDocByURLsRequest":
                    return {"docs": {
                        sheet_url: {"docType": 2, "name": "纸飞机展览筹备表", "ownerName": "示例甲", "updateTime": 1795797244},
                        wiki_url: {"docType": 8, "name": "纸飞机展览手册", "ownerName": "示例乙", "updateTime": 1795753128},
                        pages_url: {"name": "示例页面"},
                    }}
                if method == "url_preview.GetPreviewRequest":
                    entities = {
                        "pid_view": {
                            "i18nTitleKey": "title",
                            "localeI18nTemplates": {"title": {"i18nTemplates": {"en_us": " [View] 纸飞机缺陷视图"}}},
                            "previewBody": {"components": {"elements": {
                                "common-meego-header-0-0": {"header": {"title": "IssuesView · Paper Plane"}},
                                "common-text-width-lineheight-text-custom-0-0": {"text": {"text": "项1"}},
                                "common-text-width-lineheight-text-custom-1-0": {"text": {"text": "项2"}},
                            }}},
                        },
                        "pid_issue": {
                            "i18nTitleKey": "title",
                            "localeI18nTemplates": {"title": {"i18nTemplates": {"en_us": " [Issues] 缩略图比例有误"}}},
                            "previewBody": {"components": {"elements": {
                                "common-meego-header-0": {"header": {"title": "Issues · Paper Plane"}},
                                "common-tag-tags-0-0-0-1": {"tagList": {"tags": ["P1"]}},
                                "common-tag-tags-0-1-0-2": {"tagList": {"tags": ["OPEN"]}},
                            }}},
                        },
                    }
                    for i in range(1, 5):
                        entities[f"pid_i{i}"] = {
                            "i18nTitleKey": "title",
                            "localeI18nTemplates": {"title": {"i18nTemplates": {"en_us": f" [Issues] 缺陷 {i}"}}},
                            "previewBody": {"components": {"elements": {
                                "common-meego-header-0": {"header": {"title": "Issues · Paper Plane"}},
                                "common-tag-tags-0-0-0-1": {"tagList": {"tags": ["P2"]}},
                                "common-tag-tags-0-1-0-2": {"tagList": {"tags": ["OPEN"]}},
                            }}},
                        }
                    return {"previewEntityMap": {k: entities[k] for k in params.get("previewIds") or [] if k in entities}}
                return {}

        f = lark.Feishu(U, "feishu", lambda _: None)
        f._set_client(Client())
        self.addCleanup(f.logout)
        f.user_name = lambda uid, chat: "甲"
        f.history.recent("123")
        f.history.previews._pool.submit(lambda: None).result(timeout=3)
        rows = f.history.recent("123")

        # Embedded doc skipped docs.PullDocByURLsRequest
        doc_calls = [c[1]["urls"] for c in f.client.calls if c[0] == "docs.PullDocByURLsRequest"]
        self.assertEqual(len(doc_calls), 1)
        self.assertCountEqual(doc_calls[0], [sheet_url, wiki_url, pages_url])
        self.assertEqual(rows[0]["view"]["nodes"], [{
            "kind": "link-card", "url": emb_url, "text": "消息自带标题",
            "tone": "docx", "name": "飞书文档",
        }])

        # m1: prose inline links + 2 preview cards with owner & updated_at; raw text preserved for agents
        self.assertIn(sheet_url, rows[1]["text"])
        self.assertIn("[表格] 纸飞机展览筹备表", rows[1]["preview"])
        cards1 = [n for n in rows[1]["view"]["nodes"] if n["kind"] == "link-card"]
        self.assertEqual([c["text"] for c in cards1], ["纸飞机展览筹备表", "纸飞机展览手册"])
        self.assertEqual(cards1[0]["tone"], "sheet")
        self.assertEqual(cards1[0]["meta"], "示例甲")
        self.assertTrue(cards1[0]["updated_at"].endswith("Z"))
        self.assertEqual((cards1[1]["tone"], cards1[1]["name"]), ("docx", "知识库"))

        # m2: standalone Meego view promoted to single link-card
        self.assertEqual(len(rows[2]["view"]["nodes"]), 1)
        vc = rows[2]["view"]["nodes"][0]
        self.assertEqual((vc["kind"], vc["tone"], vc["text"], vc["meta"]),
                         ("link-card", "meego-view", "纸飞机缺陷视图", "Paper Plane · 2 项预览"))

        # m3: 4 Meego issues stay inline rich links with badges (no link-card explosion)
        self.assertFalse(any(n["kind"] == "link-card" for n in rows[3]["view"]["nodes"]))
        inline_links = [n for n in rows[3]["view"]["nodes"][0]["children"] if n["kind"] == "link"]
        self.assertEqual([l["text"] for l in inline_links], ["缺陷 1", "缺陷 2", "缺陷 3", "缺陷 4"])
        self.assertEqual(inline_links[0]["tone"], "meego-issue")
        self.assertEqual(inline_links[0]["options"][0]["text"], "P2")

        # m4: single Meego issue promoted to link-card with priority & status badges
        ic = rows[4]["view"]["nodes"][0]
        self.assertEqual((ic["kind"], ic["tone"], ic["text"], ic["meta"]),
                         ("link-card", "meego-issue", "缩略图比例有误", "Paper Plane"))
        self.assertEqual(ic["options"], [{"text": "P1", "value": "attn"}, {"text": "OPEN", "value": "info"}])

        wiki_cards = [node for node in rows[5]["view"]["nodes"] if node["kind"] == "link-card"]
        self.assertEqual([(node["url"], node["tone"], node["name"]) for node in wiki_cards], [
            (emb_wiki_doc, "docx", "知识库"),
            (emb_wiki_sheet, "sheet", "知识库 · 电子表格"),
        ])
        self.assertEqual(rows[6]["view"]["nodes"], [{
            "kind": "link-card", "url": pages_url, "text": "示例页面",
            "tone": "pages", "name": "飞书文档",
        }])

        # Second fetch after invalidation hits TTL cache -> 0 new doc/preview RPCs
        prev_calls = len(f.client.calls)
        f.history.invalidate("123")
        f.history.recent("123")
        new_methods = [c[0] for c in f.client.calls[prev_calls:]]
        self.assertNotIn("docs.PullDocByURLsRequest", new_methods)
        self.assertNotIn("url_preview.GetPreviewRequest", new_methods)

    def test_video_audio_and_embedded_media_emit_structured_nodes(self):
        media = U.L.entities.MediaContent(
            key="file_v3_clip", name="demo.mp4", size=2048000, mime="video/mp4", duration=12500,
        )
        media.image.cover.key = "img_v3_cover"
        msg = message_view.decode(U, {"type": message_view.MEDIA, "content": media.SerializeToString()})
        view, preview = message_view.describe(U, msg)
        self.assertEqual(preview, "[视频] demo.mp4")
        self.assertEqual(view, {
            "kind": "media",
            "nodes": [{
                "kind": "video", "text": "demo.mp4", "key": "file_v3_clip",
                "tone": "2048000", "meta": "video/mp4", "value": "12500",
                "children": [{"kind": "image", "text": "demo.mp4", "key": "img_v3_cover", "tone": "poster"}],
            }],
        })

        audio = U.L.entities.AudioContent(key="file_v3_voice", duration=4300, size=18400)
        audio.audioRecognition.recognitionResult = "帮我查一下报表"
        amsg = message_view.decode(U, {"type": message_view.AUDIO, "content": audio.SerializeToString()})
        aview, apreview = message_view.describe(U, amsg)
        self.assertEqual(apreview, "[语音] 帮我查一下报表")
        self.assertEqual(aview, {
            "kind": "media",
            "nodes": [{
                "kind": "audio", "text": "语音", "key": "file_v3_voice",
                "tone": "18400", "value": "4300",
                "children": [{"kind": "note", "text": "帮我查一下报表"}],
            }],
        })

        hidden_audio = U.L.entities.AudioContent(key="file_v3_voice2", duration=2000, size=9000)
        hidden_audio.audioRecognition.recognitionResult = "不应展示"
        hidden_audio.audioRecognition.isHidden = True
        hview, hpreview = message_view.describe(
            U, message_view.decode(U, {"type": message_view.AUDIO, "content": hidden_audio.SerializeToString()}),
        )
        self.assertEqual(hpreview, "[语音]")
        self.assertNotIn("children", hview["nodes"][0])

        post = U.L.entities.PostContent(title="录屏")
        rich = post.richText
        rich.elementIds.extend(["p1"])
        rich.elements.dictionary["p1"].tag = E.P
        rich.elements.dictionary["p1"].childIds.extend(["m1"])
        mp = E.MediaProperty(key="file_v3_post_vid", name="screen.mp4", size=512000, duration=8000, mime="video/mp4")
        mp.image.origin.key = "img_v3_post_poster"
        rich.elements.dictionary["m1"].tag = E.MEDIA
        rich.elements.dictionary["m1"].property = mp.SerializeToString()
        pview, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.POST, "content": post.SerializeToString()}),
        )
        self.assertIn("file_v3_post_vid", str(pview["nodes"]))
        self.assertIn("img_v3_post_poster", str(pview["nodes"]))

    def test_merged_forward_keeps_file_video_and_audio_views(self):
        import request_context

        forward = U.L.entities.MergeForwardContent(groupChatName="素材群")
        file_c = U.L.entities.FileContent(key="file_v3_sheet", name="report.xlsx", size=4096,
                                          mime="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
        media_c = U.L.entities.MediaContent(key="file_v3_mov", name="clip.mp4", size=102400, duration=6000, mime="video/mp4")
        media_c.image.thumbnail.key = "img_v3_thumb"
        audio_c = U.L.entities.AudioContent(key="file_v3_aud", duration=3200, size=6400)
        forward.messages.add(id="101", fromId="3", type=message_view.FILE, content=file_c.SerializeToString())
        forward.messages.add(id="102", fromId="3", type=message_view.MEDIA, content=media_c.SerializeToString())
        forward.messages.add(id="103", fromId="3", type=message_view.AUDIO, content=audio_c.SerializeToString())

        msg = message_view.decode(U, {"type": 11, "content": forward.SerializeToString()}, "123")
        f = lark.Feishu(U, "feishu", lambda _: None)
        view, _ = f.describe_message(msg)
        entries = view["forward"]["entries"]
        self.assertEqual(entries[0]["text"], "[文件] report.xlsx")
        self.assertEqual(entries[0]["view"]["nodes"][0]["kind"], "file")
        self.assertEqual(entries[0]["view"]["nodes"][0]["key"], "file_v3_sheet")
        self.assertEqual(entries[1]["text"], "[视频]")
        self.assertEqual(entries[1]["view"]["nodes"][0]["kind"], "video")
        self.assertEqual(entries[1]["view"]["nodes"][0]["key"], "file_v3_mov")
        self.assertEqual(entries[2]["text"], "[语音]")
        self.assertEqual(entries[2]["view"]["nodes"][0]["kind"], "audio")
        self.assertEqual(entries[2]["view"]["nodes"][0]["key"], "file_v3_aud")
        # Poster thumbnail inside video node must NOT be yielded as an inbound user image.
        self.assertEqual(list(request_context._view_media(view)), [("file", "file_v3_sheet", "report.xlsx")])

    def test_video_cover_key_handles_canonical_priority_prefixes_fallbacks_and_logging(self):
        # 1) Canonical top-level key and origin.key take precedence over variant fields.
        self.assertEqual(message_view._image_set_key({
            "key": "img_v3_top",
            "cover": {"key": "img_v3_cover_only"},
            "origin": {"key": "img_v3_origin_only"},
        }), "img_v3_top")
        self.assertEqual(message_view._image_set_key({
            "imageKey": "origin:img_v3_prefixed_top",
            "middle": {"key": "img_v3_mid"},
        }), "img_v3_prefixed_top")
        self.assertEqual(message_view._image_set_key({
            "cover": {"key": "img_v3_cover_variant"},
            "origin": {"key": "origin:img_v3_origin_prefixed"},
        }), "img_v3_origin_prefixed")

        # 2) Intact, *Webp, secureKey, and resource URLs all resolve cleanly.
        self.assertEqual(message_view._image_set_key({
            "intact": {"secureKey": "intact:img_v3_intact_sec"},
        }), "img_v3_intact_sec")
        self.assertEqual(message_view._image_set_key({
            "middleWebp": {"urls": [
                "https://internal-api-lark-file.feishu.cn/static-resource/v1/img_v3_webp_url?image_size=noop",
            ]},
        }), "img_v3_webp_url")
        self.assertEqual(message_view._image_set_key({
            "thumbnailWebp": {"secureUrls": [
                "https://internal-api-lark-file.feishu.cn/download/messages/12345/keys/thumb:img_v3_dl_url?chat_id=1",
            ]},
        }), "img_v3_dl_url")

        # 3) Disallowed URI schemes and traversal strings are rejected.
        self.assertEqual(message_view._image_set_key({"origin": {"key": "https:not_a_key"}}), "")
        self.assertEqual(message_view._image_set_key({"origin": {"key": "javascript:alert_1"}}), "")
        self.assertEqual(message_view._image_set_key({"origin": {"key": "../etc/passwd"}}), "")
        self.assertEqual(message_view._image_set_key({"origin": {"urls": ["https://example.com/avatar.png"]}}), "")

        # 4) Protobuf MediaContent (dict path) with colon-prefixed origin key & no-cover fallback.
        media_prefixed = U.L.entities.MediaContent(
            key="file_v3_clip_a", name="walk.mp4", size=4096, mime="video/mp4", duration=9000,
        )
        media_prefixed.image.cover.key = "cover:img_v3_variant_skip"
        media_prefixed.image.origin.key = "origin:img_v3_origin_pick"
        view_a, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_prefixed.SerializeToString()}),
        )
        self.assertEqual(view_a["nodes"][0]["children"][0]["key"], "img_v3_origin_pick")

        media_none = U.L.entities.MediaContent(
            key="file_v3_clip_b", name="plain.mp4", size=2048, mime="video/mp4", duration=3000,
        )
        view_b, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_none.SerializeToString()}),
        )
        self.assertNotIn("children", view_b["nodes"][0])

        # 5) Protobuf RichTextElement.MediaProperty (object path) supports intact.secureKey.
        post = U.L.entities.PostContent(title="视频帖")
        rich = post.richText
        rich.elementIds.append("p1")
        rich.elements.dictionary["p1"].tag = E.P
        rich.elements.dictionary["p1"].childIds.append("m1")
        mp = E.MediaProperty(key="file_v3_rich", name="inline.mp4", size=1024, duration=4000, mime="video/mp4")
        mp.image.intact.secureKey = "img_v3_rich_intact"
        rich.elements.dictionary["m1"].tag = E.MEDIA
        rich.elements.dictionary["m1"].property = mp.SerializeToString()
        pview, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.POST, "content": post.SerializeToString()}),
        )
        self.assertIn("img_v3_rich_intact", str(pview["nodes"]))

        # 6) Topic root & reply videos and merged-forward videos preserve resolved poster keys.
        topic_media = U.L.entities.MediaContent(
            key="file_v3_topic", name="topic.mp4", size=8192, mime="video/mp4", duration=5000,
        )
        topic_media.image.middleWebp.urls.append(
            "https://internal-api-lark-file.feishu.cn/static-resource/v1/img_v3_topic_cover"
        )
        f = lark.Feishu(U, "feishu", lambda _: None)
        rows = f.history.render_rows("123", [{
            "id": "8801", "chatId": "123", "fromId": "3", "type": message_view.MEDIA,
            "threadId": "7701", "rootId": "8801",
            "threadMessageType": U.L.entities.Message.THREAD_ROOT_MESSAGE,
            "content": topic_media.SerializeToString(),
        }])
        self.assertEqual(rows[0]["view"]["nodes"][0]["children"][0]["key"], "img_v3_topic_cover")

        # 7) Unresolvable non-empty image logs sanitized warning without leaking filenames/URLs/keys.
        message_view._reset_cover_log_limit()
        media_unres = U.L.entities.MediaContent(
            key="file_v3_unres", name="secret_chat_name.mp4", size=1024, mime="video/mp4", duration=2000,
        )
        media_unres.image.origin.urls.append("https://example.com/private/secret_token_xyz")
        with self.assertLogs("larkx", level="WARNING") as cm:
            view_u, _ = message_view.describe(
                U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_unres.SerializeToString()}),
            )
        self.assertNotIn("children", view_u["nodes"][0])
        joined = "\n".join(cm.output)
        self.assertIn("video cover key unresolved", joined)
        self.assertNotIn("secret_chat_name", joined)
        self.assertNotIn("secret_token_xyz", joined)

    def test_video_cover_prefers_secure_keys_over_legacy_plain_keys_and_handles_edge_cases(self):
        legacy_hex = "0123456789abcdef0123"
        v3_origin = "img_v3_0218a_11111111-2222-3333-4444-555555555555"
        v3_thumb = "img_v3_0218a_66666666-7777-8888-9999-aaaaaaaaaaaa"

        # 1) Both legacy plain keys and secureKey present (standalone MediaContent shape):
        #    secureKey takes priority over top-level/variant plain keys and legacy URLs.
        self.assertEqual(message_view._image_set_key({
            "key": legacy_hex,
            "origin": {
                "key": f"origin:{legacy_hex}",
                "urls": ["https://legacy.example/origin/placeholder"],
                "secureKey": f"origin:{v3_origin}",
                "secureUrls": [f"https://cdn.example/static-resource/v1/{v3_origin}~"],
            },
            "thumbnail": {
                "key": f"thumb:{legacy_hex}",
                "secureKey": f"thumb:{v3_thumb}",
            },
        }), v3_origin)
        # Later variant's secureKey still wins over an earlier variant's plain key/urls.
        self.assertEqual(message_view._image_set_key({
            "key": legacy_hex,
            "origin": {
                "key": f"origin:{legacy_hex}",
                "urls": ["https://internal-api-lark-file.feishu.cn/static-resource/v1/img_v3_origin_url"],
            },
            "thumbnailWebp": {"secureKey": v3_thumb},
        }), v3_thumb)
        # secureKey across all variants wins over secureUrls; secureUrls still wins over plain key.
        self.assertEqual(message_view._image_set_key({
            "origin": {"secureUrls": ["https://internal-api-lark-file.feishu.cn/keys/img_v3_sec_url"]},
            "intact": {"secureKey": "img_v3_intact_sec"},
        }), "img_v3_intact_sec")
        self.assertEqual(message_view._image_set_key({
            "key": legacy_hex,
            "origin": {
                "key": f"origin:{legacy_hex}",
                "secureUrls": [f"https://cdn.example/static-resource/v1/{v3_origin}"],
            },
        }), v3_origin)

        # Standalone MediaContent protobuf carrying both legacy 20-hex key and img_v3_* secureKey.
        media_both = U.L.entities.MediaContent(
            key="file_v3_standalone_both", name="demo.mp4", size=8192, mime="video/mp4", duration=7000,
        )
        media_both.image.key = legacy_hex
        media_both.image.origin.key = f"origin:{legacy_hex}"
        media_both.image.origin.urls.append("https://legacy.example/origin/placeholder")
        media_both.image.origin.secureKey = f"origin:{v3_origin}"
        media_both.image.thumbnail.key = f"thumb:{legacy_hex}"
        media_both.image.thumbnail.secureKey = f"thumb:{v3_thumb}"
        view_both, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_both.SerializeToString()}),
        )
        self.assertEqual(view_both["nodes"][0]["children"][0]["key"], v3_origin)

        # 2) Only old/plain keys present (no secureKey/secureUrls): falls back to top-level, then variant key, then urls.
        self.assertEqual(message_view._image_set_key({
            "key": legacy_hex,
            "origin": {"key": f"origin:{legacy_hex}"},
        }), legacy_hex)
        self.assertEqual(message_view._image_set_key({
            "origin": {"urls": ["https://internal-api-lark-file.feishu.cn/static-resource/v1/img_v3_origin_url"]},
            "cover": {"key": "img_v3_cover_plain"},
        }), "img_v3_cover_plain")
        media_old_only = U.L.entities.MediaContent(
            key="file_v3_old_only", name="legacy.mp4", size=2048, mime="video/mp4", duration=4000,
        )
        media_old_only.image.key = legacy_hex
        media_old_only.image.origin.key = f"origin:{legacy_hex}"
        view_old, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_old_only.SerializeToString()}),
        )
        self.assertEqual(view_old["nodes"][0]["children"][0]["key"], legacy_hex)

        # 3) Only new secureKey present (post MediaProperty / modern standalone video): resolves cleanly.
        self.assertEqual(message_view._image_set_key({
            "origin": {"secureKey": f"origin:{v3_origin}"},
            "thumbnailWebp": {"secureKey": v3_thumb},
        }), v3_origin)
        media_new_only = U.L.entities.MediaContent(
            key="file_v3_new_only", name="modern.mp4", size=4096, mime="video/mp4", duration=5000,
        )
        media_new_only.image.origin.secureKey = f"origin:{v3_origin}"
        view_new, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_new_only.SerializeToString()}),
        )
        self.assertEqual(view_new["nodes"][0]["children"][0]["key"], v3_origin)

        # 4) Malformed IPv6 URL never raises ValueError and falls through to valid fallback or empty.
        self.assertEqual(message_view._image_set_key({
            "origin": {"urls": ["https://[bad/download/messages/1/keys/img_v3_broken"]},
            "cover": {"key": "img_v3_after_bad_url"},
        }), "img_v3_after_bad_url")
        media_bad = U.L.entities.MediaContent(
            key="file_v3_bad_url", name="safe.mp4", size=1024, mime="video/mp4", duration=2000,
        )
        media_bad.image.origin.urls.append("https://[bad/download/messages/1/keys/img_v3_broken")
        view_bad, _ = message_view.describe(
            U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_bad.SerializeToString()}),
        )
        self.assertEqual(view_bad["nodes"][0]["kind"], "video")
        self.assertNotIn("children", view_bad["nodes"][0])

        # 5) Empty image object (or unknown protobuf fields) still logs a rate-limited sanitized warning.
        message_view._reset_cover_log_limit()
        media_empty = U.L.entities.MediaContent(
            key="file_v3_empty_img", name="private_video_title.mp4", size=2048, mime="video/mp4", duration=5000,
        )
        with self.assertLogs("larkx", level="WARNING") as cm:
            for _ in range(3):
                view_e, _ = message_view.describe(
                    U, message_view.decode(U, {"type": message_view.MEDIA, "content": media_empty.SerializeToString()}),
                )
                self.assertNotIn("children", view_e["nodes"][0])
        self.assertEqual(len(cm.output), 1)
        self.assertIn("image_fields=empty", cm.output[0])
        self.assertNotIn("private_video_title", cm.output[0])
        self.assertNotIn("file_v3_empty_img", cm.output[0])


if __name__ == "__main__":
    unittest.main()
