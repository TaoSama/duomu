"""Edit the signed-in user's messages through the Feishu Web Gateway."""
import base64
import re
import time

import lark_inbox
import peer
import richtext

EDIT_REQUEST = "messages.EditMessageRequest"
EDIT_WINDOW_SECONDS = 24 * 60 * 60
UNCERTAIN_EDIT = "编辑结果不确定，请到飞书确认"


def _check_editable(message, raw, owner):
    if not owner or str(raw.get("fromId") or "") != owner or raw.get("fromType") == message.BOT:
        raise peer.Error("forbidden", "只能编辑本人发送的飞书消息")
    if raw.get("type") not in (message.TEXT, message.POST):
        raise ValueError("飞书只支持编辑文本和富文本消息")
    if (raw.get("status", message.NORMAL) not in (message.NORMAL, message.MODIFIED)
            or raw.get("isRemoved") or raw.get("isNoTraceRemoved")):
        raise ValueError("这条飞书消息已被撤回或不可编辑")
    disabled = message.DisabledAction
    actions = (raw.get("disabledAction") or {}).get("actions") or {}
    if any(str(key) in (str(disabled.ALL_ACTION), str(disabled.EDIT_MESSAGE))
           and action.get("displayMode") in (disabled.DISABLE, disabled.INVISIBLE)
           for key, action in actions.items()):
        raise peer.Error("forbidden", "飞书禁止编辑这条消息")
    created = int(raw.get("createTimeMs") or 0) / 1000
    if not created:
        created = int(raw.get("createTime") or 0)
        if created > 10 ** 12:
            created /= 1000
    if created <= 0:
        raise ValueError("无法确认飞书消息的发送时间")
    if time.time() - created >= EDIT_WINDOW_SECONDS:
        raise ValueError("已超过飞书消息的 24 小时编辑窗口")


_HTML_TAG_RE = re.compile(r"<[^>]+>")
_TEMPLATE_VAR_RE = re.compile(r"\{[a-z]+\}")
DEFAULT_FOOTER_TEMPLATE = "🤖 AI 代答，仅供参考 · {agent} · {model} · {elapsed}"
_EXACT_KNOWN_AI_FOOTERS = frozenset((
    "🤖 AI 代答，仅供参考",
    "AI 代发（Duomu）",
    "AI 代发（Collie）",
))


def _plain_footer_line(line):
    """Reduce a styled/quoted footer line (including rainbow spans) to plain text."""
    s = _HTML_TAG_RE.sub("", str(line or "")).strip()
    while s.startswith(">"):
        s = s[1:].strip()
    prev = None
    while prev != s:
        prev = s
        s = s.strip("*_~` ")
    return s.strip()


def _escape_with_spaces(literal):
    """Escape literal text verbatim, allowing flexible horizontal whitespace."""
    parts = re.split(r"[ \t]+", literal)
    return r"[ \t]+".join(re.escape(p) for p in parts)


def _matches_footer_template(plain, template):
    """Strictly match a plain line against a full footer template structure.

    Never performs loose prefix matching: if the line does not structurally match
    the full template (including its exact separators and static literals), return
    False so user body lines are never deleted.
    """
    tpl = _plain_footer_line(template)
    if not plain or not tpl:
        return False
    if not _TEMPLATE_VAR_RE.search(tpl):
        return plain == tpl

    # Structured separator template (e.g. "🤖 AI 代答，仅供参考 · {agent} · {model} · {elapsed}"
    # or "备注 · {agent}" or "✨ 飞书代答 · {agent} · {model} · {elapsed}").
    sep = ""
    for cand in ("·", "•", "|"):
        if cand in tpl:
            sep = cand
            break
    if sep:
        raw_parts = [p.strip() for p in tpl.split(sep)]
        static_only_count = sum(1 for p in raw_parts if p and not _TEMPLATE_VAR_RE.search(p))
        var_only_count = sum(1 for p in raw_parts if p and _TEMPLATE_VAR_RE.fullmatch(p))
        # Build regex from the ordered template segments.
        # Each static segment is required verbatim; placeholder-only segments may
        # be omitted when empty, but when the template has placeholder segments
        # and only short/generic static text, require at least one placeholder
        # segment with the exact separator (bare static-only forms are still
        # matched via exact recorded_footer / footer equality in Rule 1).
        seg_val = r"[^%s\r\n]+" % re.escape(sep)
        sep_re = r"[ \t]*%s[ \t]*" % re.escape(sep)

        if static_only_count == len(raw_parts) - var_only_count and var_only_count > 0:
            # Ordered static + optional placeholder-only segments.
            # Build all valid subsets where at least 1 placeholder segment is present
            # (so "备注 · {agent}" matches "备注 · Codex", never "备注" or "备注：...").
            # To stay compact and fast, match segments in order directly via regex.
            pattern_parts = []
            # If the template is [static, var, var, ...], match static + 1..N var segments.
            if raw_parts and not _TEMPLATE_VAR_RE.search(raw_parts[0]) and all(
                _TEMPLATE_VAR_RE.fullmatch(p) for p in raw_parts[1:]
            ):
                head = _escape_with_spaces(raw_parts[0])
                pat = r"^%s(?:%s%s){1,%d}$" % (head, sep_re, seg_val, len(raw_parts) - 1)
                return bool(re.match(pat, plain))
            # If the template is [var, ..., static], match 1..N var segments + static.
            if raw_parts and not _TEMPLATE_VAR_RE.search(raw_parts[-1]) and all(
                _TEMPLATE_VAR_RE.fullmatch(p) for p in raw_parts[:-1]
            ):
                tail = _escape_with_spaces(raw_parts[-1])
                pat = r"^(?:%s%s){1,%d}%s$" % (seg_val, sep_re, len(raw_parts) - 1, tail)
                return bool(re.match(pat, plain))
            # General structured template: require exact literal segments in order
            # and at least one populated separator-delimited placeholder segment.
            actual_parts = [p.strip() for p in plain.split(sep)]
            if len(actual_parts) < static_only_count + 1 or len(actual_parts) > len(raw_parts):
                return False
            idx = 0
            matched_var = False
            for part in raw_parts:
                if not part:
                    continue
                if not _TEMPLATE_VAR_RE.search(part):
                    if idx >= len(actual_parts) or actual_parts[idx] != part:
                        return False
                    idx += 1
                else:
                    # Try matching a var-only segment if remaining actual parts exceed remaining static parts.
                    rem_static = sum(
                        1 for later in raw_parts[raw_parts.index(part) + 1:]
                        if later and not _TEMPLATE_VAR_RE.search(later)
                    )
                    if idx < len(actual_parts) and (len(actual_parts) - idx) > rem_static and actual_parts[idx]:
                        idx += 1
                        matched_var = True
            return idx == len(actual_parts) and matched_var

    # Non-separator template with placeholders (e.g. "{agent} 为你代答", "由 {agent} 发送（{elapsed}）").
    # Require >= 2 non-whitespace static characters so "{agent}" alone never strips user lines.
    static_text = "".join(p.strip() for p in _TEMPLATE_VAR_RE.split(tpl))
    if len(static_text) < 2:
        return False
    pieces = []
    pos = 0
    for m in _TEMPLATE_VAR_RE.finditer(tpl):
        lit = tpl[pos:m.start()]
        if lit:
            pieces.append(_escape_with_spaces(lit))
        pieces.append(r"[^\r\n]+?")
        pos = m.end()
    if pos < len(tpl):
        pieces.append(_escape_with_spaces(tpl[pos:]))
    return bool(re.match(r"^" + "".join(pieces) + r"$", plain))


def _is_confirmed_footer_line(plain, footer="", footer_template="", recorded_footer=""):
    if not plain:
        return False
    # Rule 1: Exact recorded footer, exact new footer, or exact built-in/legacy literal.
    for exact in (recorded_footer, footer):
        p = _plain_footer_line(exact)
        if p and plain == p:
            return True
    if plain in _EXACT_KNOWN_AI_FOOTERS:
        return True
    # Rule 2: Strict full-template structural match (configured template or default template).
    for tpl in (footer_template, DEFAULT_FOOTER_TEMPLATE):
        if tpl and _matches_footer_template(plain, tpl):
            return True
    return False


def _strip_trailing_footer(text, footer="", footer_template="", recorded_footer=""):
    """Strip at most ONE confirmed trailing AI footer line by plain text.

    When uncertain, leave the user's text completely untouched.
    """
    lines = str(text or "").rstrip().splitlines()
    while lines and not lines[-1].strip():
        lines.pop()
    if not lines:
        return ""
    if _is_confirmed_footer_line(
        _plain_footer_line(lines[-1]),
        footer=footer,
        footer_template=footer_template,
        recorded_footer=recorded_footer,
    ):
        lines.pop()
        while lines and not lines[-1].strip():
            lines.pop()
    return "\n".join(lines).rstrip()


def _content(U, raw, request, text, footer, emojis, *,
             footer_prefix="", footer_template="", recorded_footer="", rainbow_footer=False):
    from google.protobuf.message import DecodeError

    if footer:
        text = _strip_trailing_footer(
            text, footer=footer, footer_template=footer_template, recorded_footer=recorded_footer
        )
    if request.type == U.L.entities.Message.TEXT:
        request.content.richText.CopyFrom(richtext.build_plain(U.L, "\n\n".join(filter(None, (text, footer)))))
        return
    original = raw.get("content")
    if not original:
        raise ValueError("无法读取原富文本消息的结构")
    try:
        post = U.L.entities.PostContent.FromString(original)
    except DecodeError as exc:
        raise ValueError("无法读取原富文本消息的结构") from exc
    if post.isGroupAnnouncement:
        raise ValueError("群公告不能作为普通富文本消息编辑")
    request.content.title = post.title
    if rainbow_footer:
        request.content.richText.CopyFrom(richtext.build(U.L, text, footer, emojis=emojis, rainbow_footer=True))
    else:
        request.content.richText.CopyFrom(richtext.build(U.L, text, footer, emojis=emojis))


def _json_proto_bytes(value):
    """The gateway reader returns raw bytes, while ParseDict expects base64."""
    if isinstance(value, bytes):
        return base64.b64encode(value).decode("ascii")
    if isinstance(value, dict):
        return {key: _json_proto_bytes(item) for key, item in value.items()}
    if isinstance(value, list):
        return [_json_proto_bytes(item) for item in value]
    return value


def edit(adapter, chat, mid, text, footer, *, footer_prefix="", footer_template="", recorded_footer=""):
    from google.protobuf.json_format import ParseError

    if not lark_inbox.raw_id(chat) or not lark_inbox.raw_id(mid) or int(mid) >= 1 << 63:
        raise ValueError("无效的飞书会话或消息 ID")
    client = lark_inbox.require_client(adapter)
    owner = str(client.auth.user_id or "")
    raw = lark_inbox.pull_message(adapter, client, chat, mid)
    U = adapter.U
    _check_editable(U.L.entities.Message, raw, owner)

    params = {"msgId": mid, "type": raw["type"], "cid": U.ids.generate_request_cid()}
    if raw.get("partialReplyInfo"):
        params["partialReplyInfo"] = _json_proto_bytes(raw["partialReplyInfo"])
    try:
        request = U.gateway.request_from_dict(U.L.messages.EditMessageRequest, params)
    except ParseError as exc:
        raise ValueError("无法保留原消息的划词引用") from exc
    _content(
        U, raw, request, text, footer, adapter.emojis,
        footer_prefix=footer_prefix,
        footer_template=footer_template,
        recorded_footer=recorded_footer,
        rainbow_footer=bool(getattr(adapter, "rainbow_footer", False)),
    )

    if adapter.client is not client or str(client.auth.user_id or "") != owner:
        raise peer.Error("not_signed_in", "飞书登录会话已变更，请重新打开消息")
    adapter._record_own_cid(request.cid)
    try:
        response = lark_inbox._request(adapter, EDIT_REQUEST, request, client=client,
                                       uncertain_message=UNCERTAIN_EDIT, require_payload=True)
        if str((response.get("message") or {}).get("id") or "") != mid:
            raise peer.Error("uncertain", UNCERTAIN_EDIT)
    finally:
        adapter.history.invalidate(chat, edited_id=mid)
        adapter.native_inbox.invalidate(chat)
