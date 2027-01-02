"""Wires document notifications, comments and single-attempt document actions."""
import hashlib
import json
import logging
import os
import re
import threading
import time

import doc_comments
import doc_web_comments
import peer
from pending_messages import RETRYABLE_RECEIVE

log = logging.getLogger("larkx")
READ_BACK = "doc_read_back"
REF_TTL = 7 * 86400
RECONCILE_DEBOUNCE = 10.0
RECONCILE_BACKOFF = (10.0, 20.0, 40.0, 80.0, 160.0, 300.0)
RECONCILE_MAX_RETRIES = 8
RECONCILE_SLOW_INTERVAL = 1800.0


class DocumentInbox:
    def __init__(self, ext, config):
        self.ext = ext
        self.enabled_read = config.get(READ_BACK) is not False
        self.mu = threading.Lock()
        self._web_session = None
        self.needs_reconcile = False
        self._reconciling = False
        self._reconcile_after = 0.0
        self._reconcile_attempts = 0
        self._reconcile_account = ""
        self._rate_limited_until = 0.0
        self._scan_active = False
        self._rescan_pending = None
        self.reconcile_debounce = RECONCILE_DEBOUNCE
        self.claims = self._read("doc-actions.json")
        self.checkpoints = self._read("doc-checkpoints.json")

    def _read(self, name):
        try:
            with open(os.path.join(self.ext.data, name), encoding="utf-8") as stream:
                if os.fstat(stream.fileno()).st_mode & 0o077:
                    raise OSError("permissions are too broad")
                data = json.load(stream)
                if isinstance(data, dict):
                    return data
                raise ValueError("expected an object")
        except FileNotFoundError:
            return {}
        except (OSError, ValueError) as exc:
            log.warning("document inbox could not load %s: %s", name, type(exc).__name__)
            if name == "doc-actions.json":
                # A damaged receipt ledger cannot safely be treated as empty.
                return None
            return {}

    def _write(self, name, data):
        with self.ext.write_mu:
            self.ext._write_json_locked(os.path.join(self.ext.data, name), data)

    def clear_web_session(self):
        with self.mu:
            self._web_session = None
            self._clear_reconcile_locked()
            self._rescan_pending = None

    def _clear_reconcile_locked(self):
        self.needs_reconcile = False
        self._reconcile_after = 0.0
        self._reconcile_attempts = 0
        self._reconcile_account = ""
        self._rate_limited_until = 0.0

    def _csrf_scope(self, backend, account, client):
        from requests.cookies import RequestsCookieJar

        with self.mu:
            if client is not backend.client or account != backend.personal_account():
                raise peer.Error("account_mismatch", "飞书扫码账号已变更")
            current = self._web_session
            if current is None or current[0] != account or current[1] is not client:
                current = self._web_session = (account, client, {})
            jars = current[2]

        def csrf_for_host(host):
            with self.mu:
                key = account, host
                if key not in jars:
                    jars[key] = RequestsCookieJar()
                return jars[key]

        return csrf_for_host

    @staticmethod
    def _reconcile_delay(attempts):
        idx = min(max(attempts - 1, 0), len(RECONCILE_BACKOFF) - 1)
        return RECONCILE_BACKOFF[idx]

    def _advance_reconcile_backoff(self):
        self._reconcile_attempts += 1
        if self._reconcile_attempts >= RECONCILE_MAX_RETRIES:
            if self._reconcile_attempts == RECONCILE_MAX_RETRIES:
                log.warning("document reconcile retry limit reached (%d); retrying every %ds",
                            self._reconcile_attempts, int(RECONCILE_SLOW_INTERVAL))
            delay = RECONCILE_SLOW_INTERVAL
        else:
            delay = self._reconcile_delay(self._reconcile_attempts)
        self._reconcile_after = max(self._reconcile_after, time.monotonic() + delay)

    def _run_reconcile_once(self, backend, stop):
        client = backend.client
        try:
            self._csrf_scope(backend, backend.personal_account(), client)
        except peer.Error:
            # A newer sign-in owns the next reconciliation.
            return "stale", ""

        if backend.doc_feed.scan_lock.locked():
            return "busy", ""

        retryable_failed = [""]

        def receive(event):
            if stop.is_set() or retryable_failed[0]:
                return False
            try:
                self.ext.peer.call("channel.receive", {"contribution": "larkx", "message": event})
                return True
            except peer.Error as exc:
                if exc.code in RETRYABLE_RECEIVE:
                    retryable_failed[0] = exc.code
                    log.info("could not deliver document scan page: %s", exc.code)
                    return False
                log.warning("skipping rejected document notice %s: %s", event.get("id") or "", exc.code)
                return True

        completed = backend.doc_feed.scan(
            receive, self.checkpoints, lambda data: self._write("doc-checkpoints.json", data), stop
        )
        if retryable_failed[0]:
            return "retryable", retryable_failed[0]
        if completed:
            return "completed", ""
        if backend.client is not client:
            return "stale", ""
        return backend.doc_feed.failure()

    def reconcile(self, backend, stop, *, _from_retry=False):
        with self.mu:
            if not _from_retry and not stop.is_set():
                # Reconnecting starts the backoff over, but does not shorten the wait Feishu asked for.
                self._reconcile_attempts = 0
                self._reconcile_after = 0.0
                if (self._reconcile_account == backend.personal_account()
                        and time.monotonic() < self._rate_limited_until):
                    self._reconcile_after = self._rate_limited_until
                    return
            if self._scan_active:
                if not _from_retry and not stop.is_set():
                    self._rescan_pending = (backend, stop)
                return
            self._scan_active = True

        active = True
        try:
            current_backend, current_stop, from_retry = backend, stop, _from_retry
            while True:
                try:
                    outcome, detail = self._run_reconcile_once(current_backend, current_stop)
                except Exception:
                    log.exception("unexpected error during document reconcile")
                    outcome, detail = "incomplete", ""
                with self.mu:
                    follow_up = self._rescan_pending
                    self._rescan_pending = None

                    if current_stop.is_set() or outcome == "stale":
                        if follow_up is not None and not follow_up[1].is_set():
                            current_backend, current_stop, from_retry = follow_up[0], follow_up[1], False
                            continue
                        self._scan_active = False
                        active = False
                        return

                    if outcome == "busy":
                        if not from_retry or self.needs_reconcile:
                            self.needs_reconcile = True
                            self._reconcile_account = current_backend.personal_account()
                        self._scan_active = False
                        active = False
                        return

                    if outcome == "fetch":
                        self.needs_reconcile = True
                        self._reconcile_account = current_backend.personal_account()
                        self._advance_reconcile_backoff()
                        self._rate_limited_until = time.monotonic() + detail
                        self._reconcile_after = max(self._reconcile_after, self._rate_limited_until)
                        self._scan_active = False
                        active = False
                        return

                    if outcome == "retryable":
                        self.needs_reconcile = True
                        self._reconcile_account = current_backend.personal_account()
                        if follow_up is not None and not follow_up[1].is_set():
                            from_retry = False
                        if from_retry:
                            self._advance_reconcile_backoff()
                        else:
                            self._reconcile_attempts = 0
                            if detail == "timeout":
                                self._reconcile_after = max(
                                    self._reconcile_after,
                                    time.monotonic() + self.reconcile_debounce,
                                )
                            else:
                                self._reconcile_after = 0.0
                        self._scan_active = False
                        active = False
                        return

                    if follow_up is not None and not follow_up[1].is_set():
                        current_backend, current_stop, from_retry = follow_up[0], follow_up[1], False
                        continue

                    if outcome in ("completed", "denied"):
                        self._clear_reconcile_locked()
                        self._scan_active = False
                        active = False
                        return

                    # Not a temporary Feishu failure: arm nothing new, but keep an already pending retry backing off.
                    if self.needs_reconcile:
                        if from_retry:
                            self._advance_reconcile_backoff()
                        else:
                            self._reconcile_attempts = 0
                            self._reconcile_after = max(
                                self._reconcile_after,
                                time.monotonic() + self.reconcile_debounce,
                            )
                    self._scan_active = False
                    active = False
                    return
        finally:
            if active:
                with self.mu:
                    self._scan_active = False

    def maybe_reconcile(self, backend, stop):
        if backend is None or not hasattr(backend, "doc_feed") or stop.is_set():
            return False
        if backend.doc_feed.scan_lock.locked():
            return False
        account = backend.personal_account()
        if not account:
            return False
        now = time.monotonic()
        with self.mu:
            if self._reconcile_account and account != self._reconcile_account:
                self._clear_reconcile_locked()
                return False
            if not self.needs_reconcile or self._reconciling or self._scan_active or now < self._reconcile_after:
                return False
            self._reconciling = True
            self._reconcile_after = now + self.reconcile_debounce

        def run():
            try:
                self.reconcile(backend, stop, _from_retry=True)
            finally:
                with self.mu:
                    self._reconciling = False

        threading.Thread(target=run, daemon=True).start()
        return True

    def claim(self, ref, digest=""):
        with self.mu:
            if self.claims is None:
                raise peer.Error("state_lost", "文档操作回执不可用，请到飞书核对")
            item = self.claims.get(ref)
            if item:
                if item.get("digest") != digest:
                    raise peer.Error("invalid_params", "操作目标已变更")
                return False, item.get("result")
            records = {key: value for key, value in self.claims.items() if value["at"] >= time.time() - REF_TTL}
            records[ref] = {"at": time.time(), "digest": digest}
            self._write("doc-actions.json", records)
            self.claims = records
            return True, None

    def finish(self, ref, result):
        with self.mu:
            records = {**self.claims, ref: {**self.claims[ref], "result": result}}
            self._write("doc-actions.json", records)
            self.claims = records

    def action(self, backend, request):
        source = request.get("source") or {}
        action = request.get("action")
        account = backend.personal_account()
        if not account or source.get("account") != account:
            raise peer.Error("account_mismatch", "飞书扫码账号已变更")
        client = getattr(backend, "client", None)
        if client is None:
            raise peer.Error("offline", "飞书暂未连接")
        if action == "emoji":
            catalog = backend.emoji_picker()
            if client is not backend.client or account != backend.personal_account():
                raise peer.Error("account_mismatch", "飞书扫码账号已变更")
            return {"lark": catalog}
        token, feed_id = source.get("token") or "", source.get("feed_id") or ""
        if not doc_comments.ID.fullmatch(token) or not re.fullmatch(r"[1-9][0-9]{0,19}", feed_id):
            raise peer.Error("invalid_params", "文档标识无效")
        if action == "generate":
            raise peer.Error("hub_upgrade_required", "文档评论 AI 起草已迁至 Duomu 主服，请升级 Duomu 主服后再使用")
        if action == "cancel_draft":
            return {}
        if action in ("read", "read_many"):
            if not self.enabled_read:
                raise peer.Error("disabled", "文档已读同步未开启")
            ids = [request.get("notice") or ""] if action == "read" else request.get("notices") or []
            if not ids or any(not re.fullmatch(r"[1-9][0-9]{0,19}", mid) or int(mid) >= 2 ** 63 for mid in ids):
                raise peer.Error("invalid_params", "通知标识无效")
            return backend.doc_feed.mark_read(source, ids, client)
        auth = getattr(client, "auth", None)
        user_agent = ""
        if auth is not None and hasattr(backend, "U"):
            with backend.U.auth._qr_session(auth.region) as session:
                user_agent = session.headers["User-Agent"]
        docs = doc_web_comments.WebDocs(auth, source, getattr(self.ext, "account", ""), user_agent=user_agent,
                                       csrf_for_host=self._csrf_scope(backend, account, client))
        identity = docs.load(include_author_id=action == "snapshot")
        needed = {"prepare_reply": "can_reply", "reply": "can_reply",
                  "resolve": "can_resolve", "reopen": "can_resolve"}.get(action)
        if needed and not identity[needed]:
            raise peer.Error("web_unavailable", "当前扫码会话暂时无法写入文档评论")
        if client is not backend.client or account != backend.personal_account():
            raise peer.Error("account_mismatch", "飞书扫码账号已变更")
        if action == "snapshot":
            return {**docs.snapshot, "target": docs.target}
        if action == "auto_reply":
            target = request.get("target") or {}
            if (target.get("type"), target.get("token")) != (docs.type, docs.token):
                raise peer.Error("invalid_params", "评论所在文档已变更")
            request = {**request, "action": "reply"}
            if not identity["can_reply"]:
                raise peer.Error("web_unavailable", "扫码会话缺少评论写入凭据")
        return self._comments(backend, account, docs, token, identity, request)

    def _comments(self, backend, account, docs, token, identity, req):
        action, cid = req["action"], req.get("comment") or ""
        caps = {key: identity[key] for key in ("can_reply", "can_resolve")}
        caps["can_reply_whole"] = identity.get("can_reply_whole", False)
        if action == "list":
            return {**docs.list(token, req.get("cursor"), identity), **caps, "target": docs.target,
                    "account": identity["name"], "can_draft": True,
                    "lark": backend.emoji_picker()}
        if not doc_comments.ID.fullmatch(cid):
            raise peer.Error("invalid_params", "请选择一条评论")
        if action == "comment":
            return {"comments": [docs.comment(token, cid, identity)], **caps}
        if action == "replies":
            return docs.replies(token, cid, req.get("cursor"), identity)
        if action not in ("prepare_reply", "reply", "resolve", "reopen"):
            raise peer.Error("invalid_params", "文档评论操作无效")
        thread = docs.comment(token, cid, identity)
        if backend.personal_account() != account:
            raise peer.Error("account_mismatch", "飞书扫码账号已变更")
        if action in ("resolve", "reopen"):
            if not identity["can_resolve"]:
                raise peer.Error("permission", "当前扫码会话无法修改评论状态")
            solved = action == "resolve"
            return {"solved": solved} if thread["solved"] == solved else docs.resolve(token, cid, solved, identity)

        if not identity["can_reply"] or thread["solved"] or (thread["whole"] and not caps["can_reply_whole"]):
            raise peer.Error("permission", "当前评论暂无法回复，请在飞书查看")
        if action == "prepare_reply":
            return {"account": identity["name"]}
        text, ref = req.get("text") or "", req.get("ref") or ""
        if not text.strip() or len(text) > doc_comments.MAX_REPLY_TEXT or not doc_comments.ID.fullmatch(ref):
            raise peer.Error("invalid_params", "回复或确认凭据无效")
        digest = hashlib.sha256(json.dumps([account, token, cid, text] + ([req["target"]] if "target" in req else []), sort_keys=True).encode()).hexdigest()
        key = "reply:" + ref
        claimed, previous = self.claim(key, digest)
        if not claimed:
            if previous:
                return previous
            raise peer.Error("uncertain", "这条回复可能已经发出，请到飞书确认")
        result = docs.reply_result(token, cid, text, identity)
        try:
            self.finish(key, result)
        except OSError:
            log.warning("could not persist a confirmed document reply receipt")
        return result
