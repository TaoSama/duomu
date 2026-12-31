"""larkx: your own Feishu account in Duomu's 收件箱 (extensions/larkx/README.md).

The protocol side needs only the standard library, so the host hears back at
once; LarkAgentX and its packages load in the background on first start.
"""
import base64
import contextlib
import json
import logging
import os
import sqlite3
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
PKG = os.path.dirname(HERE)
sys.path.insert(0, HERE)

import deps  # noqa: E402
import peer  # noqa: E402
import recall_cache  # noqa: E402
from pending_messages import PENDING_WAITS, RETRYABLE_RECEIVE, TIMEOUT_WAITS, PendingMessages  # noqa: E402
from read_ahead import LogFilter, noting_limits, reading_ahead  # noqa: E402

ID = "larkx"
DOC_METHOD = "connector.inbox.lark_doc"
LINK_CARDS_METHOD = "connector.lark.link_cards"
PROTOCOL = 1
RESTORE_WAITS = (2, 5, 15)  # seconds between tries when Feishu can't be reached, then RESTORE_RETRY
RESTORE_RETRY = 60
QR_RENEWALS = 3
LOAD_WAIT = 40  # a sign-in started while the packages install waits this long (the host's is 50)
SENT_KEEP = 7 * 86400
SENDING_LIMIT = 0.8  # the most a send waits on channel.sending in all: queueing, writing and the answer
QR_HINTS = {"waiting": "用飞书 App 扫码登录", "scanned": "已扫码，请在手机上确认"}

log = logging.getLogger("larkx")


class Extension(PendingMessages):
    contribution = ID

    def __init__(self, wr=None):
        self.peer = peer.Peer(self.handle, wr=wr)
        self.mu = threading.Lock()
        self.write_mu = threading.Lock()
        self.version = ""
        self.data = ""
        self.region = "feishu"
        self.rainbow_footer = False
        self.backend = None
        self.documents = None
        self.lark = None  # the lark module, once loaded
        self.loading = "正在准备运行环境（第一次要装依赖，约一分钟）"
        self.account = ""
        self.account_free = threading.Condition()  # see account_kept
        self.account_users = 0
        self.link = ""
        self.expired = ""
        self.renewals = 0
        self.qr = ""  # the QR code being scanned
        self.stop = threading.Event()
        self.listener_mu = threading.Lock()
        self.shutting_down = False
        self.loaded = threading.Event()
        self.sent = {}
        self._sending_refs = set()
        self.pending = {}
        self.pending_mu = threading.Lock()
        self.pending_db = None
        self.pending_wake = threading.Event()
        self.pending_retry_at = 0.0
        self.pending_retry_reason = ""
        self.trigger, self.other_trigger = "", ""
        self.working_reaction = ""
        self.watch_reactions = {}
        self.watch_reaction_scope = None
        self.other_trigger_enabled = False
        self.defer_group = False
        self.ignored = False
        self.starting = False
        self.restoring = False  # kept credentials, Feishu not reached yet: 正在连接, not 未登录

    # Host -> extension.

    def handle(self, method, params):
        if method == "initialize":
            return self.initialize(params)
        if method == "ping":
            return {}
        if method != "connector.logout":
            self._wake_pending()
            self._wake_doc_reconcile()
        if method == "connector.status":
            return self.status()
        if method == "connector.login.step":
            return self.login_step(params.get("step") or "")
        if method == "connector.logout":
            return self.logout()
        if method == "channel.send":
            return self.send(params)
        if method == "channel.send_status":
            return self.send_status(params)
        if method == "connector.badge.status":
            return self._backend().badge.status()
        if method == "connector.actions.do":
            import agent_actions

            return agent_actions.execute(self, params.get("name") or "", params.get("args") or {},
                                         params.get("request_id") or "", footer=params.get("footer"),
                                         footer_prefix=params.get("footer_prefix"),
                                         recorded_footer=params.get("recorded_footer"),
                                         badge_app=params.get("badge_app") or "")
        if method == "connector.bot_dm.verify":
            return {"verified": self._backend().verify_bot_dm(params.get("account") or "",
                                                            params.get("chat") or "", params.get("code") or "")}
        if method == "channel.interest":
            return {}
        if method == "channel.working":
            return self.working(params)
        if method == DOC_METHOD:
            backend = self._backend()
            if self.documents is None:
                raise peer.Error("not_ready", "文档评论正在初始化")
            return self.documents.action(backend, params)
        if method == LINK_CARDS_METHOD:
            link_cards = getattr(self._backend(), "link_cards", None)
            if link_cards is None:
                raise peer.Error("unsupported", "当前飞书连接不提供链接预览")
            urls = params.get("urls")
            return link_cards([u for u in urls if isinstance(u, str)] if isinstance(urls, list) else [])
        if method == "connector.inbox.recent":
            started = time.monotonic()
            ahead = params.get("prefetch") is True
            if ahead and params.get("before"):
                raise peer.Error("invalid_params", "预读只读最近的消息")
            try:
                with reading_ahead(ahead), noting_limits() as limits:
                    result = self._backend().inbox_recent(params.get("chat_id") or "", params.get("before") or "",
                                                          params.get("lang", ""), keep=not ahead)
            except Exception as e:
                if not ahead:
                    raise
                # The hub logs the text of an error, which can quote the chat.
                raise peer.Error(getattr(e, "code", "") or "internal", type(e).__name__) from None
            return {**result, **({"rate_limited": True} if limits else {}),
                    "processing_ms": (time.monotonic() - started) * 1000}
        if method == "connector.inbox.lark_action":
            try:
                return self._backend().inbox_lark_action(params)
            except peer.Error:
                raise
            except Exception as e:
                if params.get("action") == "get_user_profile":
                    log.warning("get_user_profile failed: %s", type(e).__name__)
                    raise peer.Error("internal", "飞书名片暂不可用") from e
                raise peer.Error("internal", str(e))
        if method == "connector.inbox.media":
            chat_id = params.get("chat_id") or ""
            mid = params.get("message_id") or ""
            key = params.get("key") or ""
            raw_max = params.get("max_bytes")
            max_bytes = int(raw_max) if isinstance(raw_max, int) and raw_max > 0 else None
            hist = self._backend().history
            if params.get("prefer_path") and self.data and hasattr(hist, "media_to_file"):
                if max_bytes is not None:
                    return hist.media_to_file(chat_id, mid, key, self.data, max_bytes=min(max_bytes, 100 << 20))
                return hist.media_to_file(chat_id, mid, key, self.data)
            if max_bytes is not None:
                return hist.media(chat_id, mid, key, max_bytes=min(max_bytes, 20 << 20))
            return hist.media(chat_id, mid, key)
        if method == "connector.inbox.action":
            try:
                return self._backend().inbox_action(params)
            except Exception as e:
                raise peer.Error("internal", str(e))
        if method == "connector.read.state":
            return {"chats": self._backend().unread(params.get("chats") or [])}
        if method == "connector.read.mark":
            backend = self._backend()
            chats = params.get("chats") or []
            max_unread = params.get("max_unread") or {}
            targets = params.get("targets") or {}
            if hasattr(backend, "mark_read_batch"):
                return backend.mark_read_batch(chats, max_unread, targets=targets)
            marked, failed = backend.mark_read(chats, max_unread)
            return {"marked": marked, "failed": failed}
        if method in ("connector.read.through", "connector.read.seen"):
            position = params.get("position") if method == "connector.read.through" else -1
            self._backend().mark_read_through(
                params.get("chat"),
                params.get("account"),
                position,
                message_ids=params.get("message_ids"),
            )
            return {}
        if method == "channel.settings":
            self.trigger, self.ignored = params.get("trigger") or "", bool(params.get("ignored"))
            self.working_reaction = params.get("working_reaction") or ""
            self.other_trigger = params.get("other_trigger") or ""
            self.other_trigger_enabled, self.defer_group = bool(params.get("other_trigger_enabled")), bool(params.get("defer_group"))
            raw_watch = params.get("watch_reactions")
            self.watch_reactions = (
                {str(k): int(v) for k, v in raw_watch.items() if k and isinstance(v, (int, float)) and int(v) >= 1}
                if isinstance(raw_watch, dict) else {}
            )
            raw_scope = params.get("watch_reaction_scope")
            self.watch_reaction_scope = dict(raw_scope) if isinstance(raw_scope, dict) else None
            if self.backend is not None:
                self.backend.trigger, self.backend.ignored = self.trigger, self.ignored
                self.backend.working_reaction = self.working_reaction
                self.backend.other_trigger = self.other_trigger
                self.backend.other_trigger_enabled, self.backend.defer_group = self.other_trigger_enabled, self.defer_group
                self.backend.watch_reactions = dict(self.watch_reactions)
                self.backend.watch_reaction_scope = dict(self.watch_reaction_scope) if self.watch_reaction_scope else None
            return {}
        raise peer.Error("unknown_method", method)

    def initialize(self, p):
        if p.get("protocol") != PROTOCOL:
            raise peer.Error("wrong_protocol", "this extension speaks protocol %d" % PROTOCOL)
        ext = p.get("extension") or {}
        self.version = ext.get("version", "")
        self.data = ext.get("data_dir") or os.environ.get("DUOMU_EXTENSION_DATA") or os.environ.get("COLLIE_EXTENSION_DATA", ".")
        cfg = p.get("config") or {}
        self.region = cfg.get("region") or "feishu"
        self.rainbow_footer = cfg.get("footer_color") == "rainbow"
        self.doc_config = {"doc_read_back": cfg.get("doc_read_back")}
        self.self_mention = cfg.get("self_mention", True) is not False
        self.group_topics = cfg.get("group_topics", True) is not False
        self.show_recalled = cfg.get("show_recalled") is True
        self.sent = self._read_sent()
        self.pending = self._read_pending()
        threading.Thread(target=self._flush_loop, daemon=True).start()
        if self.pending:
            self.pending_wake.set()
        with self.mu:
            self.starting = True
        threading.Thread(target=self.start, daemon=True).start()
        return {"protocol": PROTOCOL, "id": ID, "version": self.version,
                "capabilities": ["read_message_status", "inbox_prefetch"]}

    def status(self):
        with self.mu:
            if self.backend is None:
                return {"state": "error", "error": self.loading}
            if not self.account and (self.starting or self.restoring):
                # Signed in before and not told otherwise: Feishu is only slow to answer.
                sync = "disconnected" if self.link == "down" else "pending"
                return {"state": "ok", "sync_state": sync, "detail": {"phase": "正在连接飞书"}}
            if not self.account:
                st = {"state": "not_signed_in", "guide": ["在下面扫码，用你本人的飞书账号登录"]}
                if self.expired:
                    st["error"] = "登录已失效，请重新扫码"
                return st
            phase = {"up": "已连上", "down": "正在重连", "": "正在连接"}.get(self.link, self.link)
            return {"state": "ok", "account": self.account, "account_id": self.backend.personal_account(),
                    "sync_state": {"up": "", "down": "disconnected"}.get(self.link, "pending"),
                    "detail": {"phase": phase}}

    def login_step(self, step):
        self.loaded.wait(LOAD_WAIT)
        b = self.backend
        if b is None:
            raise peer.Error("internal", self.loading)
        lark = self.lark
        try:
            if step != "poll" or not self.qr:
                self.renewals = 0
                self.qr = b.login_begin()
                return self._qr(self.qr)
            state = b.login_poll()
            if state == lark.QR_DONE:
                self.qr = ""
                # Drain old pushes while rendering and delivery still use the old client.
                previous = b.personal_account()
                try:
                    with self.account_free:
                        self.account_free.wait_for(lambda: not self.account_users)
                        with self.listener_mu:
                            self._stop_listener()
                        account = b.login_finish()
                except Exception:
                    if self.account:
                        self._signed_in(self.account)
                    raise
                if previous and b.personal_account() != previous:
                    self._clear_pending()
                    if self.documents is not None:
                        self.documents.clear_web_session()
                self._signed_in(account)
                return {"done": True, "account": account}
            if state == lark.QR_EXPIRED and self.renewals < QR_RENEWALS:
                self.renewals += 1
                self.qr = b.login_begin()
                return self._qr(self.qr, "二维码过期了，换了一张新的")
            if state in (lark.QR_EXPIRED, lark.QR_FAILED):
                self.qr = ""
                raise peer.Error("internal", "登录已取消或二维码过期，请重新开始")
            return self._qr(self.qr, QR_HINTS.get(state, ""))
        except peer.Error:
            raise
        except Exception as e:
            raise peer.Error("internal", "登录失败：%s" % e)

    @staticmethod
    def _qr(content, hint=""):
        return {"step": "poll", "kind": "qr", "url": content, "interval": 2, "hint": hint or QR_HINTS["waiting"]}

    def logout(self):
        self.stop.set()
        self._clear_pending()
        if self.backend is not None:
            self.backend.logout()
        if self.documents is not None:
            self.documents.clear_web_session()
        with self.mu:
            self.account, self.link, self.expired = "", "", ""
            self.starting, self.restoring = False, False
        self.changed()
        self.wake_outbox()
        self.peer.call("connector.secrets.delete", {"contribution": ID})
        return {}

    def send(self, p):
        ref, chat = p.get("ref") or "", p.get("chat") or ""
        if not ref or not chat:
            raise peer.Error("invalid_params", "a send needs ref and chat")
        with self.mu:
            if ref in self._sending_refs:
                raise peer.Error("not_ready", "这条消息正在发送")
            self._sending_refs.add(ref)
        try:
            return self._send(p, ref, chat)
        finally:
            with self.mu:
                self._sending_refs.remove(ref)

    def _send(self, p, ref, chat):
        images = p.get("images") or []
        files = p.get("files") or []
        backend = self._backend()
        expected = p.get("expected_account") or ""
        lark = self.lark
        if images and not expected:
            from lark_images import decode_images

            try:
                images = decode_images(images)
            except lark.NotSent as e:
                raise peer.Error("cannot_send", str(e)) from e
        if files and not expected:
            from lark_files import decode_files

            try:
                files = decode_files(files)
            except lark.NotSent as e:
                raise peer.Error("cannot_send", str(e)) from e
        with self.mu:
            done = self.sent.get(ref)
        if done and done.get("id"):
            return {"message_id": done["id"]}
        if done:
            raise peer.Error("uncertain", "这条上次发到一半，可能已经发出，不再重发")
        text, footer = p.get("text") or "", (p.get("footer") or "").strip()
        if footer and text.rstrip().endswith(footer):
            text = text.rstrip()[:-len(footer)].rstrip()

        def before_submit(rendered):
            # Tell the host first, claim second: a restart while the host is
            # stuck must leave the ref free, since nothing has gone out yet.
            self._announce_sending(ref, chat, rendered)
            self._claim_send(ref)

        no_badge = []
        try:
            link = p.get("link") or ""
            if expected:
                if images or files or footer or p.get("reply_to") or p.get("reply_mode"):
                    raise lark.NotSent("以本人身份只支持直接发送文字")
                self._claim_send(ref)
                mid = backend.post_bot_dm_text(expected, chat, text)
            else:
                mid = backend.post(chat, text, footer, p.get("reply_to") or "", p.get("reply_mode") or "",
                                   images=images, files=files, link=link, before_submit=before_submit, ref=ref,
                                   badge_app=p.get("badge_app") or "", on_no_badge=no_badge.append)
        except peer.Error:  # from before_submit: nothing went out
            raise
        except lark.NotSent as e:
            self._mark(ref, None)
            raise peer.Error("cannot_send", str(e))
        except lark.Unsure as e:
            raise peer.Error("uncertain", str(e))
        except Exception as e:
            raise peer.Error("uncertain", "发送时出错，可能已经发出：%s" % e)
        try:
            self._mark(ref, {"at": time.time(), "id": mid})
        except OSError as e:  # it went out: say so even if the record didn't stick
            log.error("recording send %s: %s", ref, e)
        return {"message_id": mid, **({"no_badge": no_badge[0]} if no_badge else {})}

    def _announce_sending(self, ref, chat, rendered):
        """Gives the host the visible text so it can hold the echo; a slow or older host never stops the send."""
        code = ""
        if rendered and self.peer.serving:
            try:
                self.peer.call("channel.sending", {
                    "contribution": ID, "ref": ref, "chat_id": chat, "text": rendered}, wait=SENDING_LIMIT)
            except peer.Error as e:
                code = e.code
                log.debug("channel.sending %s: %s", ref, e)
        if code == "closed" or self.peer.closed.is_set():
            # The next process may be handed this ref: leave it unclaimed and unsent.
            raise peer.Error("not_ready", "Duomu 正在重启，这条还没发")

    def send_status(self, p):
        """Strictly read-only receipt lookup for a prior send ref.

        Never claims the ref, never mutates sent.json, and never posts a message.
        """
        ref = p.get("ref") or ""
        if not ref:
            raise peer.Error("invalid_params", "send_status needs ref")
        with self.mu:
            done = self.sent.get(ref)
            in_flight = ref in self._sending_refs
        if done and done.get("id"):
            return {"state": "sent", "message_id": str(done["id"])}
        if in_flight:
            return {"state": "pending"}
        if done:
            return {"state": "uncertain", "reason": "这条上次发到一半，可能已经发出，不再重发"}
        return {"state": "not_found"}

    def _backend(self):
        """The signed-in backend, or the error to answer."""
        with self.mu:
            starting = self.starting or self.restoring
            backend, account = self.backend, self.account
        if not account and starting:
            raise peer.Error("not_ready", "飞书正在启动连接")
        if backend is None or not account:
            raise peer.Error("not_signed_in", "飞书没有登录")
        return backend

    @contextlib.contextmanager
    def account_kept(self):
        """No other account signs in while this is held; it may be held several times over."""
        with self.account_free:
            self.account_users += 1
        try:
            yield
        finally:
            with self.account_free:
                self.account_users -= 1
                self.account_free.notify_all()

    def working(self, p):
        self._backend().mark_working(p.get("message_id") or "")  # once: your own request may be marked already
        return {}

    # Sends already made, by ref: a ref goes out once, across restarts.

    def _sent_file(self):
        return os.path.join(self.data, "sent.json")

    def _read_sent(self):
        try:
            with open(self._sent_file()) as f:
                return json.load(f)
        except FileNotFoundError:
            return {}
        except ValueError:
            log.warning("sent.json is damaged; starting it over")
            return {}

    def _write_json_locked(self, path, data):
        tmp = path + ".tmp"
        with open(tmp, "w", opener=lambda path, flags: os.open(path, flags, 0o600)) as f:
            json.dump(data, f, ensure_ascii=False)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)

    def _claim_send(self, ref):
        # The caller holds ref in _sending_refs and has found no earlier record of it.
        with self.write_mu:
            with self.mu:
                snapshot = dict(self.sent)
                snapshot[ref] = {"at": time.time()}
            try:
                self._write_json_locked(self._sent_file(), snapshot)
            except OSError as e:
                log.warning("claiming send %s: %s", ref, e)
                raise peer.Error("not_ready", "飞书发送记录暂时无法保存") from e
            with self.mu:
                self.sent[ref] = snapshot[ref]

    def _mark(self, ref, rec):
        with self.mu:
            if rec is None:
                self.sent.pop(ref, None)
            else:
                self.sent[ref] = rec
            old = time.time() - SENT_KEEP
            self.sent = {k: v for k, v in self.sent.items() if v.get("at", 0) > old}
        with self.write_mu:  # outside mu during I/O, snapshot inside write_mu so older writes never win
            with self.mu:
                snapshot = dict(self.sent)
            self._write_json_locked(self._sent_file(), snapshot)

    # Starting, signing in, listening.

    def start(self):
        stop = self.stop
        try:
            try:
                backend = self._load()
            except Exception as e:
                log.error("%s", e)
                with self.mu:
                    self.loading = str(e) if isinstance(e, deps.DepsError) else "启动失败：%s" % e
                self.loaded.set()
                return
            backend.trigger, backend.ignored = self.trigger, self.ignored
            backend.working_reaction = self.working_reaction
            backend.other_trigger = self.other_trigger
            backend.other_trigger_enabled, backend.defer_group = self.other_trigger_enabled, self.defer_group
            backend.self_mention, backend.group_topics = self.self_mention, self.group_topics
            backend.rainbow_footer = self.rainbow_footer
            backend.watch_reactions = dict(self.watch_reactions)
            backend.watch_reaction_scope = dict(self.watch_reaction_scope) if self.watch_reaction_scope else None
            # Kept whether or not the switch is on, so turning it back on also
            # shows what was recalled meanwhile; the switch only gates display.
            backend.show_recalled = self.show_recalled
            try:
                backend.recall_cache = recall_cache.RecallCache(self.data)
            except (OSError, sqlite3.Error) as e:
                log.warning("recall cache: %s", e)
            with self.mu:
                self.backend = backend
            self.loaded.set()
            saved = self._saved(stop)
            with self.mu:
                self.restoring = bool(saved) and not stop.is_set()
            tries = 0
            while saved and not stop.is_set():
                try:
                    account = backend.restore(saved)
                    if not stop.is_set():
                        self._signed_in(account)
                    break
                except self.lark.Expired as e:
                    log.warning("kept sign-in no longer valid: %s", str(e).splitlines()[0])
                    with self.mu:
                        self.expired = "expired"
                    break
                except OSError as e:  # Feishu not reached (requests' errors are OSErrors too): the sign-in stands
                    wait = RESTORE_WAITS[tries] if tries < len(RESTORE_WAITS) else RESTORE_RETRY
                    tries += 1
                    if tries == 1:
                        self._link("down")
                    log.warning("Feishu not reached, trying again in %ds: %s", wait, self.lark.short_reason(str(e)))
                    if stop.wait(wait):
                        break
                except Exception as e:  # a fault here, not Feishu: say so instead of waiting on the network forever
                    log.exception("signing in again failed")
                    with self.mu:
                        self.loading = "登录出错：%s" % e
                        self.backend = None
                    break
        finally:
            with self.mu:
                self.starting = False
                self.restoring = False
            self.changed()
            self.wake_outbox()

    def _load(self):
        fake = (os.environ.get("DUOMU_LARKX_FAKE") or os.environ.get("COLLIE_LARKX_FAKE")) == "1"
        path = os.environ.get("DUOMU_LARKX_DEPS") or os.environ.get("COLLIE_LARKX_DEPS") or deps.ensure(os.path.join(PKG, "requirements.txt"), self.data)
        sys.path.insert(1, path)
        import lark
        from doc_inbox import DocumentInbox

        self.documents = DocumentInbox(self, self.doc_config)

        self.lark = lark
        U = lark.load_upstream(PKG, self.data, self.region)
        if fake:
            import fake as fake_backend

            return fake_backend.Fake(U, self.region, self._save)
        return lark.Feishu(U, self.region, self._save, self.data)

    def _saved(self, stop):
        tries = 0
        while not stop.is_set():
            try:
                res = self.peer.call("connector.secrets.load", {"contribution": ID}) or {}
                break
            except peer.Error as e:
                wait = RESTORE_WAITS[tries] if tries < len(RESTORE_WAITS) else RESTORE_RETRY
                tries += 1
                log.warning("loading the kept sign-in, trying again in %ds: %s", wait, e.message)
                if stop.wait(wait):
                    return None
        else:
            return None
        if not res.get("data"):
            return None
        try:
            return json.loads(base64.b64decode(res["data"]))
        except ValueError:
            log.warning("the kept sign-in is damaged")
            return None

    def _save(self, saved):
        data = base64.b64encode(json.dumps(saved).encode()).decode()
        self.peer.call("connector.secrets.save", {"contribution": ID, "data": data})

    def _stop_listener(self):
        if not self.stop.is_set():
            if self.backend is not None:
                self.backend.stop()
            self.stop.set()

    def shutdown(self):
        with self.listener_mu:
            self.shutting_down = True
            self._stop_listener()

    def _signed_in(self, account):
        with self.listener_mu:
            if self.shutting_down:
                return
            self._stop_listener()
            with self.mu:
                self.account, self.expired, self.link = account, "", ""
                self.starting, self.restoring = False, False
                self.stop = threading.Event()
                stop = self.stop
            threading.Thread(target=self._listen, args=(stop,), daemon=True).start()
        self.changed()
        self.wake_outbox()

    def _wake_doc_reconcile(self):
        with self.mu:
            ready = self.link == "up" and self.backend is not None and self.documents is not None
            backend = self.backend
            documents = self.documents
            stop = self.stop
        if ready:
            documents.maybe_reconcile(backend, stop)

    def _listen(self, stop):
        try:
            backend = self.backend

            def linked(state, why=""):
                if stop.is_set():
                    return
                self._link(state, why)
                if state == "up" and hasattr(backend, "doc_feed"):
                    threading.Thread(target=self.documents.reconcile, args=(backend, stop), daemon=True).start()

            backend.on_reaction = lambda ev: self._reaction_received(ev, stop)
            backend.listen(lambda m: self._received(m, stop), linked, stop)
        except Exception as e:
            log.error("listening stopped: %s", e)
            self._link("down")

    def _link(self, state, why=""):
        with self.mu:
            if state == "expired":
                self.account, self.expired, self.link = "", why or "expired", ""
            else:
                self.link = state
        self.changed()

    def _received(self, m, stop=None):
        if stop is not None and stop.is_set():
            return False
        if self._has_pending():
            return self._queue_pending(m, stop)
        try:
            self.peer.call("channel.receive", {"contribution": ID, "message": m})
            return True
        except peer.Error as e:
            if e.code in RETRYABLE_RECEIVE:
                log.warning("handing over message %s: %s (queued for retry)", m.get("id"), e.message)
                delay = TIMEOUT_WAITS[0] if e.code == "timeout" else PENDING_WAITS[0]
                return self._queue_pending(m, stop, delay=delay, reason=e.code)
            log.warning("handing over message %s: %s", m.get("id"), e.message)
            return False

    def _reaction_received(self, ev, stop=None):
        if stop is not None and stop.is_set():
            return False
        try:
            self.peer.call("channel.reaction", {"contribution": ID, "event": ev})
            return True
        except peer.Error as e:
            log.warning("handing over reaction %s/%s: %s", ev.get("message_id"), ev.get("key"), e.message)
            return False

    def changed(self):
        self.peer.notify("connector.changed", {"contribution": ID, "scope": "status"})

    def wake_outbox(self):
        self.peer.notify("connector.changed", {"contribution": ID, "scope": "outbox"})


def _isolate_protocol_stdout():
    proto_fd = os.dup(1)
    os.dup2(2, 1)
    sys.stdout = sys.stderr
    return os.fdopen(proto_fd, "wb")


def main():
    proto_out = _isolate_protocol_stdout()
    logging.basicConfig(stream=sys.stderr, level=logging.INFO, format="%(levelname)s %(message)s")
    for handler in logging.getLogger().handlers:
        handler.addFilter(LogFilter())
    try:
        ext = Extension(wr=proto_out)
        try:
            ext.peer.serve()
        finally:
            ext.shutdown()
    finally:
        proto_out.close()


if __name__ == "__main__":
    main()
