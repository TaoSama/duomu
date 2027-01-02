package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkArtifactReadRequest struct {
	Task         string `json:"task,omitempty"`
	Artifact     string `json:"artifact,omitempty"`
	Share        string `json:"share,omitempty"`
	Conv         string `json:"conv,omitempty"`
	MessageID    string `json:"message_id,omitempty"`
	Lang         string `json:"lang,omitempty"`
	ArchiveProof string `json:"archive_proof,omitempty"`
	Entry        string `json:"entry,omitempty"`   // a Duomu chat entry that attached or linked URL
	Session      string `json:"session,omitempty"` // an agent session whose message linked URL
	URL          string `json:"url,omitempty"`
	// Sheet reads another worksheet of the same workbook the source shares.
	Sheet string `json:"sheet,omitempty"`
}

func (s *Server) superLarkArtifactRead(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	var req larkArtifactReadRequest
	if !decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(withLarkReaderPrincipal(r.Context(), s.readerDevice(r)), larkArtifactReadTimeout)
	defer cancel()
	ref, err := s.resolveLarkArtifactSource(ctx, req)
	if err == nil && !s.larkArtifactsEnabled() {
		err = larkReadError(http.StatusNotFound, "飞书链接产物不可用")
	}
	if err == nil && req.Sheet != "" {
		ref, err = withLarkWorksheet(ref, req.Sheet)
	}
	var result larkArtifactReadResult
	if err == nil {
		result, err = s.readLarkArtifact(ctx, ref)
	}
	// Disabling or uninstalling while a read is in flight revokes the result,
	// not just the entry point. No response body or label is retained here.
	if err == nil && !s.larkArtifactsEnabled() {
		err = larkReadError(http.StatusNotFound, "飞书链接产物不可用")
	}
	if err != nil {
		var readErr *larkArtifactReadError
		if errors.As(err, &readErr) && readErr.status == http.StatusForbidden && ref.canonical != "" && larkApplyPermKinds[ref.kind] {
			writeJSON(w, readErr.status, map[string]any{
				"error":            readErr.text,
				"code":             "permission_denied",
				"permission_apply": s.larkPermMetaForForbidden(r.Context(), ref.canonical),
			})
			return
		}
		writeLarkArtifactReadError(w, err)
		return
	}
	s.clearLarkPermApplied(ref.canonical)
	writeJSON(w, http.StatusOK, result)
}

func writeLarkArtifactReadError(w http.ResponseWriter, err error) {
	var readErr *larkArtifactReadError
	if errors.As(err, &readErr) {
		writeJSON(w, readErr.status, map[string]string{"error": readErr.text})
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": "飞书内容读取失败"})
}

func (s *Server) resolveLarkArtifactSource(ctx context.Context, req larkArtifactReadRequest) (larkArtifactRef, error) {
	taskForm := req.Task != "" || req.Artifact != "" || req.Share != ""
	entryForm, sessionForm := req.Entry != "", req.Session != ""
	messageForm := req.Conv != "" || req.MessageID != "" || (req.URL != "" && !entryForm && !sessionForm)
	forms := 0
	for _, form := range []bool{taskForm, messageForm, entryForm, sessionForm} {
		if form {
			forms++
		}
	}
	if forms != 1 {
		return larkArtifactRef{}, larkReadError(http.StatusBadRequest, "请指定唯一的任务或消息来源")
	}
	if entryForm || sessionForm {
		ref, ok := parseLarkArtifact(req.URL)
		if !ok {
			return larkArtifactRef{}, larkReadError(http.StatusUnprocessableEntity, "不是可读取的飞书链接")
		}
		if entryForm {
			return ref, s.verifyLarkArtifactEntry(req.Entry, ref)
		}
		// Agent transcripts stay on the machine that ran the session, so the
		// hub cannot match the message here. The document ACL is still the
		// owner's own Feishu user OAuth (larkArtifactCommand).
		if len(req.Session) > maxLarkSessionID || strings.IndexFunc(req.Session, unicode.IsControl) >= 0 {
			return larkArtifactRef{}, larkReadError(http.StatusBadRequest, "会话来源参数不正确")
		}
		return ref, nil
	}
	if taskForm {
		if req.Task == "" || req.Artifact == "" || req.Share == "" {
			return larkArtifactRef{}, larkReadError(http.StatusBadRequest, "任务来源参数不完整")
		}
		return s.resolveTaskLarkArtifact(ctx, req.Task, req.Artifact, req.Share)
	}
	if req.Conv == "" || req.MessageID == "" || req.URL == "" {
		return larkArtifactRef{}, larkReadError(http.StatusBadRequest, "消息来源参数不完整")
	}
	if !validInboxLanguage(req.Lang) {
		return larkArtifactRef{}, larkReadError(http.StatusBadRequest, "无效的收件箱语言")
	}
	ref, ok := parseLarkArtifact(req.URL)
	if !ok {
		return larkArtifactRef{}, larkReadError(http.StatusUnprocessableEntity, "不是可读取的飞书链接")
	}
	if !s.validKBReaderLink(ctx, req, ref) {
		// A link issued by the archive is void with its source, even if the
		// message could still be found elsewhere.
		if req.ArchiveProof != "" {
			return larkArtifactRef{}, larkReadError(http.StatusNotFound, "这个来源已不可用，请从消息里重新打开")
		}
		if err := s.verifyLarkArtifactMessage(req.Conv, req.MessageID, ref.share.URL); err != nil {
			var readErr *larkArtifactReadError
			if !errors.As(err, &readErr) || readErr.status != http.StatusNotFound ||
				!s.verifyNativeLarkArtifactMessage(ctx, req, ref.share.URL) {
				return larkArtifactRef{}, err
			}
		}
	}
	return ref, nil
}

func (s *Server) resolveTaskLarkArtifact(ctx context.Context, path, artifactID, shareID string) (larkArtifactRef, error) {
	curSup := s.currentSuper()
	if curSup == nil {
		return larkArtifactRef{}, larkReadError(http.StatusServiceUnavailable, "暂时无法核对任务来源")
	}
	task, worker, _, err := curSup.taskDeliverySnapshot(path)
	if err != nil {
		if errors.Is(err, errTaskMissing) {
			return larkArtifactRef{}, larkReadError(http.StatusNotFound, "找不到任务中的分享位置")
		}
		return larkArtifactRef{}, larkReadError(http.StatusServiceUnavailable, "暂时无法核对任务来源")
	}
	if worker == nil {
		return larkArtifactRef{}, larkReadError(http.StatusNotFound, "找不到任务中的分享位置")
	}
	req := worker.request(task.DeliveryCursor)
	req.WorkOnly = true
	delivery, _, err := s.lookupTaskDelivery(ctx, worker.Machine, req)
	if err != nil {
		return larkArtifactRef{}, larkReadError(http.StatusServiceUnavailable, "暂时无法核对任务来源")
	}
	for _, artifact := range delivery.ExternalArtifacts {
		if artifact.Provider != larkProvider || artifact.ID != artifactID {
			continue
		}
		for _, share := range artifact.Shares {
			if share.ID != shareID {
				continue
			}
			ref, ok := parseLarkArtifact(share.URL)
			if ok && ref.id == artifactID && ref.share.ID == shareID {
				return ref, nil
			}
		}
	}
	return larkArtifactRef{}, larkReadError(http.StatusNotFound, "找不到任务中的分享位置")
}

// verifyLarkArtifactEntry checks that one of Duomu's own chat replies
// attached the document with `reply --file` or linked it in its text, so the
// reader only follows documents Duomu sent. Documents compare by canonical
// URL: a token that merely prefixes a linked one does not match.
func (s *Server) verifyLarkArtifactEntry(id string, ref larkArtifactRef) error {
	sup := s.currentSuper()
	if sup == nil {
		return larkReadError(http.StatusServiceUnavailable, "暂时无法核对消息来源")
	}
	sup.mu.Lock()
	var text string
	var links []string
	e, _, err := sup.lookupEntryLocked(id)
	if err != nil {
		sup.mu.Unlock()
		log.Printf("lark reader: check entry %s: %v", id, err)
		return larkReadError(http.StatusServiceUnavailable, "暂时无法核对消息来源")
	}
	found := e != nil && !e.Removed && e.Role == "collie" && isReplyFileThread(e.Thread)
	if found {
		text = e.Text
		for _, f := range e.Files {
			if f.Provider == larkProvider {
				links = append(links, f.URL)
			}
		}
	}
	sup.mu.Unlock()
	if found {
		links = append(links, larkTextLinks(text)...)
		found = slices.ContainsFunc(links, func(raw string) bool {
			linked, ok := parseLarkArtifact(raw)
			return ok && linked.canonical == ref.canonical
		})
	}
	if !found {
		return larkReadError(http.StatusNotFound, "该链接不属于此消息")
	}
	return nil
}

// maxLarkSessionID bounds the session label a session-source read carries.
const maxLarkSessionID = 256

// larkTextURL finds links the way the web renders bare ones
// (web/markdown.js): ASCII URL characters only, so CJK text and full-width
// punctuation end a link, and Markdown brackets end it too.
var larkTextURL = regexp.MustCompile("https://[^\\x00-\\x20\\x7f-\\x{10FFFF}<>\"'`()\\[\\]]+")

// larkTextLinks lists the links in text with sentence punctuation trimmed.
func larkTextLinks(text string) []string {
	found := larkTextURL.FindAllString(text, -1)
	for i, raw := range found {
		found[i] = strings.TrimRight(raw, ".,;:!?")
	}
	return found
}

func (s *Server) verifyLarkArtifactMessage(conv, id, rawURL string) error {
	extHost := s.currentExt()
	if !strings.HasPrefix(conv, larkxID+":") || extHost == nil || s.currentExt().store == nil {
		return larkReadError(http.StatusNotFound, "找不到消息中的分享位置")
	}
	var message *InboxMsg
	err := loadRows(extHost.store.db, `SELECT data FROM ext_msgs WHERE conv = ? AND id = ?`, func(m *InboxMsg) {
		copy := *m
		message = &copy
	}, conv, id)
	if err != nil {
		return larkReadError(http.StatusServiceUnavailable, "暂时无法核对消息来源")
	}
	quoted := message != nil && message.ReplyQuote != nil && larkTextContainsURL(message.ReplyQuote.Summary, rawURL)
	if message == nil || !quoted && !larkMessageContainsURL(message.Text, message.View, rawURL, 0) {
		return larkReadError(http.StatusNotFound, "该链接不属于此消息")
	}
	return nil
}

func (s *Server) verifyNativeLarkArtifactMessage(ctx context.Context, req larkArtifactReadRequest, rawURL string) bool {
	extHost := s.currentExt()
	if extHost == nil || s.currentExt().store == nil || !strings.HasPrefix(req.Conv, larkxID+":") {
		return false
	}
	conv, ok := extHost.store.conv(req.Conv)
	if !ok || !larkInboxNumericID.MatchString(conv.Chat) {
		return false
	}
	id := s.larkInboxMessageID(conv, req.MessageID)
	run := s.larkInboxRun(conv)
	if run == nil || !larkInboxNumericID.MatchString(id) {
		return false
	}
	// Closed conversations only keep their list summary. Verify the displayed
	// source against the connector, without retaining the message in the hub.
	ctx, cancel := context.WithTimeout(ctx, inboxRecentWait)
	defer cancel()
	var result extproto.InboxLarkActionResult
	err := run.call(ctx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
		Action: "read_message", ChatID: conv.Chat, MessageID: id, Lang: req.Lang,
	}, &result)
	if err != nil || s.larkInboxRun(conv) != run {
		return false
	}
	return slices.ContainsFunc(result.Messages, func(message extproto.Message) bool {
		return message.ID == id && message.ChatID == conv.Chat &&
			((message.ReplyQuote != nil && larkTextContainsURL(message.ReplyQuote.Summary, rawURL)) ||
				larkMessageContainsURL(message.Text, message.View, rawURL, 0))
	})
}

func larkTextContainsURL(text, rawURL string) bool {
	return strings.Contains(text, rawURL) && slices.Contains(larkTextLinks(text), rawURL)
}

func larkMessageContainsURL(text string, view *extproto.MessageView, rawURL string, depth int) bool {
	if larkTextContainsURL(text, rawURL) {
		return true
	}
	if view == nil || depth > 32 {
		return false
	}
	if larkTextContainsURL(view.Title, rawURL) || larkTextContainsURL(view.Subtitle, rawURL) || view.URL == rawURL {
		return true
	}
	var visit func([]extproto.MessageNode, int) bool
	visit = func(nodes []extproto.MessageNode, level int) bool {
		if level > 32 {
			return false
		}
		for _, node := range nodes {
			if node.URL == rawURL || larkTextContainsURL(node.Text, rawURL) || larkTextContainsURL(node.Value, rawURL) ||
				larkTextContainsURL(node.Action, rawURL) || visit(node.Children, level+1) {
				return true
			}
			for _, option := range node.Options {
				if option.URL == rawURL || larkTextContainsURL(option.Text, rawURL) || larkTextContainsURL(option.Value, rawURL) || larkTextContainsURL(option.Action, rawURL) {
					return true
				}
			}
		}
		return false
	}
	if visit(view.Nodes, depth) {
		return true
	}
	if view.Forward != nil {
		for _, entry := range view.Forward.Entries {
			if larkMessageContainsURL(entry.Text, entry.View, rawURL, depth+1) {
				return true
			}
		}
	}
	return false
}

// withLarkWorksheet points a shared workbook at another of its worksheets;
// the cell range of the original share no longer applies.
func withLarkWorksheet(ref larkArtifactRef, sheetID string) (larkArtifactRef, error) {
	if !larkObjectToken.MatchString(sheetID) || ref.kind != "sheet" && ref.kind != "wiki" {
		return ref, larkReadError(http.StatusBadRequest, "工作表参数无效")
	}
	u, err := url.Parse(ref.share.URL)
	if err != nil {
		return ref, larkReadError(http.StatusUnprocessableEntity, "表格分享链接无效")
	}
	query := u.Query()
	query.Set("sheet", sheetID)
	query.Del("range")
	u.RawQuery, u.Fragment = query.Encode(), ""
	// The open-in-Feishu links follow the worksheet the reader shows.
	raw := u.String()
	ref.share.URL, ref.share.BrowserURL, ref.share.DesktopAppURL = raw, larkJumpURL(raw), raw
	ref.share.AppURL = larkAppLinkBase + url.QueryEscape(raw)
	return ref, nil
}
