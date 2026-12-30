"""Profile projection and short-lived read cache for a single Feishu sign-in."""
import base64
import contextvars
import json
import logging
import re
import threading
import time
from collections import OrderedDict
from concurrent.futures import Future, ThreadPoolExecutor, wait
from contextvars import ContextVar
from urllib.parse import parse_qs, urlsplit

import link_preview
from card_view import obj as dictionary

log = logging.getLogger("larkx.profile")

PROFILE_TTL = 60
RETRY_TTL = 5
CACHE_LIMIT = 128
MAX_LEADERS = 8
CHATTER_USER = 1
UNAVAILABLE = "飞书名片暂不可用"
USER_ID = re.compile(r"[1-9][0-9]{0,19}", re.ASCII)
LARK_PROFILE = "users.PullUserProfileV2Request"
PROFILE_GATEWAY_COMMAND = "5031"
PROFILE_WEB_VERSION = "8.11.0"
PROFILE_NEW_LAYOUT = ContextVar("profile_new_layout", default=False)
PROFILE_ENRICH_TIMEOUT = ContextVar("profile_enrich_timeout", default=None)
SIGNATURE_ENRICH_TIMEOUT = 1.8  # Hard wall-clock budget (<= 2.0s) for profile signature enrichment.
SIGNATURE_ENRICH_MISS_TTL = 30
SIGNATURE_ENRICH_MAX_URLS = 8
SIGNATURE_ICON_CACHE_TTL = 900
SIGNATURE_ICON_CACHE_LIMIT = 256
PROFILE_FIELD_TEXT = 1
PROFILE_FIELD_LINK = 2
PROFILE_FIELD_DEPARTMENT = 100
PROFILE_CTA_CHAT = 10
PROFILE_LOCALES = {"zh": "zh_cn", "en": "en_us"}
PROFILE_WORK_STATUS = {1: ("休假中", "On leave"), 2: ("会议中", "In a meeting")}
SIGNATURE_LINK = re.compile(
    r"\[([^\[\]\r\n]+)\]\((([A-Za-z][A-Za-z0-9+.-]*):(?:[^\s()]|\([^\s()]*\))*)\)")
SIGNATURE_MAILTO = re.compile(
    r"mailto:[a-z0-9_+-]+(?:\.[a-z0-9_+-]+)*@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}",
    re.IGNORECASE | re.ASCII)
SIGNATURE_BARE_URL = re.compile(
    r"(?<![\w/])(?i:https?)://[^\x00-\x20<>\"`\x7f-" + "\U0010ffff]+")
MIAOBI_HOST = "magic.solutionsuite.cn"
MIAOBI_PATH = "/r"
BASE62_ALPHABET = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
BASE62_INDEX = {ch: idx for idx, ch in enumerate(BASE62_ALPHABET)}
MAX_MIAOBI_T2_LEN = 1024
ICON_KEY_RE = re.compile(r"^[A-Za-z0-9_-]{1,128}$", re.ASCII)
CIPHER_AES_256_GCM = 1
CIPHER_AES_CTR = 2
SUPPORTED_CIPHERS = (CIPHER_AES_256_GCM, CIPHER_AES_CTR)

# Stable field keys where available, with localized names for legacy custom fields.
FIELD_NAMES = {
    "workforce type": "employee_type", "人员类型": "employee_type",
    "location": "city", "city": "city", "城市": "city", "地点": "city",
    "email": "email", "邮箱": "email",
    "direct manager": "leader", "直属上级": "leader",
    "okr": "okr", "feedback": "feedback", "随时反馈": "feedback",
    "calendar": "calendar", "日历": "calendar",
    "moments": "moments", "公司圈": "moments",
    "people profile": "people", "人事信息": "people",
}
ENTRY_ORDER = ("okr", "feedback", "calendar", "moments", "people")


class ProfileDenied(Exception):
    """An explicit gateway or profile permission refusal."""


def user_id(value):
    text = str(value or "")
    return text if USER_ID.fullmatch(text) else ""


def text(value):
    return value.strip()[:2048] if isinstance(value, str) else ""


def records(value):
    return [item for item in value if isinstance(item, dict)] if isinstance(value, list) else []


def locale_key(locale):
    return locale.lower().replace("-", "_")


def translated_text(values, locale):
    for key, value in dictionary(values).items():
        if locale_key(key) == locale and (localized := text(value)):
            return localized
    return ""


def local_text(value, locale):
    d = dictionary(value)
    mapped = d.get("i18nVals") or d.get("i18n_vals")
    return text(value) or translated_text(mapped, locale) or text(d.get("defaultVal") or d.get("default_val"))


def safe_url(value, *, allow_http=False):
    schemes = ("https", "http") if allow_http else ("https",)
    if not isinstance(value, str) or len(value) > 4096 or "\\" in value:
        return ""
    if not any(value.lower().startswith(scheme + "://") for scheme in schemes):
        return ""
    if any(char.isspace() or ord(char) < 32 or ord(char) == 127 for char in value):
        return ""
    try:
        parsed = urlsplit(value)
        if parsed.scheme in schemes and parsed.hostname and parsed.username is None and parsed.password is None:
            return value
    except ValueError:
        # A malformed, optional field should not obscure the rest of the card.
        return ""
    return ""


def field_value(field):
    for raw in (field.get("jsonFieldVal"), field.get("strFieldVal"), field.get("fieldVal")):
        if isinstance(raw, (str, bytes)) and raw:
            try:
                value = dictionary(json.loads(raw))
                if value:
                    return value
            except (ValueError, UnicodeError):
                log.debug("ignoring an unreadable profile field")
    return {}


def field_key(field, label):
    key = text(field.get("key")).casefold()
    if key in FIELD_NAMES:
        return FIELD_NAMES[key]
    # Enterprise deployments can prefix the built-in link key.
    if key.endswith("moments"):
        return "moments"
    # Custom field keys can be opaque. Match their names in either UI language.
    names = field.get("i18nNames")
    for candidate in (label, *(local_text(names, locale) for locale in PROFILE_LOCALES.values())):
        if alias := FIELD_NAMES.get(candidate.casefold()):
            return alias
    return key


def project_fields(out, fields, locale):
    links = {}
    for field in records(fields):
        label = local_text(field.get("i18nNames"), locale)
        key = field_key(field, label)
        if not field.get("visible"):
            if key in ("email", "leader"):
                out.pop(key, None)
            links.pop(key, None)
            continue
        val = field_value(field)
        kind = field.get("fieldValueType")
        name = local_text(val.get("text"), locale) if kind == PROFILE_FIELD_TEXT else local_text(val.get("title"), locale)
        target = local_text(val.get("link"), locale)
        if kind == PROFILE_FIELD_DEPARTMENT:
            paths = records(val.get("department_paths"))
            nodes = records(paths[0].get("department_nodes")) if paths else []
            department = " / ".join(filter(None, (local_text(
                node.get("department_name") or node.get("name") or node.get("i18n_name"), locale) for node in nodes)))
            if department:
                out["department"] = department
        elif key == "leader" and kind == PROFILE_FIELD_LINK and out.get("leader"):
            out["leader"]["name"] = name
        elif key in ("employee_type", "city") and kind == PROFILE_FIELD_TEXT and name:
            out[key] = name
        elif key == "email" and kind in (PROFILE_FIELD_TEXT, PROFILE_FIELD_LINK):
            email = target.removeprefix("mailto:").split("?", 1)[0] if target.startswith("mailto:") else name
            if "@" in email and not any(char.isspace() for char in email):
                out["email"] = email
        elif key in ENTRY_ORDER and kind == PROFILE_FIELD_LINK and (url := safe_url(target)):
            links[key] = {"key": key, "label": label or name or text(field.get("key")), "url": url}
    if links:
        out["links"] = [links[key] for key in ENTRY_ORDER if key in links]


def add_status(out, rows, locale, now):
    for item in records(rows):
        if dictionary(item.get("timeFormat")).get("isShowToOthers") is False:
            continue
        interval = dictionary(item.get("effectiveInterval"))
        start, end = interval.get("startTime") or 0, interval.get("endTime") or 0
        if not isinstance(start, (int, float)) or not isinstance(end, (int, float)):
            continue
        # Some fields use seconds and others milliseconds.
        start = start / 1000 if start > 100_000_000_000 else start
        end = end / 1000 if end > 100_000_000_000 else end
        if start > now:
            continue
        if (end > now or interval.get("isOpenWithoutEndTime") and not end) and (
                name := translated_text(item.get("i18nTitle"), locale) or text(item.get("title"))):
            out["status"] = name
            if end:
                out["_status_until"] = end
            return


def add_work_status(out, work, locale, now):
    state = PROFILE_WORK_STATUS.get(work.get("status"))
    if not state or out.get("status"):
        return
    description = text(work.get("description"))
    localized = state[0 if locale == PROFILE_LOCALES["zh"] else 1]
    title = description if description and description not in state else localized
    add_status(out, [{"title": title, "effectiveInterval": work}], locale, now)


def _decode_base62_utf8(raw):
    if not isinstance(raw, str) or not raw or len(raw) > MAX_MIAOBI_T2_LEN:
        return None
    n = 0
    for ch in raw:
        digit = BASE62_INDEX.get(ch)
        if digit is None:
            return None
        n = n * 62 + digit
    if n == 0:
        return None
    try:
        decoded = n.to_bytes((n.bit_length() + 7) // 8, "big").decode("utf-8")
    except (UnicodeDecodeError, OverflowError):
        return None
    if any((ord(c) < 32 and c not in ("\t", "\n", "\r")) or ord(c) == 127 for c in decoded):
        return None
    cleaned = decoded.strip()[:2048]
    return cleaned or None


def _trim_bare_url(label):
    while label and (
        label[-1] in ".,;:!?'"
        or (label.endswith(")") and label.count(")") > label.count("("))
        or (label.endswith("]") and label.count("]") > label.count("["))
    ):
        label = label[:-1]
    return label


def _parse_miaobi_url(raw_url):
    try:
        parsed = urlsplit(raw_url)
    except ValueError:
        return None
    if parsed.scheme.lower() not in ("http", "https"):
        return None
    if (parsed.hostname or "").lower() != MIAOBI_HOST or parsed.path != MIAOBI_PATH:
        return None
    query = parse_qs(parsed.query, keep_blank_values=True)
    raw_k = (query.get("k") or [""])[0].strip()
    icon_key = raw_k if ICON_KEY_RE.fullmatch(raw_k) else ""
    raw_t2 = (query.get("t2") or [""])[0].strip()
    raw_t = (query.get("t") or [""])[0].strip()
    raw_u = (query.get("u") or [""])[0].strip()

    title = ""
    if raw_t2:
        decoded = _decode_base62_utf8(raw_t2)
        if decoded is None:
            return None
        title = decoded
    elif raw_t:
        if any((ord(c) < 32 and c not in ("\t", "\n", "\r")) or ord(c) == 127 for c in raw_t):
            return None
        title = raw_t[:2048]

    if not title and not icon_key:
        return None
    target = safe_url(raw_u, allow_http=True) if raw_u else ""
    part = {"text": title, "_miaobi_url": raw_url}
    if target:
        part["url"] = target
    if icon_key:
        part["_icon_key"] = icon_key
    return part


def _expand_plain_signature(chunk, *, include_docs=False):
    parts = []
    end = 0
    for match in SIGNATURE_BARE_URL.finditer(chunk):
        label = _trim_bare_url(match.group(0))
        item = _parse_miaobi_url(label)
        if item is None and include_docs:
            base = link_preview.classify_url(label)
            target = safe_url(label, allow_http=True) if base and base["family"] == "doc" and base["supports_doc_api"] else ""
            if target:
                item = {"text": label, "url": target, "_doc_url": label}
        if item is None:
            continue
        if match.start() > end:
            parts.append({"text": chunk[end:match.start()]})
        parts.append(item)
        end = match.start() + len(label)
        if end < len(chunk) and chunk[end] == "\u200b":
            end += 1
    if not parts:
        return None
    if end < len(chunk):
        parts.append({"text": chunk[end:]})
    return parts


def _append_signature_part(parts, item):
    if set(item) == {"text"} and not item["text"]:
        return
    parts.append(item)


def _finalize_signature_parts(out, raw_signature, parts):
    cleaned = []
    structured = False
    for item in parts:
        doc_url = item.get("_doc_url")
        miaobi_url = item.get("_miaobi_url")
        entry = {"text": item.get("text", "")}
        for field in ("url", "icon", "icon_cipher"):
            if item.get(field):
                entry[field] = item[field]
        if miaobi_url and not entry["text"] and not entry.get("icon"):
            structured = True
            continue
        if doc_url and entry["text"] == doc_url and not entry.get("icon"):
            # Unresolved cloud doc link keeps original text; only keep as structured if other parts need it.
            _append_signature_part(cleaned, entry)
            continue
        if len(entry) > 1 or miaobi_url or doc_url or item.get("_markdown"):
            structured = True
        _append_signature_part(cleaned, entry)
    if structured and cleaned:
        out["signature_parts"] = cleaned
        out["signature"] = "".join(part["text"] for part in cleaned)
    else:
        out["signature"] = raw_signature


def add_signature(out, raw, *, include_docs=False):
    signature = text(raw)
    if not signature:
        return
    # Feishu returns a string. Keep plain text intact, preserve explicit Markdown
    # links, decode Miaobi signature links locally, and collect Feishu cloud docs
    # for optional bounded title enrichment.
    parts = []
    end = 0
    has_structured = False

    def add_plain(segment):
        nonlocal has_structured
        if not segment:
            return
        expanded = _expand_plain_signature(segment, include_docs=include_docs)
        if expanded is None:
            _append_signature_part(parts, {"text": segment})
        else:
            has_structured = True
            for piece in expanded:
                _append_signature_part(parts, piece)

    for match in SIGNATURE_LINK.finditer(signature):
        label, raw_url, scheme = match.groups()
        scheme = scheme.lower()
        target = ""
        if scheme in ("http", "https"):
            target = safe_url(raw_url, allow_http=True)
        elif scheme == "mailto" and SIGNATURE_MAILTO.fullmatch(raw_url):
            target = raw_url
        if not target and scheme in ("http", "https", "mailto"):
            continue
        add_plain(signature[end:match.start()])
        part = {"text": label, "_markdown": True}
        if target:
            part["url"] = target
        _append_signature_part(parts, part)
        has_structured = True
        end = match.end()

    if end < len(signature):
        add_plain(signature[end:])

    if not has_structured:
        out["signature"] = signature
        return
    if include_docs:
        out["_signature_raw"] = signature
        out["_signature_parts"] = parts
        return
    _finalize_signature_parts(out, signature, parts)


def _prefix_emoji(emoji, label):
    if not emoji:
        return label
    if not label:
        return emoji
    return label if label.startswith(emoji) else f"{emoji} {label}"


def _b64(value):
    if isinstance(value, bytes) and value:
        return base64.b64encode(value).decode("ascii")
    if isinstance(value, str) and value:
        return value
    return ""


def _extract_image_set_v2(image_set, region_name):
    from lark_conversations import FEISHU_CUSTOM_EMOJI

    img = dictionary(image_set)
    key = text(img.get("imageKey"))
    if not key or not ICON_KEY_RE.fullmatch(key) or region_name != "feishu":
        return None
    url = FEISHU_CUSTOM_EMOJI % key
    crypto = dictionary(img.get("crypto"))
    ctype = crypto.get("type")
    if ctype in SUPPORTED_CIPHERS:
        cipher = dictionary(crypto.get("cipher"))
        secret = _b64(cipher.get("secret"))
        nonce = _b64(cipher.get("nonce"))
        if secret and nonce:
            payload = {"type": int(ctype), "secret": secret, "nonce": nonce}
            if aad := _b64(cipher.get("additionalData")):
                payload["aad"] = aad
            return {"icon": url, "icon_cipher": payload}
        return None
    if not crypto and not key.startswith("img_v3_"):
        return {"icon": url}
    return None


def _extract_preview_icon(preview_result, preview_entity, region_name):
    res = dictionary(preview_result)
    ent = dictionary(preview_entity)
    v2 = dictionary(res.get("previewEntityV2"))
    v2_icon = dictionary(v2.get("icon"))
    header_icon = dictionary(dictionary(ent.get("unifiedHeader")).get("icon"))

    if fav := safe_url(header_icon.get("faviconUrl")):
        return {"icon": fav}

    for candidate in (
        v2_icon.get("imageSetV2"),
        header_icon.get("imageSetV2"),
        *dictionary(ent.get("i18nIcons")).values(),
    ):
        if resolved := _extract_image_set_v2(candidate, region_name):
            return resolved

    for ud in (v2_icon.get("udIcon"), header_icon.get("udIcon"), ent.get("udIcon")):
        emoji = link_preview.decode_emoji_key(dictionary(ud).get("unicode") or "")
        if emoji:
            return {"icon_emoji": emoji}
    return {}


def add_actions(out, ctas):
    for item in records(ctas):
        if item.get("enable") and item.get("ctaType") == PROFILE_CTA_CHAT:
            if target := safe_url(item.get("link")):
                out["open_url"] = target
            return


def project_profile(reply, uid, locale, picture_url, now, *, include_docs=False):
    locale = locale_key(locale)
    profile = dictionary(reply.get("profile"))
    info = dictionary(profile.get("userInfo"))
    chatter = dictionary(reply.get("chatter"))
    if dictionary(reply.get("permission")).get("canNotFind") or (
            chatter.get("id") and user_id(chatter["id"]) != uid or chatter.get("isAnonymous") or
            chatter.get("type") not in (None, 1)):
        raise ProfileDenied(UNAVAILABLE)
    if not profile and not chatter:
        raise ValueError(UNAVAILABLE)
    out = {
        "name": local_text(chatter.get("displayName"), locale) or text(chatter.get("name")),
        "avatar": safe_url(picture_url(dictionary(chatter.get("avatar")))) or safe_url(chatter.get("avatarUrl")),
        "cover": safe_url(dictionary(info.get("topImage")).get("url")),
        "email": text(chatter.get("enterpriseEmail") or chatter.get("email")),
    }
    if info.get("showDescription"):
        add_signature(out, translated_text(chatter.get("i18nDescriptions"), locale) or chatter.get("description"),
                      include_docs=include_docs)
    if leader := user_id(info.get("leaderId")):
        out["leader"] = {"id": leader}
    medal = records(dictionary(info.get("medalList")).get("medalMeta"))
    if medal:
        out["medal"] = local_text(medal[0].get("i18nName"), locale)
    elif (badge := dictionary(chatter.get("avatarMedal"))).get("showSwitch"):
        out["medal"] = local_text(badge.get("i18nName"), locale)
    add_status(out, chatter.get("customStatuses") or [], locale, now)
    add_work_status(out, dictionary(chatter.get("workStatus")), locale, now)
    fields = list(_tab_fields(profile.get("tabs"))) + records(profile.get("fields"))
    project_fields(out, fields, locale)
    add_actions(out, profile.get("ctas"))
    return {key: value for key, value in out.items() if value}


def _tab_fields(tabs):
    for tab in records(tabs):
        try:
            field = dictionary(json.loads(tab.get("content") or "")).get("single_field")
        except (TypeError, ValueError):
            log.debug("ignoring an unreadable profile tab")
            continue
        if isinstance(field, dict):
            yield {
                "key": field.get("key"),
                "i18nNames": field.get("i18n_names"),
                "visible": field.get("visible", True),
                "fieldValueType": field.get("field_value_type") or field.get("field_type"),
                "strFieldVal": field.get("str_field_val") or field.get("json_field_val"),
            }


def chatter_profile_eligible(person, *, is_bot=False):
    """Whether a chatter record returned by Feishu may open a person profile card.

    PullChatChattersByIDsResponse (cmd 5023) may omit Chatter.type or send 0 (UNKNOWN_CHATTER)
    for normal users on live Feishu, so absent/0/empty types are treated as unknown and allowed
    when a chatter record is present and not anonymous or a bot.
    """
    if is_bot or not isinstance(person, dict) or not person:
        return False
    if person.get("isAnonymous") or person.get("botConfig"):
        return False
    kind = person.get("type")
    return kind in (None, "", 0, CHATTER_USER)


def is_profile_sender(names, M, sender, from_type, *, recalled=False, anonymous=False):
    if not sender or recalled or anonymous or from_type not in (None, "", 0, M.USER):
        return False
    profile_flag = names.peek("profile_sender:" + sender)
    if profile_flag is not None:
        return profile_flag is True
    sender_kind = names.peek("sender_type:" + sender)
    if sender_kind is not None and sender_kind != CHATTER_USER:
        return False
    return from_type == M.USER or sender_kind == CHATTER_USER


def profile_request(uid, new_layout):
    return {
        "scene": "BY_USER_ID", "userId": uid, "isSupportOnewayRelation": True,
        "useNewLayout": new_layout, "needAudit": True,
    }


class ProfileCards:
    """Share concurrent reads by user and locale within a single sign-in."""

    def __init__(self, fetch, *, clock=time.monotonic, wall_clock=time.time):
        self.fetch = fetch
        self.clock = clock
        self.wall_clock = wall_clock
        self.lock = threading.Lock()
        self.cached = OrderedDict()
        self.pending = {}

    def get(self, uid, locale):
        key = (uid, locale)
        with self.lock:
            hit = self.cached.get(key)
            if hit and hit[0] > self.clock():
                self.cached.move_to_end(key)
                result = hit[1]
                if not result:
                    raise ValueError(UNAVAILABLE)
                return result
            pending = self.pending.get(key)
            first = pending is None
            if first:
                self.pending[key] = pending = Future()
        if first:
            try:
                self._load(key, pending)
            except Exception as exc:
                pending.set_exception(exc)
            finally:
                with self.lock:
                    del self.pending[key]
        result = pending.result()
        if not result:
            raise ValueError(UNAVAILABLE)
        return result

    def _load(self, key, pending):
        try:
            result = dict(self.fetch(*key))
        except Exception as exc:
            # Transport errors can carry request metadata. Record the exception type only.
            log.debug("profile read failed: %s", type(exc).__name__)
            result = {}
        ttl = RETRY_TTL if result.pop("_legacy_layout", False) or not result else PROFILE_TTL
        if deadline := result.pop("_status_until", None):
            ttl = min(ttl, max(0, deadline - self.wall_clock()))
        with self.lock:
            self.cached[key] = (self.clock() + ttl, result)
            self.cached.move_to_end(key)
            while len(self.cached) > CACHE_LIMIT:
                self.cached.popitem(last=False)
        pending.set_result(result)


def _account_scope(client):
    auth = getattr(client, "auth", None)
    uid = str(getattr(auth, "user_id", "") or "")
    region = str(getattr(getattr(auth, "region", None), "name", "") or "")
    return (id(client), uid, region)


def _has_doc_title(entry):
    return isinstance(entry, dict) and bool(text(entry.get("title")))


def _has_icon_data(entry):
    return isinstance(entry, dict) and bool(entry.get("icon") or entry.get("icon_emoji"))


def _put_weak(cache, key, value, *, ttl=None, keep_if=None):
    if hasattr(cache, "put_if_absent"):
        cache.put_if_absent(key, value, ttl=ttl, keep_if=keep_if)
        return
    existing = cache.get(key)
    if existing is None or (keep_if is not None and not keep_if(existing)):
        cache.put(key, value, ttl=ttl)


class _EnrichGate:
    """Atomic timeout/session write guard for one signature enrichment pass."""

    def __init__(self, check_active):
        self._lock = threading.Lock()
        self._cancelled = False
        self._check_active = check_active

    def cancel(self):
        with self._lock:
            self._cancelled = True

    def is_cancelled(self):
        with self._lock:
            return self._cancelled

    def run_write(self, fn):
        with self._lock:
            if self._cancelled or not self._check_active():
                return False
            fn()
            return True


class ProfileAction:
    def __init__(self, inbox):
        self.inbox = inbox
        self.adapter = inbox.adapter
        self.client = self.adapter.client
        self._scope = _account_scope(self.client)
        self.profiles = ProfileCards(self.fetch)
        self._doc_cache = link_preview.LinkCache()
        self._icon_cache = link_preview.LinkCache(ttl=SIGNATURE_ICON_CACHE_TTL, limit=SIGNATURE_ICON_CACHE_LIMIT)

    def _session_active(self, client, scope=None, *, previews=None):
        expected = self._scope if scope is None else scope
        active = (
            client is not None
            and client is self.client
            and getattr(self.adapter, "client", None) is client
            and _account_scope(client) == expected
            and (previews is None or (
                getattr(self.adapter, "_link_previews", None) is previews
                and getattr(previews, "client", None) is client
            ))
        )
        if not active:
            self._doc_cache.clear()
            self._icon_cache.clear()
        return active

    def _session(self):
        from lark_inbox import require_client

        client = require_client(self.adapter)
        if not self._session_active(client):
            raise ValueError(UNAVAILABLE)
        return client

    def fetch(self, uid, locale):
        try:
            return self._fetch_layout(uid, locale, new_layout=True)
        except (ValueError, OSError) as exc:
            log.debug("new profile layout unavailable: %s", type(exc).__name__)
            return {**self._fetch_layout(uid, locale, new_layout=False), "_legacy_layout": True}

    def _fetch_layout(self, uid, locale, *, new_layout):
        from lark_conversations import picture_url
        from lark_inbox import _request

        client = self._session()
        token = PROFILE_NEW_LAYOUT.set(new_layout)
        try:
            reply = _request(self.adapter, LARK_PROFILE, profile_request(uid, new_layout),
                             client=client, require_payload=True)
        finally:
            PROFILE_NEW_LAYOUT.reset(token)
        if not self._session_active(client):
            raise ValueError(UNAVAILABLE)
        out = project_profile(reply, uid, locale, picture_url, time.time(), include_docs=True)
        self._enrich_signature(out, client, locale)
        if not self._session_active(client):
            raise ValueError(UNAVAILABLE)
        return out

    def _doc_preview_cache(self, client, scope):
        previews = getattr(self.adapter, "_link_previews", None)
        cache = getattr(previews, "cache", None)
        if (previews is not None and cache is not None
                and self._session_active(client, scope, previews=previews)):
            return cache, previews, None
        return self._doc_cache, None, scope

    @staticmethod
    def _doc_cache_key(prefix, url, preview_locale):
        ck = link_preview._cache_key(url, preview_locale)
        return (prefix, ck) if prefix is not None else ck

    def _lookup_doc_metas(self, client, scope, urls, preview_locale, doc_cache, previews, key_prefix, deadline, gate):
        if gate.is_cancelled() or not self._session_active(client, scope, previews=previews):
            return
        remaining = max(0.05, deadline - time.monotonic())
        token = PROFILE_ENRICH_TIMEOUT.set(remaining)
        try:
            resp = client.api("docs.PullDocByURLsRequest", {"urls": urls}) or {}
        except Exception as exc:
            log.debug("profile doc lookup failed: %s", type(exc).__name__)
            for u in urls:
                ck = self._doc_cache_key(key_prefix, u, preview_locale)
                if not gate.run_write(lambda ck=ck: _put_weak(
                        doc_cache, ck, {}, ttl=SIGNATURE_ENRICH_MISS_TTL, keep_if=_has_doc_title)):
                    return
            return
        finally:
            PROFILE_ENRICH_TIMEOUT.reset(token)
        if gate.is_cancelled() or not self._session_active(client, scope, previews=previews):
            return
        resolved = set()
        for u, doc_obj in dictionary(resp.get("docs")).items():
            base = link_preview.classify_url(u)
            if base and isinstance(doc_obj, dict):
                info = link_preview._parse_doc_entry(doc_obj, base)
                ck = self._doc_cache_key(key_prefix, u, preview_locale)
                if _has_doc_title(info):
                    ok = gate.run_write(lambda ck=ck, info=info: doc_cache.put(ck, info))
                else:
                    ok = gate.run_write(lambda ck=ck, info=info: _put_weak(doc_cache, ck, info, keep_if=_has_doc_title))
                if not ok:
                    return
                resolved.add(ck)
        for u in list(resp.get("noPermUrls") or []) + list(resp.get("noPermUrlsV2") or []):
            base = link_preview.classify_url(u)
            ck = self._doc_cache_key(key_prefix, u, preview_locale)
            if base and ck not in resolved:
                if not gate.run_write(lambda ck=ck, base=base: _put_weak(
                        doc_cache, ck, dict(base, no_perm=True), keep_if=_has_doc_title)):
                    return
                resolved.add(ck)
        for u in list(resp.get("deletedUrlsV2") or []):
            base = link_preview.classify_url(u)
            ck = self._doc_cache_key(key_prefix, u, preview_locale)
            if base and ck not in resolved:
                if not gate.run_write(lambda ck=ck, base=base: _put_weak(
                        doc_cache, ck, dict(base, deleted=True), keep_if=_has_doc_title)):
                    return
                resolved.add(ck)
        for u in urls:
            ck = self._doc_cache_key(key_prefix, u, preview_locale)
            if ck not in resolved:
                if not gate.run_write(lambda ck=ck: _put_weak(
                        doc_cache, ck, {}, ttl=SIGNATURE_ENRICH_MISS_TTL, keep_if=_has_doc_title)):
                    return

    def _lookup_miaobi_icons(self, client, scope, key_urls, preview_locale, region_name, deadline, gate):
        if gate.is_cancelled() or not self._session_active(client, scope):
            return
        urls = list(dict.fromkeys(u for _, u in key_urls))
        remaining = max(0.05, deadline - time.monotonic())
        token = PROFILE_ENRICH_TIMEOUT.set(remaining)
        try:
            resp = client.api("url_preview.GetTempPreviewByBatchRequest", {
                "appId": 1, "urls": urls, "locale": preview_locale,
            }) or {}
        except Exception as exc:
            log.debug("profile icon lookup failed: %s", type(exc).__name__)
            resp = {}
        finally:
            PROFILE_ENRICH_TIMEOUT.reset(token)
        if gate.is_cancelled() or not self._session_active(client, scope):
            return
        results = dictionary(resp.get("previewResultMap"))
        entities = dictionary(resp.get("previewEntityMap"))
        for icon_key, u in key_urls:
            ck = (scope, icon_key, preview_locale)
            resolved = _extract_preview_icon(results.get(u), entities.get(u), region_name)
            if resolved:
                ok = gate.run_write(lambda ck=ck, resolved=resolved: self._icon_cache.put(ck, resolved))
            else:
                ok = gate.run_write(lambda ck=ck: _put_weak(
                    self._icon_cache, ck, {}, ttl=SIGNATURE_ENRICH_MISS_TTL, keep_if=_has_icon_data))
            if not ok:
                return

    def _enrich_signature(self, out, client, locale):
        from lark_conversations import FEISHU_CUSTOM_EMOJI

        parts = out.pop("_signature_parts", None)
        raw_signature = out.pop("_signature_raw", "")
        if not parts:
            return
        scope = self._scope
        if not self._session_active(client, scope):
            raise ValueError(UNAVAILABLE)
        preview_locale = "en_US" if locale_key(locale) == "en_us" else "zh_CN"
        region_name = getattr(getattr(getattr(client, "auth", None), "region", None), "name", "")
        doc_cache, previews, doc_key_prefix = self._doc_preview_cache(client, scope)

        doc_urls = list(dict.fromkeys(p["_doc_url"] for p in parts if p.get("_doc_url")))[:SIGNATURE_ENRICH_MAX_URLS]
        missing_docs = [
            u for u in doc_urls
            if doc_cache.get(self._doc_cache_key(doc_key_prefix, u, preview_locale)) is None
        ]

        by_key = {}
        for p in parts:
            k, u = p.get("_icon_key"), p.get("_miaobi_url")
            if k and u:
                by_key.setdefault(k, u)
                if len(by_key) >= SIGNATURE_ENRICH_MAX_URLS:
                    break
        missing_icons = [(k, u) for k, u in by_key.items() if self._icon_cache.get((scope, k, preview_locale)) is None]

        api = getattr(client, "api", None)
        if callable(api) and (missing_docs or missing_icons):
            budget = max(0.0, float(SIGNATURE_ENRICH_TIMEOUT))
            deadline = time.monotonic() + budget
            gate = _EnrichGate(lambda: self._session_active(client, scope, previews=previews))
            tasks = []
            if missing_docs:
                tasks.append((
                    self._lookup_doc_metas,
                    (client, scope, missing_docs, preview_locale, doc_cache, previews, doc_key_prefix, deadline, gate),
                ))
            if missing_icons:
                tasks.append((
                    self._lookup_miaobi_icons,
                    (client, scope, missing_icons, preview_locale, region_name, deadline, gate),
                ))
            pool = ThreadPoolExecutor(max_workers=len(tasks))
            try:
                futures = [pool.submit(contextvars.copy_context().run, fn, *args) for fn, args in tasks]
                _, not_done = wait(futures, timeout=max(0.0, deadline - time.monotonic()))
                gate.cancel()
                for fut in not_done:
                    fut.cancel()
            finally:
                gate.cancel()
                pool.shutdown(wait=False, cancel_futures=True)

        if not self._session_active(client, scope, previews=previews):
            raise ValueError(UNAVAILABLE)

        for p in parts:
            if doc_url := p.get("_doc_url"):
                info = doc_cache.get(self._doc_cache_key(doc_key_prefix, doc_url, preview_locale)) or {}
                if title := text(info.get("title")):
                    p["text"] = _prefix_emoji(info.get("icon_emoji") or "", title)
            elif icon_key := p.get("_icon_key"):
                icon_info = self._icon_cache.get((scope, icon_key, preview_locale)) or {}
                if icon_info.get("icon"):
                    p["icon"] = icon_info["icon"]
                    if icon_info.get("icon_cipher"):
                        p["icon_cipher"] = icon_info["icon_cipher"]
                elif icon_info.get("icon_emoji"):
                    p["text"] = _prefix_emoji(icon_info["icon_emoji"], p.get("text", ""))
                elif region_name == "feishu" and icon_key.startswith("v3_"):
                    p["icon"] = FEISHU_CUSTOM_EMOJI % icon_key

        _finalize_signature_parts(out, raw_signature, parts)

    def read(self, chat, mid, leaders, lang=""):
        import message_view
        from lark_conversations import CHATTER_USER
        from lark_inbox import _request, pull_message

        adapter = self.adapter
        client = self._session()
        if not isinstance(lang, str) or (lang and lang not in PROFILE_LOCALES):
            raise ValueError(UNAVAILABLE)
        locale = PROFILE_LOCALES[lang] if lang else locale_key(client.auth.region.locale)
        if not user_id(chat) or not isinstance(leaders, list) or len(leaders) > MAX_LEADERS or any(
                not isinstance(uid, str) or not user_id(uid) for uid in leaders):
            raise ValueError(UNAVAILABLE)
        if mid:
            raw = pull_message(adapter, client, chat, mid)
            M = adapter.U.L.entities.Message
            if (raw.get("status") == M.DELETED or raw.get("isRemoved")
                    or raw.get("type") in (None, M.SYSTEM) or message_view.is_anonymous(raw)):
                log.warning("profile read rejected: message_ineligible")
                raise ValueError(UNAVAILABLE)
            uid = user_id(raw.get("fromId"))
            from_type = raw.get("fromType")
            if not uid or from_type not in (None, "", 0, M.USER):
                log.warning("profile read rejected: from_type")
                raise ValueError(UNAVAILABLE)
            if from_type != M.USER:
                people = _request(adapter, "chats.PullChatChattersByIDsRequest", {
                    "chatId": chat, "chatterIds": [int(uid)], "needChatters": True,
                }, client=client)
                chatters = {str(k): v for k, v in dictionary(people.get("chatters")).items()}
                bot_info = {str(k): v for k, v in dictionary(people.get("botInfo")).items()}
                person = dictionary(chatters.get(uid))
                if not chatter_profile_eligible(person, is_bot=uid in bot_info):
                    log.warning("profile read rejected: chatter_ineligible")
                    raise ValueError(UNAVAILABLE)
        else:
            people = _request(adapter, "chats.PullChatChattersRequest", {
                "chatId": chat, "needChatters": True, "limit": 10,
            }, client=client)
            chatters = dictionary(people.get("chatters"))
            me = str(client.auth.user_id)
            others = [(uid, dictionary(person)) for uid, person in chatters.items() if uid != me]
            if me not in chatters or len(others) != 1:
                log.warning("profile read rejected: dm_roster")
                raise ValueError(UNAVAILABLE)
            target, person = others[0]
            uid = user_id(target)
            if not uid or person.get("type") != CHATTER_USER or person.get("isAnonymous"):
                log.warning("profile read rejected: dm_chatter")
                raise ValueError(UNAVAILABLE)

        seen = {uid}
        profile = self.profiles.get(uid, locale)
        for leader in leaders:
            if leader in seen or leader != (profile.get("leader") or {}).get("id"):
                raise ValueError(UNAVAILABLE)
            seen.add(leader)
            uid, profile = leader, self.profiles.get(leader, locale)
        result = dict(profile)
        if (result.get("leader") or {}).get("id") in seen or len(leaders) >= MAX_LEADERS:
            result.pop("leader", None)
        if mid or leaders:
            try:
                chats = _request(adapter, "chats.CheckP2PChatsExistByUserRequest", {
                    "chatterIds": [uid],
                }, client=client)
                if dm := user_id((chats.get("chatterChatMap") or {}).get(uid)):
                    result["dm_id"] = dm
            except Exception as exc:
                log.debug("profile chat lookup failed: %s", type(exc).__name__)
        if adapter.client is not client or adapter.native_inbox is not self.inbox:
            raise ValueError(UNAVAILABLE)
        return {"profile": result}
