package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxListFillsLinkTitleFromConversationHistory(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()

	const chat, cold, warm = "123", "[文档] 飞书文档", "[文档] 发布计划"
	at := time.Now().Truncate(time.Second)
	msg := extproto.Message{ID: "1", ChatID: chat, At: at.Format(time.RFC3339), SenderName: "小林",
		Text: "https://example.feishu.cn/docx/sample", Preview: cold, View: &extproto.MessageView{Kind: "post"}}
	var resolved atomic.Bool
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			t.Errorf("unexpected request %s", method)
		}
		latest := msg
		if resolved.Load() {
			latest.Preview, latest.PreviewFallback = warm, cold
		}
		return extproto.InboxRecentResult{Messages: []extproto.Message{latest}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	first, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: msg.ID, At: at, Live: true,
		Text: msg.Text, SenderName: msg.SenderName, Preview: msg.Preview, View: msg.View})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/inbox", sp.s.inboxList)
	mux.HandleFunc("GET /api/inbox/conv", sp.s.inboxConv)
	server := httptest.NewServer(mux)
	defer server.Close()
	get := func(path string, dst any) {
		t.Helper()
		resp, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		if strings.HasPrefix(path, "/api/inbox/conv?") {
			timing := resp.Header.Values("Server-Timing")
			if len(timing) != 2 || !strings.HasPrefix(timing[0], "hub;dur=") || !strings.HasPrefix(timing[1], "connector;dur=") {
				t.Fatalf("conversation timing = %v", timing)
			}
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatal(err)
		}
	}
	assertList := func(preview string, lastAt time.Time, unread int) {
		t.Helper()
		var list struct{ Convs []convView }
		get("/api/inbox", &list)
		if len(list.Convs) != 1 {
			t.Fatalf("inbox list = %+v", list.Convs)
		}
		conv := list.Convs[0]
		if conv.Preview != "小林: "+preview || !conv.LastAt.Equal(lastAt) || conv.Unread != unread {
			t.Fatalf("list preview=%q, at=%v, unread=%d", conv.Preview, conv.LastAt, conv.Unread)
		}
	}
	readDetail := func() convView {
		t.Helper()
		var detail struct{ Conv convView }
		get("/api/inbox/conv?id="+first.ID, &detail)
		return detail.Conv
	}

	assertList(cold, at, first.Unread)
	readDetail()
	assertList(cold, at, first.Unread)
	resolved.Store(true)
	if got := readDetail().Preview; got != "小林: "+warm {
		t.Fatalf("detail preview = %q, want resolved title", got)
	}
	assertList(warm, at, first.Unread)

	resolved.Store(false)
	readDetail()
	assertList(warm, at, first.Unread)

	newer, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "2", At: at.Add(time.Second), Live: true,
		Text: "最新消息", SenderName: msg.SenderName})
	if err != nil {
		t.Fatal(err)
	}
	resolved.Store(true)
	readDetail()
	assertList("最新消息", newer.LastAt, newer.Unread)
}

func TestInboxHistoryShowsRecalledMessage(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	at := time.Now().Truncate(time.Second)
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "123", ID: "1", At: at, Live: true,
		Text: "原消息", SenderName: "小林"})
	if err != nil {
		t.Fatal(err)
	}
	const recalled = "撤回了一条消息"
	source := []extproto.Message{{ID: "1", ChatID: c.Chat, At: at.Format(time.RFC3339),
		Text: recalled, Preview: recalled, SenderName: "小林", View: &extproto.MessageView{Kind: "recalled"}}}
	sent := []InboxMsg{{ID: "local", Ref: "sent", At: at, Text: "原消息"}}
	outs := map[string]*OutboxItem{"sent": {MessageID: "1"}}
	if got := mergeInboxRecent(c, sent, source, outs, ""); len(got) != 1 || got[0].Text != recalled {
		t.Fatalf("detail messages = %+v", got)
	}
	sp.s.repairInboxPreview(&c, source, false)
	if got, _ := h.store.conv(c.ID); got.Preview != "小林: "+recalled || got.Unread != c.Unread || !got.LastAt.Equal(at) {
		t.Fatalf("list preview=%q, at=%v, unread=%d", got.Preview, got.LastAt, got.Unread)
	}
}

func TestUpdateMsgViewSkipsUnchangedRecall(t *testing.T) {
	db, err := openDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &extStore{db: db}
	msg := InboxMsg{Conv: "larkx:chat", ID: "msg", At: time.Now(), Text: "原消息"}
	if _, err := putInboxMsg(db, msg); err != nil {
		t.Fatal(err)
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	searchRevision := func() int64 {
		t.Helper()
		var rev int64
		if err := db.QueryRow("SELECT rev FROM inbox_search_changes WHERE conv = ?", msg.Conv).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	const recalled = "撤回了一条消息"
	for _, tc := range []struct {
		title            string
		messageWrites    int
		searchInvalidate bool
	}{
		{title: "", messageWrites: 1, searchInvalidate: true},
		{title: "", messageWrites: 0},
		{title: "更新后的视图", messageWrites: 1},
	} {
		before, beforeRevision := changes(), searchRevision()
		view := &extproto.MessageView{Kind: "recalled", Title: tc.title}
		if err := st.updateMsgViewLocked(msg.Conv, msg.ID, recalled, view); err != nil {
			t.Fatal(err)
		}
		got := st.msgs(msg.Conv, time.Time{})
		if len(got) != 1 || got[0].Text != recalled || got[0].View == nil || got[0].View.Kind != view.Kind || got[0].View.Title != tc.title {
			t.Fatalf("stored messages = %+v", got)
		}
		if invalidated := searchRevision() > beforeRevision; invalidated != tc.searchInvalidate {
			t.Errorf("view %q: search invalidated = %v, want %v", tc.title, invalidated, tc.searchInvalidate)
		}
		// total_changes includes the version row written by the search trigger.
		wantWrites := tc.messageWrites
		if tc.searchInvalidate {
			wantWrites++
		}
		if writes := changes() - before; writes != wantWrites {
			t.Errorf("view %q: SQLite changes = %d, want %d", tc.title, writes, wantWrites)
		}
	}
}

func TestInboxConversationProjectsMessageURLs(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const conv, avatar, imageKey = "fake:c1", "https://example.test/avatar.png", "image-key"
	if _, _, err := h.fileIncoming(h.manifest("fake"), incomingMsg{Chat: "c1", ID: "seed", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.update(conv, func(c *InboxConv) { c.On = true }); !ok {
		t.Fatal("missing conversation")
	}
	h.store.addMsg(InboxMsg{
		ID: "m1", Conv: conv, At: time.Now(), Avatar: avatar,
		View: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "image", Key: imageKey}}},
	})

	response := httptest.NewRecorder()
	sp.s.inboxConv(response, httptest.NewRequest("GET", "/api/inbox/conv?id="+url.QueryEscape(conv), nil))
	if response.Code != http.StatusOK {
		t.Fatalf("inbox detail: %d %s", response.Code, response.Body.String())
	}
	var detail struct{ Msgs []InboxMsg }
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Msgs) != 1 {
		t.Fatalf("returned %d messages, want 1", len(detail.Msgs))
	}
	got := detail.Msgs[0]
	if want := sp.s.senderAvatarPath(conv, avatar); got.Avatar != want {
		t.Errorf("avatar = %q, want %q", got.Avatar, want)
	}
	if got.View == nil || len(got.View.Nodes) != 1 {
		t.Fatalf("unexpected message view: %+v", got.View)
	}
	image := got.View.Nodes[0]
	media, err := url.Parse(image.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := media.Query()
	if image.Key != "" || media.Path != "/api/inbox/media" || query.Get("key") != imageKey ||
		query.Get("message") != got.ID || query.Get("sig") != sp.s.inboxMediaSig(conv, got.ID, imageKey, "image") {
		t.Errorf("unexpected projected image: %+v", image)
	}
	stored := h.store.msgs(conv, time.Time{})[0]
	if stored.Avatar != avatar || stored.View.Nodes[0].Key != imageKey || stored.View.Nodes[0].URL != "" {
		t.Errorf("projection changed stored message: avatar %q, image %+v", stored.Avatar, stored.View.Nodes[0])
	}
}

func TestInboxHistoryCursorDoesNotChangePreviewAndRejectsLegacyPages(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	const chat = "123"
	at := time.Now().Truncate(time.Second)
	seed, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "12", Text: "示例最新消息", At: at, Live: true})
	if err != nil {
		t.Fatal(err)
	}
	var legacy, invalid atomic.Bool
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if method != extproto.MInboxRecent || req.ChatID != chat || req.Before != "m:10" {
			t.Errorf("unexpected %s: %+v", method, req)
		}
		if invalid.Load() {
			return nil, &extproto.Error{Code: inboxHistoryCursor, Message: "示例游标已失效"}
		}
		page := extproto.InboxRecentResult{Messages: []extproto.Message{{ID: "8", ChatID: chat,
			At: at.Add(-time.Minute).Format(time.RFC3339), Text: "示例历史消息"}}}
		if !legacy.Load() {
			page.History = &extproto.InboxHistory{Next: "m:2"}
		}
		return page, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		sp.s.inboxConv(rec, httptest.NewRequest("GET", "/api/inbox/conv?id="+url.QueryEscape(seed.ID)+"&before=m%3A10", nil))
		return rec
	}
	rec := get()
	var response struct {
		Msgs    []InboxMsg
		History *extproto.InboxHistory
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || response.History == nil || response.History.Next != "m:2" ||
		len(response.Msgs) != 1 || response.Msgs[0].ID != "8" {
		t.Fatalf("unexpected page: %d %s", rec.Code, rec.Body.String())
	}
	after, _ := h.store.conv(seed.ID)
	if after.Preview != seed.Preview || !after.LastAt.Equal(seed.LastAt) || after.Unread != seed.Unread {
		t.Fatalf("older page changed the inbox row: %+v", after)
	}
	legacy.Store(true)
	if rec := get(); rec.Code != http.StatusConflict {
		t.Fatalf("legacy extension page: %d %s", rec.Code, rec.Body.String())
	}
	invalid.Store(true)
	if rec := get(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"history_cursor"`) {
		t.Fatalf("invalid cursor: %d %s", rec.Code, rec.Body.String())
	}
}

func TestInboxConvDistinguishesConnectingFromFailure(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	const chat = "c_conn"
	at := time.Now().Truncate(time.Second)
	conv, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "1", Text: "示例消息", At: at, Live: true})
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.cat[larkxID] = m
	h.mu.Unlock()

	var rpcErr atomic.Pointer[extproto.Error]
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		if e := rpcErr.Load(); e != nil {
			return nil, e
		}
		return extproto.InboxRecentResult{Messages: []extproto.Message{{
			ID: "2", ChatID: chat, At: at.Add(time.Second).Format(time.RFC3339), Text: "恢复后的消息",
		}}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())

	fetch := func(extra string) (int, struct {
		Unavailable bool `json:"history_unavailable"`
		Connecting  bool `json:"history_connecting"`
		Msgs        []InboxMsg
	}) {
		t.Helper()
		rec := httptest.NewRecorder()
		sp.s.inboxConv(rec, httptest.NewRequest("GET", "/api/inbox/conv?id="+url.QueryEscape(conv.ID)+extra, nil))
		var body struct {
			Unavailable bool `json:"history_unavailable"`
			Connecting  bool `json:"history_connecting"`
			Msgs        []InboxMsg
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %d %s: %v", rec.Code, rec.Body.String(), err)
		}
		return rec.Code, body
	}

	now := time.Now()
	cases := []struct {
		name            string
		run             *extRun
		err             *extproto.Error
		wantUnavailable bool
		wantConnecting  bool
	}{
		{name: "extension disabled", run: nil, wantUnavailable: true, wantConnecting: false},
		{name: "starting", run: &extRun{h: h, man: m, proc: extProcState{State: extStarting}}, wantUnavailable: true, wantConnecting: true},
		{name: "starting with dial error", run: &extRun{h: h, man: m, dialErr: "node offline", proc: extProcState{State: extStarting}}, wantUnavailable: true, wantConnecting: false},
		{name: "installing", run: &extRun{h: h, man: m, proc: extProcState{State: extInstalling}}, wantUnavailable: true, wantConnecting: true},
		{name: "process error", run: &extRun{h: h, man: m, proc: extProcState{State: extFailed}}, wantUnavailable: true, wantConnecting: false},
		{name: "process stopped", run: &extRun{h: h, man: m, proc: extProcState{State: extStopped}}, wantUnavailable: true, wantConnecting: false},
		{name: "peer disconnected while pending", run: &extRun{h: h, man: m, proc: extProcState{State: extRunning}}, wantUnavailable: true, wantConnecting: true},
		{name: "peer disconnected with dial error", run: &extRun{h: h, man: m, dialErr: "node offline",
			proc: extProcState{State: extRunning, Since: now.Add(-24 * time.Hour).Format(time.RFC3339Nano)}}, wantUnavailable: true, wantConnecting: false},
		{name: "not ready", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}},
			err: extproto.Errorf(extproto.ErrNotReady, "starting"), wantUnavailable: true, wantConnecting: true},
		{name: "not signed in before fresh status", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now.Add(-time.Second), status: extproto.Status{State: extproto.StateNotSignedIn}},
			err: extproto.Errorf(extproto.ErrNotSignedIn, "restoring"), wantUnavailable: true, wantConnecting: true},
		{name: "not signed in while restoring", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now, status: extproto.Status{State: extproto.StateOK, SyncState: extproto.SyncPending}},
			err: extproto.Errorf(extproto.ErrNotSignedIn, "restoring"), wantUnavailable: true, wantConnecting: true},
		{name: "truly not signed in", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now, status: extproto.Status{State: extproto.StateNotSignedIn}},
			err: extproto.Errorf(extproto.ErrNotSignedIn, "logged out"), wantUnavailable: true, wantConnecting: false},
		{name: "not signed in while sync disconnected", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now, status: extproto.Status{State: extproto.StateOK, SyncState: extproto.SyncDisconnected}},
			err: extproto.Errorf(extproto.ErrNotSignedIn, "offline"), wantUnavailable: true, wantConnecting: false},
		{name: "not signed in when already synced", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now, status: extproto.Status{State: extproto.StateOK}},
			err: extproto.Errorf(extproto.ErrNotSignedIn, "session changed"), wantUnavailable: true, wantConnecting: false},
		{name: "timeout", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
			channelAttachedAt: now, statusAt: now, status: extproto.Status{State: extproto.StateOK}},
			err: extproto.Errorf(extproto.ErrTimeout, "timed out"), wantUnavailable: true, wantConnecting: false},
		{name: "timeout while pending", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}},
			err: extproto.Errorf(extproto.ErrTimeout, "timed out"), wantUnavailable: true, wantConnecting: false},
		{name: "internal error", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}},
			err: extproto.Errorf(extproto.ErrInternal, "boom"), wantUnavailable: true, wantConnecting: false},
		{name: "recovered", run: &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}},
			wantUnavailable: false, wantConnecting: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rpcErr.Store(tc.err)
			h.mu.Lock()
			if tc.run == nil {
				delete(h.runs, larkxID)
			} else {
				h.runs[larkxID] = tc.run
			}
			h.mu.Unlock()
			code, body := fetch("")
			if code != http.StatusOK || body.Unavailable != tc.wantUnavailable || body.Connecting != tc.wantConnecting {
				t.Fatalf("code=%d unavailable=%t connecting=%t, want 200 unavailable=%t connecting=%t",
					code, body.Unavailable, body.Connecting, tc.wantUnavailable, tc.wantConnecting)
			}
		})
	}

	// Older-page requests during connecting remain retryable (502, not 409).
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, proc: extProcState{State: extStarting}}
	h.mu.Unlock()
	if code, _ := fetch("&before=m%3A10"); code != http.StatusBadGateway {
		t.Fatalf("before page while connecting = %d, want 502", code)
	}
}

func TestLarkInboxLatestTopicFromPushAndHistory(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	at := time.Now().Truncate(time.Second)
	push := extproto.Message{ID: "106", ChatID: "31", ChatKind: "group", At: at.Format(time.RFC3339),
		Text: "new comment", SenderName: "Example", LarkMessage: extproto.LarkMessage{ThreadID: "91", RootID: "90"}}
	id := convID(larkxID, push.ChatID)
	h.store.ensureConv(InboxConv{ID: id, Ext: larkxID, Chat: push.ChatID, Kind: "group", On: true})
	if err := h.received(t.Context(), &extRun{h: h, man: m}, push); err != nil {
		t.Fatal(err)
	}
	want := inboxTopicTarget{ThreadID: "91", RootID: "90", MessageID: "106"}
	saved := newExtStore(sp.db)
	c, _ := saved.conv(id)
	if c.LatestTopic == nil || *c.LatestTopic != want || c.Preview != "Example: new comment" {
		t.Fatalf("latest list entry = %+v", c)
	}
	rows := saved.msgs(id, time.Time{})
	if len(rows) != 1 || rows[0].RootID != "90" || rows[0].ThreadID != "91" {
		t.Fatalf("stored pushed comment = %+v", rows)
	}
	history := push
	history.LarkMessage = extproto.LarkMessage{}
	rows = mergeInboxRecent(c, rows, []extproto.Message{history}, nil, "")
	if len(rows) != 1 || rows[0].RootID != "90" || rows[0].ThreadID != "91" {
		t.Fatalf("history merge lost the existing relation: %+v", rows)
	}
	plain := push
	plain.ID, plain.At, plain.Text, plain.LarkMessage = "107", at.Add(time.Second).Format(time.RFC3339), "ordinary message", extproto.LarkMessage{}
	if err := h.received(t.Context(), &extRun{h: h, man: m}, plain); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(id)
	if c.LatestTopic != nil || c.Preview != "Example: ordinary message" {
		t.Fatalf("ordinary message left a stale topic: %+v", c)
	}
	// A late or equal-time history response must not retarget a different preview.
	h.store.noteLatestTopic(id, at, "Example: new comment", &want)
	h.store.noteLatestTopic(id, c.LastAt, "Example: new comment", &want)
	c, _ = h.store.conv(id)
	if c.LatestTopic != nil {
		t.Fatalf("history retargeted an unrelated preview: %+v", c.LatestTopic)
	}
	// An older hub stored only the conversation's time and preview.
	h.store.noteLatest(id, at.Add(2*time.Second), "Example: new comment")
	h.store.noteLatestTopic(id, at.Add(2*time.Second), "Example: new comment", &want)
	c, _ = h.store.conv(id)
	if c.LatestTopic == nil || *c.LatestTopic != want {
		t.Fatalf("history did not fill the missing target: %+v", c.LatestTopic)
	}
}
