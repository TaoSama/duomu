"""Build and submit Feishu chat posts, including optional images and files."""
import logging

import recall_cache
import richtext
from lark_conversations import DOC_CHAT, NotSent, Unsure
from lark_files import upload_files
from lark_images import upload_images

CMD_PUT_MESSAGE = 5
MSG_FILE = 3  # entities.Message.Type.FILE

log = logging.getLogger("larkx")


class FeishuSending:
    def post(self, chat, markdown, footer="", reply_to="", reply_mode="", *, images=(), files=(), link=""):
        """Sends the files as file messages and the text/images as one post.

        Uploads finish before any message goes out. If a later send fails, the
        file messages already accepted by Feishu are recalled so a failed ref
        never leaves part of the reply behind. A download link (for a file too
        big to inline) is appended to the rich post. Returns the last message id.
        """
        client = self.client
        if client is None:
            raise NotSent("没有登录")
        if str(chat).startswith(DOC_CHAT):
            raise NotSent("文档评论暂时只收不回")
        U = self.U
        uploaded_files = upload_files(client.auth, U.L.pan, files) if files else ()
        if self.client is not client:
            raise NotSent("飞书登录会话已变更")
        body = (markdown + "\n\n" + link).strip() if link else markdown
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
            if body or footer or images:
                sent_ids.append(self._post_rich(client, U, chat, body, footer,
                                                 reply_to, reply_mode, images, topic_root))
        except (NotSent, Unsure):
            # Both outcomes need the confirmed messages recalled; the original
            # exception type still decides the delivery state upstream.
            self._rollback(client, sent_ids)
            raise
        if not sent_ids:
            raise NotSent("没有可发送的内容")
        return sent_ids[-1]

    def _post_rich(self, client, U, chat, markdown, footer, reply_to, reply_mode, images, topic_root):
        req = U.L.messages.PutMessageRequest()
        req.type = richtext.MSG_POST
        req.chatId = str(chat)
        req.cid = U.ids.generate_request_cid()
        req.isNotified = True
        req.version = 1
        self._apply_reply(req, client, chat, reply_to, reply_mode, topic_root)
        uploaded = upload_images(client.auth, images) if images else ()
        if self.client is not client:
            raise NotSent("飞书登录会话已变更")
        cache_gen = self._session_cache_gen(client)
        req.content.richText.CopyFrom(richtext.build(U.L, markdown, footer, emojis=self.emojis, images=uploaded))
        self._record_own_cid(req.cid)
        try:
            mid = self._put(U.builders.wrap_packet(CMD_PUT_MESSAGE, req, U.ids.generate_long_request_id()), client=client)
            if self.show_recalled and mid and cache_gen:
                try:
                    full_text = "\n\n".join(part for part in ((markdown or "").strip(), (footer or "").strip()) if part)
                    if full_text:
                        self.recall_cache.put(mid, chat, "text", full_text, gen=cache_gen)
                    elif images:
                        self.recall_cache.put(mid, chat, "image", "[图片]", gen=cache_gen)
                except Exception as e:
                    log.warning("recall cache post_rich %s: %s", mid, e)
            return mid
        finally:
            if reply_mode:
                self.history.invalidate(chat)
                self.native_inbox.invalidate(chat)

    def _post_file(self, client, U, chat, meta, reply_to, reply_mode, topic_root):
        req = U.L.messages.PutMessageRequest()
        req.type = MSG_FILE
        req.chatId = str(chat)
        req.cid = U.ids.generate_request_cid()
        req.isNotified = True
        req.version = 1
        self._apply_reply(req, client, chat, reply_to, reply_mode, topic_root)
        req.content.fileKey = str(meta["key"])
        req.content.fileName = str(meta["name"])
        req.content.fileSize = int(meta["size"])
        if meta.get("mime"):
            req.content.fileMime = str(meta["mime"])
        self._record_own_cid(req.cid)
        cache_gen = self._session_cache_gen(client)
        try:
            mid = self._put(U.builders.wrap_packet(CMD_PUT_MESSAGE, req, U.ids.generate_long_request_id()), client=client)
            if self.show_recalled and mid and cache_gen:
                try:
                    self.recall_cache.put(
                        mid, chat, "file",
                        recall_cache.format_file_summary(meta.get("name"), meta.get("size")),
                        gen=cache_gen,
                    )
                except Exception as e:
                    log.warning("recall cache post_file %s: %s", mid, e)
            return mid
        finally:
            if reply_mode:
                self.history.invalidate(chat)
                self.native_inbox.invalidate(chat)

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
