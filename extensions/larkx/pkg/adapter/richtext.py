"""Markdown to a Feishu post's rich text, and a received one back to text.

Blocks become paragraphs, quotes and code blocks; inside a line, `code`,
**bold**, *italic*, ~~strikethrough~~ and [links](https://…) keep their look. Anything else
(tables, HTML) stays as the text it was written as.
"""
import re

# RichTextElement.Tag
TAG_TEXT, TAG_IMG, TAG_P, TAG_AT, TAG_A, TAG_B, TAG_I, TAG_U = 1, 2, 3, 5, 6, 7, 8, 9
TAG_EMOTION, TAG_LINK, TAG_MEDIA, TAG_LI = 10, 17, 18, 28
TAG_QUOTE, TAG_CODE, TAG_CODE_BLOCK, TAG_CODE_BLOCK_V2 = 29, 30, 31, 37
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
# One inline piece: `code`, a [link](url), **bold**/__bold__, *italic*/_italic_, ~~strike~~, or a bare url.
_INLINE = re.compile(
    r"(`+)(.+?)\1"
    r"|\[([^\]\n]+)\]\((https?://[^\s)]+)\)"
    r"|\*\*(?=\S)(.+?)(?<=\S)\*\*|__(?=\S)(.+?)(?<=\S)__"
    r"|(?<![\w*])\*(?=[^\s*])(.+?)(?<=[^\s*])\*(?!\w)|(?<![\w_])_(?=[^\s_])(.+?)(?<=[^\s_])_(?![\w])"
    r"|~~(?=[^\s~])(.+?)(?<=[^\s~])~~"
    r"|(https?://[^\s<>()\[\]]*[^\s<>()\[\].,;:!?。，；：！？、）】」』])"
)


def inline(text, style=None):
    """A line's pieces: ("text", s, style), ("a", s, href) or ("code", s)."""
    out, at = [], 0
    style = style or {}

    def plain(s):
        if s:
            out.append(("text", s, dict(style)))

    for m in _INLINE.finditer(text):
        plain(text[at:m.start()])
        at = m.end()
        if m.group(2) is not None:
            out.append(("code", m.group(2).strip() if m.group(1) != "`" else m.group(2)))
        elif m.group(3) is not None:
            out.append(("a", m.group(3), m.group(4)))
        elif m.group(5) is not None or m.group(6) is not None:
            out.extend(inline(m.group(5) or m.group(6), dict(style, **BOLD)))
        elif m.group(7) is not None or m.group(8) is not None:
            out.extend(inline(m.group(7) or m.group(8), dict(style, **ITALIC)))
        elif m.group(9) is not None:
            out.extend(inline(m.group(9), dict(style, **STRIKE)))
        else:
            out.append(("a", m.group(10), m.group(10)))
    plain(text[at:])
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
            quote.append(inline(_QUOTE.sub("", raw, count=1)))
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
        out.append(("p", inline(raw)))
    if fence is not None:
        out.append(("code", lang, code))
    end_quote()
    while out and out[-1] == ("p", []):
        out.pop()
    if footer.strip():
        out.append(("quote", [inline(line) for line in footer.strip().split("\n")]))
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


def build_plain(L, text):
    """One literal TEXT element, matching the gateway's plain message shape."""
    rt = L.entities.RichText(innerText=text)
    rt.elementIds.append("1")
    element = rt.elements.dictionary["1"]
    element.tag = TAG_TEXT
    element.property = L.entities.RichTextElement.TextProperty(content=text).SerializeToString()
    return rt


def build(L, markdown, footer="", emojis=None, images=()):
    """A lark.entities.RichText for the post, from lark_all_pb2 (L)."""
    E = L.entities.RichTextElement
    rt = L.entities.RichText()
    seq = [0]
    labels = None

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

    def text_elements(parent, text, style):
        nonlocal labels
        start = 0
        for match in EMOJI_TOKEN.finditer(text):
            if labels is None:
                catalog = (emojis() if callable(emojis) else emojis) or {}
                labels = {}
                for key, (label, _) in catalog.items():
                    labels.setdefault(label, key)
            key = labels.get(match[1])
            if not key:
                continue
            if start < match.start():
                add(parent, TAG_TEXT, E.TextProperty(content=text[start:match.start()]), style)
            add(parent, TAG_EMOTION, E.EmotionProperty(key=key))
            start = match.end()
        if start < len(text):
            add(parent, TAG_TEXT, E.TextProperty(content=text[start:]), style)

    def paragraph(parent, pieces):
        p = add(parent, TAG_P, E.ParagraphProperty())
        for kind, *rest in pieces or [("text", " ", {})]:
            if kind == "text":
                text_elements(p.childIds, rest[0], rest[1])
            elif kind == "a":
                add(p.childIds, TAG_A, E.AnchorProperty(href=rest[1], content=rest[0], textContent=rest[0], isCustom=True))
                rt.anchorIds.append(p.childIds[-1])
            else:
                c = add(p.childIds, TAG_CODE, E.CodeProperty())
                add(c.childIds, TAG_TEXT, E.TextProperty(content=rest[0]))

    bl = blocks(markdown, footer)
    if images:
        bl.insert(len(bl) - bool(footer.strip()), ("images", images))
    for b in bl:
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
                paragraph(q.childIds, pieces)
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
            span = spans.setdefault(mark, {"user_id": at_ids[mark], "start": pos, "end": pos})
            span["start"], span["end"] = min(span["start"], pos), pos + len(piece)
        pos += len(piece)
    mentions = sorted(spans.values(), key=lambda span: span["start"])
    return text, mentions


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
