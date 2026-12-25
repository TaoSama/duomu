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

func TestInboxReadAllUnresolvedFirstSnapshotDoesNotBlockNativeRead(t *testing.T) {
	for _, mode := range []string{"history_error", "source_already_read", "source_already_read_no_history", "read_convs"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "dm_unresolved"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
					Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
				}
			}
			push := func(mid string, at time.Time) InboxConv {
				t.Helper()
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, Live: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return conv
			}
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch {
				case method == extproto.MReadState && mode == "history_error":
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}}}, nil
				case method == extproto.MInboxRecent && (mode == "history_error" || mode == "source_already_read_no_history"):
					return nil, extproto.Errorf("unavailable", "history unavailable")
				case method == extproto.MReadState && (mode == "source_already_read" || mode == "source_already_read_no_history"):
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(16, 16, 16, 2000)}}}, nil
				case method == extproto.MInboxRecent && mode == "source_already_read":
					return firstReadHistory(chat, "message16", oldAt, boundary(16, 16, 16, 2000), 16), nil
				default:
					return nil, extproto.Errorf("unexpected", "unexpected %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

			conv := push("message16", oldAt)
			if before, _ := h.store.conv(conv.ID); before.ReadSource != nil || before.Unread != 1 {
				t.Fatalf("expected brand-new conv with nil ReadSource, got %+v", before)
			}

			if mode == "read_convs" {
				marked, failed := h.readConvs([]string{conv.ID})
				if len(marked) != 1 || len(failed) != 0 {
					t.Fatalf("readConvs = (%v, %v), want 1 marked", marked, failed)
				}
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}})
			} else {
				w := httptest.NewRecorder()
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d: %s", w.Code, w.Body.String())
				}
			}

			hasPending := func() bool {
				h.store.mu.Lock()
				defer h.store.mu.Unlock()
				_, ok := h.store.pendingRead[conv.ID]
				return ok
			}
			if mode != "source_already_read" && hasPending() {
				t.Fatalf("mode %s left unresolved pendingRead entry lingering", mode)
			}

			push("message17", time.Now())
			if mode == "source_already_read" {
				// A stale poll at the click-time tail must still preserve message17.
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(16, 16, 16, 2500)}})
				if got, _ := h.store.conv(conv.ID); got.Unread != 1 {
					t.Fatalf("stale poll dropped post-click message17: unread=%d, want 1", got.Unread)
				}
			}

			// Reading message17 natively in Feishu must clear local unread immediately.
			h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 3000)}})
			if got, _ := h.store.conv(conv.ID); got.Unread != 0 {
				t.Fatalf("native read of message17 left unread=%d, want 0 (conv=%+v)", got.Unread, got)
			}
			if hasPending() {
				t.Fatalf("mode %s still retained pendingRead after native read of message17", mode)
			}
		})
	}
}

func TestInboxReadAllFirstSnapshotWithConcurrentNewerSampleDoesNotRebound(t *testing.T) {
	for _, withPostClickPush := range []bool{false, true} {
		t.Run(fmt.Sprintf("post_click_push=%t", withPostClickPush), func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "dm_concurrent_sample"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
					Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
				}
			}
			push := func(mid string, at time.Time) InboxConv {
				t.Helper()
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, Live: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return conv
			}

			recentStarted := make(chan struct{})
			releaseRecent := make(chan struct{})
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadState:
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}}}, nil
				case extproto.MInboxRecent:
					close(recentStarted)
					<-releaseRecent
					return firstReadHistory(chat, "message16", oldAt, boundary(10, 10, 16, 2000), 16), nil
				default:
					return nil, extproto.Errorf("unexpected", "unexpected %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

			conv := push("message16", oldAt)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
				done <- w
			}()

			select {
			case <-recentStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("MInboxRecent did not start")
			}

			// Concurrent newer SampledMS poll (and detail open) arrive while MInboxRecent is in flight.
			atMe := true
			if withPostClickPush {
				push("message17", time.Now())
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 17, 2100), AtMe: &atMe}})
			} else {
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2100), AtMe: &atMe}})
				cur, _ := h.store.conv(conv.ID)
				sp.s.observeInboxRead(cur, boundary(11, 11, 16, 2200))
			}

			close(releaseRecent)
			w := <-done
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}

			got, _ := h.store.conv(conv.ID)
			if withPostClickPush {
				if got.Unread != 1 {
					t.Fatalf("expected only post-click message17 unread=1, got %+v", got)
				}
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 3000)}})
				if got, _ = h.store.conv(conv.ID); got.Unread != 0 {
					t.Fatalf("native read of message17 left unread=%d, want 0", got.Unread)
				}
			} else {
				if got.Unread != 0 || got.AtMe {
					t.Fatalf("concurrent newer SampledMS caused rebound: unread=%d at_me=%t (conv=%+v)", got.Unread, got.AtMe, got)
				}
				if got.ReadSource == nil || got.ReadSource.SampledMS != 2200 {
					t.Fatalf("expected newer ReadSource SampledMS=2200 preserved, got %+v", got.ReadSource)
				}
				// A genuinely newer message afterward must still appear as unread=1.
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 17, 3000)}})
				if got, _ = h.store.conv(conv.ID); got.Unread != 1 {
					t.Fatalf("subsequent message17 must show unread=1, got %+v", got)
				}
			}
		})
	}
}

func TestInboxReadAllStalePollDuringUnresolvedSnapshotPreservesPostClickPush(t *testing.T) {
	for _, nativeReadDuringSnapshot := range []bool{false, true} {
		t.Run(fmt.Sprintf("native_read_during_snapshot=%t", nativeReadDuringSnapshot), func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "dm_stale_during_recent"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
					Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
				}
			}
			push := func(mid string, at time.Time, atMe bool) InboxConv {
				t.Helper()
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, AtMe: atMe, Live: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return conv
			}

			recentStarted := make(chan struct{})
			releaseRecent := make(chan struct{})
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadState:
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}}}, nil
				case extproto.MInboxRecent:
					close(recentStarted)
					<-releaseRecent
					return firstReadHistory(chat, "message16", oldAt, boundary(10, 10, 16, 2000), 16), nil
				default:
					return nil, extproto.Errorf("unexpected", "unexpected %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

			conv := push("message16", oldAt, false)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
				done <- w
			}()

			select {
			case <-recentStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("MInboxRecent did not start")
			}

			// A new post-click push arrives while click-time maxBadge is still unresolved.
			push("message17", time.Now(), true)
			atMeFalse := false
			if nativeReadDuringSnapshot {
				// Message 17 was already read natively before MInboxRecent returned.
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 2100), AtMe: &atMeFalse}})
			} else {
				// A stale poll only covering through #16 arrives while MInboxRecent is in flight.
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(16, 16, 16, 2100), AtMe: &atMeFalse}})
				if got, _ := h.store.conv(conv.ID); got.Unread != 1 || !got.AtMe {
					close(releaseRecent)
					<-done
					t.Fatalf("stale poll during unresolved snapshot dropped post-click message17: unread=%d at_me=%t", got.Unread, got.AtMe)
				}
			}

			close(releaseRecent)
			w := <-done
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}

			hasPending := func() bool {
				h.store.mu.Lock()
				defer h.store.mu.Unlock()
				_, ok := h.store.pendingRead[conv.ID]
				return ok
			}

			got, _ := h.store.conv(conv.ID)
			if nativeReadDuringSnapshot {
				if got.Unread != 0 || got.AtMe {
					t.Fatalf("reconcile after native read of message17 left unread=%d at_me=%t, want 0/false", got.Unread, got.AtMe)
				}
				if hasPending() {
					t.Fatalf("pendingRead still retained after reconcile confirmed native read of message17")
				}
				return
			}

			if got.Unread != 1 || !got.AtMe {
				t.Fatalf("reconcile dropped post-click message17: unread=%d at_me=%t, want 1/true", got.Unread, got.AtMe)
			}
			// Native read of message17 later clears unread cleanly.
			h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 3000), AtMe: &atMeFalse}})
			if got, _ = h.store.conv(conv.ID); got.Unread != 0 || got.AtMe {
				t.Fatalf("native read of message17 left unread=%d at_me=%t, want 0/false", got.Unread, got.AtMe)
			}
			if hasPending() {
				t.Fatalf("pendingRead still retained after native read of message17")
			}
		})
	}
}

func TestInboxReadAllFirstZeroUnreadSnapshotWithNativelyReadPostClickPush(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const chat = "dm_zero_unread_post_click"
	oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	newAt := time.Now().Truncate(time.Second)
	boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
		return &extproto.InboxReadBoundary{
			Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
			Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
		}
	}
	push := func(mid string, at time.Time) InboxConv {
		t.Helper()
		conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
			Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return conv
	}

	run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case extproto.MReadState:
			// Message 17 arrives after the click and is already read natively before MReadState returns.
			push("message17", newAt)
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 2000)}}}, nil
		case extproto.MInboxRecent:
			history := firstReadHistory(chat, "message16", oldAt, boundary(17, 17, 17, 2000), 16)
			newer := firstReadHistory(chat, "message17", newAt, boundary(17, 17, 17, 2000), 17)
			history.Messages = append(history.Messages, newer.Messages...)
			return history, nil
		default:
			return nil, extproto.Errorf("unexpected", "unexpected %s", method)
		}
	})
	run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

	conv := push("message16", oldAt)
	w := httptest.NewRecorder()
	sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	if got, _ := h.store.conv(conv.ID); got.Unread != 0 {
		t.Fatalf("first zero-unread snapshot left natively-read message17 unread=%d, want 0 (conv=%+v)", got.Unread, got)
	}
	h.store.mu.Lock()
	_, stillPending := h.store.pendingRead[conv.ID]
	h.store.mu.Unlock()
	if stillPending {
		t.Fatalf("pendingRead still retained after first zero-unread snapshot covered message17")
	}

	// Next poll at the same read boundary must also stay 0.
	h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 3000)}})
	if got, _ := h.store.conv(conv.ID); got.Unread != 0 {
		t.Fatalf("next poll left natively-read message17 unread=%d, want 0 (conv=%+v)", got.Unread, got)
	}
}

func TestInboxReadAllHistoryFallbackRecomputesFromAcceptedSource(t *testing.T) {
	for _, mode := range []string{"error_after_native_read", "empty_history_after_native_read", "error_preserves_push_after_accepted_source"} {
		t.Run(mode, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			const chat = "dm_fallback_recompute"
			oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
			boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
				return &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
					Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
				}
			}
			push := func(mid string, at time.Time, atMe bool) InboxConv {
				t.Helper()
				conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
					Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, AtMe: atMe, Live: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return conv
			}

			recentStarted := make(chan struct{})
			releaseRecent := make(chan struct{})
			run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadState:
					return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}}}, nil
				case extproto.MInboxRecent:
					close(recentStarted)
					<-releaseRecent
					if mode == "empty_history_after_native_read" {
						return extproto.InboxRecentResult{
							History: &extproto.InboxHistory{Read: boundary(10, 10, 16, 2000)},
						}, nil
					}
					return nil, extproto.Errorf("unavailable", "history unavailable")
				default:
					return nil, extproto.Errorf("unexpected", "unexpected %s", method)
				}
			})
			run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

			conv := push("message16", oldAt, false)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
				done <- w
			}()

			select {
			case <-recentStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("MInboxRecent did not start")
			}

			// Message 17 with @ arrives after click and is read natively; a newer poll confirms 0 unread.
			push("message17", time.Now(), true)
			atMeFalse := false
			h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 2100), AtMe: &atMeFalse}})

			if mode == "error_preserves_push_after_accepted_source" {
				// Message 18 arrives AFTER the accepted 17/17 source sample and before fallback finishes.
				push("message18", time.Now(), true)
			}

			close(releaseRecent)
			w := <-done
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}

			h.store.mu.Lock()
			_, stillPending := h.store.pendingRead[conv.ID]
			h.store.mu.Unlock()
			if stillPending {
				t.Fatalf("pendingRead still retained after history fallback")
			}

			got, _ := h.store.conv(conv.ID)
			if mode == "error_preserves_push_after_accepted_source" {
				if got.Unread != 1 || !got.AtMe {
					t.Fatalf("fallback dropped post-source message18: unread=%d at_me=%t, want 1/true", got.Unread, got.AtMe)
				}
				h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(18, 18, 18, 3000), AtMe: &atMeFalse}})
				if got, _ = h.store.conv(conv.ID); got.Unread != 0 || got.AtMe {
					t.Fatalf("native read of message18 left unread=%d at_me=%t, want 0/false", got.Unread, got.AtMe)
				}
				return
			}

			if got.Unread != 0 || got.AtMe {
				t.Fatalf("history fallback left stale unread=%d at_me=%t, want 0/false (conv=%+v)", got.Unread, got.AtMe, got)
			}
		})
	}
}

func TestInboxReadAllStaleUnreadPollDuringUnresolvedSnapshotKeepsPostClickDisplay(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const chat = "dm_stale_unread_during_recent"
	oldAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	boundary := func(pos, badge, tail, sample int64) *extproto.InboxReadBoundary {
		return &extproto.InboxReadBoundary{
			Account: "feishu:u1", Stream: "m", Position: pos, LastPosition: &tail,
			Badge: badge, LastBadge: tail, SampleSource: "proc1", SampledMS: sample,
		}
	}
	push := func(mid string, at time.Time, atMe bool) InboxConv {
		t.Helper()
		conv, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
			Chat: chat, ChatKind: "dm", ID: mid, Text: mid, At: at, AtMe: atMe, Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return conv
	}

	recentStarted := make(chan struct{})
	releaseRecent := make(chan struct{})
	run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case extproto.MReadState:
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2000)}}}, nil
		case extproto.MInboxRecent:
			close(recentStarted)
			<-releaseRecent
			return firstReadHistory(chat, "message16", oldAt, boundary(10, 10, 16, 2000), 16), nil
		default:
			return nil, extproto.Errorf("unexpected", "unexpected %s", method)
		}
	})
	run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

	conv := push("message16", oldAt, false)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
		done <- w
	}()

	select {
	case <-recentStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("MInboxRecent did not start")
	}

	// Only post-click message17 (@) arrived; a lagging poll still reports 10..16 unread with AtMe=false.
	push("message17", time.Now(), true)
	atMeFalse := false
	h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(10, 10, 16, 2100), AtMe: &atMeFalse}})
	if got, _ := h.store.conv(conv.ID); got.Unread != 1 || !got.AtMe {
		close(releaseRecent)
		<-done
		t.Fatalf("lagging poll during unresolved snapshot overwrote post-click display: unread=%d at_me=%t, want 1/true", got.Unread, got.AtMe)
	}

	close(releaseRecent)
	w := <-done
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	if got, _ := h.store.conv(conv.ID); got.Unread != 1 || !got.AtMe {
		t.Fatalf("after reconcile expected unread=1 at_me=true, got %d/%t", got.Unread, got.AtMe)
	}

	// Native read of message17 later clears unread and @ cleanly.
	h.store.appRead(larkxID, map[string]extproto.ChatRead{chat: {Boundary: boundary(17, 17, 17, 3000), AtMe: &atMeFalse}})
	if got, _ := h.store.conv(conv.ID); got.Unread != 0 || got.AtMe {
		t.Fatalf("native read of message17 left unread=%d at_me=%t, want 0/false", got.Unread, got.AtMe)
	}
	h.store.mu.Lock()
	_, stillPending := h.store.pendingRead[conv.ID]
	h.store.mu.Unlock()
	if stillPending {
		t.Fatalf("pendingRead still retained after native read of message17")
	}
}
