package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	capLarkInbox             = "lark_inbox"
	capLarkReadMessageStatus = "read_message_status"
	larkEmojiKeyMax          = 256
	larkUrgentUsersMax       = 200
	larkMembersLimitMax      = 200
	larkMembersQueryMax      = 128
	larkRecallUncertain      = "撤回结果不确定，请到飞书确认"
	larkForwardUncertain     = "没有收到转发回执，消息可能已经转发，请到飞书确认"
	larkUrgentUncertain      = "未收到加急回执，可能已发送，请到飞书确认"
)

var larkInboxID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var larkInboxNumericID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

func (s *Server) larkInboxRun(c InboxConv) *extRun {
	if c.Ext != larkxID || c.Kind == "doc" || c.Owner {
		return nil
	}
	run := s.currentExt().run(c.Ext)
	if run == nil || !run.running() || !run.man.has(capLarkInbox) {
		return nil
	}
	return run
}

func (s *Server) larkInboxMessageID(c InboxConv, id string) string {
	if ref, ok := strings.CutPrefix(id, "out:"); ok {
		o := s.currentExt().store.out(ref)
		if o == nil || o.Conv != c.ID || o.State != extproto.DeliverySent {
			return ""
		}
		id = o.MessageID
	}
	if !larkInboxID.MatchString(id) {
		return ""
	}
	return id
}

func (s *Server) larkReplyTarget(c InboxConv, id, mode string) (string, error) {
	if s.larkInboxRun(c) == nil {
		return "", fmt.Errorf("飞书扩展暂不支持这个回复方式")
	}
	switch mode {
	case "publish":
		if id == "" && c.Kind == "group" {
			return "", nil
		}
	case "quote", "create_topic", "comment":
		if mode == "quote" || c.Kind == "group" {
			if target := s.larkInboxMessageID(c, id); target != "" {
				// The connector checks the message's native chat membership before sending.
				return target, nil
			}
		}
	}
	return "", fmt.Errorf("无效的飞书回复目标")
}

func (s *Server) inboxLarkAction(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	var body struct {
		ID string `json:"id"`
		extproto.InboxLarkActionRequest
	}
	if !decode(w, r, &body) {
		return
	}
	c, ok := extHost.store.conv(body.ID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "找不到这个会话"})
		return
	}
	run := s.larkInboxRun(c)
	if run == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "飞书扩展暂不可用"})
		return
	}
	req := body.InboxLarkActionRequest
	req.ChatID = c.Chat
	if req.Action == "get_user_profile" {
		s.inboxLarkProfile(w, r, c, run, req)
		return
	}
	if req.MessageID != "" && req.Action != "recall" {
		req.MessageID = s.larkInboxMessageID(c, req.MessageID)
		if req.MessageID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "这条飞书消息暂不可操作"})
			return
		}
	}
	if req.Action == "urgent" && len(req.UserIDs) > larkUrgentUsersMax {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("单次加急最多选择 %d 人，请缩小范围", larkUrgentUsersMax)})
		return
	}
	if !validLarkInboxAction(req) ||
		(req.Action == "readers" || req.Action == "members") && c.Kind != "group" ||
		req.Action == "urgent" && c.Kind == "group" && len(req.UserIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的飞书消息或话题操作"})
		return
	}
	if req.Action == "forward" {
		dst, ok := extHost.store.conv(req.Target)
		if !ok || dst.Ext != c.Ext || dst.Owner || dst.Kind == "doc" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无法转发到这个会话"})
			return
		}
		req.Target = dst.Chat
	}
	ctx, cancel := context.WithTimeout(r.Context(), inboxActionWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	// Native action IDs are checked against the actual chat by the connector.
	if err := run.call(ctx, extproto.MInboxLarkAction, req, &res); err != nil {
		log.Printf("ext %s: inbox %s: %v", c.Ext, req.Action, err)
		var connectorErr *extproto.Error
		code, message := "", "飞书操作失败"
		if errors.As(err, &connectorErr) {
			code, message = connectorErr.Code, connectorErr.Message
		}
		if req.Action == "forward" && (code == extproto.ErrTimeout || code == extproto.ErrClosed || code == extproto.ErrUncertain) {
			code, message = extproto.ErrUncertain, larkForwardUncertain
		}
		if req.Action == "recall" && (code == extproto.ErrTimeout || code == extproto.ErrClosed) {
			code, message = extproto.ErrUncertain, larkRecallUncertain
		}
		if req.Action == "urgent" && (code == extproto.ErrTimeout || code == extproto.ErrClosed || code == extproto.ErrUncertain) {
			code, message = extproto.ErrUncertain, larkUrgentUncertain
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": message, "code": code})
		return
	}
	if req.Action == "readers" {
		if readers := res.GroupReaders; readers != nil {
			for _, group := range [][]extproto.LarkGroupReader{readers.Read, readers.Unread} {
				for i := range group {
					if strings.HasPrefix(group[i].Avatar, "https://") {
						group[i].Avatar = s.senderAvatarPath(c.ID, group[i].Avatar)
					} else {
						group[i].Avatar = ""
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if req.Action == "urgent_targets" {
		w.Header().Set("Cache-Control", "no-store")
		if targets := res.UrgentTargets; targets != nil {
			s.signLarkMemberAvatar(c.ID, targets.Peer)
			for i := range targets.Members {
				s.signLarkMemberAvatar(c.ID, &targets.Members[i])
			}
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if req.Action == "members" {
		w.Header().Set("Cache-Control", "no-store")
		for i := range res.Members {
			s.signLarkMemberAvatar(c.ID, &res.Members[i])
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	if req.Action == "urgent" {
		if res.Urgent != nil && res.Urgent.ChatterIDs == nil {
			res.Urgent.ChatterIDs = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "urgent": res.Urgent})
		return
	}
	if req.Action == "read_message" {
		w.Header().Set("Cache-Control", "no-store")
		msgs := mergeInboxRecent(c, []InboxMsg{}, res.Messages, nil, extHost.footer())
		for i := range msgs {
			s.inboxMessageURLs(c.ID, &msgs[i])
		}
		writeJSON(w, http.StatusOK, map[string]any{"msgs": msgs})
		return
	}
	if req.Action == "topic" {
		w.Header().Set("Cache-Control", "no-store")
		msgs := mergeInboxRecent(c, []InboxMsg{}, res.Messages, nil, extHost.footer())
		var commentBoundary *extproto.InboxReadBoundary
		for _, row := range msgs {
			if row.CommentBoundary != nil && strings.HasPrefix(row.CommentBoundary.Stream, "r:") &&
				(req.ThreadID == "" || row.CommentBoundary.Stream == "r:"+req.ThreadID) {
				commentBoundary = row.CommentBoundary
				break
			}
		}
		for i := range msgs {
			s.inboxMessageURLs(c.ID, &msgs[i])
			s.signInboxPosition(c, &msgs[i], commentBoundary)
		}
		writeJSON(w, http.StatusOK, map[string]any{"msgs": msgs})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) signLarkMemberAvatar(convID string, m *extproto.LarkChatMember) {
	if m == nil {
		return
	}
	if strings.HasPrefix(m.Avatar, "https://") {
		m.Avatar = s.senderAvatarPath(convID, m.Avatar)
	} else {
		m.Avatar = ""
	}
}

func validLarkInboxAction(req extproto.InboxLarkActionRequest) bool {
	if len(req.Leaders) != 0 || !validInboxLanguage(req.Lang) || req.Lang != "" && req.Action != "topic" && req.Action != "read_message" {
		return false
	}
	if req.ThreadID != "" && !larkInboxID.MatchString(req.ThreadID) {
		return false
	}
	if req.CommentID != "" && (req.Action != "topic" || !larkInboxID.MatchString(req.CommentID)) {
		return false
	}
	if req.Action != "urgent" && (req.UrgentType != "" || len(req.UserIDs) != 0) {
		return false
	}
	if req.Action != "members" && (req.Query != "" || req.Limit != 0) {
		return false
	}
	switch req.Action {
	case "recall", "readers", "urgent_targets":
		return larkInboxNumericID.MatchString(req.MessageID) && req.ThreadID == "" && req.Target == "" && req.Key == "" && req.Active == nil
	case "urgent":
		return larkInboxNumericID.MatchString(req.MessageID) && validLarkUrgentType(req.UrgentType) &&
			validLarkUserIDs(req.UserIDs) && req.ThreadID == "" && req.Target == "" && req.Key == "" && req.Active == nil
	case "members":
		return req.MessageID == "" && req.ThreadID == "" && req.Target == "" && req.Key == "" && req.Active == nil &&
			req.Limit >= 0 && req.Limit <= larkMembersLimitMax && utf8.ValidString(req.Query) && utf8.RuneCountInString(req.Query) <= larkMembersQueryMax
	case "reaction":
		return req.MessageID != "" && req.Active != nil && validLarkEmojiKey(req.Key) && req.Target == ""
	case "read_message":
		return req.MessageID != "" && req.ThreadID == "" && req.Target == "" && req.Key == "" && req.Active == nil
	case "topic":
		return (req.ThreadID != "" || req.MessageID != "") && req.Target == ""
	case "subscribe":
		return req.ThreadID != "" && req.Active != nil && req.Target == ""
	case "forward":
		return req.MessageID != "" && req.Target != ""
	default:
		return false
	}
}

func validLarkUrgentType(kind string) bool {
	return kind == "" || kind == "app" || kind == "sms" || kind == "phone"
}

func validLarkUserIDs(ids []string) bool {
	if len(ids) > larkUrgentUsersMax {
		return false
	}
	for _, id := range ids {
		if !larkInboxNumericID.MatchString(id) {
			return false
		}
	}
	return true
}

func validLarkEmojiKey(key string) bool {
	return key != "" && utf8.ValidString(key) && utf8.RuneCountInString(key) <= larkEmojiKeyMax &&
		strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) == -1
}
