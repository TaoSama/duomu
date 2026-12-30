package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxReadThroughMirrorsOnlyTheSignedPosition(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)
	manifest.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })
	requests := make(chan extproto.ReadThrough, 2)
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.ReadThrough
		if method != extproto.MReadThrough {
			t.Errorf("unexpected connector method %s", method)
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		requests <- req
		return struct{}{}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.runs[larkxID] = &extRun{h: host, man: manifest, peer: client, proc: extProcState{State: extRunning}}
	host.mu.Unlock()

	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "2", Text: "示例消息", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(20)
	conv = sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 17, LastPosition: &tail, Badge: 17, LastBadge: 20,
	})
	post := func(position int64) {
		t.Helper()
		msg := InboxMsg{ID: "2", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
			Stream: "m", Position: position, Badge: position, Badged: true,
		}}}
		sp.s.signInboxRead(conv, &msg)
		payload, err := json.Marshal(map[string]any{"id": conv.ID, "message_id": msg.ID, "position": msg.InboxPosition})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		sp.s.inboxReadThrough(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-through", bytes.NewReader(payload)))
		if w.Code != http.StatusOK {
			t.Fatalf("read-through: %d %s", w.Code, w.Body)
		}
	}
	post(18)
	select {
	case req := <-requests:
		t.Fatalf("default read-back unexpectedly sent %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
	host.mu.Lock()
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": true}}
	host.mu.Unlock()
	post(19)
	select {
	case req := <-requests:
		if want := (extproto.ReadThrough{Contribution: larkxID, Chat: "123", Account: "456", Position: 19}); !reflect.DeepEqual(req, want) {
			t.Fatalf("read-through sent %+v, want %+v", req, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no request for the signed position")
	}
	post(19)
	post(18)
	select {
	case req := <-requests:
		t.Fatalf("unchanged read-through unexpectedly sent %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestInboxReadThroughIsMonotonicAndAccountScoped(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	conv, _, err := host.fileIncoming(fakeManifest(larkxID, "receive"), incomingMsg{
		Chat: "123", ID: "1", Text: "示例消息", At: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	current := sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "fixture-account", Position: 30, Badge: 12, LastBadge: 20,
	})
	makePosition := func(badge int64) InboxMsg {
		m := InboxMsg{ID: "fixture-message", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
			Stream: "m", Position: badge + 20, Badge: badge, Badged: true,
		}}}
		sp.s.signInboxRead(current, &m)
		return m
	}
	write := func(row InboxMsg) int {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"id": conv.ID, "message_id": row.ID, "position": row.InboxPosition})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		sp.s.inboxReadThrough(rec, httptest.NewRequest("POST", "/api/inbox/read-through", bytes.NewReader(payload)))
		return rec.Code
	}
	older, newer := makePosition(14), makePosition(17)
	if write(older) != http.StatusOK || write(newer) != http.StatusOK || write(older) != http.StatusOK {
		t.Fatal("valid acknowledgements should be idempotent")
	}
	saved, _ := host.store.conv(conv.ID)
	if saved.ReadThrough.Badge != 17 || saved.Unread != 3 || saved.ReadBase != 5 || saved.ReadThrough.Proof != "" {
		t.Fatalf("read-through was not merged monotonically: %+v", saved)
	}
	edited := makePosition(15)
	edited.InboxPosition.Badge = 20
	if write(edited) != http.StatusConflict {
		t.Fatal("edited badge was accepted")
	}
	commentSource := &extproto.InboxReadBoundary{Stream: "r:120", Account: "fixture-account", Position: 3, Badge: 7, LastBadge: 10}
	comment := InboxMsg{ID: "fixture-comment", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
		Stream: commentSource.Stream, Position: 6, Badge: 10, Badged: true,
	}}}
	sp.s.signInboxPosition(current, &comment, commentSource)
	if write(comment) != http.StatusOK {
		t.Fatal("valid comment acknowledgement rejected")
	}
	saved, _ = host.store.conv(conv.ID)
	if saved.ReadTopics[commentSource.Stream].Badge != 10 || saved.Unread != 3 || saved.ReadThrough.Badge != 17 {
		t.Fatalf("comment position affected the conversation badge: %+v", saved)
	}
	host.store.appRead(larkxID, map[string]extproto.ChatRead{"123": {
		Unread: 7, Boundary: &extproto.InboxReadBoundary{Stream: "m", Account: "fixture-account", Position: 36, Badge: 18, LastBadge: 25},
	}})
	saved, _ = host.store.conv(conv.ID)
	if saved.Unread != 7 || saved.ReadThrough.Badge != 17 {
		t.Fatalf("native read moved backwards or consumed unseen messages: %+v", saved)
	}
	host.store.appRead(larkxID, map[string]extproto.ChatRead{"123": {
		Unread: 25, Boundary: &extproto.InboxReadBoundary{Stream: "m", Account: "other-fixture-account", Position: -1, LastBadge: 25},
	}})
	if write(newer) != http.StatusConflict {
		t.Fatal("a proof from another account was accepted")
	}
}

func TestInboxMarkAllCoversKnownBadgeWithoutConsumingNewMessages(t *testing.T) {
	c := InboxConv{Ext: larkxID}
	c.observeInboxRead(&extproto.InboxReadBoundary{Stream: "t", Position: 10, Badge: 15, LastBadge: 25})
	c.AppUnread++ // a push arrived before the source refresh
	c.markRead()
	if c.Unread != 0 || c.ReadThrough.Badge != 25 {
		t.Fatalf("mark all persisted an unverified position: %+v", c)
	}
	c.observeInboxRead(&extproto.InboxReadBoundary{Stream: "t", Position: 10, Badge: 15, LastBadge: 29})
	if c.Unread != 4 {
		t.Fatalf("mark all consumed newer unread: %+v", c)
	}
}

func TestInboxReadPollReconcilesPushWithoutChangingTheBoundary(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "seed", Text: "示例话题", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	sync := func(source extproto.InboxReadBoundary) InboxConv {
		host.store.appRead(larkxID, map[string]extproto.ChatRead{"123": {Boundary: &source}})
		current, _ := host.store.conv(conv.ID)
		return current
	}
	boundary := extproto.InboxReadBoundary{Stream: "t", Account: "fixture-account", Position: 10, Badge: 5, LastBadge: 5, SampledMS: 1}
	sync(boundary)
	_, _, err = host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "comment", Text: "示例评论", At: time.Now(), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	if current, _ := host.store.conv(conv.ID); current.AppUnread != 1 || current.Unread != 1 {
		t.Fatalf("expected a provisional push count: %+v", current)
	}
	if current := sync(boundary); current.AppUnread != 0 || current.Unread != 0 {
		t.Fatalf("same source boundary must correct the push count: %+v", current)
	}
}

func TestInboxSourceReadMergesFieldsAndIgnoresAnOlderSample(t *testing.T) {
	c := InboxConv{Ext: larkxID}
	c.observeInboxRead(&extproto.InboxReadBoundary{Stream: "m", Account: "fixture-account", Position: 10, Badge: 5, LastBadge: 12, SampledMS: 1})
	c.observeInboxRead(&extproto.InboxReadBoundary{Stream: "m", Account: "fixture-account", Position: 9, Badge: 6, LastBadge: 9, SampledMS: 3})
	want := extproto.InboxReadBoundary{Stream: "m", Account: "fixture-account", Position: 10, Badge: 6, LastBadge: 9, SampledMS: 3}
	if *c.ReadSource != want || c.Unread != 3 {
		t.Fatalf("wanted a corrected tail and monotonically merged read fields: %+v unread=%d", c.ReadSource, c.Unread)
	}
	c.observeInboxRead(&extproto.InboxReadBoundary{Stream: "m", Account: "fixture-account", Position: 10, Badge: 5, LastBadge: 12, SampledMS: 2})
	if *c.ReadSource != want || c.Unread != 3 {
		t.Fatalf("older cached window changed the boundary: %+v unread=%d", c.ReadSource, c.Unread)
	}
}

func TestInboxReadSampleClockResetsAcrossConnectorProcesses(t *testing.T) {
	c := InboxConv{Ext: larkxID, ReadThrough: &extproto.InboxPosition{Stream: "m", Position: 11, Badge: 6}}
	c.observeInboxRead(&extproto.InboxReadBoundary{
		Stream: "m", Account: "fixture-account", Position: 10, Badge: 5, LastBadge: 12,
		SampleSource: "old-process", SampledMS: 5_000_000,
	})
	next := extproto.InboxReadBoundary{
		Stream: "m", Account: "fixture-account", Position: 9, Badge: 4, LastBadge: 10,
		SampleSource: "new-process", SampledMS: 1_000,
	}
	if !c.observeInboxRead(&next) || c.ReadSource.SampleSource != next.SampleSource ||
		c.ReadSource.SampledMS != next.SampledMS || c.ReadSource.Position != 10 ||
		c.ReadSource.Badge != 5 || c.ReadThrough == nil || c.Unread != 4 {
		t.Fatalf("connector switch froze or reset read progress: source=%+v through=%+v unread=%d", c.ReadSource, c.ReadThrough, c.Unread)
	}
	next.SampledMS, next.LastBadge = 999, 12
	if c.observeInboxRead(&next) || c.ReadSource.LastBadge != 10 {
		t.Fatalf("accepted an older snapshot from the new process: %+v", c.ReadSource)
	}
}

func TestInboxReadKeepsNativeTailAndBadgeInSync(t *testing.T) {
	for _, stream := range []string{"m", "t"} {
		t.Run(stream, func(t *testing.T) {
			tail := int64(32)
			c := InboxConv{Ext: larkxID, AtMe: true}
			source := extproto.InboxReadBoundary{
				Stream: stream, Account: "fixture-account", Position: 30, LastPosition: &tail,
				Badge: 12, LastBadge: 17,
			}
			c.observeInboxRead(&source)
			if c.AppUnread != 2 || c.Unread != 2 {
				t.Fatalf("badge delta overstates the remaining positions: %+v", c)
			}
			c.advanceInboxRead(extproto.InboxPosition{Stream: stream, Position: 32, Badge: 12})
			if c.Unread != 0 || c.ReadBase != 2 || c.AtMe {
				t.Fatalf("the acknowledged tail retained stale unread badges: %+v", c)
			}
			newTail := int64(33)
			source.LastPosition = &newTail
			if !c.observeInboxRead(&source) || c.Unread != 1 {
				t.Fatalf("a new native position failed to reappear as unread: %+v", c)
			}
			source.Position = newTail
			c.observeInboxRead(&source)
			if c.AppUnread != 0 || c.Unread != 0 {
				t.Fatalf("the source reported that the tail was read: %+v", c)
			}
		})
	}
}

func TestInboxReadThroughRetriesAfterFailureAndRestart(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)
	manifest.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })

	var calls int
	requests := make(chan extproto.ReadThrough, 4)
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MReadState {
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		}
		if method != extproto.MReadThrough {
			return nil, extproto.Errorf("unexpected", "unexpected method %s", method)
		}
		var req extproto.ReadThrough
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		calls++
		requests <- req
		if calls == 1 {
			return nil, extproto.Errorf("unavailable", "transient feishu error")
		}
		return struct{}{}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": true}}
	host.runs[larkxID] = run
	host.mu.Unlock()

	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "2", Text: "示例消息", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(20)
	conv = sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 17, LastPosition: &tail, Badge: 17, LastBadge: 20,
	})

	msg := InboxMsg{ID: "2", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
		Stream: "m", Position: 19, Badge: 19, Badged: true,
	}}}
	sp.s.signInboxRead(conv, &msg)
	payload, err := json.Marshal(map[string]any{
		"id":         conv.ID,
		"message_id": msg.ID,
		"position":   msg.InboxPosition,
		"seen_ids":   []string{"1801", "1901"},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	sp.s.inboxReadThrough(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-through", bytes.NewReader(payload)))
	if w.Code != http.StatusOK {
		t.Fatalf("read-through: %d %s", w.Code, w.Body)
	}
	// First attempt fails transiently and records backoff.
	select {
	case req := <-requests:
		if req.Position != 19 || len(req.MessageIDs) != 2 || req.MessageIDs[0] != "1801" || req.MessageIDs[1] != "1901" {
			t.Fatalf("first attempt = %+v, want pos=19 ids=[1801 1901]", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first read-through attempt did not fire")
	}

	// Wait for failure backoff to be stored.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if saved, _ := host.store.conv(conv.ID); saved.PendingReadThrough != nil && saved.PendingReadThrough.Attempts == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Simulate Hub restart / standby failover by reloading InboxConv from SQLite.
	reloadedStore := newExtStore(host.store.db)
	persisted, ok := reloadedStore.conv(conv.ID)
	if !ok || persisted.PendingReadThrough == nil || persisted.PendingReadThrough.Position != 19 || len(persisted.PendingReadThrough.MessageIDs) != 2 {
		t.Fatalf("pending read-through was not persisted across restart: %+v", persisted)
	}

	// Immediate syncRead before NextRetryAt must respect backoff (no spam).
	run.syncRead(t.Context())
	select {
	case req := <-requests:
		t.Fatalf("syncRead spammed retry before backoff elapsed: %+v", req)
	case <-time.After(50 * time.Millisecond):
	}

	// Once backoff elapses, syncRead replays the pending read-through with seen IDs and clears it on success.
	_, _, _ = host.store.changeConv(conv.ID, func(c *InboxConv) error {
		c.PendingReadThrough.NextRetryAt = time.Now().Add(-time.Second)
		return nil
	})
	run.syncRead(t.Context())
	select {
	case req := <-requests:
		if req.Contribution != larkxID || req.Chat != "123" || req.Account != "456" || req.Position != 19 ||
			len(req.MessageIDs) != 2 || req.MessageIDs[0] != "1801" || req.MessageIDs[1] != "1901" {
			t.Fatalf("replay sent %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("syncRead did not replay pending read-through")
	}

	saved, _ := host.store.conv(conv.ID)
	if saved.PendingReadThrough != nil {
		t.Fatalf("pending read-through was not cleared after successful replay: %+v", saved.PendingReadThrough)
	}
	// Subsequent syncRead must not send duplicate RPCs.
	run.syncRead(t.Context())
	select {
	case req := <-requests:
		t.Fatalf("unexpected duplicate replay %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestInboxReplyMarksOnlyVisibleAndRepliedMessagesWithoutSwallowingUnseen(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead, capSend, capLarkInbox)
	manifest.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })

	readThroughs := make(chan extproto.ReadThrough, 4)
	readSeens := make(chan extproto.ReadSeen, 4)
	readMarks := make(chan extproto.ReadChats, 4)
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MChannelSend:
			return extproto.SendResult{MessageID: "9001"}, nil
		case extproto.MReadThrough:
			var req extproto.ReadThrough
			_ = json.Unmarshal(raw, &req)
			readThroughs <- req
			return struct{}{}, nil
		case extproto.MReadSeen:
			var req extproto.ReadSeen
			_ = json.Unmarshal(raw, &req)
			readSeens <- req
			return struct{}{}, nil
		case extproto.MReadMark:
			var req extproto.ReadChats
			_ = json.Unmarshal(raw, &req)
			readMarks <- req
			return extproto.ReadMarked{}, nil
		default:
			return struct{}{}, nil
		}
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": true}}
	host.runs[larkxID] = &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Unlock()

	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "113", Text: "msg 13", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(15)
	conv = sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 10, LastPosition: &tail, Badge: 10, LastBadge: 15,
	})

	// Case A: user scrolled through 13 (14, 15 unseen below) and replied to 112.
	msg13 := InboxMsg{ID: "113", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
		Stream: "m", Position: 13, Badge: 13, Badged: true,
	}}}
	sp.s.signInboxRead(conv, &msg13)
	bodyA, _ := json.Marshal(map[string]any{
		"id":              conv.ID,
		"text":            "reply A",
		"reply_to":        "112",
		"reply_mode":      "quote",
		"read_message_id": msg13.ID,
		"read_position":   msg13.InboxPosition,
		"read_seen_ids":   []string{"111", "112", "113"},
	})
	w := httptest.NewRecorder()
	sp.s.inboxReply(w, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(bodyA)))
	if w.Code != http.StatusOK {
		t.Fatalf("reply A: %d %s", w.Code, w.Body)
	}
	select {
	case req := <-readThroughs:
		if req.Position != 13 || len(req.MessageIDs) != 3 || req.MessageIDs[0] != "111" || req.MessageIDs[2] != "113" {
			t.Fatalf("reply A read-through = %+v, want pos=13 ids=[111 112 113]", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reply A did not trigger read-through")
	}
	select {
	case req := <-readMarks:
		t.Fatalf("reply A must not call MReadMark for unseen tail: %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
	saved, _ := host.store.conv(conv.ID)
	if saved.Unread != 2 {
		t.Fatalf("unseen messages 14..15 were swallowed: unread=%d, want 2", saved.Unread)
	}

	// Case B: unseen messages exist above (no contiguous read_position), replying to 115 with 115 visible.
	bodyB, _ := json.Marshal(map[string]any{
		"id":            conv.ID,
		"text":          "reply B",
		"reply_to":      "115",
		"reply_mode":    "quote",
		"read_seen_ids": []string{"115"},
	})
	w = httptest.NewRecorder()
	sp.s.inboxReply(w, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(bodyB)))
	if w.Code != http.StatusOK {
		t.Fatalf("reply B: %d %s", w.Code, w.Body)
	}
	select {
	case req := <-readSeens:
		if !reflect.DeepEqual(req.MessageIDs, []string{"115"}) {
			t.Fatalf("reply B read-seen = %+v, want ids=[115]", req)
		}
	case req := <-readThroughs:
		t.Fatalf("reply B must use MReadSeen, not MReadThrough: %+v", req)
	case <-time.After(2 * time.Second):
		t.Fatal("reply B did not trigger messageIds-only read-seen")
	}
	saved, _ = host.store.conv(conv.ID)
	if saved.Unread != 2 {
		t.Fatalf("reply B without contiguous position should not clear unread 14..15: unread=%d", saved.Unread)
	}

	// Case C: read_back disabled -> reply must send ZERO read-through, read-seen, or read-mark requests.
	host.mu.Lock()
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": false}}
	host.mu.Unlock()
	w = httptest.NewRecorder()
	sp.s.inboxReply(w, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(bodyB)))
	if w.Code != http.StatusOK {
		t.Fatalf("reply C: %d %s", w.Code, w.Body)
	}
	select {
	case req := <-readThroughs:
		t.Fatalf("reply C with read_back=false sent %+v", req)
	case req := <-readSeens:
		t.Fatalf("reply C with read_back=false sent seen %+v", req)
	case req := <-readMarks:
		t.Fatalf("reply C with read_back=false sent mark %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestInboxReadThroughNeverReplaysWhenReadBackDisabled(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)
	manifest.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })

	requests := make(chan extproto.ReadThrough, 2)
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MReadState {
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		}
		if method == extproto.MReadThrough {
			var req extproto.ReadThrough
			_ = json.Unmarshal(raw, &req)
			requests <- req
			return nil, extproto.Errorf("unavailable", "fail first")
		}
		return struct{}{}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": true}}
	host.runs[larkxID] = run
	host.mu.Unlock()

	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "2", Text: "示例消息", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(20)
	conv = sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 17, LastPosition: &tail, Badge: 17, LastBadge: 20,
	})
	msg := InboxMsg{ID: "2", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
		Stream: "m", Position: 19, Badge: 19, Badged: true,
	}}}
	sp.s.signInboxRead(conv, &msg)
	payload, _ := json.Marshal(map[string]any{"id": conv.ID, "message_id": msg.ID, "position": msg.InboxPosition})
	w := httptest.NewRecorder()
	sp.s.inboxReadThrough(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-through", bytes.NewReader(payload)))
	select {
	case <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("initial read-through did not fire")
	}

	// User disables read_back: syncRead must clear pending state and never call MReadThrough.
	host.mu.Lock()
	host.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"read_back": false}}
	host.mu.Unlock()
	run.syncRead(t.Context())
	select {
	case req := <-requests:
		t.Fatalf("read-back disabled still replayed %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
	saved, _ := host.store.conv(conv.ID)
	if saved.PendingReadThrough != nil {
		t.Fatalf("disabling read_back left pending read-through behind: %+v", saved.PendingReadThrough)
	}
}

func TestInboxMarkReadPositionedPushSetsExactTargetPosition(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	tail := int64(10)
	conv, _, err := host.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "m10", Text: "old", At: time.Now().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	host.store.appRead(larkxID, map[string]extproto.ChatRead{"123": {
		Boundary: &extproto.InboxReadBoundary{
			Stream: "m", Account: "456", Position: 9, LastPosition: &tail, Badge: 9, LastBadge: 10, SampledMS: 1,
		},
	}})
	// New live push with native position 11 arrives before next ReadSource refresh.
	_, _, err = host.fileIncoming(manifest, incomingMsg{
		Chat: "123", ID: "m11", Text: "new", At: time.Now(), Live: true,
		LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
			Stream: "m", Position: 11, Badge: 11, Badged: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	plan, ok := host.store.markConvRead(conv.ID)
	if !ok {
		t.Fatal("markConvRead failed")
	}
	if !plan.hasTarget || plan.target.Position == nil || *plan.target.Position != 11 {
		t.Fatalf("positioned live push should set exact target.Position=11, got %+v", plan.target)
	}
	if plan.target.MaxBadge == nil || *plan.target.MaxBadge != 11 {
		t.Fatalf("expected MaxBadge=11, got %+v", plan.target)
	}
}

func setupR1ReadSync(t *testing.T, handler func(context.Context, string, json.RawMessage) (any, error)) (*Server, *extHost, *extRun, InboxConv) {
	t.Helper()
	sp, host, _ := newExtTestHub(t)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capRead, capSend, capLarkInbox)
	man.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: false, ReadBack: true}
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	client := extproto.NewPeer(a, a, "h", nil, nil)
	conn := extproto.NewPeer(b, b, "p", handler, nil)
	go client.Serve(t.Context())
	go conn.Serve(t.Context())
	run := &extRun{
		h:      host,
		man:    man,
		peer:   client,
		cancel: func() {},
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	cfg := man.configWithDefaults(map[string]any{"read_back": true})
	cfg[larkPersonalToneKey] = ""
	cfg[larkInstructionsKey] = ""
	host.mu.Lock()
	host.cat[larkxID] = man
	host.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: cfg}
	host.runs[larkxID] = run
	host.mu.Unlock()
	conv, _, err := host.fileIncoming(man, incomingMsg{Chat: "123", ID: "113", Text: "x", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(15)
	conv = sp.s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 10, LastPosition: &tail, Badge: 10, LastBadge: 15,
	})
	return sp.s, host, run, conv
}

func postSignedReadThrough(t *testing.T, s *Server, conv InboxConv, p int64, seenOnly bool, ids ...string) {
	t.Helper()
	m := InboxMsg{ID: "113", LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{
		Stream: "m", Position: p, Badge: p, Badged: true,
	}}}
	s.signInboxRead(conv, &m)
	b, _ := json.Marshal(map[string]any{"id": conv.ID, "message_id": m.ID, "position": m.InboxPosition, "seen_ids": ids})
	w := httptest.NewRecorder()
	if seenOnly {
		s.inboxReadSeen(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-seen", bytes.NewReader(b)))
	} else {
		s.inboxReadThrough(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-through", bytes.NewReader(b)))
	}
	if w.Code != http.StatusOK {
		t.Fatalf("read-through(seenOnly=%v): %d %s", seenOnly, w.Code, w.Body)
	}
}

// P1-3: Read fails once, then own reply/mobile read moves Feishu's position to tail;
// undelivered messageIds must survive with Position=-1 and be delivered via MReadSeen on replay.
func TestInboxReadThroughFailedIDsSurviveSourceAdvance(t *testing.T) {
	throughCalls := make(chan extproto.ReadThrough, 9)
	seenCalls := make(chan extproto.ReadSeen, 9)
	s, host, run, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		switch m {
		case extproto.MReadThrough:
			var r extproto.ReadThrough
			_ = json.Unmarshal(raw, &r)
			throughCalls <- r
			return nil, extproto.Errorf("x", "429")
		case extproto.MReadSeen:
			var r extproto.ReadSeen
			_ = json.Unmarshal(raw, &r)
			seenCalls <- r
			return struct{}{}, nil
		default:
			return extproto.ReadStates{}, nil
		}
	})
	postSignedReadThrough(t, s, conv, 13, false, "111", "112", "113")
	<-throughCalls
	for i := 0; i < 100; i++ {
		c, _ := host.store.conv(conv.ID)
		if c.PendingReadThrough != nil && c.PendingReadThrough.Attempts == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tail := int64(16)
	c, _ := host.store.conv(conv.ID)
	s.observeInboxRead(c, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 16, LastPosition: &tail, Badge: 15, LastBadge: 15,
	})
	c, _ = host.store.conv(conv.ID)
	if c.PendingReadThrough == nil || c.PendingReadThrough.Position != -1 || len(c.PendingReadThrough.MessageIDs) != 3 {
		t.Fatalf("undelivered message IDs lost or position not trimmed: %+v", c.PendingReadThrough)
	}
	_, _, _ = host.store.changeConv(conv.ID, func(cur *InboxConv) error {
		cur.PendingReadThrough.NextRetryAt = time.Time{}
		return nil
	})
	run.syncRead(t.Context())
	select {
	case req := <-seenCalls:
		if !reflect.DeepEqual(req.MessageIDs, []string{"111", "112", "113"}) {
			t.Fatalf("replayed %+v, want ids=[111 112 113]", req)
		}
	case req := <-throughCalls:
		t.Fatalf("trimmed replay must use MReadSeen, not MReadThrough: %+v", req)
	case <-time.After(2 * time.Second):
		t.Fatal("undelivered message IDs were not replayed after source advance")
	}
	c, _ = host.store.conv(conv.ID)
	if c.PendingReadThrough != nil {
		t.Fatalf("pending not cleared after delivery: %+v", c.PendingReadThrough)
	}
}

// P1-1: Turning read_back off immediately drops pending backlog so re-enabling
// before the next periodic sync never sends pre-disable messages.
func TestInboxReadThroughOffOnDropsBacklog(t *testing.T) {
	calls := make(chan extproto.ReadThrough, 9)
	s, host, run, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		if m != extproto.MReadThrough {
			return extproto.ReadStates{}, nil
		}
		var r extproto.ReadThrough
		_ = json.Unmarshal(raw, &r)
		calls <- r
		return nil, extproto.Errorf("x", "429")
	})
	postSignedReadThrough(t, s, conv, 13, false, "113")
	<-calls
	for i := 0; i < 100; i++ {
		c, _ := host.store.conv(conv.ID)
		if c.PendingReadThrough != nil && c.PendingReadThrough.Attempts == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := host.configure(larkxID, func(set *ExtSetting) { set.Config["read_back"] = false }); err != nil {
		t.Fatal(err)
	}
	if c, _ := host.store.conv(conv.ID); c.PendingReadThrough != nil {
		t.Fatalf("disabling read_back did not clear backlog immediately: %+v", c.PendingReadThrough)
	}
	if _, err := host.configure(larkxID, func(set *ExtSetting) { set.Config["read_back"] = true }); err != nil {
		t.Fatal(err)
	}
	_, _, _ = host.store.changeConv(conv.ID, func(c *InboxConv) error {
		if c.PendingReadThrough != nil {
			c.PendingReadThrough.NextRetryAt = time.Time{}
		}
		return nil
	})
	run.syncRead(t.Context())
	select {
	case r := <-calls:
		t.Fatalf("backlog from before switch-off was sent: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
}

// P1-5: Concurrent read-through updates and conversation list serialization must be race-free.
func TestInboxReadThroughConcurrentSerializeRace(t *testing.T) {
	s, host, _, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		return nil, extproto.Errorf("x", "429")
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			for _, c := range host.store.list(larkxID) {
				_, _ = json.Marshal(c)
			}
		}
	}()
	for i := 0; i < 30; i++ {
		postSignedReadThrough(t, s, conv, 11+int64(i%5), false, "11"+string(rune('0'+i%10)))
	}
	<-done
}

// P2-2 + P2-3: New seen IDs arriving while an RPC is in flight drain immediately after
// settlement without waiting 30s; exceeding 200 IDs retains the newest 200.
func TestInboxReadThroughCoalescesInflightAndKeepsNewestIDs(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	calls := make(chan extproto.ReadSeen, 4)
	callNum := 0
	s, _, _, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		if m != extproto.MReadSeen {
			return struct{}{}, nil
		}
		var r extproto.ReadSeen
		_ = json.Unmarshal(raw, &r)
		callNum++
		calls <- r
		if callNum == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		return struct{}{}, nil
	})
	postSignedReadThrough(t, s, conv, 12, true, "112")
	<-firstStarted
	postSignedReadThrough(t, s, conv, 14, true, "114")
	close(releaseFirst)

	got1 := <-calls
	if !reflect.DeepEqual(got1.MessageIDs, []string{"112"}) {
		t.Fatalf("first call = %+v, want ids=[112]", got1)
	}
	select {
	case got2 := <-calls:
		if !reflect.DeepEqual(got2.MessageIDs, []string{"114"}) {
			t.Fatalf("second coalesced call = %+v, want ids=[114]", got2)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight seen IDs did not drain immediately after settlement")
	}

	// P2-3: keeping newest 200 when > 200 IDs are sanitized.
	many := make([]string, 205)
	for i := range many {
		many[i] = string(rune('1'+(i/100))) + string(rune('0'+((i/10)%10))) + string(rune('0'+(i%10)))
	}
	kept := sanitizeLarkReadIDs(many)
	if len(kept) != 200 || kept[0] != many[5] || kept[199] != many[204] {
		t.Fatalf("expected newest 200 IDs [%s..%s], got len=%d [%s..%s]",
			many[5], many[204], len(kept), kept[0], kept[len(kept)-1])
	}
}

// r2 P1-1 + P2-1 + P1-2: /api/inbox/read-seen leaves local unread intact and uses
// dedicated MReadSeen RPC so an older extension returning unknown_method preserves backlog;
// offline merge delivers contiguous position plus later seen IDs together; off/on survives DB reload.
func TestInboxReadSeenMixedVersionsAndOfflineMerge(t *testing.T) {
	// 1. /api/inbox/read-seen on bottom messages leaves unseen unread=5 and uses MReadSeen.
	seenCalls := make(chan extproto.ReadSeen, 4)
	throughCalls := make(chan extproto.ReadThrough, 4)
	s, host, _, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		switch m {
		case extproto.MReadSeen:
			var r extproto.ReadSeen
			_ = json.Unmarshal(raw, &r)
			seenCalls <- r
			return struct{}{}, nil
		case extproto.MReadThrough:
			var r extproto.ReadThrough
			_ = json.Unmarshal(raw, &r)
			throughCalls <- r
			return struct{}{}, nil
		default:
			return struct{}{}, nil
		}
	})
	postSignedReadThrough(t, s, conv, 15, true, "114", "115")
	select {
	case req := <-seenCalls:
		if !reflect.DeepEqual(req.MessageIDs, []string{"114", "115"}) {
			t.Fatalf("read-seen sent %+v, want [114 115]", req)
		}
	case req := <-throughCalls:
		t.Fatalf("read-seen must not call MReadThrough: %+v", req)
	case <-time.After(2 * time.Second):
		t.Fatal("read-seen did not dispatch MReadSeen")
	}
	if c, _ := host.store.conv(conv.ID); c.Unread != 5 {
		t.Fatalf("unseen 11..13 marked read: unread=%d, want 5", c.Unread)
	}

	// 2. Old extension returning unknown_method for MReadSeen preserves backlog (never drops or sends -1).
	oldExtMethods := make(chan string, 4)
	s2, host2, _, conv2 := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		oldExtMethods <- m
		if m == extproto.MReadSeen {
			return nil, extproto.Errorf("unknown_method", "%s", m)
		}
		return struct{}{}, nil
	})
	postSignedReadThrough(t, s2, conv2, 15, true, "114", "115")
	if got := <-oldExtMethods; got != extproto.MReadSeen {
		t.Fatalf("old extension received %s, want %s", got, extproto.MReadSeen)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c, _ := host2.store.conv(conv2.ID); c.PendingReadThrough != nil && c.PendingReadThrough.Attempts == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c, _ := host2.store.conv(conv2.ID); c.PendingReadThrough == nil || !reflect.DeepEqual(c.PendingReadThrough.MessageIDs, []string{"114", "115"}) {
		t.Fatalf("old extension unknown_method dropped backlog: %+v", c.PendingReadThrough)
	}

	// 3. Offline merge: contiguous 12 + later bottom 14,15 merges cleanly and delivers all 4 IDs on reconnect.
	mergedCalls := make(chan extproto.ReadThrough, 4)
	s3, host3, run3, conv3 := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		if m == extproto.MReadThrough {
			var r extproto.ReadThrough
			_ = json.Unmarshal(raw, &r)
			mergedCalls <- r
			return struct{}{}, nil
		}
		return extproto.ReadStates{}, nil
	})
	run3.mu.Lock()
	run3.proc.State = extStarting
	run3.mu.Unlock()
	postSignedReadThrough(t, s3, conv3, 12, false, "111", "112")
	postSignedReadThrough(t, s3, conv3, 15, true, "114", "115")
	run3.mu.Lock()
	run3.proc.State = extRunning
	run3.mu.Unlock()
	run3.syncRead(t.Context())
	select {
	case req := <-mergedCalls:
		if req.Position != 12 || !reflect.DeepEqual(req.MessageIDs, []string{"111", "112", "114", "115"}) {
			t.Fatalf("offline merge sent %+v, want pos=12 ids=[111 112 114 115]", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("offline merged backlog was not flushed on reconnect")
	}
	// Wait for settlement (syncRead or async dispatch) and confirm cleared backlog in DB.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c, _ := host3.store.conv(conv3.ID); c.PendingReadThrough == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c, _ := newExtStore(host3.store.db).conv(conv3.ID); c.PendingReadThrough != nil {
		t.Fatalf("backlog survived in DB after delivery: %+v", c.PendingReadThrough)
	}
}

// r3 P1: Page still has old boundary (10) while Hub's 30s sync already moved ReadSource
// to 16 (e.g. own reply or phone read). Seen IDs reported via /api/inbox/read-through
// must still be delivered via MReadSeen without altering local ReadThrough or Unread.
func TestInboxReadThroughStaleBoundaryKeepsSeenIDs(t *testing.T) {
	seenCalls := make(chan extproto.ReadSeen, 4)
	throughCalls := make(chan extproto.ReadThrough, 4)
	s, host, _, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		switch m {
		case extproto.MReadSeen:
			var r extproto.ReadSeen
			_ = json.Unmarshal(raw, &r)
			seenCalls <- r
			return struct{}{}, nil
		case extproto.MReadThrough:
			var r extproto.ReadThrough
			_ = json.Unmarshal(raw, &r)
			throughCalls <- r
			return struct{}{}, nil
		default:
			return extproto.ReadStates{}, nil
		}
	})
	tail := int64(16)
	s.observeInboxRead(conv, &extproto.InboxReadBoundary{
		Stream: "m", Account: "456", Position: 16, LastPosition: &tail, Badge: 15, LastBadge: 15,
	})
	before, _ := host.store.conv(conv.ID)
	postSignedReadThrough(t, s, conv, 13, false, "111", "112", "113")
	select {
	case req := <-seenCalls:
		if !reflect.DeepEqual(req.MessageIDs, []string{"111", "112", "113"}) {
			t.Fatalf("stale boundary read-through sent %+v, want ids=[111 112 113]", req)
		}
	case req := <-throughCalls:
		t.Fatalf("stale boundary must use MReadSeen, not MReadThrough: %+v", req)
	case <-time.After(time.Second):
		c, _ := host.store.conv(conv.ID)
		t.Fatalf("http=200 but seen IDs dropped; pending=%+v", c.PendingReadThrough)
	}
	after, _ := host.store.conv(conv.ID)
	if after.Unread != before.Unread || !sameInboxPosition(after.ReadThrough, before.ReadThrough) {
		t.Fatalf("stale boundary changed local read state: before=(unread=%d through=%+v) after=(unread=%d through=%+v)",
			before.Unread, before.ReadThrough, after.Unread, after.ReadThrough)
	}
}

// P2-4: Reply without read snapshot fields (e.g. prompt-button preview) clears local
// unread immediately without triggering a Feishu read-mark RPC.
func TestInboxReplyWithoutSnapshotClearsLocalUnreadWithoutFeishuRPC(t *testing.T) {
	readRPCs := make(chan string, 4)
	s, host, _, conv := setupR1ReadSync(t, func(_ context.Context, m string, raw json.RawMessage) (any, error) {
		switch m {
		case extproto.MChannelSend:
			return extproto.SendResult{MessageID: "9002"}, nil
		case extproto.MReadThrough, extproto.MReadSeen, extproto.MReadMark:
			readRPCs <- m
			return struct{}{}, nil
		default:
			return struct{}{}, nil
		}
	})
	body, _ := json.Marshal(map[string]any{"id": conv.ID, "text": "quick preview reply"})
	w := httptest.NewRecorder()
	s.inboxReply(w, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("reply: %d %s", w.Code, w.Body)
	}
	saved, _ := host.store.conv(conv.ID)
	if saved.Unread != 0 {
		t.Fatalf("reply without snapshot left stale local unread=%d", saved.Unread)
	}
	select {
	case m := <-readRPCs:
		t.Fatalf("reply without snapshot must not send Feishu read RPC %s", m)
	case <-time.After(100 * time.Millisecond):
	}
}
