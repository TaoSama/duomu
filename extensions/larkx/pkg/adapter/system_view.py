"""Render Feishu system notices without exposing unordered template parameters."""
import re

from card_view import DEFAULT_LOCALE, TEXT_MOST, content, first_translation, locale_key, localized_value, obj, seq

_PLACEHOLDER = re.compile(r"\{(\w+)\}|(?<![0-9A-Za-z_/=&?%])%([A-Za-z_][A-Za-z0-9_]*)", re.ASCII)
_KEY = re.compile(r"[\w.:-]+", re.ASCII)


def _item_text(item, locale):
    variants = item.get("i18nText")
    return (content(localized_value(variants, locale), locale) or content(item.get("text"), locale)
            or content(first_translation(variants), locale))


def _values(data, locale, separator):
    values = {str(k): content(v, locale) for k, v in obj(data.get("contents")).items()}
    for field in ("contentValues", "newContentValues", "sysContentValues"):
        for key, value in obj(data.get(field)).items():
            items = (_item_text(obj(item), locale) for item in seq(obj(value).get("items")))
            text = separator.join(filter(None, items)) or content(obj(value).get("text"), locale)
            if text:
                values[str(key)] = text
    return values


def _render(template, values):
    if not template or _KEY.fullmatch(template):
        return ""
    # A missing argument invalidates the sentence. Never infer roles from map order.
    parts = []
    start = size = 0
    for match in _PLACEHOLDER.finditer(template):
        value = values.get(match[1] or match[2])
        if not value:
            return ""
        size += match.start() - start + len(value)
        if size > TEXT_MOST:
            return ""
        parts.extend((template[start:match.start()], value))
        start = match.end()
    parts.append(template[start:])
    text = "".join(parts).strip()
    return text if len(text) <= TEXT_MOST and any(c.isalpha() for c in text) else ""


def _event_label(event, en):
    if event.startswith(("VC_MEETING_ENDED_", "VC_DEFAULT_MEETING_ENDED_", "VC_MEETING_END_NOTIFY_DURATION")):
        return "Meeting ended" if en else "会议已结束"
    if event in ("VC_MEETING_STARTED", "VC_MEETING_START_NOTIFY_CHAT"):
        return "Meeting started" if en else "会议已开始"
    if event == "USER_QUIT_GROUP":
        return "A member left the group" if en else "有成员退出了群聊"
    if event == "USER_REMOVE_OTHERS":
        return "Members were removed from the group" if en else "有成员被移出群聊"
    membership = event.removeprefix("SIMPLIFY_").removesuffix("_NO_HISTORY")
    if membership in ("USER_INVITE_OTHERS_JOIN", "USER_INVITE_OTHERS_JOIN_CHAT_MESSAGE", "USER_JOIN_VIA_SHARE",
                      "USER_JOIN_VIA_QR_CODE", "USER_JOIN_VIA_GROUP_LINK", "USER_JOIN_CHAT_BY_LINK",
                      "USER_JOIN_CHAT_WELCOME_MESSAGE", "WELCOME_USER_JOIN_FACE_TO_FACE_CHAT",
                      "USER_JOIN_CHAT_FROM_TEAM", "SYSTEM_WELCOME_USER"):
        return "New members joined the group" if en else "有新成员加入群聊"
    return ""


def system_text(data, locale=DEFAULT_LOCALE, schema=None):
    en = locale_key(locale) == "en_us"
    values = _values(data, locale, ", " if en else "、")
    localized = data.get("i18nMessageTemplate") or data.get("i18n_message_template")
    for candidate in (localized_value(localized, locale), data.get("messageTemplate"), first_translation(localized)):
        if text := _render(content(candidate, locale), values):
            return text
    guide = obj(obj(data.get("systemExtraContent")).get("guideContent"))
    for field in ("title", "subTitle"):
        if title := _render(_item_text(obj(guide.get(field)), locale), values):
            return title
    if schema:
        for event in (data.get("type"), data.get("typeNum")):
            descriptor = schema.Type.DESCRIPTOR.values_by_number.get(event)
            if descriptor and (label := _event_label(descriptor.name, en)):
                return label
    return "[System message]" if en else "[系统消息]"
