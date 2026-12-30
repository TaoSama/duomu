"""Offline tests for adapter/agent_actions.py (#5-27); no network/account."""
import base64
import contextlib
import json
import os
import stat
import sys
import tempfile
import types
import unittest
from unittest.mock import patch

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))

import agent_actions as aa  # noqa: E402
import peer  # noqa: E402

FOOTER = "🤖 AI 代答，仅供参考"
HOST_FOOTER = "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒"
ALL_NAMES = {"get_chat", "read_messages", "read_message", "read_topic", "download_media",
             "send_message", "send_images", "send_files", "edit_message", "recall_message", "react_message",
             "forward_message", "forward_topic", "subscribe_topic", "mark_read", "message_readers",
             "list_chat_members", "search_users", "add_chat_members", "urgent_message",
             "list_emojis", "card_action", "calendar_rsvp", "read_doc_comments", "draft_doc_reply",
             "reply_doc_comment", "set_doc_comment_status", "mark_doc_read"}


def write_file(path, content=b"abc"):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "wb") as f:
        f.write(content)
    return path


def err(code, msg="m"):
    return peer.Error(code, msg)


class FakeNative:
    def __init__(self, result=None, error=None):
        self.calls, self.result, self.error = [], {} if result is None else result, error
    def action(self, payload):
        self.calls.append(payload)
        if self.error is not None:
            raise self.error
        return self.result


class FakeHistory:
    def __init__(self, media=None, error=None):
        self.media_calls = []
        self.media_result = media or {"mime": "text/plain", "data": base64.b64encode(b"hello").decode()}
        self.error = error
    def media(self, chat, mid, key):
        self.media_calls.append((chat, mid, key))
        if self.error is not None:
            raise self.error
        return self.media_result

class FakeBackend:
    def __init__(self, history=None):
        self.native_inbox = FakeNative()
        self.history = history or FakeHistory()
        self.chats_calls, self.unread_calls = [], []
        self.recent_calls, self.mark_calls = [], []
        self.emoji_calls, self.inbox_action_calls = [], []
        self.chats = {"41": {"id": "41", "name": "测试群", "chatMode": 1}}
        self.unread_map = {"41": {"unread": 3, "name": "测试群"}}
        self.recent = {"messages": [{"id": "m1", "text": "你好", "preview": "你好"}], "history": {"cursor": "c1"}}
        self.emoji = {"emoji": [{"key": "THUMBSUP", "label": "赞"}], "recent_emoji": ["THUMBSUP"]}
        self.inbox_action_result = {"toast": "ok", "message": {"id": "m9"}}
        self.mark_result = (["41"], {"99": "飞书里没有这个会话"})
        self.client = types.SimpleNamespace()
        self.doc_feed = None
        self.account = "feishu:u1"
    def personal_account(self):
        return self.account
    def chats_now(self, ids):
        self.chats_calls.append(list(ids))
        return {k: v for k, v in self.chats.items() if k in ids}
    def unread(self, ids, known=None):
        self.unread_calls.append(list(ids))
        if known is None:
            self.chats_now(ids)
        return {k: v for k, v in self.unread_map.items() if k in ids}
    def inbox_recent(self, chat, before=""):
        self.recent_calls.append((chat, before))
        return self.recent
    def mark_read(self, chats, max_unread=None):
        self.mark_calls.append((list(chats), dict(max_unread or {})))
        return self.mark_result
    def emoji_picker(self):
        return self.emoji
    def inbox_action(self, params):
        self.inbox_action_calls.append(params)
        return self.inbox_action_result
    def inbox_lark_action(self, params):
        return self.native_inbox.action(params)


class FakeExt:
    def __init__(self, backend=None, data=None, send_error=None):
        self.backend = backend or FakeBackend()
        self.data, self.documents = data, None
        self.send_calls, self.send_error = [], send_error
        self.send_result = {"message_id": "sent-1"}
    def _backend(self):
        return self.backend
    @contextlib.contextmanager
    def account_kept(self):
        yield
    def send(self, params):
        self.send_calls.append(params)
        if self.send_error is not None:
            raise self.send_error
        return self.send_result


class FakeDocs:
    def __init__(self, result=None, error=None):
        self.calls, self.result, self.error = [], {} if result is None else result, error
    def action(self, backend, request):
        self.calls.append((backend, request))
        if self.error is not None:
            raise self.error
        return self.result


def execute(ext, name, args=None, rid="r1", footer=None):
    if footer is None:
        return aa.execute(ext, name, args or {}, rid)
    return aa.execute(ext, name, args or {}, rid, footer=footer)

def confirmed(ext, action, args, account="feishu:u1", **checks):
    return execute(ext, "run_confirmed", {"action": action, "args": args, "account": account, **checks}, footer=HOST_FOOTER)

class DispatchTests(unittest.TestCase):
    def test_registry_covers_28_actions(self):
        self.assertEqual(set(aa.HANDLERS), ALL_NAMES)
        self.assertEqual(len(aa.HANDLERS), 28)
    def test_unknown_action_and_bad_args(self):
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(), "nope")
        self.assertEqual(cm.exception.code, "unknown_action")
        with self.assertRaises(peer.Error) as cm:
            aa.execute(FakeExt(), "get_chat", ["x"], "r")
        self.assertEqual(cm.exception.code, "invalid_params")
    def test_missing_required(self):
        cases = [("get_chat", {}), ("send_message", {"chat": "c"}),
                 ("react_message", {"chat": "c", "message_id": "m"}), ("mark_read", {}),
                 ("download_media", {"chat": "c"}),
                 ("calendar_rsvp", {"chat": "c", "message_id": "m"})]
        for name, args in cases:
            with self.subTest(name=name):
                with self.assertRaises(peer.Error) as cm:
                    execute(FakeExt(), name, args)
                self.assertEqual(cm.exception.code, "invalid_params")
    def test_peer_error_preserved_value_error_mapped(self):
        b = FakeBackend()
        b.native_inbox.error = err("uncertain", "可能已发出")
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(b), "recall_message", {"chat": "41", "message_id": "m1"})
        self.assertEqual((cm.exception.code, cm.exception.message), ("uncertain", "可能已发出"))
        b2 = FakeBackend()
        b2.inbox_recent = lambda chat, before="": (_ for _ in ()).throw(ValueError("坏参数"))
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(b2), "read_messages", {"chat": "41"})
        self.assertEqual(cm.exception.code, "invalid_params")
        self.assertIn("坏参数", cm.exception.message)
    def test_unexpected_exception_propagates(self):
        b = FakeBackend()
        b.chats_now = lambda ids: (_ for _ in ()).throw(RuntimeError("boom"))
        with self.assertRaises(RuntimeError):
            execute(FakeExt(b), "get_chat", {"chat": "41"})

class SendTests(unittest.TestCase):
    def test_send_message_params_footer_ref_reply(self):
        ext = FakeExt()
        out = execute(ext, "send_message",
                      {"chat": "41", "text": "你好", "footer": "伪造", "reply_to": "m9",
                       "reply_mode": "quote", "extra": 1}, "req-1")
        self.assertEqual(ext.send_calls[0], {"ref": "req-1", "chat": "41", "footer": FOOTER,
                                              "reply_to": "m9", "reply_mode": "quote", "text": "你好"})
        self.assertEqual(out["items"][0], {"message_id": "sent-1"})
        self.assertIn("sent-1", out["text"])
    def test_caller_footer_never_used_and_mode_validated(self):
        ext = FakeExt()
        execute(ext, "send_message", {"chat": "41", "text": "x", "footer": "伪造尾标"})
        self.assertEqual(ext.send_calls[0]["footer"], FOOTER)
        with self.assertRaises(peer.Error):
            execute(FakeExt(), "send_message", {"chat": "41", "text": "x", "reply_mode": "nope"})
    def test_send_message_footer_can_be_disabled(self):
        ext = FakeExt()
        execute(ext, "send_message", {"chat": "41", "text": "x", "ai_footer": False})
        self.assertEqual(ext.send_calls[0]["footer"], "")
        self.assertEqual(ext.send_calls[0]["text"], "x")
        execute(ext, "send_message", {"chat": "41", "text": "x", "ai_footer": False}, footer=HOST_FOOTER)
        self.assertEqual(ext.send_calls[1]["footer"], "")
        with self.assertRaisesRegex(peer.Error, "ai_footer"):
            execute(ext, "send_message", {"chat": "41", "text": "x", "ai_footer": "maybe"})
        self.assertEqual(len(ext.send_calls), 2)

    def test_send_message_uses_host_rendered_footer_verbatim(self):
        ext = FakeExt()
        execute(ext, "send_message", {"chat": "41", "text": "你好", "footer": "伪造尾标"}, "req-host",
                footer=HOST_FOOTER)
        self.assertEqual(ext.send_calls[0]["footer"], HOST_FOOTER)
        self.assertEqual(ext.send_calls[0]["text"], "你好")

    def test_action_does_not_dedupe_but_ext_send_claims_ref(self):
        ext = FakeExt()
        for _ in range(2):
            execute(ext, "send_message", {"chat": "41", "text": "x"}, "same")
        self.assertEqual(len(ext.send_calls), 2)  # delegation: ext.send owns idempotency
    def test_real_ext_send_claims_ref_once(self):
        from main import Extension
        with tempfile.TemporaryDirectory() as data:
            ext = Extension()
            ext.data, ext.account, ext.backend = data, "acc", types.SimpleNamespace()
            ext.lark = types.SimpleNamespace(NotSent=type("N", (Exception,), {}),
                                             Unsure=type("U", (Exception,), {}))
            posts = []

            class B:
                def post(self, chat, text, footer, reply_to="", reply_mode="", **kw):
                    posts.append((chat, text, footer, reply_to, reply_mode))
                    return "mid-%d" % len(posts)

            ext.backend = B()
            args = {"chat": "41", "text": "同一条"}
            r1, r2, r3 = (execute(ext, "send_message", args, "ref-1"),
                          execute(ext, "send_message", args, "ref-1"),
                          execute(ext, "send_message", args, "ref-2"))
            self.assertEqual(len(posts), 2)
            self.assertEqual([r["items"][0]["message_id"] for r in (r1, r2, r3)],
                             ["mid-1", "mid-1", "mid-2"])
            self.assertEqual(posts[0][2], FOOTER)

            ext.handle("connector.actions.do", {
                "name": "send_message",
                "args": {"chat": "41", "text": "带宿主尾标"},
                "footer": HOST_FOOTER,
                "request_id": "ref-host-footer",
            })
            self.assertEqual(posts[-1][2], HOST_FOOTER)

class MediaPathTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.data = self.tmp.name
        self.img = write_file(os.path.join(self.data, "a.png"), b"PNGDATA")
        self.file = write_file(os.path.join(self.data, "b.pdf"), b"PDFDATA")
    def test_images_blob_marker_and_text(self):
        ext = FakeExt(data=self.data)
        out = execute(ext, "send_images", {"chat": "41", "paths": self.img}, "r-img")
        p = ext.send_calls[0]
        self.assertEqual((p["ref"], p["footer"], p["text"]), ("r-img", FOOTER, FOOTER))
        blob = p["images"][0]
        self.assertEqual((blob["name"], blob["mime"], base64.b64decode(blob["data"])),
                         ("a.png", "image/png", b"PNGDATA"))
        self.assertNotIn("files", p)
        self.assertIn("1 个图片", out["text"])
        ext2 = FakeExt()
        execute(ext2, "send_images", {"chat": "41", "paths": self.img, "text": "看图"})
        self.assertEqual(ext2.send_calls[0]["text"], "看图")
    def test_media_uses_host_rendered_footer_verbatim(self):
        for kind, path in (("images", self.img), ("files", self.file)):
            with self.subTest(kind=kind):
                ext = FakeExt(data=self.data)
                execute(ext, "send_" + kind, {"chat": "41", "paths": path}, "r-host-" + kind,
                        footer=HOST_FOOTER)
                self.assertEqual((ext.send_calls[0]["text"], ext.send_calls[0]["footer"]),
                                 (HOST_FOOTER, HOST_FOOTER))
                ext2 = FakeExt(data=self.data)
                execute(ext2, "send_" + kind, {"chat": "41", "paths": path, "text": "说明"}, "r-host2-" + kind,
                        footer=HOST_FOOTER)
                self.assertEqual((ext2.send_calls[0]["text"], ext2.send_calls[0]["footer"]),
                                 ("说明", HOST_FOOTER))

    def test_media_only_with_footer_disabled_has_no_caption(self):
        for kind, path in (("images", self.img), ("files", self.file)):
            with self.subTest(kind=kind):
                ext = FakeExt()
                execute(ext, "send_" + kind, {"chat": "41", "paths": path, "ai_footer": False})
                self.assertEqual((ext.send_calls[0]["text"], ext.send_calls[0]["footer"]), ("", ""))
                self.assertTrue(ext.send_calls[0][kind])

    def test_file_digests_follow_the_content(self):
        paths = "%s\n%s" % (self.img, self.file)
        first = execute(FakeExt(), "file_digests", {"paths": paths})["text"]
        self.assertEqual(first, execute(FakeExt(), "file_digests", {"paths": paths})["text"])
        self.assertEqual([line.split(" ", 1)[1] for line in first.splitlines()], [self.img, self.file])
        with open(self.file, "ab") as handle:
            handle.write(b"x")
        self.assertNotEqual(first, execute(FakeExt(), "file_digests", {"paths": paths})["text"])
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(), "file_digests", {"paths": "/nonexistent"})
        self.assertEqual(cm.exception.code, "invalid_params")

    def test_checked_send_only_sends_what_was_digested(self):
        for kind in ("images", "files"):
            for change in ("none", "overwrite", "symlink", "second", "fewer", "during send"):
                with self.subTest(kind=kind, change=change):
                    first = write_file(os.path.join(self.data, "first.png"), b"AAA")
                    second = write_file(os.path.join(self.data, "second.png"), b"BBB")
                    other = write_file(os.path.join(self.data, "other.png"), b"XXX")
                    self.addCleanup(lambda: os.path.lexists(first) and os.remove(first))
                    paths = first + "\n" + second
                    digests = execute(FakeExt(), "file_digests", {"paths": paths})["text"]
                    ext = FakeExt(data=self.data)
                    if change == "overwrite":
                        write_file(first, b"XXX")
                    elif change == "symlink":
                        os.remove(first)
                        os.symlink(other, first)
                    elif change == "second":
                        write_file(second, b"XXX")
                    elif change == "fewer":
                        digests = digests.splitlines()[0]
                    elif change == "during send":
                        send = ext.send
                        def overwritten(params):
                            write_file(first, b"XXX")
                            return send(params)
                        ext.send = overwritten
                    args = {"chat": "41", "paths": paths}
                    if change in ("none", "during send"):
                        confirmed(ext, "send_" + kind, args, digests=digests)
                        self.assertEqual([base64.b64decode(b["data"]) for b in ext.send_calls[0][kind]], [b"AAA", b"BBB"])
                    else:
                        with self.assertRaises(peer.Error) as cm:
                            confirmed(ext, "send_" + kind, args, digests=digests)
                        self.assertEqual((cm.exception.code, cm.exception.message),
                                         ("invalid_params", "文件内容在确认之后变了"))
                        self.assertEqual(ext.send_calls, [])
                    if os.path.islink(first):
                        os.remove(first)

    def test_checked_send_reads_each_file_once_and_needs_digests(self):
        digests = execute(FakeExt(), "file_digests", {"paths": self.file})["text"]
        opened, real = [], open
        def counting(path, *args, **kwargs):
            opened.append(path)
            return real(path, *args, **kwargs)
        with patch.object(aa, "open", counting, create=True):
            confirmed(FakeExt(data=self.data), "send_files", {"chat": "41", "paths": self.file}, digests=digests)
        self.assertEqual(opened.count(self.file), 1)
        ext = FakeExt(data=self.data)
        with self.assertRaises(peer.Error) as cm:
            confirmed(ext, "send_files", {"chat": "41", "paths": self.file}, digests="")
        self.assertEqual((cm.exception.code, ext.send_calls), ("invalid_params", []))

    def test_confirmed_runs_as_the_plain_action(self):
        plain, checked = FakeExt(), FakeExt()
        args = {"chat": "41", "text": "你好", "reply_to": "m9"}
        self.assertEqual(execute(plain, "send_message", args, footer=HOST_FOOTER), confirmed(checked, "send_message", args))
        self.assertEqual(plain.send_calls, checked.send_calls)

    def test_confirmed_does_nothing_for_another_account_or_offline(self):
        doc = {"token": "T", "feed_id": "1", "comment": "c1", "text": "好"}
        for action, args in (("send_message", {"chat": "41", "text": "你好"}), ("recall_message", {"chat": "41", "message_id": "m1"}),
                             ("reply_doc_comment", doc)):
            for code in ("not_ready", "not_signed_in", "account_changed"):
                with self.subTest(action=action, code=code):
                    ext = FakeExt()
                    ext.documents = FakeDocs()
                    account = "feishu:u1"
                    if code == "account_changed":
                        account = "feishu:u2"
                    else:
                        ext._backend = lambda: (_ for _ in ()).throw(err(code, "飞书正在启动连接"))
                    with self.assertRaises(peer.Error) as cm:
                        confirmed(ext, action, args, account=account)
                    self.assertEqual(cm.exception.code, code if code == "account_changed" else "not_connected")
                    self.assertEqual((ext.send_calls, ext.backend.native_inbox.calls, ext.documents.calls), ([], [], []))
        with self.assertRaises(peer.Error) as cm:  # document comments are still loading
            confirmed(FakeExt(), "reply_doc_comment", doc)
        self.assertEqual(cm.exception.code, "not_connected")

    def test_confirmed_leaves_the_actions_own_errors_alone(self):
        for code in ("not_ready", "not_signed_in", "uncertain"):
            ext = FakeExt(send_error=err(code, "这条消息正在发送"))
            with self.assertRaises(peer.Error) as cm:
                confirmed(ext, "send_message", {"chat": "41", "text": "你好"})
            self.assertEqual(cm.exception.code, code)

    def test_files_blob_limit_and_injection(self):
        self.assertGreater(aa._file_limit(), 0)
        ext = FakeExt()
        execute(ext, "send_files", {"chat": "41", "paths": self.file}, "r-file")
        p = ext.send_calls[0]
        self.assertEqual(p["text"], FOOTER)
        blob = p["files"][0]
        self.assertEqual((blob["name"], blob["mime"], base64.b64decode(blob["data"])),
                         ("b.pdf", "application/pdf", b"PDFDATA"))
        fake_mod = types.ModuleType("lark_files")
        fake_mod.FILE_MOST = 4
        with patch.dict(sys.modules, {"lark_files": fake_mod}):
            with self.assertRaises(peer.Error) as cm:
                execute(FakeExt(), "send_files", {"chat": "41", "paths": self.file})
        self.assertEqual(cm.exception.code, "invalid_params")
    def test_newline_paths_dedup_and_validation(self):
        other = write_file(os.path.join(self.data, "c.txt"), b"ccc")
        ext = FakeExt()
        execute(ext, "send_files", {"chat": "41",
                                    "paths": "\n%s\n%s\n%s\n" % (self.file, other, self.file)})
        self.assertEqual([b["name"] for b in ext.send_calls[0]["files"]], ["b.pdf", "c.txt"])
        cases = [os.path.relpath(self.img), os.path.join(self.data, "nope"), self.data,
                 write_file(os.path.join(self.data, "empty"), b"")]
        for path in cases:
            with self.subTest(path=path):
                with self.assertRaises(peer.Error):
                    execute(FakeExt(), "send_images", {"chat": "41", "paths": path})
        with self.assertRaises(peer.Error):
            execute(FakeExt(), "send_images", {"chat": "41", "paths": "  \n "})
    def test_image_size_limit(self):
        big = write_file(os.path.join(self.data, "big.png"), b"x" * 11)
        with patch.object(aa, "_image_limits", return_value=(10, 100)):
            with self.assertRaises(peer.Error) as cm:
                execute(FakeExt(), "send_images", {"chat": "41", "paths": big})
        self.assertIn("单个图片不能超过", cm.exception.message)
        self.assertIn("big.png", cm.exception.message)

class DownloadTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.data = self.tmp.name
    def test_write_0600_atomic_under_data(self):
        backend = FakeBackend(FakeHistory(media={"mime": "image/png", "data": base64.b64encode(b"\x89PNG").decode()}))
        out = execute(FakeExt(backend, data=self.data), "download_media",
                      {"chat": "41", "message_id": "8002", "key": "img_v3_x", "name": "图.png"})
        self.assertEqual(backend.history.media_calls, [("41", "8002", "img_v3_x")])
        f = out["files"][0]
        self.assertTrue(os.path.isabs(f["path"]) and f["path"].startswith(os.path.join(self.data, "downloads")))
        with open(f["path"], "rb") as h:
            self.assertEqual(h.read(), b"\x89PNG")
        self.assertEqual(stat.S_IMODE(os.stat(f["path"]).st_mode), 0o600)
        self.assertEqual(os.listdir(os.path.join(self.data, "downloads")), ["图.png"])
    def test_traversal_name_confined_and_fallback(self):
        out = execute(FakeExt(data=self.data), "download_media",
                      {"chat": "41", "message_id": "1", "key": "k", "name": "../../evil.sh"})
        path = out["files"][0]["path"]
        self.assertEqual(os.path.basename(path), "evil.sh")
        self.assertTrue(path.startswith(os.path.join(self.data, "downloads")))
        self.assertFalse(os.path.exists(os.path.join(self.data, "evil.sh")))
        out2 = execute(FakeExt(data=self.data), "download_media",
                       {"chat": "41", "message_id": "8002", "key": "img_v3_example"})
        name = os.path.basename(out2["files"][0]["path"])
        self.assertTrue(name.startswith("media-8002-img_v3_example") and name.endswith(".txt"))
        out3 = execute(FakeExt(data=self.data), "download_media",
                       {"chat": "41", "message_id": "1", "key": "k", "name": "x." + "a" * 130})
        self.assertLessEqual(len(os.path.basename(out3["files"][0]["path"])), aa.NAME_MOST)
    def test_bad_base64_and_peer_error(self):
        b = FakeBackend(FakeHistory(media={"mime": "text/plain", "data": "not base64!!"}))
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(b, data=self.data), "download_media",
                    {"chat": "41", "message_id": "1", "key": "k"})
        self.assertEqual(cm.exception.code, "invalid_params")
        b2 = FakeBackend(FakeHistory(error=err("media_forbidden", "没有权限")))
        with self.assertRaises(peer.Error) as cm:
            execute(FakeExt(b2, data=self.data), "download_media",
                    {"chat": "41", "message_id": "1", "key": "k"})
        self.assertEqual(cm.exception.code, "media_forbidden")

class ReadMappingTests(unittest.TestCase):
    def setUp(self):
        self.backend = FakeBackend()
        self.ext = FakeExt(self.backend)
    def test_get_chat_merge_and_unknown(self):
        out = execute(self.ext, "get_chat", {"chat": "41"})
        self.assertEqual(self.backend.chats_calls, [["41"]])
        self.assertEqual(self.backend.unread_calls, [["41"]])
        item = out["items"][0]
        self.assertEqual((item["info"]["name"], item["unread"]["unread"]), ("测试群", 3))
        self.assertIn("未读 3", out["text"])
        self.backend.chats, self.backend.unread_map = {}, {}
        with self.assertRaises(peer.Error):
            execute(self.ext, "get_chat", {"chat": "999"})
    def test_read_messages_before(self):
        out = execute(self.ext, "read_messages", {"chat": "41", "before": "c0"})
        self.assertEqual(self.backend.recent_calls, [("41", "c0")])
        self.assertEqual(out["items"][0]["messages"][0]["id"], "m1")
        self.assertIn("你好", out["text"])
    def test_read_message_uses_render(self):
        rendered = {"id": "m1", "sender_name": "乙", "text": "正文", "preview": "正文"}
        with patch.object(aa.actions, "_pull_message", return_value={"id": "m1"}) as pull, \
                patch.object(self.backend, "history", create=True) as history:
            history.render_rows.return_value = [rendered]
            out = execute(self.ext, "read_message", {"chat": "41", "message_id": "m1"})
        pull.assert_called_once_with(self.backend, "41", "m1")
        history.render_rows.assert_called_once_with("41", [{"id": "m1"}])
        self.assertEqual(out["items"][0]["text"], "正文")
        self.assertIn("乙", out["text"])
    def test_topic_readers_emojis(self):
        with self.assertRaises(peer.Error):
            execute(self.ext, "read_topic", {"chat": "41"})
        self.backend.native_inbox.result = {"messages": [{"id": "t1"}]}
        out = execute(self.ext, "read_topic", {"chat": "41", "thread_id": "t1"})
        self.assertEqual(self.backend.native_inbox.calls[0],
                         {"action": "topic", "chat_id": "41", "thread_id": "t1", "message_id": ""})
        self.assertEqual(len(out["items"][0]["messages"]), 1)
        self.backend.native_inbox.result = {"group_readers": {"read": [{"name": "a"}], "unread": []}}
        out = execute(self.ext, "message_readers", {"chat": "41", "message_id": "m9"})
        self.assertEqual(self.backend.native_inbox.calls[-1]["action"], "readers")
        self.assertIn("已读 1 人", out["text"])
        out = execute(self.ext, "list_emojis", {})
        self.assertEqual(out["items"][0]["emoji"][0]["key"], "THUMBSUP")
    def test_mark_read_split_and_max_unread(self):
        execute(self.ext, "mark_read", {"chats": "41,42\n43", "max_unread": 2})
        self.assertEqual(self.backend.mark_calls[0], (["41", "42", "43"], {"41": 2, "42": 2, "43": 2}))
        with self.assertRaises(peer.Error):
            execute(self.ext, "mark_read", {"chats": "41", "max_unread": {"41": 5}})
        out = execute(self.ext, "mark_read", {"chats": "41"})
        self.assertEqual(out["items"][0]["failed"], {"99": "飞书里没有这个会话"})
        self.assertIn("失败", out["text"])

class ActionMappingTests(unittest.TestCase):
    def setUp(self):
        self.backend = FakeBackend()
        self.ext = FakeExt(self.backend)
    def test_native_actions_payloads(self):
        execute(self.ext, "recall_message", {"chat": "41", "message_id": "m1"})
        self.assertEqual(self.backend.native_inbox.calls[-1]["action"], "recall")
        execute(self.ext, "react_message",
                {"chat": "41", "message_id": "m1", "key": "THUMBSUP", "active": True})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "reaction", "chat_id": "41", "message_id": "m1",
                          "key": "THUMBSUP", "active": True})
        execute(self.ext, "forward_message", {"chat": "41", "message_id": "m1", "target": "77"})
        self.assertEqual(self.backend.native_inbox.calls[-1]["target"], "77")
        execute(self.ext, "forward_topic",
                {"chat": "41", "thread_id": "t1", "target": "77", "message_id": "m1"})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "forward", "chat_id": "41", "thread_id": "t1",
                          "target": "77", "message_id": "m1"})
        execute(self.ext, "subscribe_topic", {"chat": "41", "thread_id": "t1", "active": False})
        self.assertFalse(self.backend.native_inbox.calls[-1]["active"])
        with self.assertRaises(peer.Error):
            execute(self.ext, "react_message",
                    {"chat": "41", "message_id": "m1", "key": "k", "active": "maybe"})
    def test_card_action_params(self):
        execute(self.ext, "card_action",
                {"chat": "41", "message_id": "m1", "action_id": "a1", "value": "v", "params": '{"x": 1}'})
        call = self.backend.inbox_action_calls[0]
        self.assertEqual((call["params"], call["action_id"], call["value"]), ({"x": 1}, "a1", "v"))
        execute(self.ext, "card_action",
                {"chat": "41", "message_id": "m1", "action_id": "a1", "params": {"y": 2}})
        self.assertEqual(self.backend.inbox_action_calls[1]["params"], {"y": 2})
        with self.assertRaises(peer.Error):
            execute(self.ext, "card_action",
                    {"chat": "41", "message_id": "m1", "action_id": "a", "params": "{bad"})
    def test_calendar_rsvp(self):
        for response in ("accept", "decline", "tentative"):
            execute(self.ext, "calendar_rsvp",
                    {"chat": "41", "message_id": "m1", "response": response.upper()})
            call = self.backend.inbox_action_calls[-1]
            self.assertEqual((call["kind"], call["value"], call["action_id"]),
                             ("calendar", response, "cal:rsvp"))
        with self.assertRaises(peer.Error):
            execute(self.ext, "calendar_rsvp", {"chat": "41", "message_id": "m1", "response": "maybe"})

    def test_list_chat_members_and_urgent_message(self):
        self.backend.native_inbox.result = {
            "members": [{"id": "u2", "name": "林溪", "sms_phone": True}],
            "can_at_all": True,
        }
        out = execute(self.ext, "list_chat_members", {"chat": "41", "query": "林", "limit": 20})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "members", "chat_id": "41", "query": "林", "limit": 20})
        self.assertIn("林溪(u2)", out["text"])
        self.assertIn("支持 @所有人", out["text"])

        with self.assertRaises(peer.Error) as cm:
            execute(self.ext, "urgent_message", {"chat": "41", "message_id": "m1", "type": "sms"})
        self.assertEqual(cm.exception.code, "invalid_params")
        self.assertIn("confirm_disturb", cm.exception.message)

        self.backend.native_inbox.result = {
            "urgent": {"type": "app", "status": "ok", "chatter_ids": ["u2"], "skipped_ids": []}
        }
        out2 = execute(self.ext, "urgent_message", {"chat": "41", "message_id": "m1", "users": "u2"})
        self.assertEqual(self.backend.native_inbox.calls[-1], {
            "action": "urgent", "chat_id": "41", "message_id": "m1",
            "urgent_type": "app", "user_ids": ["u2"],
        })
        self.assertIn("应用内加急（确认 1 人）", out2["text"])

        self.backend.native_inbox.result = {
            "urgent": {"type": "phone", "status": "partial", "chatter_ids": [], "skipped_ids": ["u2"], "unconfirmed_ids": ["u3"]}
        }
        out3 = execute(self.ext, "urgent_message", {
            "chat": "41", "message_id": "m1", "users": "u2,u3", "type": "phone", "confirm_disturb": True,
        })
        self.assertEqual(self.backend.native_inbox.calls[-1]["urgent_type"], "phone")
        self.assertIn("确认 0 人", out3["text"])
        self.assertIn("跳过 1 人", out3["text"])
        self.assertIn("未确认 1 人", out3["text"])

        with self.assertRaisesRegex(peer.Error, "200"):
            execute(self.ext, "urgent_message", {
                "chat": "41", "message_id": "m1",
                "users": ",".join(str(100 + i) for i in range(201)),
            })

    def test_search_users_and_add_chat_members(self):
        self.backend.native_inbox.result = {
            "users": [
                {"id": "1001", "name": "林溪", "email": "linxi@example.com"},
                {"id": "1002", "name": "林溪", "email": "linxi2@example.com", "cross_tenant": True},
            ],
            "total": 2,
            "has_more": False,
            "truncated": False,
            "partial_failure": False,
            "incomplete": False,
        }
        out = execute(self.ext, "search_users", {"query": "林溪", "limit": 50})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "search_users", "query": "林溪", "limit": 20})
        self.assertIn("找到 2 名飞书用户", out["text"])
        self.assertIn("林溪(1001)", out["text"])
        self.assertNotIn("结果不全", out["text"])

        # Incomplete search result (single returned user, total=2, has_more=True) MUST warn against unique match.
        self.backend.native_inbox.result = {
            "users": [{"id": "1001", "name": "林溪"}],
            "total": 2,
            "has_more": True,
            "truncated": True,
            "partial_failure": False,
            "incomplete": True,
        }
        inc_out = execute(self.ext, "search_users", {"query": "林溪"})
        self.assertIn("找到 2 名飞书用户（返回 1 人）", inc_out["text"])
        self.assertIn("结果不全", inc_out["text"])
        self.assertIn("禁止据此判定唯一候选", inc_out["text"])

        # Incomplete empty search result MUST NOT claim no matches.
        self.backend.native_inbox.result = {
            "users": [],
            "total": 0,
            "has_more": False,
            "truncated": False,
            "partial_failure": True,
            "incomplete": True,
        }
        inc_empty = execute(self.ext, "search_users", {"query": "林溪"})
        self.assertIn("结果不全", inc_empty["text"])
        self.assertIn("禁止据此判定无匹配", inc_empty["text"])

        self.backend.native_inbox.result = {"users": [], "total": 0, "truncated": False, "incomplete": False}
        empty_out = execute(self.ext, "search_users", {"query": "不存在"})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "search_users", "query": "不存在", "limit": 10})
        self.assertIn("未找到", empty_out["text"])

        with self.assertRaises(peer.Error) as cm:
            execute(self.ext, "search_users", {"query": "  "})
        self.assertEqual(cm.exception.code, "invalid_params")

        self.backend.native_inbox.result = {
            "added": {
                "status": "ok",
                "chat": "41",
                "added_ids": ["1001", "1002"],
                "unconfirmed_ids": [],
                "results": [
                    {"id": "1001", "name": "林溪", "confirmed": True},
                    {"id": "1002", "name": "苏航", "confirmed": True},
                ],
                "method": "chats.PutChatChatterRequest",
            }
        }
        add_out = execute(self.ext, "add_chat_members", {"chat": "41", "users": "1001, 1002\n1001"})
        self.assertEqual(self.backend.native_inbox.calls[-1],
                         {"action": "add_members", "chat_id": "41", "user_ids": ["1001", "1002"]})
        self.assertIn("已确认 2 名成员进入群 41", add_out["text"])
        self.assertIn("林溪(1001)", add_out["text"])

        # Partial confirmation reports confirmed & unconfirmed separately; never assumes all succeeded.
        self.backend.native_inbox.result = {
            "added": {
                "status": "partial",
                "chat": "41",
                "added_ids": ["1001"],
                "unconfirmed_ids": ["1002"],
                "results": [
                    {"id": "1001", "name": "林溪", "confirmed": True},
                    {"id": "1002", "confirmed": False},
                ],
            }
        }
        part_out = execute(self.ext, "add_chat_members", {"chat": "41", "users": "1001,1002"})
        self.assertIn("已确认入群 1 人", part_out["text"])
        self.assertIn("未确认入群 1 人", part_out["text"])

        # Zero confirmed reports unconfirmed (never falls back to requested uids as added).
        self.backend.native_inbox.result = {
            "added": {"status": "unconfirmed", "chat": "41", "added_ids": [], "unconfirmed_ids": ["1001", "1002"]}
        }
        unc_out = execute(self.ext, "add_chat_members", {"chat": "41", "users": "1001,1002"})
        self.assertIn("未确认任何目标成员入群", unc_out["text"])
        self.assertNotIn("已确认", unc_out["text"])

        # Empty/malformed backend payload MUST raise uncertain (never fall back to requested uids).
        for bad_payload in ({}, {"added": {}}, {"added": {"added_ids": [], "unconfirmed_ids": []}}):
            self.backend.native_inbox.result = bad_payload
            with self.assertRaises(peer.Error) as cm:
                execute(self.ext, "add_chat_members", {"chat": "41", "users": "1001,1002"})
            self.assertEqual(cm.exception.code, "uncertain")

        for bad_args in (
            {"chat": "41", "users": "ou_abc123"},
            {"chat": "41", "users": "0"},
            {"chat": "41", "users": " , \n "},
            {"chat": "41", "users": ",".join(str(100 + i) for i in range(21))},
        ):
            with self.subTest(bad_args=bad_args):
                with self.assertRaises(peer.Error) as cm:
                    execute(self.ext, "add_chat_members", bad_args)
                self.assertEqual(cm.exception.code, "invalid_params")

class SmokeTests(unittest.TestCase):
    def test_every_action_runs_and_is_json_safe(self):
        with tempfile.TemporaryDirectory() as data:
            backend = FakeBackend()
            ext = FakeExt(backend, data=data)
            ext.documents = FakeDocs(result={"comments": [], "draft": "d", "status": "read"})
            backend.doc_feed = types.SimpleNamespace(refresh=lambda c, f: ({"type": 22, "url": "u"}, {}))
            blob = write_file(os.path.join(data, "a.png"), b"x")
            args = {
                "get_chat": {"chat": "41"}, "read_messages": {"chat": "41"},
                "read_topic": {"chat": "41", "thread_id": "t"},
                "download_media": {"chat": "41", "message_id": "m", "key": "k"},
                "send_message": {"chat": "41", "text": "hi"},
                "send_images": {"chat": "41", "paths": blob}, "send_files": {"chat": "41", "paths": blob},
                "edit_message": {"chat": "41", "message_id": "90", "text": "更新"},
                "recall_message": {"chat": "41", "message_id": "m"},
                "react_message": {"chat": "41", "message_id": "m", "key": "k", "active": True},
                "forward_message": {"chat": "41", "message_id": "m", "target": "7"},
                "forward_topic": {"chat": "41", "thread_id": "t", "target": "7"},
                "subscribe_topic": {"chat": "41", "thread_id": "t", "active": True},
                "mark_read": {"chats": "41"}, "message_readers": {"chat": "41", "message_id": "m"},
                "list_chat_members": {"chat": "41"},
                "search_users": {"query": "测试"},
                "add_chat_members": {"chat": "41", "users": "1001"},
                "urgent_message": {"chat": "41", "message_id": "m", "users": "u2"},
                "list_emojis": {}, "card_action": {"chat": "41", "message_id": "m", "action_id": "a"},
                "calendar_rsvp": {"chat": "41", "message_id": "m", "response": "accept"},
                "read_doc_comments": {"token": "T", "feed_id": "1"},
                "draft_doc_reply": {"token": "T", "feed_id": "1"},
                "reply_doc_comment": {"token": "T", "feed_id": "1", "comment": "c", "text": "t"},
                "set_doc_comment_status": {"token": "T", "feed_id": "1", "comment": "c", "solved": True},
                "mark_doc_read": {"token": "T", "feed_id": "1", "notices": "1"}}
            with patch.object(aa.lark_edit, "edit"), patch.object(aa.actions, "_pull_message", return_value={}), \
                    patch.object(backend.history, "render_rows", create=True, return_value=[{"id": "m", "text": "x"}]):
                for name, arg in args.items():
                    with self.subTest(name=name):
                        backend.native_inbox.result = (
                            {"added": {"status": "ok", "chat": "41", "added_ids": ["1001"], "unconfirmed_ids": []}}
                            if name == "add_chat_members" else {}
                        )
                        if name == "draft_doc_reply":
                            with self.assertRaises(peer.Error) as cm:
                                execute(ext, name, arg, "smoke-" + name)
                            self.assertEqual(cm.exception.code, "hub_upgrade_required")
                            continue
                        out = execute(ext, name, arg, "smoke-" + name)
                        self.assertIsInstance(out["text"], str)
                        json.dumps(out, ensure_ascii=False)
                json.dumps(execute(ext, "read_message", {"chat": "41", "message_id": "m"}))

if __name__ == "__main__":
    unittest.main()
