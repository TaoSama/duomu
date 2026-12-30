"""A Feishu with made-up people and no network, for tests (DUOMU_LARKX_FAKE=1).

It builds each post with the real proto, so a test sees what would be sent.
"""
import copy
import json
import os
import threading
import time

import inbox_example
import lark
import peer
import richtext

ME = "u_me"
ACCOUNT = "示例账号"
GROUP = "c_group"
TOPICS = "c_topics"
DM = "c_dm"
DM_NAME = "示例联系人"
DM_QUESTION = "周五的会改到几点？"
CHAT_NAMES = {DM: DM_NAME, "c_group": "示例群", TOPICS: "示例话题群"}
EMOJI = dict(THUMBSUP="👍", HEART="❤️", LAUGH="😂", THANKS="🙏", EYES="👀", PARTY="🎉", OK="👌",
             CLAP="👏", MUSCLE="💪", FIRE="🔥", SMILE="🙂", CRY="😭", STAR="⭐", ROCKET="🚀")



class Fake:
    def __init__(self, U, region, on_save):
        self.U = U
        self.on_save = on_save
        self.polls = 0
        self.signed_in = False
        self.posts = []
        self.wake = threading.Event()
        self.trigger = ""
        self.ignored = False
        self.marked = set()
        self.history = self
        self.lock = threading.RLock()
        self.inbox = list(inbox_example.messages(U))
        now = int(time.time())
        self.inbox.extend([
            self._message(DM, "m1", DM_QUESTION, chat_kind="dm",
                          sender="u_a", sender_name=DM_NAME, at=lark.history.message_at({"create_time": now - 180})),
            self._message(DM, "9201", "改到下午三点，我更新一下日程。", chat_kind="dm",
                          owner=True, sender=ME, sender_name=ACCOUNT, at=lark.history.message_at({"create_time": now - 120}),
                          reply_quote={"message_id": "m1", "sender_name": DM_NAME, "summary": DM_QUESTION}),
            self._message(DM, "9202", "会议链接稍后发给你。", chat_kind="dm",
                          owner=True, sender=ME, sender_name=ACCOUNT, can_urgent=True,
                          at=lark.history.message_at({"create_time": now - 60})),

            self._message("c_group", "m2", "@示例账号 大家好"),
            self._message("c_group", "9001", "今天优先回归弱网切换、识别纠错和蓝牙连接。请把复测结果补到同一条记录里。",
                          reactions=[{"key": "THUMBSUP", "count": 2, "names": ["林同学", "陈同学"], "mine": False},
                                     {"key": "HEART", "count": 3, "mine": False}]),
            self._message("c_group", "9002", "测试：请撤回这条消息",
                          owner=True, sender=ME, sender_name=ACCOUNT, can_recall=True, can_urgent=True,
                          at_user_ids=["700101", "700102"]),
            self._message(TOPICS, "9101", "已汇总本轮联测问题。弱网切换和蓝牙连接优先复测。",
                          view={"kind": "post", "title": "周末联测进展", "nodes": [{"kind": "text", "text": "已汇总本轮联测问题。弱网切换和蓝牙连接优先复测。"}]},
                          thread_id="9101", root_id="9101", reply_count=1, subscribed=False,
                          reactions=[{"key": "THUMBSUP", "count": 3, "mine": False}]),
            self._message(TOPICS, "9102", "下周补齐远程设备回归用例。",
                          view={"kind": "post", "title": "周一回归安排", "nodes": [{"kind": "text", "text": "下周补齐远程设备回归用例。"}]},
                          thread_id="9102", root_id="9102", subscribed=False),
            self._message(TOPICS, "9111", "我来补充车载设备的记录。", thread_id="9101", root_id="9101"),
        ])

    def _message(self, chat, mid, text, **fields):
        return {"id": mid, "chat_id": chat, "chat_kind": "group", "chat": CHAT_NAMES.get(chat, chat),
                "sender": "u_b", "sender_name": "示例同事", "owner": False,
                "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "text": text, **fields}

    def _find(self, chat, mid):
        msg = next((m for m in self.inbox if m["chat_id"] == chat and m["id"] == mid), None)
        if msg is None:
            raise lark.NotSent("找不到这个会话里的消息")
        return msg


    def restore(self, saved):
        if saved and saved.get("unreachable_once") and not getattr(self, "_tried", False):
            self._tried = True  # Feishu slow to answer the first time, as after a restart
            raise lark.Unreachable("Read timed out")
        if not saved or saved.get("cookies", {}).get("session") != "example":
            raise lark.Expired("会话已被服务端注销")
        self.signed_in = True
        return ACCOUNT

    def login_begin(self):
        self.polls = 0
        return json.dumps({"qrlogin": {"token": "example"}})

    def login_poll(self):
        self.polls += 1
        return lark.QR_DONE if self.polls >= 2 else lark.QR_SCANNED

    def login_finish(self):
        saved = {"region": "feishu", "cookies": {"session": "example"}, "user_id": ME}
        self.on_save(saved)
        return self.restore(saved)

    def logout(self):
        self.signed_in = False
        self.wake.set()

    def stop(self):
        self.wake.set()

    def listen(self, on_message, on_link, stop):
        on_link("up")
        now = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        for m in (
            self._find(DM, "m1"),
            {"id": "m2", "chat_id": "c_group", "chat": "示例群", "chat_kind": "group", "sender": "u_b",
             "sender_name": "示例同事", "owner": False, "text": "@示例账号 大家好", "at_me": True, "at": now},
            {"id": "m3", "chat_id": "c_self", "chat": ACCOUNT, "chat_kind": "self", "sender": ME,
             "sender_name": ACCOUNT, "owner": True, "text": "/ai 今天有什么会", "at": now},
        ):
            if m["owner"] and not self.ignored and lark.is_request(m["text"], self.trigger):
                self.mark_working(m["id"])
            on_message(m)
        for m in self.inbox:
            if m["id"] in (inbox_example.CARD_ID, "8006", "9101"):
                on_message(m)
        while not stop.is_set() and self.signed_in:
            self.wake.wait(1)

    def recent(self, chat):
        with self.lock:
            return copy.deepcopy([m for m in self.inbox if m["chat_id"] == chat])

    def emoji_picker(self):
        return {"emoji": [{"key": k, "label": v} for k, v in EMOJI.items()],
                "recent_emoji": list(EMOJI)[:6]}

    def inbox_recent(self, chat, before="", lang=""):
        messages = self.recent(chat)
        history = {}
        if chat == DM:
            history = {"peer_reads": {"9201": True, "9202": False}}
        elif chat == GROUP and any(m["id"] == "9002" and (m.get("view") or {}).get("kind") != "recalled" for m in messages):
            history = {"group_reads": {"9002": {"read": 1, "unread": 1}}}
        return {"messages": messages, **({"history": history} if history else {}),
                "lark": {"topic_mode": chat == TOPICS, **self.emoji_picker()}}

    def inbox_lark_action(self, params):
        chat, mid = params["chat_id"], params.get("message_id")
        action, thread = params["action"], params.get("thread_id")
        with self.lock:
            if action == "recall_status":
                msg = next((m for m in self.inbox if m["chat_id"] == chat and m["id"] == mid), None)
                if not msg or (msg.get("view") or {}).get("kind") == "recalled":
                    return {"recall_status": "recalled"}
                return {"recall_status": "present"}
            msg = self._find(chat, mid) if mid else None
            root = self._find(chat, thread) if thread else None
            if root is not None and (root.get("thread_id") != thread or
                                     (msg is not None and msg.get("thread_id") != thread)):
                raise lark.NotSent("话题和消息不匹配")
            if action == "members":
                if chat not in (GROUP, TOPICS):
                    raise lark.NotSent("私聊不支持群成员列表")
                roster = [
                    {"id": "700101", "name": "林同学", "pinyin": "lintongxue ltx", "avatar": "https://s1-imfile.feishucdn.com/example.png", "recent": True, "sms_phone": True},
                    {"id": "700102", "name": "陈同学", "pinyin": "chentongxue ctx", "avatar": "http://example.invalid/avatar.png", "recent": True, "sms_phone": True},
                    {"id": "700103", "name": "周同学", "pinyin": "zhoutongxue ztx", "sms_phone": False, "sms_phone_reason": "setting_off"},
                ]
                q = str(params.get("query") or "").strip().lower()
                if q:
                    roster = [m for m in roster if q in m["name"].lower() or q in m.get("pinyin", "").lower() or q in m["id"]]
                limit = int(params.get("limit") or 0)
                total = len(roster)
                if limit > 0:
                    roster = roster[:limit]
                return {"members": roster, "can_at_all": True, "total": total}
            if action == "urgent_targets":
                if not msg or not msg["owner"] or not msg.get("can_urgent"):
                    raise lark.NotSent("这条飞书消息暂不可加急")
                if chat == DM:
                    return {"urgent_targets": {
                        "kind": "dm", "can_urgent": True, "read_state_known": True,
                        "peer": {"id": "700201", "name": DM_NAME, "avatar": "https://s1-imfile.feishucdn.com/example.png", "unread": True, "sms_phone": True},
                        "members": [], "at_user_ids": [], "unread_ids": ["700201"], "read_ids": [],
                    }}
                return {"urgent_targets": {
                    "kind": "group", "can_urgent": True, "read_state_known": True,
                    "members": [
                        {"id": "700101", "name": "林同学", "pinyin": "lintongxue ltx", "avatar": "https://s1-imfile.feishucdn.com/example.png", "mentioned": True, "unread": True, "sms_phone": True},
                        {"id": "700102", "name": "陈同学", "pinyin": "chentongxue ctx", "avatar": "http://example.invalid/avatar.png", "mentioned": True, "unread": False, "sms_phone": True},
                        {"id": "700103", "name": "周同学", "pinyin": "zhoutongxue ztx", "mentioned": False, "unread": True, "sms_phone": False, "sms_phone_reason": "setting_off"},
                    ],
                    "at_user_ids": ["700101", "700102"], "unread_ids": ["700101", "700103"], "read_ids": ["700102"],
                }}
            if action == "urgent":
                if not msg or not msg["owner"] or not msg.get("can_urgent"):
                    raise lark.NotSent("这条飞书消息暂不可加急")
                utype = str(params.get("urgent_type") or "app").lower()
                if utype not in ("app", "sms", "phone"):
                    raise lark.NotSent("无效的加急方式")
                uids = [str(u) for u in (params.get("user_ids") or ()) if str(u)]
                if chat == DM and not uids:
                    uids = ["700201"]
                if not uids:
                    raise lark.NotSent("请至少选择一位加急对象")
                if "700999" in uids:
                    raise peer.Error("uncertain", "未收到加急回执，可能已发送，请到飞书确认")
                return {"urgent": {"status": "ok", "type": utype, "chatter_ids": uids}}
            if action == "readers":
                if chat != GROUP or mid != "9002" or not msg["owner"] or (msg.get("view") or {}).get("kind") == "recalled":
                    raise lark.NotSent("这条飞书消息无法查看阅读状态")
                return {"group_readers": {
                    "read": [{"name": "示例同事", "avatar": "https://s1-imfile.feishucdn.com/example.png"}],
                    "unread": [{"name": "示例成员", "avatar": "http://example.invalid/avatar.png"}],
                }}
            if action == "read_message":
                if not msg or (msg.get("view") or {}).get("kind") in ("system", "recalled"):
                    raise lark.NotSent("该消息不可操作或不属于当前会话")
                return {"messages": [copy.deepcopy(msg)]}
            if action == "topic":
                if not thread and msg:
                    thread = msg.get("thread_id") or ""
                if not thread:
                    raise lark.NotSent("这条消息还没有可打开的话题")
                return {"messages": [m for m in self.recent(chat) if m.get("thread_id") == thread]}
            if action == "subscribe":
                root["subscribed"] = params["active"]
            elif action == "reaction":
                key, active = params["key"], params["active"]
                if key not in EMOJI:
                    raise lark.NotSent("飞书表情不存在")
                reactions = msg.setdefault("reactions", [])
                item = next((r for r in reactions if r["key"] == key), None)
                if item is None and active:
                    reactions.append({"key": key, "count": 1, "mine": True})
                elif item is not None and item["mine"] != active:
                    item["count"] += 1 if active else -1
                    item["mine"] = active
                    if item["count"] == 0:
                        reactions.remove(item)
            elif action == "recall":
                if not msg or not msg["owner"]:
                    raise lark.NotSent("只能撤回本人发送的飞书消息")
                if (msg.get("view") or {}).get("kind") != "recalled" and not msg.get("can_recall"):
                    raise lark.NotSent("这条飞书消息暂不可撤回")
                text = "撤回了一条消息"
                msg.update(text=text, preview=text, view={"kind": "recalled", "nodes": [{"kind": "text", "text": text}]})
                msg.pop("can_recall", None)
                msg.pop("can_urgent", None)
                msg.pop("reactions", None)
            elif action == "forward":
                target = params["target"]
                sent = self._message(target, "fwd_%d" % len(self.inbox), msg["text"])
                sent.update(owner=True, sender=ME, sender_name=ACCOUNT)
                if target == TOPICS:
                    sent.update(thread_id=sent["id"], root_id=sent["id"], subscribed=False)
                self.inbox.append(sent)
                if target == "c_self":
                    # The write arrived but its acknowledgement did not.
                    raise peer.Error("uncertain", "飞书未确认转发结果")
            else:
                raise lark.NotSent("未知的飞书操作")
            return {}


    def media(self, chat, mid, key, max_bytes=None):
        if (chat, mid, key) == (inbox_example.CHAT, "8002", "img_v3_example"):
            return {"mime": "image/png", "data": inbox_example.PIXEL}
        if (chat, mid, key) == (inbox_example.CHAT, "8003", "file_example"):
            return {"mime": "text/plain", "data": "ZXhhbXBsZSBpbmJveCBmaWxl"}
        raise ValueError("示例附件不存在")

    # Unread counts as the fake Feishu has them: more than came while Duomu ran.
    TOTAL = {"c_dm": 3, "c_group": 2}
    UNREAD = {"c_dm": 3, "c_group": 2}

    def chats_now(self, chats):
        known = set(CHAT_NAMES) | {"c_self"}
        return {chat: {"id": chat, "name": ACCOUNT if chat == "c_self" else CHAT_NAMES[chat],
                       "chatMode": 3 if chat == TOPICS else 0}
                for chat in chats if chat in known}

    def unread(self, chats, known=None):
        known = self.chats_now(chats) if known is None else known
        out = {}
        for c in known:
            if c not in self.UNREAD:
                continue
            total = self.TOTAL.get(c, self.UNREAD[c])
            read = max(0, total - self.UNREAD[c])
            out[c] = {
                "unread": self.UNREAD[c],
                "at_me": c == "c_group",
                "boundary": {
                    "account": ME,
                    "stream": "m",
                    "position": read,
                    "last_position": total,
                    "badge": read,
                    "last_badge": total,
                },
            }
        return out

    def mark_read(self, chats, max_unread=None):
        self.UNREAD = dict(self.UNREAD)  # this Feishu's own, not the class's
        marked, failed = [], {}
        max_unread = max_unread or {}
        for c in chats:
            if c not in self.UNREAD:
                failed[c] = "飞书里没有这个会话"
            elif c in max_unread and self.UNREAD[c] > max_unread[c]:
                failed[c] = "会话有新的未读消息"
            else:
                self.UNREAD[c] = 0
                marked.append(c)
        with open(os.path.join(os.environ.get("DUOMU_EXTENSION_DATA") or os.environ.get("COLLIE_EXTENSION_DATA", "."), "fake-read.jsonl"), "a") as f:
            f.write(json.dumps({"chats": chats}) + "\n")
        return marked, failed

    def mark_working(self, message_id, got=None):
        if message_id not in self.marked:
            self.marked.add(message_id)
            self.react(message_id, getattr(self, "working_reaction", "") or lark.WORKING_REACTION)

    def react(self, message_id, key=lark.WORKING_REACTION):
        with open(os.path.join(os.environ.get("DUOMU_EXTENSION_DATA") or os.environ.get("COLLIE_EXTENSION_DATA", "."), "fake-reactions.jsonl"), "a") as f:
            f.write(json.dumps({"message_id": message_id, "key": key}) + "\n")

    def personal_account(self):
        return f"feishu:{ME}" if self.signed_in else ""

    def verify_bot_dm(self, account, chat, code):
        return account == self.personal_account() and any(
            row.get("owner") is True and row.get("text") == code for row in self.recent(chat))

    def post_bot_dm_text(self, account, chat, text):
        if account != self.personal_account():
            raise lark.NotSent("飞书本人账号已变更")
        return self.post(chat, text)

    def post(self, chat, markdown, footer="", reply_to="", reply_mode="", *, images=(), files=(), link="", on_rendered=None):
        if chat == "c_refuse":
            raise lark.NotSent("飞书拒收（status 1）")
        if chat == "c_unsure":
            raise lark.Unsure("没收到飞书的答复，可能已经发出")
        if link:
            markdown = (markdown + "\n\n" + link).strip() if markdown else link
        with self.lock:
            for f in files:
                self.posts.append({"file": f.name, "size": f.size})
            if not (markdown or footer or images):
                return "m_sent_%d" % len(self.posts)
        uploaded = [(f"img_example_{i}", image.width, image.height)
                    for i, image in enumerate(images, 1)]
        rt = richtext.build(self.U.L, markdown, footer, images=uploaded)
        if callable(on_rendered):
            try:
                rendered = richtext.rendered_text(self.U.L, rt)
                if rendered:
                    on_rendered(rendered)
            except Exception:
                pass
        with self.lock:
            target = self._find(chat, reply_to) if reply_mode and reply_to else None
            if reply_mode == "publish" and chat != TOPICS:
                raise lark.NotSent("只有话题群才能发布话题")
            self.posts.append(rt)
            mid = "m_sent_%d" % len(self.posts)
            if reply_mode:
                msg = self._message(chat, mid, markdown)
                msg.update(owner=True, sender=ME, sender_name=ACCOUNT)
                if reply_mode == "publish":
                    msg.update(thread_id=mid, root_id=mid, subscribed=False)
                elif reply_mode in ("create_topic", "comment"):
                    root_id = target.get("root_id") or target["id"]
                    root = self._find(chat, root_id)
                    root.update(root_id=root_id, thread_id=root_id, reply_count=root.get("reply_count", 0) + 1)
                    msg.update(thread_id=root_id, root_id=root_id)
                self.inbox.append(msg)
            with open(os.path.join(os.environ.get("DUOMU_EXTENSION_DATA") or os.environ.get("COLLIE_EXTENSION_DATA", "."), "fake-posts.jsonl"), "a") as f:
                f.write(json.dumps({"chat": chat, "text": markdown, "footer": footer, "reply_to": reply_to,
                                    "reply_mode": reply_mode, "inner": rt.innerText}, ensure_ascii=False) + "\n")
            return mid
