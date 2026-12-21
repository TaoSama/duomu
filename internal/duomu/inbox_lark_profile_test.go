package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxLarkProfileSourcesAndProjection(t *testing.T) {
	s := &Server{token: "synthetic"}
	_, h, _ := newExtTestHubOn(t, s)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)
	manifest.Permissions.Network = []string{"example.invalid"}
	pipe, connector := net.Pipe()
	t.Cleanup(func() {
		for _, conn := range []net.Conn{pipe, connector} {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	requests := make(chan extproto.InboxLarkActionRequest, 4)
	host := extproto.NewPeer(pipe, pipe, "h", nil, nil)
	peer := extproto.NewPeer(connector, connector, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if method != extproto.MInboxLarkAction {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		requests <- req
		return extproto.InboxLarkActionResult{Profile: &extproto.LarkUserProfile{
			Name: "示例甲", Avatar: "https://example.invalid/avatar.png", Cover: "http://example.invalid/cover.png",
			Leader: &extproto.LarkProfileLeader{ID: "42", Name: "示例乙"}, DMID: "11",
		}}, nil
	}, nil)
	go host.Serve(t.Context())
	go peer.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	h.store.mu.Lock()
	h.store.convs["larkx:11"] = &InboxConv{ID: "larkx:11", Ext: larkxID, Chat: "11", Kind: "dm"}
	h.store.convs["larkx:12"] = &InboxConv{ID: "larkx:12", Ext: larkxID, Chat: "12", Kind: "group"}
	h.store.convs["larkx:13"] = &InboxConv{ID: "larkx:13", Ext: larkxID, Chat: "13", Kind: "dm", Tags: []string{"bot"}}
	h.store.mu.Unlock()

	post := func(body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.inboxLarkAction(w, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-action", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("status %d, want %d (%s)", w.Code, want, w.Body)
		}
		return w
	}
	for _, body := range []string{
		`{"action":"get_user_profile","id":"larkx:11","message_id":"21"}`,
		`{"action":"get_user_profile","id":"larkx:12"}`,
		`{"action":"get_user_profile","id":"larkx:12","message_id":"21","leaders":["bad"]}`,
		`{"action":"get_user_profile","id":"larkx:13"}`,
	} {
		post(body, http.StatusBadRequest)
	}
	if len(requests) != 0 {
		t.Fatal("invalid source reached the connector")
	}

	group := post(`{"action":"get_user_profile","id":"larkx:12","chat_id":"99","message_id":"21","leaders":["42"]}`, http.StatusOK)
	req := <-requests
	if req.ChatID != "12" || req.MessageID != "21" || len(req.Leaders) != 1 || req.Leaders[0] != "42" {
		t.Fatalf("source rewritten incorrectly: %+v", req)
	}
	var reply extproto.InboxLarkActionResult
	if err := json.Unmarshal(group.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	p := reply.Profile
	if group.Header().Get("Cache-Control") != "no-store" || p == nil || p.DMID != "larkx:11" ||
		p.Cover != "" || !strings.HasPrefix(p.Avatar, "/api/inbox/avatar?") {
		t.Fatalf("profile projection: %+v", p)
	}
	dm := post(`{"action":"get_user_profile","id":"larkx:11"}`, http.StatusOK)
	if strings.Contains(dm.Body.String(), "dm_id") {
		t.Fatal("profile linked back to the current conversation")
	}
}
