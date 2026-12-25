package duomu

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const larkProfileMaxLeaders = 8
const larkProfileWait = 40 * time.Second

func validLarkProfileSource(c InboxConv, req extproto.InboxLarkActionRequest) bool {
	if !larkInboxNumericID.MatchString(c.Chat) || slices.Contains(c.Tags, "bot") ||
		req.ThreadID != "" || req.CommentID != "" || req.Target != "" || req.Key != "" || req.Active != nil ||
		len(req.Leaders) > larkProfileMaxLeaders || !validInboxLanguage(req.Lang) {
		return false
	}
	for _, id := range req.Leaders {
		if !larkInboxNumericID.MatchString(id) {
			return false
		}
	}
	return c.Kind == "dm" && req.MessageID == "" || c.Kind == "group" && larkInboxNumericID.MatchString(req.MessageID)
}

func (s *Server) inboxLarkProfile(w http.ResponseWriter, r *http.Request, c InboxConv, run *extRun, req extproto.InboxLarkActionRequest) {
	w.Header().Set("Cache-Control", "no-store")
	if !validLarkProfileSource(c, req) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效的飞书名片来源"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkProfileWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	if err := run.call(ctx, extproto.MInboxLarkAction, req, &res); err != nil || res.Profile == nil || s.larkInboxRun(c) != run {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "飞书名片暂不可用"})
		return
	}
	p := res.Profile
	p.Avatar = s.larkProfilePicture(c.ID, run, p.Avatar)
	p.Cover = s.larkProfilePicture(c.ID, run, p.Cover)
	for i := range p.SignatureParts {
		part := &p.SignatureParts[i]
		cipher := part.IconCipher
		part.IconCipher = nil
		if part.Icon != "" {
			if cipher != nil {
				part.Icon = s.profileIconPath(c.ID, run, part.Icon, cipher)
			} else {
				part.Icon = s.larkProfilePicture(c.ID, run, part.Icon)
			}
		}
	}
	if p.Leader != nil && !larkInboxNumericID.MatchString(p.Leader.ID) {
		p.Leader = nil
	}
	dmID := convID(c.Ext, p.DMID)
	p.DMID = ""
	if dm, ok := s.ext.store.conv(dmID); ok && dm.ID != c.ID && dm.Kind == "dm" && !dm.Owner &&
		!dm.Folded && !slices.Contains(dm.Tags, "bot") {
		p.DMID = dm.ID
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) larkProfilePicture(conv string, run *extRun, raw string) string {
	if raw == "" {
		return ""
	}
	url, err := avatarURL(run.man, raw)
	if err != nil {
		return ""
	}
	return s.senderAvatarPath(conv, url)
}
