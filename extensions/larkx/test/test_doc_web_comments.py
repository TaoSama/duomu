"""Document web requests and inbox routing with fictional records."""
from pathlib import Path
from tempfile import TemporaryDirectory
import sys
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch
from urllib.parse import parse_qs, urlsplit

from requests.cookies import RequestsCookieJar, create_cookie

sys.path.insert(0, str(Path(__file__).parents[1] / "pkg" / "adapter"))

import doc_inbox
from doc_web_comments import WebDocs
from doc_web_session import WebSession, document_url
import peer

SOURCE = {"url": "https://team.feishu.cn/wiki/wiki_sample?preview_comment_id=thread",
          "token": "wiki_sample", "type": 8, "account": "feishu:reader", "feed_id": "123"}
DOC = {"obj_type": 22, "obj_token": "doc_sample"}
LINK = "https://team.feishu.cn/docx/related?a=1&b=2"
TEXT = ('阅读 <at type="22" href="https://team.feishu.cn/docx/related?a=1&amp;b=2">示例 &amp; 标题</at>'
        '<b> 本文 </b><at type="0" token="member_alias">成员</at>'
        ' <at type="22" href="javascript:alert(1)">普通文字</at>')


def response(payload=None, status=200, location=""):
    return SimpleNamespace(status_code=status, headers={"Location": location}, json=lambda: payload)


def row(rid, text="示例"):
    return {"reply_id": rid, "user_id": "reader", "content": text, "create_timestamp": 1712345678000}


def thread(*rows, **extra):
    return {"comment_id": "thread", "quote": "原文", "comment_list": list(rows), "is_whole": 1,
            "finish": 0, "position": '{"blockID":"block_sample"}', **extra}


def broadcast(*rows):
    return response({"code": 0, "data": {"data": {"comments": {"thread": thread(*rows)}, "entities": {
        "users": {"member_alias": {"uid": "reader", "display_name": "示例成员"}}}}}})


def legacy(**cookies):
    return SimpleNamespace(region=SimpleNamespace(domain="feishu.cn"), user_id="reader",
                           cookies={"session": "fixture", **cookies})


class TransportTest(unittest.TestCase):
    def setUp(self):
        self.url = document_url(SOURCE["url"])

    def test_rejects_unsafe_document_urls(self):
        for url in ["http://team.feishu.cn/docx/doc_sample", "https://feishu.cn.example.test/docx/doc_sample",
                    "https://feishu.cn@elsewhere.test/docx/doc_sample", "https://user@feishu.cn/docx/doc_sample",
                    "https://feishu.cn:444/docx/doc_sample", "https://feishu.cn\\@elsewhere.test/docx/doc_sample",
                    "https://127.0.0.1/docx/doc_sample"]:
            with self.subTest(url=url), self.assertRaises(peer.Error) as err:
                WebDocs(legacy(), {**SOURCE, "url": url}, "", Mock())
            self.assertEqual(err.exception.code, "invalid_document_url")

    def test_scoped_cookies_and_form_csrf_are_matched_to_request(self):
        jar = RequestsCookieJar()
        jar.set("session", "fixture", domain=".feishu.cn", path="/")
        jar.set("csrf_token", "csrf_example", domain=".team.feishu.cn", path="/space/")
        jar.set("isolated", "foreign", domain=".larksuite.com", path="/")
        jar.set("other_path", "hidden", domain=".team.feishu.cn", path="/different/")
        host_only = create_cookie("host_only", "hidden", domain="feishu.cn")
        host_only.domain_specified = False
        jar.set_cookie(host_only)
        resp = Mock(return_value=response({"code": 0}))
        auth = legacy()
        auth.cookies = jar
        session = WebSession(auth, self.url, resp, user_agent="Browser Fixture")
        session.api("comment/update/", form={"finish": 0}, writing=True)
        method, url = resp.call_args.args
        args = resp.call_args.kwargs
        self.assertEqual((method, urlsplit(url).path), ("POST", "/space/api/comment/update/"))
        self.assertEqual(args["cookies"], {"session": "fixture", "csrf_token": "csrf_example"})
        self.assertEqual(args["headers"]["x-csrftoken"], "csrf_example")
        self.assertEqual(args["headers"]["User-Agent"], "Browser Fixture")
        self.assertEqual(args["headers"]["Content-Type"], "application/x-www-form-urlencoded")
        self.assertEqual(args["headers"]["Referer"], "https://team.feishu.cn/wiki/wiki_sample")
        self.assertEqual(args["data"], {"finish": 0})
        self.assertFalse(args["allow_redirects"])

    def test_legacy_scopes_session_by_region_and_never_uses_im_csrf(self):
        req = Mock(return_value=response({"code": 0, "data": {}}))
        session = WebSession(legacy(swp_csrf_token="im_only", unrelated="unused"), self.url, req)
        session.api("comment/all/", form={"biz_type": 0})
        self.assertEqual(req.call_args.kwargs["cookies"], {"session": "fixture"})
        self.assertNotIn("x-csrftoken", req.call_args.kwargs["headers"])
        with self.assertRaises(peer.Error) as err:
            session.api("comment/update/", writing=True, form={"finish": 1})
        self.assertEqual(err.exception.code, "web_unavailable")
        other = WebSession(legacy(), document_url("https://team.larksuite.com/docx/sample"), req)
        with self.assertRaises(peer.Error):
            other.api("comment/all/")
        self.assertEqual(req.call_count, 1)

    def test_document_response_can_supply_scoped_csrf(self):
        initial = response({"code": 0, "data": {}})
        initial.cookies = RequestsCookieJar()
        initial.cookies.set("csrf_token", "fresh", domain=".team.feishu.cn", path="/space/api/comment/")
        req = Mock(side_effect=[initial, response({"code": 0})])
        session = WebSession(legacy(), self.url, req)
        self.assertFalse(session.can_write("comment/update/"))
        session.api("broadcast/get_init_data/")
        self.assertTrue(session.can_write("comment/update/"))
        self.assertFalse(session.can_write("wiki/v2/tree/get_node/"))
        session.api("comment/update/", form={"finish": 1}, writing=True)
        self.assertEqual(req.call_args.kwargs["headers"]["x-csrftoken"], "fresh")

    def test_json_cookie_does_not_hide_following_session_and_csrf(self):
        auth = legacy()
        auth.cookies = RequestsCookieJar()
        for name, value in (("profile", '{"key":"value"}'), ("session", "fixture"), ("_csrf_token", "fixture_csrf")):
            auth.cookies.set(name, value, domain=".team.feishu.cn", path="/")
        req = Mock(return_value=response({"code": 0}))
        WebSession(auth, self.url, req).api("comment/update/", form={"finish": 0}, writing=True)
        self.assertEqual(req.call_args.kwargs["cookies"]["session"], "fixture")
        self.assertEqual(req.call_args.kwargs["cookies"]["_csrf_token"], "fixture_csrf")
        self.assertEqual(req.call_args.kwargs["headers"]["x-csrftoken"], "fixture_csrf")

    def test_response_cookies_require_a_domain_inside_the_region(self):
        initial = response({"code": 0, "data": {}})
        initial.cookies = RequestsCookieJar()
        for domain in (".cn", ".other.feishu.cn", ".outside.test"):
            initial.cookies.set("_csrf_token", "fixture", domain=domain, path="/")
        session = WebSession(legacy(), self.url, Mock(return_value=initial))
        session.api("broadcast/get_init_data/")
        self.assertFalse(session.can_write("comment/update/"))
        self.assertFalse(list(session.csrf_for_host(self.url.hostname)))

    def test_redirect_only_changes_host_and_rechecks_cookies(self):
        target = "https://unit.feishu.cn/space/api/comment/all/?x=1"
        req = Mock(side_effect=[response(status=302, location=target), response({"code": 0, "data": {}})])
        WebSession(legacy(csrf_token="original"), self.url, req).api("comment/all/", params={"x": 1})
        self.assertEqual(req.call_args.args[-1], target)
        self.assertEqual(req.call_args.kwargs["cookies"], {"session": "fixture"})
        for end in (target.replace("unit.feishu.cn", "external.test"), target.replace("x=1", "x=2"),
                    target.replace("comment/all", "comment/update"), target.replace("unit.feishu.cn", "unit.larksuite.com")):
            with self.subTest(end=end):
                req = Mock(return_value=response(status=302, location=end))
                with self.assertRaises(peer.Error):
                    WebSession(legacy(), self.url, req).api("comment/all/", params={"x": 1})
                self.assertEqual(req.call_count, 1)
        req = Mock(side_effect=[response(status=302, location=target),
                                response(status=302, location=target.replace("unit", "other"))])
        with self.assertRaises(peer.Error):
            WebSession(legacy(), self.url, req).api("comment/all/", params={"x": 1})
        self.assertEqual(req.call_count, 2)

    def test_bounded_throttle_retry(self):
        req = Mock(return_value=response(status=429))
        sleep = Mock()
        with self.assertRaises(peer.Error) as err:
            WebSession(legacy(), self.url, req, sleep).api("comment/all/")
        self.assertEqual(err.exception.code, "rate_limited")
        self.assertEqual(req.call_count, 3)
        self.assertEqual(sleep.call_count, 2)


class WebCommentsTest(unittest.TestCase):
    def test_web_paths_use_resolved_object_type_and_token(self):
        for path, source_type, obj_type in (("docs", 1, 2), ("mindnotes", 4, 11), ("file", 5, 12)):
            with self.subTest(path=path):
                token = f"{path}_sample"
                source = {"url": f"https://team.feishu.cn/{path}/{token}", "type": source_type}
                self.assert_web_comments(source, obj_type, token, [])
                node = {"obj_type": obj_type, "obj_token": token}
                self.assert_web_comments(SOURCE, obj_type, token, [response({"code": 0, "data": {"node": node}})])

    def assert_web_comments(self, source, obj_type, token, lookup):
        req = Mock(side_effect=[*lookup, broadcast(row("first"), row("second", "回复"))])
        docs = WebDocs(legacy(csrf_token="csrf_example"), source, "", req)
        identity = docs.load()
        result = docs.list("", None, identity)
        self.assertEqual(result["status"], "ok")
        self.assertEqual([item["id"] for item in result["comments"]], ["thread"])
        replies = result["comments"][0]["replies"]
        self.assertEqual([(reply["id"], reply["text"]) for reply in replies],
                         [("first", "示例"), ("second", "回复")])
        self.assertTrue(identity["can_reply"])
        self.assertTrue(identity["can_resolve"])
        self.assertEqual([call.args[0] for call in req.call_args_list], ["GET"] * (1 + len(lookup)))
        url = urlsplit(req.call_args.args[1])
        self.assertEqual(url.path, "/space/api/broadcast/get_init_data/")
        self.assertEqual(parse_qs(url.query),
                         {"obj_type": [str(obj_type)], "obj_token": [token], "data_type": ["COMMENT"]})

    def test_wiki_and_full_reply_merge(self):
        private = thread(row("root", TEXT), row("later", "附加回复"))
        req = Mock(side_effect=[response({"code": 0, "data": DOC}), broadcast(row("root", TEXT)),
                                response({"code": 0, "data": {"thread": private}})])
        docs = WebDocs(legacy(), SOURCE, "", req)
        identity = docs.load()
        self.assertFalse(identity["can_reply"])
        self.assertEqual([urlsplit(call.args[1]).path for call in req.call_args_list], [
            "/space/api/wiki/v2/tree/get_node/", "/space/api/broadcast/get_init_data/", "/space/api/comment/all/",
        ])
        self.assertEqual(req.call_args.kwargs["data"], {"obj_type": 22, "token": "doc_sample", "biz_type": 0})
        self.assertIn("obj_token=doc_sample", req.call_args_list[1].args[1])
        self.assertEqual(docs.list("doc_sample", None, identity)["target_type"], "docx")
        result = docs.comment("doc_sample", "thread", identity)
        self.assertEqual((result["block"], result["quote"], result["whole"], result["solved"]),
                         ("block_sample", "原文", True, False))
        self.assertEqual([reply["id"] for reply in result["replies"]], ["root", "later"])
        first = result["replies"][0]
        self.assertTrue(first["at_me"])
        self.assertTrue(first["mine"])
        self.assertEqual(first["author"], "示例成员")
        self.assertEqual(first["at"], 1712345678)
        self.assertIn("@成员", first["text"])
        self.assertIn("普通文字", first["text"])
        self.assertEqual([part for part in first["parts"] if "url" in part], [{"text": "示例 & 标题", "url": LINK, "mention": "link"}])

    def test_avatar_and_mentions_across_broadcast_and_comment_all(self):
        mine = "https://images.feishucdn.com/me.png?fixture=token"
        other = "https://images.feishucdn.com/colleague.png"
        main = row("root", '/ai <at type="0" token="member_alias">读者</at> '
                           '<at type="0" token="coworker">同事</at>')
        public = broadcast(main)
        public.json()["data"]["data"]["entities"]["users"]["member_alias"]["avatar_url"] = mine
        private = {
            "entities": {"users": {"member_alias": {"uid": "reader"},
                                   "coworker": {"name": "同事", "avatar": {"thumbnail": {"urls": [other]}}},
                                   "asset": {"avatar_key": "img_fixture"},
                                   "missing": {"avatar_url": "javascript:bad()", "avatar_key": "a/b"}}},
            "comments": {"thread": thread(main, {**row("other"), "user_id": "coworker"},
                                         {**row("asset"), "user_id": "asset"},
                                         {**row("missing"), "user_id": "missing"})},
        }
        req = Mock(side_effect=[response({"code": 0, "data": DOC}), public,
                                response({"code": 0, "data": private})])
        docs = WebDocs(legacy(), SOURCE, "", req)
        docs.load(include_author_id=True)
        root, reply, asset, missing = docs.snapshot["comments"][0]["replies"]
        self.assertEqual((root["avatar"], root["author_id"], root["text"], root["at_me"]),
                         (mine, "reader", "/ai @读者 @同事", True))
        self.assertEqual([part["mention"] for part in root["parts"] if "mention" in part], ["self", "person"])
        self.assertEqual(reply["avatar"], other)
        self.assertFalse(reply["mine"])
        self.assertTrue(asset["avatar"].startswith("https://s1-imfile.feishucdn.com/static-resource/v1/img_fixture~"))
        self.assertNotIn("avatar", missing)

    def test_empty_fields_do_not_overwrite_details_but_zero_flags_do(self):
        public = broadcast(row("root", TEXT))
        public.json()["data"]["data"]["comments"]["thread"]["finish"] = 1
        private = thread({**row("root"), "content": "", "user_id": None, "create_timestamp": ""},
                         position=None, **{"finish": 0, "is_whole": 0})
        private["quote"] = ""
        req = Mock(side_effect=[response({"code": 0, "data": DOC}), public,
                                response({"code": 0, "data": {"thread": private}})])
        docs = WebDocs(legacy(), SOURCE, "", req)
        identity = docs.load()
        item = docs.comment("doc_sample", "thread", identity)
        self.assertEqual((item["quote"], item["block"]), ("原文", "block_sample"))
        self.assertFalse(item["solved"])
        self.assertFalse(item["whole"])
        reply = item["replies"][0]
        self.assertEqual(reply["at"], 1712345678)
        self.assertTrue(reply["mine"])
        self.assertIn("示例 & 标题", reply["text"])

    def test_wiki_ignores_null_wrapper_and_null_comments_are_empty(self):
        req = Mock(side_effect=[response({"code": 0, "data": {**DOC, "obj_type": 3, "node": None}}),
                                response({"code": 0, "data": {"comments": None}})])
        docs = WebDocs(legacy(), SOURCE, "", req)
        identity = docs.load()
        self.assertEqual(docs.list("", None, identity), {"comments": [], "status": "ok", "next": "", "target_type": "sheets"})

    def test_reply_without_a_refresh_carries_no_comments(self):
        req = Mock(side_effect=[broadcast(row("root")), response({"code": 0, "data": {"reply_id": "new"}}), response(status=401)])
        docs = WebDocs(legacy(csrf_token="csrf_example"), {**SOURCE, "url": "https://team.feishu.cn/sheets/sheet_sample"}, "", req)
        result = docs.reply_result("sheet_sample", "thread", "回复", docs.load())
        self.assertEqual((result["status"], result["reply"]["id"]), ("refresh_failed", "new"))
        self.assertNotIn("comments", result)  # the hub takes these as proof that the reply is there

    def test_write_forms_and_confirmed_refresh_failure(self):
        sheet = {**SOURCE, "url": "https://team.feishu.cn/sheets/sheet_sample"}
        req = Mock(side_effect=[broadcast(row("root")), response({"code": 0, "data": {"reply_id": "new"}}),
                                broadcast(row("root"), row("new", "&lt;回复&gt;[皱眉][foo]")), response({"code": 0}), response(status=401),
                                response({"code": 0}), broadcast(row("root"))])
        docs = WebDocs(legacy(csrf_token="csrf_example"), sheet, "", req)
        identity = docs.load()
        reply = docs.reply_result("sheet_sample", "thread", "<回复>[皱眉][foo]", identity)
        self.assertEqual(reply["reply"]["id"], "new")
        self.assertEqual(reply["reply"]["text"], "<回复>[皱眉][foo]")
        self.assertEqual(len(reply["comments"][0]["replies"]), 2)
        self.assertEqual(docs.resolve("sheet_sample", "thread", True, identity),
                         {"solved": True, "status": "refresh_failed"})
        self.assertFalse(docs.resolve("sheet_sample", "thread", False, identity)["solved"])
        calls = [call for call in req.call_args_list if call.args[0] == "POST"]
        self.assertEqual([urlsplit(call.args[1]).path for call in calls], [
            "/space/api/comment/reply/add/", "/space/api/comment/update/", "/space/api/comment/update/",
        ])
        self.assertEqual([call.kwargs["data"].get("finish") for call in calls], [None, 1, 0])
        self.assertEqual(calls[0].kwargs["data"]["content"], "&lt;回复&gt;[皱眉][foo]")
        self.assertTrue(all(call.kwargs["headers"]["x-csrftoken"] == "csrf_example" for call in calls))

    def test_private_permission_returns_partial(self):
        req = Mock(side_effect=[response({"code": 0, "data": {"node": DOC}}),
                                broadcast(row("root")), response(status=403)])
        docs = WebDocs(legacy(), SOURCE, "", req)
        identity = docs.load()
        self.assertEqual(docs.list("", None, identity)["status"], "partial")


class InboxRoutingTest(unittest.TestCase):
    def setUp(self):
        self.catalog = {"emoji": [{"key": "FROWN", "label": "皱眉"}], "recent_emoji": ["FROWN"]}
        self.backend = SimpleNamespace(personal_account=lambda: SOURCE["account"], client=SimpleNamespace(auth=legacy()),
                                       emoji_picker=lambda: self.catalog)
        data = TemporaryDirectory()
        self.addCleanup(data.cleanup)
        ext = SimpleNamespace(region="feishu", account="示例账号", data=data.name)
        self.inbox = doc_inbox.DocumentInbox(ext, {})
        self.inbox.drafts = Mock()
        self.request = {"action": "list", "source": SOURCE}

    def test_lists_comments_with_scan_session(self):
        with patch("requests.request", side_effect=[response({"code": 0, "data": DOC}),
                                                    broadcast(row("root")), response({"code": 0, "data": {}})]):
            result = self.inbox.action(self.backend, self.request)
        self.assertEqual(result["comments"][0]["id"], "thread")
        self.assertEqual(result["lark"], self.catalog)

    def test_reads_emoji_catalog_without_document_metadata(self):
        request = {"action": "emoji", "source": {"account": SOURCE["account"]}}
        with patch("requests.request") as web:
            self.assertEqual(self.inbox.action(self.backend, request), {"lark": self.catalog})
            web.assert_not_called()
        request["source"]["account"] = "other"
        with self.assertRaises(peer.Error) as err:
            self.inbox.action(self.backend, request)
        self.assertEqual(err.exception.code, "account_mismatch")

    def test_snapshot_and_auto_reply_use_the_same_object_for_every_supported_type(self):
        from doc_web_comments import OBJECT_TYPES

        self.backend.client.auth = legacy(csrf_token="fixture_csrf")
        self.inbox.claim = Mock(return_value=(True, None))
        self.inbox.finish = Mock()
        for kind, obj_type in OBJECT_TYPES.items():
            for wiki in (False, True):
                with self.subTest(kind=kind, wiki=wiki):
                    prefix = "wiki" if wiki else kind
                    source = {**SOURCE, "url": f"https://unit.feishu.cn/{prefix}/sample"}
                    resolved = response({"code": 0, "data": {"obj_type": obj_type, "obj_token": "sample"}})
                    read = [resolved] if wiki else []
                    read.append(broadcast(row("root", "/ai 示例")))
                    if obj_type == 22:
                        read.append(response({"code": 0, "data": {}}))
                    with patch("requests.request", side_effect=read):
                        snapshot = self.inbox.action(self.backend, {"action": "snapshot", "source": source})
                    target = snapshot["target"]
                    self.assertEqual((target["type"], target["token"]), (obj_type, "sample"))
                    self.assertEqual(snapshot["comments"][0]["replies"][0]["author_id"], "reader")
                    write = response({"code": 0, "data": {"reply_id": "posted"}})
                    answer = "示例回评\n\n🤖 AI 代答"
                    refresh = [broadcast(row("root"), row("posted", answer))]
                    if obj_type == 22:
                        refresh.append(response({"code": 0, "data": {}}))
                    with patch("requests.request", side_effect=[*read, write, *refresh]) as req:
                        result = self.inbox.action(self.backend, {"action": "auto_reply", "source": source,
                            "target": target, "comment": "thread", "ref": "fixture-auto", "text": answer})
                    self.assertEqual(result["reply"]["id"], "posted")
                    self.assertEqual(result["reply"]["text"], answer)
                    form = req.call_args_list[len(read)].kwargs["data"]
                    self.assertEqual(form["content"], answer)
                    self.assertEqual((form["token"], form["comment_id"], form["obj_type"]), ("sample", "thread", obj_type))

    def test_conflicting_webdocs_author_is_unknown(self):
        private = thread({**row("root"), "user_id": "other"})
        returned = [response({"code": 0, "data": DOC}), broadcast(row("root")),
                    response({"code": 0, "data": {"thread": private}})]
        with patch("requests.request", side_effect=returned):
            snapshot = self.inbox.action(self.backend, {"action": "snapshot", "source": SOURCE})
        root = snapshot["comments"][0]["replies"][0]
        self.assertEqual(root["author_id"], "")
        self.assertFalse(root["mine"])

    def test_auto_reply_rejects_changed_target_and_reports_web_write_failures(self):
        source = {**SOURCE, "url": "https://unit.feishu.cn/sheets/sample"}
        args = {"action": "auto_reply", "source": source, "comment": "thread", "ref": "fixture",
                "target": {"type": 3, "token": "sample", "kind": "sheets"}, "text": "回评"}
        self.inbox.claim = Mock(return_value=(True, None))
        read = broadcast(row("root"))
        with patch("requests.request", return_value=read) as req, self.assertRaises(peer.Error) as err:
            self.inbox.action(self.backend, args)
        self.assertEqual(err.exception.code, "web_unavailable")
        self.assertEqual(req.call_count, 1)
        self.backend.client.auth = legacy(csrf_token="fixture_csrf")
        wrong = {**args, "target": {**args["target"], "token": "other"}}
        with patch("requests.request", return_value=read) as req, self.assertRaises(peer.Error) as err:
            self.inbox.action(self.backend, wrong)
        self.assertEqual(err.exception.code, "invalid_params")
        self.assertEqual(req.call_count, 1)
        for code, status, retries in (("permission", 403, 1), ("rate_limited", 429, 3)):
            with self.subTest(status=status):
                with patch("requests.request", side_effect=[read] + [response(status=status)] * retries) as req:
                    with self.assertRaises(peer.Error) as err:
                        self.inbox.action(self.backend, args)
                self.assertEqual(err.exception.code, code)
                self.assertEqual(req.call_count, 1 + retries)

    def test_broadcast_cookie_is_reused_only_for_the_current_client_and_host(self):
        source = {**SOURCE, "url": "https://team.feishu.cn/sheets/example"}
        signed = broadcast(row("root"))
        signed.cookies = RequestsCookieJar()
        signed.cookies.set("_csrf_token", "fixture_csrf", domain=".feishu.cn", path="/")
        plain = broadcast(row("root"))
        with patch("requests.request", side_effect=[signed, plain, plain, plain, signed, plain, plain]) as req:
            def listing(target=source):
                return self.inbox.action(self.backend, {"action": "list", "source": target})

            self.assertTrue(listing()["can_reply_whole"])
            self.assertTrue(listing()["can_resolve"])
            self.assertEqual(req.call_args.kwargs["cookies"]["_csrf_token"], "fixture_csrf")
            self.assertFalse(listing({**source, "url": "https://other.feishu.cn/sheets/example"})["can_reply"])
            self.assertNotIn("_csrf_token", req.call_args.kwargs["cookies"])
            self.backend.client = SimpleNamespace(auth=legacy())
            self.assertFalse(listing()["can_reply"])
            self.assertTrue(listing()["can_reply"])
            self.inbox.clear_web_session()
            self.assertFalse(listing()["can_reply"])
            self.backend.personal_account = lambda: "feishu:other"
            self.assertFalse(listing({**source, "account": "feishu:other"})["can_reply"])

    def test_single_document_401_does_not_change_scan_session(self):
        client = self.backend.client
        with patch("requests.request", return_value=response(status=401)), self.assertRaises(peer.Error) as err:
            self.inbox.action(self.backend, self.request)
        self.assertEqual(err.exception.code, "permission")
        self.assertIs(self.backend.client, client)
        self.assertEqual(self.backend.personal_account(), SOURCE["account"])

    def test_uncertain_write_is_attempted_once(self):
        self.inbox.claim = Mock(return_value=(True, None))
        self.backend.client.auth = legacy(csrf_token="fixture_csrf")
        request = {"action": "reply", "source": {**SOURCE, "url": "https://team.feishu.cn/sheets/sheet"},
                   "comment": "thread", "ref": "fixture_ref", "text": "示例回复"}
        with patch("requests.request", side_effect=[broadcast(row("root")), response(status=503)]) as req:
            with self.assertRaises(peer.Error) as error:
                self.inbox.action(self.backend, request)
        self.assertEqual(error.exception.code, "uncertain")
        self.assertEqual(req.call_count, 2)
