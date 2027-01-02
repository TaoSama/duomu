package duomu

import (
	"log"
	"net/http"
)

func (s *Server) inboxPin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Pinned *bool  `json:"pinned"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.ID == "" || body.Pinned == nil {
		writeJSON(w, 400, map[string]any{"error": "缺少会话或置顶状态"})
		return
	}
	c, ok, err := s.currentExt().store.changeConv(body.ID, func(c *InboxConv) error {
		c.Pinned = *body.Pinned
		return nil
	})
	switch {
	case err != nil:
		log.Printf("ext: save conversation pin: %v", err)
		writeJSON(w, 500, map[string]any{"error": "未能保存置顶状态"})
	case !ok:
		writeJSON(w, 404, map[string]any{"error": "没有这个会话"})
	default:
		writeJSON(w, 200, map[string]any{"pinned": c.Pinned})
	}
}
