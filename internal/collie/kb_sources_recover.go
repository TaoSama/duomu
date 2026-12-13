package collie

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

const (
	larkActionReadMessage = "read_message"
	// A detail page asks once when its excerpt opens; the cap and fan-out keep
	// one archive from flooding the Feishu connector.
	kbRecoverMaxLines    = 40
	kbRecoverParallel    = 4
	kbRecoverReadTimeout = 20 * time.Second
)

// kbRecoveredMessage is the part of a larkx read_message item the archive
// keeps: enough to prove it is the same line and to draw it natively.
type kbRecoveredMessage struct {
	ID         string                `json:"id"`
	ChatID     string                `json:"chat_id"`
	Sender     string                `json:"sender"`
	SenderName string                `json:"sender_name"`
	Text       string                `json:"text"`
	At         string                `json:"at"`
	View       *extproto.MessageView `json:"view"`
}

// kbRecoverSources reads back the originals of Feishu lines the archive kept
// only as text, through the extension's read-only read_message action. A
// result is kept only when it is the same message in the same chat with the
// same text as the archived line; a recalled, edited, unreachable or
// mismatched message leaves the archived text as it is.
func (s *Server) kbRecoverSources(w http.ResponseWriter, r *http.Request) {
	var in struct {
		After string `json:"after"` // resume after this line key
	}
	if !decode(w, r, &in) {
		return
	}
	obj, err := (&kbObjectStore{db: s.sup.db}).get(r.PathValue("id"))
	if err != nil || !obj.readable() {
		http.NotFound(w, r)
		return
	}
	views, err := s.kbSourceViews(obj)
	if err != nil {
		fail(w, err)
		return
	}
	// Lines are taken in a fixed key order and resumed after a cursor, so a
	// batch that stays unrecovered never hides the lines behind it.
	var pending []kbSourceView
	for _, v := range views {
		if v.Recoverable && v.line != nil && kbRecoverKey(v) > in.After {
			pending = append(pending, v)
		}
	}
	slices.SortFunc(pending, func(a, b kbSourceView) int { return strings.Compare(kbRecoverKey(a), kbRecoverKey(b)) })
	next := ""
	if len(pending) > kbRecoverMaxLines {
		pending = pending[:kbRecoverMaxLines]
		next = kbRecoverKey(pending[len(pending)-1])
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, kbRecoverParallel)
	recovered := 0
	var mu sync.Mutex
	for _, v := range pending {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			if s.kbRecoverLine(r.Context(), v) {
				mu.Lock()
				recovered++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if recovered > 0 {
		if views, err = s.kbSourceViews(obj); err != nil {
			fail(w, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"provenance": views, "recovered": recovered, "next": next})
}

func kbRecoverKey(v kbSourceView) string { return v.Ref + "\x00" + v.Locator }

func (s *Server) kbRecoverLine(ctx context.Context, v kbSourceView) bool {
	ctx, cancel := context.WithTimeout(ctx, kbRecoverReadTimeout)
	defer cancel()
	out, err := s.ext.doAs(ctx, larkxID, larkActionReadMessage,
		map[string]any{"chat": v.Conv.Chat, "message_id": v.Locator}, true)
	if err != nil || len(out.Items) == 0 {
		return false
	}
	var got kbRecoveredMessage
	if json.Unmarshal(out.Items[0], &got) != nil || got.View == nil || got.ID != v.Locator ||
		got.ChatID != v.Conv.Chat || !kbSameText(got.Text, v.line.Text) {
		return false
	}
	ev := *v.line
	ev.View, ev.SenderID = got.View, got.Sender
	if at, err := time.Parse(time.RFC3339, got.At); err == nil {
		ev.At = at
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return false
	}
	eventID := ev.Source + ":" + ev.Ref + ":" + ev.MsgID
	if _, err := s.sup.db.Exec(`UPDATE kb_outbox SET payload_json=? WHERE event_id=?`, string(payload), eventID); err != nil {
		log.Printf("knowledge-base: keep recovered source: %v", err)
		return false
	}
	return true
}
