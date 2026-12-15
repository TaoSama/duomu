package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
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
		if want := (extproto.ReadThrough{Contribution: larkxID, Chat: "123", Account: "456", Position: 19}); req != want {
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
