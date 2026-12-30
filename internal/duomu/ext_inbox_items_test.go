package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxItemsChannelRequiresInstalledExtension(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	h.mu.Lock()
	h.cat["github"] = &ExtManifest{ID: "github", Name: "GitHub"}
	h.cat["github"].Contributes.Connector.Capabilities = []string{capStatus, capInboxItems}
	h.sets["github"] = ExtSetting{ID: "github", Machine: "node"}
	h.mu.Unlock()

	channels := h.inboxItemChannels(t.Context())
	if len(channels) != 1 || channels["github"].Label != "GitHub" || channels["github"].On {
		t.Fatalf("unexpected installed channels: %+v", channels)
	}
	if h.setting("github").Machine != "" {
		t.Fatal("inbox item extensions must run on hub")
	}

	call := func(id, operation string) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
		req.SetPathValue("ext", id)
		req.SetPathValue("op", operation)
		rec := httptest.NewRecorder()
		sp.s.inboxItemChannel(rec, req)
		return rec.Code
	}
	if got := call("github", "sync"); got != http.StatusNotFound {
		t.Fatalf("disabled extension: got %d", got)
	}
	h.mu.Lock()
	h.sets["github"] = ExtSetting{ID: "github", Enabled: true, NoWrites: true}
	h.mu.Unlock()
	if got := call("github", "comment"); got != http.StatusForbidden {
		t.Fatalf("writes disabled: got %d", got)
	}
	if got := call("github", "read"); got != http.StatusNotFound {
		t.Fatalf("old extension accepted read: got %d", got)
	}
	if got := call("github", "initialize"); got != http.StatusNotFound {
		t.Fatalf("unexpected operation reached extension: got %d", got)
	}
	if got := call("fake", "detail"); got != http.StatusNotFound {
		t.Fatalf("non-inbox extension: got %d", got)
	}
}

func TestInboxCommentUncertain(t *testing.T) {
	for _, code := range []string{extproto.ErrTimeout, extproto.ErrClosed, extproto.ErrUncertain} {
		if !inboxCommentUncertain(extproto.Errorf(code, "test")) {
			t.Errorf("%s should require checking GitHub", code)
		}
	}
	for _, code := range []string{extproto.ErrHubUnavailable, extproto.ErrInvalidParams, extproto.ErrInternal} {
		if inboxCommentUncertain(extproto.Errorf(code, "test")) {
			t.Errorf("%s should retain the actual error", code)
		}
	}
}

func TestGitHubInboxPatchPreservesExtensionSettings(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(managedGitHubID, "actions")
	m.Configuration.Properties["new_issues"] = ExtConfigProp{Type: "boolean", Default: false}
	m.Configuration.Properties["assign"] = ExtConfigProp{Type: "boolean", Default: true}
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, extproto.CapManagedWebhook)
	putTestManifest(h, m)
	config := map[string]any{"mode": "custom", "new_issues": true, "assign": true}
	putTestSetting(h, ExtSetting{ID: m.ID, Enabled: true, Config: config})
	req := httptest.NewRequest(http.MethodPost, "/api/ext/github", strings.NewReader(`{"config":{"assign":false},"merge_config":true}`))
	req.SetPathValue("id", m.ID)
	w := httptest.NewRecorder()
	sp.s.extConfigure(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("save config: %d %s", w.Code, w.Body.String())
	}
	set := h.setting(m.ID)
	if !set.Enabled || set.Config["mode"] != "custom" || set.Config["new_issues"] != true || set.Config["assign"] != false || h.githubWebhook.Revoked {
		t.Fatalf("configuration patch replaced existing settings: %+v", set)
	}
	if config["assign"] != true {
		t.Fatal("configuration patch mutated the previous settings")
	}
}

func TestInboxItemsReadAndReadBack(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest("github", "archive")
	m.Contributes.Connector.Capabilities = []string{capInboxItems, extproto.CapInboxItemsRead, extproto.CapInboxItemsReadReplay}
	m.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	client, adapter := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := adapter.Close(); err != nil {
			t.Error(err)
		}
	})
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}}
	r.peer = extproto.NewPeer(client, client, "hub", nil, nil)
	h.mu.Lock()
	h.cat[m.ID], h.runs[m.ID] = m, r
	h.mu.Unlock()

	var read atomic.Bool
	var allowBack atomic.Bool
	writes := make(chan extproto.InboxItemsRead, 1)
	remote := extproto.NewPeer(adapter, adapter, "ext", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxItems:
			return map[string]bool{"unread": !read.Load()}, nil
		case extproto.MInboxItemsRead:
			var body extproto.InboxItemsRead
			if err := json.Unmarshal(raw, &body); err != nil {
				return nil, err
			}
			if body.Items[0].NoticeAt != nil {
				t.Error("browser-supplied notification time reached extension")
			}
			if body.Items[0].ReadGeneration != "thread@sample" || body.AllowBack == nil || *body.AllowBack != allowBack.Load() {
				t.Errorf("unexpected read parameters: %+v", body)
			}
			read.Store(true)
			at := time.Now()
			body.Items[0].NoticeAt = &at
			return extproto.InboxItemsReadResult{Read: 1, ReadBack: body.Items}, nil
		case extproto.MReadMark:
			var body extproto.InboxItemsRead
			if err := json.Unmarshal(raw, &body); err != nil {
				return nil, err
			}
			writes <- body
			return extproto.ReadMarked{Marked: []string{"item"}}, nil
		default:
			t.Errorf("unexpected request %q", method)
			return nil, nil
		}
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())

	for _, tt := range []struct {
		name     string
		on       bool
		noWrites bool
	}{
		{name: "default off"},
		{name: "writes disabled", on: true, noWrites: true},
		{name: "on", on: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			read.Store(false)
			h.mu.Lock()
			set := ExtSetting{ID: m.ID, Enabled: true, NoWrites: tt.noWrites}
			if tt.on {
				set.Config = map[string]any{"read_back": true}
			}
			h.sets[m.ID] = set
			delete(h.inboxItems, m.ID)
			h.mu.Unlock()
			wantBack := tt.on && !tt.noWrites
			allowBack.Store(wantBack)
			if got := h.inboxItemChannels(t.Context())[m.ID]; !got.CanRead || got.ReadBack != wantBack {
				t.Fatalf("channel options: %+v", got)
			}
			waitFor(t, "seed unread snapshot", func() bool {
				return strings.Contains(string(h.inboxItemChannels(t.Context())[m.ID].View), `"unread":true`)
			})
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"login":"owner","allow_read_back":true,"items":[{"id":"item","version":"v1","read_generation":"thread@sample","notice_at":"2026-01-01T00:00:00Z"}]}`))
			req.SetPathValue("ext", m.ID)
			req.SetPathValue("op", "read")
			rec := httptest.NewRecorder()
			sp.s.inboxItemChannel(rec, req)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "notice_at") {
				t.Fatalf("read response: %d %s", rec.Code, rec.Body.String())
			}
			if got := h.inboxItemChannels(t.Context())[m.ID]; !strings.Contains(string(got.View), `"unread":false`) {
				t.Fatalf("second client immediately saw stale or missing read state: %s", got.View)
			}
			select {
			case got := <-writes:
				if !wantBack || got.Login != "owner" || got.Items[0].Version != "v1" || got.Items[0].NoticeAt == nil {
					t.Fatalf("unexpected read back: %+v", got)
				}
			case <-time.After(50 * time.Millisecond):
				if wantBack {
					t.Fatal("read-back missing")
				}
			}
		})
	}
}

func TestInboxItemsReadReplayRechecksWritePermissionBetweenBatches(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	m := fakeManifest("github", "archive")
	m.Contributes.Connector.Capabilities = []string{capInboxItems, extproto.CapInboxItemsRead, extproto.CapInboxItemsReadReplay}
	m.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: true, ReadBack: true}
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat[m.ID], h.runs[m.ID] = m, r
	h.mu.Unlock()
	setWrites := func(enabled bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.sets[m.ID] = ExtSetting{ID: m.ID, Enabled: true, NoWrites: !enabled}
	}
	client, adapter := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := adapter.Close(); err != nil {
			t.Error(err)
		}
	})
	r.peer = extproto.NewPeer(client, client, "hub", nil, nil)
	at := time.Now().UTC()
	var pending []extproto.InboxItemRead
	for _, id := range []string{"first", "second", "third", "fourth", "tail"} {
		pending = append(pending, extproto.InboxItemRead{ID: id, Version: "v1", ReadGeneration: id + "@sample", NoticeAt: &at})
	}
	var queries, writes atomic.Int32
	remote := extproto.NewPeer(adapter, adapter, "ext", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxItemsReadPending:
			queries.Add(1)
			return extproto.InboxItemsRead{Login: "owner", Items: pending}, nil
		case extproto.MReadMark:
			var body extproto.InboxItemsRead
			if err := json.Unmarshal(raw, &body); err != nil {
				return nil, err
			}
			if body.Login != "owner" || len(body.Items) == 0 || body.Items[0].ID != pending[0].ID ||
				body.Items[0].ReadGeneration != pending[0].ReadGeneration {
				t.Errorf("unexpected batch: %+v", body)
			}
			switch writes.Add(1) {
			case 1:
				return nil, extproto.Errorf(extproto.ErrInternal, "first batch unavailable")
			case 2:
				setWrites(false)
			}
			pending = pending[len(body.Items):]
			return extproto.ReadMarked{}, nil
		default:
			t.Errorf("unexpected request %q", method)
			return nil, nil
		}
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())

	setWrites(true)
	r.syncRead(t.Context())
	if writes.Load() != 1 {
		t.Fatalf("replay did not stop at first batch failure: %d", writes.Load())
	}
	r.syncRead(t.Context())
	if writes.Load() != 2 {
		t.Fatalf("replay did not stop after NoWrites changed: %d", writes.Load())
	}
	r.syncRead(t.Context())
	if queries.Load() != 2 || writes.Load() != 2 {
		t.Fatalf("replayed with NoWrites enabled: queries %d, writes %d", queries.Load(), writes.Load())
	}
	setWrites(true)
	r.syncRead(t.Context())
	r.syncRead(t.Context())
	if queries.Load() != 4 || writes.Load() != 3 {
		t.Fatalf("tail was lost or completed reads were replayed: queries %d, writes %d", queries.Load(), writes.Load())
	}
}

func TestInboxItemsMarkRefreshesAfterInFlightView(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest("items", "archive")
	m.Contributes.Connector.Capabilities = []string{capInboxItems}
	client, adapter := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := adapter.Close(); err != nil {
			t.Error(err)
		}
	})
	var marked atomic.Bool
	var views atomic.Int32
	oldStarted, releaseOld, refreshed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(releaseOld) })
	peer := extproto.NewPeer(client, client, "hub", nil, nil)
	remote := extproto.NewPeer(adapter, adapter, "items", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxItems:
			done := marked.Load()
			switch views.Add(1) {
			case 2:
				close(oldStarted)
				<-releaseOld
			case 3:
				close(refreshed)
			}
			return map[string]bool{"done": done}, nil
		case extproto.MInboxItemsMark:
			marked.Store(true)
			return map[string]bool{"ok": true}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "unexpected method %s", method)
		}
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[m.ID], h.sets[m.ID] = m, ExtSetting{ID: m.ID, Enabled: true}
	h.runs[m.ID] = &extRun{h: h, man: m, peer: peer}
	h.mu.Unlock()
	waitFor(t, "seed unmarked snapshot", func() bool {
		return strings.Contains(string(h.inboxItemChannels(t.Context())[m.ID].View), `"done":false`)
	})
	h.mu.Lock()
	h.inboxItems[m.ID].at = time.Time{}
	h.mu.Unlock()
	h.inboxItemChannels(t.Context())
	select {
	case <-oldStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("no background refresh in flight")
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/channel/items/mark", strings.NewReader("{}"))
		req.SetPathValue("ext", m.ID)
		req.SetPathValue("op", "mark")
		rec := httptest.NewRecorder()
		sp.s.inboxItemChannel(rec, req)
		done <- rec
	}()
	waitFor(t, "mark invalidates the view", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.inboxItems[m.ID].epoch != 0
	})
	if ch := h.inboxItemChannels(t.Context())[m.ID]; strings.Contains(string(ch.View), `"done":false`) {
		t.Error("poll returned the pre-mark view after invalidation")
	}

	unblock.Do(func() { close(releaseOld) })
	// No further inbox poll should be necessary to replace the obsolete refresh.
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("obsolete refresh did not schedule a new view")
	}
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("mark response: %d %s", rec.Code, rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mark did not return")
	}
	if ch := h.inboxItemChannels(t.Context())[m.ID]; !strings.Contains(string(ch.View), `"done":true`) {
		t.Fatalf("mark returned before the new view was visible: %s", ch.View)
	}
}
