package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxReadAllFirstSnapshotEdges(t *testing.T) {
	for _, mode := range []string{"history_fails_stale_poll", "read_state_fails_stale_poll", "successful_history_drops_source_mention", "second_click_misses_push"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "chat"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(read, tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{Account: "account", Stream: "m", Position: read,
					LastPosition: &tail, Badge: read, LastBadge: tail, SampleSource: "connector", SampledMS: sample}
			}
			poll := func(read, tail, sample int64, atMe bool) {
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(read, tail, sample), AtMe: &atMe}})
			}
			push := func(pos int64, at time.Time, atMe bool) InboxConv {
				t.Helper()
				id := fmt.Sprintf("message%d", pos)
				in := incomingMsg{Chat: chat, ChatKind: "dm", ID: id, Text: id, At: at, AtMe: atMe, Live: true}
				if mode != "read_state_fails_stale_poll" {
					in.LarkMessage.InboxPosition = &extproto.InboxPosition{Stream: "m", Position: pos, Badge: pos, Badged: true}
				}
				conv, _, err := h.fileIncoming(h.manifest(larkxID), in)
				if err != nil {
					t.Fatal(err)
				}
				return conv
			}
			blocked, release := make(chan struct{}), make(chan struct{})
			unblock := func(ctx context.Context) error {
				close(blocked)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			var states atomic.Int32
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadState:
					if states.Add(1) > 1 {
						return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 18, 2200)}}}, nil
					}
					if mode == "read_state_fails_stale_poll" {
						if err := unblock(ctx); err != nil {
							return nil, err
						}
						return nil, errors.New("read state unavailable")
					}
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 16, 2000)}}}, nil
				case extproto.MInboxRecent:
					if err := unblock(ctx); err != nil {
						return nil, err
					}
					if mode == "history_fails_stale_poll" {
						return nil, errors.New("history unavailable")
					}
					return firstReadHistory(chat, "message16", oldAt, boundary(10, 16, 2000), 16), nil
				default:
					return nil, fmt.Errorf("unexpected method %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)
			conv := push(16, oldAt, false)
			click := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))).WithContext(t.Context()))
				return w
			}
			check := func(phase string, unread int, atMe bool) {
				t.Helper()
				got, _ := h.store.conv(conv.ID)
				if got.Unread != unread || got.AtMe != atMe {
					t.Errorf("%s: got unread=%d at_me=%t, want %d/%t", phase, got.Unread, got.AtMe, unread, atMe)
				}
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- click() }()
			select {
			case <-blocked:
			case <-time.After(2 * time.Second):
				t.Fatal("first click did not reach the blocked request")
			}
			switch mode {
			case "successful_history_drops_source_mention":
				poll(16, 17, 2100, true)
			case "second_click_misses_push":
				push(17, time.Now(), true)
				poll(10, 17, 2100, true)
				push(18, time.Now(), true)
				if w := click(); w.Code != http.StatusOK {
					t.Errorf("second click status=%d: %s", w.Code, w.Body)
				}
				poll(10, 18, 2300, true)
				check("after second click", 0, false)
			default:
				push(17, time.Now(), true)
				poll(16, 16, 2100, false)
				check("while waiting", 1, true)
			}
			close(release)
			if w := <-done; w.Code != http.StatusOK {
				t.Fatalf("first click status=%d: %s", w.Code, w.Body)
			}
			if mode == "second_click_misses_push" {
				check("after first click returns", 0, false)
			} else {
				check("after first click returns", 1, true)
			}
			if mode == "history_fails_stale_poll" || mode == "read_state_fails_stale_poll" {
				poll(16, 16, 2400, false)
				check("after another lagging poll", 1, true)
			}
			poll(18, 18, 3000, false)
			check("after native read", 0, false)
		})
	}
}

func TestInboxReadAllExpiresUnpositionedPushes(t *testing.T) {
	for _, mode := range []string{"group_reply", "topic_group_first_snapshot", "legacy_first_snapshot"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "chat"
			stream, tail := "m", int64(17)
			if mode == "topic_group_first_snapshot" {
				stream = "t"
			}
			boundary := func(read, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{Account: "account", Stream: stream, Position: read,
					LastPosition: &tail, Badge: read, LastBadge: tail, SampleSource: "connector", SampledMS: sample}
			}
			poll := func(read, sample int64) {
				atMe := false
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(read, sample), AtMe: &atMe}})
			}
			push := func(id string, atMe bool, position *extproto.InboxPosition) (InboxConv, error) {
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "group", ID: id, Text: id, At: time.Now(), AtMe: atMe, Live: true,
					LarkMessage: extproto.LarkMessage{InboxPosition: position},
				})
				return conv, err
			}
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadState:
					if _, err := push("next", true, nil); err != nil {
						return nil, err
					}
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 2000)}}}, nil
				case extproto.MInboxRecent:
					return nil, errors.New("history unavailable")
				default:
					return nil, fmt.Errorf("unexpected method %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)
			conv, err := push("first", false, nil)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "group_reply" {
				poll(16, 1000)
			}
			w := httptest.NewRecorder()
			sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))).WithContext(t.Context()))
			if w.Code != http.StatusOK {
				t.Fatalf("click status=%d: %s", w.Code, w.Body)
			}
			if mode == "group_reply" {
				if _, err := push("reply", true, &extproto.InboxPosition{Stream: "m", Position: -1}); err != nil {
					t.Fatal(err)
				}
			}
			poll(17, 2100)
			if got, _ := h.store.conv(conv.ID); got.Unread != 1 || !got.AtMe {
				t.Fatalf("fresh push should survive a lagging poll: unread=%d at_me=%t", got.Unread, got.AtMe)
			}
			h.store.mu.Lock()
			for i := range h.store.convs[conv.ID].readPushes {
				h.store.convs[conv.ID].readPushes[i].arrived = time.Now().Add(-markReadReconcileTTL - time.Second)
			}
			if pending, ok := h.store.pendingRead[conv.ID]; ok {
				pending.at = time.Now().Add(-markReadReconcileTTL - time.Second)
				h.store.pendingRead[conv.ID] = pending
			}
			h.store.mu.Unlock()
			poll(17, 2200)
			if got, _ := h.store.conv(conv.ID); got.AppUnread != 0 || got.Unread != 0 || got.AtMe || len(got.readPushes) != 0 {
				t.Fatalf("poll should release expired push: app_unread=%d unread=%d at_me=%t pushes=%d", got.AppUnread, got.Unread, got.AtMe, len(got.readPushes))
			}
		})
	}
}

func TestInboxMarkReadClearsSourceMention(t *testing.T) {
	c := InboxConv{Ext: larkxID, sourceAtMe: true}
	st := extStore{}
	before := extproto.InboxReadBoundary{Account: "account", Stream: "m", LastBadge: 1}
	st.observeMarkReadLocked(&c, &before, nil)
	c.markRead()
	after := before
	after.LastBadge++
	st.observeMarkReadLocked(&c, &after, nil)
	if c.Unread != 1 || c.AtMe {
		t.Fatalf("new unread inherited pre-click mention: unread=%d at_me=%t", c.Unread, c.AtMe)
	}
}
