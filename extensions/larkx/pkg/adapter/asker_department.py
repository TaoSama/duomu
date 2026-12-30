"""Whether someone who asks through the other-trigger word is in a listed department.

The answer decides what they may see: it is read afresh each time, and every
doubt answers no. So this reads a profile on its own terms: the card shows what
it can and skips the rest, here anything missing or contradictory refuses.
"""
import json
import logging

import user_profile
from user_profile import dictionary, user_id

log = logging.getLogger("larkx.asker_department")

PATHS = "department_paths"


class Unconfirmed(ValueError):
    """Why someone's department can't be told. Names nobody, so it may be logged."""


def need(ok, problem):
    if not ok:
        raise Unconfirmed("profile: " + problem)


def colleague_tenant(reply, uid):
    """The tenant id of a colleague in active service."""
    chatter = dictionary(reply.get("chatter"))
    # Feishu leaves this one out of the profiles it does find.
    need(dictionary(reply.get("permission")).get("canNotFind", False) is False, "canNotFind")
    need(uid and user_id(chatter.get("id")) == uid, "id")
    need(chatter.get("type") == user_profile.CHATTER_USER, "type")
    need(chatter.get("botConfig") is None, "botConfig")
    for name, usual in (("isRegistered", True), ("isAnonymous", False), ("isFrozen", False), ("isGuest", False)):
        need(chatter.get(name) is usual, name)
    tenant = user_id(chatter.get("tenantId"))
    need(tenant, "tenantId")
    return tenant


def rows(value, what):
    """A repeated field: absent is empty, anything but objects refuses."""
    if value is None:
        return []
    need(isinstance(value, list) and all(isinstance(row, dict) and row for row in value), what)
    return value


def only(value, what):
    level = rows(value, what)
    need(len(level) == 1, "not exactly one " + what)
    return level[0]


def parsed(raw):
    try:
        return json.loads(raw)
    except (TypeError, ValueError):  # UnicodeError is a ValueError
        return None


def agreed(names):
    """The one name that all of these are."""
    need(names and all(isinstance(name, str) and name and name == names[0] for name in names), "department name")
    return names[0]


def chinese(value):
    """The Chinese form of a name just as Feishu wrote it, spaces and all.

    Feishu spells the keys in two ways. With both there, each has to be whole
    and say the same. And it has to be the name the profile card shows.
    """
    value = value if isinstance(value, dict) else {"default_val": value}

    def spelled(*keys):
        found = [value[key] for key in keys if key in value]
        return found if len(found) > 1 else [one for one in found if one]  # a single empty one is as good as none

    translations = spelled("i18n_vals", "i18nVals")
    need(all(isinstance(names, dict) for names in translations), "department name")
    translations = [[name for locale, name in names.items() if user_profile.locale_key(locale) == "zh_cn"]
                    for names in translations]
    defaults = spelled("default_val", "defaultVal")
    default = agreed(defaults) if defaults else None
    if len(translations) > 1 or any(translations):
        name = agreed([agreed(names) for names in translations])
    else:
        name = default
    need(name, "department name")
    need(user_profile.local_text(value, "zh_cn") == user_profile.text(name), "department name")
    return name


def shown_fields(profile):
    """(visible, types, values) of every field, in the profile and in its tabs."""
    for field in rows(profile.get("fields"), "fields"):
        yield (field.get("visible"), [field.get("fieldValueType")],
               [field.get(name) for name in ("jsonFieldVal", "strFieldVal", "fieldVal")])
    for tab in rows(profile.get("tabs"), "tabs"):
        content = parsed(tab.get("content"))
        need(isinstance(content, dict), "tab")
        if "single_field" in content:
            field = content["single_field"]
            need(isinstance(field, dict), "tab field")
            yield (field.get("visible"), [field.get("field_value_type"), field.get("field_type")],
                   [field.get(name) for name in ("json_field_val", "str_field_val")])


def sole_department(reply):
    """The full Chinese name of the one department a profile shows.

    Feishu gives a department as a single node named by its whole path. It
    doesn't tell which of several is the main one, so several are refused.
    """
    profile = reply.get("profile")
    need(isinstance(profile, dict), "no profile")
    found = []
    for visible, types, raws in shown_fields(profile):
        values = [parsed(raw) for raw in raws if raw]
        if user_profile.PROFILE_FIELD_DEPARTMENT not in types and not any(PATHS in dictionary(v) for v in values):
            continue
        need(visible is True, "department not shown")
        need(set(types) <= {None, user_profile.PROFILE_FIELD_DEPARTMENT}, "department type")
        need(values and all(isinstance(v, dict) and v == values[0] for v in values), "department value")
        found.append(values[0].get(PATHS))
    need(len(found) == 1, "not exactly one department field")
    path = only(found[0], "department path")
    node = only(path.get("department_nodes"), "department node")
    uid = user_id(node.get("department_id"))
    need(uid, "department id")
    others = rows(dictionary(reply.get("chatter")).get("department"), "chatter department")
    need(all(user_id(other.get("id")) == uid for other in others), "departments disagree")
    return chinese(node.get("department_name"))


def includes(adapter, chat, uid, departments):
    """Whether uid, asking in this chat, belongs to one of these departments.

    They are full names, compared letter by letter: the ids in a profile are not
    those of the company's department register.
    """
    from lark_inbox import READ_POOL, _request

    client, me = adapter.client, adapter.me
    if client is None or not me or not user_id(uid) or not isinstance(departments, list) or not departments:
        return False

    def profile(person):
        return _request(adapter, user_profile.LARK_PROFILE, user_profile.profile_request(person, False),
                        client=client, require_payload=True)

    try:
        # Feishu marks a chat with people from another organisation, both groups and direct chats.
        info = dictionary(adapter.read_chat_info(client, chat))
        if str(info.get("id") or "") != chat or info.get("isCrossTenant") is not False:
            return False
        own = READ_POOL.submit(profile, me)
        reply = profile(uid)
        if colleague_tenant(reply, uid) != colleague_tenant(own.result(), me):
            return False
        need(sole_department(reply) in departments, "department name not on the list")
        return adapter.client is client
    except Unconfirmed as e:
        log.warning("asker's department not confirmed: %s", e)
    except Exception as e:  # the type only: transport errors can carry request metadata
        log.warning("asker's department not confirmed: %s", type(e).__name__)
    return False
