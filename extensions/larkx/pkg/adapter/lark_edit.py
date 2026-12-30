"""Edit the signed-in user's messages through the Feishu Web Gateway."""
import base64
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


def _last_nonempty_line(text):
    lines = str(text or "").rstrip().splitlines()
    while lines and not lines[-1].strip():
        lines.pop()
    if not lines:
        return ""
    return lines[-1].strip()


def _in_fenced_code_block(lines):
    """Report whether the last line in lines sits inside an open fenced code block."""
    fence = None
    for line in lines[:-1]:
        stripped = line.lstrip()
        if fence is None:
            if stripped.startswith("```"):
                fence = "```"
            elif stripped.startswith("~~~"):
                fence = "~~~"
        elif stripped.startswith(fence):
            fence = None
    return fence is not None


def _original_last_line(U, raw, msg_type):
    """Read the last non-empty line of the original message, or None if unreadable."""
    from google.protobuf.message import DecodeError

    original = raw.get("content")
    if not original:
        return None
    try:
        if msg_type == U.L.entities.Message.TEXT:
            msg = U.L.entities.TextContent.FromString(original)
            raw_text = msg.text or (msg.richText.innerText if msg.HasField("richText") else "")
            return _last_nonempty_line(raw_text)
        post = U.L.entities.PostContent.FromString(original)
        raw_text = (post.richText.innerText if post.HasField("richText") else "") or post.text
        return _last_nonempty_line(raw_text)
    except DecodeError:
        return None


def _strip_trailing_footer(text, footer="", recorded_footer="", original_last=None):
    """Strip at most ONE trailing footer line verbatim (no regex / format guessing).

    Strips ONLY when:
    - The last non-empty line of text is not a quote (`>`) and not in a code block, AND
    - Either:
      1. `recorded_footer` (from send history) is non-empty and equals that line verbatim, OR
      2. Original message was readable (`original_last is not None`), `original_last == footer`,
         and that line equals `footer` verbatim.
    In all other cases, leave user text completely untouched.
    """
    lines = str(text or "").rstrip().splitlines()
    while lines and not lines[-1].strip():
        lines.pop()
    if not lines:
        return ""
    raw_last = lines[-1]
    if raw_last.lstrip().startswith(">") or _in_fenced_code_block(lines):
        return "\n".join(lines).rstrip()
    last_line = raw_last.strip()

    recorded = str(recorded_footer or "").strip()
    new_footer = str(footer or "").strip()
    should_strip = False
    if recorded and last_line == recorded:
        should_strip = True
    elif original_last is not None and new_footer and original_last == new_footer and last_line == new_footer:
        should_strip = True

    if should_strip:
        lines.pop()
        while lines and not lines[-1].strip():
            lines.pop()
    return "\n".join(lines).rstrip()


def _content(U, raw, request, text, footer, emojis, *,
             footer_prefix="", recorded_footer="", rainbow_footer=False):
    from google.protobuf.message import DecodeError

    original_last = _original_last_line(U, raw, request.type)
    if footer:
        text = _strip_trailing_footer(
            text, footer=footer, recorded_footer=recorded_footer, original_last=original_last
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


def edit(adapter, chat, mid, text, footer, *, footer_prefix="", recorded_footer=""):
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
