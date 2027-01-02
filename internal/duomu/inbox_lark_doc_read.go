package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/TaoSama/duomu/internal/extproto"
)

func (h *extHost) larkDocReadBack() bool {
	on, ok := h.setting(larkxID).Config["doc_read_back"].(bool)
	return !ok || on
}

func (s *Server) prepareLarkDocRead(c InboxConv, ifCurrent *inboxReadPosition) (map[string][]string, error) {
	extHost := s.currentExt()
	var pending map[string][]string
	if c.Doc != nil && extHost.larkDocReadBack() {
		pending = make(map[string][]string)
	}
	if err := extHost.store.changeLarkDocRead(c.ID, "", ifCurrent, nil, pending); err != nil {
		return nil, err
	}
	return pending, nil
}

func (s *Server) syncLarkDocFeeds(ctx context.Context, c InboxConv, pending map[string][]string) error {
	var syncErr error
	for feed, ids := range pending {
		source := *c.Doc
		source.FeedID = feed
		res, err := s.callLarkDoc(ctx, c, extproto.LarkDocRequest{Action: "read_many", Source: source, Notices: ids})
		if err == nil && res.Status != "read" {
			err = extproto.Errorf("uncertain", "飞书未确认已读")
		}
		if err == nil {
			err = s.currentExt().store.changeLarkDocRead(c.ID, "", nil, ids, nil)
		}
		if err != nil {
			log.Printf("inbox: sync document read %s: %v", c.ID, err)
			syncErr = errLarkDocReadSync
		}
	}
	return syncErr
}

func (s *Server) markLarkDocRead(ctx context.Context, c InboxConv, ifCurrent *inboxReadPosition) error {
	pending, err := s.prepareLarkDocRead(c, ifCurrent)
	if err != nil {
		return err
	}
	return s.syncLarkDocFeeds(ctx, c, pending)
}

var errLarkDocReadSync = errors.New("Duomu 已标为已读，飞书已读尚未确认。重新打开文档可重试。")

func (s *Server) writeLarkDocRead(w http.ResponseWriter, r *http.Request, c InboxConv, ifCurrent *inboxReadPosition) {
	if !s.currentExt().showLarkDoc(c) {
		docError(w, http.StatusNotFound, "找不到这个文档", "")
		return
	}
	if err := s.markLarkDocRead(r.Context(), c, ifCurrent); err != nil {
		switch {
		case errors.Is(err, errInboxReadChanged):
			docError(w, http.StatusConflict, err.Error(), "")
		case errors.Is(err, errLarkDocReadSync):
			docError(w, http.StatusBadGateway, err.Error(), "")
		default:
			log.Printf("inbox: mark document read: %v", err)
			docError(w, http.StatusInternalServerError, "未能标为已读", "")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"read": 1})
}
