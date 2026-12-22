"""Server-side verified ticket approval execution for interactive Feishu cards.

This module is the execution-time guard for `larkx.approve_ticket`: it reads the
live card directly from Feishu and fails closed unless all invariants hold:
  1. The message is a live, pending approval/ticket interactive card (already-
     approved cards return idempotently without re-firing callbacks; terminal
     rejected/withdrawn/cancelled/expired cards are refused).
  2. The signed-in account owner is the current approver (CC/FYI notices, cards
     naming another approver, and group cards not explicitly targeting the owner
     are refused).
  3. The ticket is NOT financial / reimbursement / payment / budget / purchase /
     compensation related.
  4. The selected button is strictly an "Approve" action (never Reject, Withdraw,
     Transfer, Add Approver, Cancel, or arbitrary callbacks).
"""
import datetime as dt
import logging
import re
import threading

import actions
import card_view
import message_view
import peer

log = logging.getLogger("larkx")

_SAFE_ID = re.compile(r"^[A-Za-z0-9_.:-]{1,64}$")
_TICKET_ID_PATTERNS = (
    re.compile(r"(?:工单号|工单编号|审批编号|审批单号|单号|编号)\s*[：:]\s*([A-Za-z0-9_.:-]{2,64})"),
    re.compile(r"(?:ticket\s*id|approval\s*id|instance\s*id|request\s*id)\s*[：:]\s*([A-Za-z0-9_.:-]{2,64})", re.I),
)

_APPROVE_LABELS = frozenset({
    "同意", "通过", "批准", "审批通过", "同意通过", "确认同意", "确认通过",
    "approve", "agree", "accept", "pass",
})
_FORBIDDEN_BUTTON_WORDS = (
    "拒绝", "驳回", "不同意", "不通过", "退回", "打回",
    "撤回", "撤销", "取消", "作废", "删除",
    "转交", "转审", "加签", "退签", "抄送", "评论", "修改", "编辑",
    "reject", "refuse", "deny", "decline", "disapprove", "return",
    "withdraw", "revoke", "cancel", "delete",
    "transfer", "delegate", "forward", "comment", "edit",
)
_FORBIDDEN_PARAM_VALUES = frozenset({
    "reject", "refuse", "deny", "decline", "disapprove", "return",
    "withdraw", "revoke", "cancel", "delete",
    "transfer", "delegate", "add_approver", "addapprover", "rollback",
})

_APPROVAL_CARD_SIGNALS = (
    "审批", "待审批", "工单", "审批单", "审批待办", "待办", "申请人", "当前审批人",
    "approval", "approver", "ticket", "pending approval",
)
_ALREADY_APPROVED_SIGNALS = (
    "已通过", "已同意", "已批准", "审批通过", "审批已通过", "你已同意", "你已通过",
    "approved", "you have approved",
)
_TERMINAL_REJECTED_SIGNALS = (
    "已拒绝", "已驳回", "已撤回", "已撤销", "已取消", "已作废", "已失效", "已过期", "已转交",
    "rejected", "withdrawn", "cancelled", "canceled", "expired", "transferred",
)
_CC_OR_NON_APPROVER_SIGNALS = (
    "抄送给你", "抄送审批", "审批抄送", "抄送通知", "知会给你", "仅查看", "发起人抄送",
    "cc to you", "copied to you", "for your information",
)
_APPROVER_LINE_RE = re.compile(r"(?:当前审批人|审批人|current\s*approver|approver)\s*[：:]\s*([^\n]+)", re.I)

_FINANCIAL_ZH_KEYWORDS = (
    "报销", "费用", "付款", "打款", "转账", "汇款", "资金", "预算", "财务",
    "发票", "借款", "还款", "采购", "合同付款", "佣金", "退款", "赔付",
    "津贴", "补贴", "奖金", "薪资", "调薪", "薪酬", "支出", "核销",
    "对公", "请款", "结算", "充值", "金额", "经费", "差旅费", "招待费", "团建费",
    "¥", "￥",
)
_FINANCIAL_EN_RE = re.compile(
    r"(?:\b(?:reimburse|reimbursement|expense|expenses|payment|payout|invoice|budget|"
    r"finance|financial|procurement|purchase\s+order|refund|salary|bonus|compensation|"
    r"payroll|disbursement|cost\s+center|wire\s+transfer|transfer\s+funds|usd|cny|rmb)\b|"
    r"\$\s*\d)",
    re.I,
)

_STATE_LOCK = threading.Lock()
_IN_FLIGHT = set()
_UNCERTAIN = set()


def _reset_state_for_tests():
    with _STATE_LOCK:
        _IN_FLIGHT.clear()
        _UNCERTAIN.clear()


def _normalize_label(text):
    cleaned = re.sub(r"[\s·•\-_:：!！?？()（）\[\]【】]+", "", str(text or "")).strip().lower()
    return cleaned


def _collect_text_and_buttons(nodes, texts, buttons, mentions):
    for node in nodes or ():
        if not isinstance(node, dict):
            continue
        kind = node.get("kind") or ""
        text = str(node.get("text") or "").strip()
        if kind == "button":
            buttons.append(node)
        elif kind == "mention":
            mentions.append(node)
            if text:
                texts.append(text)
        elif text:
            texts.append(text)
        for child in node.get("children") or ():
            _collect_text_and_buttons([child], texts, buttons, mentions)


def _collect_raw_at_user_ids(obj, out):
    if isinstance(obj, dict):
        tag = obj.get("tag")
        if tag == "at":
            uid = str(obj.get("user_id") or obj.get("userID") or "").strip()
            if uid:
                out.add(uid)
        for v in obj.values():
            _collect_raw_at_user_ids(v, out)
    elif isinstance(obj, list):
        for item in obj:
            _collect_raw_at_user_ids(item, out)


def _extract_ticket_id(texts, data, message_id):
    joined = "\n".join(texts)
    for pat in _TICKET_ID_PATTERNS:
        m = pat.search(joined)
        if m:
            cand = m.group(1).strip()
            if _SAFE_ID.fullmatch(cand):
                return cand
    card_id = str(data.get("cardId") or "").strip()
    if _SAFE_ID.fullmatch(card_id):
        return card_id
    if _SAFE_ID.fullmatch(message_id):
        return message_id
    return ""


def _is_financial(full_text):
    for kw in _FINANCIAL_ZH_KEYWORDS:
        if kw in full_text:
            return True
    return bool(_FINANCIAL_EN_RE.search(full_text))


def _is_approval_card(full_text, buttons):
    lower = full_text.lower()
    if any(sig in lower for sig in _APPROVAL_CARD_SIGNALS):
        return True
    # Also accept if a card explicitly pairs an Approve button with a Reject button.
    has_approve = any(_is_approve_button(b) for b in buttons if not b.get("disabled"))
    has_reject = any(_is_forbidden_button(b) for b in buttons if not b.get("disabled"))
    return has_approve and has_reject


def _is_forbidden_button(btn):
    label = _normalize_label(btn.get("text"))
    if not label:
        return True
    return any(w in label for w in _FORBIDDEN_BUTTON_WORDS)


def _is_approve_button(btn):
    if btn.get("disabled") or not btn.get("action"):
        return False
    label = _normalize_label(btn.get("text"))
    if not label or _is_forbidden_button(btn):
        return False
    return label in _APPROVE_LABELS


def _action_params_forbid_approve(act):
    params = (act.get("parameters") or {}).get("parameters") or {}
    if not isinstance(params, dict):
        return False
    for key, val in params.items():
        lk = str(key or "").strip().lower()
        lv = str(val or "").strip().lower()
        if lk in ("action", "op", "operation", "decision", "result", "approval_action", "status"):
            if lv in _FORBIDDEN_PARAM_VALUES:
                return True
        if lv in _FORBIDDEN_PARAM_VALUES:
            return True
    return False


def _verify_current_approver(adapter, me, chat_id, msg, card_json, full_text, mentions):
    lower = full_text.lower()
    if any(sig in lower for sig in _CC_OR_NON_APPROVER_SIGNALS):
        raise peer.Error("refused", "该卡片为抄送或知会通知，本人并非当前审批人")
    if "抄送" in (card_json.get("header") or {}).get("title", {}).get("content", ""):
        raise peer.Error("refused", "该卡片为抄送通知，本人并非当前审批人")

    # Determine whether this card lives in a group chat (not a P2P/bot DM).
    chat_type = msg.get("chat_type")
    chats = {}
    try:
        chats = adapter.chats_now([chat_id]) or {}
    except Exception:
        chats = {}
    chat_info = chats.get(chat_id) or {}
    is_group = (chat_type == getattr(adapter.U.L.entities.Message, "GROUP", 2)
                or chat_info.get("type") == 2)

    raw_at_ids = set()
    _collect_raw_at_user_ids(card_json, raw_at_ids)
    has_self_mention = me in raw_at_ids or any(m.get("tone") == "self" for m in mentions)

    # Check explicit "当前审批人 / 审批人 / Approver" line if present.
    owner_names = set()
    auth = getattr(getattr(adapter, "client", None), "auth", None)
    for cand in (getattr(auth, "name", ""), adapter.user_name(me, chat_id) if hasattr(adapter, "user_name") else ""):
        s = str(cand or "").strip()
        if s:
            owner_names.add(s)

    m_line = _APPROVER_LINE_RE.search(full_text)
    if m_line:
        approver_val = m_line.group(1).strip()
        # If the card mentions specific user IDs and does not include me, refuse.
        if raw_at_ids and me not in raw_at_ids:
            raise peer.Error("refused", "当前审批人不是账户本人")
        if approver_val and not has_self_mention and me not in approver_val:
            if not any(name in approver_val for name in owner_names):
                raise peer.Error("refused", "当前审批人不是账户本人")

    if is_group and not has_self_mention:
        # In group chats, fail closed unless the card explicitly names/mentions me as current approver.
        if not (m_line and (me in m_line.group(1) or any(name in m_line.group(1) for name in owner_names))):
            raise peer.Error("refused", "群聊审批卡片未明确指向账户本人为当前审批人")


def approve_ticket(adapter, chat_id, message_id, action_id=""):
    """Verify a live Feishu approval card and execute ONLY its Approve button."""
    chat_id = str(chat_id or "").strip()
    message_id = str(message_id or "").strip()
    requested_aid = str(action_id or "").strip()
    if not chat_id or not message_id:
        raise ValueError("缺少 chat 或 message_id")

    client = getattr(adapter, "client", None)
    me = str(getattr(adapter, "me", "") or getattr(getattr(client, "auth", None), "user_id", "") or "").strip()
    if client is None or not me:
        raise peer.Error("not_signed_in", "飞书没有登录")

    raw = actions._pull_message(adapter, chat_id, message_id)
    deleted = getattr(adapter.U.L.entities.Message, "DELETED", 2)
    if raw.get("status") == deleted:
        raise peer.Error("refused", "审批卡片已删除或撤回")
    msg = message_view.decode(adapter.U, raw, chat_id)
    if msg.get("msg_type") != message_view.CARD:
        raise peer.Error("refused", "目标消息不是互动审批卡片")
    if str(msg.get("from_id") or "") == me:
        raise peer.Error("refused", "不能审批本人发出的消息卡片")

    data = msg.get("content_data") or {}
    locale = getattr(getattr(getattr(client, "auth", None), "region", None), "locale", "") or "zh_CN"
    view, preview = message_view.describe(adapter.U, msg, emojis=getattr(adapter, "emojis", None), me=me, locale=locale)
    card_json = card_view.localized_card(data, locale)

    texts = []
    if view.get("title"):
        texts.append(str(view["title"]))
    if view.get("subtitle"):
        texts.append(str(view["subtitle"]))
    buttons = []
    mentions = []
    _collect_text_and_buttons(view.get("nodes"), texts, buttons, mentions)
    full_text = "\n".join(t for t in texts if t)
    lower_text = full_text.lower()

    ticket_id = _extract_ticket_id(texts, data, message_id)
    ticket_system = "feishu_approval"
    enabled_buttons = [b for b in buttons if not b.get("disabled") and b.get("action")]

    # 1. Check terminal states BEFORE trying to execute (idempotency + fail-closed).
    if not enabled_buttons:
        if any(sig in lower_text for sig in _ALREADY_APPROVED_SIGNALS):
            return {
                "status": "already_approved",
                "ticket_system": ticket_system,
                "ticket_id": ticket_id,
                "chat_id": chat_id,
                "message_id": message_id,
                "action_id": "",
                "action_label": "",
                "approver_id": me,
                "toast": "",
                "executed_at": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            }
        raise peer.Error("refused", "该审批单已处理完成或已失效，无待审批操作")

    if any(sig in lower_text for sig in _TERMINAL_REJECTED_SIGNALS):
        raise peer.Error("refused", "该审批单已处于拒绝、撤回或终止状态")

    # 2. Must be a genuine approval / ticket card.
    if not _is_approval_card(full_text, buttons):
        raise peer.Error("refused", "目标卡片不是可核验的工单审批卡片")

    # 3. Must NOT be financial / reimbursement / payment / budget / purchase.
    if _is_financial(full_text):
        raise peer.Error("refused", "资金、报销、付款、预算或采购类审批单不在自动放行范围内")

    # 4. Verify account owner is the current approver.
    _verify_current_approver(adapter, me, chat_id, msg, card_json, full_text, mentions)

    # 5. Strictly verify Approve-only button (never Reject/Withdraw/Transfer/Add Approver).
    raw_actions = data.get("actions") or {}
    approve_candidates = []
    for btn in enabled_buttons:
        if not _is_approve_button(btn):
            continue
        aid = str(btn.get("action") or "")
        act = raw_actions.get(aid)
        if not isinstance(act, dict):
            continue
        if act.get("method") not in (actions.ACTION_POST, actions.ACTION_GET) or not card_view.allowed_action_url(str(act.get("url") or "")):
            continue
        if _action_params_forbid_approve(act):
            continue
        approve_candidates.append((aid, str(btn.get("text") or "").strip()))

    if requested_aid:
        matched = [pair for pair in approve_candidates if pair[0] == requested_aid]
        if not matched:
            raise peer.Error("refused", "指定的操作不是有效的审批「同意 / 通过」按钮")
        selected_aid, selected_label = matched[0]
    else:
        unique_aids = {aid for aid, _ in approve_candidates}
        if len(unique_aids) == 0:
            raise peer.Error("refused", "审批卡片中没有可核验的「同意 / 通过」按钮")
        if len(unique_aids) > 1:
            raise peer.Error("refused", "审批卡片存在多个同意类按钮，已按安全策略拒绝")
        selected_aid, selected_label = approve_candidates[0]

    # 6. Execute with in-process idempotency & uncertain protection.
    account = adapter.personal_account() if hasattr(adapter, "personal_account") else me
    key = (account, chat_id, message_id)
    with _STATE_LOCK:
        if key in _IN_FLIGHT:
            raise peer.Error("uncertain", "该工单审批正在执行中，请稍候核实结果")
        if key in _UNCERTAIN:
            raise peer.Error("uncertain", "该工单上次审批结果不确定，请到飞书核实后再处理")
        _IN_FLIGHT.add(key)

    try:
        try:
            res = actions._trigger_card(adapter, chat_id, message_id, selected_aid, "", {})
        except peer.Error:
            raise
        except ValueError as exc:
            raise peer.Error("refused", str(exc) or "审批操作被飞书拒绝") from exc
        except Exception as exc:
            with _STATE_LOCK:
                _UNCERTAIN.add(key)
            log.warning("approve_ticket uncertain error: %s", type(exc).__name__)
            raise peer.Error("uncertain", "审批请求已发出但结果未确认，请到飞书核实") from exc
    finally:
        with _STATE_LOCK:
            _IN_FLIGHT.discard(key)

    return {
        "status": "approved",
        "ticket_system": ticket_system,
        "ticket_id": ticket_id,
        "chat_id": chat_id,
        "message_id": message_id,
        "action_id": selected_aid,
        "action_label": selected_label,
        "approver_id": me,
        "toast": str((res or {}).get("toast") or "")[:120],
        "executed_at": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
