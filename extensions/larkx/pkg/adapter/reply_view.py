"""Resolve native message replies to a short, same-chat quotation."""
import logging

from lark_inbox import _matches_chat, raw_id, require_client
import message_view

log = logging.getLogger("larkx")
SUMMARY_LIMIT = 160


def known_recalled(adapter, chat, mid):
    check = getattr(adapter, "is_known_recalled", None)
    return bool(check and check(chat, mid))


def originals(adapter, chat, links, shown, *, locale=""):
    """What the quoted messages outside the window say: {id: preview, text, sender_name}."""
    found = {}
    missing = sorted(mid for mid in set(links.values()) - shown if not known_recalled(adapter, chat, mid))
    if missing:
        try:
            reply = require_client(adapter).api("messages.PullMessagesByIdsRequest", {"messageIds": missing}) or {}
            if reply.get("status"):
                raise ValueError("gateway status %s" % reply["status"])
        except Exception as exc:
            log.warning("reply quotation lookup: %s", exc)
        else:
            pulled = reply.get("messages") or {}
            authors = {}
            for mid in missing:
                raw = pulled.get(mid)
                if not raw or str(raw.get("id")) != mid or not _matches_chat(raw, chat):
                    continue
                msg = message_view.decode(adapter.U, raw)
                if (known_recalled(adapter, chat, mid) or message_view.is_removed(adapter.U.L.entities.Message, raw)
                        or msg["msg_type"] == message_view.SYSTEM
                        or not msg["from_id"]):
                    continue
                _, preview = message_view.describe(adapter.U, msg, emojis=adapter.emojis, me=adapter.me,
                                                   locale=locale or "zh_CN")
                sender = str(msg["from_id"])
                text = ""
                if msg["msg_type"] in (message_view.TEXT, message_view.POST):
                    text = adapter._written(sender, msg["content_data"] or {})[0]
                found[mid] = {"preview": preview, "text": text}
                authors[mid] = sender
            if authors:
                adapter.cache_chat_profiles(chat, {uid for uid in authors.values() if not adapter.names.peek("user:" + uid)})
                names = {uid: adapter.user_name(uid, chat) for uid in set(authors.values())}
                for mid, uid in authors.items():
                    found[mid]["sender_name"] = names[uid]
    return found


def enrich(adapter, chat, links, rows, found):
    by_id = {**{row["id"]: row for _, row in rows}, **found}
    for _, row in rows:
        mid = links.get(row["id"])
        original = by_id.get(mid)
        if not original or known_recalled(adapter, chat, mid) or (original.get("view") or {}).get("kind") == "recalled":
            continue
        quote = quotation(mid, original["sender_name"], original["text"], original["preview"])
        if quote:
            row["reply_quote"] = quote


def quotation(mid, name, text, preview):
    # Preserve line breaks inside inline code and fences.
    summary = text.strip() if "`" in text or "~~~" in text else " ".join((preview or text).split())
    if name and summary:
        if len(summary) > SUMMARY_LIMIT:
            summary = summary[:SUMMARY_LIMIT - 1] + "…"
        return {"message_id": mid, "sender_name": name, "summary": summary}
    return None


def parent_id(msg, raw, message_type):
    mid = raw_id(msg.get("parent_id"))
    # A direct child of a topic is an ordinary comment on the root. A reply
    # to another comment can still quote that comment.
    if (not mid or mid == str(msg["msg_id"]) or
            (raw.get("threadMessageType") == message_type.THREAD_REPLY_MESSAGE or raw.get("_thread")
             or int(msg.get("position") or 0) < 0)
            and mid == str(raw.get("_root") or msg.get("root_id"))):
        return ""
    return mid
