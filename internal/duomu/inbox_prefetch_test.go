package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Reading a conversation ahead must leave no trace: not on the hub's list or
// its unread counts, and not in Feishu, even when the answer says it was read
// elsewhere or carries a newer message.
func TestInboxPrefetchLeavesReadStateAlone(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	const chat = "123"
	at := time.Now().Truncate(time.Second)
	var mu sync.Mutex
	var calls []string
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		last := int64(9)
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{{ID: "9", ChatID: chat, At: at.Add(time.Minute).Format(time.RFC3339), SenderName: "示例", Text: "较新的消息",
				LarkMessage: extproto.LarkMessage{InboxPosition: &extproto.InboxPosition{Stream: "m", Position: 9, Badge: 9, Badged: true}}}},
			History: &extproto.InboxHistory{Read: &extproto.InboxReadBoundary{Account: "me", Stream: "m", Position: 9, Badge: 9, LastBadge: 9,
				LastPosition: &last, SampleSource: "s", SampledMS: 1}},
		}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	seed, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "8", Text: "未读消息", At: at, Live: true})
	if err != nil {
		t.Fatal(err)
	}
	h.store.update(seed.ID, func(c *InboxConv) { c.On, c.Unread, c.AppUnread = true, 3, 3 })
	before, _ := h.store.conv(seed.ID)

	get := func(extra string) {
		t.Helper()
		rec := httptest.NewRecorder()
		sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+url.QueryEscape(seed.ID)+extra, nil))
		var got struct{ Msgs []InboxMsg }
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got.Msgs) == 0 {
			t.Fatalf("read %q: %d %s", extra, rec.Code, rec.Body)
		}
	}
	for _, lang := range []string{"", "&lang=zh"} {
		get("&prefetch=1" + lang)
		if after, _ := h.store.conv(seed.ID); !reflect.DeepEqual(after, before) {
			t.Fatalf("prefetch%s changed the conversation:\n%+v\n%+v", lang, before, after)
		}
	}
	mu.Lock()
	got := slices.Clone(calls)
	mu.Unlock()
	if want := []string{extproto.MInboxRecent, extproto.MInboxRecent}; !slices.Equal(got, want) {
		t.Fatalf("prefetch asked the extension for %v, want one plain read each", got)
	}
	// A chat Duomu does not handle is not even asked for.
	h.store.update(seed.ID, func(c *InboxConv) { c.On = false })
	rec := httptest.NewRecorder()
	sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?prefetch=1&id="+url.QueryEscape(seed.ID), nil))
	mu.Lock()
	asked := len(calls)
	mu.Unlock()
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || asked != len(got) {
		t.Fatalf("prefetch of a closed chat: %d %q, %d calls", rec.Code, rec.Body, asked)
	}
	h.store.update(seed.ID, func(c *InboxConv) { c.On = true })
	// The same answer to a real read does move the state, so the test can fail.
	get("&lang=zh")
	if after, _ := h.store.conv(seed.ID); after.Unread != 0 || !after.LastAt.After(before.LastAt) {
		t.Fatalf("a real read did not follow the source: %+v", after)
	}
}
