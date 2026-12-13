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
	obj, err := (&kbObjectStore{db: s.kbResourceEngine().db}).get(r.PathValue("id"))
	if err != nil || !obj.readable() {
		http.NotFound(w, r)
		return
	}
	views, err := s.kbSourceViewsContext(r.Context(), obj)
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
		if views, err = s.kbSourceViewsContext(r.Context(), obj); err != nil {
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
	var got kbRecoveredMessage
	var err error
	if s.kbRemoteSources != nil {
		got, err = s.kbRemoteSources.recover(ctx, v)
	} else {
		host := s
		if s.kbSourceHost != nil {
			host = s.kbSourceHost
		}
		got, err = host.readKBSourceOriginal(ctx, v.Conv.ID, v.Locator)
	}
	if err != nil || got.View == nil || got.ID != v.Locator ||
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
	res, err := s.kbResourceEngine().db.ExecContext(ctx, `UPDATE kb_outbox SET payload_json=? WHERE event_id=? AND status IN (?,?)
		AND json_extract(payload_json,'$.Text')=?`, string(payload), eventID, kbOutboxStored, kbOutboxLegacyDone, v.line.Text)
	if err != nil {
		log.Printf("knowledge-base: keep recovered source: %v", err)
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

func (s *Server) readKBSourceOriginal(ctx context.Context, ref, locator string) (kbRecoveredMessage, error) {
	var got kbRecoveredMessage
	if s.ext == nil || s.ext.store == nil {
		return got, errKBSourceReply
	}
	conv, ok := s.ext.store.conv(ref)
	if !ok || conv.Ext != larkxID {
		return got, errKBSourceReply
	}
	out, err := s.ext.doAs(ctx, larkxID, larkActionReadMessage,
		map[string]any{"chat": conv.Chat, "message_id": locator}, true)
	if err != nil {
		return got, err
	}
	if len(out.Items) == 0 {
		return got, errKBSourceReply
	}
	if err := json.Unmarshal(out.Items[0], &got); err != nil {
		return got, err
	}
	return got, nil
}
