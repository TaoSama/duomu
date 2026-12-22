"""Offline approval protocol fixture. No real transport is installed."""
import peer


class FixtureApprovalSession:
    """Synthetic R3 messages. These endpoints and fields are assumptions in the fixture."""

    def __init__(self, auth, request_fn):
        region = getattr(auth, "region", None)
        domain = str(getattr(region, "domain", "") or "").strip().lower()
        api_host = {"feishu.cn": "www.feishu.cn", "larksuite.com": "www.larksuite.com"}.get(domain)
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
