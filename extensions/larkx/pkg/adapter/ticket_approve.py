"""Approve only a verified, uniquely bound, non-financial task for the logged-in user.

A vetted approval transport must provide structured reads and conditional writes.
The connector currently supplies no such transport.
"""
import datetime as dt
import re
import sqlite3
from urllib.parse import parse_qs, urlsplit

import card_view
import message_view
import peer
from ticket_approval_store import ApprovalStore, business_keys


TICKET_SYSTEM_FEISHU = "feishu_approval"
SUPPORTED_SYSTEMS = frozenset({TICKET_SYSTEM_FEISHU})

SITE_DOMAINS = {
    "feishu.cn": ("feishu.cn", "larkoffice.com"),
    "larksuite.com": ("larksuite.com",),
}
APPLINK_HOSTS = {
    "feishu.cn": ("applink.feishu.cn", "applink.larkoffice.com"),
    "larksuite.com": ("applink.larksuite.com",),
}

_SAFE_ID = re.compile(r"^[A-Za-z0-9_.:-]{1,64}$")
_SAFE_VERSION = re.compile(r"^[A-Za-z0-9_.:/-]{1,128}$")
_APPROVAL_PATH_ID_RE = re.compile(
    r"^/approval/(?:(?:admin|app|web|mobile)/)?(?:instance|instances|detail|approvalDetail)/([A-Za-z0-9_.:-]{1,64})(?:/|$)"
)

ALLOWED_NON_FINANCIAL_CATEGORIES = frozenset({
    "it_ticket",
    "access_request",
    "permission",
    "ops_ticket",
    "dev_ticket",
    "work_order",
    "change_request",
    "release_review",
    "general_ticket",
    "general_non_financial",
    "hr_leave",
    "attendance",
    "seal_non_financial",
    "asset_non_financial",
})
FORBIDDEN_FINANCIAL_CATEGORIES = frozenset({
    "reimbursement", "expense", "payment", "payout", "budget", "finance",
    "financial", "procurement", "purchase", "purchase_order", "invoice",
    "refund", "salary", "bonus", "compensation", "payroll", "contract_payment",
    "loan", "repayment", "settlement", "wire_transfer", "cost_center",
})
FORBIDDEN_FORM_FIELD_TYPES = frozenset({
    "amount", "money", "currency", "reimbursement", "payment", "expense",
    "budget", "bank_account", "invoice", "purchase_amount", "salary",
    "compensation", "fund", "cost",
})

KNOWN_INSTANCE_STATUSES = frozenset({"PENDING", "APPROVED", "REJECTED", "CANCELED", "DELETED"})
KNOWN_TASK_STATUSES = frozenset({"PENDING", "APPROVED", "REJECTED", "CANCELED", "TRANSFERRED", "DONE"})

def _valid_id(value):
    s = str(value or "").strip()
    return s if _SAFE_ID.fullmatch(s) else ""


def _valid_version(value):
    s = str(value or "").strip()
    return s if _SAFE_VERSION.fullmatch(s) else ""


def _valid_rfc3339(value):
    s = str(value or "").strip()
    if not s:
        return ""
    try:
        parsed = dt.datetime.fromisoformat(s.replace("Z", "+00:00"))
        if parsed.tzinfo is None:
            return ""
        return parsed.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    except ValueError:
        return ""


def _domain_matches(host, domains):
    host = (host or "").lower()
    return any(host == d or host.endswith("." + d) for d in domains)


def parse_approval_url(raw_url, region_domain="feishu.cn"):
    """Parse an official region-bound Feishu Approval URL into (instance_id, task_id).

    Returns ("", "") for any non-official, cross-region, or malformed URL.
    """
    if not isinstance(raw_url, str):
        return "", ""
    raw_url = raw_url.strip()
    if not raw_url or "\\" in raw_url:
        return "", ""
    domains = SITE_DOMAINS.get(region_domain, ())
    if not domains:
        return "", ""
    try:
        parsed = urlsplit(raw_url)
    except ValueError:
        return "", ""
    if parsed.scheme != "https" or parsed.username or parsed.password:
        return "", ""
    host = (parsed.hostname or "").lower()
    if not host or not _domain_matches(host, domains):
        return "", ""

    query = parse_qs(parsed.query, keep_blank_values=False)

    def _first_id(*keys):
        for k in keys:
            vals = query.get(k) or []
            if vals:
                v = _valid_id(vals[0])
                if v:
                    return v
        return ""

    # Official Feishu Approval web path (/approval/...)
    if parsed.path.startswith("/approval/"):
        inst = _first_id("instanceId", "instance_id", "instanceCode", "instance_code")
        if not inst:
            m = _APPROVAL_PATH_ID_RE.match(parsed.path)
            if m:
                inst = _valid_id(m.group(1))
        task = _first_id("taskId", "task_id")
        return (inst, task) if inst else ("", "")

    # Official Feishu Approval applink (applink.<domain>/... with approval path/app)
    if host in APPLINK_HOSTS.get(region_domain, ()) and "approval" in (parsed.path + "?" + parsed.query).lower():
        inst = _first_id("instanceId", "instance_id", "instanceCode", "instance_code")
        task = _first_id("taskId", "task_id")
        return (inst, task) if inst else ("", "")

    return "", ""


def _collect_card_urls(obj, out):
    if isinstance(obj, dict):
        for url in card_view.open_links(obj):
            s = card_view.content(url)
            if s.startswith("https://"):
                out.append(s)
        for v in obj.values():
            _collect_card_urls(v, out)
    elif isinstance(obj, list):
        for item in obj:
            _collect_card_urls(item, out)


def _pull_message_pinned(client, chat_id, message_id):
    res = client.api("messages.PullMessagesByIdsRequest", {"messageIds": [str(message_id)]}) or {}
    raw = (res.get("messages") or {}).get(str(message_id))
    if not raw:
        raise peer.Error("refused", "找不到对应的飞书审批卡片消息")
    if chat_id and str(raw.get("chatId") or raw.get("channelId") or "") not in ("", str(chat_id)):
        raise peer.Error("refused", "消息不属于指定的飞书会话")
    return raw


def _resolve_card_target(adapter, client, me, region_domain, chat_id, message_id):
    """Pull a card once on the pinned client and extract its official Approval URL target."""
    raw = _pull_message_pinned(client, chat_id, message_id)
    deleted = getattr(getattr(getattr(adapter.U, "L", None), "entities", None), "Message", None)
    deleted_status = getattr(deleted, "DELETED", 2)
    if raw.get("status") == deleted_status:
        raise peer.Error("refused", "审批卡片已删除或撤回")
    msg = message_view.decode(adapter.U, raw, chat_id)
    if msg.get("msg_type") != message_view.CARD:
        raise peer.Error("refused", "目标消息不是飞书互动卡片")
    if str(msg.get("from_id") or "") == me:
        raise peer.Error("refused", "不能审批本人发出的消息卡片")

    data = msg.get("content_data") or {}
    locale = getattr(getattr(getattr(client, "auth", None), "region", None), "locale", "") or "zh_CN"
    card_json = card_view.localized_card(data, locale)

    raw_urls = []
    if isinstance(data.get("actionUrl"), str) and data["actionUrl"].startswith("https://"):
        raw_urls.append(data["actionUrl"])
    _collect_card_urls(card_json, raw_urls)

    found = []
    for url in raw_urls:
        inst, task = parse_approval_url(url, region_domain)
        if inst:
            pair = (inst, task)
            if pair not in found:
                found.append(pair)

    unique_instances = {inst for inst, _ in found}
    if len(unique_instances) == 0:
        raise peer.Error("refused", "该卡片不是受支持的飞书审批系统卡片")
    if len(unique_instances) > 1:
        raise peer.Error("refused", "该卡片包含多个审批实例，已按安全策略拒绝")
    inst_id = next(iter(unique_instances))
    unique_tasks = {task for _, task in found if task}
    if len(unique_tasks) > 1:
        raise peer.Error("refused", "该卡片包含多个审批任务，已按安全策略拒绝")
    task_id = next(iter(unique_tasks)) if unique_tasks else ""
    return inst_id, task_id


def _verify_non_financial(data):
    category = str(data.get("category") or data.get("biz_category") or "").strip().lower()
    if not category or category in FORBIDDEN_FINANCIAL_CATEGORIES or category not in ALLOWED_NON_FINANCIAL_CATEGORIES:
        raise peer.Error("refused", "审批单业务类别未知或不在非资金自动放行白名单内")
    if data.get("is_financial") is not False:
        raise peer.Error("refused", "审批单缺少明确的非资金标识或属于资金类审批，已拒绝")
    for flag in ("has_amount", "has_payment", "has_budget"):
        val = data.get(flag)
        if val is True:
            raise peer.Error("refused", "资金、报销、付款或预算类审批单不在自动放行范围内")
    amount = data.get("amount")
    if amount is not None:
        if isinstance(amount, bool) or (isinstance(amount, (int, float)) and amount != 0):
            raise peer.Error("refused", "包含金额字段的审批单不在自动放行范围内")
        if isinstance(amount, str) and amount.strip() not in ("", "0", "0.0", "0.00"):
            raise peer.Error("refused", "包含金额字段的审批单不在自动放行范围内")
    field_types = data.get("form_field_types")
    if field_types is not None:
        if not isinstance(field_types, list):
            raise peer.Error("refused", "审批单表单字段结构无效，已拒绝")
        for ft in field_types:
            norm = str(ft or "").strip().lower()
            if norm in FORBIDDEN_FORM_FIELD_TYPES:
                raise peer.Error("refused", "审批单包含资金或报销类表单字段，不在自动放行范围内")


def _verify_instance_and_task(data, expected_instance_id, expected_task_id, me):
    """Validate structured approval instance and select the exact task for `me`.

    Identity (approver_id == me, role == APPROVER) and non-financial category
    checks ALWAYS run BEFORE terminal already-approved handling.
    """
    system = str(data.get("ticket_system") or TICKET_SYSTEM_FEISHU).strip()
    if system not in SUPPORTED_SYSTEMS:
        raise peer.Error("refused", "不受支持的审批系统来源")
    inst_id = _valid_id(data.get("instance_id"))
    if not inst_id or inst_id != expected_instance_id:
        raise peer.Error("refused", "审批系统返回的实例 ID 与请求目标不一致")
    approval_code = _valid_id(data.get("approval_code") or data.get("definition_code"))
    if not approval_code:
        raise peer.Error("refused", "审批单缺少可信审批定义编码")

    # 1. Non-financial category verification FIRST.
    _verify_non_financial(data)

    inst_status = str(data.get("instance_status") or "").strip().upper()
    if inst_status not in KNOWN_INSTANCE_STATUSES:
        raise peer.Error("refused", "审批单实例状态未知或不受支持")

    raw_tasks = data.get("tasks")
    if not isinstance(raw_tasks, list) or not raw_tasks:
        raise peer.Error("refused", "审批单缺少结构化审批任务列表")

    parsed_tasks = []
    for raw in raw_tasks:
        if not isinstance(raw, dict):
            continue
        tid = _valid_id(raw.get("task_id"))
        aid = _valid_id(raw.get("approver_id") or raw.get("user_id"))
        role = str(raw.get("role") or raw.get("node_type") or "").strip().upper()
        st = str(raw.get("status") or "").strip().upper()
        ver = _valid_version(raw.get("version") or raw.get("revision"))
        raw_actions = raw.get("allowed_actions")
        allowed = (
            {str(a).strip().upper() for a in raw_actions if isinstance(a, str) and a.strip()}
            if isinstance(raw_actions, list) else set()
        )
        approved_at = _valid_rfc3339(raw.get("approved_at") or raw.get("executed_at"))
        if tid and aid and st in KNOWN_TASK_STATUSES:
            parsed_tasks.append({
                "task_id": tid,
                "approver_id": aid,
                "role": role,
                "status": st,
                "version": ver,
                "allowed_actions": allowed,
                "approved_at": approved_at,
            })

    # 2. Approver identity & role verification BEFORE checking already_approved.
    if expected_task_id:
        matching = [t for t in parsed_tasks if t["task_id"] == expected_task_id]
        if len(matching) != 1:
            raise peer.Error("refused", "审批系统中找不到指定的审批任务")
        task = matching[0]
        if task["approver_id"] != me or task["role"] != "APPROVER":
            raise peer.Error("refused", "当前账号并非该任务的审批人")
    else:
        my_tasks = [t for t in parsed_tasks if t["approver_id"] == me and t["role"] == "APPROVER"]
        if not my_tasks:
            raise peer.Error("refused", "当前账号并非该审批单的审批人")
        if len(my_tasks) != 1:
            raise peer.Error("refused", "无法唯一确定当前账号的目标审批任务，请提供绑定具体任务的原始审批链接")
        task = my_tasks[0]

    return {
        "ticket_system": system,
        "instance_id": inst_id,
        "instance_status": inst_status,
        "task": task,
    }


def _project_result(*, status, ticket_system, instance_id, task_id, approver_id, executed_at):
    return {
        "verified": True,
        "status": status,
        "ticket_system": ticket_system,
        "instance_id": instance_id,
        "task_id": task_id,
        "approver_id": approver_id,
        "action": "approve",
        "executed_at": executed_at,
    }


def _verify_pinned_session(adapter, pinned_client, pinned_auth, pinned_me, pinned_account):
    cur_client = getattr(adapter, "client", None)
    cur_me = str(getattr(adapter, "me", "") or getattr(getattr(cur_client, "auth", None), "user_id", "") or "").strip()
    cur_account = adapter.personal_account() if hasattr(adapter, "personal_account") else cur_me
    if cur_client is None or cur_client is not pinned_client or cur_client.auth is not pinned_auth or cur_me != pinned_me or cur_account != pinned_account:
        raise peer.Error("refused", "飞书连接或登录账号在校验期间发生变更，已拒绝执行")


def approve_ticket(
    adapter,
    chat_id="",
    message_id="",
    instance_id="",
    task_id="",
    *,
    expected_account="",
    expected_approver_id="",
    expected_instance_id="",
    expected_task_id="",
    data_dir="",
    attempt_id="",
    authorize=None,
    session_factory=None,
):
    if session_factory is None:
        raise peer.Error("refused", "飞书审批接口尚未验证，已关闭自动审批")
    if not authorize or not _valid_id(attempt_id):
        raise peer.Error("refused", "缺少 Hub 审批授权，已拒绝执行")
    chat_id = str(chat_id or "").strip()
    message_id = str(message_id or "").strip()
    req_inst = _valid_id(instance_id) if str(instance_id or "").strip() else ""
    req_task = _valid_id(task_id) if str(task_id or "").strip() else ""
    if str(instance_id or "").strip() and not req_inst:
        raise ValueError("instance_id 格式无效")
    if str(task_id or "").strip() and not req_task:
        raise ValueError("task_id 格式无效")
    if (chat_id and not message_id) or (message_id and not chat_id):
        raise ValueError("chat 和 message_id 必须同时提供")
    if not req_inst and not (chat_id and message_id):
        raise ValueError("必须提供 instance_id 或 (chat, message_id)")

    # 1. Capture single pinned session snapshot.
    pinned_client = getattr(adapter, "client", None)
    pinned_auth = getattr(pinned_client, "auth", None)
    pinned_me = _valid_id(getattr(adapter, "me", "") or getattr(pinned_auth, "user_id", ""))
    pinned_account = str(adapter.personal_account() if hasattr(adapter, "personal_account") else pinned_me).strip()
    if pinned_client is None or pinned_auth is None or not pinned_me or not pinned_account:
        raise peer.Error("not_signed_in", "飞书没有登录")

    if expected_account and pinned_account != expected_account:
        raise peer.Error("refused", "当前登录账号与授权账号不一致，已拒绝执行")
    if expected_approver_id and pinned_me != expected_approver_id:
        raise peer.Error("refused", "当前登录用户与授权审批人不一致，已拒绝执行")

    session = session_factory(pinned_auth)

    # 2. If card (chat, message_id) supplied, pull ONCE on pinned client and extract official Approval URL.
    if chat_id and message_id:
        card_inst, card_task = _resolve_card_target(
            adapter, pinned_client, pinned_me, session.domain, chat_id, message_id,
        )
        if req_inst and req_inst != card_inst:
            raise peer.Error("refused", "卡片指向的审批实例与指定 instance_id 不一致")
        if req_task and card_task and req_task != card_task:
            raise peer.Error("refused", "卡片指向的审批任务与指定 task_id 不一致")
        req_inst = card_inst
        if not req_task and card_task:
            req_task = card_task

    if expected_instance_id and req_inst != expected_instance_id:
        raise peer.Error("refused", "审批实例与原 /aiq 请求绑定目标不一致")
    if expected_task_id:
        if req_task and req_task != expected_task_id:
            raise peer.Error("refused", "审批任务与原 /aiq 请求绑定目标不一致")
        req_task = expected_task_id

    # 3. Read structured task state from official Feishu Approval API.
    verified = _verify_instance_and_task(session.get_instance(req_inst), req_inst, req_task, pinned_me)
    ticket_system = verified["ticket_system"]
    inst_id = verified["instance_id"]
    task = verified["task"]
    tid = task["task_id"]

    approval_key, idem_key = business_keys(pinned_account, ticket_system, inst_id, tid)
    has_approved = task["status"] == "APPROVED"
    try:
        with ApprovalStore(data_dir) as store:
            stored = store.get(approval_key)
            was_confirmed = stored is not None and stored[0] == "approved" and bool(stored[2])
            if has_approved or (task["status"] == verified["instance_status"] == "PENDING" and was_confirmed):
                executed_at = task["approved_at"] or (stored[1] if was_confirmed else "")
                store.confirm(approval_key, idem_key, pinned_account, ticket_system, inst_id, tid, pinned_me,
                              task["version"], attempt_id, executed_at)
                with adapter._mu:
                    _verify_pinned_session(adapter, pinned_client, pinned_auth, pinned_me, pinned_account)
                    authorize(attempt_id, idem_key, inst_id, tid, False)
                return _project_result(status="already_approved", ticket_system=ticket_system,
                                       instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                                       executed_at=executed_at)

            if task["status"] != "PENDING" or verified["instance_status"] != "PENDING":
                raise peer.Error("refused", "该审批任务当前不处于待审批状态")
            if "APPROVE" not in task["allowed_actions"] or not task["version"]:
                raise peer.Error("refused", "该任务缺少同意动作或条件写入所需的版本标识")

            if not store.claim(approval_key, idem_key, pinned_account, ticket_system, inst_id, tid,
                               pinned_me, task["version"], attempt_id):
                raise peer.Error("uncertain", "该工单已有审批尝试，请到飞书核实，系统不会重复提交")
            return _send_approval(store, approval_key, idem_key, adapter, pinned_client, pinned_auth,
                                  pinned_me, pinned_account, session, verified, attempt_id, authorize)
    except (sqlite3.Error, OSError) as exc:
        raise peer.Error("uncertain", "审批持久化状态无法核实，请到飞书核实，系统不会重复提交") from exc


def _send_approval(store, approval_key, idem_key, adapter, client, auth, me, account, session,
                   verified, attempt_id, authorize):
    inst_id = verified["instance_id"]
    task = verified["task"]
    tid = task["task_id"]
    # Serialize with login changes. The Hub authorizes after both durable
    # reservations. No database access may intervene between approval and send.
    authorized = False
    try:
        with adapter._mu:
            _verify_pinned_session(adapter, client, auth, me, account)
            authorize(attempt_id, idem_key, inst_id, tid, True)
            authorized = True
            outcome, data, _ = session.approve_task(
                instance_id=inst_id, task_id=tid, approver_id=me,
                expected_version=task["version"], idempotency_key=idem_key,
            )
        if outcome == "refused":
            store.finish(approval_key, attempt_id, "refused")
            raise peer.Error("refused", "飞书审批拒绝了本次同意操作")
        if outcome != "ok":
            raise peer.Error("uncertain", "审批请求已发出但结果未确认，请到飞书核实")
        executed_at = _verify_receipt(session, data, inst_id, tid, me)
        store.confirm(approval_key, idem_key, account, verified["ticket_system"], inst_id, tid, me,
                      task["version"], attempt_id, executed_at)
        return _project_result(status="approved", ticket_system=verified["ticket_system"],
                               instance_id=inst_id, task_id=tid, approver_id=me, executed_at=executed_at)
    except peer.Error as exc:
        if not authorized:
            store.release(approval_key, attempt_id)
        elif exc.code != "refused":
            store.finish(approval_key, attempt_id, "uncertain")
        raise


def _verify_receipt(session, data, inst_id, tid, me):
    if (isinstance(data, dict) and _valid_id(data.get("instance_id")) == inst_id
            and _valid_id(data.get("task_id")) == tid
            and _valid_id(data.get("approver_id") or data.get("user_id")) == me
            and str(data.get("status") or data.get("task_status") or "").strip().upper() == "APPROVED"):
        return _valid_rfc3339(data.get("approved_at") or data.get("executed_at"))
    try:
        post = _verify_instance_and_task(session.get_instance(inst_id), inst_id, tid, me)
    except peer.Error as exc:
        raise peer.Error("uncertain", "审批写入后无法回读核实状态，请到飞书核实") from exc
    task = post["task"]
    if task["status"] != "APPROVED":
        raise peer.Error("uncertain", "审批写入后未确认任务已通过，请到飞书核实")
    return task["approved_at"]
