"""Feishu conversations, read state and message actions."""
from concurrent.futures import ThreadPoolExecutor
import logging
import threading
import time
from http import HTTPStatus

import actions
import forward_view
import history
import lark_inbox
import message_view
import richtext
from user_profile import locale_key, translated_text

log = logging.getLogger("larkx")

MSG_FILE, MSG_TEXT, MSG_IMAGE, MSG_SYSTEM = 3, 4, 5, 6
CHAT_P2P = 1
CHATTER_USER = 1
CHATTER_BOT = 2  # Chatter.type: a bot or app, not a person
TAG_BOT = "bot"  # chat_tags of a direct chat with a bot
REQUEST_FRESH = 600  # seconds: an older message is history to Duomu, never a request
WORKING_REACTION = "OnIt"  # the reaction a request gets when Duomu takes it: 「在做了」
DOC_CHAT = "doc:"  # a document's comments are a chat of their own
CHAT_TOPICS = 3  # Chat.ChatMode THREAD_V2: a topic group, whose unread count is new topics
CHAT_STATE_TTL = 120  # seconds: refresh mute/fold/chat-mode state faster than display names
AT_CHATS_TTL = 10.0  # seconds: share account-level unread @ snapshot across batches in one read sync
READ_BATCH = 100
MARK_READ_WORKERS = 4
MARK_READ_429_WAITS = (0.5, 1.5)
MARK_READ_MSG_BATCH = 100
MARK_READ_MSG_WINDOW = 200
CHATTER_BATCH = 50
CHAT_PROFILE_COOLDOWN = 45  # seconds after the gateway rate-limits a profile batch
AT_ALL = "all"  # the user id of an @所有人
# A picture by its key on Feishu's CDN, 180 px: groups give only a key (and a plain-http origin).
FEISHU_PICTURE = "https://s1-imfile.feishucdn.com/static-resource/v1/%s~?image_size=180x180&cut_type=&quality=&format=image&sticker_format=.webp"
FEISHU_EMOJI = "https://sf3-cn.feishucdn.com/obj/lark-reaction-cn/%s"
FEISHU_CUSTOM_EMOJI = "https://s1-imfile.feishucdn.com/static-resource/v1/%s"
EMOJI_TTL = 24 * 3600
RECENT_MOST = 2000


def is_request(text, word):
    """text starts with the trigger word, as Duomu reads it: then a space, a colon or nothing."""
    s = richtext.trim_leading_media(text or "").lstrip()
    if not word or s[:len(word)].lower() != word.lower():
        return False
    rest = s[len(word):]
    return rest == "" or rest[0].isspace() or rest[0] in ":："


def defer_group_message(adapter, msg, out=None):
    """Return True when bot coexistence defers this group message to the hub/bot.

    Matches Hub's deferToBot rule for owner messages: group messages from
    someone else, mentioning anyone other than the owner (including @all),
    or lacking complete richText yield to the bot. Owner group requests with
    complete richText and no other mentions keep larkx prefetch and reaction.
    """
    if not adapter.defer_group or msg.get("chat_type") == CHAT_P2P:
        return False
    sender = str(msg.get("from_id") or "")
    if not adapter.me or sender != adapter.me:
        return True
    if out is not None and "other_mention" in out:
        return bool(out["other_mention"])
    users = richtext.at_users(adapter.U.L, (msg.get("content_data") or {}).get("richText"), complete=True)
    return users is None or bool(users - {adapter.me})


class NotSent(Exception):
    """The send surely did not go out."""


class Unsure(Exception):
    """The send may have gone out: never sent again."""


def picture_url(image):
    """An https address of an image entity (a person's avatar): the thumbnail, else the original."""
    for part in ("thumbnail", "origin"):
        for u in (image.get(part) or {}).get("urls") or []:
            if str(u).startswith("https://"):
                return u
    return ""


def chatter_translations(person):
    display = person.get("displayName") or {}
    english = {"en_us": person["enUsName"]} if person.get("enUsName") else {}
    return {
        **english,
        **{locale_key(key): value for key, value in (person.get("internationalName") or {}).items() if value},
        **{locale_key(key): value for key, value in (display.get("i18nVals") or {}).items() if value},
    }


def _is_rate_limited(exc):
    cause = getattr(exc, "__cause__", None)
    for err in (exc, cause):
        if getattr(err, "status", None) == HTTPStatus.TOO_MANY_REQUESTS:
            return True
        resp = getattr(err, "response", None)
        if getattr(resp, "status_code", None) == HTTPStatus.TOO_MANY_REQUESTS:
            return True
    msg = str(exc)
    return "HTTP 429" in msg or "状态 429" in msg or "status 429" in msg


def unread_of(info):
    """A chat's unread count as Feishu's own list shows it: messages, or new topics in a topic group."""
    if info.get("chatMode") == CHAT_TOPICS:
        last, read = info.get("lastThreadPositionBadgeCount"), info.get("readThreadPositionBadgeCount")
        tail, position = info.get("lastThreadPosition"), info.get("readThreadPosition")
    else:
        last, read = info.get("lastMessagePositionBadgeCount"), info.get("readPositionBadgeCount")
        tail, position = info.get("lastMessagePosition"), info.get("readPosition")
    unread = max(0, int(last or 0) - int(read or 0))
    if tail is not None and position is not None:
        unread = min(unread, max(0, int(tail) - int(position)))
    return unread


class FeishuConversations:
    def group_picture(self, info):
        """A group's picture on Feishu's CDN (Lark's isn't known: none)."""
        key = (info.get("avatar") or {}).get("key") or ""
        return FEISHU_PICTURE % key if key and self.region == "feishu" else ""

    def dm_picture(self, chat):
        """A direct chat's picture: the other person's avatar, yours in your chat with yourself."""
        people = self.chatters(chat)
        other = next((v for k, v in people.items() if k != self.me), None) or people.get(self.me)
        return other[1] if other else ""

    def _gateway_api(self, client, method, params):
        return lark_inbox.gateway_api(self, client, method, params)

    def _chatters(self, chat):
        with self._mu:
            client, names = self.client, self.names
        if client is None:
            return {}

        def look():
            reply = self._gateway_api(client, "chats.PullChatChattersRequest",
                                      {"chatId": chat, "needChatters": True, "limit": 10}) or {}
            people = {}
            for uid, person in (reply.get("chatters") or {}).items():
                kind = person.get("type")
                bot = kind == CHATTER_BOT if kind in (CHATTER_USER, CHATTER_BOT) else None
                people[uid] = (
                    person.get("localizedName") or person.get("name") or "",
                    picture_url(person.get("avatar") or {}), bot, chatter_translations(person),
                )
                names.put("user-i18n:" + uid, people[uid][3])
                if kind is not None:
                    names.put("sender_type:" + uid, 0 if person.get("isAnonymous") else kind)
            return people

        return names.get("chatters:" + chat, look) or {}

    def chatters(self, chat):
        """A direct chat's people, {user id: (name, picture, bot flag or None)}, cached for an hour."""
        return {uid: person[:3] for uid, person in self._chatters(chat).items()}

    def inbox_chat_name(self, chat, info, locale):
        key = locale_key(locale)
        if info.get("type") == CHAT_P2P:
            return next((person[3].get(key, "") for uid, person in self._chatters(chat).items()
                         if uid != self.me and person[2]), "")
        i18n = info.get("i18nInf") or {}
        return (translated_text(i18n.get("i18nNames"), key)
                or translated_text(info.get("i18nNames"), key)
                or translated_text(i18n.get("i18nTranslatedNames"), key))

    def inbox_bot_names(self, chat, uids, locale):
        names = self.names
        self.cache_chat_profiles(chat, (uid for uid in uids if names.peek("user-i18n:" + uid) is None))
        key = locale_key(locale)
        return {uid: (names.peek("user-i18n:" + uid) or {}).get(key, "") for uid in uids}

    def _invalidate_at_chats_locked(self):
        self._at_chats_gen = getattr(self, "_at_chats_gen", 0) + 1
        self._at_chats_cache = None
        old = getattr(self, "_at_chats_inflight", None)
        self._at_chats_inflight = None
        if old is not None:
            old[3].set()

    def _at_chats_token_current(self, token):
        if token is None:
            return False
        gen, client, me = token
        with self._mu:
            return (getattr(self, "_at_chats_gen", 0) == gen
                    and self.client is client
                    and getattr(self, "me", "") == me)

    def _at_chats_snapshot(self):
        """Returns (at_chat_ids, token) where token identifies the (gen, client, me)
        snapshot generation so callers like unread() can verify freshness before returning."""
        while True:
            with self._mu:
                client, me = self.client, getattr(self, "me", "")
                gen = getattr(self, "_at_chats_gen", 0)
                token = (gen, client, me)
                cached = getattr(self, "_at_chats_cache", None)
                if (cached is not None and time.monotonic() < cached[0]
                        and cached[1] == gen and cached[2] is client and cached[3] == me):
                    return set(cached[4]), token
                if client is None:
                    return set(), token
                inflight = getattr(self, "_at_chats_inflight", None)
                if inflight is not None and inflight[0] == gen and inflight[1] is client and inflight[2] == me:
                    ev = inflight[3]
                    is_leader = False
                else:
                    ev = threading.Event()
                    inflight = [gen, client, me, ev, None, None]
                    self._at_chats_inflight = inflight
                    is_leader = True

            if not is_leader:
                ev.wait()
                with self._mu:
                    cur_gen = getattr(self, "_at_chats_gen", 0)
                    if cur_gen != gen or self.client is not client or getattr(self, "me", "") != me:
                        continue
                    exc = inflight[5]
                    res = inflight[4]
                if exc is not None:
                    raise exc
                if res is None:
                    continue
                return set(res), token

            try:
                reply = self._gateway_api(client, "messages.PullUnreadAtMessageIdsRequest", {})
                ids = [str(i) for i in reply.get("messageIds") or []]
                with self._mu:
                    unknown = [i for i in ids if i not in self.msg_chat]
                for i in range(0, len(unknown), READ_BATCH):
                    reply = self._gateway_api(client, "messages.PullMessagesByIdsRequest",
                                              {"messageIds": unknown[i:i + READ_BATCH]})
                    got = reply.get("messages") or {}
                    with self._mu:
                        for mid, m in got.items():
                            self.msg_chat[str(mid)] = str(m.get("chatId") or "")
                        while len(self.msg_chat) > RECENT_MOST:
                            self.msg_chat.popitem(last=False)
                with self._mu:
                    result = {self.msg_chat.get(i) for i in ids} - {"", None}
                    cur_gen = getattr(self, "_at_chats_gen", 0)
                    same_gen = (cur_gen == gen and self.client is client and getattr(self, "me", "") == me)
                    if same_gen:
                        self._at_chats_cache = (time.monotonic() + AT_CHATS_TTL, gen, client, me, frozenset(result))
                        inflight[4] = frozenset(result)
                    if getattr(self, "_at_chats_inflight", None) is inflight:
                        self._at_chats_inflight = None
                    ev.set()
                    if same_gen:
                        return result, token
                # Generation advanced while this request was in flight: discard the
                # stale @ snapshot and re-read for the current generation so callers
                # (including unread()) never observe pre-read at_me=true.
                continue
            except BaseException as exc:
                with self._mu:
                    cur_gen = getattr(self, "_at_chats_gen", 0)
                    if cur_gen == gen and self.client is client and getattr(self, "me", "") == me:
                        inflight[5] = exc
                    if getattr(self, "_at_chats_inflight", None) is inflight:
                        self._at_chats_inflight = None
                    ev.set()
                raise

    def at_chats(self):
        """The chats of the unread messages that @-mention you or everyone, as Feishu keeps them
        (cards too), the newest hundred: their chats looked up once a message.

        Cached briefly per (gen, client, me) so multi-batch read-state syncs reuse one account-level lookup,
        with generation fencing against concurrent read-position writes and same-generation coalescing.
        """
        return self._at_chats_snapshot()[0]

    def mark_read_batch(self, chats, max_unread=None, targets=None, *, allow_unbounded=False):
        """Marks chats read up to the click-time target position with bounded concurrency and
        429 backoff. Chats lacking a click-time boundary stay local-only (skipped) unless
        allow_unbounded=True (legacy explicit mark_read action). Returned boundaries always keep
        their pre-write sample timestamp so stale tails cannot overwrite newer samples."""
        marked_set, skipped, failed, boundaries = set(), {}, {}, {}
        max_unread = max_unread or {}
        targets = targets or {}
        sample = history.read_sample()
        infos = self.chats_now(chats)
        to_write = []

        def mark_tail(chat, info):
            if chat in max_unread and unread_of(info) > max_unread[chat]:
                failed[chat] = "会话有新的未读消息"
            elif unread_of(info) == 0:
                marked_set.add(chat)
            elif info.get("lastMessagePosition") is None:
                failed[chat] = "飞书没有返回会话末尾位置"
            else:
                last_pos = int(info["lastMessagePosition"])
                to_write.append((chat, last_pos, last_pos))

        seen = set()
        for chat in chats:
            if chat in seen:
                continue
            seen.add(chat)
            info = infos.get(chat)
            if info is None:
                failed[chat] = "飞书里没有这个会话"
                continue
            stream = "t" if info.get("chatMode") == CHAT_TOPICS else "m"
            boundary = history.read_boundary(info, stream, self.me)
            if boundary:
                boundaries[chat] = {**boundary, **sample}
            if info.get("chatMode") == CHAT_TOPICS:
                skipped[chat] = "话题群不支持"
            elif chat in targets and isinstance(targets[chat], dict) and (
                targets[chat].get("position") is not None or targets[chat].get("max_badge") is not None
            ):
                target = targets[chat]
                target_account = target.get("account") or ""
                if target_account and target_account != self.me:
                    failed[chat] = "飞书登录账号已变更"
                elif target.get("position") is not None:
                    if info.get("lastMessagePosition") is None:
                        failed[chat] = "飞书没有返回会话末尾位置"
                    else:
                        last_pos = int(info["lastMessagePosition"])
                        write_pos = min(last_pos, int(target["position"]))
                        read_pos = info.get("readPosition")
                        if unread_of(info) == 0 or (read_pos is not None and int(read_pos) >= write_pos):
                            marked_set.add(chat)
                        else:
                            to_write.append((chat, write_pos, last_pos))
                elif boundary is not None and boundary["last_badge"] > int(target["max_badge"]):
                    failed[chat] = "会话有新的未读消息"
                else:
                    mark_tail(chat, info)
            elif chat in max_unread or allow_unbounded:
                mark_tail(chat, info)
            else:
                skipped[chat] = "缺少点击边界"

        if to_write:
            client = lark_inbox.require_client(self)

            def write_one(item):
                chat, pos, last_pos = item
                try:
                    self._write_read_position_with_retry(client, chat, pos)
                except Exception as e:
                    return chat, pos, last_pos, str(e)[:200]
                return chat, pos, last_pos, None

            if len(to_write) == 1:
                results = [write_one(to_write[0])]
            else:
                workers = max(1, min(MARK_READ_WORKERS, len(to_write)))
                with ThreadPoolExecutor(max_workers=workers) as pool:
                    results = list(pool.map(write_one, to_write))

            for chat, pos, last_pos, err in results:
                if err is not None:
                    failed[chat] = err
                else:
                    marked_set.add(chat)
                    if chat in boundaries:
                        b = boundaries[chat]
                        updated = {
                            **b,
                            "position": max(b["position"], pos),
                        }
                        if pos >= last_pos:
                            updated["badge"] = b["last_badge"]
                        boundaries[chat] = updated

        marked = [chat for chat in dict.fromkeys(chats) if chat in marked_set]
        if failed:
            log.warning("mark_read: %d marked, %d skipped, %d failed: %s",
                        len(marked), len(skipped), len(failed), failed)
        return {"marked": marked, "skipped": skipped, "failed": failed, "boundaries": boundaries}

    def mark_read(self, chats, max_unread=None):
        """Marks chats read up to their last message, as opening them in Feishu does. Topic groups keep
        a read position a topic at a time, so they are left alone. Answers (marked, {chat: why not})."""
        res = self.mark_read_batch(chats, max_unread, allow_unbounded=True)
        return res["marked"], {**res["skipped"], **res["failed"]}

    def _write_read_position_with_retry(self, client, chat, position, *, message_ids=None):
        waits = MARK_READ_429_WAITS
        for attempt in range(len(waits) + 1):
            try:
                self._write_read_position(client, chat, position, message_ids=message_ids)
                return
            except Exception as exc:
                if attempt < len(waits) and _is_rate_limited(exc):
                    time.sleep(waits[attempt])
                    continue
                raise

    def mark_read_through(self, chat, account, position, *, message_ids=None):
        with self._mu:
            client = lark_inbox.require_client(self)
            if not account or account != self.me:
                raise ValueError("飞书登录账号已变更")
        self._write_read_position_with_retry(client, chat, position, message_ids=message_ids)

    def _filter_seen_message_ids(self, client, chat, position, message_ids):
        """Verify explicitly seen message IDs and exclude own, system, recalled, topic, or out-of-range rows.

        Never pulls unseen messages from chat history by position range: only IDs
        reported as actually displayed (or directly replied to) can be marked.
        """
        want = []
        seen = set()
        for raw_mid in message_ids or ():
            mid = lark_inbox.raw_id(raw_mid)
            if mid and mid not in seen:
                seen.add(mid)
                want.append(mid)
        if len(want) > MARK_READ_MSG_WINDOW:
            want = want[-MARK_READ_MSG_WINDOW:]
        if not want:
            return []

        msg_entity = getattr(getattr(getattr(self, "U", None), "L", None), "entities", None)
        msg_entity = getattr(msg_entity, "Message", None)
        topic_reply_type = getattr(msg_entity, "THREAD_REPLY_MESSAGE", None)
        verified = []
        for i in range(0, len(want), MARK_READ_MSG_BATCH):
            batch = want[i:i + MARK_READ_MSG_BATCH]
            reply = self._gateway_api(
                client,
                "messages.PullMessagesByIdsRequest",
                {"messageIds": batch},
            ) or {}
            rows = reply.get("messages") or {}
            for order_idx, mid in enumerate(batch, start=i):
                raw = rows.get(mid)
                if not isinstance(raw, dict):
                    continue
                raw_id = str(raw.get("id") or mid)
                if raw_id != mid:
                    continue
                raw_chat = str(raw.get("chatId") or raw.get("channelId") or "")
                if raw_chat and raw_chat != str(chat):
                    continue
                if raw.get("type") == MSG_SYSTEM:
                    continue
                if msg_entity is not None and message_view.is_removed(msg_entity, raw):
                    continue
                sender = str(raw.get("fromId") or "")
                if self.me and sender and sender == self.me:
                    continue
                raw_pos = raw.get("position")
                pos_int = int(raw_pos) if raw_pos is not None else None
                if pos_int is not None and pos_int < 0:
                    continue
                if topic_reply_type is not None and raw.get("threadMessageType") == topic_reply_type:
                    continue
                if position >= 0 and pos_int is not None and pos_int > position:
                    continue
                verified.append((pos_int if pos_int is not None else -1, order_idx, mid))
        verified.sort(key=lambda item: (item[0] < 0, item[0], item[1]))
        return [(pos_int, mid) for pos_int, _, mid in verified]

    def _write_read_position(self, client, chat, position, *, message_ids=None):
        position = -1 if position is None else int(position)
        pairs = self._filter_seen_message_ids(client, chat, position, message_ids) if message_ids else []
        if position < 0:
            if not pairs:
                return
            for i in range(0, len(pairs), MARK_READ_MSG_BATCH):
                chunk = pairs[i:i + MARK_READ_MSG_BATCH]
                params = {"chatId": chat, "messageIds": [mid for _, mid in chunk]}
                lark_inbox._request(self, "messages.PutReadMessagesRequest", params, client=client)
            with self._mu:
                self._invalidate_at_chats_locked()
            self.history.invalidate(chat)
            self.native_inbox.invalidate(chat)
            return

        result = {}
        if pairs:
            for i in range(0, len(pairs), MARK_READ_MSG_BATCH):
                chunk = pairs[i:i + MARK_READ_MSG_BATCH]
                is_last = i + MARK_READ_MSG_BATCH >= len(pairs)
                params = {"chatId": chat, "messageIds": [mid for _, mid in chunk]}
                if is_last:
                    params["maxPosition"] = position
                else:
                    known_pos = [p for p, _ in chunk if p >= 0]
                    if known_pos:
                        params["maxPosition"] = min(position, max(known_pos))
                result = lark_inbox._request(self, "messages.PutReadMessagesRequest", params, client=client)
        else:
            params = {"chatId": chat, "maxPosition": position}
            result = lark_inbox._request(self, "messages.PutReadMessagesRequest", params, client=client)
        confirmed = result.get("readPosition")
        if confirmed is None or int(confirmed) < position:
            result = lark_inbox._request(self, "chats.PullChatsByIdsRequest", {"chatIds": [chat]}, client=client)
            confirmed = result.get("chats", {}).get(chat, {}).get("readPosition")
        if confirmed is None or int(confirmed) < position:
            raise ValueError("飞书没有确认已读位置 %d" % position)
        with self._mu:
            self._invalidate_at_chats_locked()
        self.history.invalidate(chat)
        self.native_inbox.invalidate(chat)

    def _lookup_chat_info(self, client, chat):
        lark_client_cls = getattr(getattr(self.U, "client", None), "LarkClient", None)
        if (lark_client_cls is not None
                and getattr(type(client), "get_chat_info", None) is lark_client_cls.get_chat_info
                and "get_chat_info" not in getattr(client, "__dict__", {})):
            reply = self._gateway_api(client, "chats.PullChatsByIdsRequest", {"chatIds": [str(chat)]}) or {}
            for _, info in (reply.get("chats") or {}).items():
                return info
            return None
        return client.get_chat_info(chat)

    def chat_info(self, chat):
        """The chat as the signed-in person sees it (name, isRemind, chatMode…), refreshed every 2 minutes."""
        client = self.client
        if client is None:
            return {}
        return self.names.get("chatinfo:" + chat, lambda: self._lookup_chat_info(client, chat)) or {}

    def folded(self, chat):
        """The chat is in 折叠的会话: its feed card sits in a box (parentCardId). None when not known."""
        client = self.client
        if client is None:
            return None

        def look():
            reply = self._gateway_api(client, "feed.PullFeedCardsByIdsRequest", {"cardIds": [chat]}) or {}
            cards = reply.get("cards") or {}
            card = cards.get(chat)
            return "" if card is None else ("folded" if int(card.get("parentCardId") or 0) else "open")

        got = self.names.get("feedcard:" + chat, look)
        return None if not got else got == "folded"

    def refresh_folded(self, chats):
        """Batch-refresh folded state (parentCardId) for group chats into the feedcard cache."""
        if self.client is None:
            return
        ids = [str(c) for c in chats if str(c).isdigit()]
        for i in range(0, len(ids), READ_BATCH):
            batch = ids[i:i + READ_BATCH]
            try:
                reply = self._gateway_api(self.client, "feed.PullFeedCardsByIdsRequest", {"cardIds": batch})
                cards = reply.get("cards") or {}
            except Exception as e:
                log.warning("refresh folded (%d chats): %s", len(batch), e)
                return
            for cid in batch:
                card = cards.get(cid)
                val = "" if card is None else ("folded" if int(card.get("parentCardId") or 0) else "open")
                self.names.put("feedcard:" + cid, val)

    def peer(self, chat, known=""):
        """The other person of a direct chat: their id and name, None for your chat with yourself, ("", "") not known."""
        if known:
            return known, ""
        if chat == self.self_chat:
            return None
        people = self.chatters(chat)
        if not people:
            return "", ""
        others = [(k, v) for k, v in people.items() if k != self.me]
        if not others:
            return None
        uid, (name, *_) = others[0]
        return uid, name

    def dm_tags(self, chat):
        """A direct chat's chat_tags: ["bot"] with a bot, [] with a person, None not known."""
        people = self.chatters(chat)
        if not people:
            return None
        return [TAG_BOT] if any(bot for k, (_, _, bot) in people.items() if k != self.me) else []

    def dm_name(self, chat, peer, sender_name=""):
        """A direct chat's name as Feishu shows it: the other person, or you with （我）; their short id when unknown."""
        if peer is None:
            me = self.user_name(self.me, chat) or "我自己"
            return me if me == "我自己" else "%s（我）" % me
        uid, name = peer
        name = sender_name or name or (self.user_name(uid, chat) if uid else "")
        return name or "私聊 " + (uid or chat)[-6:]

    def user_pictures(self, chat, uids):
        """Read avatars, filling both profile caches for anyone not yet known."""
        names = self.names
        self.cache_chat_profiles(chat, (u for u in uids if names.peek("pic:" + u) is None))
        return {u: names.peek("pic:" + u) or "" for u in uids}

    def cache_chat_profiles(self, chat, uids, *, required=False):
        with self._mu:
            names, client = self.names, self.client
        if client is None:
            return
        for batch, people in self.chat_profile_batches(client, chat, uids, required=required):
            for uid in batch:
                person = people.get(uid)
                if not person:
                    continue
                names.put("user-i18n:" + uid, chatter_translations(person))
                if "type" in person:
                    names.put("sender_type:" + uid, 0 if person.get("isAnonymous") else person["type"])
                picture = picture_url(person.get("avatar") or {})
                if picture or names.peek("pic:" + uid) is None:
                    names.put("pic:" + uid, picture)
                name = person.get("localizedName") or person.get("name")
                if name and not names.peek("user:" + uid):
                    names.put("user:" + uid, name)

    def chat_profile_batches(self, client, chat, uids, *, required=False):
        want = sorted({uid for uid in uids if lark_inbox.raw_id(uid)}, key=int)
        for i in range(0, len(want), CHATTER_BATCH):
            with self._mu:
                if not required and time.monotonic() < self._chat_profiles_retry_at:
                    return
            batch = want[i:i + CHATTER_BATCH]
            try:
                result = self._gateway_api(client, "chats.PullChatChattersByIDsRequest", {
                    "chatId": chat, "chatterIds": [int(uid) for uid in batch], "needChatters": True,
                })
            except Exception as e:
                log.warning("chat profiles in %s: %s", chat, e)
                status = e.status if isinstance(e, lark_inbox.GatewayStatusError) else getattr(
                    getattr(e, "response", None), "status_code", None)
                if status == HTTPStatus.TOO_MANY_REQUESTS:
                    with self._mu:
                        if self.client is client:
                            self._chat_profiles_retry_at = time.monotonic() + CHAT_PROFILE_COOLDOWN
                    return
                continue
            yield batch, {str(uid): person for uid, person in (result.get("chatters") or {}).items()}

    def _lookup_user_name(self, client, uid, chat):
        lark_client_cls = getattr(getattr(self.U, "client", None), "LarkClient", None)
        if (lark_client_cls is not None
                and getattr(type(client), "get_user_name", None) is lark_client_cls.get_user_name
                and "get_user_name" not in getattr(client, "__dict__", {})):
            pkt = self.U.builders.build_user_info_packet(str(uid), str(chat), self.U.ids.generate_long_request_id())
            content = client._gateway_post(pkt)
            resp_pkt = self.U.P.Packet()
            resp_pkt.ParseFromString(content)
            if resp_pkt.status:
                raise ValueError("gateway status %s" % resp_pkt.status)
            return self.U.builders.decode_user_info_response(content, client.auth.region.locale)
        return client.get_user_name(uid, chat)

    def user_name(self, uid, chat):
        client = self.client
        if not uid or client is None:
            return ""
        target_chat = chat or self.self_chat or "0"
        return self.names.get("user:" + uid, lambda: self._lookup_user_name(client, uid, target_chat))

    def _record_own_cid(self, cid):
        with self._mu:
            self.own_cids[cid] = True
            while len(self.own_cids) > RECENT_MOST:
                self.own_cids.popitem(last=False)

    def inbox_recent(self, chat, before="", lang=""):
        return self.native_inbox.recent(chat, before, lang)

    def inbox_lark_action(self, params):
        return self.native_inbox.action(params)

    def _quick(self, msg, got):
        """Your own request is marked before Duomu hears of it: nothing to ask, the trigger word is enough."""
        if not self.trigger or not self.me or str(msg.get("from_id") or "") != self.me:
            return
        if (msg.get("msg_type") not in (richtext.MSG_POST, MSG_TEXT)
                or msg.get("status") == self.U.L.entities.Message.MODIFIED
                or message_view.is_removed(self.U.L.entities.Message, msg)):
            return
        # In bot coexistence, group requests mentioning someone else (or with
        # unclassifiable richText) wait for the hub's routing decision; owner
        # group requests without other mentions stay with larkx.
        if defer_group_message(self, msg):
            return
        with self._mu:
            echo = bool(msg.get("cid")) and msg["cid"] in self.own_cids
        at = int(msg.get("create_time") or 0)
        at = at / 1000 if at > 10 ** 12 else at
        # Only what Duomu will take: not ignored by 来源策略, not this adapter's own post, not history.
        if self.ignored or echo or not at or time.time() - at > REQUEST_FRESH:
            return
        text, mention, mentions = self._written_details(self.me, msg.get("content_data") or {}, allow_emoji_fetch=False)
        if self.other_trigger_enabled and richtext.mention_after_trigger(text, mentions, self.trigger):
            return
        if mention or is_request(text, self.trigger):
            self.mark_working(str(msg["msg_id"]), got)

    def inbox_action(self, params):
        """Runs a card button/menu/picker callback or calendar RSVP as the signed-in person."""
        if self.client is None:
            raise NotSent("没有登录")
        return actions.execute(
            self,
            params.get("chat_id") or "",
            params.get("message_id") or "",
            params.get("action_id") or "",
            kind=params.get("kind") or "",
            value=params.get("value") or "",
            params=params.get("params") or {},
        )

    def emoji_picker(self):
        return self.native_inbox.emoji_picker()

    def cached_emojis(self):
        """Cached emoji table only; never triggers a network read."""
        with self._mu:
            cached = self._emojis
        return cached[1] if cached else {}

    def emojis(self):
        """Emoji key -> (zh-CN label, CDN https URL), kept a day; {} when unavailable."""
        with self._emoji_lock:
            return self._load_emojis()

    def _load_emojis(self):
        with self._mu:
            client, cached = self.client, self._emojis
        if client is None:
            return {}
        if cached and time.monotonic() < cached[0]:
            return cached[1]
        try:
            resp = client.api("reactions.PullEmojiResourcesV2Request", {"needUserTenantResources": True}) or {}
        except Exception as e:
            log.warning("emoji resources: %s", e)
            return cached[1] if cached else {}
        out = {}
        for s in resp.get("emojiResourceSet") or []:
            for item in s.get("emojiResources") or []:
                key = item.get("key") or ""
                if not key or item.get("isDeleted"):
                    continue
                i18n_t = item.get("i18nText") or {}
                label = (i18n_t.get("i18nTexts") or {}).get("zh-CN") or i18n_t.get("defaultText") or key
                i18n_i = item.get("i18nImages") or {}
                imgs = i18n_i.get("i18nImage") or {}
                img_key = ((imgs.get("zh-CN") or {}).get("key") or (i18n_i.get("defaultImage") or {}).get("key")
                           or item.get("imageKey") or "")
                url = ""
                if img_key and self.region == "feishu":
                    url = (FEISHU_EMOJI if "." in img_key else FEISHU_CUSTOM_EMOJI) % img_key
                out[key] = (label, url)
        with self._mu:
            if client is self.client:
                self._emojis = (time.monotonic() + EMOJI_TTL, out)
        return out

    def describe_message(self, msg, forwards=None, *, locale="", allow_emoji_fetch=True):
        if not locale and msg.get("msg_type") == forward_view.MERGE_FORWARD:
            auth = getattr(self.client, "auth", None)
            region = getattr(auth, "region", None) or self.U.region.get_region(self.region)
            locale = region.locale
        locale = locale or "zh_CN"
        emojis = self.emojis if allow_emoji_fetch else self.cached_emojis
        view, preview = message_view.describe(self.U, msg, emojis=emojis, me=self.me, locale=locale)
        if view and view["kind"] == "forward":
            chat, entries = forward_view.snapshot_authors(msg, view, picture_url, locale)
            if forwards is None:
                self.fill_forward_authors({chat: entries})
            else:
                forwards.setdefault(chat, []).extend(entries)
        return view, preview

    def fill_forward_authors(self, forwards):
        if forwards:
            forward_view.authors(self, forwards, picture_url)

    def _written(self, sender, data):
        """A text or post message's text as Duomu gets it, and whether it @-mentions you as a request (the @ then taken out)."""
        text, mention, _ = self._written_details(sender, data)
        return text, mention

    def _written_details(self, sender, data, *, allow_emoji_fetch=True):
        rich = data.get("richText") or {}
        mention = self._self_mention(sender, rich)
        emojis = self.emojis if allow_emoji_fetch else self.cached_emojis
        text, spans = richtext.to_text_with_mentions(self.U.L, rich, drop_at=self.me if mention else "", emojis=emojis)
        text = text.strip() or data.get("text", "")
        prefix = "**%s**\n" % data["title"] if data.get("title") else ""
        if prefix:
            text = prefix + text
            for span in spans:
                span["start"] += len(prefix)
                span["end"] += len(prefix)
        mentions = []
        for span in spans:
            uid = span.pop("user_id")
            target = "all" if uid == AT_ALL else ("self" if uid == self.me else "other")
            mentions.append({**span, "target": target})
        return text, mention, mentions

    def _at_me(self, data):
        """Someone @-mentions you, or everyone."""
        users = richtext.at_users(self.U.L, data.get("richText") or {})
        return bool(self.me) and self.me in users or AT_ALL in users

    def _self_mention(self, sender, rich):
        """Your own message @-mentioning yourself is a request too (the switch @自己唤起)."""
        return self.self_mention and bool(self.me) and sender == self.me and self.me in richtext.at_users(self.U.L, rich)

    def mark_working(self, message_id, got=None):
        """The 在做了 reaction, once a message, off the caller's thread; times logged."""
        with self._mu:
            if message_id in self.marked:
                return
            self.marked[message_id] = True
            while len(self.marked) > RECENT_MOST:
                self.marked.popitem(last=False)
        queued = time.monotonic()

        def put():
            start = time.monotonic()
            try:
                self.react(message_id, self.working_reaction or WORKING_REACTION)
            except Exception as e:
                log.warning("reaction on %s: %s", message_id, e)
                return
            since = "" if got is None else " %.1fms after the push came," % ((start - got) * 1000)
            log.info("working %s:%s request sent %.1fms after it was queued, Feishu answered in %.0fms",
                     message_id, since, (start - queued) * 1000, (time.monotonic() - start) * 1000)

        self._react_pool.submit(put)

    def react(self, message_id, key=WORKING_REACTION):
        """Puts a reaction on a message, as the signed-in person."""
        if self.client is None:
            raise NotSent("没有登录")
        if str(message_id).startswith(DOC_CHAT):
            return  # a document comment is not a message
        self.client.api("reactions.PutReactionRequest", {"messageId": str(message_id), "reactionType": key})

    def _put(self, packet, client=None):
        import requests

        try:
            # Upstream's own sender only knows plain text; its gateway call is what carries a post.
            content = (client if client is not None else self.client)._gateway_post(packet)
        except requests.exceptions.ConnectTimeout as e:
            raise NotSent("连不上飞书：%s" % e)
        except requests.exceptions.HTTPError as e:
            code = e.response.status_code if e.response is not None else 0
            if 400 <= code < 500:
                raise NotSent("飞书拒收（HTTP %d）" % code)
            raise Unsure("飞书答 HTTP %d，可能已经发出" % code)
        except requests.exceptions.ConnectionError as e:
            if "NewConnectionError" in str(e) or "NameResolution" in str(e):
                raise NotSent("连不上飞书：%s" % e)
            raise Unsure("连接中断，可能已经发出：%s" % e)
        except Exception as e:
            raise Unsure("没收到飞书的答复，可能已经发出：%s" % e)
        pkt = self.U.P.Packet()
        try:
            pkt.ParseFromString(content)
        except Exception:
            raise Unsure("飞书的答复读不懂，可能已经发出")
        if pkt.status and not pkt.payload:
            raise NotSent("飞书拒收（status %d）" % pkt.status)
        try:
            mid = self.U.builders.decode_put_message_response(content)
        except Exception:
            mid = ""
        if not mid:
            raise Unsure("飞书收下了但没给消息 id，可能已经发出")
        return mid
