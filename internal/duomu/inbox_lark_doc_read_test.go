package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkDocAutomaticRead(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		off, fail  bool
		calls      int
	}{
		{name: "open", path: "/api/inbox/conv/open", calls: 1},
		{name: "single", path: "/api/inbox/read", calls: 1},
		{name: "all", path: "/api/inbox/read-all", calls: 2},
		{name: "open local", path: "/api/inbox/conv/open", off: true},
		{name: "single local", path: "/api/inbox/read", off: true},
		{name: "all local", path: "/api/inbox/read-all", off: true},
		{name: "open failure", path: "/api/inbox/conv/open", fail: true, calls: 1},
		{name: "single failure", path: "/api/inbox/read", fail: true, calls: 1},
		{name: "all failure", path: "/api/inbox/read-all", fail: true, calls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			now := time.Now().UTC().Truncate(time.Second)
			first, second, other := fixtureLarkDoc(now), fixtureLarkDoc(now.Add(time.Second)), fixtureLarkDoc(now)
			second.ID, second.Doc.Notice.ID = "doc:"+fixtureDocOtherNotice, fixtureDocOtherNotice
			other.Doc.Source.FeedID, other.Doc.Notice.FeedID, other.Doc.Source.Token = "1003", "1003", "other_doc"
			other.ChatID = larkDocChat(other.Doc.Source)
			firstID, otherID := convID(larkxID, first.ChatID), convID(larkxID, other.ChatID)
			for _, event := range []extproto.Message{first, second, other} {
				if err := h.store.receiveLarkDoc(event); err != nil {
					t.Fatal(err)
				}
			}
			// A notification previously read with sync disabled must still be sent.
			if err := h.store.markLarkDoc(firstID, fixtureDocNotice, nil); err != nil {
				t.Fatal(err)
			}
			c, _ := h.store.conv(firstID)
			hubConn, connectorConn := net.Pipe()
			defer hubConn.Close()
			defer connectorConn.Close()
			requests := make(chan extproto.LarkDocRequest, 8)
			local := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
			remote := extproto.NewPeer(connectorConn, connectorConn, "doc-test", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				var req extproto.LarkDocRequest
				if err := json.Unmarshal(raw, &req); err != nil || method != extproto.MInboxLarkDoc {
					t.Errorf("unexpected connector call %s: %v", method, err)
				}
				switch req.Action {
				case "list", "emoji":
					return extproto.LarkDocResult{Status: "ok", Lark: &extproto.LarkInbox{}}, nil
				case "read_many":
					requests <- req
				default:
					t.Errorf("unexpected document action %q", req.Action)
					return nil, extproto.Errorf("unexpected", "unexpected action")
				}
				if tc.fail && req.Source.FeedID == first.Doc.Source.FeedID {
					return nil, extproto.Errorf("uncertain", "飞书仍有未读")
				}
				return extproto.LarkDocResult{Status: "read"}, nil
			}, nil)
			go local.Serve(t.Context())
			go remote.Serve(t.Context())
			manifest := fakeManifest(larkxID, "receive")
			manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkDoc)
			h.mu.Lock()
			h.cat[larkxID] = manifest
			h.runs[larkxID] = &extRun{h: h, man: manifest, peer: local, proc: extProcState{State: extRunning},
				status: extproto.Status{State: extproto.StateOK, AccountID: first.Doc.Source.Account}}
			if tc.off {
				h.sets[larkxID] = ExtSetting{ID: larkxID, Config: map[string]any{"doc_read_back": false}}
			}
			h.mu.Unlock()

			preview := httptest.NewRecorder()
			sp.s.inboxConv(preview, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?preview=1&id="+url.QueryEscape(firstID), nil))
			if current, _ := h.store.conv(firstID); len(requests) != 0 || current.Unread != 1 {
				t.Fatalf("preview changed read state: %+v", current)
			}
			w := httptest.NewRecorder()
			if tc.path == "/api/inbox/conv/open" {
				sp.s.inboxConv(w, httptest.NewRequest(http.MethodPost, tc.path+"?id="+url.QueryEscape(firstID), nil))
				if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "read_error") != tc.fail {
					t.Fatalf("unexpected open response: %d %s", w.Code, w.Body)
				}
			} else {
				body := map[string]any{"ids": []string{firstID, otherID}}
				if tc.path == "/api/inbox/read" {
					body["ids"] = []string{firstID}
					body["if_current"] = inboxReadPosition{LastAt: c.LastAt, Unread: c.Unread, AppUnread: c.AppUnread}
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(string(raw))))
				want := http.StatusOK
				if tc.fail {
					want = http.StatusBadGateway
				}
				if w.Code != want {
					t.Fatalf("status %d want %d: %s", w.Code, want, w.Body)
				}
			}
			if len(requests) != tc.calls {
				t.Fatalf("read calls = %d, want %d", len(requests), tc.calls)
			}
			byFeed := make(map[string]extproto.LarkDocRequest, tc.calls)
			for i := 0; i < tc.calls; i++ {
				req := <-requests
				byFeed[req.Source.FeedID] = req
			}
			if tc.calls > 0 {
				req, ok := byFeed[first.Doc.Source.FeedID]
				if !ok || req.Action != "read_many" || req.Source != first.Doc.Source ||
					strings.Join(req.Notices, ",") != fixtureDocNotice+","+fixtureDocOtherNotice {
					t.Fatalf("first document scope: %+v", req)
				}
			}
			if tc.calls > 1 {
				req, ok := byFeed[other.Doc.Source.FeedID]
				if !ok || req.Source != other.Doc.Source || strings.Join(req.Notices, ",") != fixtureDocNotice {
					t.Fatalf("second document scope: %+v", req)
				}
			}
			wantApp := 0
			if tc.off || tc.fail {
				wantApp = 2
			}
			if current, _ := h.store.conv(firstID); current.Unread != 0 || current.AppUnread != wantApp {
				t.Fatalf("first document local/remote state: %+v", current)
			}
			wantLocal, wantApp := 1, 1
			if tc.path == "/api/inbox/read-all" {
				wantLocal = 0
				if !tc.off {
					wantApp = 0
				}
			}
			if current, _ := h.store.conv(otherID); current.Unread != wantLocal || current.AppUnread != wantApp {
				t.Fatalf("second document local/remote state: %+v", current)
			}
		})
	}
}
