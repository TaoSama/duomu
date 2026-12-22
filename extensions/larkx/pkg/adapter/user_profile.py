"""Profile projection and short-lived read cache for a single Feishu sign-in."""
import json
import logging
import re
import threading
import time
from collections import OrderedDict
from concurrent.futures import Future
from contextvars import ContextVar
from urllib.parse import urlsplit

log = logging.getLogger("larkx.profile")

PROFILE_TTL = 60
RETRY_TTL = 5
CACHE_LIMIT = 128
MAX_LEADERS = 8
UNAVAILABLE = "飞书名片暂不可用"
USER_ID = re.compile(r"[1-9][0-9]{0,19}", re.ASCII)
LARK_PROFILE = "users.PullUserProfileV2Request"
PROFILE_GATEWAY_COMMAND = "5031"
PROFILE_WEB_VERSION = "8.11.0"
PROFILE_NEW_LAYOUT = ContextVar("profile_new_layout", default=False)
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


def dictionary(value):
    return value if isinstance(value, dict) else {}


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


def all_local_texts(value):
    seen = []
    if direct := text(value):
        seen.append(direct)
    d = dictionary(value)
    for key in ("defaultVal", "default_val"):
        if item := text(d.get(key)):
            if item not in seen:
                seen.append(item)
    for mapped in (d.get("i18nVals"), d.get("i18n_vals")):
        for raw in dictionary(mapped).values():
            if item := text(raw):
                if item not in seen:
                    seen.append(item)
    return seen


def extract_department_info(val):
    paths = records(val.get("department_paths") or val.get("departmentPaths"))
    ids, names = [], []
    for path in paths:
        nodes = records(path.get("department_nodes") or path.get("departmentNodes"))
        for node in nodes:
            for key in ("department_id", "departmentId", "open_department_id", "openDepartmentId", "id", "encrypted_id"):
                raw = node.get(key)
                if raw is None or isinstance(raw, bool):
                    continue
                item = text(str(raw))
                if item and item != "0" and item not in ids:
                    ids.append(item)
            for key in ("department_name", "departmentName", "name", "i18n_name", "i18nName"):
                for item in all_local_texts(node.get(key)):
                    if item not in names:
                        names.append(item)
    return ids, names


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
            paths = records(val.get("department_paths") or val.get("departmentPaths"))
            nodes = records(paths[0].get("department_nodes") or paths[0].get("departmentNodes")) if paths else []
            department = " / ".join(filter(None, (local_text(
                node.get("department_name") or node.get("departmentName") or node.get("name") or node.get("i18n_name") or node.get("i18nName"),
                locale) for node in nodes)))
            if department:
                out["department"] = department
            dept_ids, dept_names = extract_department_info(val)
            if dept_ids:
                out["_department_ids"] = dept_ids
            if dept_names:
                out["_department_names"] = dept_names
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


def add_signature(out, raw):
    signature = text(raw)
    if not signature:
        return
    # Feishu returns a string. Keep plain text intact, and preserve labels when
    # the author writes an explicit Markdown link.
    parts = []
    end = 0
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
        if match.start() > end:
            parts.append({"text": signature[end:match.start()]})
        part = {"text": label}
        if target:
            part["url"] = target
        parts.append(part)
        end = match.end()
    if parts:
        if end < len(signature):
            parts.append({"text": signature[end:]})
        out["signature_parts"] = parts
        signature = "".join(part["text"] for part in parts)
    out["signature"] = signature


def add_actions(out, ctas):
    for item in records(ctas):
        if item.get("enable") and item.get("ctaType") == PROFILE_CTA_CHAT:
            if target := safe_url(item.get("link")):
                out["open_url"] = target
            return


def project_profile(reply, uid, locale, picture_url, now):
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
        add_signature(out, translated_text(chatter.get("i18nDescriptions"), locale) or chatter.get("description"))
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


class ProfileAction:
    def __init__(self, inbox):
        self.inbox = inbox
        self.adapter = inbox.adapter
        self.client = self.adapter.client
        self.profiles = ProfileCards(self.fetch)

    def _session(self):
        from lark_inbox import require_client

        client = require_client(self.adapter)
        if client is not self.client:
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
        return project_profile(reply, uid, locale, picture_url, time.time())

    def read(self, chat, mid, leaders, lang=""):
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
            if raw.get("status") == M.DELETED or raw.get("type") in (None, M.SYSTEM):
                raise ValueError(UNAVAILABLE)
            uid = user_id(raw.get("fromId"))
            if not uid or raw.get("fromType") == M.BOT:
                raise ValueError(UNAVAILABLE)
            if raw.get("fromType") != M.USER:
                people = _request(adapter, "chats.PullChatChattersByIDsRequest", {
                    "chatId": chat, "chatterIds": [int(uid)], "needChatters": True,
                }, client=client)
                person = dictionary(dictionary(people.get("chatters")).get(uid))
                if person.get("type") != CHATTER_USER or person.get("isAnonymous"):
                    raise ValueError(UNAVAILABLE)
        else:
            people = _request(adapter, "chats.PullChatChattersRequest", {
                "chatId": chat, "needChatters": True, "limit": 10,
            }, client=client)
            chatters = dictionary(people.get("chatters"))
            me = str(client.auth.user_id)
            others = [(uid, dictionary(person)) for uid, person in chatters.items() if uid != me]
            if me not in chatters or len(others) != 1:
                raise ValueError(UNAVAILABLE)
            target, person = others[0]
            uid = user_id(target)
            if not uid or person.get("type") != CHATTER_USER or person.get("isAnonymous"):
                raise ValueError(UNAVAILABLE)

        seen = {uid}
        profile = self.profiles.get(uid, locale)
        for leader in leaders:
            if leader in seen or leader != (profile.get("leader") or {}).get("id"):
                raise ValueError(UNAVAILABLE)
            seen.add(leader)
            uid, profile = leader, self.profiles.get(leader, locale)
        result = {key: value for key, value in profile.items() if not key.startswith("_")}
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

    def read_departments(self, uid):
        adapter = self.adapter
        client = self._session()
        target = user_id(uid)
        if not target:
            raise ValueError(UNAVAILABLE)
        locale = locale_key(client.auth.region.locale)
        # Always fetch live directory membership (bypassing the 60s UI card
        # cache) and stamp the observation time so Hub enforces a single 10m TTL.
        profile = self.fetch(target, locale)
        observed_at = int(time.time())
        if adapter.client is not client or adapter.native_inbox is not self.inbox:
            raise ValueError(UNAVAILABLE)
        return {"departments": {
            "user_id": target,
            "department_ids": list(profile.get("_department_ids") or ()),
            "department_names": list(profile.get("_department_names") or ()),
            "observed_at": observed_at,
        }}
