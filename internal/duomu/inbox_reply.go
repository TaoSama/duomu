package duomu

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// convSendCaps reports how Duomu can send into c:
//   - sendAs: "self" (signed-in human, e.g. Feishu), "bot" (bound bot, e.g. WeChat), or "none"
//   - sendMedia: "all" (images and files), "images", or "none" (text only)
//   - noFooter: true when the extension suppresses the AI footer (e.g. WeChat)
func (h *extHost) convSendCaps(c InboxConv) (sendAs, sendMedia string, noFooter bool) {
	if c.Kind == "doc" {
		return "none", "none", true
	}
	m := h.manifest(c.Ext)
	if m == nil || (!m.has(capSend) && m.Contributes.Connector.SendAction == "") {
		return "none", "none", false
	}
	noFooter = m.Contributes.Channel.NoFooter
	sendMedia = "none"
	if m.has(capSend) && c.Ext != larkxID && (c.Ext != larkBotID || c.Kind != chatGroup) {
		sendMedia = "all"
	}
	if c.Ext == larkxID && m.has(capSend) && m.has(capSendImages) {
		sendMedia = "images"
		if m.has(capSendFiles) {
			sendMedia = "all"
		}
	}
	if c.sendsAsBot() {
		return "bot", sendMedia, noFooter
	}
	return "self", sendMedia, noFooter
}

func (c InboxConv) sendsAsBot() bool { return c.Owner || c.Ext == larkBotID }

type inboxReplyFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Mime string `json:"mime"`
}

// hubUploadPath verifies p is a regular file inside this hub's uploads folder.
func hubUploadPath(p string) (string, bool) {
	if strings.TrimSpace(p) == "" {
		return "", false
	}
	uploadsDir := filepath.Join(collieDir(), "uploads")
	if abs, err := filepath.Abs(uploadsDir); err == nil {
		uploadsDir = abs
	}
	base, err := filepath.EvalSymlinks(uploadsDir)
	if err != nil {
		base = filepath.Clean(uploadsDir)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", false
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = abs
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", false
	}
	fi, err := os.Stat(resolved)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	return resolved, true
}

func loadInboxUploadFiles(refs []inboxReplyFile) ([]sendFile, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]sendFile, 0, len(refs))
	for _, rf := range refs {
		path, ok := hubUploadPath(rf.Path)
		if !ok {
			return nil, fmt.Errorf("附件不可用或已失效：%s", uploadName(rf.Name))
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("读取附件失败：%v", err)
		}
		name := strings.TrimSpace(rf.Name)
		if name == "" {
			name = filepath.Base(path)
		}
		mime := strings.TrimSpace(rf.Mime)
		if mime == "" {
			mime = http.DetectContentType(b)
		}
		out = append(out, sendFile{
			Name: name,
			Mime: mime,
			Data: base64.StdEncoding.EncodeToString(b),
		})
	}
	return out, nil
}

// sendInboxReply sends a human-authored or human-confirmed message (and optional
// uploaded files/images) from the inbox UI through the extension's normal outbox
// & idempotent ref pipeline.
func (h *extHost) sendInboxReply(c InboxConv, text string, aiFooter bool, ri runInfo, files []sendFile, replyTo, replyMode string) (*OutboxItem, error) {
	return h.sendInboxReplyWithWatch(c, text, aiFooter, ri, files, replyTo, replyMode, nil, "", "")
}

// putInboxReplyOut holds an approved watch reply to its rule's quota.
func (h *extHost) putInboxReplyOut(o *OutboxItem) error {
	if o.WatchRuleID == "" {
		return h.store.putOut(o)
	}
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	return h.sp.putWatchReplyOutLocked(o)
}

func (h *extHost) extNoFooter(ext string) bool {
	m := h.manifest(ext)
	return m != nil && m.Contributes.Channel.NoFooter
}

func (h *extHost) inboxAIFooter(c InboxConv, ri runInfo) string {
	return h.renderExtFooter(c.Ext, ri, "你", time.Time{})
}

func (h *extHost) sendInboxReplyWithWatch(c InboxConv, text string, aiFooter bool, ri runInfo, files []sendFile, replyTo, replyMode string, personal *larkBotPersonalRoute, watchRuleID, watchMsgKey string) (*OutboxItem, error) {
	return h.sendInboxReplyInternal(c, text, aiFooter, ri, files, replyTo, replyMode, personal, watchRuleID, watchMsgKey, outDraft{}, false)
}

func (h *extHost) sendInboxReplyInternal(c InboxConv, text string, aiFooter bool, ri runInfo, files []sendFile, replyTo, replyMode string, personal *larkBotPersonalRoute, watchRuleID, watchMsgKey string, draft outDraft, skipAutoRead bool) (*OutboxItem, error) {
	ext := c.Ext
	if personal != nil {
		ext = larkxID
	}
	r := h.run(ext)
	if r == nil || !r.running() {
		return nil, fmt.Errorf("扩展没在运行，无法发送")
	}
	ref, err := draft.Ref, error(nil)
	if ref == "" {
		ref, err = newRef()
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	o := &OutboxItem{Ref: ref, Conv: c.ID, Kind: extproto.KindAnswer, State: outPending, At: now, ReplyTo: replyTo, ReplyMode: replyMode, Personal: personal, ReminderEntry: draft.Entry, Seen: draft.Seen}
	if watchRuleID != "" && watchMsgKey != "" && strings.HasPrefix(watchMsgKey, c.ID+":") {
		o.WatchRuleID = watchRuleID
		o.WatchMsgKey = watchMsgKey
		o.WatchReplyKind = watchReplyKindApproved
	}
	footer := ""
	if aiFooter {
		footer = orStr(draft.Footer, h.inboxAIFooter(c, ri))
	}
	if err := h.checkLarkSend(c, o, false, text, footer); err != nil {
		return nil, err
	}
	for _, f := range files {
		if err := h.checkLarkSend(c, o, false, f.Name); err != nil {
			return nil, err
		}
	}
	if len(files) > 0 {
		if m := h.manifest(c.Ext); m == nil || !m.has(capSend) {
			return nil, fmt.Errorf("%s扩展目前只发文字", extLabelOrID(m, c.Ext))
		}
		var links []string
		for i, f := range files {
			of, kerr := h.keepFile(o, i, f)
			if kerr != nil {
				if rerr := os.RemoveAll(filepath.Join(h.home, "ext-outbox", ref)); rerr != nil {
					log.Printf("ext: drop the files of an unsent %s: %v", ref, rerr)
				}
				return nil, fmt.Errorf("附件 %d: %v", i+1, kerr)
			}
			if of.Link != "" {
				links = append(links, of.Name+"："+of.Link)
			}
			o.Files = append(o.Files, of)
		}
		if len(links) > 0 {
			if text != "" {
				text += "\n\n"
			}
			text += bigFileLinkText(links)
		}
	}
	full := text
	if text == "" {
		footer = ""
	}
	if footer != "" {
		full += "\n\n" + footer
	}
	o.Text, o.Footer = full, footer
	human := !aiFooter && (!c.sendsAsBot() || personal != nil)
	if human && watchRuleID == "" {
		o.ManualHuman = true
	}
	display := full
	if len(files) > 0 {
		sum := inboxFilesSummary(files)
		if display == "" {
			display = sum
		} else {
			display += "\n" + sum
		}
	}
	if err := h.putInboxReplyOut(o); err != nil {
		return nil, err
	}
	// An open bot conversation will receive the owner-authored Feishu event.
	// It provides both the real transcript entry and the usual AI trigger.
	if personal == nil || !c.On {
		h.store.addMsg(InboxMsg{ID: "out:" + o.Ref, Conv: c.ID, At: o.At, Mine: true, Human: human, Text: display, Ref: o.Ref})
	}
	previewText := text
	if previewText == "" {
		previewText = display
	}
	preview := inboxPreview(previewText, aiSender, false)
	if human {
		preview = inboxPreview(previewText, "", true)
	}
	h.store.noteLatest(c.ID, o.At, preview)
	if !skipAutoRead {
		h.readConvs([]string{c.ID}) // best-effort: sending a reply clears the unread badge
	}
	h.trySend(r, o)
	if cur, err := h.store.readOut(o.Ref); err == nil && cur != nil {
		o = cur
	}
	return o, nil
}

func extLabelOrID(m *ExtManifest, id string) string {
	if m != nil {
		return extLabel(m)
	}
	return id
}

func inboxFilesSummary(files []sendFile) string {
	parts := make([]string, 0, len(files))
	for _, f := range files {
		if strings.HasPrefix(f.Mime, "image/") {
			parts = append(parts, "[图片]")
		} else if f.Name != "" {
			parts = append(parts, "[文件] "+f.Name)
		} else {
			parts = append(parts, "[文件]")
		}
	}
	return strings.Join(parts, " ")
}

// inboxReply handles POST /api/inbox/reply: direct human reply or confirmed AI draft.
func (s *Server) inboxReply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID          string           `json:"id"`
		Text        string           `json:"text"`
		AIFooter    *bool            `json:"ai_footer"`
		Personal    bool             `json:"personal"`
		ReplyTo     string           `json:"reply_to"`
		ReplyMode   string           `json:"reply_mode"`
		Files       []inboxReplyFile `json:"files"`
		WatchRuleID string           `json:"watch_rule_id"`
		WatchMsgKey string           `json:"watch_msg_key"`
		draftClaim
		ReadMessageID string                  `json:"read_message_id"`
		ReadPosition  *extproto.InboxPosition `json:"read_position"`
		ReadSeenIDs   []string                `json:"read_seen_ids"`
		// Seen: the page showed the recipient and all that is sent here.
		Seen bool `json:"seen"`
	}
	if !decode(w, r, &body) {
		return
	}
	c, ok := s.ext.store.conv(body.ID)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "找不到这个会话"})
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" && len(body.Files) == 0 {
		writeJSON(w, 400, map[string]any{"error": "回复内容和附件不能都为空"})
		return
	}
	sendAs, sendMedia, noFooter := s.ext.convSendCaps(c)
	if sendAs == "" || sendAs == "none" {
		writeJSON(w, 400, map[string]any{"error": "这个扩展不支持直接发送消息"})
		return
	}
	if len(body.Files) > 0 && sendMedia == "none" {
		label := extLabelOrID(s.ext.manifest(c.Ext), c.Ext)
		writeJSON(w, 400, map[string]any{"error": label + "扩展目前只发文字，暂不支持直接发送图片或文件"})
		return
	}
	replyTo := body.ReplyTo
	if body.ReplyMode != "" || replyTo != "" {
		var err error
		replyTo, err = s.larkReplyTarget(c, replyTo, body.ReplyMode)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	files, err := loadInboxUploadFiles(body.Files)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	if c.Ext == larkxID && (sendMedia == "images" || sendMedia == "all") {
		// Feishu's image whitelist and empty-file rules only bind larkx;
		// other extensions with sendMedia "all" keep their own validation.
		if err := s.ext.validateLarkMedia(files, sendMedia == "all"); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	var personal *larkBotPersonalRoute
	if body.Personal {
		if (body.AIFooter != nil && *body.AIFooter) || len(files) != 0 || replyTo != "" || body.ReplyMode != "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "以本人身份只支持直接发送文字"})
			return
		}
		personal = s.ext.personalRoute(c)
		if personal == nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "飞书本人私聊不可用，可重新连接或选择以机器人发送"})
			return
		}
	}
	watchRuleID := strings.TrimSpace(body.WatchRuleID)
	watchMsgKey := strings.TrimSpace(body.WatchMsgKey)
	watchNoAIFooter := false
	if strings.TrimSpace(body.ReminderEntryID) != "" {
		sup := s.currentSuper()
		sup.mu.Lock()
		if entry, _ := sup.entryLocked(strings.TrimSpace(body.ReminderEntryID)); entry != nil && entry.InboxReminder != nil {
			// A watch draft answers the message it was drafted for; letting
			// the request pick another key would send the same draft twice.
			if rem := entry.InboxReminder; rem.WatchRuleID != "" {
				if (watchRuleID != "" && watchRuleID != rem.WatchRuleID) || (watchMsgKey != "" && watchMsgKey != rem.WatchMsgKey) {
					sup.mu.Unlock()
					writeJSON(w, http.StatusConflict, map[string]any{"error": "回复对应的消息与草稿不一致"})
					return
				}
				watchRuleID, watchMsgKey = rem.WatchRuleID, rem.WatchMsgKey
			}
			if watchRuleID == "" {
				watchRuleID = entry.InboxReminder.WatchRuleID
			}
			if watchMsgKey == "" {
				watchMsgKey = entry.InboxReminder.WatchMsgKey
			}
			watchNoAIFooter = entry.InboxReminder.WatchNoAIFooter
		}
		sup.mu.Unlock()
	}
	watchNoAIFooter = s.sup.resolveWatchNoAIFooter(watchRuleID, watchNoAIFooter)
	aiFooter := false
	if !noFooter {
		if body.AIFooter != nil {
			aiFooter = *body.AIFooter
		} else if watchRuleID != "" && !watchNoAIFooter && !body.Personal {
			aiFooter = true
		}
	}
	// For Feishu conversations with verifiable read positions, never blindly
	// mark the whole tail read on reply (which could mark unseen messages read
	// and race with outgoing message delivery). Sync only screen-visible and
	// replied-to messages instead.
	draft := outDraft{Entry: strings.TrimSpace(body.ReminderEntryID), Seen: body.Seen}
	if body.DraftDirect {
		draft.Footer = s.directDraftFooter(draft.Entry, c.Ext)
		aiFooter = draft.Footer != ""
	}
	useVisibleReplyRead := c.Ext == larkxID && c.ReadSource != nil && c.ReadSource.Stream == "m"
	if draft.Ref, err = s.claimDraft(r.Context(), body.draftClaim, text, draftDest{Conv: c.ID, Reply: replyTo, Mode: body.ReplyMode}); err != nil {
		writeDraftError(w, err)
		return
	}
	if draft.Ref == "" { // the message carries no draft, so this is a plain reply
		draft.Entry = ""
	}
	o, err := s.ext.sendInboxReplyInternal(c, text, aiFooter, s.sup.routerRunInfo(), files, replyTo, body.ReplyMode, personal, watchRuleID, watchMsgKey, draft, useVisibleReplyRead)
	if err != nil {
		s.sup.settleDraftSend(body.ReminderEntryID, draft.Ref, draftSend{State: draftFailed, Error: err.Error()}) // refused before anything was queued
		status := http.StatusConflict
		if errors.Is(err, errLarkCredential) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	s.ext.settleDraftOut(o)
	if useVisibleReplyRead {
		hasReadSnap := body.ReadPosition != nil || body.ReadSeenIDs != nil || body.ReadMessageID != ""
		if !hasReadSnap {
			if plan, ok := s.ext.store.markConvRead(c.ID); ok && plan.had && !plan.pending.at.IsZero() {
				s.ext.store.finishPendingReconcile(plan.conv.ID, plan.pending.at)
			}
		}
		s.applyInboxReplyRead(c, replyTo, body.ReplyMode, body.ReadMessageID, body.ReadPosition, body.ReadSeenIDs)
	}
	updated, _ := s.ext.store.conv(c.ID)
	if o.State == extproto.DeliveryFailed || o.State == extproto.DeliveryExpired {
		msg := o.Reason
		if msg == "" {
			msg = "发送失败"
		}
		writeJSON(w, 502, map[string]any{"error": msg, "ref": o.Ref, "state": o.State, "conv": s.convView(updated)})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok": true, "ref": o.Ref, "state": o.State, "reason": o.Reason,
		"message_id": o.MessageID, "conv": s.convView(updated),
	})
}
