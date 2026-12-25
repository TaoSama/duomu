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
        self.adapter.native_inbox = types.SimpleNamespace(message=lambda chat, mid: {}, invalidate=lambda chat: None)

    def msg(self, text, *, mid="93", root="77", parent="92", tid="79", request=True):
        body = ("/ai " if request else "") + text
        rich = protobuf_to_dict(richtext.build(U.L, body))
        return {
            "msg_id": mid, "chat_id": "31", "from_id": "u_me", "msg_type": 4,
            "chat_type": U.L.entities.Message.GROUP, "root_id": root, "parent_id": parent,
            "thread_id": tid, "thread_message_type": U.L.entities.Message.THREAD_REPLY_MESSAGE,
            "content_data": {"richText": rich},
        }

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

    def test_request_quote_is_recovered_without_memory_cache(self):
        self.adapter.native_inbox.message = lambda chat, mid: {"id": mid, "chat_id": chat}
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
        self.adapter.native_inbox.message = lambda chat, mid: {"id": mid, "chat_id": chat}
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
        self.adapter.native_inbox.message = lambda chat, mid: {"id": mid, "chat_id": chat}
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
        self.adapter.native_inbox.message = record
        msg = self.adapter.normalize(self.msg("共存模式下交给 bot"))
        self.assertEqual(calls, [])
        self.assertNotIn("context", msg)
        self.assertNotIn("quote", msg)

    def test_zero_parent_id_does_not_read_a_quote(self):
        calls = []
        self.adapter.native_inbox.message = lambda *args: calls.append(args)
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
        self.adapter.native_inbox.message = record
        msg = self.adapter.normalize(self.msg("普通讨论，不唤起助手", request=False))
        self.assertEqual(calls, [])
        self.assertNotIn("context", msg)
        self.assertNotIn("quote", msg)

    def test_failed_context_read_keeps_request_and_cached_quote(self):
        self.adapter._remember("92", "77", "缓存中的引用")
        self.adapter.native_inbox.comments = lambda *args: (_ for _ in ()).throw(OSError("offline"))
        self.adapter.native_inbox.message = lambda *args: (_ for _ in ()).throw(OSError("offline"))
        msg = self.adapter.normalize(self.msg("即使历史服务离线也要投递"))
        self.assertEqual(msg["text"], "/ai 即使历史服务离线也要投递")
        self.assertEqual(msg["quote"], "缓存中的引用")
        self.assertNotIn("context", msg)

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
        self.adapter.native_inbox.message = lambda *args: history_calls.append(("message", args)) or {}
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
        self.adapter.native_inbox.message = lambda chat, mid: {"id": mid, "chat_id": chat}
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
        self.adapter.native_inbox.message = lambda *args: quote_calls.append(args) or {}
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
        self.adapter.normalize(self.msg("共存群消息", mid="96", root="0", parent="0", tid="0"))
        self.assertEqual(calls, [])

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

    def test_topic_group_root_request_recovers_nearby_group_timeline(self):
        import time

        now = int(time.time())
        ts = lambda delta: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now + delta))
        self.adapter.chat_info = lambda chat: {"name": "话题讨论群", "isRemind": True, "chatMode": 3}
        self.adapter.history.recent = lambda chat: [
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


if __name__ == "__main__":
    unittest.main()
