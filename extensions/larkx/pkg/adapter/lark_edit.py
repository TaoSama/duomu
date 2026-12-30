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
_FOOTER_SEP_CHARS = " \t\r\n·•|/-—:："
_KNOWN_AI_FOOTER_PREFIXES = (
    "🤖 AI 代答",
    "AI 代发（Duomu）",
    "AI 代发（Collie）",
)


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


def _footer_prefix_candidates(footer, footer_prefix):
    prefixes = []
    for raw in (footer_prefix,):
        p = _plain_footer_line(raw).strip(_FOOTER_SEP_CHARS)
        if len(p) >= 2:
            prefixes.append(p)
    plain_footer = _plain_footer_line(footer)
    if plain_footer:
        for sep in (" · ", "·", " • ", "•", " | ", "|"):
            if sep in plain_footer:
                head = plain_footer.split(sep, 1)[0].strip(_FOOTER_SEP_CHARS)
                if len(head) >= 2 and head not in prefixes:
                    prefixes.append(head)
                break
    return prefixes


def _is_ai_footer_line(plain, footer="", footer_prefix=""):
    if not plain:
        return False
    plain_footer = _plain_footer_line(footer)
    if plain_footer and plain == plain_footer:
        return True
    for marker in _KNOWN_AI_FOOTER_PREFIXES:
        if plain == marker or plain.startswith(marker):
            return True
    for prefix in _footer_prefix_candidates(footer, footer_prefix):
        if plain == prefix:
            return True
        if plain.startswith(prefix):
            rest = plain[len(prefix):]
            if not rest or rest[0] in " \t·•|/-—(（:：,，":
                return True
    return False


def _strip_trailing_footer(text, footer="", footer_prefix=""):
    """Strip any existing trailing AI footer line(s) by plain text before appending a new footer."""
    lines = str(text or "").rstrip().splitlines()
    while lines:
        if not lines[-1].strip():
            lines.pop()
            continue
        if _is_ai_footer_line(_plain_footer_line(lines[-1]), footer=footer, footer_prefix=footer_prefix):
            lines.pop()
            continue
        break
    return "\n".join(lines).rstrip()


def _content(U, raw, request, text, footer, emojis, footer_prefix="", *, rainbow_footer=False):
    from google.protobuf.message import DecodeError

    if footer:
        text = _strip_trailing_footer(text, footer=footer, footer_prefix=footer_prefix)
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
    request.content.richText.CopyFrom(richtext.build(U.L, text, footer, emojis=emojis,
                                                     rainbow_footer=rainbow_footer))


def _json_proto_bytes(value):
    """The gateway reader returns raw bytes, while ParseDict expects base64."""
    if isinstance(value, bytes):
        return base64.b64encode(value).decode("ascii")
    if isinstance(value, dict):
        return {key: _json_proto_bytes(item) for key, item in value.items()}
    if isinstance(value, list):
        return [_json_proto_bytes(item) for item in value]
    return value


def edit(adapter, chat, mid, text, footer, footer_prefix=""):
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
    _content(U, raw, request, text, footer, adapter.emojis, footer_prefix=footer_prefix, rainbow_footer=adapter.rainbow_footer)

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
