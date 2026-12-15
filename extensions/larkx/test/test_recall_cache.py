"""Regression tests for pre-recall caching and show_recalled behavior in larkx."""
import os
import stat
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

from test_adapter import U, lark
import main
import message_view
import recall_cache


class RecallCacheUnitTest(unittest.TestCase):
    def test_lazy_creation_permissions_persistence_and_logout_clear(self):
        with tempfile.TemporaryDirectory() as tmp:
            cache = recall_cache.RecallCache(tmp)
            self.assertFalse(os.path.exists(cache.path))
            # Unauthenticated read/write are rejected and never create the DB file.
            self.assertFalse(cache.put("m0", "c1", "text", "logged out"))
            self.assertIsNone(cache.get("m1", "c1"))
            self.assertFalse(os.path.exists(cache.path))

            gen1 = cache.set_account("feishu:u1")
            self.assertGreater(gen1, 0)
            self.assertTrue(cache.put("m1", "c1", "text", "待确认的方案内容", gen=gen1))
            self.assertTrue(os.path.exists(cache.path))
            mode = stat.S_IMODE(os.stat(cache.path).st_mode)
            self.assertEqual(mode, 0o600)
            self.assertEqual(cache.get("m1", "c1", gen=gen1), ("text", "待确认的方案内容"))
            # Chat isolation prevents cross-chat lookup.
            self.assertIsNone(cache.get("m1", "other_chat", gen=gen1))
            cache.close()

            # Persists across restart for the same account.
            reopened = recall_cache.RecallCache(tmp)
            gen_reopen = reopened.set_account("feishu:u1")
            self.assertEqual(reopened.get("m1", "c1", gen=gen_reopen), ("text", "待确认的方案内容"))

            # Account switch purges previous account's entries.
            gen2 = reopened.set_account("feishu:u2")
            self.assertIsNone(reopened.get("m1", "c1", gen=gen2))
            self.assertTrue(reopened.put("m2", "c2", "file", "[文件] spec.pdf · 1.2 MB", gen=gen2))
            self.assertEqual(reopened.get("m2", "c2", gen=gen2), ("file", "[文件] spec.pdf · 1.2 MB"))

            # Clear removes DB file completely.
            reopened.clear()
            self.assertFalse(os.path.exists(reopened.path))

    def test_session_generation_blocks_stale_write_after_logout_and_relogin(self):
        cache = recall_cache.RecallCache("")
        gen_a = cache.set_account("feishu:account_a")
        self.assertTrue(cache.put("m1", "c1", "text", "A的秘密", gen=gen_a))

        # Logout clears cache and invalidates gen_a.
        cache.clear()
        # Delayed in-flight write from account A must be rejected while logged out.
        self.assertFalse(cache.put("m1", "c1", "text", "A的迟到写入", gen=gen_a))
        self.assertFalse(cache.put("m2", "c1", "text", "无账号写入"))

        # Account B signs in: delayed write with gen_a is STILL rejected, and B sees nothing from A.
        gen_b = cache.set_account("feishu:account_b")
        self.assertNotEqual(gen_a, gen_b)
        self.assertFalse(cache.put("m1", "c1", "text", "A的迟到写入", gen=gen_a))
        self.assertIsNone(cache.get("m1", "c1", gen=gen_b))
        self.assertIsNone(cache.get("m1", "c1"))
        cache.close()

    def test_ttl_eviction_deletes_expired_rows_from_sqlite_and_enforces_max_rows(self):
        # Use a prune_interval much larger than the clock advance so reading an expired row
        # exercises get()'s dedicated expired-sweep branch independently of periodic pruning.
        cache = recall_cache.RecallCache("", max_rows=3, ttl_seconds=60, prune_interval=3600)
        gen = cache.set_account("feishu:u1")
        base = 1_700_000_000
        # Every single write must strictly enforce max_rows inside the write transaction.
        for i in range(5):
            cache.put(f"m{i}", "c1", "text", f"val{i}", now=base + i, gen=gen)
            count = cache._conn.execute("SELECT COUNT(*) FROM recall_cache").fetchone()[0]
            self.assertLessEqual(count, 3)
        self.assertIsNone(cache.get("m0", "c1", now=base + 10, gen=gen))
        self.assertIsNone(cache.get("m1", "c1", now=base + 10, gen=gen))
        self.assertEqual(cache.get("m4", "c1", now=base + 10, gen=gen), ("text", "val4"))

        # Reading one expired entry sweeps ALL expired rows from SQLite (even before prune_interval elapses).
        self.assertIsNone(cache.get("m2", "c1", now=base + 65, gen=gen))
        remaining = cache._conn.execute("SELECT COUNT(*) FROM recall_cache").fetchone()[0]
        self.assertEqual(remaining, 0)
        cache.close()

    def test_idle_periodic_prune_loop_sweeps_expired_rows(self):
        cache = recall_cache.RecallCache("", max_rows=10, ttl_seconds=10, prune_interval=1)
        gen = cache.set_account("feishu:u1")
        cache.put("m_old", "c1", "text", "soon expired", now=1, gen=gen)
        # Backdate directly so row is already past TTL without waiting wall-clock seconds.
        cache._conn.execute("UPDATE recall_cache SET updated_at = 1 WHERE mid = 'm_old'")
        cache._conn.commit()
        ext = main.Extension()
        ext.backend = SimpleNamespace(recall_cache=cache)
        ext.recall_prune_interval = 1

        calls = 0

        class OneTickStop:
            def wait(self, _timeout):
                nonlocal calls
                calls += 1
                return calls > 1

        ext._prune_recall_loop(OneTickStop())
        remaining = cache._conn.execute("SELECT COUNT(*) FROM recall_cache").fetchone()[0]
        self.assertEqual(remaining, 0)
        cache.close()

    def test_corrupt_file_recovery(self):
        with tempfile.TemporaryDirectory() as tmp:
            cache = recall_cache.RecallCache(tmp)
            gen = cache.set_account("feishu:u1")
            with open(cache.path, "wb") as f:
                f.write(b"not a valid sqlite database")
            self.assertIsNone(cache.get("m1", "c1", gen=gen))
            self.assertTrue(cache.put("m2", "c1", "text", "recovered", gen=gen))
            self.assertEqual(cache.get("m2", "c1", gen=gen), ("text", "recovered"))
            cache.close()

    def test_oserror_degrades_gracefully_without_raising(self):
        with tempfile.TemporaryDirectory() as tmp:
            cache = recall_cache.RecallCache(os.path.join(tmp, "blocked"))
            gen = cache.set_account("feishu:u1")
            with patch("recall_cache.os.makedirs", side_effect=PermissionError("read-only")):
                self.assertFalse(cache.put("m1", "c1", "text", "hello", gen=gen))
                self.assertIsNone(cache.get("m1", "c1", gen=gen))
            cache.close()

    def test_recall_summary_formats_all_message_types(self):
        self.assertEqual(
            recall_cache.recall_summary({"msg_type": message_view.TEXT, "content_data": {}}, text="普通文本"),
            ("text", "普通文本"),
        )
        self.assertEqual(
            recall_cache.recall_summary(
                {"msg_type": message_view.POST, "content_data": {"title": "周报"}},
                text="**周报**\n第一条进度",
            ),
            ("text", "周报\n第一条进度"),
        )
        self.assertEqual(
            recall_cache.recall_summary({"msg_type": message_view.IMAGE, "content_data": {}}),
            ("image", "[图片]"),
        )
        self.assertEqual(
            recall_cache.recall_summary({"msg_type": message_view.STICKER, "content_data": {}}),
            ("image", "[表情包]"),
        )
        self.assertEqual(
            recall_cache.recall_summary({
                "msg_type": message_view.FILE,
                "content_data": {"name": "接口草案_v1.pdf", "size": 2516582},
            }),
            ("file", "[文件] 接口草案_v1.pdf · 2.4 MB"),
        )
        self.assertEqual(
            recall_cache.recall_summary({"msg_type": message_view.FILE, "content_data": {"name": "notes.txt"}}),
            ("file", "[文件] notes.txt"),
        )
        self.assertEqual(
            recall_cache.recall_summary(
                {"msg_type": message_view.CARD, "content_data": {}},
                preview="[卡片] 发布审批",
            ),
            ("card", "[卡片] 发布审批"),
        )
        self.assertEqual(
            recall_cache.recall_summary({"msg_type": message_view.SYSTEM, "content_data": {}}, text="加入群聊"),
            ("", ""),
        )


class RecallFlowTest(unittest.TestCase):
    def _make_feishu(self, data_dir=""):
        f = lark.Feishu(U, "feishu", lambda saved: None, data_dir=data_dir)
        client = Mock()
        client.auth = SimpleNamespace(user_id="100", region=U.region.get_region("feishu"))
        client.get_chat_info.return_value = {"id": "31", "type": lark.CHAT_P2P}
        client.get_user_name.return_value = "示例联系人"
        client.api.return_value = {}
        f._set_client(client, "100")
        f.names.put("chatinfo:31", {"id": "31", "type": lark.CHAT_P2P})
        f.names.put("chatters:31", '{"200": ["示例联系人", "", false]}')
        f.names.put("user:200", "示例联系人")
        f.names.put("user:100", "我自己")
        f.names.put("pic:200", "")
        f.names.put("pic:100", "")
        return f, client

    def _raw_text(self, mid, text, *, status=None, sender="200", chat="31", cid=""):
        M = U.L.entities.Message
        body = U.L.entities.TextContent(text=text).SerializeToString()
        raw = {
            "id": mid, "chatId": chat, "chatType": lark.CHAT_P2P,
            "fromId": sender, "type": message_view.TEXT,
            "status": M.NORMAL if status is None else status,
            "createTime": str(int(time.time())),
            "content": body if status != M.DELETED else b"",
        }
        if cid:
            raw["cid"] = cid
        return raw

    def test_default_off_does_not_cache_and_shows_plain_recalled(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, _ = self._make_feishu(tmp)
            self.assertFalse(f.show_recalled)
            live = message_view.decode(U, self._raw_text("901", "先别看这个"))
            f.normalize(live)
            self.assertFalse(os.path.exists(f.recall_cache.path))

            recalled_raw = self._raw_text("901", "", status=U.L.entities.Message.DELETED)
            rows = f.history.render_rows("31", [recalled_raw])
            self.assertEqual(len(rows), 1)
            self.assertEqual(rows[0]["text"], "撤回了一条消息")
            self.assertEqual(rows[0]["view"], {"kind": "recalled", "nodes": [{"kind": "text", "text": "撤回了一条消息"}]})

    def test_live_push_and_recall_push_keep_hub_payload_plain_while_history_shows_cached(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, _ = self._make_feishu(tmp)
            f.set_show_recalled(True)

            # Incoming message pushed over WS is cached locally.
            live = message_view.decode(U, self._raw_text("902", "旧方案先别看了", cid="cid_peer"))
            out = f.normalize(live)
            self.assertEqual(out["text"], "旧方案先别看了")
            self.assertEqual(f.recall_cache.get("902", "31"), ("text", "旧方案先别看了"))

            # Recall push (even with cid in own_cids) is NOT swallowed, and sends ONLY plain
            # placeholder to Hub so Hub never persists or indexes recalled originals.
            f._record_own_cid("cid_peer")
            recalled_push = message_view.decode(
                U, self._raw_text("902", "", status=U.L.entities.Message.DELETED, cid="cid_peer")
            )
            upd = f.normalize(recalled_push)
            self.assertIsNotNone(upd)
            self.assertTrue(upd["updated"])
            self.assertEqual(upd["text"], "撤回了一条消息")
            self.assertEqual(upd["preview"], "撤回了一条消息")
            self.assertEqual(upd["view"], {"kind": "recalled", "nodes": [{"kind": "text", "text": "撤回了一条消息"}]})

            # Live history render transiently resolves the cached original (preview still stays plain).
            recalled_raw = self._raw_text("902", "", status=U.L.entities.Message.DELETED)
            rows = f.history.render_rows("31", [recalled_raw])
            self.assertEqual(rows[0]["text"], "旧方案先别看了（已撤回）")
            self.assertEqual(rows[0]["preview"], "撤回了一条消息")
            self.assertEqual(rows[0]["view"]["tone"], "cached")

            # Turning show_recalled OFF immediately hides cached original.
            f.set_show_recalled(False)
            rows_off = f.history.render_rows("31", [recalled_raw])
            self.assertEqual(rows_off[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", rows_off[0]["view"])

            # Logout clears the cache file.
            f.logout()
            self.assertFalse(os.path.exists(f.recall_cache.path))

    def test_topic_replies_recheck_setting_and_ttl_at_display_time(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, _ = self._make_feishu(tmp)
            f.set_show_recalled(True)
            f.recall_cache.put("910", "31", "text", "话题回复原文")
            f.history.saw_topic_reply("31", None, {
                "id": "910", "chat_id": "31", "text": "话题回复原文",
                "preview": "话题回复原文", "at": "2026-12-15T06:00:00Z",
                "view": {"kind": "post", "nodes": [{"kind": "text", "text": "话题回复原文"}]},
            })
            f.history.invalidate("31", recalled_id="910")

            # In-memory topic_replies must only store the plain recalled marker.
            _, stored_entry = f.history.topic_replies["31"][0]
            self.assertEqual(stored_entry["text"], "撤回了一条消息")
            self.assertNotIn("tone", stored_entry["view"])

            # _shown() resolves cached original dynamically when enabled...
            shown_on = f.history._shown(list(f.history.topic_replies["31"]))
            self.assertEqual(shown_on[0]["text"], "话题回复原文（已撤回）")
            self.assertEqual(shown_on[0]["view"]["tone"], "cached")

            # ...and falls back immediately when show_recalled is turned OFF or cache is cleared.
            f.set_show_recalled(False)
            shown_off = f.history._shown(list(f.history.topic_replies["31"]))
            self.assertEqual(shown_off[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", shown_off[0]["view"])

            # Backdate updated_at past TTL: _shown() re-checks TTL and falls back to plain placeholder.
            f.set_show_recalled(True)
            f.recall_cache._conn.execute("UPDATE recall_cache SET updated_at = 1 WHERE mid = '910'")
            f.recall_cache._conn.commit()
            shown_expired = f.history._shown(list(f.history.topic_replies["31"]))
            self.assertEqual(shown_expired[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", shown_expired[0]["view"])

    def test_post_rich_preserves_confirmed_send_when_recall_cache_raises_oserror(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(True)
            f._put = Mock(return_value="77001")
            with patch.object(f.recall_cache, "put", side_effect=PermissionError("disk readonly")):
                mid = f._post_rich(client, U, "31", "确认已发送的消息", "", "", "", (), "")
            self.assertEqual(mid, "77001")

    def test_history_caches_text_image_file_and_uncached_falls_back(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, _ = self._make_feishu(tmp)
            f.set_show_recalled(True)
            M = U.L.entities.Message

            file_raw = {
                "id": "903", "chatId": "31", "chatType": lark.CHAT_P2P,
                "fromId": "200", "type": message_view.FILE, "status": M.NORMAL,
                "createTime": str(int(time.time())),
                "content": U.L.entities.FileContent(name="draft.pdf", size=2048).SerializeToString(),
            }
            img_raw = {
                "id": "904", "chatId": "31", "chatType": lark.CHAT_P2P,
                "fromId": "200", "type": message_view.IMAGE, "status": M.NORMAL,
                "createTime": str(int(time.time())),
                "content": b"",
            }
            f.history.render_rows("31", [file_raw, img_raw])

            rows = f.history.render_rows("31", [
                {**file_raw, "status": M.DELETED, "content": b""},
                {**img_raw, "status": M.DELETED, "content": b""},
                self._raw_text("905", "", status=M.DELETED),  # never seen before recall
            ])
            by_id = {r["id"]: r for r in rows}
            self.assertEqual(by_id["903"]["text"], "[文件] draft.pdf · 2.0 KB（已撤回）")
            self.assertEqual(by_id["903"]["view"]["subtitle"], "file")
            self.assertEqual(by_id["904"]["text"], "[图片]（已撤回）")
            self.assertEqual(by_id["904"]["view"]["subtitle"], "image")
            self.assertEqual(by_id["905"]["text"], "撤回了一条消息")
            self.assertNotIn("tone", by_id["905"]["view"])

    def test_channel_settings_toggles_show_recalled_and_clears_history_cache(self):
        ext = main.Extension()
        f, _ = self._make_feishu()
        ext.backend = f
        f.history.cache["31"] = (time.monotonic() + 60, [], False, {})
        ext.handle("channel.settings", {"trigger": "/ai", "show_recalled": True})
        self.assertTrue(ext.show_recalled)
        self.assertTrue(f.show_recalled)
        self.assertNotIn("31", f.history.cache)

    def test_comments_cross_login_cannot_leak_account_a_into_account_b(self):
        import peer

        with tempfile.TemporaryDirectory() as tmp:
            f, client_a = self._make_feishu(tmp)
            f.set_show_recalled(True)
            client_b = Mock()
            client_b.auth = SimpleNamespace(user_id="200", region=U.region.get_region("feishu"))
            client_b.api.return_value = {}
            root_raw = self._raw_text("950", "A的话题秘密", sender="100", chat="31")
            root_raw["threadId"] = "850"
            root_raw["rootId"] = "950"

            def api_a(method, params):
                if method == "thread.PullThreadsByIDsRequest":
                    # Simulate logout + Account B sign-in while Account A's topic fetch is in flight.
                    f.logout()
                    f._set_client(client_b, "200")
                    return {
                        "threads": {"850": {"id": "850", "channelId": "31", "rootMessageId": "950", "replyCount": 0}},
                        "rootMessages": {"950": root_raw},
                    }
                return {}

            client_a.api.side_effect = api_a
            inbox_a = f.native_inbox
            with self.assertRaises(peer.Error) as ctx:
                inbox_a.comments("31", "850", "950")
            self.assertEqual(ctx.exception.code, "not_signed_in")
            self.assertIsNone(f.recall_cache.get("950", "31"))
            rows_b = f.history.render_rows("31", [self._raw_text("950", "", status=U.L.entities.Message.DELETED)])
            self.assertEqual(rows_b[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", rows_b[0]["view"])

    def test_ws_push_cross_login_drops_stale_frame_before_caching(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client_a = self._make_feishu(tmp)
            f.set_show_recalled(True)
            client_b = Mock()
            client_b.auth = SimpleNamespace(user_id="200", region=U.region.get_region("feishu"))
            client_b.api.return_value = {}

            # Account A logs out and Account B logs in before A's queued WS push runs.
            f.logout()
            f._set_client(client_b, "200")

            delivered = []
            msg_a = message_view.decode(U, self._raw_text("960", "A的迟到WS消息", sender="100", chat="31"))
            f._deliver(msg_a, delivered.append, client=client_a)
            self.assertEqual(delivered, [])
            self.assertIsNone(f.recall_cache.get("960", "31"))
            rows_b = f.history.render_rows("31", [self._raw_text("960", "", status=U.L.entities.Message.DELETED)])
            self.assertEqual(rows_b[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", rows_b[0]["view"])

    def test_quote_enrich_cross_login_cannot_leak_account_a_into_account_b(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client_a = self._make_feishu(tmp)
            f.set_show_recalled(True)
            f.trigger = "/ai"
            client_b = Mock()
            client_b.auth = SimpleNamespace(user_id="200", region=U.region.get_region("feishu"))
            client_b.api.return_value = {}

            parent_raw = self._raw_text("970", "A的引用秘密原文", sender="100", chat="31")
            child_raw = self._raw_text("971", "/ai 总结一下", sender="100", chat="31")
            child_raw["parentId"] = "970"
            child_raw["createTime"] = str(int(time.time()))

            def api_a(method, params):
                if method == "messages.PullMessagesByIdsRequest":
                    # Simulate logout + Account B login while Account A's quote fetch is in flight.
                    f.logout()
                    f._set_client(client_b, "200")
                    return {"messages": {"970": parent_raw}}
                return {}

            client_a.api.side_effect = api_a
            delivered = []
            msg_a = message_view.decode(U, child_raw)
            msg_a["chat_type"] = lark.CHAT_P2P
            f._deliver(msg_a, delivered.append, client=client_a)
            self.assertEqual(delivered, [])
            self.assertIsNone(f.recall_cache.get("970", "31"))
            self.assertIsNone(f.recall_cache.get("971", "31"))
            rows_b = f.history.render_rows("31", [self._raw_text("970", "", status=U.L.entities.Message.DELETED)])
            self.assertEqual(rows_b[0]["text"], "撤回了一条消息")
            self.assertNotIn("tone", rows_b[0]["view"])

    def test_topic_action_cross_login_during_reactions_rejects_account_a(self):
        import peer

        with tempfile.TemporaryDirectory() as tmp:
            f, client_a = self._make_feishu(tmp)
            f.set_show_recalled(True)
            client_b = Mock()
            client_b.auth = SimpleNamespace(user_id="200", region=U.region.get_region("feishu"))
            client_b.api.return_value = {}
            root_raw = self._raw_text("980", "A的话题秘密正文", sender="100", chat="31")
            root_raw["threadId"] = "880"
            root_raw["rootId"] = "980"

            def api_a(method, params):
                if method == "thread.PullThreadsByIDsRequest":
                    return {
                        "threads": {"880": {"id": "880", "channelId": "31", "rootMessageId": "980", "replyCount": 0}},
                        "rootMessages": {"980": root_raw},
                    }
                if method == "reactions.PullReactionsRequest":
                    # Simulate logout + Account B login while reactions fetch is in flight.
                    f.logout()
                    f._set_client(client_b, "200")
                    return {"messageReactions": []}
                return {}

            client_a.api.side_effect = api_a
            with self.assertRaises(peer.Error) as ctx:
                f.inbox_lark_action({"action": "topic", "chat_id": "31", "thread_id": "880", "message_id": "980"})
            self.assertEqual(ctx.exception.code, "not_signed_in")
            self.assertIsNone(f.recall_cache.get("980", "31"))

    def test_recent_detail_and_before_page_cross_login_rejects_account_a(self):
        import peer

        with tempfile.TemporaryDirectory() as tmp:
            f, client_a = self._make_feishu(tmp)
            f.set_show_recalled(True)
            M = U.L.entities.Message
            # Seed Account A's recall cache before recall.
            f.history.render_rows("31", [self._raw_text("990", "A的详情秘密", sender="100", chat="31")])
            recalled_row = self._raw_text("990", "", sender="100", chat="31", status=M.DELETED)
            recalled_row["position"] = 10
            live_row = self._raw_text("991", "正常消息", sender="100", chat="31")
            live_row["position"] = 11

            client_b = Mock()
            client_b.auth = SimpleNamespace(user_id="200", region=U.region.get_region("feishu"))
            client_b.api.return_value = {}

            def switch_on_reactions(method, params):
                if method == "messages.PullMessagesByPositionsRequest":
                    return {"messages": {"10": recalled_row, "11": live_row}}
                if method == "chat.PullChatByIdsRequest":
                    return {"chats": {"31": {"id": "31", "type": 1, "lastMessagePosition": 11}}}
                if method == "reactions.PullReactionsRequest":
                    f.logout()
                    f._set_client(client_b, "200")
                    return {"messageReactions": []}
                return {}

            client_a.api.side_effect = switch_on_reactions
            # 1) Normal inbox_recent detail path: switch during reactions must reject.
            with self.assertRaises(peer.Error) as ctx1:
                f.inbox_recent("31", "")
            self.assertEqual(ctx1.exception.code, "not_signed_in")

            # 2) Older page (before) path: restore Account A, seed cache, switch during reactions.
            f._set_client(client_a, "100")
            f.history.render_rows("31", [self._raw_text("990", "A的翻页秘密", sender="100", chat="31")])
            with self.assertRaises(peer.Error) as ctx2:
                f.inbox_recent("31", "m:11")
            self.assertEqual(ctx2.exception.code, "not_signed_in")
            self.assertIsNone(f.recall_cache.get("990", "31"))

    def test_recalled_message_cleared_from_recent_quote_and_msg_meta(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, _ = self._make_feishu(tmp)
            f.set_show_recalled(False)  # Default OFF must also clear quote/meta on recall
            M = U.L.entities.Message
            orig = message_view.decode(U, self._raw_text("995", "绝密引用原文", sender="100", chat="31"))
            orig["chat_type"] = lark.CHAT_P2P
            first = f.normalize(orig)
            self.assertIsNotNone(first)
            self.assertIn("995", f.recent)
            self.assertIn("995", f.msg_meta)

            # Recall arrives: must clear recent quote cache and msg_meta.
            rec = message_view.decode(U, self._raw_text("995", "", sender="100", chat="31", status=M.DELETED))
            rec["chat_type"] = lark.CHAT_P2P
            out_rec = f.normalize(rec)
            self.assertEqual(out_rec["view"]["kind"], "recalled")
            self.assertNotIn("995", f.recent)
            self.assertNotIn("995", f.msg_meta)

            # Subsequent reply quoting the recalled message must NOT carry its original text.
            reply_raw = self._raw_text("996", "回复已撤回消息", sender="100", chat="31")
            reply_raw["parentId"] = "995"
            reply = message_view.decode(U, reply_raw)
            reply["chat_type"] = lark.CHAT_P2P
            out_reply = f.normalize(reply)
            self.assertNotIn("quote", out_reply)

    def test_interleaved_recall_prevents_in_flight_original_from_refilling_caches(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(False)
            M = U.L.entities.Message
            orig_raw = self._raw_text("997", "交错绝密原文", sender="100", chat="31")
            orig = message_view.decode(U, orig_raw)
            orig["chat_type"] = lark.CHAT_P2P
            rec = message_view.decode(U, self._raw_text("997", "", sender="100", chat="31", status=M.DELETED))
            rec["chat_type"] = lark.CHAT_P2P

            # Simulate recall arriving while original normalize() is mid-flight (after initial check, before _remember).
            real_user_name = f.user_name

            def user_name_with_interleaved_recall(uid, chat=""):
                if uid == "100" and "997" not in f._recalled_ids:
                    f.normalize(rec)
                return real_user_name(uid, chat)

            f.user_name = user_name_with_interleaved_recall
            self.assertIsNone(f.normalize(orig))
            self.assertNotIn("997", f.recent)
            self.assertNotIn("997", f.msg_meta)

            # Follow-up reply quoting 997 must NOT carry the recalled original text.
            reply_raw = self._raw_text("998", "回复交错消息", sender="100", chat="31")
            reply_raw["parentId"] = "997"
            reply = message_view.decode(U, reply_raw)
            reply["chat_type"] = lark.CHAT_P2P
            out_reply = f.normalize(reply)
            self.assertNotIn("quote", out_reply)

    def test_show_recalled_on_quote_lookup_never_sends_recalled_original_to_hub(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(True)
            f.trigger = "/ai"
            M = U.L.entities.Message
            # Cache parent before recall, then clear in-memory recent so request_context fetches via native.message().
            f.history.render_rows("31", [self._raw_text("999", "不可作为引用的撤回原文", sender="100", chat="31")])
            f.recent.clear()
            recalled_parent = self._raw_text("999", "", sender="100", chat="31", status=M.DELETED)
            f.native_inbox.message = lambda chat, mid, **kw: recalled_parent

            child_raw = self._raw_text("1000", "/ai 解释一下", sender="100", chat="31")
            child_raw["parentId"] = "999"
            child_raw["createTime"] = str(int(time.time()))
            child = message_view.decode(U, child_raw)
            child["chat_type"] = lark.CHAT_P2P
            out = f.normalize(child)
            self.assertIsNotNone(out)
            self.assertNotIn("不可作为引用的撤回原文", out.get("quote", ""))

    def test_interleaved_recall_prevents_late_topic_reply_from_entering_history(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(False)
            M = U.L.entities.Message
            orig_raw = self._raw_text("1001", "不可进入话题历史缓存的原文", sender="100", chat="31")
            orig_raw["position"] = -1
            orig = message_view.decode(U, orig_raw)
            orig["chat_type"] = U.L.entities.Chat.GROUP
            rec_raw = self._raw_text("1001", "", sender="100", chat="31", status=M.DELETED)
            rec = message_view.decode(U, rec_raw)
            rec["chat_type"] = U.L.entities.Chat.GROUP

            # Fire recall right after _remember_meta succeeds, before saw_topic_reply runs.
            real_remember_meta = f._remember_meta

            def remember_meta_then_recall(*args, **kwargs):
                ok = real_remember_meta(*args, **kwargs)
                if args and args[0] == "1001" and "1001" not in f._recalled_ids:
                    f.normalize(rec)
                return ok

            f._remember_meta = remember_meta_then_recall
            self.assertIsNone(f.normalize(orig))
            # topic_replies must not hold the non-recalled original.
            replies = list(f.history.topic_replies.get("31", ()))
            for _, entry in replies:
                self.assertNotIn("不可进入话题历史缓存的原文", entry.get("text", ""))
                if entry.get("id") == "1001":
                    self.assertEqual((entry.get("view") or {}).get("kind"), "recalled")
            # Even direct saw_topic_reply after invalidate must be rejected atomically.
            self.assertFalse(f.history.saw_topic_reply("31", None, {"id": "1001", "text": "二次注入原文"}))

    def test_in_flight_older_page_after_recall_never_caches_or_returns_stale_original(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(False)
            stale_raw = self._raw_text("1002", "旧页在途撤回原文", sender="100", chat="31")
            stale_entry = {
                "id": "1002", "chat_id": "31", "sender": "100", "sender_name": "对方",
                "owner": False, "at": "2026-12-15T05:00:00Z",
                "text": "旧页在途撤回原文", "preview": "旧页在途撤回原文",
                "view": {"kind": "post", "nodes": [{"kind": "text", "text": "旧页在途撤回原文"}]},
            }

            def fake_read(chat, before=""):
                # Recall arrives and invalidates chat while older page read is in flight.
                f.history.invalidate(chat, recalled_id="1002")
                return [(stale_raw, stale_entry)], False, {"next": "cursor-2", "preview_pending": True}

            f.history._read = fake_read
            msgs, hist, _ = f.history.page("31", before="cursor-1")
            self.assertEqual(len(msgs), 1)
            self.assertEqual(msgs[0]["text"], "撤回了一条消息")
            self.assertEqual(msgs[0]["view"]["kind"], "recalled")
            self.assertNotIn(("31", "cursor-1"), f.history.older_previews)

    def test_recall_during_preview_enrich_never_returns_original_from_older_page(self):
        with tempfile.TemporaryDirectory() as tmp:
            f, client = self._make_feishu(tmp)
            f.set_show_recalled(False)
            stale_raw = self._raw_text("1003", "富化预览期间被撤回的原文", sender="100", chat="31")
            stale_entry = {
                "id": "1003", "chat_id": "31", "sender": "100", "sender_name": "对方",
                "owner": False, "at": "2026-12-15T05:00:00Z",
                "text": "富化预览期间被撤回的原文", "preview": "富化预览期间被撤回的原文",
                "view": {"kind": "post", "nodes": [{"kind": "text", "text": "富化预览期间被撤回的原文"}]},
            }
            f.history._read = lambda chat, before="": ([(stale_raw, stale_entry)], False, {"next": "cursor-2"})

            def enrich_then_recall(pairs, include_fallback=False):
                # Recall arrives AFTER _shown() took its initial recalled_ids snapshot!
                f.history.invalidate("31", recalled_id="1003")
                return True

            f.history.previews.enrich = enrich_then_recall
            msgs, hist, _ = f.history.page("31", before="cursor-1")
            self.assertEqual(len(msgs), 1)
            self.assertEqual(msgs[0]["text"], "撤回了一条消息")
            self.assertEqual(msgs[0]["view"]["kind"], "recalled")
            self.assertNotIn(("31", "cursor-1"), f.history.older_previews)


if __name__ == "__main__":
    unittest.main()
