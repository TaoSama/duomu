"""Offline tests for adapter/ticket_approve.py; no network or live account."""
import json
import os
import stat
import sys
import tempfile
import threading
import uuid
import types
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))

import agent_actions as aa  # noqa: E402
import peer  # noqa: E402
import ticket_approve as ta  # noqa: E402
from ticket_approval_fixture import FixtureApprovalSession  # noqa: E402


def _make_approval_instance(
    instance_id="73001001",
    *,
    ticket_system="feishu_approval",
    approval_code="APP-IT-001",
    category="it_ticket",
    is_financial=False,
    has_amount=False,
    has_payment=False,
    has_budget=False,
    amount=None,
    form_field_types=None,
    instance_status="PENDING",
    tasks=None,
):
    if tasks is None:
        tasks = [{
            "task_id": "T-9001",
            "approver_id": "u_me",
            "role": "APPROVER",
            "status": "PENDING",
            "version": "ver-1",
            "allowed_actions": ["APPROVE", "REJECT"],
        }]
    out = {
        "ticket_system": ticket_system,
        "instance_id": instance_id,
        "approval_code": approval_code,
        "category": category,
        "is_financial": is_financial,
        "has_amount": has_amount,
        "has_payment": has_payment,
        "has_budget": has_budget,
        "instance_status": instance_status,
        "tasks": tasks,
    }
    if amount is not None:
        out["amount"] = amount
    if form_field_types is not None:
        out["form_field_types"] = form_field_types
    return out


def _make_card_wire(mid, chat, *, card_url="", title="工单审批待办", body="待审批", sender="bot_approval", status=0):
    card_json = {
        "header": {"title": {"tag": "plain_text", "content": title}},
        "elements": [{"tag": "div", "text": {"tag": "lark_md", "content": body}}],
    }
    if card_url:
        card_json["card_link"] = {"url": card_url}
    return {
        "id": mid,
        "chatId": chat,
        "chatType": 1,
        "type": 14,
        "fromId": sender,
        "status": status,
        "content": b"raw-card",
        "content_data": {
            "cardId": "card_001",
            "jsonCard": json.dumps(card_json, ensure_ascii=False),
            "actions": {
                "act_generic": {
                    "url": "https://cards.example.feishu.cn/lark/card/api/actionv2",
                    "method": 2,
                    "parameters": {"parameters": {"action_id": "act_generic"}},
                },
            },
        },
    }


class FakeHTTPResponse:
    def __init__(self, status_code=200, payload=None, raw_text=None):
        self.status_code = status_code
        self._payload = payload
        self._raw_text = raw_text
        self.headers = {}

    def json(self):
        if self._raw_text is not None:
            return json.loads(self._raw_text)
        if self._payload is None:
            raise ValueError("empty body")
        return self._payload


class FakeApprovalAdapter:
    def __init__(self, messages=None, me="u_me", domain="feishu.cn", region_name="feishu"):
        self._mu = threading.Lock()
        self.me = me
        self.region = region_name
        self.emojis = {}
        self.messages = dict(messages or {})
        self.pulled = []
        self.U = types.SimpleNamespace(
            L=types.SimpleNamespace(
                entities=types.SimpleNamespace(
                    Message=types.SimpleNamespace(DELETED=2, TEXT=4, POST=2, CARD=14, P2P=1, GROUP=2),
                    RichTextElement=types.SimpleNamespace(),
                ),
            ),
        )
        self.client = self._make_client(me, domain, region_name)

    def _make_client(self, me, domain, region_name):
        return types.SimpleNamespace(
            auth=types.SimpleNamespace(
                user_id=me,
                cookies={"session": "sess-" + me, "swp_csrf_token": "csrf-" + me},
                csrf_token="csrf-" + me,
                region=types.SimpleNamespace(
                    name=region_name,
                    domain=domain,
                    locale="zh_CN",
                    web_origin="https://open." + domain,
                ),
            ),
            api=self._api,
        )

    def _api(self, method, params):
        if method == "messages.PullMessagesByIdsRequest":
            mid = str((params.get("messageIds") or [""])[0])
            self.pulled.append(mid)
            msg = self.messages.get(mid)
            if callable(msg):
                msg = msg()
            return {"messages": {mid: msg} if msg else {}}
        return {}

    def personal_account(self):
        return f"{self.region}:{self.me}" if self.me else ""


def _fake_decode(_u, raw, chat_id):
    return {
        "msg_id": str(raw["id"]),
        "chat_id": str(raw.get("chatId") or chat_id),
        "chat_type": raw.get("chatType", 1),
        "msg_type": raw.get("type", 14),
        "from_id": str(raw.get("fromId") or ""),
        "status": raw.get("status", 0),
        "content_data": raw.get("content_data") or {},
    }


class TicketApproveTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)

    def _run(self, adapter, request_fn, **kwargs):
        kwargs.setdefault("data_dir", self.tmp.name)
        kwargs.setdefault("session_factory", lambda auth: FixtureApprovalSession(auth, request_fn))
        kwargs.setdefault("attempt_id", uuid.uuid4().hex)
        kwargs.setdefault("authorize", lambda *_: None)
        with mock.patch.object(ta.message_view, "decode", side_effect=_fake_decode):
            return ta.approve_ticket(adapter, **kwargs)

    def test_unverified_transport_is_never_used_in_production(self):
        with mock.patch("requests.request", side_effect=AssertionError("unexpected network")):
            with self.assertRaisesRegex(peer.Error, "接口尚未验证"):
                ta.approve_ticket(FakeApprovalAdapter(), instance_id="73001001", data_dir=self.tmp.name)

    def test_missing_business_time_stays_unknown(self):
        inst = _make_approval_instance()
        inst["tasks"][0]["status"] = "APPROVED"
        result = self._run(FakeApprovalAdapter(),
                           lambda *args, **kwargs: FakeHTTPResponse(200, {"code": 0, "data": inst}),
                           instance_id="73001001")
        self.assertEqual(result["status"], "already_approved")
        self.assertEqual(result["executed_at"], "")

    def test_pending_task_is_ambiguous_when_original_instance_has_another_owned_task(self):
        inst = _make_approval_instance()
        inst["tasks"].append(dict(inst["tasks"][0], task_id="other-task", status="APPROVED"))
        with self.assertRaisesRegex(peer.Error, "无法唯一确定"):
            self._run(FakeApprovalAdapter(),
                      lambda *args, **kwargs: FakeHTTPResponse(200, {"code": 0, "data": inst}),
                      instance_id="73001001")

    def test_independent_sqlite_connections_allow_only_one_post(self):
        from concurrent.futures import ThreadPoolExecutor

        read_barrier = threading.Barrier(2)
        posts = []
        instance = _make_approval_instance()

        def transport(method, url, **kwargs):
            if method == "GET":
                read_barrier.wait(timeout=5)
                return FakeHTTPResponse(200, {"code": 0, "data": instance})
            posts.append(kwargs["json"]["idempotency_key"])
            return FakeHTTPResponse(503)

        def run():
            with self.assertRaises(peer.Error) as err:
                self._run(FakeApprovalAdapter(), transport, instance_id="73001001")
            self.assertEqual(err.exception.code, "uncertain")

        with ThreadPoolExecutor(max_workers=2) as pool:
            futures = [pool.submit(run) for _ in range(2)]
            for future in futures:
                future.result(timeout=10)
        self.assertEqual(len(posts), 1)

    def test_login_change_during_durable_claim_refuses_before_send(self):
        adapter = FakeApprovalAdapter()
        real_claim = ta.ApprovalStore.claim

        def claim(store, *args):
            result = real_claim(store, *args)
            adapter.client = adapter._make_client("another_user", "feishu.cn", "feishu")
            return result

        def transport(method, url, **kwargs):
            self.assertEqual(method, "GET")
            return FakeHTTPResponse(200, {"code": 0, "data": _make_approval_instance()})

        with mock.patch.object(ta.ApprovalStore, "claim", claim):
            with self.assertRaisesRegex(peer.Error, "登录账号在校验期间发生变更"):
                self._run(adapter, transport, instance_id="73001001")

    # P1-1 + P1-2 + P1-7 + P1-8: Happy path via official structured approval API
    def test_approves_structured_non_financial_task_and_projects_strict_fields(self):
        inst = _make_approval_instance("73001001")
        calls = []

        def fake_req(method, url, **kw):
            calls.append((method, url, kw))
            if method == "GET":
                self.assertIn("/approval/api/v1/instances/73001001", url)
                return FakeHTTPResponse(200, {"code": 0, "data": inst})
            if method == "POST":
                self.assertIn("/approval/api/v1/tasks/approve", url)
                self.assertFalse(kw.get("allow_redirects", True))
                body = kw["json"]
                self.assertEqual(body["instance_id"], "73001001")
                self.assertEqual(body["task_id"], "T-9001")
                self.assertEqual(body["approver_id"], "u_me")
                self.assertEqual(body["action"], "APPROVE")
                self.assertEqual(body["expected_version"], "ver-1")
                self.assertTrue(body["idempotency_key"])
                self.assertEqual(kw["headers"]["Idempotency-Key"], body["idempotency_key"])
                return FakeHTTPResponse(200, {
                    "code": 0,
                    "toast": {"content": "SECRET_TOAST_SHOULD_NOT_LEAK"},
                    "data": {
                        "instance_id": "73001001",
                        "task_id": "T-9001",
                        "approver_id": "u_me",
                        "status": "APPROVED",
                        "approved_at": "2026-12-22T14:05:00Z",
                        "display_title": "SECRET_DISPLAY_TITLE",
                    },
                })
            raise AssertionError(method)

        adapter = FakeApprovalAdapter()
        res = self._run(adapter, fake_req, instance_id="73001001")
        self.assertEqual(len(calls), 2)
        self.assertEqual(set(res.keys()), {
            "verified", "status", "ticket_system", "instance_id",
            "task_id", "approver_id", "action", "executed_at",
        })
        self.assertTrue(res["verified"])
        self.assertEqual(res["status"], "approved")
        self.assertEqual(res["ticket_system"], "feishu_approval")
        self.assertEqual(res["instance_id"], "73001001")
        self.assertEqual(res["task_id"], "T-9001")
        self.assertEqual(res["approver_id"], "u_me")
        self.assertEqual(res["action"], "approve")
        self.assertEqual(res["executed_at"], "2026-12-22T14:05:00Z")
        self.assertNotIn("SECRET_TOAST", json.dumps(res))
        self.assertNotIn("SECRET_DISPLAY_TITLE", json.dumps(res))

    # P1-1: Card resolution ONLY accepts official region-bound Feishu Approval links, NEVER generic cards
    def test_refuses_generic_card_without_official_approval_url(self):
        generic = _make_card_wire("m1", "c1", card_url="https://evil.example.com/approval?instanceId=73001")
        no_url = _make_card_wire("m2", "c1", card_url="")
        adapter = FakeApprovalAdapter(messages={"m1": generic, "m2": no_url})
        http_calls = []
        for mid in ("m1", "m2"):
            with self.subTest(mid=mid):
                with self.assertRaises(peer.Error) as cm:
                    self._run(adapter, lambda *a, **k: http_calls.append(a), chat_id="c1", message_id=mid)
                self.assertEqual(cm.exception.code, "refused")
        self.assertEqual(http_calls, [])

    def test_card_with_official_approval_url_resolves_to_structured_api_once(self):
        card = _make_card_wire(
            "m10", "c10",
            card_url="https://www.feishu.cn/approval/admin/approvalDetail?instanceId=73002002&taskId=T-2002",
        )
        inst = _make_approval_instance(
            "73002002",
            tasks=[{
                "task_id": "T-2002",
                "approver_id": "u_me",
                "role": "APPROVER",
                "status": "PENDING",
                "version": "ver-2",
                "allowed_actions": ["APPROVE"],
            }],
        )
        adapter = FakeApprovalAdapter(messages={"m10": card})

        def fake_req(method, url, **kw):
            if method == "GET":
                return FakeHTTPResponse(200, {"code": 0, "data": inst})
            return FakeHTTPResponse(200, {
                "code": 0,
                "data": {
                    "instance_id": "73002002",
                    "task_id": "T-2002",
                    "approver_id": "u_me",
                    "status": "APPROVED",
                    "approved_at": "2026-12-22T14:06:00Z",
                },
            })

        res = self._run(adapter, fake_req, chat_id="c10", message_id="m10")
        # P1-2: Card pulled ONCE (never re-pulled by generic actions._trigger_card)
        self.assertEqual(adapter.pulled, ["m10"])
        self.assertEqual(res["instance_id"], "73002002")
        self.assertEqual(res["task_id"], "T-2002")

    # P1-1: Refuse missing/unknown category, financial flags, financial form fields, non-approver/CC/wrong approver
    def test_refuses_missing_unknown_or_financial_structured_fields(self):
        bad_instances = [
            ("unknown-category", _make_approval_instance(category="custom_unknown")),
            ("empty-category", _make_approval_instance(category="")),
            ("financial-category", _make_approval_instance(category="reimbursement")),
            ("is-financial-true", _make_approval_instance(is_financial=True)),
            ("is-financial-missing", {k: v for k, v in _make_approval_instance().items() if k != "is_financial"}),
            ("has-amount-true", _make_approval_instance(has_amount=True)),
            ("has-payment-true", _make_approval_instance(has_payment=True)),
            ("has-budget-true", _make_approval_instance(has_budget=True)),
            ("nonzero-amount", _make_approval_instance(amount="100.00")),
            ("financial-widget", _make_approval_instance(form_field_types=["text", "money"])),
            ("cc-role", _make_approval_instance(tasks=[{
                "task_id": "T-1", "approver_id": "u_me", "role": "CC",
                "status": "PENDING", "version": "v1", "allowed_actions": ["APPROVE"],
            }])),
            ("missing-role", _make_approval_instance(tasks=[{
                "task_id": "T-1", "approver_id": "u_me",
                "status": "PENDING", "version": "v1", "allowed_actions": ["APPROVE"],
            }])),
            ("other-approver", _make_approval_instance(tasks=[{
                "task_id": "T-1", "approver_id": "u_other", "role": "APPROVER",
                "status": "PENDING", "version": "v1", "allowed_actions": ["APPROVE"],
            }])),
            ("approve-not-allowed", _make_approval_instance(tasks=[{
                "task_id": "T-1", "approver_id": "u_me", "role": "APPROVER",
                "status": "PENDING", "version": "v1", "allowed_actions": ["REJECT"],
            }])),
            ("missing-version", _make_approval_instance(tasks=[{
                "task_id": "T-1", "approver_id": "u_me", "role": "APPROVER",
                "status": "PENDING", "version": "", "allowed_actions": ["APPROVE"],
            }])),
            ("unknown-system", _make_approval_instance(ticket_system="unknown_bpm")),
        ]
        for label, inst in bad_instances:
            with self.subTest(case=label):
                posts = []

                def fake_req(method, url, **kw):
                    if method == "GET":
                        return FakeHTTPResponse(200, {"code": 0, "data": inst})
                    posts.append(url)
                    return FakeHTTPResponse(200, {"code": 0, "data": {}})

                adapter = FakeApprovalAdapter()
                with self.assertRaises(peer.Error) as cm:
                    self._run(adapter, fake_req, instance_id="73001001")
                self.assertEqual(cm.exception.code, "refused")
                self.assertEqual(posts, [])

    # P1-7: Already-approved check runs AFTER identity and financial category checks!
    def test_already_approved_financial_or_non_approver_is_refused(self):
        fin_done = _make_approval_instance(
            is_financial=True,
            instance_status="APPROVED",
            tasks=[{
                "task_id": "T-1", "approver_id": "u_me", "role": "APPROVER",
                "status": "APPROVED", "version": "v2", "allowed_actions": [],
            }],
        )
        other_done = _make_approval_instance(
            instance_status="APPROVED",
            tasks=[{
                "task_id": "T-1", "approver_id": "u_other", "role": "APPROVER",
                "status": "APPROVED", "version": "v2", "allowed_actions": [],
            }],
        )
        for label, inst in (("financial-done", fin_done), ("other-approver-done", other_done)):
            with self.subTest(case=label):
                adapter = FakeApprovalAdapter()
                with self.assertRaises(peer.Error) as cm:
                    self._run(adapter, lambda m, u, **k: FakeHTTPResponse(200, {"code": 0, "data": inst}),
                              instance_id="73001001")
                self.assertEqual(cm.exception.code, "refused")

    # P1-2: Client/account change between read and write MUST refuse with 0 POSTs
    def test_refuses_when_account_or_client_changes_before_write(self):
        inst = _make_approval_instance("73003003")
        adapter = FakeApprovalAdapter()
        posts = []

        def fake_req(method, url, **kw):
            if method == "GET":
                # Account switches mid-flight right after GET!
                adapter.me = "u_other_account"
                adapter.client = adapter._make_client("u_other_account", "feishu.cn", "feishu")
                return FakeHTTPResponse(200, {"code": 0, "data": inst})
            posts.append(url)
            return FakeHTTPResponse(200, {"code": 0, "data": {}})

        with self.assertRaises(peer.Error) as cm:
            self._run(adapter, fake_req, instance_id="73003003")
        self.assertEqual(cm.exception.code, "refused")
        self.assertEqual(posts, [])

    # P1-2: Conditional version conflict (HTTP 409) refuses cleanly
    def test_version_conflict_409_refuses(self):
        inst = _make_approval_instance("73003004")
        adapter = FakeApprovalAdapter()

        def fake_req(method, url, **kw):
            if method == "GET":
                return FakeHTTPResponse(200, {"code": 0, "data": inst})
            return FakeHTTPResponse(409, {"code": 409001, "msg": "version conflict"})

        with self.assertRaises(peer.Error) as cm:
            self._run(adapter, fake_req, instance_id="73003004")
        self.assertEqual(cm.exception.code, "refused")

    # P1-5: Durable SQLite idempotency survives restart (both approved lag & uncertain read-back reconciliation)
    def test_durable_sqlite_prevents_double_post_across_restart_even_if_read_lags(self):
        inst = _make_approval_instance("73005001")
        posts = []

        def fake_req(method, url, **kw):
            if method == "GET":
                # Upstream read still lags and shows PENDING!
                return FakeHTTPResponse(200, {"code": 0, "data": inst})
            posts.append(kw["json"]["idempotency_key"])
            return FakeHTTPResponse(200, {
                "code": 0,
                "data": {
                    "instance_id": "73005001",
                    "task_id": "T-9001",
                    "approver_id": "u_me",
                    "status": "APPROVED",
                    "approved_at": "2026-12-22T14:10:00Z",
                },
            })

        adapter = FakeApprovalAdapter()
        res1 = self._run(adapter, fake_req, instance_id="73005001")
        self.assertEqual(res1["status"], "approved")
        self.assertEqual(len(posts), 1)

        # Verify SQLite file exists with 0600 permissions.
        db_path = os.path.join(self.tmp.name, "ticket_approvals.sqlite3")
        self.assertTrue(os.path.exists(db_path))
        self.assertEqual(stat.S_IMODE(os.stat(db_path).st_mode), 0o600)

        # Each run reopens the same SQLite file with a new connection.
        res2 = self._run(adapter, fake_req, instance_id="73005001")
        self.assertEqual(res2["status"], "already_approved")
        self.assertEqual(len(posts), 1)  # Zero second POST!

    def test_durable_uncertain_survives_restart_and_reconciles_via_live_readback(self):
        inst_pending = _make_approval_instance("73005002")
        inst_approved = _make_approval_instance(
            "73005002",
            instance_status="APPROVED",
            tasks=[{
                "task_id": "T-9001", "approver_id": "u_me", "role": "APPROVER",
                "status": "APPROVED", "version": "ver-2", "allowed_actions": [],
                "approved_at": "2026-12-22T14:11:00Z",
            }],
        )
        phase = {"state": "drop_post", "posts": 0}

        def fake_req(method, url, **kw):
            if method == "GET":
                return FakeHTTPResponse(200, {"code": 0, "data": inst_approved if phase["state"] == "now_approved" else inst_pending})
            phase["posts"] += 1
            raise OSError("connection reset after write")

        adapter = FakeApprovalAdapter()
        with self.assertRaises(peer.Error) as cm:
            self._run(adapter, fake_req, instance_id="73005002")
        self.assertEqual(cm.exception.code, "uncertain")
        self.assertEqual(phase["posts"], 1)

        # A new connection still sees the uncertain claim and sends no second POST.
        with self.assertRaises(peer.Error) as cm2:
            self._run(adapter, fake_req, instance_id="73005002")
        self.assertEqual(cm2.exception.code, "uncertain")
        self.assertEqual(phase["posts"], 1)

        # Now upstream reflects APPROVED -> restart read-back reconciles cleanly to already_approved with 0 new POSTs!
        phase["state"] = "now_approved"
        res = self._run(adapter, fake_req, instance_id="73005002")
        self.assertEqual(res["status"], "already_approved")
        self.assertEqual(phase["posts"], 1)

    # P1-7: Empty / missing code / non-zero code / unchanged read-back NEVER treated as approved!
    def test_post_write_requires_verifiable_transition_or_receipt(self):
        inst_pending = _make_approval_instance("73007001")
        inst_approved = _make_approval_instance(
            "73007001",
            instance_status="APPROVED",
            tasks=[{
                "task_id": "T-9001", "approver_id": "u_me", "role": "APPROVER",
                "status": "APPROVED", "version": "ver-2", "allowed_actions": [],
                "approved_at": "2026-12-22T14:12:00Z",
            }],
        )

        # Case 1: HTTP 200 with code=0 and empty data, read-back STILL PENDING -> uncertain (NOT approved!)
        with self.subTest("empty-data-and-unchanged-readback"):
            tmp1 = tempfile.TemporaryDirectory()
            self.addCleanup(tmp1.cleanup)

            def req_unchanged(method, url, **kw):
                if method == "GET":
                    return FakeHTTPResponse(200, {"code": 0, "data": inst_pending})
                return FakeHTTPResponse(200, {"code": 0, "data": {}})

            with self.assertRaises(peer.Error) as cm:
                self._run(FakeApprovalAdapter(), req_unchanged, instance_id="73007001", data_dir=tmp1.name)
            self.assertEqual(cm.exception.code, "uncertain")

        # Case 2: HTTP 200 with code=0 and empty data, read-back CONFIRMS APPROVED -> approved!
        with self.subTest("empty-data-but-readback-confirms-approved"):
            tmp2 = tempfile.TemporaryDirectory()
            self.addCleanup(tmp2.cleanup)
            gets = {"n": 0}

            def req_confirmed(method, url, **kw):
                if method == "GET":
                    gets["n"] += 1
                    return FakeHTTPResponse(200, {"code": 0, "data": inst_pending if gets["n"] == 1 else inst_approved})
                return FakeHTTPResponse(200, {"code": 0, "data": {}})

            res = self._run(FakeApprovalAdapter(), req_confirmed, instance_id="73007001", data_dir=tmp2.name)
            self.assertEqual(res["status"], "approved")
            self.assertEqual(gets["n"], 2)

        # Case 3: HTTP 200 with non-zero code (business rejection even with toast) -> refused!
        with self.subTest("nonzero-code-with-toast-refused"):
            tmp3 = tempfile.TemporaryDirectory()
            self.addCleanup(tmp3.cleanup)

            def req_biz_reject(method, url, **kw):
                if method == "GET":
                    return FakeHTTPResponse(200, {"code": 0, "data": inst_pending})
                return FakeHTTPResponse(200, {"code": 50012, "toast": {"content": "无权限"}})

            with self.assertRaises(peer.Error) as cm:
                self._run(FakeApprovalAdapter(), req_biz_reject, instance_id="73007001", data_dir=tmp3.name)
            self.assertEqual(cm.exception.code, "refused")

        # Case 4: HTTP 200 missing code -> uncertain!
        with self.subTest("missing-code-uncertain"):
            tmp4 = tempfile.TemporaryDirectory()
            self.addCleanup(tmp4.cleanup)

            def req_no_code(method, url, **kw):
                if method == "GET":
                    return FakeHTTPResponse(200, {"code": 0, "data": inst_pending})
                return FakeHTTPResponse(200, {"data": {}})

            with self.assertRaises(peer.Error) as cm:
                self._run(FakeApprovalAdapter(), req_no_code, instance_id="73007001", data_dir=tmp4.name)
            self.assertEqual(cm.exception.code, "uncertain")

    def test_agent_action_wired_as_approve_ticket(self):
        self.assertIn("approve_ticket", aa.HANDLERS)


if __name__ == "__main__":
    unittest.main()
