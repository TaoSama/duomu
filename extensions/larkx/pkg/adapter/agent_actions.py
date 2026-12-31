"""Agent-facing larkx chat and document actions.

Entry for the host's ``connector.actions.do`` frame:
``execute(ext, name, args, request_id) -> {"text", "items", "files"}`` mirroring
extproto.ActionResult; the result is JSON safe. Sends go through ``ext.send``
with request_id as the durable ref and an AI footer enabled by default. Reads
reuse the signed-in backend. Documents use ``DocumentInbox.action``.
"""
import base64
import binascii
import hashlib
import json
import logging
import mimetypes
import os
import re
import stat
import tempfile

import peer
import actions
import doc_comments
import lark_edit

AI_FOOTER = "🤖 AI 代答，仅供参考"
DOWNLOAD_DIR = "downloads"
log = logging.getLogger("larkx")
REPLY_MODES = ("quote", "comment", "create_topic", "publish")
SPLIT_RE = re.compile(r"[\r\n,，]+")
CONTROL_RE = re.compile(r"[\x00-\x1f\x7f]")
NAME_MOST = 120
MIME_EXT = {"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif",
            "image/webp": ".webp", "application/pdf": ".pdf", "text/plain": ".txt",
            "video/mp4": ".mp4", "audio/mpeg": ".mp3"}

def _as_args(args):
    if args is None:
        return {}
    if not isinstance(args, dict):
        raise ValueError("动作参数必须是 JSON 对象")
    return args

def _text(args, key):
    value = args.get(key)
    return "" if value is None else (value.strip() if isinstance(value, str) else str(value).strip())

def _require(args, key, label=None):
    value = _text(args, key)
    if not value:
        raise ValueError("%s 不能为空" % (label or key))
    return value

def _bool(args, key, required=False, default=False):
    if key not in args or args[key] is None:
        if required:
            raise ValueError("%s 不能为空" % key)
        return default
    value = args[key]
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)) and value in (0, 1):
        return bool(value)
    token = str(value).strip().lower()
    if token in ("true", "1", "yes", "y", "是"):
        return True
    if token in ("false", "0", "no", "n", "否"):
        return False
    raise ValueError("%s 必须是布尔值" % key)

def _nonneg_int(value, label):
    if isinstance(value, bool):
        raise ValueError("%s 必须是整数" % label)
    try:
        number = int(value)
    except (TypeError, ValueError) as exc:
        raise ValueError("%s 必须是非负整数" % label) from exc
    if number < 0:
        raise ValueError("%s 不能为负数" % label)
    return number

def _split_tokens(value):
    """Newline/comma separated ids; order preserved and de-duplicated."""
    raw = [str(v) for v in value] if isinstance(value, (list, tuple)) else SPLIT_RE.split(str(value or ""))
    out = []
    for item in (x.strip() for x in raw):
        if item and item not in out:
            out.append(item)
    return out

def _split_paths(value):
    """Absolute local paths, one per line (commas are legal in filenames)."""
    raw = [str(v) for v in value] if isinstance(value, (list, tuple)) else str(value or "").splitlines()
    paths = []
    for item in (x.strip() for x in raw):
        if item and item not in paths:
            paths.append(item)
    if not paths:
        raise ValueError("paths 不能为空")
    return paths

def _json_default(value):
    if isinstance(value, (bytes, bytearray)):
        return base64.b64encode(bytes(value)).decode("ascii")
    if isinstance(value, (set, frozenset)):
        return sorted(value, key=str)
    return str(value)

def _safe(value):
    return json.loads(json.dumps(value, ensure_ascii=False, default=_json_default))

def _result(text, items=None, files=None):
    out = {"text": text or ""}
    if items is not None:
        out["items"] = [_safe(item) for item in items]
    if files:
        out["files"] = [_safe(item) for item in files]
    return out

def _clip(text, limit=200):
    flat = re.sub(r"\s+", " ", str(text or "")).strip()
    return flat if len(flat) <= limit else flat[:limit - 1] + "…"

def _image_limits():
    from lark_images import IMAGE_MOST, BATCH_MOST
    return int(IMAGE_MOST), int(BATCH_MOST)

def _file_limit():
    from lark_files import FILE_MOST
    return int(FILE_MOST)

def _validate_local_path(path):
    if not os.path.isabs(path):
        raise ValueError("文件路径必须是扩展所在机器上的绝对路径：%s" % path)
    try:
        st = os.stat(path)
    except OSError as exc:
        raise ValueError("文件不存在或无法读取：%s" % path) from exc
    if not stat.S_ISREG(st.st_mode):
        raise ValueError("不是常规文件：%s" % path)
    if st.st_size <= 0:
        raise ValueError("文件为空：%s" % path)
    return st.st_size

def _digest_line(digest, path):
    return "%s %s" % (digest.hexdigest(), path)

def _read_blobs(paths, kind, digests=None):
    """Read each file once. With digests, what _file_digests said of the same
    paths, the very bytes returned are checked, so no other content can go out."""
    expected = None if digests is None else digests.split("\n")
    if expected is not None and len(expected) != len(paths):
        raise ValueError(FILES_CHANGED)
    per_most, total_most = _image_limits() if kind == "images" else (_file_limit(), None)
    unit = "图片" if kind == "images" else "文件"
    blobs, total = [], 0
    for i, path in enumerate(paths):
        size = _validate_local_path(path)
        if size > per_most:
            raise ValueError("单个%s不能超过 %d MiB：%s" % (unit, per_most >> 20, os.path.basename(path)))
        total += size
        if total_most is not None and total > total_most:
            raise ValueError("一次发送的%s合计不能超过 %d MiB" % (unit, total_most >> 20))
        try:
            with open(path, "rb") as handle:
                content = handle.read()
        except OSError as exc:
            raise ValueError("文件无法读取：%s" % path) from exc
        if expected is not None and _digest_line(hashlib.sha256(content), path) != expected[i]:
            raise ValueError(FILES_CHANGED)
        blobs.append({"name": os.path.basename(path), "mime": mimetypes.guess_type(path)[0] or "",
                      "data": base64.b64encode(content).decode("ascii")})
    return blobs

def _file_digests(args):
    """For the host: fingerprints of the files a send names, in order."""
    lines = []
    for path in _split_paths(args.get("paths")):
        _validate_local_path(path)
        digest = hashlib.sha256()
        try:
            with open(path, "rb") as handle:
                for chunk in iter(lambda: handle.read(1 << 20), b""):
                    digest.update(chunk)
        except OSError as exc:
            raise ValueError("文件无法读取：%s" % path) from exc
        lines.append(_digest_line(digest, path))
    return _result("\n".join(lines))

def _mime_ext(mime):
    mime = str(mime or "").split(";")[0].strip().lower()
    return MIME_EXT.get(mime) or mimetypes.guess_extension(mime) or ".bin"

def _safe_download_name(name, mid, key, mime):
    if name:
        base = CONTROL_RE.sub("_", os.path.basename(str(name).replace("\\", "/"))).strip(" .")
        if base not in ("", ".", ".."):
            stem, dot, ext = base.rpartition(".")
            if not dot or len(ext) >= NAME_MOST:
                return base[:NAME_MOST]
            return stem[:NAME_MOST - len(ext) - 1] + "." + ext
    safe_mid = re.sub(r"[^A-Za-z0-9_-]", "", str(mid))[-20:] or "message"
    safe_key = re.sub(r"[^A-Za-z0-9_-]", "", str(key))[:24] or "media"
    return "media-%s-%s%s" % (safe_mid, safe_key, _mime_ext(mime))

def _atomic_write_0600(path, content):
    fd, tmp = tempfile.mkstemp(prefix=".duomu-tmp-", dir=os.path.dirname(path))
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(content)
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(tmp, 0o600)  # mkstemp already 0600; state it explicitly
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError as cleanup_error:
            log.warning("could not remove temporary download: %s", cleanup_error)
        raise

def _download_media(ext, args, rid):
    backend = ext._backend()
    chat, mid, key = (_require(args, k) for k in ("chat", "message_id", "key"))
    media = backend.history.media(chat, mid, key) or {}
    try:
        content = base64.b64decode(media.get("data") or "", validate=True)
    except (binascii.Error, ValueError) as exc:
        raise ValueError("飞书返回的附件内容无法解码") from exc
    data_dir = os.path.abspath(ext.data or ".")
    directory = os.path.abspath(os.path.join(data_dir, DOWNLOAD_DIR))
    if os.path.commonpath((data_dir, directory)) != data_dir:
        raise ValueError("下载目录越界")
    os.makedirs(directory, mode=0o700, exist_ok=True)
    name = _safe_download_name(_text(args, "name"), mid, key, media.get("mime"))
    path = os.path.abspath(os.path.join(directory, name))
    if os.path.commonpath((directory, path)) != directory:
        raise ValueError("附件文件名不合法")
    _atomic_write_0600(path, content)
    mime = str(media.get("mime") or "application/octet-stream").split(";")[0]
    return _result("已保存附件 %s（%d 字节）到扩展所在机器" % (name, len(content)),
                   items=[{"name": name, "size": len(content), "mime": mime, "path": path}],
                   files=[{"path": path, "mime": mime}])

def _ai_footer(args, footer=None):
    if not _bool(args, "ai_footer", default=True):
        return ""
    if footer is not None:
        custom = str(footer).strip()
        if custom:
            return custom
    return AI_FOOTER

def _send_params(args, request_id, footer=None):
    chat = _require(args, "chat")
    mode = _text(args, "reply_mode")
    if mode and mode not in REPLY_MODES:
        raise ValueError("无效的 reply_mode：%s" % mode)
    params = {"ref": request_id, "chat": chat, "footer": _ai_footer(args, footer)}
    if _text(args, "reply_to"):
        params["reply_to"] = _text(args, "reply_to")
    if mode:
        params["reply_mode"] = mode
    return chat, params

def _send_message(ext, args, request_id, footer=None, badge_app=""):
    chat, params = _send_params(args, request_id, footer=footer)
    if badge_app:
        params["badge_app"] = badge_app
    params["text"] = _require(args, "text")
    result = ext.send(params) or {}
    mid = str(result.get("message_id") or "")
    return _result("已发送到会话 %s%s" % (chat, ("（消息 %s）" % mid) if mid else ""), items=[result])

def _send_media(ext, args, request_id, kind, footer=None, digests=None):
    chat, params = _send_params(args, request_id, footer=footer)
    blobs = _read_blobs(_split_paths(args.get("paths")), kind, digests)
    # Media-only sends keep the rendered AI footer in the body; ext.send dedups
    # it against params["footer"] so the mark is rendered once.
    params["text"] = _text(args, "text") or params["footer"]
    params["images" if kind == "images" else "files"] = blobs
    result = ext.send(params) or {}
    mid = str(result.get("message_id") or "")
    noun = "图片" if kind == "images" else "文件"
    return _result("已发送 %d 个%s到会话 %s%s" % (len(blobs), noun, chat, ("（消息 %s）" % mid) if mid else ""),
                   items=[result])

def _edit_message(ext, args, rid, footer=None, footer_prefix=None, recorded_footer=None):
    chat, mid, text = (_require(args, key) for key in ("chat", "message_id", "text"))
    lark_edit.edit(
        ext._backend(), chat, mid, text, _ai_footer(args, footer),
        footer_prefix=footer_prefix or "",
        recorded_footer=recorded_footer or "",
    )
    return _result("已编辑消息 %s" % mid, items=[{"message_id": mid}])

def _native_action(backend, payload, ok_text):
    return _result(ok_text, items=[backend.inbox_lark_action(payload) or {}])

def _recall_message(ext, args, rid):
    b = ext._backend()
    chat, mid = _require(args, "chat"), _require(args, "message_id")
    return _native_action(b, {"action": "recall", "chat_id": chat, "message_id": mid},
                          "已撤回消息 %s" % mid)

def _react_message(ext, args, rid):
    b = ext._backend()
    chat, mid, key = _require(args, "chat"), _require(args, "message_id"), _require(args, "key")
    active = _bool(args, "active", required=True)
    return _native_action(b, {"action": "reaction", "chat_id": chat, "message_id": mid,
                              "key": key, "active": active}, "已%s表情回应 %s" % ("添加" if active else "取消", key))

def _forward_message(ext, args, rid):
    b = ext._backend()
    chat, mid, target = _require(args, "chat"), _require(args, "message_id"), _require(args, "target")
    return _native_action(b, {"action": "forward", "chat_id": chat, "message_id": mid, "target": target},
                          "已把消息 %s 转发到会话 %s" % (mid, target))

def _forward_topic(ext, args, rid):
    b = ext._backend()
    chat, tid, target = _require(args, "chat"), _require(args, "thread_id"), _require(args, "target")
    payload = {"action": "forward", "chat_id": chat, "thread_id": tid, "target": target}
    if _text(args, "message_id"):
        payload["message_id"] = _text(args, "message_id")
    return _native_action(b, payload, "已把话题 %s 转发到会话 %s" % (tid, target))

def _subscribe_topic(ext, args, rid):
    b = ext._backend()
    chat, tid = _require(args, "chat"), _require(args, "thread_id")
    active = _bool(args, "active", required=True)
    payload = {"action": "subscribe", "chat_id": chat, "thread_id": tid, "active": active}
    if _text(args, "message_id"):
        payload["message_id"] = _text(args, "message_id")
    return _native_action(b, payload, "已%s话题 %s 订阅" % ("订阅" if active else "取消订阅", tid))

def _mark_read(ext, args, rid):
    b = ext._backend()
    chats = _split_tokens(_require(args, "chats"))
    raw_max = args.get("max_unread")
    if raw_max is None or raw_max == "":
        max_unread = {}
    else:
        max_unread = {chat: _nonneg_int(raw_max, "max_unread") for chat in chats}
    marked, failed = b.mark_read(chats, max_unread)
    text = "已把 %d 个会话标为已读" % len(marked)
    if failed:
        text += "；%d 个失败：%s" % (len(failed), "、".join(sorted(failed)))
    return _result(text, items=[{"marked": marked, "failed": failed}])

def _message_readers(ext, args, rid):
    b = ext._backend()
    chat, mid = _require(args, "chat"), _require(args, "message_id")
    payload = b.inbox_lark_action({"action": "readers", "chat_id": chat, "message_id": mid}) or {}
    readers = payload.get("group_readers") or {}
    return _result("消息 %s 已读 %d 人、未读 %d 人" % (
        mid, len(readers.get("read") or []), len(readers.get("unread") or [])), items=[payload])

def _urgent_message(ext, args, rid):
    b = ext._backend()
    chat, mid = _require(args, "chat"), _require(args, "message_id")
    utype = (_text(args, "type") or "app").lower()
    if utype not in ("app", "sms", "phone"):
        raise ValueError("type 必须是 app、sms 或 phone")
    if utype in ("sms", "phone") and not _bool(args, "confirm_disturb", default=False):
        raise ValueError("短信或电话加急会强打扰对方并消耗企业加急额度，确认发送请显式传 confirm_disturb=true")
    raw_users = _text(args, "users")
    uids = []
    if raw_users:
        lower = raw_users.lower()
        if lower in ("at", "unread"):
            targets_res = b.inbox_lark_action({"action": "urgent_targets", "chat_id": chat, "message_id": mid}) or {}
            info = targets_res.get("urgent_targets") or {}
            if lower == "unread" and not info.get("read_state_known"):
                raise ValueError("暂时无法获取该消息的已读回执，请明确指定加急接收人 ID")
            if utype in ("sms", "phone") and info.get("restrictions_unknown"):
                raise peer.Error("restrictions_unavailable", "暂时无法校验短信/电话加急限制，已阻止发送强打扰")
            if info.get("kind") == "dm":
                peer_obj = info.get("peer") or {}
                if not peer_obj.get("id"):
                    raise ValueError("暂时无法识别私聊接收人")
                if lower == "at" and not peer_obj.get("mentioned"):
                    raise ValueError("私聊消息未 @ 对方，请省略 users 直接加急私聊对方")
                if lower == "unread" and peer_obj.get("unread") is not True:
                    raise ValueError("私聊对方已读该消息，没有未读可加急成员")
                if utype in ("sms", "phone") and not peer_obj.get("sms_phone", True):
                    raise ValueError("私聊对方当前不支持%s加急" % ("短信" if utype == "sms" else "电话"))
                uids = [str(peer_obj["id"])]
            else:
                members = info.get("members") or []
                picked = [m for m in members if (m.get("mentioned") if lower == "at" else m.get("unread") is True)]
                if utype in ("sms", "phone"):
                    picked = [m for m in picked if m.get("sms_phone", True)]
                uids = [str(m["id"]) for m in picked if m.get("id")]
            if not uids:
                label = "被 @" if lower == "at" else "未读"
                raise ValueError("没有符合条件的%s可加急成员" % label)
        else:
            uids = _split_tokens(raw_users)
    if len(uids) > 200:
        raise ValueError("单次加急最多选择 200 人，当前已选 %d 人，请缩小范围" % len(uids))
    payload = b.inbox_lark_action({
        "action": "urgent", "chat_id": chat, "message_id": mid,
        "urgent_type": utype, "user_ids": uids,
    }) or {}
    urgent = payload.get("urgent") or {}
    confirmed = urgent.get("chatter_ids") or []
    skipped = urgent.get("skipped_ids") or []
    unconfirmed = urgent.get("unconfirmed_ids") or []
    noun = {"app": "应用内", "sms": "短信", "phone": "电话"}[utype]
    text = "已对消息 %s 发起%s加急（确认 %d 人）" % (mid, noun, len(confirmed))
    if skipped:
        text += "；跳过 %d 人" % len(skipped)
    if unconfirmed:
        text += "；未确认 %d 人" % len(unconfirmed)
    return _result(text, items=[payload])

def _list_chat_members(ext, args, rid):
    b = ext._backend()
    chat = _require(args, "chat")
    query = _text(args, "query")
    raw_limit = args.get("limit")
    limit = 50 if raw_limit in (None, "") else _nonneg_int(raw_limit, "limit")
    if limit == 0 or limit > 200:
        limit = min(max(limit, 50), 200)
    payload = b.inbox_lark_action({"action": "members", "chat_id": chat, "query": query, "limit": limit}) or {}
    members = payload.get("members") or []
    total = payload.get("total", len(members))
    can_at_all = bool(payload.get("can_at_all"))
    text = "群 %s 返回 %d 名成员（共 %d 人%s）" % (
        chat, len(members), total, "，支持 @所有人" if can_at_all else "")
    preview = "、".join("%s(%s)" % (m.get("name") or "", m.get("id") or "") for m in members[:5] if m.get("id"))
    if preview:
        text += "：" + preview + (" 等" if len(members) > 5 else "")
    return _result(text, items=[payload])

def _search_users(ext, args, rid):
    b = ext._backend()
    query = _require(args, "query")
    raw_limit = args.get("limit")
    limit = 10 if raw_limit in (None, "") else _nonneg_int(raw_limit, "limit")
    if limit == 0:
        limit = 10
    elif limit > 20:
        limit = 20
    payload = b.inbox_lark_action({"action": "search_users", "query": query, "limit": limit}) or {}
    users = payload.get("users") or []
    total = max(len(users), int(payload.get("total") or 0))
    partial_failure = bool(payload.get("partial_failure"))
    truncated = bool(payload.get("truncated") or payload.get("has_more") or total > len(users))
    incomplete = bool(payload.get("incomplete") or truncated or partial_failure)
    reasons = []
    if truncated:
        reasons.append("存在更多匹配或结果被截断")
    if partial_failure:
        reasons.append("部分搜索失败")
    if not users:
        if incomplete:
            return _result("搜索「%s」结果不全（%s），未返回可用候选，禁止据此判定无匹配" % (
                query, "、".join(reasons) or "结果不完整"), items=[payload])
        return _result("未找到匹配「%s」的飞书用户" % query, items=[payload])
    text = "搜索「%s」找到 %d 名飞书用户（返回 %d 人）" % (query, total, len(users))
    preview = "、".join("%s(%s)" % (u.get("name") or "", u.get("id") or "") for u in users[:5] if u.get("id"))
    if preview:
        text += "：" + preview + (" 等" if len(users) > 5 else "")
    if incomplete:
        text += "；注意：结果不全（%s），禁止据此判定唯一候选，请缩小关键词或先向本人确认" % (
            "、".join(reasons) or "结果不完整")
    return _result(text, items=[payload])

def _add_chat_members(ext, args, rid):
    b = ext._backend()
    chat = _require(args, "chat")
    uids = _split_tokens(_require(args, "users"))
    if not uids:
        raise ValueError("users 不能为空")
    if len(uids) > 20:
        raise ValueError("单次最多拉入 20 人，当前已选 %d 人，请分批操作" % len(uids))
    for uid in uids:
        if not (uid.isascii() and uid.isdecimal() and uid != "0" and len(uid) <= 20):
            raise ValueError("users 必须为纯数字 user_id（勿填 ou_）：%s" % uid)
    payload = b.inbox_lark_action({"action": "add_members", "chat_id": chat, "user_ids": uids}) or {}
    added = payload.get("added")
    if not isinstance(added, dict) or ("added_ids" not in added and "unconfirmed_ids" not in added):
        raise peer.Error("uncertain", "未收到拉人进群回执，部分或全部成员可能已加入群聊，请到飞书确认")
    confirmed_ids = [str(uid) for uid in (added.get("added_ids") or []) if str(uid)]
    unconfirmed_ids = [str(uid) for uid in (added.get("unconfirmed_ids") or []) if str(uid)]
    name_map = {
        str(r.get("id")): str(r.get("name") or "")
        for r in (added.get("results") or [])
        if isinstance(r, dict) and r.get("id")
    }
    def fmt(ids):
        parts = ["%s(%s)" % (name_map[uid], uid) if name_map.get(uid) else uid for uid in ids[:5]]
        return "、".join(parts) + (" 等" if len(ids) > 5 else "")
    if confirmed_ids and not unconfirmed_ids:
        text = "已确认 %d 名成员进入群 %s（%s）" % (len(confirmed_ids), chat, fmt(confirmed_ids))
    elif confirmed_ids and unconfirmed_ids:
        text = "群 %s 已确认入群 %d 人（%s）；未确认入群 %d 人（%s），请到飞书核对" % (
            chat, len(confirmed_ids), fmt(confirmed_ids), len(unconfirmed_ids), fmt(unconfirmed_ids))
    elif unconfirmed_ids:
        text = "群 %s 未确认任何目标成员入群（未确认 %d 人：%s），请到飞书核对" % (
            chat, len(unconfirmed_ids), fmt(unconfirmed_ids))
    else:
        raise peer.Error("uncertain", "未收到拉人进群回执，部分或全部成员可能已加入群聊，请到飞书确认")
    return _result(text, items=[payload])

def _list_emojis(ext, args, rid):
    catalog = ext._backend().emoji_picker() or {}
    emojis = catalog.get("emoji") or []
    return _result("可用表情 %d 个，最近常用 %d 个" % (
        len(emojis), len(catalog.get("recent_emoji") or [])), items=[catalog])

def _card_action(ext, args, rid):
    b = ext._backend()
    chat, mid, action_id = _require(args, "chat"), _require(args, "message_id"), _require(args, "action_id")
    params = args.get("params")
    if isinstance(params, str):
        try:
            params = json.loads(params) if params.strip() else {}
        except ValueError as exc:
            raise ValueError("params 不是合法的 JSON 对象：%s" % exc) from exc
    if params is None:
        params = {}
    if not isinstance(params, dict):
        raise ValueError("params 必须是 JSON 对象")
    payload = b.inbox_action({"chat_id": chat, "message_id": mid, "action_id": action_id,
                              "value": _text(args, "value"), "params": params}) or {}
    return _result("卡片操作已执行", items=[payload])

def _calendar_rsvp(ext, args, rid):
    b = ext._backend()
    chat, mid = _require(args, "chat"), _require(args, "message_id")
    response = _require(args, "response").lower()
    if response not in actions.CAL_REPLY:
        raise ValueError("response 必须是 accept、decline 或 tentative")
    payload = b.inbox_action({"chat_id": chat, "message_id": mid, "action_id": "cal:rsvp",
                               "kind": "calendar", "value": response}) or {}
    return _result("已回复日程 %s" % response, items=[payload])

def _get_chat(ext, args, rid):
    b = ext._backend()
    chat = _require(args, "chat")
    known = b.chats_now([chat]) or {}
    raw = known.get(chat)
    unread = (b.unread([chat], known=known) or {}).get(chat) or {}
    if raw is None and not unread:
        raise ValueError("飞书里没有这个会话或当前账号无权查看")
    name = unread.get("name") or (raw or {}).get("name") or ""
    count = unread.get("unread")
    text = "会话 %s%s" % (chat, ("（%s）" % name) if name else "")
    if count is not None:
        text += "，未读 %s" % count
    return _result(text, items=[{"chat": chat, "info": raw or {}, "unread": unread}])

def _strip_recalled_original(obj):
    """Remove cached recalled originals (view.original) from agent action payloads."""
    if isinstance(obj, list):
        return [_strip_recalled_original(item) for item in obj]
    if not isinstance(obj, dict):
        return obj
    out = {}
    for k, v in obj.items():
        if k == "view" and isinstance(v, dict):
            view_copy = {vk: _strip_recalled_original(vv) for vk, vv in v.items() if vk != "original"}
            out[k] = view_copy
        else:
            out[k] = _strip_recalled_original(v)
    return out


def _read_messages(ext, args, rid):
    b = ext._backend()
    chat = _require(args, "chat")
    before = _text(args, "before")
    payload = _strip_recalled_original(b.inbox_recent(chat, before) or {})
    messages = payload.get("messages") or []
    text = "会话 %s 最近 %d 条消息" % (chat, len(messages))
    if before:
        text += "（向更早翻页：before=%s）" % before
    preview = "；".join(_clip(m.get("text") or m.get("preview"), 60) for m in messages[:3])
    if preview:
        text += "：" + preview
    return _result(text, items=[payload])

def _read_message(ext, args, rid):
    b = ext._backend()
    chat, mid = _require(args, "chat"), _require(args, "message_id")
    raw = actions._pull_message(b, chat, mid)
    if raw.get("isRemoved") or raw.get("isNoTraceRemoved"):
        raise peer.Error("message_recalled", "该消息已撤回或移除")
    messages = b.history.render_rows(chat, [raw])
    if not messages:
        raise ValueError("找不到可读取的消息")
    message = _strip_recalled_original(messages[0])
    if (message.get("view") or {}).get("kind") == "recalled":
        raise peer.Error("message_recalled", "该消息已撤回或移除")
    sender = message.get("sender_name") or message.get("sender") or ""
    return _result("%s：%s" % (sender, _clip(message.get("text") or message.get("preview"), 500)), items=[message])

def _read_topic(ext, args, rid):
    b = ext._backend()
    chat = _require(args, "chat")
    tid, mid = _text(args, "thread_id"), _text(args, "message_id")
    if not tid and not mid:
        raise ValueError("thread_id 和 message_id 至少提供一个")
    payload = _strip_recalled_original(b.inbox_lark_action({"action": "topic", "chat_id": chat,
                                                            "thread_id": tid, "message_id": mid}) or {})
    return _result("话题 %s 读取到 %d 条消息" % (tid or mid, len(payload.get("messages") or [])), items=[payload])

def _documents(ext):
    if getattr(ext, "documents", None) is None:
        raise peer.Error("not_ready", "文档评论正在初始化")
    return ext.documents

def _doc_source(backend, args, resolve=True):
    account = _text(args, "account") or backend.personal_account()
    source = {"account": account, "token": _require(args, "token"), "feed_id": _require(args, "feed_id")}
    # The web comment layer needs feed type + document URL. Resolve them from
    # the live feed because they are not part of the agent action contract.
    if resolve:
        client = getattr(backend, "client", None)
        refresh = getattr(getattr(backend, "doc_feed", None), "refresh", None)
        if client is not None and callable(refresh):
            feed, _messages = refresh(client, source["feed_id"])
            source["type"] = _nonneg_int(feed.get("type") or 0, "feed type")
            if feed.get("url"):
                source["url"] = str(feed["url"])
    return source

def _doc_call(ext, args, action, **extra):
    backend = ext._backend()
    request = {"source": _doc_source(backend, args, resolve=True), "action": action}
    request.update(extra)
    return _documents(ext).action(backend, request) or {}

def _read_doc_comments(ext, args, rid):
    comment, cursor = _text(args, "comment"), _text(args, "cursor")
    action = "replies" if comment else "list"
    extra = {k: v for k, v in (("comment", comment), ("cursor", cursor)) if v}
    payload = _doc_call(ext, args, action, **extra)
    if action == "list":
        text = "文档评论列表 %d 条" % len(payload.get("comments") or [])
    else:
        text = "评论 %s 的回复 %d 条" % (comment, len(payload.get("replies") or payload.get("comments") or []))
    return _result(text, items=[payload])

def _draft_doc_reply(ext, args, rid):
    raise peer.Error("hub_upgrade_required", "文档评论起草已迁至 Duomu 主站，请升级 Duomu 主站后再使用")

def _reply_doc_comment(ext, args, rid, footer=None):
    comment, text = _require(args, "comment"), _require(args, "text")
    footer = _ai_footer(args, footer)
    if footer and not text.endswith(footer):
        suffix = "\n\n" + footer
        text = text[:doc_comments.MAX_REPLY_TEXT - len(suffix)].rstrip() + suffix
    payload = _doc_call(ext, args, "reply", comment=comment, text=text, ref=rid)
    return _result("已回复文档评论 %s" % comment, items=[payload])

def _set_doc_comment_status(ext, args, rid):
    comment = _require(args, "comment")
    solved = _bool(args, "solved", required=True)
    payload = _doc_call(ext, args, "resolve" if solved else "reopen", comment=comment)
    return _result("文档评论 %s 已%s" % (comment, "解决" if solved else "重开"), items=[payload])

def _mark_doc_read(ext, args, rid):
    notices = _split_tokens(_require(args, "notices"))
    payload = _doc_call(ext, args, "read_many", notices=notices)
    return _result("已同步 %d 条文档通知已读：%s" % (len(notices), payload.get("status") or "ok"), items=[payload])

HANDLERS = {
    "get_chat": _get_chat, "read_messages": _read_messages, "read_message": _read_message,
    "read_topic": _read_topic, "download_media": _download_media, "send_message": _send_message,
    "send_images": lambda e, a, r, footer=None, digests=None: _send_media(e, a, r, "images", footer, digests),
    "send_files": lambda e, a, r, footer=None, digests=None: _send_media(e, a, r, "files", footer, digests),
    "edit_message": _edit_message, "recall_message": _recall_message, "react_message": _react_message,
    "forward_message": _forward_message, "forward_topic": _forward_topic,
    "subscribe_topic": _subscribe_topic, "mark_read": _mark_read,
    "urgent_message": _urgent_message, "list_chat_members": _list_chat_members,
    "search_users": _search_users, "add_chat_members": _add_chat_members,
    "message_readers": _message_readers, "list_emojis": _list_emojis,
    "card_action": _card_action, "calendar_rsvp": _calendar_rsvp,
    "read_doc_comments": _read_doc_comments, "draft_doc_reply": _draft_doc_reply,
    "reply_doc_comment": _reply_doc_comment, "set_doc_comment_status": _set_doc_comment_status,
    "mark_doc_read": _mark_doc_read,
}

FILES_CHANGED = "文件内容在确认之后变了"
MEDIA_SENDS = ("send_images", "send_files")
DOC_WRITES = ("reply_doc_comment", "set_doc_comment_status")

def _run_confirmed(ext, call, rid, footer, footer_prefix, badge_app=""):
    """For the host: run an action the account's owner approved, as that account
    and with the files it was approved with. not_connected and account_changed
    mean nothing was done; past these checks errors are the action's own. A
    version without this answers unknown_action, so the host knows it cannot check."""
    name, args, account = _require(call, "action"), _as_args(call.get("args")), _require(call, "account")
    with ext.account_kept():
        try:
            backend = ext._backend()
            if name in DOC_WRITES:
                _documents(ext)
        except peer.Error as exc:
            raise peer.Error("not_connected", exc.message) from exc
        if backend.personal_account() != account:
            raise peer.Error("account_changed", "飞书本人账号已变更")
        if name in MEDIA_SENDS:
            return HANDLERS[name](ext, args, rid, footer=footer, digests=_require(call, "digests"))
        return execute(ext, name, args, rid, footer=footer, footer_prefix=footer_prefix, badge_app=badge_app)

FOOTER_ACTIONS = frozenset(("send_message", "send_images", "send_files", "edit_message", "reply_doc_comment"))

def execute(ext, name, args, request_id, footer=None, footer_prefix=None, recorded_footer=None, badge_app=""):
    """Run one action; ValueError/JSON problems become invalid_params.

    peer.Error is preserved (uncertain/not_signed_in/media errors...); other
    unexpected exceptions propagate to the peer frame layer.
    """
    try:
        action = str(name or "")
        if action == "file_digests":  # not in the manifest: agents cannot call it
            return _file_digests(_as_args(args))
        if action == "run_confirmed":  # nor this
            return _run_confirmed(ext, _as_args(args), str(request_id or ""), footer, footer_prefix, badge_app)
        handler = HANDLERS.get(action)
        if handler is None:
            raise peer.Error("unknown_action", "未知的飞书动作：%s" % name)
        parsed = _as_args(args)
        rid = str(request_id or "")
        if action == "edit_message":
            return handler(ext, parsed, rid, footer=footer, footer_prefix=footer_prefix,
                           recorded_footer=recorded_footer)
        if action == "send_message":
            return handler(ext, parsed, rid, footer=footer, badge_app=badge_app)
        if action in FOOTER_ACTIONS:
            return handler(ext, parsed, rid, footer=footer)
        return handler(ext, parsed, rid)
    except peer.Error:
        raise
    except (ValueError, binascii.Error) as exc:
        raise peer.Error("invalid_params", str(exc) or "参数无效") from exc
