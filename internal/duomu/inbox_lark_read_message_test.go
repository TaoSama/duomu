package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxLarkActionReadMessageValidationAndCrossSessionBoundary(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(
		manifest.Contributes.Connector.Capabilities,
		capSend, capInboxRecent, capLarkInbox,
	)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()

	now := time.Now().Truncate(time.Second)
	conv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "7000000000000000100", ChatName: "项目协作群", ChatKind: chatGroup,
		ID: "7000000000000000379", Sender: "u_alice", SenderName: "同事甲",
		Text: "这条消息请帮忙确认", At: now, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotAction extproto.InboxLarkActionRequest
	var gotSend extproto.Send
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			gotAction = req
			if req.Action == "read_message" {
				if req.ChatID == "7000000000000000100" && req.MessageID == "7000000000000000379" {
					return extproto.InboxLarkActionResult{
						Messages: []extproto.Message{{
							ID:           "7000000000000000379",
							ChatID:       "7000000000000000100",
							Sender:       "u_alice",
							SenderName:   "同事甲",
							SenderAvatar: "https://example.invalid/avatar.png",
							Text:         "这条消息请帮忙确认",
							At:           now.Format(time.RFC3339),
						}},
					}, nil
				}
				return nil, extproto.Errorf(extproto.ErrInvalidParams, "该消息不可操作或不属于当前会话")
			}
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "unexpected action %s", req.Action)
		case extproto.MChannelSend:
			var req extproto.Send
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			gotSend = req
			return extproto.SendResult{MessageID: "7000000000000000999"}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "unexpected method %s", method)
		}
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	post := func(handler http.HandlerFunc, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}

	// 1. Valid read_message returns the message bound strictly to conv.Chat with signed avatar URL.
	rec := post(sp.s.inboxLarkAction, "/api/inbox/lark-action",
		`{"id":"`+conv.ID+`","action":"read_message","message_id":"7000000000000000379","lang":"zh"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("read_message HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("read_message Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if gotAction.ChatID != "7000000000000000100" || gotAction.MessageID != "7000000000000000379" || gotAction.Lang != "zh" {
		t.Fatalf("forwarded read_message = %+v", gotAction)
	}
	var res struct {
		Msgs []InboxMsg `json:"msgs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Msgs) != 1 {
		t.Fatalf("read_message body = %s (%v)", rec.Body.String(), err)
	}
	if res.Msgs[0].ID != "7000000000000000379" || res.Msgs[0].Text != "这条消息请帮忙确认" || !strings.HasPrefix(res.Msgs[0].Avatar, "/api/inbox/avatar?") {
		t.Fatalf("unexpected message payload: %+v", res.Msgs[0])
	}

	// 2. Cross-session / foreign message ID is rejected by connector chat boundary.
	foreign := post(sp.s.inboxLarkAction, "/api/inbox/lark-action",
		`{"id":"`+conv.ID+`","action":"read_message","message_id":"7999999999999999999","lang":"zh"}`)
	if foreign.Code != http.StatusBadGateway || !strings.Contains(foreign.Body.String(), "不属于当前会话") {
		t.Fatalf("foreign read_message = HTTP %d: %s", foreign.Code, foreign.Body.String())
	}

	// 3. Invalid parameter combinations are rejected with 400.
	for _, bad := range []string{
		`{"id":"` + conv.ID + `","action":"read_message"}`,
		`{"id":"` + conv.ID + `","action":"read_message","message_id":"7000000000000000379","thread_id":"92"}`,
		`{"id":"` + conv.ID + `","action":"read_message","message_id":"7000000000000000379","comment_id":"93"}`,
		`{"id":"` + conv.ID + `","action":"read_message","message_id":"7000000000000000379","target":"larkx:other"}`,
		`{"id":"` + conv.ID + `","action":"read_message","message_id":"7000000000000000379","lang":"fr"}`,
	} {
		w := post(sp.s.inboxLarkAction, "/api/inbox/lark-action", bad)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d: %s", bad, w.Code, w.Body.String())
		}
	}

	// 4. Confirming a watch reminder draft quoting an ordinary group message sends with reply_mode=quote.
	entry := &Entry{
		ID: "e1001", Role: "collie", Thread: mainThread, Text: "已代拟草稿", At: now,
		InboxReminder: &inboxReminder{
			Href:            "#/inbox/larkx/7000000000000000100/7000000000000000379",
			Draft:           "好的，我来核对一下",
			WatchNoAIFooter: true,
		},
	}
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, entry)
	sp.mu.Unlock()

	replyRec := post(sp.s.inboxReply, "/api/inbox/reply",
		`{"id":"`+conv.ID+`","text":"好的，我来核对一下","ai_footer":false,"reply_to":"7000000000000000379","reply_mode":"quote","reminder_entry_id":"e1001"}`)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("inboxReply HTTP %d: %s", replyRec.Code, replyRec.Body.String())
	}
	if gotSend.Chat != "7000000000000000100" || gotSend.ReplyTo != "7000000000000000379" || gotSend.ReplyMode != "quote" {
		t.Fatalf("channel.send = %+v, want quote reply to 7000000000000000379", gotSend)
	}
}
