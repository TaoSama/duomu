package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxReadAllPreservesNewMessagesAcrossClick(t *testing.T) {
	for _, mode := range []string{"first_snapshot", "old_receipt", "old_periodic_snapshot"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "dm_click"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: 15, LastPosition: &tail,
					Badge: 15, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
				}
			}
			push := func(mid string) (InboxConv, error) {
				at := time.Now()
				if mid == "message16" {
					at = oldAt
				}
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, Live: true,
				})
				return conv, err
			}
			run := attachReadAllConnector(t, h, map[string]any{"read_back": mode == "old_receipt"}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch {
				case method == extproto.MReadMark && mode == "old_receipt":
					if conv, err := push("message17"); err != nil || conv.Unread != 1 {
						return nil, fmt.Errorf("post-click push: unread=%d, error=%v", conv.Unread, err)
					}
					receipt := boundary(16, 2000)
					receipt.Position, receipt.Badge = 16, 16
					return extproto.ReadMarked{Boundaries: map[string]*extproto.InboxReadBoundary{chat: receipt}}, nil
				case method == extproto.MReadState && mode == "first_snapshot":
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 2000)}}}, nil
				case method == extproto.MInboxRecent && mode == "first_snapshot":
					history := firstReadHistory(chat, "message16", oldAt, boundary(17, 2000), 16)
					// The source can report the same second for two different messages.
					newer := firstReadHistory(chat, "message17", oldAt, boundary(17, 2000), 17)
					history.Messages = append(history.Messages, newer.Messages...)
					return history, nil
				case method == extproto.MReadState && mode == "old_periodic_snapshot":
					return extproto.ReadStates{}, nil
				default:
					return nil, extproto.Errorf("unexpected", "unexpected %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)
			conv, err := push("message16")
			if err != nil {
				t.Fatal(err)
			}
			if mode != "first_snapshot" {
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(16, 1000)}})
			}
			w := httptest.NewRecorder()
			sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			if mode == "old_periodic_snapshot" {
				if conv, err := push("message17"); err != nil || conv.Unread != 1 {
					t.Fatalf("post-click push: unread=%d, error=%v", conv.Unread, err)
				}
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(16, 2000)}})
			}
			if got, _ := h.store.conv(conv.ID); got.Unread != 1 {
				t.Fatalf("post-click unread=%d, want 1", got.Unread)
			}
			for _, tail := range []int64{16, 17} {
				if mode == "first_snapshot" && tail == 16 {
					continue
				}
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(tail, 3000+tail)}})
				if got, _ := h.store.conv(conv.ID); got.Unread != 1 {
					t.Fatalf("unread after polling tail %d = %d, want 1", tail, got.Unread)
				}
			}
			read := boundary(17, 4000)
			read.Position, read.Badge = 17, 17
			h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: read}})
			if got, _ := h.store.conv(conv.ID); got.Unread != 0 {
				t.Fatalf("native read of message 17 left unread=%d, want 0", got.Unread)
			}
		})
	}
}

func firstReadHistory(chat, id string, at time.Time, boundary *extproto.InboxReadBoundary, badge int64) extproto.InboxRecentResult {
	return extproto.InboxRecentResult{
		History: &extproto.InboxHistory{Read: boundary},
		Messages: []extproto.Message{{
			ID: id, ChatID: chat, At: at.Format(time.RFC3339),
			LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{Stream: boundary.Stream, Badge: badge, Position: badge}},
		}},
	}
}
