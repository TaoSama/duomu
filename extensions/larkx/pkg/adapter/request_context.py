"""Source reads and inbound media recovery for Feishu messages."""
import inspect
import logging
import time

import forward_view
import lark_inbox
import message_view
import richtext
from history import MEDIA_MOST
from lark_conversations import CHAT_P2P, MSG_FILE, REQUEST_FRESH, is_request

log = logging.getLogger("larkx")
REQUEST_IMAGES = 4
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


def download_own_media(adapter, msg, out):
    """Download embedded images and merged-forward media belonging to msg itself.

    Returns (seen_keys, remaining_bytes) so request_context.enrich can continue
    into quoted/topic rows without re-downloading or exceeding MEDIA_MOST.
    """
    try:
        return _download_own_media(adapter, msg, out)
    except Exception as exc:
        log.warning("inbound media failed mid=%s: %s",
                    str(msg.get("msg_id") or ""), type(exc).__name__)
        return set(), MEDIA_MOST


def _download_own_media(adapter, msg, out):
    seen = set()
    remaining = MEDIA_MOST
    if out.get("updated") or adapter.ignored or is_stale(msg):
        return seen, remaining
    chat = str(msg.get("chat_id") or "")
    mid = str(msg.get("msg_id") or "")
    if not chat or not mid:
        return seen, remaining
    view = out.get("view") or {}
    items = list(_view_media(view))
    if msg.get("msg_type") == forward_view.MERGE_FORWARD:
        items.extend(_forward_files(adapter, msg))
    if not items:
        return seen, remaining
    images = list(out.get("images") or [])
    files = list(out.get("files") or [])
    incomplete_images = False
    incomplete_files = False
    for kind, key, name in items:
        if (mid, key) in seen and key:
            continue
        if not key or remaining < 3:
            if kind == "image":
                incomplete_images = True
            else:
                incomplete_files = True
            continue
        seen.add((mid, key))
        try:
            blob = adapter.history.media(chat, mid, key, max_bytes=remaining)
            data = blob["data"]
            mime = blob["mime"]
            if not data:
                raise ValueError("empty media")
            if kind == "image" and not (mime.startswith("image/") or mime == "application/octet-stream"):
                incomplete_images = True
                continue
        except Exception as exc:
            log.warning("inbound %s %s: %s", kind, mid, exc)
            if kind == "image":
                incomplete_images = True
            else:
                incomplete_files = True
            continue
        remaining -= (len(data) // 4) * 3
        if kind == "image":
            images.append(blob)
        else:
            if name:
                blob = {**blob, "name": name}
            files.append(blob)
    if images:
        out["images"] = images
    if files:
        out["files"] = files
    if incomplete_images:
        _append_unsupported(out, _UNSUPPORTED_IMAGES)
    if incomplete_files:
        _append_unsupported(out, _UNSUPPORTED_FILES)
    return seen, remaining


def enrich(adapter, msg, out, media_state=None, *, client=None, inbox=None, native=None, cache_gen=None):
    """Recover a complete quote and same-topic history without losing the push on failure."""
    try:
        _enrich(adapter, msg, out, media_state,
                client=client, inbox=inbox, native=native, cache_gen=cache_gen)
    except Exception as exc:
        # The read succeeded but the rows are not the expected structure.
        # Quick dedup already marked this message, so aborting normalize here
        # would drop the push forever; deliver the original message instead.
        # Log the stable error class only: structural accessors never embed
        # tokens or raw payloads in the exception type name.
        log.warning("request context enrich failed mid=%s: %s",
                   str(msg.get("msg_id") or ""), type(exc).__name__)


def _same_session(adapter, client, cache_gen):
    cur = getattr(adapter, "client", None)
    if cur is not client:
        return False
    if client is not None and cache_gen is not None and hasattr(adapter, "_session_cache_gen"):
        return adapter._session_cache_gen(client) == cache_gen
    return True


def _call_bound(fn, *args, **kwargs):
    params = inspect.signature(fn).parameters
    if any(p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values()):
        return fn(*args, **kwargs)
    return fn(*args, **{k: v for k, v in kwargs.items() if k in params})


def _enrich(adapter, msg, out, media_state=None, *, client=None, inbox=None, native=None, cache_gen=None):
    deferred = adapter.defer_group and msg.get("chat_type") != CHAT_P2P
    if out.get("updated") or adapter.ignored or deferred or not _candidate(adapter, out):
        return
    if is_stale(msg):
        return

    if client is None:
        client = getattr(adapter, "client", None)
    if inbox is None:
        inbox = adapter.history
    if native is None:
        native = adapter.native_inbox
    if cache_gen is None and client is not None and hasattr(adapter, "_session_cache_gen"):
        cache_gen = adapter._session_cache_gen(client)
    if not _same_session(adapter, client, cache_gen):
        return

    chat = str(msg.get("chat_id") or "")
    mid = str(msg.get("msg_id") or "")
    parent = lark_inbox.raw_id(msg.get("parent_id"))
    root = str(out.get("root_id") or "")
    rows = []
    quoted = None
    if root and root != mid and adapter.group_topics:
        try:
            rows = _call_bound(native.comments, chat, str(out.get("thread_id") or "") or root, root,
                               client=client, history=inbox, cache_gen=cache_gen)
        except Exception as exc:
            log.warning("request topic context %s: %s", mid, exc)
        else:
            if not _same_session(adapter, client, cache_gen):
                return
            quoted = next((row for row in rows if str(row.get("id") or "") == parent), None) if parent else None

    if parent and quoted is None:
        if not _same_session(adapter, client, cache_gen):
            return
        try:
            raw = _call_bound(native.message, chat, parent, client=client)
            if not _same_session(adapter, client, cache_gen):
                return
            quoted = next(iter(_call_bound(inbox.render_rows, chat, [raw],
                                           resolve_recalled=False, cache_gen=cache_gen)), None)
        except Exception as exc:
            log.warning("request quote %s: %s", mid, exc)

    if not _same_session(adapter, client, cache_gen):
        return
    if quoted and (quoted.get("view") or {}).get("kind") != "recalled" and not out.get("quote") and _row_text(quoted):
        out["quote"] = _row_text(quoted)
    context = _context_rows(rows, mid, parent if out.get("quote") else "")
    if context:
        out["context"] = context
    _recover_media(adapter, chat, out, [out, quoted, *reversed(rows)], media_state)


def _recover_media(adapter, chat, out, rows, media_state=None):
    # Prioritize the request and its quote. Bound both network work and the
    # combined base64 attachment data in the single channel.receive frame.
    seen = set(media_state[0]) if media_state else set()
    remaining = media_state[1] if media_state else MEDIA_MOST
    images = list(out.get("images") or [])
    files = list(out.get("files") or [])
    incomplete_images = False
    incomplete_files = False
    for row in rows:
        if not row:
            continue
        source = str(row.get("id") or "")
        view = row.get("view") or {}
        for kind, key, name in _view_media(view):
            if (source, key) in seen and key:
                continue
            if not key or len(seen) >= REQUEST_IMAGES or remaining < 3:
                if kind == "image":
                    incomplete_images = True
                else:
                    incomplete_files = True
                continue
            seen.add((source, key))
            try:
                blob = adapter.history.media(chat, source, key, max_bytes=remaining)
                data = blob["data"]
                mime = blob["mime"]
                if not data:
                    raise ValueError("empty media")
                if kind == "image" and not (mime.startswith("image/") or mime == "application/octet-stream"):
                    incomplete_images = True
                    continue
            except Exception as exc:
                log.warning("request %s %s: %s", kind, source, exc)
                if kind == "image":
                    incomplete_images = True
                else:
                    incomplete_files = True
                continue
            remaining -= (len(data) // 4) * 3
            if kind == "image":
                images.append(blob)
            else:
                if name:
                    blob = {**blob, "name": name}
                files.append(blob)
    if images:
        out["images"] = images
    if files:
        out["files"] = files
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


def _row_text(row):
    return str(row.get("text") or row.get("preview") or "").strip()
