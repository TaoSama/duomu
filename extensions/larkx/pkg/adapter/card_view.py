"""Normalize card DSL and the packed element tree delivered to Feishu web clients."""
import json
import logging
import re
from itertools import groupby
from urllib.parse import urlparse

log = logging.getLogger("larkx")
TEXT_MOST = 12000
MEDIA_KEY = re.compile(r"[A-Za-z0-9_-]{1,256}")
VIEW_NODES = 320
VIEW_DEPTH = 16
DEFAULT_LOCALE = "zh_CN"
LOCALE = re.compile(r"(?:[a-z]{2}|fil)(?:_[a-z]{4})?_[a-z]{2}")


def obj(value):
    return value if isinstance(value, dict) else {}


def seq(value):
    return value if isinstance(value, list) else []


def locale_key(locale):
    key = locale.strip().lower().replace("-", "_") if isinstance(locale, str) else ""
    return {"zh": "zh_cn", "en": "en_us"}.get(key, key)


def localized_value(values, locale):
    wanted = locale_key(locale)
    return next((v for k, v in obj(values).items() if locale_key(k) == wanted and v is not None), None)


def first_translation(values):
    return next((v for k, v in obj(values).items() if v and LOCALE.fullmatch(locale_key(k))), None)


def content(value, locale=DEFAULT_LOCALE, *, strip=True):
    for _ in range(6):
        if isinstance(value, str):
            return (value.strip() if strip else value)[:TEXT_MOST]
        data = obj(value)
        localized = data.get("i18n_content") or data.get("i18nContent")
        value = (localized_value(localized, locale) or localized_value(data, locale) or data.get("content")
                 or data.get("innerText") or data.get("inner_text") or data.get("text")
                 or first_translation(localized) or first_translation(data) or data.get("property"))
        if value is None:
            break
    return ""


def json_obj(value):
    if isinstance(value, (str, bytes)) and len(value) <= 1 << 20:
        try:
            return obj(json.loads(value))
        except (ValueError, RecursionError):
            log.debug("message content is not a JSON object")
    return obj(value)


def media_key(value):
    return value if isinstance(value, str) and MEDIA_KEY.fullmatch(value) else ""


def node(kind, text="", children=None, url="", key="", tone="", action="", value="", placeholder="", name="",
         disabled=False, options=None, **layout):
    return {k: v for k, v in dict(
        kind=kind, text=text, children=children, url=url, key=key, tone=tone,
        action=action, value=value, placeholder=placeholder, name=name, disabled=disabled, options=options, **layout,
    ).items() if v}


def property_of(data):
    return obj(data.get("property")) or data


def card_text(value, locale=DEFAULT_LOCALE, depth=0):
    if isinstance(value, str) or depth >= 4:
        return content(value, locale) if depth < 4 else ""
    data = obj(value)
    p = property_of(data)
    text = content(p, locale) or content(data, locale)
    if text:
        return text
    return " ".join(filter(None, (card_text(e, locale, depth + 1) for e in seq(p.get("elements"))[:32])))[:TEXT_MOST]


def localized_card(data, locale):
    # Web clients can receive either the JSON card or the equivalent open-card bytes.
    variants = obj(data.get("jsonCardI18nInfo")).get("i18nJsonCard")
    card = (json_obj(localized_value(variants, locale)) or json_obj(data.get("jsonCard"))
            or json_obj(data.get("openCardContent")) or json_obj(first_translation(variants)))
    if isinstance(card.get("card"), dict):
        return card["card"]
    return card


def card_elements(card, locale):
    bodies = [property_of(obj(card.get(key))) for key in ("newBody", "body")] + [card]
    variants = [body.get("i18n_elements") or body.get("i18nElements") for body in bodies]
    for values in variants:
        translated = localized_value(values, locale)
        if isinstance(translated, list):
            return translated
    for body in bodies:
        if body.get("elements"):
            return body["elements"]
    return next((translated for values in variants if (translated := first_translation(values))), None)


def card_header_text(card, header, old_header, locale, field, legacy_fields):
    dsl_key = "i18n_" + field
    packed_key = "i18n" + field.capitalize()
    variants = (header.get(dsl_key) or header.get(packed_key) or card.get(dsl_key) or card.get(packed_key))
    legacy = [(old_header.get(localized), old_header.get(plain)) for localized, plain in legacy_fields]
    field_value = property_of(obj(header.get(field)))
    field_variants = field_value.get("i18n_content") or field_value.get("i18nContent") or field_value
    candidates = [localized_value(variants, locale), localized_value(field_variants, locale)]
    candidates.extend(localized_value(translated, locale) for translated, _ in legacy)
    candidates.extend([header.get(field), card.get(field)])
    candidates.extend(plain for _, plain in legacy)
    candidates.append(first_translation(variants))
    candidates.extend(first_translation(translated) for translated, _ in legacy)
    return next((text for value in candidates if (text := card_text(value, locale))), "")


def describe_card(tree, data):
    locale = tree.locale
    card = localized_card(data, locale)
    header, old_header = property_of(obj(card.get("header"))), obj(data.get("cardHeader"))
    title = card_header_text(card, header, old_header, locale, "title", (("mainTitleI18n", "mainTitle"),
                                                                       ("titleI18n", "title")))
    subtitle = card_header_text(card, header, old_header, locale, "subtitle", (("subTitleI18n", "subtitle"),))
    elements = card_elements(card, locale)
    nodes = tree.card(elements)
    if not nodes and elements != []:
        nodes = tree.rich(obj(data.get("richtext") or data.get("richText")))
    summaries = data.get("cardDescI18n")
    summary = (content(localized_value(summaries, locale), locale) or content(card.get("summary"), locale)
               or content(data.get("cardDesc"), locale) or content(first_translation(summaries), locale))
    if not nodes and summary and summary != title and elements != []:
        nodes = [node("text", summary)]
    return dict(kind="card", title=title, subtitle=subtitle, tone=content(header.get("template") or old_header.get("theme")),
                url=link_of(obj(card.get("card_link"))) or content(data.get("actionUrl")), nodes=nodes), summary


def open_links(data):
    multi = obj(data.get("multi_url") or data.get("multiUrl") or data.get("url"))
    yield from (data.get("url"), data.get("href"), data.get("default_url"), data.get("defaultUrl"),
                multi.get("url"), multi.get("default_url"), multi.get("defaultUrl"), data.get("pc_url"),
                data.get("pcUrl"), multi.get("pc_url"), multi.get("pcUrl"),
                data.get("ios_url"), data.get("android_url"), multi.get("ios_url"), multi.get("android_url"))


def link_of(data):
    behaviors = (obj(b) for b in seq(data.get("behaviors")))
    packed = (obj(a) for a in seq(data.get("actions")))
    sources = [data, obj(data.get("action"))]
    sources.extend(b for b in behaviors if b.get("type") == "open_url")
    sources.extend(obj(a.get("action")) for a in packed if a.get("type") == "open_url")
    for source in sources:
        for url in open_links(source):
            url = content(url)
            if re.match(r"https?://[^\s]+$", url, re.I):
                return url
    return ""


def allowed_action_url(raw):
    if not isinstance(raw, str):
        return False
    try:
        url = urlparse(raw)
        host = (url.hostname or "").lower()
    except ValueError:
        return False
    return (url.scheme == "https" and not url.username and not url.password
            and any(host.endswith(s) for s in (".feishu.cn", ".larksuite.com", ".larkoffice.com")))


def card_style(n):
    border = obj(n.get("border"))
    return dict(
        background=content(n.get("backgroundStyle") or n.get("background_style")
                           or n.get("backgroundColor") or n.get("background_color")),
        border=(content(n.get("borderColor") or n.get("border_color") or border.get("borderColor")
                        or border.get("color")) or "grey") if (n.get("hasBorder") or n.get("has_border") or border) else "",
    )


def confirmation(n, locale=DEFAULT_LOCALE):
    confirm = n.get("confirm")
    if not isinstance(confirm, dict):
        return {}
    fallback = "Confirm action" if locale_key(locale) == "en_us" else "确认操作"
    return dict(confirm_title=card_text(confirm.get("title"), locale) or fallback,
                confirm_text=card_text(confirm.get("text"), locale))


def action_id(n):
    for action in seq(n.get("actions")):
        action = obj(action)
        if action.get("type") == "action_request":
            packed_id = content(obj(action.get("action")).get("actionID"))
            if packed_id:
                return packed_id
    direct_id = content(n.get("action_id") or n.get("element_id"))
    for behavior in seq(n.get("behaviors")):
        behavior = obj(behavior)
        if behavior.get("type") == "callback":
            return content(behavior.get("action_id")) or direct_id or content(n.get("name"))
    return direct_id


class CardTree:
    def label(self, value):
        return card_text(value, self.locale)

    def card_image(self, n):
        ref = n.get("imageID") or n.get("image_id") or n.get("img_id")
        resource = obj(self.images.get(str(ref))) if ref else {}
        key = next(filter(None, map(media_key, (
            resource.get("token"), resource.get("originKey"), n.get("img_key"), n.get("image_key"),
        ))), "")
        return node("image", self.take(self.label(n.get("alt")) or self.label(resource.get("alt"))), key=key)

    def card_list(self, items, depth):
        roots, stack = [], []
        for item in seq(items):
            if self.left <= 0:
                break
            self.left -= 1
            item = obj(item)
            level = item.get("level")
            level = min(len(stack), max(level, 0), VIEW_DEPTH - depth) if type(level) is int else 0
            children = self.card(item.get("elements"), depth + 1)
            if not children:
                continue
            kind = "ordered" if item.get("type") == "ol" else "list"
            if len(stack) > level:
                del stack[level + 1:]
            if len(stack) <= level or stack[level]["kind"] != kind:
                target = roots if level == 0 else stack[level - 1]["children"][-1]["children"]
                group = {"kind": kind, "children": []}
                target.append(group)
                stack[level:] = [group]
            stack[level]["children"].append(node("item", children=children))
        return roots

    def card(self, values, depth=0):
        out = []
        for value in seq(values):
            if self.left <= 0 or depth > VIEW_DEPTH:
                break
            self.left -= 1
            n = obj(value)
            tag = n.get("tag")
            n = property_of(n)
            text_obj = n.get("text")
            text = content(n, self.locale) or self.label(text_obj)
            variants = n.get("i18n_content") or n.get("i18nContent")
            if tag == "markdown" and n.get("elements") and not self.label(localized_value(variants, self.locale)):
                # Packed markdown contains inline elements, with br separating lines.
                for is_break, line in groupby(seq(n["elements"]), key=lambda elem: obj(elem).get("tag") == "br"):
                    if not is_break:
                        children = self.card(list(line), depth + 1)
                        inline = []
                        for child in children:
                            if child["kind"] in ("text", "link", "mention", "code"):
                                inline.append(child)
                                continue
                            if inline:
                                out.append(node("paragraph", children=inline))
                                inline = []
                            out.append(child)
                        if inline:
                            out.append(node("paragraph", children=inline))
                continue
            children = self.card(n.get("elements") or n.get("columns") or (n.get("actions") if tag == "action" else None), depth + 1)
            if tag == "markdown" or tag == "lark_md":
                out.extend(self.markdown(text, self.images))
            elif tag in ("img", "image"):
                out.append(self.card_image(n))
            elif tag == "img_combination":
                mode = content(n.get("combination_mode") or n.get("combinationMode"))
                images = seq(n.get("img_list") or n.get("imgList"))[:min(9, self.left)]
                self.left -= len(images)
                out.append(node("image-grid", tone=mode, children=[self.card_image(property_of(obj(i))) for i in images]))
            elif tag == "list":
                out.extend(self.card_list(n.get("items"), depth))
            elif tag == "link":
                out.append(node("link", self.take(text), url=link_of(n)))
            elif tag == "at":
                users = obj(self.users.get(str(n.get("userID") or n.get("user_id"))))
                out.append(node("mention", self.take(text or content(users.get("content")) or content(users.get("name")) or "@")))
            elif tag == "collapsible_panel":
                head = property_of(obj(n.get("header")))
                out.append(node("disclosure", self.take(self.label(head.get("title"))),
                                children=children, expanded=n.get("expanded") is True,
                                expanded_title=self.take(self.label(head.get("expandedTitle") or head.get("expanded_title"))),
                                layout=content(head.get("iconPosition") or head.get("icon_position")),
                                **card_style(n)))
            elif tag == "interactive_container":
                disabled = bool(n.get("disabled")) or self.sender_cannot_click
                url = link_of(n) if not disabled else ""
                kind_t, target = self._action_target(action_id(n)) if not disabled and not url else ("", "")
                out.append(node("panel", children=children, url=url or (target if kind_t == "url" else ""),
                                action=target if kind_t == "action" else "", disabled=disabled,
                                layout=content(n.get("direction")), **card_style(n), **confirmation(n, self.locale)))
            elif tag in ("button", "overflow"):
                if tag == "overflow":
                    opts = []
                    for o in seq(n.get("options"))[:20]:
                        oo = obj(o)
                        oaid = content(oo.get("option_action_id")) or action_id(oo) or action_id(n)
                        kind_t, target = self._action_target(oaid)
                        ourl = link_of(oo) or (target if kind_t == "url" else "")
                        oact = target if kind_t == "action" and not ourl else ""
                        opts.append({k: v for k, v in dict(
                            text=self.label(oo.get("text")) or content(oo.get("value")),
                            value=content(oo.get("value")), url=ourl, action=oact, disabled=bool(oo.get("disabled")),
                        ).items() if v})
                    out.append(node("overflow", options=opts, disabled=bool(n.get("disabled")) or self.sender_cannot_click,
                                    **confirmation(n, self.locale)))
                else:
                    disabled = bool(n.get("disabled")) or self.sender_cannot_click
                    url = "" if disabled else link_of(n)
                    aid = action_id(n)
                    kind_t, target = ("", "") if disabled or url else self._action_target(aid)
                    if kind_t == "url":
                        url = target
                    action = target if kind_t == "action" else ""
                    fname = "submit" if n.get("form_action_type") == "submit" else ""
                    out.append(node("button", self.take(text), url=url, action=action, name=fname, tone=content(n.get("type")),
                                    layout=content(obj(n.get("widthValue")).get("value") or n.get("width")),
                                    disabled=disabled or (not url and not action), **confirmation(n, self.locale)))
            elif tag in ("select_static", "select_person"):
                en = locale_key(self.locale) == "en_us"
                if tag == "select_person":
                    fallback = "Select a person" if en else "选择成员"
                else:
                    fallback = "Select an option" if en else "请选择"
                ph = self.label(n.get("placeholder")) or fallback
                if tag == "select_person":
                    out.append(node("select", placeholder=ph, tone="person", disabled=True))
                else:
                    aid = action_id(n)
                    kind_t, target = self._action_target(aid)
                    action = target if kind_t == "action" and not n.get("disabled") else ""
                    opts = [{"text": self.take(self.label(obj(o).get("text")) or content(obj(o).get("value"))),
                             "value": content(obj(o).get("value")), "disabled": bool(obj(o).get("disabled"))}
                            for o in seq(n.get("options"))[:50]]
                    initial = content(n.get("initial_option"))
                    index = n.get("initialIndex")
                    if not initial and type(index) is int and 0 <= index < len(opts):
                        initial = opts[index]["value"]
                    out.append(node("select", placeholder=self.take(ph), value=initial,
                                    name=content(n.get("name")), action=action, options=opts,
                                    disabled=bool(n.get("disabled")) or not action, **confirmation(n, self.locale)))
            elif tag in ("date_picker", "picker_time", "picker_datetime"):
                pkind = {"date_picker": "date", "picker_time": "time", "picker_datetime": "datetime"}[tag]
                aid = action_id(n)
                kind_t, target = self._action_target(aid)
                action = target if kind_t == "action" and not n.get("disabled") else ""
                init = content(n.get("initial_date") or n.get("initialDate") or n.get("initial_time") or n.get("initialTime")
                               or n.get("initial_datetime") or n.get("initialDatetime"))
                out.append(node(pkind, placeholder=self.label(n.get("placeholder")), value=init,
                                name=content(n.get("name")), action=action, disabled=bool(n.get("disabled")) or not action,
                                **confirmation(n, self.locale)))
            elif tag == "input":
                out.append(node("input", text=self.label(n.get("label")), placeholder=self.label(n.get("placeholder")),
                                value=self.label(n.get("default_value")), name=content(n.get("name")),
                                disabled=bool(n.get("disabled"))))
            elif tag == "form":
                out.append(node("form", name=content(n.get("name")), children=children))
            elif tag in ("hr", "divider"):
                out.append(node("rule"))
            elif tag in ("column_set", "column", "action", "note"):
                weight = n.get("weight")
                width = content(obj(n.get("widthValue")).get("value") or n.get("width"))
                layout = content(n.get("flexMode") or n.get("flex_mode")) if tag == "column_set" else width
                out.append(node({"column_set": "columns", "column": "group", "action": "actions", "note": "note"}[tag],
                                children=children, layout=layout if layout in ("stretch", "flow", "auto", "weighted") else "",
                                weight=min(weight, 20) if width == "weighted" and type(weight) is int and weight > 0 else 0,
                                **card_style(n)))
            elif tag == "div":
                if text:
                    out.extend(self.card([obj(text_obj)], depth + 1) if obj(text_obj).get("tag") else [node("text", self.take(text))])
                fields = seq(n.get("fields"))
                if fields:
                    out.append(node("fields", children=self.card_fields(fields, depth)))
                if obj(n.get("extra")):
                    out.extend(self.card([n["extra"]], depth + 1))
                out.extend(children)
            else:
                if tag == "plain_text":
                    # Packed markdown uses separate runs, including whitespace between runs.
                    text = content(n, self.locale, strip=False)
                if text:
                    marks = seq(obj(n.get("textStyle")).get("attributes"))
                    tone = " ".join(mark for mark in marks if mark in ("bold", "italic", "underline", "strike"))
                    out.append(node("text", self.take(text), tone=tone))
                out.extend(children)
        return out

    def card_fields(self, fields, depth):
        result = []
        for value in fields[:VIEW_NODES]:
            field = obj(value)
            text = field.get("text")
            elements = self.card([text] if isinstance(text, dict) else [{"content": text}], depth + 1)
            if elements:
                result.append(node("field", children=elements, tone="short" if field.get("is_short") else ""))
        return result
