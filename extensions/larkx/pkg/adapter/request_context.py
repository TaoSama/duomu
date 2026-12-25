"""Source reads and inbound media recovery for Feishu messages."""
from concurrent.futures import ThreadPoolExecutor, TimeoutError as FutureTimeout
from datetime import datetime
import logging
import threading
import time

import forward_view
import history
import lark_inbox
import message_view
import richtext
from lark_conversations import CHAT_P2P, MSG_FILE, MSG_TEXT, REQUEST_FRESH, is_request

log = logging.getLogger("larkx")
REQUEST_IMAGES = 4
CHAT_CONTEXT_MSGS = 10
CHAT_CONTEXT_CHARS = 4000
CHAT_CONTEXT_ROW_CHARS = 1000
GROUP_TIMELINE_MSGS = 6
GROUP_TIMELINE_CHARS = 1500
GROUP_TIMELINE_ROW_CHARS = 500
GROUP_TIMELINE_MAX_AGE = 24 * 3600
REQUEST_CONTEXT_TIMEOUT = 2.5
_IO_POOL = ThreadPoolExecutor(max_workers=8)
_IO_SLOTS = threading.BoundedSemaphore(8)
_UNSUPPORTED_IMAGES = "部分飞书图片未能读取"
_UNSUPPORTED_FILES = "部分飞书文件未能读取"


def is_stale(msg):
    created = history.message_at_ms(msg)
    return bool(created and time.time() - created / 1000.0 > REQUEST_FRESH)


def _append_unsupported(out, note):
    notes = out.setdefault("unsupported", [])
    if note not in notes:
        notes.append(note)


def _node_media(nodes):
    """Yield (kind, key, name) for non-sticker/non-poster images and files in a view tree."""
    for node in nodes:
        kind = node.get("kind")
        if kind == "image" and node.get("tone") not in ("sticker", "poster"):
            yield "image", node.get("key") or "", ""
        elif kind == "file":
            yield "file", node.get("key") or "", str(node.get("text") or "")
        yield from _node_media(node.get("children") or [])


def _view_media(view):
    """Yield (kind, key, name) from a message view, including merged-forward entries."""
    if not isinstance(view, dict):
        return
    if view.get("kind") == "forward":
        entries = ((view.get("forward") or {}).get("entries")) or []
        for entry in entries:
            if isinstance(entry, dict):
                yield from _node_media((entry.get("view") or {}).get("nodes") or [])
        return
    yield from _node_media(view.get("nodes") or [])


def _forward_files(adapter, msg):
    """Extract (file_key, file_name) pairs from a merged forward's file sub-messages."""
    data = msg.get("content_data") or {}
    messages = data.get("messages") or []
    if not messages:
        return []
    thread = data.get("thread") or {}
    root = lark_inbox.raw_id(thread.get("rootMessageId"))
    if root:
        messages = sorted(messages, key=lambda m: str(m.get("id")) != root)
    U = adapter.U
    files = []
    for raw in messages[:forward_view.ENTRY_LIMIT]:
        kind = U.decoders.enum_to_int(raw.get("type", 0))
        if kind != MSG_FILE:
            continue
        decoded = message_view.decode(U, raw)
        sub_data = decoded.get("content_data") or {}
        key = message_view.resource_key(U.media, MSG_FILE, sub_data)
        name = str(sub_data.get("name") or "")
        files.append(("file", key, name))
    return files


def _make_media_ref(mid, kind, key, name=""):
    ref = {"message_id": mid, "kind": kind, "key": key}
    if name:
        ref["name"] = name
    return ref


def collect_own_media_refs(adapter, msg, out):
    """Collect lightweight media descriptors for msg itself without downloading bytes.

    The hub fetches attachments on demand via connector.inbox.media only when
    the message triggers a request or matches a rule, preventing unselected
    chats from blocking channel.receive with multi-megabyte base64 frames.
    """
    try:
        return _collect_own_media_refs(adapter, msg, out)
    except Exception as exc:
        log.warning("inbound media refs failed mid=%s: %s",
                    str(msg.get("msg_id") or ""), type(exc).__name__)
        return set()


def _collect_own_media_refs(adapter, msg, out):
    seen = set()
    if out.get("updated") or adapter.ignored or is_stale(msg):
        return seen
    chat = str(msg.get("chat_id") or "")
    mid = str(msg.get("msg_id") or "")
    if not chat or not mid:
        return seen
    view = out.get("view") or {}
    items = list(_view_media(view))
    if msg.get("msg_type") == forward_view.MERGE_FORWARD:
        items.extend(_forward_files(adapter, msg))
    if not items:
        return seen
    refs = list(out.get("media_refs") or [])
    incomplete_images = False
    incomplete_files = False
    for kind, key, name in items:
        if (mid, key) in seen and key:
            continue
        if not key:
            if kind == "image":
                incomplete_images = True
            else:
                incomplete_files = True
            continue
        seen.add((mid, key))
        refs.append(_make_media_ref(mid, kind, key, name if kind == "file" else ""))
    if refs:
        out["media_refs"] = refs
    if incomplete_images:
        _append_unsupported(out, _UNSUPPORTED_IMAGES)
    if incomplete_files:
        _append_unsupported(out, _UNSUPPORTED_FILES)
    return seen


def may_enrich(adapter, msg):
    """Fast pure-memory precheck so push threads can offload candidate requests."""
    try:
        mtype = msg.get("msg_type")
        if mtype not in (richtext.MSG_POST, MSG_TEXT):
            return False
        M = adapter.U.L.entities.Message
        if message_view.is_removed(M, msg) or msg.get("status") == M.MODIFIED:
            return False
        p2p = msg.get("chat_type") == CHAT_P2P
        if adapter.ignored or (adapter.defer_group and not p2p) or is_stale(msg):
            return False
        mid = str(msg.get("msg_id") or "")
        chat = str(msg.get("chat_id") or "")
        if not mid or not chat:
            return False
        if hasattr(adapter, "is_known_recalled") and adapter.is_known_recalled(chat, mid):
            return False
        with adapter._mu:
            if msg.get("cid") and msg["cid"] in adapter.own_cids:
                return False
            if mid in adapter.recent:
                return False
        sender = str(msg.get("from_id") or "")
        text, mention, mentions = adapter._written_details(
            sender, msg.get("content_data") or {}, allow_emoji_fetch=False,
        )
        probe = {"text": text, "mention": mention, "mentions": mentions}
        return _candidate(adapter, probe)
    except Exception:
        return False


def is_candidate_request(adapter, msg, out):
    """Return True when msg/out is a fresh non-deferred candidate request eligible for context enrichment."""
    p2p = msg.get("chat_type") == CHAT_P2P
    deferred = adapter.defer_group and not p2p
    if out.get("updated") or adapter.ignored or deferred or not _candidate(adapter, out):
        return False
    return not is_stale(msg)


def _fetch_recent_chat(adapter, chat):
    """Fetch recent chat rows plus upstream pagination has_more while respecting history.recent test stubs."""
    hist = adapter.history
    if "recent" in getattr(hist, "__dict__", {}):
        return hist.recent(chat), False
    if hasattr(hist, "page"):
        rows, meta, _ = hist.page(chat)
        has_more = bool(isinstance(meta, dict) and str(meta.get("next") or "").strip())
        return rows, has_more
    return hist.recent(chat), False


def enrich(adapter, msg, out, media_seen=None, *, topic_mode=False, deadline=None, stop_event=None):
    """Recover a complete quote and conversation/topic history without losing the push on failure."""
    try:
        _enrich(adapter, msg, out, media_seen, topic_mode=topic_mode, deadline=deadline, stop_event=stop_event)
    except Exception as exc:
        # The read succeeded but the rows are not the expected structure.
        # Quick dedup already marked this message, so aborting normalize here
        # would drop the push forever; deliver the original message instead.
        # Log the stable error class only: structural accessors never embed
        # tokens or raw payloads in the exception type name.
        if not out.get("context") and is_candidate_request(adapter, msg, out):
            out["context_unavailable"] = True
        log.warning("request context enrich failed mid=%s: %s",
                    str(msg.get("msg_id") or ""), type(exc).__name__)


def _submit_bounded(fn):
    if not _IO_SLOTS.acquire(blocking=False):
        return None
    def run():
        try:
            return fn()
        finally:
            _IO_SLOTS.release()
    try:
        return _IO_POOL.submit(run)
    except Exception as exc:
        _IO_SLOTS.release()
        log.warning("request context IO pool unavailable: %s", exc)
        return None


def _await_bounded(fut, deadline, label, mid, *, reraise_value_error=False, stop_event=None):
    if fut is None:
        log.warning("request %s %s: concurrency budget exhausted", label, mid)
        return False, None
    while not fut.done():
        if stop_event is not None and stop_event.is_set():
            if fut.cancel():
                _IO_SLOTS.release()
            log.warning("request %s %s: interrupted by stop", label, mid)
            return False, None
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            if fut.cancel():
                _IO_SLOTS.release()
            log.warning("request %s %s: timed out", label, mid)
            return False, None
        wait_for = min(remaining, 0.02) if stop_event is not None else remaining
        try:
            return True, fut.result(timeout=wait_for)
        except FutureTimeout:
            continue
        except ValueError as exc:
            log.warning("request %s %s: %s", label, mid, exc)
            if reraise_value_error:
                raise
            return False, None
        except Exception as exc:
            log.warning("request %s %s: %s", label, mid, exc)
            return False, None
    try:
        return True, fut.result(timeout=0)
    except ValueError as exc:
        log.warning("request %s %s: %s", label, mid, exc)
        if reraise_value_error:
            raise
        return False, None
    except Exception as exc:
        log.warning("request %s %s: %s", label, mid, exc)
        return False, None


def _clear_quote(adapter, out, chat, parent, *, forget_recalled=False, no_trace=False):
    out.pop("quote", None)
    out.pop("reply_quote", None)
    if forget_recalled and hasattr(adapter, "_forget_recalled"):
        adapter._forget_recalled(chat, parent, no_trace=no_trace)


def _enrich(adapter, msg, out, media_seen=None, *, topic_mode=False, deadline=None, stop_event=None):
    p2p = msg.get("chat_type") == CHAT_P2P
    if not is_candidate_request(adapter, msg, out):
        return
    if stop_event is None:
        stop_event = getattr(adapter, "_stopping", None)
    if stop_event is not None and stop_event.is_set():
        return
    if deadline is None:
        deadline = time.monotonic() + REQUEST_CONTEXT_TIMEOUT
    if time.monotonic() >= deadline:
        if str(msg.get("chat_id") or ""):
            out["context_unavailable"] = True
        return

    M = adapter.U.L.entities.Message
    chat = str(msg.get("chat_id") or "")
    mid = str(msg.get("msg_id") or "")
    parent = lark_inbox.raw_id(msg.get("parent_id"))
    root = str(out.get("root_id") or "")
    tid = str(out.get("thread_id") or "")
    cur_ms = history.message_at_ms(msg)
    cur_pos = int(msg.get("position") or 0)
    in_topic = bool(root and root != mid and adapter.group_topics)
    topic_rows = []
    chat_rows = []
    topic_failed = False
    chat_failed = False
    chat_upstream_has_more = False
    quoted = None
    quoted_from_comments = False
    quoted_raw = None
    parent_seen = False

    if parent and hasattr(adapter, "is_known_recalled") and adapter.is_known_recalled(chat, parent):
        _clear_quote(adapter, out, chat, parent, forget_recalled=True)
        parent_seen = True

    if in_topic:
        topic_fut = _submit_bounded(
            lambda: adapter.native_inbox.comments(chat, tid or root, root)
        )
        chat_fut = _submit_bounded(lambda: _fetch_recent_chat(adapter, chat)) if (topic_mode and chat) else None
        ok_topic, res_topic = _await_bounded(topic_fut, deadline, "topic context", mid, stop_event=stop_event)
        if ok_topic and res_topic is not None:
            topic_rows = res_topic
            if parent and not parent_seen:
                hit = next((row for row in topic_rows if str(row.get("id") or "") == parent), None)
                if hit is not None:
                    quoted = hit
                    quoted_from_comments = True
                    parent_seen = True
        else:
            topic_failed = True
        if chat_fut is not None:
            ok_chat, res_chat = _await_bounded(chat_fut, deadline, "group timeline context", mid, stop_event=stop_event)
            if ok_chat and res_chat is not None:
                chat_rows, chat_upstream_has_more = res_chat
            else:
                chat_failed = True
    elif chat:
        chat_fut = _submit_bounded(lambda: _fetch_recent_chat(adapter, chat))
        ok_chat, res_chat = _await_bounded(chat_fut, deadline, "chat context", mid, stop_event=stop_event)
        if ok_chat and res_chat is not None:
            chat_rows, chat_upstream_has_more = res_chat
            if parent and not parent_seen:
                hit = next((row for row in chat_rows if str(row.get("id") or "") == parent), None)
                if hit is not None:
                    quoted = hit
                    parent_seen = True
        else:
            chat_failed = True

    if parent and not parent_seen and time.monotonic() < deadline and not (stop_event and stop_event.is_set()):
        def fetch_quote():
            raw = adapter.native_inbox.message(chat, parent)
            if not raw:
                return None, None, None
            if message_view.is_removed(M, raw):
                no_trace = bool(raw.get("isNoTraceRemoved") or raw.get("is_no_trace_removed"))
                return "no_trace" if no_trace else "recalled", None, raw
            if raw.get("type") == M.SYSTEM:
                return "invalid", None, raw
            rendered = next(iter(adapter.history.render_rows(chat, [raw])), None)
            return "ok", rendered, raw

        quote_fut = _submit_bounded(fetch_quote)
        try:
            ok_quote, res_quote = _await_bounded(
                quote_fut, deadline, "quote", mid, reraise_value_error=True, stop_event=stop_event,
            )
        except ValueError:
            _clear_quote(adapter, out, chat, parent, forget_recalled=True)
            quoted = None
        else:
            if ok_quote and res_quote is not None:
                status, rendered, raw = res_quote
                if status in ("recalled", "no_trace"):
                    _clear_quote(adapter, out, chat, parent, forget_recalled=True, no_trace=(status == "no_trace"))
                    quoted = None
                elif status == "invalid":
                    _clear_quote(adapter, out, chat, parent, forget_recalled=False)
                    quoted = None
                else:
                    quoted = rendered
                    quoted_raw = raw

    cached_root = ""
    if parent:
        with adapter._mu:
            rec = adapter.recent.get(parent)
            meta = adapter.msg_meta.get(parent)
        cached_root = (meta or {}).get("root_id") or (rec[0] if rec else "") or ""

    if quoted is not None:
        verdict = quote_verdict(
            quoted, M=M, adapter=adapter, chat=chat, in_topic=in_topic, root=root, tid=tid,
            p2p=p2p, topic_mode=topic_mode, cur_ms=cur_ms, cur_id=mid, cur_pos=cur_pos,
            from_topic_comments=quoted_from_comments, raw=quoted_raw, cached_root=cached_root,
        )
        if verdict in ("recalled", "no_trace"):
            _clear_quote(adapter, out, chat, parent, forget_recalled=True, no_trace=(verdict == "no_trace"))
            quoted = None
        elif verdict == "invalid":
            _clear_quote(adapter, out, chat, parent, forget_recalled=False)
            quoted = None

    if quoted and not out.get("quote") and _row_text(quoted):
        out["quote"] = _row_text(quoted)

    quoted_id = parent if out.get("quote") else ""
    eligible_topic_rows = _eligible_topic_rows(
        topic_rows, M=M, adapter=adapter, chat=chat, root=root, tid=tid,
        cur_ms=cur_ms, cur_id=mid, cur_pos=cur_pos,
    ) if in_topic else []

    context_has_more = False
    context_unavailable = False
    if in_topic:
        context = _context_rows(eligible_topic_rows, mid, quoted_id)
        if chat_rows:
            excluded = {mid}
            if quoted_id:
                excluded.add(quoted_id)
            for row in eligible_topic_rows:
                rid = str(row.get("id") or "")
                if rid:
                    excluded.add(rid)
            timeline, timeline_has_more = _chat_context_rows(
                chat_rows, excluded, M=M, adapter=adapter, chat=chat, exclude_root=root, p2p=False, topic_mode=True,
                cur_ms=cur_ms, cur_id=mid, cur_pos=cur_pos, max_msgs=GROUP_TIMELINE_MSGS,
                max_chars=GROUP_TIMELINE_CHARS, row_chars=GROUP_TIMELINE_ROW_CHARS,
                scope="chat", max_age=GROUP_TIMELINE_MAX_AGE,
            )
            context.extend(timeline)
            context_has_more = timeline_has_more or chat_upstream_has_more
        elif chat_upstream_has_more:
            context_has_more = True
        context_unavailable = topic_failed
    elif topic_mode:
        excluded = {mid}
        if quoted_id:
            excluded.add(quoted_id)
        context, chat_has_more = _chat_context_rows(
            chat_rows, excluded, M=M, adapter=adapter, chat=chat, exclude_root="", p2p=False, topic_mode=True,
            cur_ms=cur_ms, cur_id=mid, cur_pos=cur_pos, max_msgs=GROUP_TIMELINE_MSGS,
            max_chars=GROUP_TIMELINE_CHARS, row_chars=GROUP_TIMELINE_ROW_CHARS,
            scope="chat", max_age=GROUP_TIMELINE_MAX_AGE,
        )
        context_has_more = chat_has_more or chat_upstream_has_more
        context_unavailable = chat_failed
    else:
        excluded = {mid}
        if quoted_id:
            excluded.add(quoted_id)
        context, chat_has_more = _chat_context_rows(
            chat_rows, excluded, M=M, adapter=adapter, chat=chat, exclude_root="", p2p=p2p, topic_mode=False,
            cur_ms=cur_ms, cur_id=mid, cur_pos=cur_pos, max_msgs=CHAT_CONTEXT_MSGS,
            max_chars=CHAT_CONTEXT_CHARS, row_chars=CHAT_CONTEXT_ROW_CHARS,
            scope="", max_age=0,
        )
        context_has_more = chat_has_more or chat_upstream_has_more
        context_unavailable = chat_failed
    if context:
        out["context"] = context
    if context_has_more:
        out["context_has_more"] = True
    if context_unavailable:
        out["context_unavailable"] = True
    _collect_context_media_refs(
        out, [out, quoted, *reversed(eligible_topic_rows)], media_seen,
        M=M, adapter=adapter, chat=chat,
    )


def _collect_context_media_refs(out, rows, media_seen=None, *, M=None, adapter=None, chat=""):
    # Prioritize the request and its quote. Bound context media references to
    # REQUEST_IMAGES so the hub's on-demand fetch stays bounded too.
    seen = set(media_seen) if media_seen else set()
    refs = list(out.get("media_refs") or [])
    incomplete_images = False
    incomplete_files = False
    for row in rows:
        if not row or _is_recalled(row, M, adapter=adapter, chat=chat) or _is_system(row):
            continue
        source = str(row.get("id") or "")
        view = row.get("view") or {}
        for kind, key, name in _view_media(view):
            if (source, key) in seen and key:
                continue
            if not source or not key or len(seen) >= REQUEST_IMAGES:
                if kind == "image":
                    incomplete_images = True
                else:
                    incomplete_files = True
                continue
            seen.add((source, key))
            refs.append(_make_media_ref(source, kind, key, name if kind == "file" else ""))
    if refs:
        out["media_refs"] = refs
    if incomplete_images:
        _append_unsupported(out, _UNSUPPORTED_IMAGES)
    if incomplete_files:
        _append_unsupported(out, _UNSUPPORTED_FILES)


def _candidate(adapter, out):
    text = str(out.get("text") or "")
    mentions = out.get("mentions") or []
    trigger = adapter.trigger or "/ai"
    if adapter.other_trigger_enabled and richtext.mention_after_trigger(text, mentions, trigger):
        return False
    if out.get("mention") or is_request(text, trigger):
        return True
    if adapter.other_trigger_enabled and is_request(text, adapter.other_trigger):
        return True
    # Either word order is valid for directed group requests. This conservative
    # candidate superset leaves every permission decision to the hub.
    return adapter.other_trigger_enabled and any(row.get("target") == "self" for row in mentions)


def _is_no_trace_removed(row, adapter=None, chat=""):
    if not isinstance(row, dict):
        return False
    if row.get("isNoTraceRemoved") or row.get("is_no_trace_removed"):
        return True
    rid = str(row.get("id") or row.get("msg_id") or "")
    if adapter is not None and chat and rid and hasattr(adapter, "is_no_trace_recalled"):
        return adapter.is_no_trace_recalled(chat, rid)
    return False


def _is_recalled(row, M=None, *, adapter=None, chat=""):
    if not isinstance(row, dict):
        return False
    view = row.get("view")
    if isinstance(view, dict) and view.get("kind") == "recalled":
        return True
    if M is not None and message_view.is_removed(M, row):
        return True
    if (row.get("isRemoved") or row.get("isNoTraceRemoved")
            or row.get("is_removed") or row.get("is_no_trace_removed")):
        return True
    rid = str(row.get("id") or row.get("msg_id") or "")
    if adapter is not None and chat and rid and hasattr(adapter, "is_known_recalled"):
        return adapter.is_known_recalled(chat, rid)
    return False


def _is_system(row):
    view = row.get("view")
    return isinstance(view, dict) and view.get("kind") == "system"


def _is_other_topic_reply(row):
    mid = str(row.get("id") or "")
    root = str(row.get("root_id") or "")
    return bool(root and root != "0" and root != mid)


def _clip_runes(text, limit):
    text = text.strip()
    if limit <= 0:
        return ""
    if len(text) <= limit:
        return text
    if limit <= 2:
        return text[:limit]
    return text[:limit - 2].rstrip() + " …"


def _parse_iso_ms(value):
    if not value:
        return 0
    try:
        dt = datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    except ValueError:
        return 0
    return int(round(dt.timestamp() * 1000))


def _row_ms(row):
    ms = history.message_at_ms(row)
    if ms > 0:
        return ms
    return _parse_iso_ms(row.get("at"))


def _row_position(row):
    pos = row.get("inbox_position")
    if isinstance(pos, dict) and pos.get("position") is not None:
        try:
            return int(pos["position"])
        except (TypeError, ValueError):
            return 0
    try:
        return int(row.get("position") or 0)
    except (TypeError, ValueError):
        return 0


def _time_allowed(row, *, cur_ms, cur_id, cur_pos=0, max_age=0, allow_missing_at=False):
    row_ms = _row_ms(row)
    if max_age > 0:
        if cur_ms <= 0 or row_ms <= 0:
            return False
        delta_ms = cur_ms - row_ms
        if delta_ms < 0 or delta_ms > max_age * 1000:
            return False
    elif cur_ms > 0:
        if row_ms <= 0:
            return bool(allow_missing_at)
        delta_ms = cur_ms - row_ms
        if delta_ms < 0:
            return False
    else:
        return True

    if delta_ms == 0:
        row_pos = _row_position(row)
        if cur_pos > 0 and row_pos >= cur_pos:
            return False
        row_id = str(row.get("id") or "")
        if cur_id.isdigit() and row_id.isdigit() and int(row_id) > int(cur_id):
            return False
    return True


def _raw_contradicts_topic(raw, root):
    if not isinstance(raw, dict):
        return False
    raw_root = lark_inbox.raw_id(raw.get("rootId"))
    if raw_root and raw_root != root:
        return True
    pos = raw.get("position")
    if pos is not None:
        try:
            if int(pos) >= 0 and not raw_root and not lark_inbox.raw_id(raw.get("threadId")):
                return True
        except (TypeError, ValueError):
            pass
    return False


def quote_verdict(row, *, M, adapter=None, chat="", in_topic=False, root="", tid="",
                  p2p=False, topic_mode=False, cur_ms=0, cur_id="", cur_pos=0,
                  from_topic_comments=False, raw=None, cached_root="", allow_missing_at=False):
    row_chat = str(row.get("chat_id") or "")
    if row_chat and chat and row_chat != chat:
        return "invalid"
    row_id = str(row.get("id") or "")
    row_root = lark_inbox.raw_id(row.get("root_id"))
    row_tid = lark_inbox.raw_id(row.get("thread_id"))
    if raw is not None:
        row_root = lark_inbox.raw_id(raw.get("rootId")) or row_root
        row_tid = lark_inbox.raw_id(raw.get("threadId"))
    if in_topic:
        if not lark_inbox.topic_ids_match(root, tid, row_root, row_tid):
            return "invalid"
        belongs = (
            from_topic_comments
            or (root and (row_id == root or row_root == root))
            or (tid and row_tid == tid)
            or (not row_root and cached_root == root and not _raw_contradicts_topic(raw, root))
        )
        if not belongs:
            return "invalid"
    elif not p2p and not topic_mode and _is_other_topic_reply(row):
        return "invalid"
    if _is_recalled(row, M, adapter=adapter, chat=chat):
        return "no_trace" if _is_no_trace_removed(row, adapter=adapter, chat=chat) else "recalled"
    if _is_system(row):
        return "invalid"
    if not _time_allowed(row, cur_ms=cur_ms, cur_id=cur_id, cur_pos=cur_pos, max_age=0,
                         allow_missing_at=allow_missing_at):
        return "invalid"
    return "ok"


def _eligible_topic_rows(rows, *, M, adapter, chat, root, tid, cur_ms, cur_id, cur_pos):
    return [row for row in rows if quote_verdict(
        row, M=M, adapter=adapter, chat=chat, in_topic=True, root=root, tid=tid,
        cur_ms=cur_ms, cur_id=cur_id, cur_pos=cur_pos, from_topic_comments=True,
    ) == "ok"]


def _context_rows(rows, current, quoted):
    out = []
    seen = set()
    for row in rows:
        mid = str(row.get("id") or "")
        text = _row_text(row)
        if not mid or mid == current or mid == quoted or mid in seen or not text:
            continue
        seen.add(mid)
        out.append({
            "id": mid, "sender": str(row.get("sender") or ""),
            "sender_name": str(row.get("sender_name") or ""),
            "owner": bool(row.get("owner")),
            "at": str(row.get("at") or ""), "text": text,
        })
    return out


def _chat_context_rows(rows, excluded, *, M, adapter, chat, exclude_root, p2p, topic_mode, cur_ms, cur_id, cur_pos,
                       max_msgs, max_chars, row_chars, scope, max_age=0):
    eligible = []
    seen = set(excluded)
    omitted_older = False
    for row in rows:
        if _is_recalled(row, M, adapter=adapter, chat=chat) or _is_system(row):
            continue
        row_chat = str(row.get("chat_id") or "")
        if row_chat and chat and row_chat != chat:
            continue
        mid = str(row.get("id") or "")
        if not mid or mid in seen:
            continue
        row_root = str(row.get("root_id") or "")
        if exclude_root and (mid == exclude_root or row_root == exclude_root):
            continue
        if not p2p and not topic_mode and _is_other_topic_reply(row):
            continue
        if not _time_allowed(row, cur_ms=cur_ms, cur_id=cur_id, cur_pos=cur_pos, max_age=max_age):
            if max_age > 0 and _row_text(row) and _time_allowed(
                row, cur_ms=cur_ms, cur_id=cur_id, cur_pos=cur_pos, max_age=0,
            ):
                omitted_older = True
            continue
        row_at = str(row.get("at") or "")
        text = _row_text(row)
        if not text:
            continue
        seen.add(mid)
        eligible.append((row, mid, row_at, text))

    picked = []
    used = 0
    for row, mid, row_at, text in reversed(eligible):
        if len(picked) >= max_msgs:
            break
        clipped = _clip_runes(text, row_chars)
        if used + len(clipped) > max_chars:
            if picked:
                break
            clipped = _clip_runes(text, max_chars)
            if not clipped:
                break
        used += len(clipped)
        item = {
            "id": mid, "sender": str(row.get("sender") or ""),
            "sender_name": str(row.get("sender_name") or ""),
            "owner": bool(row.get("owner")),
            "at": row_at, "text": clipped,
        }
        if scope:
            item["scope"] = scope
        picked.append(item)
    picked.reverse()
    has_more = omitted_older or len(picked) < len(eligible)
    return picked, has_more


def _row_text(row):
    return str(row.get("text") or row.get("preview") or "").strip()
