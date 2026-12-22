"""Offline tests for adapter/ticket_approve.py; no network or live account."""
import json
import os
import sys
import types
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "pkg", "adapter"))

import agent_actions as aa  # noqa: E402
import peer  # noqa: E402
import ticket_approve as ta  # noqa: E402


def _make_card_wire(mid, chat, *, title="工单审批待办", body="申请人：同事甲\n工单号：TK-20261222-01\n当前审批人：本人",
                    buttons=None, sender="bot_approval", chat_type=1, status=0, card_id="card_001",
                    action_params=None, extra_elements=None):
    if buttons is None:
        buttons = [("同意", "act_approve", "primary"), ("拒绝", "act_reject", "danger")]
    elements = [{"tag": "div", "text": {"tag": "lark_md", "content": body}}]
    if extra_elements:
        elements.extend(extra_elements)
    if buttons:
        action_btns = []
        for label, aid, btype in buttons:
            btn = {
                "tag": "button",
                "text": {"tag": "plain_text", "content": label},
                "type": btype,
                "behaviors": [{"type": "callback", "action_id": aid}],
            }
            action_btns.append(btn)
        elements.append({"tag": "action", "actions": action_btns})
    card_json = {
        "header": {"title": {"tag": "plain_text", "content": title}},
        "elements": elements,
    }
    actions_map = {}
    for _label, aid, _btype in buttons:
        params = dict((action_params or {}).get(aid) or {"action_id": aid})
        actions_map[aid] = {
            "url": "https://cards.example.feishu.cn/lark/card/api/actionv2",
            "method": 2,
            "requiredParameters": {"needUserId": True, "needMessageId": True},
            "parameters": {"parameters": params},
        }
    return {
        "id": mid,
        "chatId": chat,
        "chatType": chat_type,
        "type": 14,
        "fromId": sender,
        "status": status,
        "content": b"raw-before",
        "content_data": {
            "cardId": card_id,
            "jsonCard": json.dumps(card_json, ensure_ascii=False),
            "actions": actions_map,
        },
    }


class FakeApprovalAdapter:
    def __init__(self, messages, chats=None, me="u_me", owner_name="本人"):
        self.me = me
        self.emojis = {}
        self.messages = dict(messages)
        self.chats = dict(chats or {})
        self.pulled = []
        self.invalidated = []
        self.history = types.SimpleNamespace(
            invalidate=lambda cid: self.invalidated.append(cid),
            message_at=lambda _msg: "2026-12-22T14:00:00Z",
        )
        self.U = types.SimpleNamespace(
            L=types.SimpleNamespace(
                entities=types.SimpleNamespace(
                    Message=types.SimpleNamespace(
                        DELETED=2, TEXT=4, POST=2, CARD=14, P2P=1, GROUP=2,
                    ),
                    RichTextElement=types.SimpleNamespace(),
                ),
            ),
        )
        self.client = types.SimpleNamespace(
            auth=types.SimpleNamespace(
                user_id=me,
                name=owner_name,
                cookies={"session": "s"},
                csrf_token="csrf1",
                region=types.SimpleNamespace(locale="zh_CN", web_origin="https://open.feishu.cn"),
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

    def chats_now(self, ids):
        return {cid: self.chats[cid] for cid in ids if cid in self.chats}

    def user_name(self, uid, _chat):
        return "审批助手" if uid != self.me else "本人"

    def personal_account(self):
        return "feishu:" + self.me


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
        ta._reset_state_for_tests()

    def _run_with_post(self, adapter, post_fn, **kwargs):
        with mock.patch.object(ta.message_view, "decode", side_effect=_fake_decode), \
                mock.patch.object(ta.actions.message_view, "decode", side_effect=_fake_decode), \
                mock.patch.object(ta.actions, "CARD_REFRESH_WAITS", (0,)), \
                mock.patch("requests.post", side_effect=post_fn):
            return ta.approve_ticket(adapter, **kwargs)

    def test_approves_pending_non_financial_ticket_in_dm(self):
        before = _make_card_wire("9001", "c_bot")
        after = _make_card_wire("9001", "c_bot", body="审批已通过\n工单号：TK-20261222-01", buttons=[])
        after["content"] = b"raw-after"
        pulls = {"n": 0}

        def next_msg():
            pulls["n"] += 1
            return before if pulls["n"] <= 2 else after

        adapter = FakeApprovalAdapter({"9001": next_msg}, chats={"c_bot": {"id": "c_bot", "type": 1}})
        posted = []

        class OKResp:
            status_code = 200
            def raise_for_status(self): pass
            def json(self): return {"code": 0, "toast": {"content": "已同意"}}

        def fake_post(url, **kw):
            posted.append((url, kw["json"]))
            return OKResp()

        res = self._run_with_post(adapter, fake_post, chat_id="c_bot", message_id="9001")
        self.assertEqual(len(posted), 1)
        self.assertEqual(posted[0][1]["action"]["action_id"], "act_approve")
        self.assertEqual(res["status"], "approved")
        self.assertEqual(res["approver_id"], "u_me")
        self.assertEqual(res["ticket_id"], "TK-20261222-01")
        self.assertEqual(res["action_id"], "act_approve")
        self.assertEqual(res["ticket_system"], "feishu_approval")
        self.assertTrue(res["executed_at"])

    def test_idempotent_already_approved_does_not_post(self):
        done = _make_card_wire("9002", "c_bot", body="工单号：TK-9002\n状态：已通过", buttons=[])
        adapter = FakeApprovalAdapter({"9002": done}, chats={"c_bot": {"id": "c_bot", "type": 1}})
        posted = []
        res = self._run_with_post(adapter, lambda *a, **k: posted.append(a), chat_id="c_bot", message_id="9002")
        self.assertEqual(posted, [])
        self.assertEqual(res["status"], "already_approved")
        self.assertEqual(res["ticket_id"], "TK-9002")

    def test_refuses_reject_withdraw_transfer_add_approver_even_when_requested(self):
        wire = _make_card_wire("9003", "c_bot", buttons=[
            ("同意", "act_approve", "primary"),
            ("拒绝", "act_reject", "danger"),
            ("转交", "act_transfer", "default"),
            ("加签", "act_add", "default"),
            ("撤回", "act_withdraw", "default"),
        ])
        adapter = FakeApprovalAdapter({"9003": wire}, chats={"c_bot": {"id": "c_bot", "type": 1}})
        posted = []
        for bad_aid in ("act_reject", "act_transfer", "act_add", "act_withdraw", "act_unknown"):
            with self.subTest(action_id=bad_aid):
                with self.assertRaises(peer.Error) as cm:
                    self._run_with_post(adapter, lambda *a, **k: posted.append(a),
                                        chat_id="c_bot", message_id="9003", action_id=bad_aid)
                self.assertEqual(cm.exception.code, "refused")
        self.assertEqual(posted, [])

    def test_refuses_financial_and_reimbursement_tickets(self):
        cases = [
            ("费用报销审批", "申请人：同事甲\n报销金额：¥12,800"),
            ("付款审批单", "申请人：同事甲\n对公付款申请"),
            ("预算调整审批", "申请人：同事甲\nQ4 预算申请"),
            ("Expense Reimbursement", "Amount: $500 USD"),
            ("采购申请审批", "申请人：同事甲\n采购合同付款"),
        ]
        posted = []
        for idx, (title, body) in enumerate(cases, start=1):
            with self.subTest(title=title):
                mid = str(9100 + idx)
                wire = _make_card_wire(mid, "c_bot", title=title, body=body)
                adapter = FakeApprovalAdapter({mid: wire}, chats={"c_bot": {"id": "c_bot", "type": 1}})
                with self.assertRaises(peer.Error) as cm:
                    self._run_with_post(adapter, lambda *a, **k: posted.append(a),
                                        chat_id="c_bot", message_id=mid)
                self.assertEqual(cm.exception.code, "refused")
                self.assertIn("资金", cm.exception.message)
        self.assertEqual(posted, [])

    def test_refuses_when_owner_is_not_current_approver_or_cc_or_untargeted_group(self):
        posted = []
        # 1. CC notice
        cc_wire = _make_card_wire("9201", "c_bot", title="工单审批抄送", body="抄送给你\n工单号：TK-9201")
        # 2. Explicit other approver
        other_wire = _make_card_wire("9202", "c_bot", body="当前审批人：张三\n工单号：TK-9202",
                                     extra_elements=[{"tag": "at", "user_id": "u_other", "content": "@张三"}])
        # 3. Group chat card without explicit self approver mention
        grp_wire = _make_card_wire("9203", "c_grp", chat_type=2, body="申请人：同事甲\n工单号：TK-9203")
        for mid, wire, chat, ctype in (
            ("9201", cc_wire, "c_bot", 1),
            ("9202", other_wire, "c_bot", 1),
            ("9203", grp_wire, "c_grp", 2),
        ):
            with self.subTest(mid=mid):
                adapter = FakeApprovalAdapter({mid: wire}, chats={chat: {"id": chat, "type": ctype}})
                with self.assertRaises(peer.Error) as cm:
                    self._run_with_post(adapter, lambda *a, **k: posted.append(a),
                                        chat_id=chat, message_id=mid)
                self.assertEqual(cm.exception.code, "refused")
        self.assertEqual(posted, [])

    def test_refuses_non_approval_cards_and_terminal_rejected_cards(self):
        posted = []
        non_approval = _make_card_wire("9301", "c_bot", title="部署发布确认", body="是否发布生产环境？",
                                       buttons=[("确认", "act_go", "primary")])
        rejected = _make_card_wire("9302", "c_bot", title="工单审批", body="状态：已拒绝\n工单号：TK-9302", buttons=[])
        for mid, wire in (("9301", non_approval), ("9302", rejected)):
            with self.subTest(mid=mid):
                adapter = FakeApprovalAdapter({mid: wire}, chats={"c_bot": {"id": "c_bot", "type": 1}})
                with self.assertRaises(peer.Error) as cm:
                    self._run_with_post(adapter, lambda *a, **k: posted.append(a),
                                        chat_id="c_bot", message_id=mid)
                self.assertEqual(cm.exception.code, "refused")
        self.assertEqual(posted, [])

    def test_uncertain_network_error_blocks_blind_retry(self):
        wire = _make_card_wire("9401", "c_bot")
        adapter = FakeApprovalAdapter({"9401": wire}, chats={"c_bot": {"id": "c_bot", "type": 1}})
        calls = {"n": 0}

        def fail_post(*_a, **_k):
            calls["n"] += 1
            raise OSError("connection reset after write")

        with self.assertRaises(peer.Error) as cm:
            self._run_with_post(adapter, fail_post, chat_id="c_bot", message_id="9401")
        self.assertEqual(cm.exception.code, "uncertain")
        self.assertEqual(calls["n"], 1)

        with self.assertRaises(peer.Error) as cm2:
            self._run_with_post(adapter, fail_post, chat_id="c_bot", message_id="9401")
        self.assertEqual(cm2.exception.code, "uncertain")
        self.assertEqual(calls["n"], 1)

    def test_agent_action_wired_as_approve_ticket(self):
        self.assertIn("approve_ticket", aa.HANDLERS)


if __name__ == "__main__":
    unittest.main()
