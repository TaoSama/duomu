package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const capInboxItems = "inbox_items"

type inboxItemChannel struct {
	CanRead  bool            `json:"can_read,omitempty"`
	ReadBack bool            `json:"read_back,omitempty"`
	Label    string          `json:"label"`
	IconURL  string          `json:"icon_url,omitempty"`
	On       bool            `json:"on"`
	Settings map[string]any  `json:"settings,omitempty"`
	View     json.RawMessage `json:"view,omitempty"`
	Error    string          `json:"error,omitempty"`
}

func (s *Server) inboxItemChannel(w http.ResponseWriter, r *http.Request) {
	id, op := r.PathValue("ext"), r.PathValue("op")
	h := s.currentExt()
	m, set := h.manifest(id), h.setting(id)
	if m == nil || !m.has(capInboxItems) || !set.Enabled {
		writeJSON(w, 404, map[string]string{"error": "请先在接入开启这个扩展"})
		return
	}
	var method string
	wait := 35 * time.Second
	switch op {
	case "sync":
		method, wait = extproto.MInboxItemsSync, 125*time.Second
	case "import-issue":
		if id != managedGitHubID || !m.has(extproto.CapGitHubIssueImport) {
			writeJSON(w, 404, map[string]string{"error": "这个扩展不支持导入 GitHub Issue"})
			return
		}
		method = extproto.MGitHubIssueImport
	case "detail":
		method = extproto.MInboxItemsDetail
	case "read":
		if !m.has(extproto.CapInboxItemsRead) {
			writeJSON(w, 404, map[string]string{"error": "没有这个收件箱操作"})
			return
		}
		method = extproto.MInboxItemsRead
	case "mark":
		method = extproto.MInboxItemsMark
	case "comment":
		if set.NoWrites {
			writeJSON(w, 403, map[string]string{"error": "这个扩展的写入已在接入关闭"})
			return
		}
		method = extproto.MInboxItemsComment
	default:
		writeJSON(w, 404, map[string]string{"error": "没有这个收件箱操作"})
		return
	}
	var params json.RawMessage
	if !decode(w, r, &params) {
		return
	}
	parent, draftID, draftRef := r.Context(), "", ""
	if op == "comment" {
		raw, claim, text, err := splitDraftComment(params)
		if err == nil {
			check, cancel := context.WithTimeout(parent, contextLiveTimeout)
			err = s.checkDraftComment(check, id, claim, raw)
			cancel()
		}
		if err == nil {
			draftRef, err = s.currentSuper().claimDraftSend(claim, text)
		}
		if err != nil {
			writeDraftError(w, err)
			return
		}
		if params = raw; draftRef != "" { // the message carries a draft
			draftID = claim.ReminderEntryID
			parent = context.WithoutCancel(parent) // its outcome must be known even if the page goes away
		}
	}
	ctx, cancel := context.WithTimeout(parent, wait)
	defer cancel()
	var read extproto.InboxItemsRead
	if op == "read" {
		if json.Unmarshal(params, &read) != nil || read.Login == "" || len(read.Items) == 0 {
			writeJSON(w, 400, map[string]string{"error": "无效的事项参数"})
			return
		}
		for i := range read.Items {
			read.Items[i].NoticeAt = nil
		}
		read.AllowBack = nil
		if m.has(extproto.CapInboxItemsReadReplay) {
			allow := inboxItemReadBack(h.manifest(id), h.setting(id))
			read.AllowBack = &allow
		}
		raw, err := json.Marshal(read)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "未能标为已读"})
			return
		}
		params = raw
	}
	out, err := h.Call(ctx, id, method, params)
	if draftRef != "" {
		var receipt struct{ OK bool }
		confirmed := err == nil && json.Unmarshal(out, &receipt) == nil && receipt.OK // what the extension answers a posted comment
		err = draftCallError(draftID, err, confirmed, commentRefused)
		s.settleDraftCall(draftID, draftRef, "", err)
	}
	if err != nil {
		status := http.StatusBadGateway
		if extproto.IsCode(err, extproto.ErrInvalidParams) {
			status = http.StatusBadRequest
		}
		if op == "comment" && inboxCommentUncertain(err) {
			writeJSON(w, status, map[string]string{"code": extproto.ErrUncertain, "error": "评论结果不明，请先到 GitHub 核对是否已发布。"})
			return
		}
		var rpcErr *extproto.Error
		if errors.As(err, &rpcErr) {
			writeJSON(w, status, map[string]string{"code": rpcErr.Code, "error": rpcErr.Message})
		} else {
			writeJSON(w, status, map[string]string{"error": err.Error()})
		}
		return
	}
	if op != "detail" {
		h.refreshInboxItemsAfterWrite(r.Context(), id)
	}
	if op == "read" {
		var result extproto.InboxItemsReadResult
		if err := json.Unmarshal(out, &result); err != nil {
			writeJSON(w, 502, map[string]string{"error": "未能读取已读结果"})
			return
		}
		if len(result.ReadBack) > 0 && inboxItemReadBack(h.manifest(id), h.setting(id)) {
			go h.readInboxItemsBack(context.Background(), id, read.Login, result.ReadBack)
		}
		result.ReadBack = nil
		writeJSON(w, 200, result)
		return
	}
	writeJSON(w, 200, out)
}

func inboxItemReadBack(m *ExtManifest, set ExtSetting) bool {
	return m != nil && set.Enabled && !set.NoWrites && m.has(extproto.CapInboxItemsRead) && m.readBack(set.Config)
}

func (r *extRun) replayInboxItemReads(ctx context.Context) {
	id := r.man.ID
	if !r.man.has(extproto.CapInboxItemsReadReplay) || !r.running() ||
		!inboxItemReadBack(r.h.manifest(id), r.h.setting(id)) {
		return
	}
	var pending extproto.InboxItemsRead
	if err := r.call(ctx, extproto.MInboxItemsReadPending, r.contribution(), &pending); err != nil {
		if ctx.Err() == nil {
			log.Printf("ext %s: pending inbox item reads: %v", id, err)
		}
		return
	}
	r.h.readInboxItemsBack(ctx, id, pending.Login, pending.Items)
}

func (h *extHost) readInboxItemsBack(parent context.Context, id, login string, items []extproto.InboxItemRead) {
	const batchSize = 4
	for batch := range slices.Chunk(items, batchSize) {
		if !inboxItemReadBack(h.manifest(id), h.setting(id)) {
			return
		}
		ctx, cancel := context.WithTimeout(parent, extCallWait)
		out, err := h.Call(ctx, id, extproto.MReadMark, extproto.InboxItemsRead{Login: login, Items: batch})
		cancel()
		if err != nil {
			log.Printf("ext %s: mark inbox items read: %v", id, err)
			return
		}
		var result struct {
			extproto.ReadMarked
			Stopped bool `json:"stopped"`
		}
		if err := json.Unmarshal(out, &result); err != nil {
			log.Printf("ext %s: mark inbox items read: %v", id, err)
			return
		}
		if len(result.Failed) > 0 {
			log.Printf("ext %s: marked %d inbox items read, %d not: %v", id, len(result.Marked), len(result.Failed), result.Failed)
		}
		if result.Stopped {
			return
		}
	}
}

// A lost reply can leave a comment posted even though the request failed.
func inboxCommentUncertain(err error) bool {
	return extproto.IsCode(err, extproto.ErrUncertain) ||
		extproto.IsCode(err, extproto.ErrTimeout) ||
		extproto.IsCode(err, extproto.ErrClosed)
}
