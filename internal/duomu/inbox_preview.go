package duomu

import (
	"log"
	"net/http"
	"slices"
	"strings"
)

const inboxPreviewMessages = 8
const inboxPreviewText = 320

type inboxPreviewMessage struct {
	Text string `json:"text"`
}

// inboxConvPreview gives an opening drawer a small read-only view of what the
// hub has retained while the extension loads current messages and read state.
func (s *Server) inboxConvPreview(w http.ResponseWriter, c InboxConv) {
	ext := s.currentExt()
	msgs := []inboxPreviewMessage{}
	if c.On {
		err := loadRows(ext.store.db, `SELECT data FROM ext_msgs WHERE conv = ? ORDER BY at DESC LIMIT ?`,
			func(m *InboxMsg) {
				if m.Ref != "" || m.ThreadID != "" || m.RootID != "" || m.View != nil && m.View.Kind == "recalled" {
					return
				}
				if text := strings.TrimSpace(m.Text); text != "" {
					msgs = append(msgs, inboxPreviewMessage{Text: clip(text, inboxPreviewText)})
				}
			}, c.ID, inboxPreviewMessages)
		if err != nil {
			log.Printf("ext: read inbox preview: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "暂时无法读取本地预览"})
			return
		}
		slices.Reverse(msgs)
	}
	c = ext.displayConversation(c)
	conv := map[string]any{
		"id": c.ID, "ext": c.Ext, "chat": c.Chat, "name": c.Name,
		"kind": c.Kind, "preview": c.Preview, "avatar": ext.convAvatarPath(c),
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"conv": conv, "msgs": msgs, "local_preview": true})
}
