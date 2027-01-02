package duomu

import (
	"context"
	"net/http"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Feishu links shown as cards in chat get the same preview as links in the
// inbox's Feishu conversations: the extension looks them up with its sign-in.
const (
	capLarkLinkCards  = "lark_link_cards"
	maxLarkLinkCards  = 20
	larkLinkCardsWait = 15 * time.Second
	larkLinkCardKind  = "link-card"
)

// larkLinkCard is the inbox's link-card message node (inbox-message.js).
type larkLinkCard struct {
	Kind      string `json:"kind"`
	URL       string `json:"url"`
	Text      string `json:"text,omitempty"`
	Tone      string `json:"tone,omitempty"`
	Name      string `json:"name,omitempty"`
	Meta      string `json:"meta,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Options   []struct {
		Text  string `json:"text"`
		Value string `json:"value,omitempty"`
	} `json:"options,omitempty"`
	// Resolved: Feishu answered for this link; otherwise the card only names its type.
	Resolved bool `json:"resolved"`
}

func (s *Server) superLarkArtifactCards(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	if !s.larkArtifactsEnabled() {
		writeLarkArtifactReadError(w, larkReadError(http.StatusNotFound, "飞书链接产物不可用"))
		return
	}
	var req struct {
		URLs []string `json:"urls"`
	}
	if !decode(w, r, &req) {
		return
	}
	asked := map[string]bool{}
	var urls []string
	for _, raw := range req.URLs {
		if u := larkDocURL(raw); u == raw && !asked[u] && len(urls) < maxLarkLinkCards {
			asked[u] = true
			urls = append(urls, u)
		}
	}
	cards := []larkLinkCard{}
	if len(urls) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"cards": cards})
		return
	}
	unavailable := larkReadError(http.StatusServiceUnavailable, "飞书链接预览暂不可用")
	run := s.currentExt().run(larkxID)
	if run == nil || !run.running() || !run.man.has(capLarkLinkCards) {
		writeLarkArtifactReadError(w, unavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), larkLinkCardsWait)
	defer cancel()
	var out struct {
		Cards []larkLinkCard `json:"cards"`
	}
	if err := run.call(ctx, extproto.MLarkLinkCards, extproto.LarkLinkCardsRequest{Contribution: run.contribution(), URLs: urls}, &out); err != nil {
		writeLarkArtifactReadError(w, unavailable)
		return
	}
	for _, card := range out.Cards {
		if card.Kind == larkLinkCardKind && asked[card.URL] {
			cards = append(cards, card)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards})
}
