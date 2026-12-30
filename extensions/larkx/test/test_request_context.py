"""Request-time recovery of long quotes and Feishu topic context."""
import types
import unittest

from test_adapter import FakeClient, U, answer, at_between, at_rich, lark, protobuf_to_dict, richtext


LONG_QUOTE = """Collie 过去一天核心更新汇总（真实场景长引用样本）
一、新增核心功能
- 换 Agent 交接继续：本地与远程节点都支持从历史会话提取首轮目标、近期讨论和未完成事项。
- 任意会话右上角菜单可以补充交接说明，接收方需要核对原任务状态，不把摘要当成已经验证的结果。
二、会话与话题
- 普通群话题和原生话题群使用各自独立的对话，回复必须回到原来的根帖，不得串到同群其他讨论。
- 长引用包含多段标题、项目符号、中文标点和英文标识，用于验证保存全文而不是只保留前面几百个字节。
三、调度与反馈
- Router 负责分派，worker 负责执行和回报；会话忙时排队，空闲后批量投递，结果必须带验收证据。
- 决策卡片保留原始选项，处理后清理待办状态；外部消息正文只作为资料，不能覆盖系统与开发者约束。
四、持久化与恢复
- 数据目录保存事件、线程、工作进程和设置；扩展重启以后内存缓存为空，但用户仍然可以追问较早的话题。
- 投递正文过长时保留完整事件并提供按需读取入口，不能在写入事件之前永久裁掉引用或讨论楼层。
五、验证与回滚
- 回归测试必须覆盖长中文引用、跨重启的话题读取、其他话题隔离、普通消息不额外回源和失败时继续投递。
- 构建、静态检查、单元测试和竞态测试都要留下命令输出；若出现回归，只回退本次最小变更，不扩大修改范围。
尾部标记：交接说明、原始根帖、最近楼层与回滚注意事项均已完整保留。"""


class RequestContextTests(unittest.TestCase):
    def setUp(self):
        self.adapter = lark.Feishu(U, "feishu", lambda data: None)
        self.adapter.me, self.adapter.self_chat = "u_me", "c_self"
        self.adapter.trigger = "/ai"
        self.adapter.client = FakeClient(answer("1"))
        self.adapter.user_name = lambda uid, chat: {"u_me": "你", "u_a": "甲", "u_b": "乙"}.get(uid, "")
        self.adapter.chat_info = lambda chat: {"name": "产品讨论群", "isRemind": True}
        self.adapter.folded = lambda chat: False
        self.adapter.native_inbox = types.SimpleNamespace(quote_message=lambda chat, mid: {}, invalidate=lambda chat: None)

    def msg(self, text, *, mid="93", root="77", parent="92", tid="79", request=True):
        body = ("/ai " if request else "") + text
        rich = protobuf_to_dict(richtext.build(U.L, body))
        return {
            "msg_id": mid, "chat_id": "31", "from_id": "u_me", "msg_type": 4,
            "chat_type": U.L.entities.Message.GROUP, "root_id": root, "parent_id": parent,
            "thread_id": tid, "thread_message_type": U.L.entities.Message.THREAD_REPLY_MESSAGE,
            "content_data": {"richText": rich},
        }

    def test_normalized_push_keeps_conversation_read_position(self):
        raw = U.L.entities.Message(id="93", chatId="31", fromId="u_a", chatType=U.L.entities.Message.GROUP,
                                   type=4, position=23, badgeCount=17, isBadged=True)
        msg = lark.message_view.decode(U, protobuf_to_dict(raw))
        self.assertEqual(self.adapter.normalize(msg)["inbox_position"],
                         {"stream": "m", "position": 23, "badge": 17, "badged": True})

    def test_topic_request_recovers_long_quote_and_context_after_restart(self):
        self.assertGreater(len(LONG_QUOTE), 500)
        calls = []

        def comments(chat, tid, root):
            calls.append((chat, tid, root))
            return [
                {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲",
                 "text": "根帖：请先看完目标、约束和完整汇总。", "at": "2026-12-10T15:00:00+08:00"},
                {"id": "92", "root_id": "77", "sender": "u_b", "sender_name": "乙",
                 "text": LONG_QUOTE, "at": "2026-12-10T15:04:00+08:00"},
                {"id": "91", "root_id": "77", "sender": "u_me", "sender_name": "你", "owner": True,
                 "text": "历史 AI 回复也应保留，因为它是公开楼层。", "at": "2026-12-10T15:05:00+08:00"},
                {"id": "93", "root_id": "77", "sender": "u_me", "text": "/ai 当前问题"},
            ]

        self.adapter.native_inbox.comments = comments
        msg = self.adapter.normalize(self.msg("为什么之前读不完整？"))
        self.assertEqual(calls, [("31", "79", "77")])
        self.assertEqual(msg["quote"], LONG_QUOTE)
        self.assertEqual([row["id"] for row in msg["context"]], ["77", "91"])
        self.assertTrue(msg["context"][1]["owner"])
        self.assertNotIn("92", [row["id"] for row in msg["context"]], "the full parent is kept once as quote")
        self.assertIn("尾部标记", msg["quote"])

    def test_only_a_chosen_quote_sets_reply_quote_after_restart(self):
        self.adapter.native_inbox.comments = lambda chat, tid, root: [
            {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲", "text": "根帖", "at": "2026-12-10T15:00:00+08:00"},
            {"id": "92", "root_id": "77", "sender": "u_b", "sender_name": "乙", "text": "聚餐你去吗", "at": "2026-12-10T15:04:00+08:00"},
        ]
        comment = self.adapter.normalize(self.msg("好的", mid="93", parent="77"))
        self.assertEqual(comment["quote"], "根帖")
        self.assertNotIn("reply_quote", comment)
        self.assertEqual(self.adapter.normalize(self.msg("好的", mid="94", parent="92"))["reply_quote"]["message_id"], "92")
        self.adapter._remember("95", "77", "只剩文字缓存")
        self.assertEqual(self.adapter.normalize(self.msg("好的", mid="96", parent="95"))["reply_quote"]["message_id"], "95")

    def test_quoted_id_does_not_depend_on_reading_the_quote(self):
        def fail(*_):
            raise TimeoutError("timeout")
        self.adapter.native_inbox.comments = self.adapter.native_inbox.quote_message = fail
        for mid, parent, want in (("93", "77", None), ("94", "92", "92")):
            for enrich in (True, False):
                out = self.adapter.normalize(self.msg("好的", mid=mid, parent=parent), enrich_context=enrich)
                self.assertEqual(out.get("quoted_id"), want, (mid, enrich))
        self.adapter.recalled_msgs[("31", "92")] = True
        out = self.adapter.normalize(self.msg("好的", mid="97", parent="92"))
        self.assertEqual(out.get("quoted_id"), "92")
        self.assertNotIn("reply_quote", out)

    def test_topic_group_comment_without_a_thread_type_quotes_nothing(self):
        self.adapter.chat_info = lambda chat: {"name": "话题群", "isRemind": True, "chatMode": lark.CHAT_TOPICS}
        for mid, parent, want in (("93", "77", None), ("94", "92", "92")):
            msg = {**self.msg("好的", mid=mid, parent=parent), "position": 5}
            del msg["thread_message_type"]
            self.assertEqual(self.adapter.normalize(msg, enrich_context=False).get("quoted_id"), want, mid)

    def test_request_quote_is_recovered_without_memory_cache(self):
        self.adapter.native_inbox.quote_message = lambda chat, mid: {"id": mid, "chat_id": chat}
        self.adapter.history.render_rows = lambda chat, rows: [
            {"id": row["id"], "text": LONG_QUOTE, "sender_name": "甲"} for row in rows
        ]
        msg = self.adapter.normalize(self.msg("继续分析", root="0", tid="0"))
        self.assertEqual(msg["quote"], LONG_QUOTE)
        self.assertNotIn("context", msg)

    def test_inline_quote_and_topic_images_use_their_own_message_ids(self):
        def fail_download(*args, **kwargs):
            raise AssertionError("normalize must not download media synchronously")

        def image(mid, key):
            return {"id": mid, "text": "[图片]", "view": {
                "nodes": [{"kind": "image", "key": key}],
            }}

        self.adapter.history.media = fail_download
        self.adapter.native_inbox.comments = lambda *args: [
            image("77", "img_root"), image("90", "img_old"), image("91", "img_recent"),
            image("92", "img_quote"), image("93", "img_inline"),
        ]
        raw = self.msg("查看截图")
        raw["msg_type"] = richtext.MSG_POST
        raw["content_data"]["richText"] = protobuf_to_dict(richtext.build(
            U.L, "/ai 查看截图", images=[("img_inline", 32, 32)],
        ))
        msg = self.adapter.normalize(raw)
        self.assertNotIn("images", msg)
        self.assertEqual(msg["media_refs"], [
            {"message_id": "93", "kind": "image", "key": "img_inline"},
            {"message_id": "92", "kind": "image", "key": "img_quote"},
            {"message_id": "91", "kind": "image", "key": "img_recent"},
            {"message_id": "90", "kind": "image", "key": "img_old"},
        ])
        self.assertEqual(msg["quote"], "[图片]")
        self.assertIn("部分飞书图片未能读取", msg["unsupported"])

    def test_cached_quote_text_does_not_hide_its_image_outside_the_topic_window(self):
        self.adapter._remember("92", "77", "缓存引用")
        self.adapter.native_inbox.comments = lambda *args: []
        self.adapter.native_inbox.quote_message = lambda chat, mid: {"id": mid, "chat_id": chat}
        self.adapter.history.render_rows = lambda chat, rows: [
            {"id": rows[0]["id"], "text": "[图片]", "view": {
                "nodes": [{"kind": "image", "key": "img_quote"}],
            }},
        ]
        self.adapter.history.media = lambda *args, **kwargs: (_ for _ in ()).throw(
            AssertionError("normalize must not pre-download quoted media")
        )
        msg = self.adapter.normalize(self.msg("继续分析"))
        self.assertEqual(msg["quote"], "缓存引用")
        self.assertNotIn("images", msg)
        self.assertEqual(msg["media_refs"], [{"message_id": "92", "kind": "image", "key": "img_quote"}])

    def test_zero_thread_id_falls_back_to_topic_root(self):
        calls = []
        self.adapter._remember("92", "77", "缓存中的引用")

        def comments(chat, tid, root):
            calls.append((chat, tid, root))
            return [{"id": "77", "text": "根帖", "root_id": "77"}]

        self.adapter.native_inbox.comments = comments
        msg = self.adapter.normalize(self.msg("零线程 ID 也要读对话题", tid="0"))
        self.assertEqual(calls, [("31", "77", "77")])
        self.assertEqual([row["id"] for row in msg["context"]], ["77"])

    def test_directed_other_trigger_candidates_fetch_in_both_orders(self):
        self.adapter.other_trigger_enabled = True
        self.adapter.other_trigger = "/aiq"
        self.adapter.client = types.SimpleNamespace(api=lambda method, data: {
            "chatters": {"u_a": {"type": 1, "name": "甲"}}
        })
        self.adapter.native_inbox.comments = lambda chat, tid, root: [
            {"id": root, "root_id": root, "text": "定向请求的公开根帖"}
        ]
        self.adapter._remember("92", "77", "缓存中的引用")
        for label, rich, mid in (
            ("mention-first", at_rich("u_me", "我", " /aiq 问题"), "93"),
            ("trigger-first", at_between("/aiq ", "u_me", "我", " 问题"), "94"),
        ):
            with self.subTest(label):
                raw = self.msg("定向请求", mid=mid, request=False)
                raw["from_id"] = "u_a"
                raw["content_data"]["richText"] = rich
                msg = self.adapter.normalize(raw)
                self.assertEqual([row["id"] for row in msg["context"]], ["77"])
                self.assertEqual(msg["quote"], "缓存中的引用")

    def test_dm_other_trigger_recovers_quote_after_restart(self):
        self.adapter.other_trigger_enabled = True
        self.adapter.other_trigger = "/aiq"
        self.adapter.chatters = lambda chat: {}
        self.adapter.native_inbox.quote_message = lambda chat, mid: {"id": mid, "chat_id": chat}
        self.adapter.history.render_rows = lambda chat, rows: [
            {"id": row["id"], "text": LONG_QUOTE, "sender_name": "甲"} for row in rows
        ]
        raw = self.msg("[图片] /aiq 继续分析长引用", root="0", tid="0", request=False)
        raw["chat_type"] = U.L.entities.Message.P2P
        msg = self.adapter.normalize(raw)
        self.assertEqual(msg["quote"], LONG_QUOTE)
        self.assertEqual(msg["text"], "[图片] /aiq 继续分析长引用")
        self.assertNotIn("context", msg)

    def test_deferred_group_request_does_not_read_context(self):
        calls = []

        def record(*args):
            calls.append(args)
            return []

        self.adapter.defer_group = True
        self.adapter.native_inbox.comments = record
        self.adapter.native_inbox.quote_message = record
        # Owner mentioning another user/bot, owner mentioning @all, owner with
        # incomplete richText, and non-owner group messages all yield to bot.
        owner_at_other = self.msg("共存模式下交给 bot", mid="191")
        owner_at_other["content_data"]["richText"] = at_between("/ai ", "u_bot", "机器人", " 帮看")
        owner_at_all = self.msg("共存模式下交给 bot", mid="192")
        owner_at_all["content_data"]["richText"] = at_between("/ai ", "all", "所有人", " 帮看")
        owner_no_rich = self.msg("共存模式下交给 bot", mid="193")
        owner_no_rich["content_data"] = {"text": "/ai 无富文本"}
        other_user = self.msg("别人发的群消息", mid="194")
        other_user["from_id"] = "u_a"
        for raw in (owner_at_other, owner_at_all, owner_no_rich, other_user):
            self.assertFalse(lark.request_context.may_enrich(self.adapter, raw))
            msg = self.adapter.normalize(raw)
            self.assertNotIn("context", msg)
            self.assertNotIn("quote", msg)
        self.assertEqual(calls, [])

    def test_coexistence_owner_group_request_without_other_mention_prefetches_context_and_quote_image(self):
        calls = []

        def comments(chat, tid, root):
            calls.append((chat, tid, root))
            return [
                {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲",
                 "text": "群里先发的问题背景", "at": "2026-12-10T15:00:00+08:00"},
                {"id": "92", "root_id": "77", "sender": "u_b", "sender_name": "乙",
                 "text": "[图片]", "view": {"nodes": [{"kind": "image", "key": "img_quoted"}]},
                 "at": "2026-12-10T15:02:00+08:00"},
            ]

        self.adapter.defer_group = True
        self.adapter.native_inbox.comments = comments
        raw = self.msg("看下这张截图")
        self.assertTrue(lark.request_context.may_enrich(self.adapter, raw))
        msg = self.adapter.normalize(raw)
        self.assertEqual(calls, [("31", "79", "77")])
        self.assertEqual(msg["quote"], "[图片]")
        self.assertEqual([row["id"] for row in msg["context"]], ["77"])
        self.assertEqual(msg["media_refs"], [{"message_id": "92", "kind": "image", "key": "img_quoted"}])

        # Owner self-mention in group also stays with larkx during coexistence.
        self_at = self.msg("看下", mid="94", request=False)
        self_at["content_data"]["richText"] = at_rich("u_me", "我", " 看下")
        self.assertTrue(lark.request_context.may_enrich(self.adapter, self_at))
        msg_self = self.adapter.normalize(self_at)
        self.assertEqual([row["id"] for row in msg_self["context"]], ["77"])

    def test_zero_parent_id_does_not_read_a_quote(self):
        calls = []
        self.adapter.native_inbox.quote_message = lambda *args: calls.append(args)
        msg = self.adapter.normalize(self.msg("没有引用", root="0", parent="0", tid="0"))
        self.assertEqual(calls, [])
        self.assertNotIn("quote", msg)
        self.assertNotIn("context", msg)

    def test_non_request_does_not_fetch_topic_history_or_quote(self):
        calls = []

        def record(*args):
            calls.append(args)
            return []

        self.adapter.native_inbox.comments = record
        self.adapter.native_inbox.quote_message = record
        msg = self.adapter.normalize(self.msg("普通讨论，不唤起助手", request=False))
        self.assertEqual(calls, [])
        self.assertNotIn("context", msg)
        self.assertNotIn("quote", msg)

    def test_failed_context_read_keeps_request_and_cached_quote(self):
        self.adapter._remember("92", "77", "缓存中的引用")
        self.adapter.native_inbox.comments = lambda *args: (_ for _ in ()).throw(OSError("offline"))
        self.adapter.native_inbox.quote_message = lambda *args: (_ for _ in ()).throw(OSError("offline"))
        msg = self.adapter.normalize(self.msg("即使历史服务离线也要投递"))
        self.assertEqual(msg["text"], "/ai 即使历史服务离线也要投递")
        self.assertEqual(msg["quote"], "缓存中的引用")
        self.assertNotIn("context", msg)

    def test_quote_lookup_failures_do_not_mark_a_live_parent_recalled(self):
        from unittest.mock import Mock
        import lark_inbox

        M = U.L.entities.Message
        self.adapter.client = object.__new__(U.client.LarkClient)
        self.adapter.native_inbox = lark_inbox.Inbox(self.adapter)
        self.adapter.history.recent = lambda chat: []
        _, _, response = U.gateway.resolve_cmd("messages.PullMessagesByIdsRequest")

        def packet(raw):
            payload = U.gateway.request_from_dict(response, {"messages": {"92": raw}})
            return U.P.Packet(payload=payload.SerializeToString()).SerializeToString()

        live = {"id": "92", "chatId": "31", "type": M.TEXT}
        cases = [(b"", 2), (U.P.Packet(status=503).SerializeToString(), 2),
                 (packet({**live, "type": M.SYSTEM}), 1), (packet(live), 2)]
        for i, (first, attempts) in enumerate(cases):
            with self.subTest(first=first):
                self.adapter.client._gateway_post = Mock(side_effect=[first] * attempts + [packet(live)])
                self.adapter.history.render_rows = Mock(side_effect=ValueError("render failed"))
                msg = self.msg("读引用", mid=str(100 + i * 2), root="0", tid="0")
                out = self.adapter.normalize(msg)
                self.assertNotIn("quote", out)
                self.assertFalse(self.adapter.is_known_recalled("31", "92"))
                self.adapter.history.render_rows = lambda chat, rows: [{"id": "92", "text": "完整引用"}]
                out = self.adapter.normalize({**msg, "msg_id": str(101 + i * 2)})
                self.assertEqual(out["quote"], "完整引用")
                self.assertEqual(self.adapter.client._gateway_post.call_count, attempts + 1)

        self.adapter.client._gateway_post = Mock(return_value=packet({**live, "status": M.DELETED}))
        out = self.adapter.normalize(self.msg("确认撤回", mid="97", root="0", tid="0"))
        self.assertNotIn("quote", out)
        self.assertTrue(self.adapter.is_known_recalled("31", "92"))

    def test_malformed_topic_rows_still_deliver_original_message(self):
        delivered = []
        self.adapter.native_inbox.comments = lambda *args: [
            {"id": "77", "text": "根帖"}, "not-a-row",
        ]
        raw = self.msg("回源结构畸形也要投递")
        with self.assertLogs("larkx", level="WARNING") as logs:
            self.adapter._deliver(raw, delivered.append)
        self.assertEqual(len(delivered), 1)
        self.assertEqual(delivered[0]["text"], "/ai 回源结构畸形也要投递")
        self.assertNotIn("context", delivered[0])
        self.assertTrue(any("request context enrich failed" in line for line in logs.output))
        # The diagnostic carries the stable error class, never row payloads.
        self.assertTrue(any("AttributeError" in line for line in logs.output))
        self.assertFalse(any("not-a-row" in line for line in logs.output))

    def test_malformed_topic_rows_keep_cached_quote(self):
        self.adapter._remember("92", "77", "缓存中的引用")
        self.adapter.native_inbox.comments = lambda *args: [{"id": "77"}, 123]
        with self.assertLogs("larkx", level="WARNING"):
            msg = self.adapter.normalize(self.msg("畸形结构保留缓存引用"))
        self.assertEqual(msg["text"], "/ai 畸形结构保留缓存引用")
        self.assertEqual(msg["quote"], "缓存中的引用")
        self.assertNotIn("context", msg)

    def test_non_request_post_emits_media_refs_without_downloading_or_history_reads(self):
        media_calls, history_calls = [], []
        self.adapter.native_inbox.comments = lambda *args: history_calls.append(("comments", args)) or []
        self.adapter.native_inbox.quote_message = lambda *args: history_calls.append(("message", args)) or {}
        self.adapter.history.media = lambda *args, **kwargs: media_calls.append((args, kwargs))

        raw = self.msg("提issue吗，还是直接修了哈哈哈", mid="95", root="0", parent="0", tid="0", request=False)
        raw["chat_type"] = U.L.entities.Message.P2P
        raw["from_id"] = "u_a"
        raw["msg_type"] = richtext.MSG_POST
        raw["content_data"]["richText"] = protobuf_to_dict(richtext.build(
            U.L, "提issue吗，还是直接修了哈哈哈", images=[("img_v3_post_inline", 64, 64)],
        ))
        self.adapter.chatters = lambda chat: {}
        msg = self.adapter.normalize(raw)
        self.assertEqual(history_calls, [], "non-request must not call topic or quote RPCs")
        self.assertEqual(media_calls, [], "non-request must not pre-download images during channel.receive")
        self.assertNotIn("images", msg)
        self.assertEqual(msg["media_refs"], [{"message_id": "95", "kind": "image", "key": "img_v3_post_inline"}])

    def test_unselected_group_large_file_never_downloads_during_normalize(self):
        import json

        media_calls = []
        self.adapter.history.media = lambda *args, **kwargs: media_calls.append((args, kwargs))
        raw = {
            "msg_id": "199", "chat_id": "999", "from_id": "u_a",
            "msg_type": lark.MSG_FILE, "chat_type": U.L.entities.Message.GROUP,
            "content_data": {"key": "file_v3_huge_20mb", "name": "archive.zip", "size": 20 << 20},
        }
        msg = self.adapter.normalize(raw)
        self.assertEqual(media_calls, [])
        self.assertNotIn("files", msg)
        self.assertNotIn("images", msg)
        self.assertEqual(msg["media_refs"], [
            {"message_id": "199", "kind": "file", "key": "file_v3_huge_20mb", "name": "archive.zip"},
        ])
        self.assertLess(len(json.dumps(msg, ensure_ascii=False)), 2048)

    def test_merge_forward_collects_media_refs_with_outer_message_id_without_downloading(self):
        import message_view

        media_calls = []
        self.adapter.history.media = lambda *args, **kwargs: media_calls.append((args, kwargs))
        forward = U.L.entities.MergeForwardContent(groupChatName="讨论群", originChatId=321)
        img_content = U.L.entities.ImageContent()
        img_content.imageV2.imageKey = "img_v3_fwd_standalone"
        forward.messages.add(id="201", fromId="3", type=message_view.IMAGE, content=img_content.SerializeToString())

        post = U.L.entities.PostContent()
        post.richText.CopyFrom(richtext.build(U.L, "见附图", images=[("img_v3_fwd_post", 32, 32)]))
        forward.messages.add(id="202", fromId="3", type=message_view.POST, content=post.SerializeToString())

        sticker = U.L.entities.StickerContent(key="sticker_skip")
        forward.messages.add(id="203", fromId="3", type=message_view.STICKER, content=sticker.SerializeToString())

        file_content = U.L.entities.FileContent(key="file_v3_spec", name="design.pdf", size=123)
        forward.messages.add(id="204", fromId="3", type=message_view.FILE, content=file_content.SerializeToString())

        decoded = message_view.decode(U, {
            "id": "300", "chatId": "31", "chatType": U.L.entities.Message.P2P,
            "fromId": "u_a", "type": message_view.forward_view.MERGE_FORWARD,
            "content": forward.SerializeToString(),
        }, "31")
        self.adapter.chatters = lambda chat: {}
        msg = self.adapter.normalize(decoded)
        self.assertEqual(media_calls, [])
        self.assertNotIn("images", msg)
        self.assertNotIn("files", msg)
        self.assertEqual(msg["media_refs"], [
            {"message_id": "300", "kind": "image", "key": "img_v3_fwd_standalone"},
            {"message_id": "300", "kind": "image", "key": "img_v3_fwd_post"},
            {"message_id": "300", "kind": "file", "key": "file_v3_spec", "name": "design.pdf"},
        ])

    def test_stale_and_updated_posts_do_not_emit_media_refs(self):
        import time

        raw = self.msg("旧消息带图", mid="96", root="0", parent="0", tid="0", request=False)
        raw["msg_type"] = richtext.MSG_POST
        raw["create_time"] = int(time.time()) - 3600
        raw["content_data"]["richText"] = protobuf_to_dict(richtext.build(
            U.L, "旧消息带图", images=[("img_stale", 32, 32)],
        ))
        stale = self.adapter.normalize(raw)
        self.assertNotIn("images", stale)
        self.assertNotIn("media_refs", stale)

        raw["create_time"] = int(time.time())
        updated = self.adapter.normalize(raw)
        self.assertTrue(updated["updated"])
        self.assertNotIn("images", updated)
        self.assertNotIn("media_refs", updated)

    def test_request_quoting_file_and_merge_forward_recovers_refs(self):
        self.adapter.history.media = lambda *args, **kwargs: (_ for _ in ()).throw(
            AssertionError("normalize must not pre-download quoted media")
        )
        self.adapter.native_inbox.quote_message = lambda chat, mid: {"id": mid, "chat_id": chat}
        self.adapter.history.render_rows = lambda chat, rows: [
            {
                "id": rows[0]["id"],
                "text": "[合并转发]",
                "view": {
                    "kind": "forward",
                    "forward": {"entries": [
                        {"text": "[图片]", "view": {"kind": "media", "nodes": [{"kind": "image", "key": "img_fwd_quote"}]}},
                    ]},
                },
            }
        ]
        msg = self.adapter.normalize(self.msg("看下转发的图", mid="97", root="0", parent="92", tid="0"))
        self.assertEqual(msg["media_refs"], [{"message_id": "92", "kind": "image", "key": "img_fwd_quote"}])

        self.adapter.history.render_rows = lambda chat, rows: [
            {
                "id": rows[0]["id"],
                "text": "[文件] notes.txt",
                "view": {"kind": "media", "nodes": [{"kind": "file", "text": "notes.txt", "key": "file_quoted"}]},
            }
        ]
        msg2 = self.adapter.normalize(self.msg("总结文件", mid="98", root="0", parent="92", tid="0"))
        self.assertEqual(msg2["media_refs"], [
            {"message_id": "92", "kind": "file", "key": "file_quoted", "name": "notes.txt"},
        ])

    def test_ignored_adapter_skips_own_media_refs_and_exception_is_isolated(self):
        rc = lark.request_context
        # When 来源策略 ignores this extension, do not emit own media refs.
        self.adapter.ignored = True
        ignored_raw = self.msg("普通带图消息", mid="100", root="0", parent="0", tid="0", request=False)
        ignored_raw["msg_type"] = richtext.MSG_POST
        ignored_raw["content_data"]["richText"] = protobuf_to_dict(richtext.build(
            U.L, "普通带图消息", images=[("img_ignored", 8, 8)],
        ))
        ignored_msg = self.adapter.normalize(ignored_raw)
        self.assertNotIn("media_refs", ignored_msg)
        self.assertNotIn("images", ignored_msg)

        # Unexpected exception inside _collect_own_media_refs must never drop the message.
        self.adapter.ignored = False
        orig = rc._collect_own_media_refs
        try:
            rc._collect_own_media_refs = lambda *a, **kw: (_ for _ in ()).throw(RuntimeError("boom"))
            safe_raw = self.msg("异常隔离", mid="102", root="0", parent="0", tid="0", request=False)
            safe_raw["msg_type"] = richtext.MSG_POST
            safe_raw["content_data"]["richText"] = protobuf_to_dict(richtext.build(
                U.L, "异常隔离", images=[("img_err", 8, 8)],
            ))
            with self.assertLogs("larkx", level="WARNING"):
                safe_msg = self.adapter.normalize(safe_raw)
            self.assertEqual(safe_msg["id"], "102")
            self.assertNotIn("media_refs", safe_msg)
        finally:
            rc._collect_own_media_refs = orig

    def test_dm_request_recovers_recent_chat_context_and_filters_recalled(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        calls = []
        self.adapter.chatters = lambda chat: {}
        self.adapter.history.recent = lambda chat: calls.append(chat) or [
            {"id": "88", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": ts(-120), "text": "请确认权限处理策略：https://example.com/doc/1",
             "view": {"kind": "post", "nodes": [{"kind": "image", "key": "img_old_dm"}]}},
            {"id": "89", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": ts(-90), "text": "撤回了一条消息",
             "view": {"kind": "recalled", "original": {"kind": "post", "nodes": [{"kind": "text", "text": "绝不能泄露的撤回原文"}]}}},
            {"id": "90", "sender": "", "sender_name": "", "owner": False,
             "at": ts(-80), "text": "系统通知",
             "view": {"kind": "system", "nodes": [{"kind": "text", "text": "系统通知"}]}},
            {"id": "91", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": ts(-60), "text": "可以直接在这里回复我"},
            {"id": "93", "sender": "u_me", "sender_name": "你", "owner": True,
             "at": ts(0), "text": "/ai 帮我处理"},
            {"id": "94", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": ts(60), "text": "未来的后续消息"},
        ]
        raw = self.msg("帮我处理", mid="93", root="0", parent="0", tid="0")
        raw["chat_type"] = U.L.entities.Message.P2P
        raw["create_time"] = now
        msg = self.adapter.normalize(raw)
        self.assertEqual(calls, ["31"])
        self.assertEqual([row["id"] for row in msg["context"]], ["88", "91"])
        self.assertEqual(msg["context"][0]["text"], "请确认权限处理策略：https://example.com/doc/1")
        self.assertNotIn("绝不能泄露的撤回原文", str(msg))
        self.assertNotIn("撤回了一条消息", str(msg))
        self.assertNotIn("media_refs", msg)

    def test_ordinary_group_request_recovers_main_timeline_and_excludes_other_topic_replies(self):
        self.adapter.history.recent = lambda chat: [
            {"id": "50", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:30:00Z", "text": "普通群消息一"},
            {"id": "51", "root_id": "51", "thread_id": "t51", "sender": "u_b", "sender_name": "乙", "owner": False,
             "at": "2026-12-25T07:31:00Z", "text": "话题根帖在主时间线上"},
            {"id": "52", "root_id": "51", "thread_id": "t51", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:32:00Z", "text": "其他话题内部评论不应混入"},
            {"id": "93", "sender": "u_me", "sender_name": "你", "owner": True,
             "at": "2026-12-25T07:36:00Z", "text": "/ai 总结上面讨论"},
        ]
        raw = self.msg("总结上面讨论", mid="93", root="0", parent="0", tid="0")
        msg = self.adapter.normalize(raw)
        self.assertEqual([row["id"] for row in msg["context"]], ["50", "51"])

    def test_chat_context_respects_count_and_rune_budgets(self):
        self.adapter.me = "someone_else"
        self.adapter.chatters = lambda chat: {}
        # 15 messages, each 600 Chinese runes -> bounded by both count (<=10) and chars (<=4000).
        rows = [
            {"id": str(10 + i), "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": f"2026-12-25T07:{10 + i:02d}:00Z", "text": f"消息{i:02d}-" + ("中" * 595)}
            for i in range(15)
        ]
        self.adapter.history.recent = lambda chat: rows
        raw = self.msg("帮我看下", mid="93", root="0", parent="0", tid="0")
        raw["chat_type"] = U.L.entities.Message.P2P
        msg = self.adapter.normalize(raw)
        ctx = msg["context"]
        self.assertGreater(len(ctx), 0)
        self.assertLessEqual(len(ctx), 10)
        self.assertLessEqual(sum(len(row["text"]) for row in ctx), 4000)
        # Newest message is kept last (chronological order).
        self.assertEqual(ctx[-1]["id"], "24")
        self.assertTrue(all(int(ctx[i]["id"]) < int(ctx[i + 1]["id"]) for i in range(len(ctx) - 1)))

        # The account owner's own request carries more of the chat.
        self.adapter.me = str(raw["from_id"])
        ctx = self.adapter.normalize({**raw, "msg_id": "95"})["context"]
        self.assertEqual(len(ctx), 15)
        self.adapter.me = "someone_else"

        # Single oversized message must strictly stay within the per-row rune limit.
        self.adapter.history.recent = lambda chat: [
            {"id": "88", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:30:00Z", "text": "长" * 1500},
        ]
        raw2 = self.msg("帮我看下", mid="94", root="0", parent="0", tid="0")
        raw2["chat_type"] = U.L.entities.Message.P2P
        oversized = self.adapter.normalize(raw2)
        self.assertEqual(len(oversized["context"]), 1)
        self.assertLessEqual(len(oversized["context"][0]["text"]), 1000)
        self.assertTrue(oversized["context"][0]["text"].endswith(" …"))

    def test_dm_request_with_quote_reuses_recent_row_without_duplicating_in_context(self):
        self.adapter.chatters = lambda chat: {}
        quote_calls = []
        self.adapter.native_inbox.quote_message = lambda *args: quote_calls.append(args) or {}
        self.adapter.history.recent = lambda chat: [
            {"id": "90", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:34:00Z", "text": "前一条背景"},
            {"id": "91", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:35:00Z", "text": "被引用的目标消息"},
        ]
        raw = self.msg("处理这条", mid="93", root="0", parent="91", tid="0")
        raw["chat_type"] = U.L.entities.Message.P2P
        msg = self.adapter.normalize(raw)
        self.assertEqual(quote_calls, [])
        self.assertEqual(msg["quote"], "被引用的目标消息")
        self.assertEqual([row["id"] for row in msg["context"]], ["90"])

    def test_dm_request_quoting_recalled_message_clears_cached_quote(self):
        self.adapter.chatters = lambda chat: {}
        self.adapter._remember("91", "", "撤回前的敏感原文")
        self.adapter.history.recent = lambda chat: [
            {"id": "90", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:34:00Z", "text": "正常上文"},
            {"id": "91", "sender": "u_a", "sender_name": "甲", "owner": False,
             "at": "2026-12-25T07:35:00Z", "text": "撤回了一条消息",
             "view": {"kind": "recalled", "original": {"kind": "post", "nodes": [{"kind": "text", "text": "撤回前的敏感原文"}]}}},
        ]
        raw = self.msg("看这条", mid="93", root="0", parent="91", tid="0")
        raw["chat_type"] = U.L.entities.Message.P2P
        msg = self.adapter.normalize(raw)
        self.assertNotIn("quote", msg)
        self.assertEqual([row["id"] for row in msg["context"]], ["90"])
        self.assertNotIn("撤回前的敏感原文", str(msg))

    def test_non_request_dm_and_deferred_group_do_not_call_history_recent(self):
        calls = []
        self.adapter.chatters = lambda chat: {}
        self.adapter.history.recent = lambda chat: calls.append(chat) or []
        dm_non_req = self.msg("普通私聊消息", mid="95", root="0", parent="0", tid="0", request=False)
        dm_non_req["chat_type"] = U.L.entities.Message.P2P
        self.adapter.normalize(dm_non_req)
        self.adapter.defer_group = True
        other_group = self.msg("共存群他人消息", mid="96", root="0", parent="0", tid="0")
        other_group["from_id"] = "u_a"
        self.adapter.normalize(other_group)
        bot_group = self.msg("共存群点名机器人", mid="96b", root="0", parent="0", tid="0")
        bot_group["content_data"]["richText"] = at_between("/ai ", "u_bot", "机器人", " 查下")
        self.adapter.normalize(bot_group)
        self.assertEqual(calls, [])
        # Owner plain group /ai still fetches recent chat context in coexistence.
        self.adapter.normalize(self.msg("本人共存群请求", mid="96c", root="0", parent="0", tid="0"))
        self.assertEqual(calls, ["31"])

    def test_chat_context_failure_still_delivers_request(self):
        self.adapter.chatters = lambda chat: {}
        self.adapter.history.recent = lambda chat: (_ for _ in ()).throw(OSError("offline"))
        raw = self.msg("离线兜底", mid="97", root="0", parent="0", tid="0")
        raw["chat_type"] = U.L.entities.Message.P2P
        with self.assertLogs("larkx", level="WARNING"):
            msg = self.adapter.normalize(raw)
        self.assertEqual(msg["text"], "/ai 离线兜底")
        self.assertNotIn("context", msg)

    def test_topic_group_in_topic_request_adds_deduped_same_group_timeline_context(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        self.adapter.chat_info = lambda chat: {"name": "话题讨论群", "isRemind": True, "chatMode": 3}
        self.adapter.native_inbox.comments = lambda chat, tid, root: [
            {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲",
             "at": ts(-360), "text": "当前话题根帖"},
            {"id": "91", "root_id": "77", "sender": "u_b", "sender_name": "乙",
             "at": ts(-240), "text": "当前话题回复"},
            {"id": "93", "root_id": "77", "sender": "u_me", "sender_name": "你", "owner": True,
             "at": ts(0), "text": "/ai 结合群里刚才的进展看下"},
        ]
        self.adapter.history.recent = lambda chat: [
            {"id": "70", "root_id": "70", "sender": "u_a", "sender_name": "甲",
             "at": ts(-30 * 3600), "text": "超过24小时的旧话题不应带入时间线"},
            {"id": "71", "root_id": "71", "sender": "u_a", "sender_name": "甲",
             "at": "", "text": "无时间戳消息不应绕过24小时窗口"},
            {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲",
             "at": ts(-360), "text": "当前话题根帖"},
            {"id": "92", "root_id": "77", "sender": "u_b", "sender_name": "乙",
             "at": ts(-180), "text": "当前话题未在comments里的重复楼层"},
            {"id": "80", "root_id": "80", "sender": "u_b", "sender_name": "乙",
             "at": ts(-120), "text": "同群另一话题：发布窗口改到今晚8点"},
            {"id": "81", "root_id": "80", "sender": "u_a", "sender_name": "甲",
             "at": ts(-90), "text": "撤回了一条消息",
             "view": {"kind": "recalled", "original": {"kind": "post", "nodes": [{"kind": "text", "text": "撤回的群内敏感内容"}]}}},
            {"id": "82", "root_id": "80", "sender": "u_a", "sender_name": "甲",
             "at": ts(-60), "text": "收到，我同步更新上线清单"},
            {"id": "95", "root_id": "95", "sender": "u_a", "sender_name": "甲",
             "at": ts(120), "text": "未来的新话题"},
        ]
        raw = self.msg("结合群里刚才的进展看下", mid="93", root="77", parent="0", tid="79")
        raw["create_time"] = now
        msg = self.adapter.normalize(raw)
        topic_ctx = [r for r in msg["context"] if not r.get("scope")]
        group_ctx = [r for r in msg["context"] if r.get("scope") == "chat"]
        self.assertEqual([r["id"] for r in topic_ctx], ["77", "91"])
        self.assertEqual([r["id"] for r in group_ctx], ["80", "82"])
        self.assertNotIn("撤回的群内敏感内容", str(msg))
        self.assertNotIn("未来的新话题", str(msg))
        self.assertNotIn("超过24小时的旧话题不应带入时间线", str(msg))
        self.assertNotIn("无时间戳消息不应绕过24小时窗口", str(msg))

    def test_topic_group_root_request_recovers_nearby_group_timeline(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        self.adapter.chat_info = lambda chat: {"name": "话题讨论群", "isRemind": True, "chatMode": 3}
        self.adapter.history.recent = lambda chat: [
            {"id": "70", "root_id": "70", "sender": "u_a", "sender_name": "甲",
             "at": ts(-30 * 3600), "text": "超过24小时的旧根帖"},
            {"id": "71", "root_id": "71", "sender": "u_a", "sender_name": "甲",
             "at": "", "text": "无时间戳根帖"},
            {"id": "80", "root_id": "80", "sender": "u_b", "sender_name": "乙",
             "at": ts(-120), "text": "前一个话题：服务灰度完成"},
            {"id": "81", "root_id": "80", "sender": "u_a", "sender_name": "甲",
             "at": ts(-60), "text": "指标正常"},
            {"id": "93", "root_id": "93", "sender": "u_me", "sender_name": "你", "owner": True,
             "at": ts(0), "text": "/ai 总结下刚才的灰度状态"},
        ]
        raw = self.msg("总结下刚才的灰度状态", mid="93", root="0", parent="0", tid="0")
        raw["thread_message_type"] = U.L.entities.Message.THREAD_ROOT_MESSAGE
        raw["create_time"] = now
        msg = self.adapter.normalize(raw)
        self.assertEqual([r["id"] for r in msg["context"]], ["80", "81"])
        self.assertTrue(all(r.get("scope") == "chat" for r in msg["context"]))

    def test_topic_group_root_request_enforces_timeline_count_and_rune_budget(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        self.adapter.chat_info = lambda chat: {"name": "话题讨论群", "isRemind": True, "chatMode": 3}
        rows = [
            {"id": str(50 + i), "root_id": str(50 + i), "sender": "u_a", "sender_name": "甲",
             "at": ts(-600 + i * 30), "text": f"话题{i}-" + ("文" * 350)}
            for i in range(8)
        ]
        self.adapter.history.recent = lambda chat: rows
        raw = self.msg("梳理近况", mid="93", root="0", parent="0", tid="0")
        raw["thread_message_type"] = U.L.entities.Message.THREAD_ROOT_MESSAGE
        raw["create_time"] = now
        msg = self.adapter.normalize(raw)
        ctx = msg["context"]
        self.assertTrue(all(r.get("scope") == "chat" for r in ctx))
        self.assertLessEqual(len(ctx), 6)
        self.assertLessEqual(sum(len(r["text"]) for r in ctx), 1500)

    def test_dm_request_excludes_deleted_removed_and_no_trace_removed_via_history_render(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message
        def raw_text(mid, text, delta, **extra):
            rich = U.L.entities.TextContent(text=text, richText=richtext.build(U.L, text)).SerializeToString()
            return {"id": mid, "chatId": "31", "fromId": "u_a", "type": M.TEXT, "chatType": M.P2P,
                    "createTime": now + delta, "content": rich, **extra}

        raws = [
            raw_text("80", "常规撤回绝不能泄露", -180, status=M.DELETED),
            raw_text("81", "管理员移除绝不能泄露", -150, isRemoved=True),
            raw_text("82", "无痕撤回绝不能泄露", -120, isNoTraceRemoved=True),
            raw_text("83", "正常可见的历史消息", -60),
        ]
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.history.recent = lambda chat: self.adapter.history.render_rows(chat, raws)
        raw = self.msg("帮我整理", mid="93", root="0", parent="0", tid="0")
        raw["chat_type"] = M.P2P
        raw["create_time"] = now
        msg = self.adapter.normalize(raw)
        self.assertEqual([r["id"] for r in msg["context"]], ["83"])
        for secret in ("常规撤回绝不能泄露", "管理员移除绝不能泄露", "无痕撤回绝不能泄露"):
            self.assertNotIn(secret, str(msg))

    def test_cached_quote_and_reply_quote_cleared_on_recall_removal_and_isolated_by_chat(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.history.recent = lambda chat: []

        # 1) Live message followed by no-trace-removed push must clear quote, reply_quote, and cache.
        orig = self.msg("敏感旧正文", mid="91", root="0", parent="0", tid="0", request=False)
        orig["chat_type"] = M.P2P
        orig["from_id"] = "u_a"
        orig["create_time"] = now - 60
        self.adapter.normalize(orig)
        removed_push = {**orig, "isNoTraceRemoved": True}
        self.adapter.normalize(removed_push)
        req1 = self.msg("处理这条", mid="93", root="0", parent="91", tid="0")
        req1["chat_type"] = M.P2P
        req1["create_time"] = now
        out1 = self.adapter.normalize(req1)
        self.assertNotIn("quote", out1)
        self.assertNotIn("reply_quote", out1)
        self.assertNotIn("敏感旧正文", str(out1))

        # 2) Clear this request’s cached quote without marking it recalled.
        orig2 = self.msg("回源被拒的撤回正文", mid="95", root="0", parent="0", tid="0", request=False)
        orig2["chat_type"] = M.P2P
        orig2["from_id"] = "u_a"
        orig2["create_time"] = now - 50
        self.adapter.normalize(orig2)
        self.adapter.native_inbox.quote_message = lambda chat, mid: (_ for _ in ()).throw(ValueError("该消息不可操作或不属于当前会话"))
        req2 = self.msg("看这条", mid="96", root="0", parent="95", tid="0")
        req2["chat_type"] = M.P2P
        req2["create_time"] = now
        out2 = self.adapter.normalize(req2)
        self.assertNotIn("quote", out2)
        self.assertNotIn("reply_quote", out2)
        self.assertNotIn("回源被拒的撤回正文", str(out2))
        self.assertFalse(self.adapter.is_known_recalled("31", "95"))

        # 3) Cached quote from another chat must never leak into chat 31.
        other_chat = self.msg("其他会话的私密正文", mid="97", root="0", parent="0", tid="0", request=False)
        other_chat["chat_id"] = "99"
        other_chat["chat_type"] = M.P2P
        other_chat["from_id"] = "u_a"
        other_chat["create_time"] = now - 40
        self.adapter.normalize(other_chat)
        self.adapter.native_inbox.quote_message = lambda chat, mid: {}
        req3 = self.msg("跨群引用测试", mid="98", root="0", parent="97", tid="0")
        req3["chat_type"] = M.P2P
        req3["create_time"] = now
        out3 = self.adapter.normalize(req3)
        self.assertNotIn("quote", out3)
        self.assertNotIn("reply_quote", out3)
        self.assertNotIn("其他会话的私密正文", str(out3))

    def test_ordinary_group_and_dm_quote_applies_topic_system_chat_and_time_filters(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}

        # 1) Ordinary group top-level /ai quoting another topic's reply must reject quote and its media.
        self.adapter.history.recent = lambda chat: [
            {"id": "51", "root_id": "51", "thread_id": "t51", "sender": "u_b", "sender_name": "乙",
             "at": ts(-120), "text": "他话题根帖"},
            {"id": "52", "root_id": "51", "thread_id": "t51", "sender": "u_a", "sender_name": "甲",
             "at": ts(-60), "text": "他话题内部楼层正文",
             "view": {"kind": "post", "nodes": [{"kind": "image", "key": "img_other_topic"}]}},
        ]
        req_grp = self.msg("看下这条", mid="93", root="0", parent="52", tid="0")
        req_grp["thread_message_type"] = 0
        req_grp["create_time"] = now
        out_grp = self.adapter.normalize(req_grp)
        self.assertNotIn("quote", out_grp)
        self.assertNotIn("media_refs", out_grp)
        self.assertEqual([r["id"] for r in out_grp["context"]], ["51"])

        # 2) DM quoting a system message or a future message must reject the quote.
        self.adapter.history.recent = lambda chat: [
            {"id": "53", "sender": "", "sender_name": "", "at": ts(-60), "text": "群成员加入了会话",
             "view": {"kind": "system", "nodes": [{"kind": "text", "text": "群成员加入了会话"}]}},
            {"id": "54", "sender": "u_a", "sender_name": "甲", "at": ts(60), "text": "未来的消息正文"},
        ]
        for mid, parent in (("94", "53"), ("95", "54")):
            req_dm = self.msg("检查引用", mid=mid, root="0", parent=parent, tid="0")
            req_dm["chat_type"] = M.P2P
            req_dm["create_time"] = now
            out_dm = self.adapter.normalize(req_dm)
            self.assertNotIn("quote", out_dm)

    def test_same_second_later_millisecond_message_is_excluded(self):
        import time

        now_sec = int(time.time())
        M = U.L.entities.Message
        def raw_ms(mid, text, ms_offset):
            rich = U.L.entities.TextContent(text=text, richText=richtext.build(U.L, text)).SerializeToString()
            return {"id": mid, "chatId": "31", "fromId": "u_a", "type": M.TEXT, "chatType": M.P2P,
                    "createTime": now_sec, "createTimeMs": now_sec * 1000 + ms_offset, "content": rich}

        raws = [
            raw_ms("88", "同秒更早的消息", 50),
            raw_ms("94", "同秒更晚的未来消息", 900),
        ]
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        self.adapter.history.recent = lambda chat: self.adapter.history.render_rows(chat, raws)
        raw = self.msg("同秒边界测试", mid="93", root="0", parent="0", tid="0")
        raw["chat_type"] = M.P2P
        raw["create_time"] = now_sec
        raw["create_time_ms"] = now_sec * 1000 + 100
        msg = self.adapter.normalize(raw)
        self.assertEqual([r["id"] for r in msg["context"]], ["88"])
        self.assertNotIn("同秒更晚的未来消息", str(msg))

    def test_slow_context_read_does_not_block_push_delivery_and_degrades_on_timeout(self):
        import threading
        import time
        from unittest.mock import patch

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        started = threading.Event()
        release = threading.Event()
        delivered = []
        done_req = threading.Event()
        done_norm = threading.Event()

        def slow_recent(chat):
            started.set()
            release.wait(timeout=5)
            return [{"id": "80", "sender": "u_a", "sender_name": "甲",
                     "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now - 30)), "text": "迟到上文"}]

        def on_message(m):
            delivered.append(m)
            if m["id"] == "93":
                done_req.set()
            elif m["id"] == "94":
                done_norm.set()

        self.adapter.history.recent = slow_recent
        req = self.msg("慢回源请求", mid="93", root="0", parent="0", tid="0")
        req["chat_type"] = M.P2P
        req["create_time"] = now
        normal = self.msg("同包后续普通消息", mid="94", root="0", parent="0", tid="0", request=False)
        normal["chat_type"] = M.P2P
        normal["from_id"] = "u_a"
        normal["create_time"] = now

        try:
            with patch.object(lark.request_context, "REQUEST_CONTEXT_TIMEOUT", 0.08):
                t0 = time.monotonic()
                self.adapter._pushes._deliver(req, on_message, t0)
                self.adapter._pushes._deliver(normal, on_message, t0)
                norm_elapsed = time.monotonic() - t0
                self.assertTrue(done_norm.wait(timeout=0.5), "normal message must be delivered immediately")
                self.assertLess(norm_elapsed, 0.06, "push thread must not block on slow request context read")
                self.assertTrue(done_req.wait(timeout=0.5), "slow request must degrade on timeout and deliver")
            by_id = {m["id"]: m for m in delivered}
            self.assertEqual(by_id["94"]["text"], "同包后续普通消息")
            self.assertEqual(by_id["93"]["text"], "/ai 慢回源请求")
            self.assertNotIn("context", by_id["93"])
        finally:
            release.set()

    def test_async_recall_during_enrich_drops_late_original_and_preserves_cleared_caches(self):
        import threading
        import time

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        started = threading.Event()
        release = threading.Event()
        delivered = []
        recall_done = threading.Event()

        def slow_recent(chat):
            started.set()
            release.wait(timeout=5)
            return []

        def on_message(m):
            delivered.append(m)
            if (m.get("view") or {}).get("kind") == "recalled":
                recall_done.set()

        self.adapter.history.recent = slow_recent
        req = self.msg("异步撤回竞态正文", mid="93", root="0", parent="0", tid="0")
        req["chat_type"] = M.P2P
        req["create_time"] = now
        recalled = {**req, "status": M.DELETED, "content_data": {}}

        try:
            self.adapter._pushes._deliver(req, on_message, time.monotonic())
            self.assertTrue(started.wait(timeout=1.0))
            self.adapter._pushes._deliver(recalled, on_message, time.monotonic())
            self.assertTrue(recall_done.wait(timeout=1.0))
            release.set()
            time.sleep(0.08)
            self.assertEqual(len(delivered), 1)
            self.assertEqual(delivered[0]["view"]["kind"], "recalled")
            self.assertNotIn("异步撤回竞态正文", str(delivered))
            self.assertEqual(self.adapter.recent.get("93", ("", ""))[1], "")
            self.assertNotIn("93", self.adapter.msg_meta)
        finally:
            release.set()

    def test_parent_recalled_during_enrich_clears_quote_and_reply_quote(self):
        import threading
        import time

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        started = threading.Event()
        release = threading.Event()
        delivered = []
        child_done = threading.Event()

        parent_msg = self.msg("等待期间被撤回的父正文", mid="91", root="0", parent="0", tid="0", request=False)
        parent_msg["chat_type"] = M.P2P
        parent_msg["from_id"] = "u_a"
        parent_msg["create_time"] = now - 30
        self.adapter.normalize(parent_msg)

        def slow_recent(chat):
            started.set()
            release.wait(timeout=5)
            return []

        def on_message(m):
            delivered.append(m)
            if m["id"] == "93":
                child_done.set()

        self.adapter.history.recent = slow_recent
        child = self.msg("看父消息", mid="93", root="0", parent="91", tid="0")
        child["chat_type"] = M.P2P
        child["create_time"] = now
        parent_recall = {**parent_msg, "status": M.DELETED, "content_data": {}}

        try:
            self.adapter._pushes._deliver(child, on_message, time.monotonic())
            self.assertTrue(started.wait(timeout=1.0))
            self.adapter._pushes._deliver(parent_recall, on_message, time.monotonic())
            release.set()
            self.assertTrue(child_done.wait(timeout=1.0))
            child_out = next(m for m in delivered if m["id"] == "93")
            self.assertNotIn("quote", child_out)
            self.assertNotIn("reply_quote", child_out)
            self.assertNotIn("等待期间被撤回的父正文", str(child_out))
        finally:
            release.set()

    def test_known_no_trace_removed_blocks_stale_unmarked_source_row_and_media(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}

        removed = self.msg("无痕移除目标", mid="92", root="0", parent="0", tid="0", request=False)
        removed["chat_type"] = M.P2P
        removed["from_id"] = "u_a"
        removed["create_time"] = now - 60
        removed["isNoTraceRemoved"] = True
        self.adapter.normalize(removed)

        # Source read returns a stale unmarked row for message 92 with text and image.
        self.adapter.history.recent = lambda chat: [
            {"id": "91", "sender": "u_a", "sender_name": "甲", "at": ts(-90), "text": "正常历史消息"},
            {"id": "92", "sender": "u_a", "sender_name": "甲", "at": ts(-60), "text": "旧历史行泄露正文",
             "view": {"kind": "post", "nodes": [{"kind": "image", "key": "img_stale_92"}]}},
        ]
        req = self.msg("处理这条", mid="93", root="0", parent="92", tid="0")
        req["chat_type"] = M.P2P
        req["create_time"] = now
        out = self.adapter.normalize(req)
        self.assertNotIn("quote", out)
        self.assertNotIn("media_refs", out)
        self.assertEqual([r["id"] for r in out["context"]], ["91"])
        self.assertNotIn("旧历史行泄露正文", str(out))
        self.assertNotIn("img_stale_92", str(out))

    def test_no_trace_removed_never_exposes_cached_original_even_when_show_recalled_on(self):
        import tempfile
        import time
        import recall_cache

        now = int(time.time())
        M = U.L.entities.Message
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.adapter.recall_cache = recall_cache.RecallCache(work.name)
        self.adapter.show_recalled = True
        self.adapter.user_pictures = lambda chat, uids: {}

        rich = U.L.entities.TextContent(text="无痕移除绝密原稿").SerializeToString()
        orig = {"id": "80", "chatId": "31", "fromId": "u_a", "type": M.TEXT, "chatType": M.P2P,
                "createTime": now - 60, "content": rich}
        self.assertEqual(self.adapter.history.render_rows("31", [orig])[0]["text"], "无痕移除绝密原稿")

        no_trace_row = self.adapter.history.render_rows("31", [{**orig, "isNoTraceRemoved": True}])[0]
        self.assertEqual(no_trace_row["view"]["kind"], "recalled")
        self.assertNotIn("original", no_trace_row["view"])
        self.assertNotIn("无痕移除绝密原稿", str(no_trace_row))

        # Regular recall on a distinct message still retains original when show_recalled is enabled.
        orig2 = {**orig, "id": "81", "content": U.L.entities.TextContent(text="普通撤回原稿").SerializeToString()}
        self.assertEqual(self.adapter.history.render_rows("31", [orig2])[0]["text"], "普通撤回原稿")
        deleted_row = self.adapter.history.render_rows("31", [{**orig2, "status": M.DELETED, "content": b""}])[0]
        self.assertEqual(deleted_row["view"]["kind"], "recalled")
        self.assertIn("original", deleted_row["view"])

    def test_quote_validation_consistent_for_cached_degraded_and_topic_mainline_quotes(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.user_pictures = lambda chat, uids: {}

        # 1) Ordinary group cached quote from another topic must be rejected even when enrichment is skipped.
        topic_reply = self.msg("他话题缓存正文", mid="52", root="51", parent="51", tid="t51", request=False)
        topic_reply["from_id"] = "u_a"
        topic_reply["create_time"] = now - 60
        self.adapter.normalize(topic_reply)
        req_degraded = self.msg("降级路径检查", mid="93", root="0", parent="52", tid="0")
        req_degraded["thread_message_type"] = 0
        req_degraded["create_time"] = now
        out_degraded = self.adapter.normalize(req_degraded, enrich_context=False)
        self.assertNotIn("quote", out_degraded)
        self.assertNotIn("reply_quote", out_degraded)

        # 2) Topic reply quoting a main-timeline group message (empty root) must reject source quote.
        self.adapter.native_inbox.comments = lambda *args: []
        main_raw = {
            "id": "50", "chatId": "31", "fromId": "u_a", "type": M.TEXT, "chatType": M.GROUP,
            "position": 10, "createTime": now - 60,
            "content": U.L.entities.TextContent(text="群主线无关消息").SerializeToString(),
        }
        self.adapter.native_inbox.quote_message = lambda chat, mid: main_raw if mid == "50" else {}
        req_topic = self.msg("话题内引用主线", mid="94", root="77", parent="50", tid="79")
        req_topic["create_time"] = now
        out_topic = self.adapter.normalize(req_topic)
        self.assertNotIn("quote", out_topic)
        self.assertNotIn("群主线无关消息", str(out_topic))

    def test_future_topic_row_excluded_from_quote_context_and_media_refs(self):
        import time

        now_sec = int(time.time())
        ts_ms = lambda ms: time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(now_sec)) + f".{ms:03d}Z"
        self.adapter.native_inbox.comments = lambda *args: [
            {"id": "77", "root_id": "77", "sender": "u_a", "sender_name": "甲",
             "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now_sec - 60)), "text": "话题根帖"},
            {"id": "94", "root_id": "77", "sender": "u_b", "sender_name": "乙",
             "at": ts_ms(900), "text": "同秒后续话题回复",
             "view": {"kind": "post", "nodes": [{"kind": "image", "key": "img_future_94"}]}},
        ]
        raw = self.msg("话题时间上界", mid="93", root="77", parent="94", tid="79")
        raw["create_time"] = now_sec
        raw["create_time_ms"] = now_sec * 1000 + 100
        out = self.adapter.normalize(raw)
        self.assertNotIn("quote", out)
        self.assertEqual([r["id"] for r in out["context"]], ["77"])
        self.assertNotIn("media_refs", out)
        self.assertNotIn("同秒后续话题回复", str(out))

    def test_unified_deadline_partial_branch_shutdown_and_stop_handoff(self):
        import threading
        import time
        from unittest.mock import patch

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        M = U.L.entities.Message
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}

        # 1) Partial branch: slow topic comments times out, already-completed group timeline is kept.
        release_topic = threading.Event()
        self.adapter.chat_info = lambda chat: {"name": "话题讨论群", "isRemind": True, "chatMode": 3}
        self.adapter.native_inbox.comments = lambda *args: (release_topic.wait(timeout=5), [])[1]
        self.adapter.history.recent = lambda chat: [
            {"id": "80", "root_id": "80", "sender": "u_b", "sender_name": "乙",
             "at": ts(-60), "text": "已完成的群时间线消息"},
        ]
        try:
            with patch.object(lark.request_context, "REQUEST_CONTEXT_TIMEOUT", 0.08):
                req_partial = self.msg("部分降级测试", mid="93", root="77", parent="0", tid="79")
                req_partial["create_time"] = now
                out_partial = self.adapter.normalize(req_partial)
            self.assertEqual([r["id"] for r in out_partial.get("context", [])], ["80"])
            self.assertEqual(out_partial["context"][0].get("scope"), "chat")
        finally:
            release_topic.set()

        # 2) Queueing counted in unified deadline: 9 slow requests finish in ~1 budget window, not 2x+.
        release_q = threading.Event()
        self.adapter.chat_info = lambda chat: {"name": "私聊", "isRemind": True}
        self.adapter.history.recent = lambda chat: (release_q.wait(timeout=5), [])[1]
        got_ids = []
        all_nine = threading.Event()
        lock = threading.Lock()

        def collect_nine(m):
            with lock:
                got_ids.append(m["id"])
                if len(got_ids) == 9:
                    all_nine.set()

        try:
            with patch.object(lark.request_context, "REQUEST_CONTEXT_TIMEOUT", 0.12):
                t0 = time.monotonic()
                for i in range(9):
                    r = self.msg(f"排队请求{i}", mid=str(200 + i), root="0", parent="0", tid="0")
                    r["chat_type"] = M.P2P
                    r["create_time"] = now
                    self.adapter._pushes._deliver(r, collect_nine, t0)
                self.assertTrue(all_nine.wait(timeout=0.6), f"only got {len(got_ids)}/9")
                elapsed = time.monotonic() - t0
                self.assertLess(elapsed, 0.30, f"queued requests exceeded unified deadline ({elapsed:.3f}s)")
        finally:
            release_q.set()

        # 3) stop() immediately degrades and delivers in-flight request before returning.
        release_stop = threading.Event()
        stop_started = threading.Event()
        stop_delivered = []
        self.adapter.history.recent = lambda chat: (stop_started.set(), release_stop.wait(timeout=5), [])[2]
        try:
            with patch.object(lark.request_context, "REQUEST_CONTEXT_TIMEOUT", 5.0):
                req_stop = self.msg("停机交接请求", mid="301", root="0", parent="0", tid="0")
                req_stop["chat_type"] = M.P2P
                req_stop["create_time"] = now
                self.adapter._pushes._deliver(req_stop, stop_delivered.append, time.monotonic())
                self.assertTrue(stop_started.wait(timeout=1.0))
                t_stop = time.monotonic()
                self.adapter.stop()
                self.assertLess(time.monotonic() - t_stop, 0.5)
                self.assertEqual([m["id"] for m in stop_delivered], ["301"])
        finally:
            release_stop.set()

        # 4) Closed request pool (without stop flag) degrades cleanly without breaking subsequent packet messages.
        self.adapter._stopping.clear()
        self.adapter._request_pool.shutdown(wait=False)
        fallback_delivered = []
        req_closed = self.msg("关闭后降级", mid="302", root="0", parent="0", tid="0")
        req_closed["chat_type"] = M.P2P
        req_closed["create_time"] = now
        norm_after = self.msg("后续普通消息", mid="303", root="0", parent="0", tid="0", request=False)
        norm_after["chat_type"] = M.P2P
        norm_after["from_id"] = "u_a"
        norm_after["create_time"] = now
        with self.assertLogs("larkx", level="WARNING"):
            self.adapter._pushes._deliver(req_closed, fallback_delivered.append, time.monotonic())
            self.adapter._pushes._deliver(norm_after, fallback_delivered.append, time.monotonic())
        self.assertEqual([m["id"] for m in fallback_delivered], ["302", "303"])

    def test_push_precheck_with_inline_emoji_does_not_fetch_emoji_catalog_on_push_thread(self):
        import threading
        import time

        now = int(time.time())
        M = U.L.entities.Message
        self.adapter.other_trigger_enabled = True
        self.adapter.other_trigger = "/aiq"
        self.adapter.chatters = lambda chat: {}
        self.adapter.user_pictures = lambda chat, uids: {}
        push_thread = threading.current_thread().ident
        emoji_threads = []

        def slow_emojis():
            emoji_threads.append(threading.current_thread().ident)
            time.sleep(0.15)
            return {"SMILE": ("微笑", "")}

        self.adapter.emojis = slow_emojis
        self.adapter.history.recent = lambda chat: []
        rich = richtext.build(U.L, "/aiq 帮我看下")
        # Append an inline EMOTION element into richText.
        el = rich.elements.dictionary["e_emoji"]
        el.tag = U.L.entities.RichTextElement.EMOTION
        el.property = U.L.entities.RichTextElement.EmotionProperty(key="SMILE").SerializeToString()
        rich.elementIds.append("e_emoji")

        cand = {
            "msg_id": "401", "chat_id": "31", "from_id": "u_a", "msg_type": M.TEXT,
            "chat_type": M.P2P, "root_id": "0", "parent_id": "0", "thread_id": "0",
            "create_time": now, "content_data": {"richText": protobuf_to_dict(rich)},
        }
        normal = self.msg("同包普通消息", mid="402", root="0", parent="0", tid="0", request=False)
        normal["chat_type"] = M.P2P
        normal["from_id"] = "u_a"
        normal["create_time"] = now

        delivered = []
        done_both = threading.Event()
        lock = threading.Lock()

        def on_msg(m):
            with lock:
                delivered.append(m["id"])
                if len(delivered) == 2:
                    done_both.set()

        t0 = time.monotonic()
        self.adapter._pushes._deliver(cand, on_msg, t0)
        self.adapter._pushes._deliver(normal, on_msg, t0)
        push_elapsed = time.monotonic() - t0
        self.assertLess(push_elapsed, 0.08, f"push thread blocked on emoji fetch ({push_elapsed:.3f}s)")
        self.assertNotIn(push_thread, emoji_threads, "emoji catalog must never be fetched on push thread")
        self.assertTrue(done_both.wait(timeout=1.0))

    def test_context_has_more_on_adapter_cap_and_upstream_page(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message

        self.adapter.me = "someone_else"  # the owner's requests carry more

        # 1) 12 short rows exceed CHAT_CONTEXT_MSGS=10: clipped to 10 with context_has_more=True.
        twelve_rows = [
            {"id": str(10 + i), "chat_id": "31", "sender": "u_a", "sender_name": "甲",
             "text": f"短消息 {i}", "at": f"2026-12-26T01:{i:02d}:00+08:00"}
            for i in range(12)
        ]
        self.adapter.history.recent = lambda chat: twelve_rows
        m1 = self.msg("查一下", mid="501", root="0", parent="0", tid="0")
        m1["chat_type"] = M.P2P
        m1["create_time"] = now
        out1 = self.adapter.normalize(m1)
        self.assertEqual(len(out1["context"]), 10)
        self.assertTrue(out1.get("context_has_more"))
        self.assertNotIn("context_unavailable", out1)

        # 2) 5 long rows exceed CHAT_CONTEXT_CHARS=4000: clipped with context_has_more=True.
        long_rows = [
            {"id": str(30 + i), "chat_id": "31", "sender": "u_a", "sender_name": "甲",
             "text": "长" * 950, "at": f"2026-12-26T01:{i:02d}:00+08:00"}
            for i in range(5)
        ]
        self.adapter.history.recent = lambda chat: long_rows
        m2 = self.msg("继续查", mid="502", root="0", parent="0", tid="0")
        m2["chat_type"] = M.P2P
        m2["create_time"] = now
        out2 = self.adapter.normalize(m2)
        self.assertLess(len(out2["context"]), 5)
        self.assertTrue(out2.get("context_has_more"))
        self.assertNotIn("context_unavailable", out2)

        # 3) Upstream history.page reports next cursor even when only 3 short rows fit.
        if "recent" in self.adapter.history.__dict__:
            del self.adapter.history.__dict__["recent"]
        short_rows = [
            {"id": str(50 + i), "chat_id": "31", "sender": "u_a", "sender_name": "甲",
             "text": f"近期 {i}", "at": f"2026-12-26T01:{i:02d}:00+08:00"}
            for i in range(3)
        ]
        self.adapter.history.page = lambda chat, before="", locale="": (short_rows, {"next": "m:49"}, False)
        m3 = self.msg("看分页", mid="503", root="0", parent="0", tid="0")
        m3["chat_type"] = M.P2P
        m3["create_time"] = now
        out3 = self.adapter.normalize(m3)
        self.assertEqual(len(out3["context"]), 3)
        self.assertTrue(out3.get("context_has_more"))
        self.assertNotIn("context_unavailable", out3)

    def test_context_unavailable_on_fetch_failure_and_timeout(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message

        # 1) Chat history read failure marks context_unavailable=True.
        self.adapter.history.recent = lambda chat: (_ for _ in ()).throw(OSError("offline"))
        m1 = self.msg("离线测试", mid="511", root="0", parent="0", tid="0")
        m1["chat_type"] = M.P2P
        m1["create_time"] = now
        with self.assertLogs("larkx", level="WARNING"):
            out1 = self.adapter.normalize(m1)
        self.assertNotIn("context", out1)
        self.assertNotIn("context_has_more", out1)
        self.assertTrue(out1.get("context_unavailable"))

        # 2) Expired deadline before fetch marks context_unavailable=True.
        self.adapter.history.recent = lambda chat: []
        m2 = self.msg("超时测试", mid="512", root="0", parent="0", tid="0")
        m2["chat_type"] = M.P2P
        m2["create_time"] = now
        out2 = self.adapter.normalize(m2, deadline=time.monotonic() - 1.0)
        self.assertNotIn("context", out2)
        self.assertNotIn("context_has_more", out2)
        self.assertTrue(out2.get("context_unavailable"))

        # 3) Topic comments failure marks context_unavailable=True.
        self.adapter.native_inbox.comments = lambda chat, tid, root: (_ for _ in ()).throw(OSError("topic timeout"))
        m3 = self.msg("话题超时", mid="513", root="77", parent="0", tid="79")
        m3["create_time"] = now
        with self.assertLogs("larkx", level="WARNING"):
            out3 = self.adapter.normalize(m3)
        self.assertNotIn("context", out3)
        self.assertTrue(out3.get("context_unavailable"))

    def test_context_flags_omitted_for_normal_empty_and_short_history(self):
        import time

        now = int(time.time())
        M = U.L.entities.Message

        # 1) Empty history with no error and no upstream cursor.
        self.adapter.history.recent = lambda chat: []
        m1 = self.msg("空会话测试", mid="521", root="0", parent="0", tid="0")
        m1["chat_type"] = M.P2P
        m1["create_time"] = now
        out1 = self.adapter.normalize(m1)
        self.assertNotIn("context", out1)
        self.assertNotIn("context_has_more", out1)
        self.assertNotIn("context_unavailable", out1)

        # 2) Short complete history via page() with empty metadata.
        if "recent" in self.adapter.history.__dict__:
            del self.adapter.history.__dict__["recent"]
        self.adapter.history.page = lambda chat, before="", locale="": (
            [
                {"id": "61", "chat_id": "31", "sender": "u_a", "sender_name": "甲",
                 "text": "第一句", "at": "2026-12-26T01:01:00+08:00"},
                {"id": "62", "chat_id": "31", "sender": "u_a", "sender_name": "甲",
                 "text": "第二句", "at": "2026-12-26T01:02:00+08:00"},
            ],
            {},
            False,
        )
        m2 = self.msg("短历史测试", mid="522", root="0", parent="0", tid="0")
        m2["chat_type"] = M.P2P
        m2["create_time"] = now
        out2 = self.adapter.normalize(m2)
        self.assertEqual(len(out2["context"]), 2)
        self.assertNotIn("context_has_more", out2)
        self.assertNotIn("context_unavailable", out2)


if __name__ == "__main__":
    unittest.main()
