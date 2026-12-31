"""Build and submit Feishu chat posts, including optional images and files."""
import hashlib
import logging

import lark_badge
import richtext
from lark_conversations import DOC_CHAT, NotSent, Unsure
from lark_files import upload_files
from lark_images import upload_images

CMD_PUT_MESSAGE = 5
MSG_FILE = 3  # entities.Message.Type.FILE

log = logging.getLogger("larkx")


def request_cid(ref):
    """The Feishu client id of the message a ref sends: the same from every computer."""
    return hashlib.sha256(("larkx:" + ref).encode()).hexdigest()[:10]


class FeishuSending:
    rainbow_footer = False

    def post(self, chat, markdown, footer="", reply_to="", reply_mode="", *, images=(), files=(), link="", before_submit=None, ref="",
             badge_app="", on_no_badge=None):
        """Sends the files as file messages and the text/images as one post.

        Uploads finish before any message goes out. If a later send fails, the
        file messages already accepted by Feishu are recalled so a failed ref
        never leaves part of the reply behind. A download link (for a file too
        big to inline) is appended to the rich post. Returns the last message id.

        before_submit(rendered) runs once, when all is ready and nothing has
        gone out: rendered is the post's visible text, "" for files alone. What
        it raises stops the send.

        badge_app sends through that app instead (lark_badge.py). When that is
        known beforehand not to work, or Feishu answers that the app cannot reach the chat,
        on_no_badge(reason) runs and it goes out here.
        """
        client = self.client
        if client is None:
            raise NotSent("没有登录")
        if str(chat).startswith(DOC_CHAT):
            raise NotSent("文档评论暂时只收不回")
        U = self.U
        body = (markdown + "\n\n" + link).strip() if link else markdown
        if badge_app:
            try:
                if files:
                    raise lark_badge.Skip("带文件")
                anchor = self._new_post(client, U, chat, richtext.MSG_POST, reply_to, reply_mode, "")
                ready = self.badge.prepare(badge_app, client, chat, body, footer, anchor, images)
                if before_submit is not None:
                    before_submit(self._rendered(U, self._rich(U, body, footer, [("", i.width, i.height) for i in images])))
                    before_submit = None
                return self.badge.submit(ready, client, chat, ref)
            except lark_badge.Skip as e:
                log.info("no badge on a message to %s: %s", chat, e)
                if on_no_badge is not None:
                    on_no_badge(str(e))
        uploaded_files = upload_files(client.auth, U.L.pan, files) if files else ()
        if self.client is not client:
            raise NotSent("飞书登录会话已变更")
        rich, rendered = None, ""
        if body or footer or images:
            rich = self._build_rich(client, U, body, footer, images)
            rendered = self._rendered(U, rich)
        elif not uploaded_files:
            raise NotSent("没有可发送的内容")
        if before_submit is not None:
            before_submit(rendered)
        sent_ids = []
        # In a topic group, "publish" opens one topic: the first message is the
        # topic root and every later message comments into that same topic.
        topic_root = ""
        try:
            for index, meta in enumerate(uploaded_files):
                mid = self._post_file(client, U, chat, meta, reply_to, reply_mode,
                                      topic_root if index else "")
                sent_ids.append(mid)
                if reply_mode == "publish" and not topic_root:
                    topic_root = mid
            if rich is not None:
                sent_ids.append(self._post_rich(client, U, chat, rich, reply_to, reply_mode, topic_root,
                                                 cid=request_cid(ref) if ref else ""))
        except (NotSent, Unsure):
            # Both outcomes need the confirmed messages recalled; the original
            # exception type still decides the delivery state upstream.
            self._rollback(client, sent_ids)
            raise
        return sent_ids[-1]

    def _rendered(self, U, rich):
        try:
            return richtext.rendered_text(U.L, rich, emojis=self.emojis)
        except Exception as e:
            log.warning("rendering a post's visible text: %s", e)
            return ""

    def _new_post(self, client, U, chat, kind, reply_to, reply_mode, topic_root, cid=""):
        req = U.L.messages.PutMessageRequest()
        req.type = kind
        req.chatId = str(chat)
        req.cid = cid or U.ids.generate_request_cid()
        req.isNotified = True
        req.version = 1
        self._apply_reply(req, client, chat, reply_to, reply_mode, topic_root)
        return req

    def _submit_post(self, client, U, chat, req, reply_mode):
        self._record_own_cid(req.cid)
        try:
            return self._put(U.builders.wrap_packet(CMD_PUT_MESSAGE, req, U.ids.generate_long_request_id()), client=client)
        finally:
            self.history.invalidate(chat)
            self.native_inbox.invalidate(chat)

    def _build_rich(self, client, U, markdown, footer, images):
        uploaded = upload_images(client.auth, images) if images else ()
        if self.client is not client:
            raise NotSent("飞书登录会话已变更")
        return self._rich(U, markdown, footer, uploaded)

    def _rich(self, U, markdown, footer, images):
        return richtext.build(U.L, markdown, footer, emojis=self.emojis, images=images,
                              rainbow_footer=self.rainbow_footer)

    def _post_rich(self, client, U, chat, rich, reply_to, reply_mode, topic_root, cid=""):
        req = self._new_post(client, U, chat, richtext.MSG_POST, reply_to, reply_mode, topic_root, cid)
        req.content.richText.CopyFrom(rich)
        at_property = U.L.entities.RichTextElement.AtProperty
        req.atUserIdList.extend(dict.fromkeys(
            int(uid) for eid in rich.atIds
            if (uid := at_property.FromString(rich.elements.dictionary[eid].property).userId).isdecimal()
        ))
        return self._submit_post(client, U, chat, req, reply_mode)

    def _post_file(self, client, U, chat, meta, reply_to, reply_mode, topic_root):
        req = self._new_post(client, U, chat, MSG_FILE, reply_to, reply_mode, topic_root)
        req.content.fileKey = str(meta["key"])
        req.content.fileName = str(meta["name"])
        req.content.fileSize = int(meta["size"])
        if meta.get("mime"):
            req.content.fileMime = str(meta["mime"])
        return self._submit_post(client, U, chat, req, reply_mode)

    def _apply_reply(self, req, client, chat, reply_to, reply_mode, topic_root):
        if topic_root:
            # A sibling of the just-published topic root: comment into that
            # topic. Topic groups reject isReplyInThread on this path.
            req.rootId = req.parentId = str(topic_root)
            return
        if not (reply_to or reply_mode):
            return
        try:
            if reply_mode:
                self.native_inbox.prepare_reply(req, chat, reply_to, reply_mode)
            else:
                with self._mu:
                    cached = self.recent.get(reply_to)
                if cached is None:
                    self.native_inbox.prepare_reply(req, chat, reply_to, "comment")
                    req.parentId = req.rootId
                else:
                    req.rootId = req.parentId = cached[0] or reply_to
                    # A topic group takes the reply without isReplyInThread.
                    req.isReplyInThread = not client.is_thread_chat(chat)
        except Exception as e:
            raise NotSent(str(e)) from e

    def _rollback(self, client, sent_ids):
        """Recalls confirmed messages. The gateway's business status and the
        readback are both checked: a refusal (even HTTP 200 with a non-zero
        Packet.status) or an unconfirmed deletion means external side effects
        may remain, so the caller must settle the ref as uncertain."""
        failed = []
        for mid in sent_ids:
            try:
                self.native_inbox.recall_just_sent(client, mid)
            except Exception as e:
                failed.append(mid)
                log.warning("could not recall partial file send %s: %s", mid, e)
        if failed:
            raise Unsure("部分文件消息已发出但撤回失败，请在飞书里核对后再处理：%s" % ", ".join(failed))
