"""Agent document action tests with real validation and no network."""
import pathlib
import sys
import types
import unittest
from unittest.mock import patch

HERE = pathlib.Path(__file__).parent
sys.path.insert(0, str(HERE.parent / "pkg" / "adapter"))
sys.path.insert(0, str(HERE))

import doc_inbox  # noqa: E402
import peer  # noqa: E402
import test_agent_actions as fixtures  # noqa: E402

FakeBackend = fixtures.FakeBackend
FakeDocs = fixtures.FakeDocs
FakeExt = fixtures.FakeExt
FOOTER = fixtures.FOOTER
err = fixtures.err
execute = fixtures.execute


class DocTests(unittest.TestCase):
    def setUp(self):
        self.backend = FakeBackend()
        self.docs = FakeDocs(result={"comments": [], "draft": "草稿正文"})
        self.ext = FakeExt(self.backend)
        self.ext.documents = self.docs
        self.backend.doc_feed = types.SimpleNamespace(
            refresh=lambda client, feed_id: ({"type": 22, "url": "https://x/docx/TOK", "token": "TOK"}, {}))
    def req(self, index=-1):
        return self.docs.calls[index][1]
    def test_list_resolves_source_and_comment_variants(self):
        execute(self.ext, "read_doc_comments", {"account": "feishu:u1", "token": "TOK", "feed_id": "123"})
        self.assertEqual(self.req(0)["action"], "list")
        self.assertEqual(self.req(0)["source"],
                         {"account": "feishu:u1", "token": "TOK", "feed_id": "123",
                          "type": 22, "url": "https://x/docx/TOK"})
        execute(self.ext, "read_doc_comments", {"token": "TOK", "feed_id": "1", "comment": "c1"})
        self.assertEqual(self.req()["action"], "replies")
        execute(self.ext, "read_doc_comments",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "cursor": "cur"})
        self.assertEqual((self.req()["action"], self.req()["cursor"]), ("replies", "cur"))
    def test_draft_reply_refs_and_status_read(self):
        with self.assertRaises(peer.Error) as draft_err:
            execute(self.ext, "draft_doc_reply",
                    {"token": "TOK", "feed_id": "1", "hint": "更简短", "context": "原文"}, "req-doc-1")
        self.assertEqual(draft_err.exception.code, "hub_upgrade_required")
        self.assertIn("升级 Duomu 主站", draft_err.exception.message)
        inbox = doc_inbox.DocumentInbox.__new__(doc_inbox.DocumentInbox)
        with self.assertRaises(peer.Error) as gen_err:
            inbox.action(self.backend, {"source": {"account": "feishu:u1", "token": "TOK", "feed_id": "1"},
                                        "action": "generate", "ref": "r1"})
        self.assertEqual(gen_err.exception.code, "hub_upgrade_required")
        self.assertEqual(inbox.action(self.backend, {"source": {"account": "feishu:u1", "token": "TOK", "feed_id": "1"},
                                                     "action": "cancel_draft", "ref": "r1"}), {})
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": "收到"}, "req-doc-2")
        self.assertEqual((self.req()["action"], self.req()["ref"], self.req()["comment"]),
                         ("reply", "req-doc-2", "c1"))
        self.assertEqual(self.req()["text"], "收到\n\n" + FOOTER)
        marked = "收到\n\n" + FOOTER
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": marked}, "req-doc-3")
        self.assertEqual(self.req()["text"], marked)
        execute(self.ext, "set_doc_comment_status",
                {"token": "T", "feed_id": "1", "comment": "c", "solved": True})
        self.assertEqual(self.req()["action"], "resolve")
        execute(self.ext, "set_doc_comment_status",
                {"token": "T", "feed_id": "1", "comment": "c", "solved": False})
        self.assertEqual(self.req()["action"], "reopen")
        execute(self.ext, "mark_doc_read", {"token": "T", "feed_id": "1", "notices": "101,102\n103"})
        self.assertEqual((self.req()["action"], self.req()["notices"]),
                         ("read_many", ["101", "102", "103"]))
    def test_reply_without_footer(self):
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": "字" * 4000, "ai_footer": False})
        self.assertEqual(self.req()["text"], "字" * 4000)

    def test_reply_uses_host_rendered_footer_verbatim(self):
        custom = fixtures.HOST_FOOTER
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": "文档回复"}, "req-host-1",
                footer=custom)
        self.assertEqual(self.req()["text"], "文档回复\n\n" + custom)
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": "文档回复\n\n" + custom}, "req-host-2",
                footer=custom)
        self.assertEqual(self.req()["text"], "文档回复\n\n" + custom)
        execute(self.ext, "reply_doc_comment",
                {"token": "TOK", "feed_id": "1", "comment": "c1", "text": "无尾标", "ai_footer": False}, "req-host-3",
                footer=custom)
        self.assertEqual(self.req()["text"], "无尾标")

    def test_default_account_no_feed_not_ready_and_preserved_error(self):
        self.backend.client, self.backend.doc_feed = None, None
        execute(self.ext, "mark_doc_read", {"token": "T", "feed_id": "1", "notices": "1"})
        self.assertEqual(self.req()["source"]["account"], "feishu:u1")
        self.assertNotIn("type", self.req()["source"])
        self.ext.documents = None
        with self.assertRaises(peer.Error) as cm:
            execute(self.ext, "mark_doc_read", {"token": "T", "feed_id": "1", "notices": "1"})
        self.assertEqual(cm.exception.code, "not_ready")
        self.ext.documents = self.docs
        self.docs.error = err("disabled", "文档已读同步未开启")
        with self.assertRaises(peer.Error) as cm:
            execute(self.ext, "mark_doc_read", {"token": "T", "feed_id": "1", "notices": "1"})
        self.assertEqual(cm.exception.code, "disabled")


class ReplyLengthTests(unittest.TestCase):
    def setUp(self):
        self.backend = fixtures.FakeBackend()
        self.docs = fixtures.FakeDocs()
        self.ext = fixtures.FakeExt(self.backend)
        self.ext.documents = self.docs
        self.backend.doc_feed = types.SimpleNamespace(
            refresh=lambda client, feed_id: ({"type": 22, "url": "https://x/docx/TOK"}, {}))

    def accepted_text(self, request):
        inbox = doc_inbox.DocumentInbox.__new__(doc_inbox.DocumentInbox)
        sent = []
        docs = types.SimpleNamespace(
            comment=lambda token, cid, identity: {"solved": False, "whole": False},
            reply_result=lambda token, cid, text, identity: sent.append(text) or {"id": "reply"})
        identity = {"can_reply": True, "can_resolve": False, "can_reply_whole": False}
        with patch.object(inbox, "claim", return_value=(True, None)), patch.object(inbox, "finish"):
            result = inbox._comments(self.backend, self.backend.account, docs, "TOK", identity, request)
        self.assertEqual(result, {"id": "reply"})
        return sent[0]

    def send(self, text, ref):
        fixtures.execute(self.ext, "reply_doc_comment",
                         {"token": "TOK", "feed_id": "1", "comment": "c1", "text": text}, ref)
        return self.accepted_text(self.docs.calls[-1][1])

    def test_footer_budget_3985_3986_4000_passes_real_validation(self):
        suffix = "\n\n" + fixtures.FOOTER
        budget = 4000 - len(suffix)
        for size in (budget, budget + 1, 4000):
            with self.subTest(size=size):
                sent = self.send("字" * size, "req-doc-%d" % size)
                self.assertEqual(sent, "字" * budget + suffix)
                self.assertEqual(len(sent), 4000)

    def test_truncation_removes_trailing_whitespace_before_footer(self):
        suffix = "\n\n" + fixtures.FOOTER
        budget = 4000 - len(suffix)
        sent = self.send("字" * (budget - 1) + "\n尾", "req-doc-whitespace")
        self.assertEqual(sent, "字" * (budget - 1) + suffix)


if __name__ == "__main__":
    unittest.main()
