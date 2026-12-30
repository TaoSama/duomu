"""Feishu message content as a bounded tree of display elements, without HTML."""
import datetime as dt
import logging
import re
import threading
import time
from urllib.parse import unquote, urlparse

import forward_view
import richtext
from card_view import (DEFAULT_LOCALE, CardTree, TEXT_MOST, VIEW_DEPTH, VIEW_NODES, allowed_action_url,
                       confirmation, content, describe_card, first_translation, json_obj, locale_key, localized_value,
                       media_key, node, obj, seq)

log = logging.getLogger("larkx")
POST, FILE, TEXT, IMAGE, SYSTEM, AUDIO, STICKER, CALENDAR, CARD, MEDIA, SHARED_EVENT, GENERAL_EVENT = 2, 3, 4, 5, 6, 7, 10, 12, 14, 15, 16, 18
BODY_MOST = 36000
INLINE_KINDS = ("text", "emoji", "mention", "link", "code")
CONTROL_KINDS = ("button", "select", "overflow", "date", "time", "datetime")
CAL_STATUS = {1: "needs_action", 2: "accept", 3: "tentative", 4: "decline", 5: "removed"}
LABELS = {POST: "富文本", FILE: "文件", IMAGE: "图片", SYSTEM: "系统消息", AUDIO: "语音", STICKER: "表情包",
          CARD: "卡片", MEDIA: "视频", CALENDAR: "日历", SHARED_EVENT: "日历", GENERAL_EVENT: "日历"}
EN_LABELS = {POST: "Rich text", FILE: "File", IMAGE: "Image", SYSTEM: "System message", AUDIO: "Voice",
             STICKER: "Sticker", CARD: "Card", MEDIA: "Video", CALENDAR: "Calendar", SHARED_EVENT: "Calendar",
             GENERAL_EVENT: "Calendar"}


def resource_key(media, kind, data):
    key = media_key(media.extract_resource_key(kind, data))
    if not key and kind == IMAGE:
        return media_key(obj(data.get("image")).get("key"))
    return key


_PREFIXED_MEDIA_KEY = re.compile(r"^([A-Za-z][A-Za-z0-9_-]{0,31}):([A-Za-z0-9_-]{1,256})$")
_DISALLOWED_KEY_PREFIXES = frozenset({"http", "https", "data", "file", "ftp", "mailto", "tel", "javascript", "vbscript"})
_URL_RESOURCE_KEY = re.compile(r"/(?:keys|static-resource(?:/v\d+)?)/([^/?#~]+)")
_IMAGE_SET_VARIANTS = ("origin", "intact", "cover", "middle", "thumbnail",
                       "middleWebp", "middle_webp", "thumbnailWebp", "thumbnail_webp")
_COVER_LOG_INTERVAL = 60.0
_COVER_LOG_MAX_KEYS = 64
_cover_log_lock = threading.Lock()
_cover_log_seen = {}


def _reset_cover_log_limit():
    with _cover_log_lock:
        _cover_log_seen.clear()


def _should_log_cover_miss(label):
    now = time.monotonic()
    with _cover_log_lock:
        last = _cover_log_seen.get(label)
        if last is not None and now - last < _COVER_LOG_INTERVAL:
            return False
        if len(_cover_log_seen) >= _COVER_LOG_MAX_KEYS:
            cutoff = now - _COVER_LOG_INTERVAL
            for k in [key for key, ts in _cover_log_seen.items() if ts < cutoff]:
                del _cover_log_seen[k]
            if len(_cover_log_seen) >= _COVER_LOG_MAX_KEYS:
                _cover_log_seen.pop(next(iter(_cover_log_seen)))
        _cover_log_seen[label] = now
        return True


def _normalize_media_key(value):
    if not isinstance(value, str):
        return ""
    raw = value.strip()
    if not raw:
        return ""
    if key := media_key(raw):
        return key
    if m := _PREFIXED_MEDIA_KEY.fullmatch(raw):
        if m.group(1).lower() not in _DISALLOWED_KEY_PREFIXES:
            return media_key(m.group(2))
        return ""
    if raw.startswith(("http://", "https://")):
        try:
            path = urlparse(raw).path
        except ValueError:
            return ""
        if m := _URL_RESOURCE_KEY.search(path):
            candidate = unquote(m.group(1)).strip()
            if key := media_key(candidate):
                return key
            if pm := _PREFIXED_MEDIA_KEY.fullmatch(candidate):
                if pm.group(1).lower() not in _DISALLOWED_KEY_PREFIXES:
                    return media_key(pm.group(2))
    return ""


def _field(item, name):
    return item.get(name) if isinstance(item, dict) else getattr(item, name, None)


def _entry_urls_key(entry, attrs):
    if not entry:
        return ""
    for attr in attrs:
        urls = _field(entry, attr)
        if isinstance(urls, (list, tuple)) or (urls is not None and not isinstance(urls, (str, bytes, dict))):
            try:
                for u in urls:
                    if key := _normalize_media_key(u):
                        return key
            except TypeError:
                pass
    return ""


def _image_set_fields(image):
    if isinstance(image, dict):
        return sorted(k for k, v in image.items() if v)
    if hasattr(image, "ListFields"):
        return sorted(fd.name for fd, _ in image.ListFields())
    return []


def _image_set_key(image):
    """Extract the best poster key from a Feishu ImageSet dict or protobuf.

    Prefer secureKey/secureUrls across all variants before falling back to
    plain top-level or variant keys/URLs: Feishu standalone MediaContent fills
    plain key fields with a legacy 20-hex placeholder that returns 403, while
    the working img_v3_* poster lives in secureKey/secureUrls.
    """
    if not image:
        return ""
    entries = [entry for variant in _IMAGE_SET_VARIANTS if (entry := _field(image, variant))]
    for entry in entries:
        for attr in ("secureKey", "secure_key"):
            if key := _normalize_media_key(_field(entry, attr)):
                return key
    for entry in entries:
        if key := _entry_urls_key(entry, ("secureUrls", "secure_urls")):
            return key
    for attr in ("key", "imageKey", "image_key"):
        if key := _normalize_media_key(_field(image, attr)):
            return key
    for entry in entries:
        if key := _normalize_media_key(_field(entry, "key")):
            return key
    for entry in entries:
        if key := _entry_urls_key(entry, ("urls",)):
            return key
    return ""


def _video_cover_key(image):
    key = _image_set_key(image)
    if not key:
        fields = _image_set_fields(image)
        label = ",".join(fields[:12]) if fields else "empty"
        if _should_log_cover_miss(label):
            log.warning("video cover key unresolved (image_fields=%s)", label)
    return key


def _positive_str(value):
    try:
        n = int(value)
    except (TypeError, ValueError):
        return ""
    return str(n) if n > 0 else ""


def _video_node(name, key, size, duration, mime, cover_key="", *, locale=DEFAULT_LOCALE):
    poster = "Video cover" if locale_key(locale) == "en_us" else "视频封面"
    kids = [node("image", name or poster, key=cover_key, tone="poster")] if cover_key else []
    return node("video", name, kids, key=key, tone=_positive_str(size), meta=content(mime), value=_positive_str(duration))


def words(nodes):
    """The first readable paragraph, excluding decorative controls."""
    for n in nodes:
        if n["kind"] in ("image", "button", "actions", "rule"):
            continue
        value = n.get("text") or words(n.get("children") or [])
        if value:
            return value
    return ""


def preview_text(text):
    text = re.sub(r"!\[([^\]]*)\]\([^)]+\)|\[([^\]]+)\]\([^)]+\)",
                  lambda m: m.group(1) or m.group(2) or "", text)
    text = re.sub(r"<[^<>]*>", "", text)
    text = re.sub(r"(?m)^\s*[#>]+\s*|\*\*|__|`", "", text)
    return " ".join(text.split())[:500]


def rich_confirmation(prop, locale):
    if not prop.HasField("confirm"):
        return {}
    return confirmation({"confirm": {"title": prop.confirm.title, "text": prop.confirm.text}}, locale)


class Tree(CardTree):
    def __init__(self, U, emojis=None, actions=None, attachments=None, sender_cannot_click=False, self_id="",
                 locale=DEFAULT_LOCALE):
        self.E = U.L.entities.RichTextElement
        self.left = VIEW_NODES
        self.characters = BODY_MOST
        self._emojis = emojis
        self._emoji_map = None
        self.actions = obj(actions)
        self.images = obj(obj(attachments).get("images"))
        self.users = obj(obj(attachments).get("atUsers"))
        self.sender_cannot_click = bool(sender_cannot_click)
        self.self_id = self_id
        self.locale = locale

    def _action_target(self, action_id, url="", disabled=False):
        if url or disabled or not action_id or self.sender_cannot_click:
            return url, ""
        act = obj(self.actions.get(action_id))
        if not act:
            return "", ""
        method = act.get("method")
        if method == 4:  # OPEN_URL
            ou = obj(act.get("openUrl"))
            return content(ou.get("pcUrl") or ou.get("url") or act.get("url")), ""
        if method in (1, 2) and allowed_action_url(act.get("url")):  # GET / POST callback
            return "", action_id
        return "", ""

    def emoji(self, key):
        if self._emoji_map is None:
            self._emoji_map = (self._emojis() if callable(self._emojis) else self._emojis) or {}
        hit = self._emoji_map.get(key)
        if isinstance(hit, (tuple, list)) and len(hit) >= 2:
            return hit[0], hit[1]
        return "", ""

    def take(self, text):
        text = text[:self.characters]
        self.characters -= len(text)
        return text

    def markdown(self, text, images=None):
        # Markdown images in cards may name a message resource rather than a URL.
        text = self.take(text)
        parts, start = [], 0
        for m in re.finditer(r"!\[([^\]\n]*)\]\(([^()\s]+)\)", text):
            ref = m.group(2)
            resource = obj(obj(images).get(ref))
            key = media_key(resource.get("token") or (ref if ref.startswith("img_") else ""))
            if not key:
                continue
            if start < m.start():
                parts.append(node("markdown", text[start:m.start()]))
            parts.append(node("image", m.group(1), key=key))
            start = m.end()
            if len(parts) >= VIEW_NODES // 4:
                break
        if start < len(text):
            parts.append(node("markdown", text[start:]))
        return parts

    def rich(self, data):
        elements = obj(obj(data.get("elements")).get("dictionary"))
        roots = data.get("elementIds") or data.get("element_ids")
        if not roots:
            descendants = {k for e in elements.values() for k in seq(obj(e).get("childIds")) if isinstance(k, str)}
            roots = [key for key in elements if key not in descendants]

        def walk(ids, depth=0):
            result = []
            for eid in seq(ids):
                if self.left <= 0 or depth > VIEW_DEPTH:
                    break
                self.left -= 1
                el = obj(elements.get(eid)) if isinstance(eid, str) else {}
                kids = walk(el.get("childIds"), depth + 1)
                result.extend(self.rich_element(el, kids))
            return result

        out = walk(roots) or ([node("text", content(data))] if content(data) else [])
        return self.group_inline(out, INLINE_KINDS)

    def rich_element(self, el, children):
        from google.protobuf.message import DecodeError

        E = self.E
        raw = el.get("property") or b""

        def prop(cls):
            value = cls()
            if isinstance(raw, bytes):
                try:
                    value.ParseFromString(raw)
                except DecodeError:
                    log.debug("could not decode %s", cls.__name__)
            return value

        tag = el.get("tag")
        if isinstance(tag, str):
            tag = E.Tag.Value(tag) if tag in E.Tag.keys() else 0
        if tag in (E.TEXT, E.B, E.I, E.U):
            text = self.take(prop(E.TextProperty).content[:TEXT_MOST])
            style = obj(el.get("style"))
            marks = (tag == E.B or style.get("fontWeight") == "bold",
                     tag == E.I or style.get("fontStyle") == "italic",
                     tag == E.U or style.get("textDecoration") == "underline",
                     style.get("textDecoration") == "line-through")
            tone = " ".join(mark for mark, enabled in zip(("bold", "italic", "underline", "strike"), marks) if enabled)
            return [node("text", text, children, tone=tone)] if text or children else []
        if tag == E.IMG:
            image = prop(E.ImageProperty)
            return [node("image", image.alt[:500], key=media_key(image.originKey or image.token))]
        if tag == E.MEDIA:
            mp = prop(E.MediaProperty)
            return [_video_node(content(mp.name), media_key(mp.key), mp.size, mp.duration, mp.mime,
                                _video_cover_key(mp.image), locale=self.locale)]
        if tag == E.A:
            a = prop(E.AnchorProperty)
            return [node("link", content(a.textContent or a.content or a.href), children, url=content(a.pcHref or a.href))]
        if tag == E.LINK:
            lp = prop(E.LinkProperty)
            return [node("link", children=children, url=content(lp.pcUrl or lp.url))]
        if tag == E.AT:
            at = prop(E.AtProperty)
            tone = "self" if self.self_id and at.userId == self.self_id else ""
            return [node("mention", content(at.content) or "@", tone=tone)]
        if tag == E.EMOTION:
            label, url = self.emoji(prop(E.EmotionProperty).key)
            return [node("emoji", label or ("Emoji" if locale_key(self.locale) == "en_us" else "表情"), url=url)]
        if tag == E.MARKDOWN:
            md = prop(E.MarkdownProperty)
            images = {k: {"token": v.originKey or v.token} for k, v in md.images.items()}
            return self.markdown(md.content[:TEXT_MOST], images)
        if tag == E.CODE_BLOCK_V2:
            cb = prop(E.CodeBlockV2Property)
            return [node("code-block", self.take("\n".join("".join(c.content for c in line.contents) for line in cb.contents)[:TEXT_MOST]))]
        if tag == E.CODE_BLOCK:
            return [node("code-block", self.take(prop(E.CodeBlockProperty).content[:TEXT_MOST]))]
        if tag == E.HR:
            return [node("rule")]
        if tag == E.BUTTON:
            bp = prop(E.ButtonProperty)
            tone = bp.mode if bp.mode in ("primary", "danger") else ""
            disabled = bool(bp.disable) or self.sender_cannot_click
            url = next((n["url"] for n in children if n.get("url")), "")
            url, action = self._action_target(bp.actionId, url, disabled)
            return [node("button", words(children), url=url, action=action, tone=tone,
                         disabled=disabled or (not url and not action), **rich_confirmation(bp, self.locale))]
        if tag == E.SELECTMENU:
            sp = prop(E.SelectMenuProperty)
            en = locale_key(self.locale) == "en_us"
            if sp.type == 2:
                ph = sp.placeHolder or ("Select a person" if en else "选择成员")
            else:
                ph = sp.placeHolder or ("Select an option" if en else "请选择")
            if sp.type == 2:  # PERSON
                return [node("select", placeholder=ph, tone="person", disabled=True)]
            _, action = self._action_target(sp.actionId)
            opts = [{"text": o.text or o.value, "value": o.value} for o in sp.options[:50]]
            return [node("select", placeholder=ph, value=sp.initialOption, action=action,
                         options=opts, disabled=not action, **rich_confirmation(sp, self.locale))]
        if tag == E.OVERFLOWMENU:
            op = prop(E.OverflowMenuProperty)
            opts = []
            for o in op.options[:20]:
                oaid = o.optionActionId or op.actionId
                ourl = content(o.url.pcUrl or o.url.url) if o.HasField("url") else ""
                ourl, oact = self._action_target(oaid, ourl)
                if o.text or o.value:
                    opts.append({k: v for k, v in dict(
                        text=o.text or o.value, value=o.value, url=ourl, action=oact,
                    ).items() if v})
            return [node("overflow", options=opts, **rich_confirmation(op, self.locale))] if opts else []
        if tag in (E.DATEPICKER, E.TIMEPICKER, E.DATETIMEPICKER):
            pkind, cls, init_field = {
                E.DATEPICKER: ("date", E.DatePickerProperty, "initialDate"),
                E.TIMEPICKER: ("time", E.TimePickerProperty, "initialTime"),
                E.DATETIMEPICKER: ("datetime", E.DatetimePickerProperty, "initialDatetime"),
            }[tag]
            dp = prop(cls)
            _, action = self._action_target(dp.actionId)
            return [node(pkind, placeholder=dp.placeHolder, value=getattr(dp, init_field, ""),
                         action=action, disabled=not action, **rich_confirmation(dp, self.locale))]
        if tag == E.PROGRESS_SELECT_OPTION:
            pp = prop(E.ProgressSelectOptionProperty)
            _, action = self._action_target(pp.actionId, disabled=pp.disable)
            label = pp.content or pp.optionCase or pp.actionParamValue
            if pp.numberOfTotal > 0:
                label = "%s (%d/%d)" % (label, pp.numberOfSelected, pp.numberOfTotal)
            return [node("button", label, action=action, name=pp.actionParamName, value=pp.actionParamValue,
                         tone="primary" if pp.selected else "", disabled=bool(pp.disable) or not action)]
        if tag == E.P and children and all(n.get("kind") in CONTROL_KINDS for n in children):
            return [node("actions", children=children)]
        container = {E.P: "paragraph", E.QUOTE: "quote", E.CODE: "code", E.H1: "heading", E.H2: "heading",
                     E.H3: "heading", E.UL: "list", E.OL: "ordered", E.LI: "item", E.COLUMNS: "columns",
                     E.COLUMN: "group", E.TABLE: "table", E.TABLE_ROW: "row", E.TABLE_CELL: "cell"}.get(tag)
        if container and children:
            return [node(container, children=children)]
        return children


def event_time(value):
    if isinstance(value, dict):
        value = value.get("timestamp") or value.get("date")
    if not value:
        return ""
    try:
        if str(value).isdigit():
            stamp = int(value)
            return dt.datetime.fromtimestamp(stamp / 1000 if stamp >= 10 ** 12 else stamp, dt.timezone.utc).isoformat()
        return dt.datetime.fromisoformat(value.replace("Z", "+00:00")).isoformat()
    except (ValueError, AttributeError, TypeError, OverflowError, OSError):
        return ""


def _ts_int(value):
    if isinstance(value, dict):
        value = value.get("timestamp")
    if isinstance(value, (int, float)) and value:
        return int(value / 1000) if value >= 10 ** 12 else int(value)
    if isinstance(value, str) and value.isdigit():
        n = int(value)
        return int(n / 1000) if n >= 10 ** 12 else n
    return 0


def calendar_meta(data, locale=DEFAULT_LOCALE):
    """Extract normalized fields and RSVP lookup identity across type 12/16/18 calendar messages."""
    cal_json = json_obj(data.get("calendar"))
    rsvp_info = obj(data.get("rsvpCardInfo"))
    event = cal_json or obj(data.get("eventCard") or rsvp_info.get("basicEventInfo") or data.get("calendarEvent"))
    invite_title = ""
    if cal_json:
        t_els = obj(obj(cal_json.get("title")).get("elements"))
        invite_title = content(obj(t_els.get("title")).get("property"), locale) or content(cal_json.get("title"), locale)
    summary = content(event.get("summary") or event.get("title"), locale)
    title = summary or invite_title or ("Event" if locale_key(locale) == "en_us" else "日程")
    subtitle = invite_title if invite_title and invite_title != title else ""

    raw_start = event.get("startTime") or event.get("start_time") or event.get("start")
    raw_end = event.get("endTime") or event.get("end_time") or event.get("end")
    location = content(event.get("location") or obj(next(iter(seq(event.get("locations"))), {})).get("name"), locale)
    if not location and cal_json:
        c_els = obj(obj(cal_json.get("contents")).get("elements"))
        location = content(obj(c_els.get("meeting_room_content")).get("property"), locale)
    desc = content(event.get("description") or event.get("desc"), locale)
    uid = content(event.get("uniqueKey") or event.get("uid") or event.get("key"))
    original_time = _ts_int(event.get("originalTime") or event.get("original_time"))
    self_status = event.get("selfAttendeeStatus")
    if self_status is None:
        self_status = event.get("self_attendee_status")
    cancelled = (bool(event.get("isDeleted")) or event.get("status") == 3
                 or (bool(cal_json) and event.get("type") == 5)
                 or rsvp_info.get("cardStatus") == 2)
    status = "cancelled" if cancelled else CAL_STATUS.get(self_status, "")
    return dict(
        title=title, subtitle=subtitle, start=event_time(raw_start), end=event_time(raw_end),
        start_ts=_ts_int(raw_start), end_ts=_ts_int(raw_end),
        all_day=bool(event.get("isAllDay") or event.get("is_all_day")),
        zone=event.get("startTimezone") or event.get("start_timezone") or "Asia/Shanghai",
        url=content(event.get("url")), location=location, desc=desc,
        uid=uid, original_time=original_time, status=status, cancelled=cancelled,
    )


def calendar(data, locale=DEFAULT_LOCALE):
    meta = calendar_meta(data, locale)
    view = dict(kind="calendar", title=meta["title"], start=meta["start"], end=meta["end"],
                all_day=meta["all_day"], url=meta["url"],
                nodes=[node("note", s) for s in (meta["location"], meta["desc"]) if s])
    if meta["subtitle"]:
        view["subtitle"] = meta["subtitle"]
    if meta["status"]:
        view["status"] = meta["status"]
    if meta["uid"] and not meta["cancelled"] and meta["status"] != "removed":
        view["action"] = "cal:%s:%d" % (meta["uid"], meta["original_time"])
    # A stable fallback for stored previews. The detail displays in the browser's timezone.
    day = ""
    if meta["start"]:
        when = dt.datetime.fromisoformat(meta["start"])
        try:
            from zoneinfo import ZoneInfo, ZoneInfoNotFoundError
            when = when.astimezone(ZoneInfo(meta["zone"])) if when.tzinfo else when
        except (ZoneInfoNotFoundError, TypeError, ValueError):
            log.debug("calendar timezone unavailable")
        day = when.strftime("%m-%d" if view["all_day"] else "%m-%d %H:%M")
    return view, " · ".join(s for s in (meta["title"], day) if s)


def system_text(data, locale=DEFAULT_LOCALE):
    en = locale_key(locale) == "en_us"
    separator = ", " if en else "、"

    def value_text(value):
        value = obj(value)
        items = []
        for item in seq(value.get("items")):
            item = obj(item)
            variants = item.get("i18nText")
            text = (content(localized_value(variants, locale), locale) or content(item.get("text"), locale)
                    or content(first_translation(variants), locale))
            if text:
                items.append(text)
        return separator.join(items) or content(value.get("text"), locale)

    values = {str(k): content(v, locale) for k, v in obj(data.get("contents")).items()}
    for key in ("contentValues", "newContentValues", "sysContentValues"):
        values.update({str(k): text for k, v in obj(data.get(key)).items() if (text := value_text(v))})
    localized = data.get("i18nMessageTemplate") or data.get("i18n_message_template")
    template = content(localized_value(localized, locale) or data.get("messageTemplate") or first_translation(localized),
                       locale)
    if template:
        # Some messages provide only a localization key, with no user-facing sentence.
        rendered = re.sub(r"(?:\{|%)(\w+)\}?", lambda m: values.get(m.group(1), m.group(0)), template)
        if not re.fullmatch(r"[\w.:-]+", rendered, re.ASCII):
            return rendered
    return " · ".join(v for v in values.values() if v) or ("System message" if en else "系统消息")


def _has_tag(rich, *tags):
    els = obj(obj(rich.get("elements")).get("dictionary"))
    return any(obj(el).get("tag") in tags for el in els.values())


def describe(U, msg, emojis=None, me="", force_post=False, locale=DEFAULT_LOCALE):
    """Return (view, preview) from the same content. Plain messages can use their existing text."""
    kind, data = msg.get("msg_type"), obj(msg.get("content_data"))
    en = locale_key(locale) == "en_us"
    labels = EN_LABELS if en else LABELS
    kind_label = labels.get(kind, "Feishu message" if en else "飞书消息")
    label = f"[{kind_label}]"
    sender_locked = kind == CARD and data.get("extra") == 1 and bool(me) and str(msg.get("from_id") or "") == str(me)
    tree = Tree(U, emojis=emojis, actions=data.get("actions") if kind == CARD else None,
                attachments=json_obj(data.get("jsonAttachment")), sender_cannot_click=sender_locked, self_id=str(me or ""),
                locale=locale)
    if kind == CARD:
        view, summary = describe_card(tree, data)
        first = view["title"] or words(view["nodes"]) or summary or view["subtitle"]
        return view, label + " " + preview_text(first) if first else label
    if kind in (CALENDAR, SHARED_EVENT, GENERAL_EVENT):
        view, summary = calendar(data, locale)
        return view, label + " " + summary
    if kind == SYSTEM:
        text = system_text(data, locale)
        return dict(kind="system", nodes=[node("text", tree.take(text))]), text
    if kind == STICKER:
        key = media_key(U.media.extract_resource_key(kind, data))
        return dict(kind="media", nodes=[node("image", kind_label, key=key, tone="sticker")]), label
    if kind in (IMAGE, FILE):
        key = resource_key(U.media, kind, data)
        name = content(data.get("name"), locale)
        size = data.get("size")
        mime = content(data.get("mime")) if kind == FILE else ""
        return dict(kind="media", nodes=[node("image" if kind == IMAGE else "file", name, key=key,
                                              tone=str(size) if isinstance(size, (str, int)) else "", meta=mime)]), (
            label if kind == IMAGE else (label + " " + name).strip())
    if kind == MEDIA:
        key = resource_key(U.media, kind, data)
        name = content(data.get("name"), locale)
        cover = _video_cover_key(data.get("image"))
        return dict(kind="media", nodes=[_video_node(name, key, data.get("size"), data.get("duration"),
                                                     data.get("mime"), cover, locale=locale)]), (
            (label + " " + name).strip() if name else label)
    if kind == AUDIO:
        key = resource_key(U.media, kind, data)
        recog = obj(data.get("audioRecognition"))
        transcript = "" if recog.get("isHidden") else content(recog.get("recognitionResult"), locale)
        kids = [node("note", tree.take(transcript))] if transcript else []
        return dict(kind="media", nodes=[node("audio", kind_label, kids, key=key,
                                              tone=_positive_str(data.get("size")),
                                              value=_positive_str(data.get("duration")))]), (
            (label + " " + preview_text(transcript)).strip() if transcript else label)
    if kind in (POST, TEXT):
        rich = obj(data.get("richText"))
        has_em = _has_tag(rich, tree.E.EMOTION, "EMOTION")
        has_at = kind == TEXT and _has_tag(rich, tree.E.AT, "AT")
        has_media = _has_tag(rich, tree.E.MEDIA, "MEDIA")
        if (kind == TEXT and not force_post and not (has_em or has_at or has_media)
                and not any(rich.get(k) for k in ("imageIds", "markdownIds", "mediaIds"))):
            return None, ""
        title = content(data.get("title"), locale)
        nodes = tree.rich(rich)
        plain = content(data.get("text"), locale)
        if not nodes and plain:
            nodes = [node("text", plain)]
        rendered = richtext.to_text(U.L, rich, emojis=emojis) if has_em or has_at else content(rich, locale)
        summary = title or rendered or words(nodes) or plain
        return dict(kind="post", title=title, nodes=nodes), preview_text(summary) or f"[{labels[POST]}]"
    raw = content(msg.get("content"))
    cleaned = re.sub(r",?\s*(key|imageKey|stickerId)=\S+", "", raw).strip()
    structure = re.search(r'(?:^|\s)([{\[])\s*[{"\[]', cleaned)
    if structure:
        cleaned = cleaned[:structure.start()].strip()
    view = forward_view.render(U, data, emojis=emojis, locale=locale) if kind == forward_view.MERGE_FORWARD else None
    return view, cleaned or label


def topic_root(message, mid, root, thread_type, *, topic_mode=False, position=None):
    """Return the actual topic root. Ordinary quote replies also carry rootId."""
    if thread_type == message.THREAD_ROOT_MESSAGE:
        return mid
    # Comments live outside the group's message positions, even on payloads
    # that omit the thread message type. A normal quote has a chat position.
    if topic_mode or thread_type == message.THREAD_REPLY_MESSAGE or int(position or 0) < 0:
        return root
    return ""


def is_anonymous(raw):
    """Message-level anonymous flag carried on a decoded protobuf Message dict.

    Live Feishu cmd 8/43/thread replies populate field 54 (anonymousInfo) with
    wire bytes 08011000 -> {"isAnonymous": True, "isSender": False} and no
    anonymousChatterId on normal messages (including self, bots, system, and DMs).
    Treat message-level anonymousInfo as anonymous only when anonymousChatterId is
    present and non-zero; Chatter.isAnonymous in cmd 5023/44/5031 remains
    authoritative for anonymous chatters.
    """
    info = raw.get("anonymousInfo") if isinstance(raw, dict) else None
    if not isinstance(info, dict):
        return False
    chatter = str(info.get("anonymousChatterId") or "").strip()
    return bool(chatter and chatter != "0")


def is_removed(message, raw):
    """True when Feishu marks a message recalled, removed, or no-trace removed."""
    if not isinstance(raw, dict):
        return False
    return bool(
        raw.get("status") == message.DELETED
        or raw.get("isRemoved")
        or raw.get("isNoTraceRemoved")
        or raw.get("is_removed")
        or raw.get("is_no_trace_removed")
    )


def decode(U, raw, chat=""):
    """Decode both a push and a message pulled by position into one input shape."""
    from google.protobuf.message import DecodeError

    D = U.decoders
    kind = D.enum_to_int(raw.get("type", 0))
    body = raw.get("content") or b""
    summary, data = D.decode_message_content(kind, body)
    # The published decoder omits this type and exposes only the bytes for a shared event.
    full = {GENERAL_EVENT: U.L.entities.GeneralCalendarContent, SHARED_EVENT: U.L.entities.ShareCalendarEventContent,
            forward_view.MERGE_FORWARD: U.L.entities.MergeForwardContent,
            CARD: U.L.entities.CardContent, TEXT: U.L.entities.TextContent, POST: U.L.entities.PostContent,
            FILE: U.L.entities.FileContent, MEDIA: U.L.entities.MediaContent, AUDIO: U.L.entities.AudioContent}.get(kind)
    if full is not None:
        parsed = full()
        try:
            parsed.ParseFromString(body)
            data = D.protobuf_to_dict(parsed) or data
        except DecodeError:
            log.debug("could not decode the extended fields of message %s", raw.get("id"))
    return dict(msg_id=raw.get("id"), msg_type=kind, status=raw.get("status"), chat_type=D.enum_to_int(raw.get("chatType", 0)),
                from_id=raw.get("fromId"), from_type=raw.get("fromType"), anonymous=is_anonymous(raw),
                is_removed=bool(raw.get("isRemoved")), is_no_trace_removed=bool(raw.get("isNoTraceRemoved")),
                chat_id=raw.get("chatId") or raw.get("channelId") or chat,
                root_id=raw.get("rootId"), parent_id=raw.get("parentId"), thread_id=raw.get("threadId"),
                thread_message_type=raw.get("threadMessageType"), position=raw.get("position"), cid=raw.get("cid"),
                badge_count=raw.get("badgeCount"), is_badged=raw.get("isBadged"),
                create_time=raw.get("createTime"), create_time_ms=raw.get("createTimeMs"), update_time=raw.get("updateTime"),
                content=summary, content_data=data,
                url_previews=raw.get("urlPreviewHangPointMap") or {})
