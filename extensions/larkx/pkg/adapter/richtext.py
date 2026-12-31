"""Markdown to a Feishu post's rich text, and a received one back to text.

Blocks become paragraphs, quotes and code blocks; inside a line, `code`,
**bold**, *italic*, ~~strikethrough~~ and [links](https://…) keep their look.
Explicit <at user_id="…">name</at> tags become native mentions.
"""
import html
import re
from itertools import cycle

# RichTextElement.Tag
TAG_TEXT, TAG_IMG, TAG_P, TAG_AT, TAG_A, TAG_B, TAG_I, TAG_U = 1, 2, 3, 5, 6, 7, 8, 9
TAG_EMOTION, TAG_LINK, TAG_MEDIA, TAG_LI = 10, 17, 18, 28
TAG_QUOTE, TAG_CODE, TAG_CODE_BLOCK, TAG_CODE_BLOCK_V2, TAG_MARKDOWN = 29, 30, 31, 37, 49
MSG_POST = 2

BOLD = {"fontWeight": "bold"}
ITALIC = {"fontStyle": "italic"}
STRIKE = {"textDecoration": "line-through"}

# Code block languages by the name after ```; the rest show as plain text.
LANGUAGES = {
    "bash": "BASH", "sh": "SHELL", "shell": "SHELL", "zsh": "SHELL", "console": "SHELL",
    "c": "C", "cpp": "CPP", "c++": "CPP", "cs": "C_SHARP", "csharp": "C_SHARP", "css": "CSS",
    "diff": "DIFF", "dockerfile": "DOCKER_FILE", "go": "GO", "golang": "GO", "graphql": "GRAPHQL",
    "html": "HTML", "http": "HTTP", "java": "JAVA", "js": "JAVASCRIPT", "javascript": "JAVASCRIPT",
    "json": "JSON", "kotlin": "KOTLIN", "kt": "KOTLIN", "lua": "LUA", "makefile": "MAKEFILE",
    "md": "MARKDOWN", "markdown": "MARKDOWN", "nginx": "NGINX", "php": "PHP", "proto": "PROTOBUF",
    "protobuf": "PROTOBUF", "py": "PYTHON", "python": "PYTHON", "rb": "RUBY", "ruby": "RUBY",
    "rs": "RUST", "rust": "RUST", "scala": "SCALA", "sql": "SQL", "swift": "SWIFT", "toml": "TOML",
    "ts": "TYPESCRIPT", "typescript": "TYPESCRIPT", "tsx": "TYPESCRIPT", "jsx": "JAVASCRIPT",
    "xml": "XML", "yaml": "YAML", "yml": "YAML",
}

_FENCE = re.compile(r"^\s{0,3}(```+|~~~+)\s*([\w+#.-]*)")
_QUOTE = re.compile(r"^\s{0,3}>\s?")
_HEADING = re.compile(r"^\s{0,3}#{1,6}\s+")
_BULLET = re.compile(r"^(\s*)[-*+]\s+(\[[ xX]\]\s+)?")
_RULE = re.compile(r"^\s{0,3}([-*_])(\s*\1){2,}\s*$")
_INDENTED_CODE = re.compile(r"^(?: {4}| {0,3}\t)")
_AT_TAG = (
    r"""(?<!\\)<at user_id=(?P<at_quote>["'])(?P<at_id>all|[1-9][0-9]{0,18})(?P=at_quote)>"""
    r"(?P<at_name>(?:(?!</at>|<at\s)[^\s\r\n@])(?:(?!</at>|<at\s)[^\r\n])*)</at>"
)
# Find code before emphasis processing can split a code span at markup inside it.
_AT_OUTSIDE_CODE = re.compile(r"(?<!`)(`+)(?!`).+?(?<!`)\1(?!`)|" + _AT_TAG)
_INLINE_PATTERN = (
    r"(`+)(.+?)\1"
    r"|\[([^\]\n]+)\]\((https?://[^\s)]+)\)"
    r"|\*\*(?=\S)(.+?)(?<=\S)\*\*|__(?=\S)(.+?)(?<=\S)__"
    r"|(?<![\w*])\*(?=[^\s*])(.+?)(?<=[^\s*])\*(?!\w)|(?<![\w_])_(?=[^\s_])(.+?)(?<=[^\s_])_(?![\w])"
    r"|~~(?=[^\s~])(.+?)(?<=[^\s~])~~"
    r"|(https?://[^\s<>()\[\]]*[^\s<>()\[\].,;:!?。，；：！？、）】」』])"
)
_INLINE = re.compile(_INLINE_PATTERN)
_INLINE_WITH_AT = re.compile(_INLINE_PATTERN + "|" + _AT_TAG)


def inline(text, style=None, *, mentions=True):
    """A line's pieces: ("text", s, style), ("a", s, href), ("code", s) or ("at", label, user_id)."""
    out = []
    at_starts = {
        m.start() for m in _AT_OUTSIDE_CODE.finditer(text)
        if m["at_id"] and (m["at_id"] == "all" or int(m["at_id"]) < 1 << 63)
    } if mentions and "<at " in text else set()
    pattern = _INLINE_WITH_AT if at_starts else _INLINE

    def parse(line, style, offset):
        start = 0

        def plain(value):
            if value:
                out.append(("text", value, dict(style)))

        def styled(match, group, extra):
            parse(match[group], dict(style, **extra), offset + match.start(group))

        for m in pattern.finditer(line):
            plain(line[start:m.start()])
            start = m.end()
            if m[2] is not None:
                out.append(("code", m[2].strip() if m[1] != "`" else m[2]))
            elif m[3] is not None:
                out.append(("a", m[3], m[4]))
            elif m[5] is not None or m[6] is not None:
                styled(m, 5 if m[5] is not None else 6, BOLD)
            elif m[7] is not None or m[8] is not None:
                styled(m, 7 if m[7] is not None else 8, ITALIC)
            elif m[9] is not None:
                styled(m, 9, STRIKE)
            elif m[10] is not None:
                out.append(("a", m[10], m[10]))
            elif offset + m.start() in at_starts:
                decoded = html.unescape(m["at_name"]).rstrip()
                if decoded:
                    out.append(("at", "@" + decoded, m["at_id"]))
                else:
                    plain(m[0])
            else:
                plain(m[0])
        plain(line[start:])

    parse(text, style or {}, 0)
    return out


def blocks(markdown, footer=""):
    """Markdown as ("p", pieces), ("quote", [pieces…]) and ("code", lang, lines); footer as a last quote."""
    out, fence, code, lang, quote = [], None, [], "", []

    def end_quote():
        if quote:
            out.append(("quote", list(quote)))
            del quote[:]

    for raw in (markdown or "").replace("\r\n", "\n").strip("\n").split("\n"):
        if fence is not None:
            m = _FENCE.match(raw)
            if m and m.group(1)[0] == fence[0] and len(m.group(1)) >= len(fence) and not m.group(2):
                out.append(("code", lang, code))
                fence, code = None, []
            else:
                code.append(raw)
            continue
        m = _FENCE.match(raw)
        if m:
            end_quote()
            fence, lang, code = m.group(1), m.group(2).lower(), []
            continue
        if _QUOTE.match(raw):
            quote.append(inline(_QUOTE.sub("", raw, count=1), mentions=False))
            continue
        end_quote()
        if not raw.strip():
            if out and out[-1] != ("p", []):
                out.append(("p", []))
            continue
        if _RULE.match(raw):
            out.append(("p", [("text", "────────", {})]))
            continue
        if _HEADING.match(raw):
            out.append(("p", inline(_HEADING.sub("", raw, count=1), BOLD)))
            continue
        b = _BULLET.match(raw)
        if b:
            box = (b.group(2) or "").strip()
            mark = {"[ ]": "☐ ", "[x]": "☑ ", "[X]": "☑ "}.get(box, "• ")
            raw = b.group(1) + mark + raw[b.end():]
        out.append(("p", inline(raw, mentions=not _INDENTED_CODE.match(raw))))
    if fence is not None:
        out.append(("code", lang, code))
    end_quote()
    while out and out[-1] == ("p", []):
        out.pop()
    if footer.strip():
        out.append(("quote", [inline(line, mentions=False) for line in footer.strip().split("\n")]))
    return out


def pieces_text(pieces):
    return "".join(p[1] for p in pieces)


def inner_text(bl):
    """The post as plain text: what notifications and search show."""
    lines = []
    for b in bl:
        if b[0] == "p":
            lines.append(pieces_text(b[1]))
        elif b[0] == "quote":
            lines.extend(pieces_text(p) for p in b[1])
        elif b[0] == "images":
            lines.extend("[图片]" for _ in b[1])
        else:
            lines.extend(b[2])
    return "\n".join(lines)


EMOJI_TOKEN = re.compile(r"\[([^\[\]\r\n]+)\]")


def emoji_keys(catalog):
    """Feishu's emoji keys by the label shown for them."""
    labels = {}
    for key, (label, _) in catalog.items():
        labels.setdefault(label, key)
    return labels


def split_emojis(text, labels):
    """Text around its [label] emojis, as (text, "") and (token, key)."""
    start = 0
    for match in EMOJI_TOKEN.finditer(text):
        if key := labels.get(match[1]):
            if start < match.start():
                yield text[start:match.start()], ""
            yield match[0], key
            start = match.end()
    if start < len(text):
        yield text[start:], ""


RAINBOW_COLORS = ("#DC3B65", "#C95A24", "#946B00", "#168153", "#007D98", "#4169D8", "#894CC8")
# Keep marks, punctuation and emoji with the preceding letter or digit.
RAINBOW_RUN = re.compile(r"[^\W_][\W_]*|[\W_]+")
# Feishu's phone client ignores a text element's color, while its Markdown element
# reads the color of an inline <span style>. The web client keeps the same tag, but
# prints <font> as text; the phone in turn prints any HTML block as text. So the
# spans stay inline, on one line. Marks are written as entities: the web client
# shows the tags when a bracket is escaped with a backslash.
_RAINBOW_LINE = re.compile(
    r"""(?:<span style="color:#[0-9A-F]{6}">|</span>|&#[0-9]{2,3};|[^<>&\n])+"""
)
_RAINBOW_TAG = re.compile(r"</?span[^>]*>")
_MARKDOWN_MARKS = re.compile(r"^[#+=-]|[\\`*_~\[\]<>&$|]")


def colorable(pieces):
    """Links, code and Feishu emoji need native elements, so their line cannot be Markdown."""
    text = pieces_text(pieces)
    return all(p[0] == "text" for p in pieces) and any(map(str.isalnum, text)) and not EMOJI_TOKEN.search(text)


def escape_markdown(text):
    return _MARKDOWN_MARKS.sub(lambda m: "&#%d;" % ord(m[0]), text)


def rainbow_line(text, colors):
    """One footer line as Markdown that both the phone and web clients color."""
    out = []
    # A carriage return would end the Markdown line and an indent would make it code.
    for run in RAINBOW_RUN.findall(" ".join(text.splitlines()).strip()):
        shown = escape_markdown(run)
        out.append('<span style="color:%s">%s</span>' % (next(colors), shown) if run[0].isalnum() else shown)
    return "".join(out)


def rainbow_text(markdown):
    """The visible text of a line made by rainbow_line, or None for other Markdown."""
    if "<span style" not in markdown or not _RAINBOW_LINE.fullmatch(markdown):
        return None
    return html.unescape(_RAINBOW_TAG.sub("", markdown))


def build_plain(L, text):
    """One literal TEXT element, matching the gateway's plain message shape."""
    rt = L.entities.RichText(innerText=text)
    rt.elementIds.append("1")
    element = rt.elements.dictionary["1"]
    element.tag = TAG_TEXT
    element.property = L.entities.RichTextElement.TextProperty(content=text).SerializeToString()
    return rt


def build(L, markdown, footer="", emojis=None, images=(), *, rainbow_footer=False):
    """A lark.entities.RichText for the post, from lark_all_pb2 (L)."""
    E = L.entities.RichTextElement
    rt = L.entities.RichText()
    seq = [0]
    labels = None
    rainbow = cycle(RAINBOW_COLORS)

    def add(parent, tag, prop, style=None):
        seq[0] += 1
        eid = str(seq[0])
        el = rt.elements.dictionary[eid]
        el.tag = tag
        el.property = prop.SerializeToString()
        for k, v in (style or {}).items():
            el.style[k] = v
        parent.append(eid)
        return el

    def text_elements(parent, text, style, colored):
        nonlocal labels

        def emit(value):
            runs = RAINBOW_RUN.findall(value) if colored else (value,)
            for run in runs:
                paint = dict(style, color=next(rainbow)) if colored and run[0].isalnum() else style
                add(parent, TAG_TEXT, E.TextProperty(content=run), paint)

        if labels is None and EMOJI_TOKEN.search(text):
            labels = emoji_keys((emojis() if callable(emojis) else emojis) or {})
        for value, key in split_emojis(text, labels or {}):
            if key:
                add(parent, TAG_EMOTION, E.EmotionProperty(key=key))
            else:
                emit(value)

    def paragraph(parent, pieces, colored=False):
        p = add(parent, TAG_P, E.ParagraphProperty())
        for kind, *rest in pieces or [("text", " ", {})]:
            if kind == "text":
                text_elements(p.childIds, rest[0], rest[1], colored)
            elif kind == "a":
                add(p.childIds, TAG_A, E.AnchorProperty(href=rest[1], content=rest[0], textContent=rest[0], isCustom=True))
                rt.anchorIds.append(p.childIds[-1])
            elif kind == "at":
                add(p.childIds, TAG_AT, E.AtProperty(userId=rest[1], content=rest[0]))
                rt.atIds.append(p.childIds[-1])
            else:
                c = add(p.childIds, TAG_CODE, E.CodeProperty())
                add(c.childIds, TAG_TEXT, E.TextProperty(content=rest[0]))

    bl = blocks(markdown, footer)
    if images:
        bl.insert(len(bl) - bool(footer.strip()), ("images", images))
    footer_index = len(bl) - 1 if rainbow_footer and footer.strip() else -1
    for index, b in enumerate(bl):
        if b[0] == "p":
            paragraph(rt.elementIds, b[1])
        elif b[0] == "images":
            for key, width, height in b[1]:
                p = add(rt.elementIds, TAG_P, E.ParagraphProperty())
                add(p.childIds, TAG_IMG, E.ImageProperty(token=key, originKey=key, originWidth=width,
                                                         originHeight=height, isOriginSource=True,
                                                         imgCanPreview=True))
                rt.imageIds.append(p.childIds[-1])
        elif b[0] == "quote":
            q = add(rt.elementIds, TAG_QUOTE, E.QuoteProperty())
            for pieces in b[1]:
                if index == footer_index and colorable(pieces):
                    content = rainbow_line(pieces_text(pieces), rainbow)
                    add(q.childIds, TAG_MARKDOWN, E.MarkdownProperty(content=content))
                    rt.markdownIds.append(q.childIds[-1])
                else:
                    paragraph(q.childIds, pieces, colored=index == footer_index)
        else:
            cb = E.CodeBlockV2Property(wordWrap=True)
            cb.language = E.CodeBlockV2Property.Language.Value(LANGUAGES.get(b[1], "PLAIN_TEXT"))
            for line in b[2] or [""]:
                cb.contents.add().contents.add(content=line or " ")
            add(rt.elementIds, TAG_CODE_BLOCK_V2, cb)
    rt.innerText = inner_text(bl)
    rt.version = 1
    return rt


PLACEHOLDERS = {TAG_IMG: "[图片]", TAG_EMOTION: "[表情]", TAG_MEDIA: "[视频]"}
_LEADING_MEDIA = re.compile(
    r"(?:[\s:：]*(?:%s))+[\s:：]*" % "|".join(re.escape(PLACEHOLDERS[tag]) for tag in (TAG_IMG, TAG_MEDIA))
)


def at_users(L, rich, *, complete=False):
    """The user ids a received rich text really @-mentions (AT elements, not typed text)."""
    if complete and not rich:
        return None
    E = L.entities.RichTextElement
    out = set()
    for el in ((rich.get("elements") or {}).get("dictionary") or {}).values():
        if el.get("tag") == TAG_AT:
            p = E.AtProperty()
            try:
                p.ParseFromString(el.get("property") or b"")
            except Exception:
                if complete:
                    return None
                continue
            if complete and not p.userId:
                return None
            if p.userId:
                out.add(p.userId)
    return out


def to_text(L, rich, drop_at="", emojis=None):
    """A received rich text as Markdown-ish text, without position metadata."""
    return to_text_with_mentions(L, rich, drop_at=drop_at, emojis=emojis)[0]


def rendered_text(L, rt, emojis=None, drop_at=""):
    """Exact visible text that to_text() produces when Feishu echoes rt back."""
    rich = {
        "elementIds": list(rt.elementIds),
        "innerText": rt.innerText,
        "elements": {
            "dictionary": {
                key: {"tag": el.tag, "property": el.property, "childIds": list(el.childIds)}
                for key, el in rt.elements.dictionary.items()
            }
        },
    }
    return to_text(L, rich, drop_at=drop_at, emojis=emojis).strip()


def _slice_parts(parts, start, end):
    out, pos = [], 0
    for text, mark in parts:
        following = pos + len(text)
        left, right = max(start, pos), min(end, following)
        if left < right:
            out.append((text[left - pos:right - pos], mark))
        pos = following
    return out


def _rstrip_parts(parts, chars):
    text = "".join(part[0] for part in parts)
    return _slice_parts(parts, 0, len(text.rstrip(chars)))


def _split_parts(parts, separator):
    out = [[]]
    for text, mark in parts:
        for index, piece in enumerate(text.split(separator)):
            if index:
                out.append([])
            if piece:
                out[-1].append((piece, mark))
    return out


def to_text_with_mentions(L, rich, drop_at="", emojis=None):
    """Render rich text and locate real AT elements in the final text.

    Offsets are Python string indexes, hence Unicode code points. A dropped AT
    is absent from both outputs; a plain-text fallback has no reliable spans.
    """
    E = L.entities.RichTextElement
    els = (rich.get("elements") or {}).get("dictionary") or {}
    emoji_map = None
    at_ids = {}

    def emoji_label(key):
        nonlocal emoji_map
        if emoji_map is None:
            emoji_map = (emojis() if callable(emojis) else emojis) or {}
        hit = emoji_map.get(key)
        return hit[0] if isinstance(hit, (tuple, list)) and hit else ""

    def prop(cls, el):
        p = cls()
        try:
            p.ParseFromString(el.get("property") or b"")
        except Exception:
            pass
        return p

    def plain(text, mark=""):
        return [(text, mark)] if text else []

    def walk(eid, depth=0):
        el = els.get(eid)
        if el is None or depth > 40:
            return []
        kids = []
        for kid in el.get("childIds") or []:
            kids.extend(walk(kid, depth + 1))
        t = el.get("tag", TAG_TEXT)
        if t in (TAG_TEXT, TAG_B, TAG_I, TAG_U, TAG_LINK):
            return plain(prop(E.TextProperty, el).content) + kids
        if t == TAG_A:
            a = prop(E.AnchorProperty, el)
            shown = a.textContent or a.content or a.href
            return plain(shown if not a.href or shown == a.href else "[%s](%s)" % (shown, a.href))
        if t == TAG_AT:
            at = prop(E.AtProperty, el)
            if drop_at and at.userId == drop_at:
                return []  # the @ that made it a request
            if at.userId:
                at_ids[eid] = at.userId
            return plain(at.content or "@", eid)
        if t == TAG_EMOTION:
            label = emoji_label(prop(E.EmotionProperty, el).key)
            return plain("[%s]" % label if label else PLACEHOLDERS[TAG_EMOTION]) + kids
        if t == TAG_P:
            return kids + plain("\n")
        if t == TAG_MARKDOWN:
            line = rainbow_text(prop(E.MarkdownProperty, el).content)
            return plain(line + "\n") if line is not None else kids
        if t == TAG_LI:
            return plain("- ") + _rstrip_parts(kids, "\n") + plain("\n")
        if t == TAG_QUOTE:
            quoted = []
            for line in _split_parts(_rstrip_parts(kids, "\n"), "\n"):
                quoted.extend(plain("> ") + line + plain("\n"))
            return quoted
        if t == TAG_CODE:
            return plain("`") + kids + plain("`")
        if t == TAG_CODE_BLOCK_V2:
            cb = prop(E.CodeBlockV2Property, el)
            lines = ["".join(c.content for c in line.contents) for line in cb.contents]
            return plain("```\n" + "\n".join(lines) + "\n```\n")
        if t == TAG_CODE_BLOCK:
            return plain("```\n" + prop(E.CodeBlockProperty, el).content + "\n```\n")
        return plain(PLACEHOLDERS.get(t, "")) + kids

    roots = rich.get("elementIds")
    if not roots:
        kids = {k for el in els.values() for k in el.get("childIds") or []}
        roots = [k for k in els if k not in kids]
    parts = []
    for root in roots:
        parts.extend(walk(root))
    full = "".join(part[0] for part in parts)
    collapsed, last = [], 0
    for match in re.finditer(r"\n{3,}", full):
        collapsed.extend(_slice_parts(parts, last, match.start()))
        collapsed.extend(plain("\n\n"))
        last = match.end()
    collapsed.extend(_slice_parts(parts, last, len(full)))
    text = "".join(part[0] for part in collapsed)
    left, right = len(text) - len(text.lstrip()), len(text.rstrip())
    parts = _slice_parts(collapsed, left, right)
    text = "".join(part[0] for part in parts)
    if not text:
        return (rich.get("innerText") or "").strip(), []
    spans, pos = {}, 0
    for piece, mark in parts:
        if mark in at_ids:
            span = spans.setdefault(mark, {"user_id": at_ids[mark], "start": pos})
            span["end"] = pos + len(piece)
        pos += len(piece)
    return text, list(spans.values())


def trim_leading_media(text):
    """Skip leading media placeholders in the trigger matcher only."""
    match = _LEADING_MEDIA.match(text)
    return text[match.end():] if match else text


def mention_after_trigger(text, mentions, word, target="other"):
    """A real target mention immediately follows the trigger and separators."""
    if not word:
        return False
    for mention in mentions or []:
        start = mention.get("start", -1)
        if mention.get("target") != target or not 0 <= start <= len(text):
            continue
        before = trim_leading_media(text[:start]).lstrip()
        if before[:len(word)].lower() == word.lower() and all(
                ch.isspace() or ch in ":：" for ch in before[len(word):]):
            return True
    return False
