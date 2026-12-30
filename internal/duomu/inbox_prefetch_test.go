package duomu

import (
	"context"
	"encoding/json"
	"fmt"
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
			Messages: []extproto.Message{{ID: "5", ChatID: chat, At: at.Add(-time.Hour).Format(time.RFC3339), Updated: true,
				View: &extproto.MessageView{Kind: "recalled"}}, {ID: "6", ChatID: chat, At: at.Add(-time.Hour).Format(time.RFC3339), Text: "改过的旧消息", Updated: true}, {ID: "7", ChatID: chat, At: at.Add(-time.Minute).Format(time.RFC3339), Updated: true,
				View: &extproto.MessageView{Kind: "recalled"}}, {ID: "8", ChatID: chat, At: at.Format(time.RFC3339), Text: "改过的消息", Updated: true}, {ID: "9", ChatID: chat, At: at.Add(time.Minute).Format(time.RFC3339), SenderName: "示例", Text: "较新的消息",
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
	// One Duomu does not handle: the answer passes through, and the hub's
	// database is the same afterwards, down to the recalled message in it.
	h.store.update(seed.ID, func(c *InboxConv) { c.On = false })
	for _, id := range []string{"5", "6"} { // left from when it was handled
		h.store.addMsg(InboxMsg{ID: id, Conv: seed.ID, At: at.Add(-time.Hour), Text: "原来的消息"})
	}
	var tables []string
	names, err := h.store.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND (name GLOB 'ext_*' OR name GLOB 'inbox_*' OR name = 'triggers')`)
	if err != nil {
		t.Fatal(err)
	}
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	names.Close()
	if !slices.Contains(tables, "ext_msgs") || !slices.Contains(tables, "ext_msg_recalls") {
		t.Fatalf("tables: %v", tables)
	}
	rows := func() (all []string) {
		t.Helper()
		for _, table := range tables {
			res, err := h.store.db.Query("SELECT * FROM " + table)
			if err != nil {
				t.Fatal(err)
			}
			cols, _ := res.Columns()
			for res.Next() {
				vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if err := res.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				all = append(all, fmt.Sprintf("%s %q", table, vals))
			}
			res.Close()
		}
		return all
	}
	closed, stored := func() InboxConv { c, _ := h.store.conv(seed.ID); return c }(), rows()
	for _, lang := range []string{"", "&lang=zh"} {
		get("&prefetch=1" + lang)
	}
	time.Sleep(50 * time.Millisecond) // recalls are written behind the answer
	if after, _ := h.store.conv(seed.ID); !reflect.DeepEqual(after, closed) || !slices.Equal(rows(), stored) {
		t.Fatalf("prefetch of a closed chat left a trace:\n%+v\n%+v\n%q\n%q", closed, after, stored, rows())
	}
	mu.Lock()
	got = slices.Clone(calls)
	mu.Unlock()
	if !slices.Equal(got, slices.Repeat([]string{extproto.MInboxRecent}, 4)) {
		t.Fatalf("prefetch of a closed chat asked the extension for %v", got)
	}
	// Of other apps such a chat is not even asked for.
	other, _, err := h.fileIncoming(fakeManifest("wechat", "receive"), incomingMsg{Chat: "x", ID: "1", Text: "消息", At: at, Live: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?prefetch=1&id="+url.QueryEscape(other.ID), nil))
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("prefetch of a closed chat of another app: %d %q", rec.Code, rec.Body)
	}
	h.store.update(seed.ID, func(c *InboxConv) { c.On = true })
	// The same answer to a real read does move the state, so the test can fail.
	get("&lang=zh")
	if after, _ := h.store.conv(seed.ID); after.Unread != 0 || !after.LastAt.After(before.LastAt) {
		t.Fatalf("a real read did not follow the source: %+v", after)
	}
}
