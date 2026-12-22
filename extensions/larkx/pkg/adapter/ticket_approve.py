"""Verified structured ticket approval execution via Feishu Approval API.

Execution-time invariants enforced here (all fail closed):
  1. Trusted structured approval data: reads instance/task metadata directly
     from the region-bound official Feishu Approval API. Never infers approver,
     category, status, or action semantics from generic interactive card text,
     display names, mentions, or button labels.
  2. Single pinned session & conditional write: captures (client, auth, me,
     account) once, verifies the adapter session did not change before writing,
     and submits a conditional write (expected_version + idempotency_key) on
     the same pinned session. Never invokes generic card callbacks.
  3. Non-financial allowlist & explicit approver check BEFORE terminal status:
     requires an allowlisted non-financial category, explicit is_financial=False,
     no financial flags/widgets, and a task assigned to `me` with role=APPROVER
     before returning `already_approved` or approving a pending task.
  4. Durable idempotency & uncertain recovery: persists in_flight, approved,
     refused, and uncertain state in `ticket_approvals.sqlite3` (mode 0600)
     keyed by (account, ticket_system, instance_id, task_id, "APPROVE") using
     a deterministic business idempotency key. Recovers uncertain/crashed
     records by reading back the live task first; never blind-retries.
  5. Verifiable post-write receipt & strict projection: requires HTTP 200,
     integer code == 0, and verifiable transition to APPROVED for the exact
     (instance_id, task_id, approver_id), performing live read-back if the
     write response lacks a complete receipt. Projects ONLY verified structured
     business fields (no toast, labels, or display text).
"""
import datetime as dt
import hashlib
import logging
import os
from pathlib import Path
import re
import sqlite3
import threading
import time
from urllib.parse import parse_qs, urlsplit

import card_view
import message_view
import peer

log = logging.getLogger("larkx")

TICKET_SYSTEM_FEISHU = "feishu_approval"
SUPPORTED_SYSTEMS = frozenset({TICKET_SYSTEM_FEISHU})

SITE_DOMAINS = {
    "feishu.cn": ("feishu.cn", "larkoffice.com"),
    "larksuite.com": ("larksuite.com",),
}
OFFICIAL_API_HOSTS = {
    "feishu.cn": "www.feishu.cn",
    "larkoffice.com": "www.larkoffice.com",
    "larksuite.com": "www.larksuite.com",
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
TERMINAL_NON_APPROVED = frozenset({"REJECTED", "CANCELED", "TRANSFERRED", "DELETED"})

_LOCK = threading.Lock()
_IN_FLIGHT = set()
_STORES = {}


def _reset_state_for_tests():
    with _LOCK:
        _IN_FLIGHT.clear()
        for store in _STORES.values():
            store.close()
        _STORES.clear()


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


def _now_rfc3339():
    return dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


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


class FeishuApprovalSession:
    """Region-bound authenticated HTTP client for official Feishu Approval APIs."""

    def __init__(self, auth, request_fn=None):
        region = getattr(auth, "region", None)
        domain = str(getattr(region, "domain", "") or "").strip().lower()
        api_host = OFFICIAL_API_HOSTS.get(domain)
        if not api_host:
            raise peer.Error("refused", "当前登录区域不支持飞书审批接口")
        self.auth = auth
        self.domain = domain
        self.origin = "https://" + api_host
        self.cookies = getattr(auth, "cookies", {}) or {}
        if not self.cookies:
            raise peer.Error("not_signed_in", "飞书会话凭证不可用")
        self.csrf_token = str(getattr(auth, "csrf_token", "") or (
            self.cookies.get("swp_csrf_token", "") if isinstance(self.cookies, dict) else ""
        ))
        self.locale = str(getattr(region, "locale", "") or "zh_CN")
        if request_fn is None:
            import requests
            self._request = requests.request
        else:
            self._request = request_fn

    def _headers(self, extra=None):
        hdrs = {
            "content-type": "application/json",
            "locale": self.locale,
            "origin": self.origin,
            "referer": self.origin + "/approval/",
            "x-csrf-token": self.csrf_token,
        }
        if extra:
            hdrs.update(extra)
        return hdrs

    def get_instance(self, instance_id):
        url = f"{self.origin}/approval/api/v1/instances/{instance_id}"
        try:
            resp = self._request(
                "GET", url,
                headers=self._headers(),
                cookies=self.cookies,
                timeout=(3, 10),
                allow_redirects=False,
            )
        except OSError as exc:
            raise peer.Error("unavailable", "飞书审批服务暂不可用") from exc
        status = getattr(resp, "status_code", 0)
        if status in (401, 403):
            raise peer.Error("refused", "当前账号无权查看该审批单")
        if status == 404:
            raise peer.Error("refused", "审批系统中找不到该审批单")
        if 300 <= status < 400:
            raise peer.Error("refused", "需在飞书审批中操作")
        if status >= 500 or status != 200:
            raise peer.Error("unavailable", "飞书审批服务返回异常状态")
        try:
            payload = resp.json()
        except ValueError as exc:
            raise peer.Error("unavailable", "飞书审批返回格式无法解析") from exc
        if not isinstance(payload, dict):
            raise peer.Error("unavailable", "飞书审批返回格式无效")
        code = payload.get("code")
        if type(code) is not int or code != 0:
            raise peer.Error("refused", "飞书审批拒绝返回该单据详情")
        data = payload.get("data")
        if not isinstance(data, dict):
            raise peer.Error("refused", "飞书审批单据缺少结构化业务字段")
        return data

    def approve_task(self, *, instance_id, task_id, approver_id, expected_version, idempotency_key):
        url = f"{self.origin}/approval/api/v1/tasks/approve"
        body = {
            "instance_id": instance_id,
            "task_id": task_id,
            "approver_id": approver_id,
            "action": "APPROVE",
            "expected_version": expected_version,
            "idempotency_key": idempotency_key,
        }
        try:
            resp = self._request(
                "POST", url,
                headers=self._headers({"Idempotency-Key": idempotency_key}),
                cookies=self.cookies,
                json=body,
                timeout=(3, 12),
                allow_redirects=False,
            )
        except OSError as exc:
            return ("uncertain", None, "network-error")
        status = getattr(resp, "status_code", 0)
        if status >= 500 or status <= 0:
            return ("uncertain", None, "server-error")
        if 300 <= status < 400:
            return ("refused", None, "redirect-required")
        if status in (400, 401, 403, 404, 409, 422):
            return ("refused", None, f"http-{status}")
        if status != 200:
            return ("uncertain", None, f"http-{status}")
        try:
            payload = resp.json()
        except ValueError:
            return ("uncertain", None, "invalid-json")
        if not isinstance(payload, dict):
            return ("uncertain", None, "invalid-payload")
        code = payload.get("code")
        if type(code) is not int:
            return ("uncertain", None, "missing-code")
        if code != 0:
            return ("refused", None, "business-rejected")
        data = payload.get("data")
        return ("ok", data if isinstance(data, dict) else {}, "")


class _ApprovalStore:
    """Durable SQLite idempotency & state store (mode 0600)."""

    def __init__(self, data_dir):
        self.mu = threading.Lock()
        self.path = Path(data_dir) / "ticket_approvals.sqlite3"
        os.makedirs(self.path.parent, mode=0o700, exist_ok=True)
        os.close(os.open(self.path, os.O_WRONLY | os.O_CREAT, 0o600))
        os.chmod(self.path, 0o600)
        self.db = sqlite3.connect(self.path, check_same_thread=False)
        self.db.execute("PRAGMA secure_delete = ON")
        self.db.execute("PRAGMA synchronous = FULL")
        with self.db:
            self.db.execute("""
                CREATE TABLE IF NOT EXISTS ticket_approvals (
                    approval_key TEXT PRIMARY KEY,
                    idempotency_key TEXT NOT NULL,
                    account_id TEXT NOT NULL,
                    ticket_system TEXT NOT NULL,
                    instance_id TEXT NOT NULL,
                    task_id TEXT NOT NULL,
                    action TEXT NOT NULL,
                    approver_id TEXT NOT NULL,
                    task_version TEXT NOT NULL,
                    state TEXT NOT NULL,
                    pid INTEGER NOT NULL DEFAULT 0,
                    executed_at TEXT NOT NULL DEFAULT '',
                    updated_at REAL NOT NULL
                )
            """)

    def close(self):
        with self.mu:
            try:
                self.db.close()
            except sqlite3.Error:
                pass

    def get(self, key):
        with self.mu:
            row = self.db.execute(
                "SELECT idempotency_key, approver_id, task_version, state, pid, executed_at FROM ticket_approvals WHERE approval_key = ?",
                (key,),
            ).fetchone()
        if not row:
            return None
        return {
            "idempotency_key": row[0],
            "approver_id": row[1],
            "task_version": row[2],
            "state": row[3],
            "pid": row[4],
            "executed_at": row[5],
        }

    def upsert(self, *, approval_key, idempotency_key, account_id, ticket_system,
               instance_id, task_id, approver_id, task_version, state, executed_at=""):
        with self.mu, self.db:
            self.db.execute(
                """
                INSERT INTO ticket_approvals(
                    approval_key, idempotency_key, account_id, ticket_system,
                    instance_id, task_id, action, approver_id, task_version,
                    state, pid, executed_at, updated_at
                ) VALUES (?, ?, ?, ?, ?, ?, 'APPROVE', ?, ?, ?, ?, ?, ?)
                ON CONFLICT(approval_key) DO UPDATE SET
                    idempotency_key = excluded.idempotency_key,
                    approver_id = excluded.approver_id,
                    task_version = excluded.task_version,
                    state = excluded.state,
                    pid = excluded.pid,
                    executed_at = CASE WHEN excluded.executed_at != '' THEN excluded.executed_at ELSE ticket_approvals.executed_at END,
                    updated_at = excluded.updated_at
                """,
                (
                    approval_key, idempotency_key, account_id, ticket_system,
                    instance_id, task_id, approver_id, task_version,
                    state, os.getpid(), executed_at, time.time(),
                ),
            )


def _get_store(data_dir):
    if not data_dir:
        raise peer.Error("refused", "缺少扩展数据目录，无法持久化审批幂等状态")
    resolved = os.path.abspath(data_dir)
    with _LOCK:
        store = _STORES.get(resolved)
        if store is None:
            store = _ApprovalStore(resolved)
            _STORES[resolved] = store
        return store


def _business_keys(account_id, ticket_system, instance_id, task_id):
    approval_key = f"{account_id}|{ticket_system}|{instance_id}|{task_id}|APPROVE"
    idem_key = hashlib.sha256(approval_key.encode("utf-8")).hexdigest()[:32]
    return approval_key, idem_key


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
        if not matching:
            raise peer.Error("refused", "审批系统中找不到指定的审批任务")
        task = matching[0]
        if task["approver_id"] != me or task["role"] != "APPROVER":
            raise peer.Error("refused", "当前账号并非该任务的审批人")
    else:
        my_tasks = [t for t in parsed_tasks if t["approver_id"] == me and t["role"] == "APPROVER"]
        if not my_tasks:
            raise peer.Error("refused", "当前账号并非该审批单的审批人")
        pending_mine = [t for t in my_tasks if t["status"] == "PENDING"]
        if len(pending_mine) > 1:
            raise peer.Error("refused", "当前账号在该审批单存在多个待办任务，请指定 task_id")
        if len(pending_mine) == 1:
            task = pending_mine[0]
        elif len(my_tasks) == 1:
            task = my_tasks[0]
        else:
            raise peer.Error("refused", "无法唯一确定当前账号的目标审批任务")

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
        "executed_at": executed_at or _now_rfc3339(),
    }


def _verify_pinned_session(adapter, pinned_client, pinned_me, pinned_account):
    cur_client = getattr(adapter, "client", None)
    cur_me = str(getattr(adapter, "me", "") or getattr(getattr(cur_client, "auth", None), "user_id", "") or "").strip()
    cur_account = adapter.personal_account() if hasattr(adapter, "personal_account") else cur_me
    if cur_client is None or cur_client is not pinned_client or cur_me != pinned_me or cur_account != pinned_account:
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
    request_fn=None,
):
    """Verify a live Feishu Approval task via structured API and execute ONLY Approve."""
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

    session = FeishuApprovalSession(pinned_auth, request_fn=request_fn)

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
    raw_instance = session.get_instance(req_inst)
    verified = _verify_instance_and_task(raw_instance, req_inst, req_task, pinned_me)
    ticket_system = verified["ticket_system"]
    inst_id = verified["instance_id"]
    task = verified["task"]
    tid = task["task_id"]

    store = _get_store(data_dir)
    approval_key, idem_key = _business_keys(pinned_account, ticket_system, inst_id, tid)
    existing = store.get(approval_key)

    # 4. Already-approved handling (only reached AFTER non-financial + approver checks!).
    if task["status"] == "APPROVED":
        exec_at = task["approved_at"] or (existing.get("executed_at") if existing else "") or _now_rfc3339()
        store.upsert(
            approval_key=approval_key, idempotency_key=idem_key,
            account_id=pinned_account, ticket_system=ticket_system,
            instance_id=inst_id, task_id=tid, approver_id=pinned_me,
            task_version=task["version"] or "done", state="approved", executed_at=exec_at,
        )
        return _project_result(
            status="already_approved",
            ticket_system=ticket_system,
            instance_id=inst_id,
            task_id=tid,
            approver_id=pinned_me,
            executed_at=exec_at,
        )

    if task["status"] in TERMINAL_NON_APPROVED or verified["instance_status"] in TERMINAL_NON_APPROVED:
        if existing and existing["state"] in ("uncertain", "in_flight"):
            store.upsert(
                approval_key=approval_key, idempotency_key=idem_key,
                account_id=pinned_account, ticket_system=ticket_system,
                instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                task_version=task["version"] or "terminal", state="refused",
            )
        raise peer.Error("refused", "该审批任务已处于拒绝、撤回、转交或终止状态")

    if task["status"] != "PENDING" or verified["instance_status"] != "PENDING":
        raise peer.Error("refused", "该审批任务当前不处于待审批状态")

    if "APPROVE" not in task["allowed_actions"]:
        raise peer.Error("refused", "该审批任务当前不允许执行同意操作")
    if not task["version"]:
        raise peer.Error("refused", "该审批任务缺少版本标识，无法执行条件写入")

    # 5. Durable idempotency & uncertain recovery check (protects across lag & restarts).
    with _LOCK:
        if approval_key in _IN_FLIGHT:
            raise peer.Error("uncertain", "该工单审批正在执行中，请稍候核实结果")
        existing = store.get(approval_key)
        if existing:
            if existing["state"] == "approved" and existing["approver_id"] == pinned_me:
                return _project_result(
                    status="already_approved",
                    ticket_system=ticket_system,
                    instance_id=inst_id,
                    task_id=tid,
                    approver_id=pinned_me,
                    executed_at=existing.get("executed_at") or _now_rfc3339(),
                )
            if existing["state"] in ("uncertain", "in_flight"):
                # Live read-back above still showed PENDING -> never blind-resubmit!
                store.upsert(
                    approval_key=approval_key, idempotency_key=idem_key,
                    account_id=pinned_account, ticket_system=ticket_system,
                    instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                    task_version=task["version"], state="uncertain",
                )
                raise peer.Error("uncertain", "该工单上次审批结果未确认且回读仍为待审批，请到飞书核实后再处理")

        # Re-verify pinned session BEFORE persisting in_flight or writing!
        _verify_pinned_session(adapter, pinned_client, pinned_me, pinned_account)
        try:
            store.upsert(
                approval_key=approval_key, idempotency_key=idem_key,
                account_id=pinned_account, ticket_system=ticket_system,
                instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                task_version=task["version"], state="in_flight",
            )
        except sqlite3.Error as exc:
            raise peer.Error("refused", "审批幂等状态无法持久化，已拒绝执行") from exc
        _IN_FLIGHT.add(approval_key)

    try:
        outcome, resp_data, reason = session.approve_task(
            instance_id=inst_id,
            task_id=tid,
            approver_id=pinned_me,
            expected_version=task["version"],
            idempotency_key=idem_key,
        )
        if outcome == "refused":
            store.upsert(
                approval_key=approval_key, idempotency_key=idem_key,
                account_id=pinned_account, ticket_system=ticket_system,
                instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                task_version=task["version"], state="refused",
            )
            raise peer.Error("refused", f"飞书审批拒绝了本次同意操作（{reason}）")
        if outcome != "ok":
            store.upsert(
                approval_key=approval_key, idempotency_key=idem_key,
                account_id=pinned_account, ticket_system=ticket_system,
                instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                task_version=task["version"], state="uncertain",
            )
            raise peer.Error("uncertain", "审批请求已发出但结果未确认，请到飞书核实")

        # 6. Verify authoritative business receipt or live read-back transition to APPROVED.
        receipt_ok = (
            isinstance(resp_data, dict)
            and _valid_id(resp_data.get("instance_id")) == inst_id
            and _valid_id(resp_data.get("task_id")) == tid
            and _valid_id(resp_data.get("approver_id") or resp_data.get("user_id")) == pinned_me
            and str(resp_data.get("status") or resp_data.get("task_status") or "").strip().upper() == "APPROVED"
        )
        executed_at = _valid_rfc3339(
            (resp_data or {}).get("approved_at") or (resp_data or {}).get("executed_at")
        ) if receipt_ok else ""

        if not receipt_ok:
            try:
                post_raw = session.get_instance(inst_id)
                post_verified = _verify_instance_and_task(post_raw, inst_id, tid, pinned_me)
            except peer.Error:
                store.upsert(
                    approval_key=approval_key, idempotency_key=idem_key,
                    account_id=pinned_account, ticket_system=ticket_system,
                    instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                    task_version=task["version"], state="uncertain",
                )
                raise peer.Error("uncertain", "审批写入后无法回读核实状态，请到飞书核实")
            post_task = post_verified["task"]
            if post_task["status"] == "APPROVED":
                receipt_ok = True
                executed_at = post_task["approved_at"] or _now_rfc3339()
            elif post_task["status"] in TERMINAL_NON_APPROVED:
                store.upsert(
                    approval_key=approval_key, idempotency_key=idem_key,
                    account_id=pinned_account, ticket_system=ticket_system,
                    instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                    task_version=post_task["version"] or "terminal", state="refused",
                )
                raise peer.Error("refused", "审批任务未通过，当前已处于终止状态")
            else:
                store.upsert(
                    approval_key=approval_key, idempotency_key=idem_key,
                    account_id=pinned_account, ticket_system=ticket_system,
                    instance_id=inst_id, task_id=tid, approver_id=pinned_me,
                    task_version=post_task["version"] or task["version"], state="uncertain",
                )
                raise peer.Error("uncertain", "审批操作后未观测到任务状态迁移为已通过，请到飞书核实")

        executed_at = executed_at or _now_rfc3339()
        store.upsert(
            approval_key=approval_key, idempotency_key=idem_key,
            account_id=pinned_account, ticket_system=ticket_system,
            instance_id=inst_id, task_id=tid, approver_id=pinned_me,
            task_version=task["version"], state="approved", executed_at=executed_at,
        )
        return _project_result(
            status="approved",
            ticket_system=ticket_system,
            instance_id=inst_id,
            task_id=tid,
            approver_id=pinned_me,
            executed_at=executed_at,
        )
    finally:
        with _LOCK:
            _IN_FLIGHT.discard(approval_key)
