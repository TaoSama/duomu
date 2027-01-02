"""Legacy Feishu document notifications, independent of the IM badge stream."""
import hashlib
import logging
import threading
import time
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime

import peer
import richtext
from doc_comments import _web_url
from doc_web_payload import body as web_body
from message_view import Tree

log = logging.getLogger("larkx")
KINDS = {1: "mention", 2: "comment", 3: "reply"}
PUSH_CONTENT = (1, 2, 4, 5)
PAGE_SIZE = 20
FIRST_PAGES = 6
RECONNECT_PAGES = 2
FEED_TYPES = {"inbox": 1, "done": 2}
RATE_LIMITED = 429


def _temporary(status):
    return status is not None and (status in (0, 408, RATE_LIMITED) or 500 <= status < 600)


def _failure(exc):
    """The gateway status behind a failed pull (0: no answer, None: unrelated to transport) and the wait it asked for."""
    while exc is not None:
        response = getattr(exc, "response", None)
        if response is not None:
            return response.status_code, _retry_after(response.headers.get("Retry-After") or "")
        if hasattr(exc, "status"):
            return exc.status, 0
        if isinstance(exc, OSError):
            return 0, 0
        exc = exc.__cause__
    return None, 0


def _retry_after(value):
    if value.isascii() and value.isdecimal():
        return int(value)
    try:
        return max(0, parsedate_to_datetime(value).timestamp() - time.time())
    except (TypeError, ValueError):
        return 0


def document_chat(source):
    key = "\0".join((source["account"], str(source["type"]), source["token"]))
    return "doc:v1:" + hashlib.sha256(key.encode()).hexdigest()


def _timestamp(value):
    value = int(value)
    if value > 10 ** 12:
        value /= 1000
    return datetime.fromtimestamp(value, timezone.utc).isoformat().replace("+00:00", "Z")


def _notice_ids(values):
    return {str(mid) for mid in values if str(mid).isascii() and str(mid).isdecimal() and 0 < int(mid) < 2 ** 63}


def _unread(feed):
    return _notice_ids(feed.get("unreadMessageIds") or [])


def _known(feed, extra=()):
    return _notice_ids((*extra, *(feed.get("docMessageIds") or []), feed.get("lastMessageId"))) | _unread(feed)


def _has_source(feed):
    return bool(feed.get("token") and feed.get("type"))


def _rich_parts(U, rich, self_id, emojis):
    parts = []

    def append(nodes):
        for node in nodes:
            kind, children = node["kind"], node.get("children") or []
            part = {"text": node.get("text") or ""}
            if kind == "mention":
                part["mention"] = "self" if node.get("tone") == "self" else "person"
            elif kind == "link":
                label = part["text"] or "".join(child.get("text") or "" for child in children)
                url = _web_url(node.get("url"))
                parts.append({"text": label or url, "url": url})
                continue
            elif kind == "image":
                part["text"] = part["text"] or "[图片]"
            elif kind == "emoji":
                part["text"] = "[" + part["text"] + "]"
            elif kind in ("code", "code-block"):
                parts.append({"text": part["text"] or "".join(child.get("text") or "" for child in children),
                              "literal": True})
                continue
            if part["text"]:
                parts.append(part)
            append(children)
            if kind == "paragraph":
                parts.append({"text": "\n"})

    append(Tree(U, emojis=emojis, self_id=self_id).rich(rich))
    if parts and parts[-1] == {"text": "\n"}:
        parts.pop()
    return parts if any(part.get("mention") or part.get("url") or part.get("literal") for part in parts) else []


class DocFeed:
    def __init__(self, backend):
        self.backend = backend
        self.scan_lock = threading.Lock()
        self.read_lock = threading.Lock()
        self.push_lock = threading.Lock()
        self.pending = set()
        self.failures = []  # (status, wait) for each stream the last scan could not finish

    def push(self, payload, receive):
        backend = self.backend
        client = backend.client
        account = backend._personal_account(client)
        if not account:
            return
        request = backend.U.L.docs.PushDocFeedRequest.FromString(payload)
        if request.status not in PUSH_CONTENT or not request.HasField("docFeed"):
            return
        decode = backend.U.decoders.protobuf_to_dict
        feed = decode(request.docFeed)
        messages = {mid: decode(msg) for mid, msg in request.docMessages.items()}
        # A read or metadata-only push may omit its entities.
        incomplete_unread = len(_unread(feed)) < (feed.get("newMessageCount") or 0)
        if request.status == 4 or not messages or not _has_source(feed) or incomplete_unread:
            feed_id = feed.get("id") or next((m.get("docFeedId") for m in messages.values() if m.get("docFeedId")), "")
            try:
                feed, refreshed = self.refresh(client, feed_id, _known(feed, messages))
            except peer.Error as exc:
                if exc.code != "missing":
                    raise
                if not (_has_source(feed) and messages and feed_id) or incomplete_unread:
                    log.info("document feed disappeared during push")
                    return
                if not feed.get("id"):
                    feed = {**feed, "id": str(feed_id)}
                log.info("document feed disappeared during push; using push payload")
            else:
                messages.update(refreshed)

        def forward(event):
            key = (account, event["id"], event["doc"]["notice"]["unread"])
            with self.push_lock:
                if key in self.pending:
                    return True
                self.pending.add(key)
            try:
                event["doc"]["live"] = True
                return receive(event)
            finally:
                with self.push_lock:
                    self.pending.remove(key)

        self.deliver(client, account, {str(feed.get("id") or ""): feed}, messages, forward)

    def _pull(self, client, method, params):
        from lark_inbox import _request

        try:
            return _request(self.backend, method, params, client=client, require_payload=True)
        except (OSError, ValueError) as exc:
            raise peer.Error("unavailable", "暂时无法拉取飞书文档通知") from exc

    def refresh(self, client, feed_id, known=()):
        if not feed_id:
            raise peer.Error("missing", "飞书文档通知已不可用")
        params = {"docFeedIds": [str(feed_id)]}
        known = sorted(_notice_ids(known))
        if known:
            params["missedMessageIds"] = {str(feed_id): {"messageIds": known}}
        response = self._pull(client, "docs.PullDocFeedsByIdsRequest", params)
        if not response:
            raise peer.Error("unavailable", "飞书未返回文档通知")
        feed = (response.get("docFeeds") or {}).get(str(feed_id))
        if not feed:
            raise peer.Error("missing", "飞书文档通知已不可用")
        if not _has_source(feed):
            raise peer.Error("unavailable", "飞书未返回完整的文档通知来源")
        return {**feed, "id": str(feed_id)}, {**(response.get("docMessages") or {}), **(response.get("missedDocMessages") or {})}

    def deliver(self, client, account, feeds, messages, receive):
        backend = self.backend
        count = 0
        author_names, author_pictures = {}, {}
        self_id = account.partition(":")[2]
        unread_by_feed = {}
        try:
            authors = list(dict.fromkeys(str(m.get("fromId")) for m in messages.values()
                                         if m.get("fromId") and int(m.get("type") or 0) in KINDS))
            if authors:
                author_pictures = backend.user_pictures(backend.self_chat or "0", authors)
                author_names = {uid: backend.user_name(uid, "") for uid in authors}
        except Exception as exc:
            log.info("document notice author lookup: %s", type(exc).__name__)
        for key, message in sorted(messages.items(), key=lambda row: int(row[1].get("createTime") or 0)):
            if backend.client is not client:
                return False
            mid, feed_id = str(message.get("id") or key), str(message.get("docFeedId") or "")
            feed = feeds.get(feed_id)
            if not feed and not feed_id and len(feeds) == 1:
                feed_id, feed = next(iter(feeds.items()))
            kind = KINDS.get(int(message.get("type") or 0))
            if not kind or not feed or not mid.isdecimal() or not feed_id.isdecimal():
                continue
            source = {"account": account, "feed_id": feed_id, "token": feed.get("token") or "",
                      "type": int(feed.get("type") or 0), "url": feed.get("url") or ""}
            if not source["token"] or not source["type"]:
                continue
            sender = str(message.get("fromId") or "")
            rich = message.get("richText")
            body = (richtext.to_text(backend.U.L, rich, emojis=backend.emojis).strip() if rich else "") or message.get("content") or ""
            if feed_id not in unread_by_feed:
                unread_by_feed[feed_id] = _unread(feed)
            notice = {"id": mid, "feed_id": feed_id, "kind": kind, "unread": mid in unread_by_feed[feed_id]}
            parts = _rich_parts(backend.U, rich, self_id, backend.emojis) if rich else []
            if not parts and "<at" in body.lower():
                _, parts, _ = web_body(body, {self_id})
            if parts:
                notice["parts"] = parts
            # DocMessage IDs are notification IDs. Use only explicitly typed IDs from the source.
            for field in ("commentId", "replyId"):
                value = message.get(field)
                if value:
                    notice["comment_id" if field == "commentId" else "reply_id"] = str(value)
            event = {"id": "doc:" + mid, "chat_id": document_chat(source), "chat_kind": "doc",
                     "chat": feed.get("title") or "云文档", "text": body.strip(), "at_me": bool(message.get("isAtMe")),
                     "sender": sender, "sender_name": author_names.get(sender) or "",
                     "sender_avatar": author_pictures.get(sender) or "", "owner": sender == self_id,
                     "doc": {"source": source, "notice": notice}}
            at = message.get("createTime") or feed.get("updateTime")
            if at:
                event["at"] = _timestamp(at)
            if receive(event) is False:
                return False
            count += 1
        return count

    def _page(self, client, feed_type, cursor):
        params = {"type": feed_type, "pullFeedType": feed_type + 1, "businessType": 2,
                  "withMessageEntity": True, "count": PAGE_SIZE, "pullType": 2 if cursor else 1}
        if cursor:
            params["cursor"] = str(cursor)
        result = self._pull(client, "feed.PullFeedCardsRequest", params)
        if not set(result).intersection(("cards", "docFeeds", "docMessages", "userId", "nextCursor")):
            raise peer.Error("unavailable", "暂时无法拉取飞书文档通知")
        feeds = dict(result.get("docFeeds") or {})
        messages = dict(result.get("docMessages") or {})
        for feed_id, feed in list(feeds.items()):
            missing = sorted(_known(feed) - messages.keys())
            if not _has_source(feed) and not missing:
                missing = sorted(_known(feed))
            parts = [missing[i:i + PAGE_SIZE] for i in range(0, len(missing), PAGE_SIZE)]
            if not parts and not _has_source(feed):
                parts = [()]
            for part in parts:
                try:
                    refreshed, found = self.refresh(client, feed_id, part)
                except peer.Error as exc:
                    # The page itself was allowed, so a 403 here is about this one document.
                    if exc.code != "missing" and _failure(exc)[0] != 403:
                        raise
                    log.info("document feed skipped during scan: %s", exc.code)
                    feeds.pop(feed_id, None)
                    break
                feeds[feed_id] = refreshed
                messages.update(found)
        return feeds, messages, str(result.get("nextCursor") or "")

    def failure(self):
        """Why the last scan stopped short, for the caller's retry: a refused sign-in outweighs a temporary failure."""
        if any(status in (401, 403) for status, _ in self.failures):
            return "denied", ""
        waits = [wait for status, wait in self.failures if _temporary(status)]
        return ("fetch", max(waits)) if waits else ("incomplete", "")

    def scan(self, receive, state, save, stop):
        if not self.scan_lock.acquire(blocking=False):
            return False
        try:
            self.failures = []
            client = self.backend.client
            account = self.backend._personal_account(client)
            if not account:
                return False
            completed = True
            for name, feed_type in FEED_TYPES.items():
                try:
                    if not self._scan_stream(client, account, name, feed_type, receive, state, save, stop):
                        return False
                except (OSError, peer.Error, ValueError) as exc:
                    completed = False
                    log.warning("document notification %s scan interrupted: %s", name, type(exc).__name__)
                    self.failures.append(_failure(exc))
                    if self.failures[-1][0] == RATE_LIMITED:
                        break
            return completed
        finally:
            self.scan_lock.release()

    def _scan_stream(self, client, account, name, feed_type, receive, state, save, stop):
        key = account + ":" + name
        checkpoint = state.get(key, {})
        cursor = checkpoint.get("cursor") or ""
        restarted = False
        limit = checkpoint.get("remaining") or (RECONNECT_PAGES if checkpoint.get("complete") else FIRST_PAGES)
        for index in range(limit):
            if stop.is_set() or client is not self.backend.client:
                return False
            try:
                feeds, messages, next_cursor = self._page(client, feed_type, cursor)
            except (OSError, peer.Error, ValueError) as exc:
                status = _failure(exc)[0]
                # Keep the cursor across temporary failures and refused sign-ins; otherwise retry once from the head.
                if not cursor or restarted or _temporary(status) or status in (401, 403):
                    raise
                if stop.is_set() or client is not self.backend.client:
                    return False
                cursor, restarted = "", True
                feeds, messages, next_cursor = self._page(client, feed_type, cursor)
            if self.deliver(client, account, feeds, messages, receive) is False:
                return False
            complete = not next_cursor or next_cursor == cursor or index + 1 == limit
            checkpoint = {"cursor": "" if complete else next_cursor, "remaining": limit - index - 1,
                          "complete": complete or bool(checkpoint.get("complete")),
                          "last_success": datetime.now(timezone.utc).isoformat(),
                          "last_id": max(_notice_ids(messages), key=int, default="")}
            save({**state, key: checkpoint})
            state[key] = checkpoint
            if complete:
                return True
            cursor = next_cursor
        return True

    def mark_read(self, source, ids, client):
        from lark_inbox import _request

        def unread():
            feed, _ = self.refresh(client, source["feed_id"])
            if str(feed.get("token")) != source["token"] or int(feed.get("type") or 0) != source["type"]:
                raise peer.Error("missing", "飞书通知已变更")
            unread_ids = _unread(feed)
            if len(unread_ids) < (feed.get("newMessageCount") or 0):
                raise peer.Error("unavailable", "飞书未返回完整的文档未读状态")
            return unread_ids

        with self.read_lock:
            if self.backend.client is not client or self.backend.personal_account() != source["account"]:
                raise peer.Error("account_mismatch", "飞书扫码账号已变更")
            pending = sorted(set(ids) & unread())
            if not pending:
                return {"status": "read"}
            if self.backend.client is not client or self.backend.personal_account() != source["account"]:
                raise peer.Error("account_mismatch", "飞书扫码账号已变更")
            unconfirmed = "暂未确认飞书已读"
            try:
                _request(self.backend, "docs.PutReadDocMessagesRequest",
                         {"messageIds": pending, "token": source["token"], "type": source["type"]},
                         client=client, uncertain_message=unconfirmed)
            except ValueError as exc:
                raise peer.Error("read_failed", str(exc)) from exc
            except peer.Error as exc:
                log.info("document read request had no usable receipt: %s", exc.code)
            if not set(pending) & unread():
                return {"status": "read"}
            threading.Event().wait(0.6)
            if not set(pending) & unread():
                return {"status": "read"}
            raise peer.Error("uncertain", unconfirmed)
