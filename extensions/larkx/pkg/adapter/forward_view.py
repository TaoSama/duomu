"""Display data for the messages carried by a Feishu merged forward."""

import richtext
from card_view import locale_key, localized_value
from lark_inbox import raw_id
from read_ahead import same_sign_in
from user_profile import chatter_profile_eligible

MERGE_FORWARD = 11
ENTRY_LIMIT = 20
ENTRY_TEXT_LIMIT = 12000


def _body(U, message, emojis, locale):
    # message_view delegates merged forwards here, so defer the import.
    import message_view

    kind = U.decoders.enum_to_int(message.get("type", 0))
    M = U.L.entities.Message
    english = locale_key(locale) == "en_us"
    if kind == M.MERGE_FORWARD:
        return "[Forwarded messages]" if english else "[合并转发]", None
    msg = message_view.decode(U, message)
    summary, data = msg["content"], msg["content_data"]
    view, preview = (message_view.describe(U, msg, emojis=emojis, locale=locale)
                     if kind in (M.POST, M.TEXT, M.IMAGE, M.STICKER, M.FILE, M.MEDIA, M.AUDIO, M.CARD, M.SYSTEM)
                     else (None, ""))
    if kind in (M.POST, M.TEXT):
        body = richtext.to_text(U.L, data.get("richText") or {}, emojis=emojis) or data.get("text") or ""
        title = data.get("title") or ""
        return "\n".join(t for t in (title, body) if t).strip() or summary, view
    if kind in (M.IMAGE, M.STICKER, M.MEDIA, M.AUDIO, M.FILE):
        labels = {M.IMAGE: ("图片", "Image"), M.STICKER: ("表情包", "Sticker"),
                  M.MEDIA: ("视频", "Video"), M.AUDIO: ("语音", "Voice message"), M.FILE: ("文件", "File")}
        name = data.get("name") if kind == M.FILE else ""
        return f"[{labels[kind][english]}] {name or ''}".rstrip(), view
    return preview or summary, view


def render(U, data, emojis=None, locale="zh_CN"):
    messages = data.get("messages") or []
    if not messages:
        return None
    thread = data.get("thread") or {}
    is_topic = bool(thread or data.get("i18nThreadTitle"))
    root = raw_id(thread.get("rootMessageId"))
    if root:
        messages = sorted(messages, key=lambda m: str(m.get("id")) != root)
    group = data.get("groupChatName") or ""
    creator = localized_value(data.get("creatorI18nNames"), locale) or data.get("p2pCreatorName")
    partner = localized_value(data.get("partnerI18nNames"), locale) or data.get("p2pPartnerName")
    if not group and creator and partner:
        group = f"{creator} and {partner}" if locale_key(locale) == "en_us" else f"{creator}与{partner}的会话"
    entries = []
    for m in messages[:ENTRY_LIMIT]:
        anonymous = m.get("anonymousInfo") or {}
        owner = thread.get("ownerId") if root and str(m.get("id")) == root else ""
        sender = anonymous.get("anonymousChatterId") if anonymous.get("isAnonymous") else m.get("fromId") or owner
        text, view = _body(U, m, emojis, locale)
        entry = dict(sender=raw_id(sender), anonymous=bool(anonymous.get("isAnonymous")), text=text[:ENTRY_TEXT_LIMIT])
        if view and view.get("nodes"):
            entry["view"] = view
        entries.append(entry)
    titles = data.get("i18nThreadTitle") or {}
    title = localized_value(titles, locale) or thread.get("topic") or next(iter(titles.values()), "")
    return dict(kind="forward", title=title, subtitle=group,
                forward=dict(type="topic" if is_topic else "messages", count=len(messages), entries=entries))


def snapshot_authors(msg, view, picture_url, locale):
    data = msg["content_data"]
    entries = view["forward"]["entries"]
    chatters = data.get("chatters") or {}
    thread = data.get("thread") or {}
    first = (data.get("messages") or [{}])[0]
    chat = (raw_id(data.get("originChatId")) or raw_id(thread.get("channelId"))
            or raw_id(first.get("chatId") or first.get("channelId")) or str(msg.get("chat_id") or ""))
    for entry in entries:
        uid = entry["sender"]
        chatter = chatters.get(uid) or {}
        name = localized_value(chatter.get("i18nName"), locale) or chatter.get("name") or ""
        if entry.pop("anonymous") or chatter.get("isAnonymous"):
            entry["sender"] = ""  # Keep the snapshot's anonymous identity.
        elif not name and uid and uid == raw_id(data.get("p2pCreatorUserId")):
            name = localized_value(data.get("creatorI18nNames"), locale) or data.get("p2pCreatorName") or ""
        elif not name and uid and uid == raw_id(data.get("p2pPartnerUserId")):
            name = localized_value(data.get("partnerI18nNames"), locale) or data.get("p2pPartnerName") or ""
        entry["sender_name"] = name
        entry["sender_avatar"] = picture_url(chatter.get("avatar") or {}) or picture_url({"origin": chatter.get("avatarEntity")})
    return chat, entries


def authors(adapter, forwards, picture_url):
    with adapter._mu:
        names, client = adapter.names, adapter.client
    same_sign_in()
    for chat, entries in forwards.items():
        _lookup_authors(adapter, names, client, chat, entries, picture_url)
        for entry in entries:
            entry.pop("sender")


def _lookup_authors(adapter, names, client, chat, entries, picture_url):
    entries_by_uid = {}
    want = set()
    for entry in entries:
        uid = entry["sender"]
        if not uid:
            continue
        entries_by_uid.setdefault(uid, []).append(entry)
        name, picture = names.peek("user:" + uid), names.peek("pic:" + uid)
        entry["sender_name"] = entry["sender_name"] or name or ""
        entry["sender_avatar"] = entry["sender_avatar"] or picture or ""
        missing_name = not entry["sender_name"] and name is None
        missing_picture = not entry["sender_avatar"] and picture is None
        if (missing_name or missing_picture) and names.peek("forward-miss:" + chat + ":" + uid) is None:
            want.add(uid)
    if client is None:
        return
    for batch, people, bot_ids in adapter._chat_profile_batches(client, chat, want):
        for uid in batch:
            is_bot = uid in bot_ids
            if is_bot:
                names.put("sender_type:" + uid, 2)
                names.put("profile_sender:" + uid, False)
            person = people.get(uid) or {}
            if person and not is_bot:
                if "type" in person:
                    names.put("sender_type:" + uid, 0 if person.get("isAnonymous") else person["type"])
                names.put("profile_sender:" + uid, chatter_profile_eligible(person))
            name = person.get("localizedName") or person.get("name")
            picture = picture_url(person.get("avatar") or {})
            for entry in entries_by_uid[uid]:
                if name and not entry["sender_name"]:
                    entry["sender_name"] = names.get("user:" + uid, lambda: name) or name
                if picture and not entry["sender_avatar"]:
                    entry["sender_avatar"] = names.get("pic:" + uid, lambda: picture) or picture
                if not (entry["sender_name"] and entry["sender_avatar"]):
                    # A miss in one chat says nothing about the same user in other chats.
                    names.get("forward-miss:" + chat + ":" + uid, lambda: True)
