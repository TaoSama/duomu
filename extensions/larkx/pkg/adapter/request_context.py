"""Source reads and inbound media recovery for Feishu messages."""
from datetime import datetime
import logging
import time

import forward_view
import history
import lark_inbox
import message_view
import richtext
from lark_conversations import CHAT_P2P, MSG_FILE, REQUEST_FRESH, is_request

log = logging.getLogger("larkx")
REQUEST_IMAGES = 4
CHAT_CONTEXT_MSGS = 10
CHAT_CONTEXT_CHARS = 4000
CHAT_CONTEXT_ROW_CHARS = 1000
GROUP_TIMELINE_MSGS = 6
GROUP_TIMELINE_CHARS = 1500
GROUP_TIMELINE_ROW_CHARS = 500
GROUP_TIMELINE_MAX_AGE = 24 * 3600
_UNSUPPORTED_IMAGES = "部分飞书图片未能读取"
_UNSUPPORTED_FILES = "部分飞书文件未能读取"


def is_stale(msg):
    created = int(msg.get("create_time") or 0)
    created = created / 1000 if created > 10 ** 12 else created
    return bool(created and time.time() - created > REQUEST_FRESH)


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


def enrich(adapter, msg, out, media_seen=None, *, topic_mode=False):
    """Recover a complete quote and conversation/topic history without losing the push on failure."""
    try:
        _enrich(adapter, msg, out, media_seen, topic_mode=topic_mode)
    except Exception as exc:
        # The read succeeded but the rows are not the expected structure.
        # Quick dedup already marked this message, so aborting normalize here
        # would drop the push forever; deliver the original message instead.
        # Log the stable error class only: structural accessors never embed
        # tokens or raw payloads in the exception type name.
        log.warning("request context enrich failed mid=%s: %s",
                   str(msg.get("msg_id") or ""), type(exc).__name__)


def _enrich(adapter, msg, out, media_seen=None, *, topic_mode=False):
    p2p = msg.get("chat_type") == CHAT_P2P
    deferred = adapter.defer_group and not p2p
    if out.get("updated") or adapter.ignored or deferred or not _candidate(adapter, out):
        return
    if is_stale(msg):
        return

    chat = str(msg.get("chat_id") or "")
    mid = str(msg.get("msg_id") or "")
    parent = lark_inbox.raw_id(msg.get("parent_id"))
    root = str(out.get("root_id") or "")
    cur_at = history.message_at(msg)
    in_topic = bool(root and root != mid and adapter.group_topics)
    topic_rows = []
    chat_rows = []
    quoted = None
    if in_topic:
        try:
            topic_rows = adapter.native_inbox.comments(chat, str(out.get("thread_id") or "") or root, root)
        except Exception as exc:
            log.warning("request topic context %s: %s", mid, exc)
        else:
            quoted = next((row for row in topic_rows if str(row.get("id") or "") == parent), None) if parent else None
        if topic_mode and chat:
            try:
                chat_rows = adapter.history.recent(chat)
            except Exception as exc:
                log.warning("request group timeline context %s: %s", mid, exc)
    elif chat:
        try:
            chat_rows = adapter.history.recent(chat)
        except Exception as exc:
            log.warning("request chat context %s: %s", mid, exc)
        else:
            if parent:
                quoted = next((row for row in chat_rows if str(row.get("id") or "") == parent), None)

    if parent and quoted is None:
        try:
            raw = adapter.native_inbox.message(chat, parent)
            quoted = next(iter(adapter.history.render_rows(chat, [raw])), None)
        except Exception as exc:
            log.warning("request quote %s: %s", mid, exc)

    if quoted and _is_recalled(quoted):
        out.pop("quote", None)
        quoted = None
    if quoted and not out.get("quote") and _row_text(quoted):
        out["quote"] = _row_text(quoted)

    quoted_id = parent if out.get("quote") else ""
    if in_topic:
        context = _context_rows(topic_rows, mid, quoted_id)
        if chat_rows:
            excluded = {mid}
            if quoted_id:
                excluded.add(quoted_id)
            for row in topic_rows:
                rid = str(row.get("id") or "")
                if rid:
                    excluded.add(rid)
            timeline = _chat_context_rows(
                chat_rows, excluded, exclude_root=root, p2p=False, topic_mode=True,
                cur_at=cur_at, max_msgs=GROUP_TIMELINE_MSGS, max_chars=GROUP_TIMELINE_CHARS,
                row_chars=GROUP_TIMELINE_ROW_CHARS, scope="chat", max_age=GROUP_TIMELINE_MAX_AGE,
            )
            context.extend(timeline)
    else:
        excluded = {mid}
        if quoted_id:
            excluded.add(quoted_id)
        context = _chat_context_rows(
            chat_rows, excluded, exclude_root="", p2p=p2p, topic_mode=topic_mode,
            cur_at=cur_at, max_msgs=CHAT_CONTEXT_MSGS, max_chars=CHAT_CONTEXT_CHARS,
            row_chars=CHAT_CONTEXT_ROW_CHARS, scope="", max_age=0,
        )
    if context:
        out["context"] = context
    _collect_context_media_refs(out, [out, quoted, *reversed(topic_rows)], media_seen)


def _collect_context_media_refs(out, rows, media_seen=None):
    # Prioritize the request and its quote. Bound context media references to
    # REQUEST_IMAGES so the hub's on-demand fetch stays bounded too.
    seen = set(media_seen) if media_seen else set()
    refs = list(out.get("media_refs") or [])
    incomplete_images = False
    incomplete_files = False
    for row in rows:
        if not row or _is_recalled(row):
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


def _is_recalled(row):
    view = row.get("view")
    return isinstance(view, dict) and view.get("kind") == "recalled"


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


def _parse_iso(value):
    if not value:
        return None
    try:
        return datetime.fromisoformat(str(value).replace("Z", "+00:00"))
    except ValueError:
        return None


def _context_rows(rows, current, quoted):
    out = []
    seen = set()
    for row in rows:
        if _is_recalled(row) or _is_system(row):
            continue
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


def _chat_context_rows(rows, excluded, *, exclude_root, p2p, topic_mode, cur_at, max_msgs, max_chars, row_chars, scope, max_age=0):
    eligible = []
    seen = set(excluded)
    cur_dt = _parse_iso(cur_at)
    for row in rows:
        if _is_recalled(row) or _is_system(row):
            continue
        mid = str(row.get("id") or "")
        if not mid or mid in seen:
            continue
        row_root = str(row.get("root_id") or "")
        if exclude_root and (mid == exclude_root or row_root == exclude_root):
            continue
        if not p2p and not topic_mode and _is_other_topic_reply(row):
            continue
        row_at = str(row.get("at") or "")
        if cur_dt is not None:
            row_dt = _parse_iso(row_at)
            if row_dt is not None:
                delta = (cur_dt - row_dt).total_seconds()
                if delta < 0 or (max_age > 0 and delta > max_age):
                    continue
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
    return picked


def _row_text(row):
    return str(row.get("text") or row.get("preview") or "").strip()
