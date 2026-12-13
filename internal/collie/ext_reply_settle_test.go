package collie

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TaoSama/collie/internal/extproto"
)

// replySettleHub runs a wechat-like extension whose channel.send answers
// with answer; it returns the reply thread.
func replySettleHub(t *testing.T, answer func() (any, error)) (*Super, *extHost, string) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest("wechat", "receive")
	h.cat["wechat"] = m
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
	h.mu.Lock()
	h.runs["wechat"] = r
	h.mu.Unlock()
	client, server := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	r.peer = extproto.NewPeer(client, client, "h", nil, nil)
	remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			t.Errorf("unexpected request %s", method)
		}
		return answer()
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())
	conv := "wechat:u1"
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: "wechat", Chat: "u1", On: true}
	h.store.mu.Unlock()
	return sp, h, "ext:" + conv
}

func TestReplyReportsRejectedExtensionSend(t *testing.T) {
	sp, h, thread := replySettleHub(t, func() (any, error) {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "picture rejected")
	})
	rec := httptest.NewRecorder()
	sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(`{"thread":"`+thread+`","text":"图"}`)))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "picture rejected") {
		t.Fatalf("superReply = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct{ Sent string }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Sent == "" {
		t.Fatalf("response %s: %v", rec.Body.String(), err)
	}
	if got := h.store.out(resp.Sent); got == nil || got.State != extproto.DeliveryFailed {
		t.Fatalf("outbox %+v", got)
	}
}

func TestReplyReportsSentAndDeferredState(t *testing.T) {
	for _, tc := range []struct {
		answer extproto.SendResult
		want   string
	}{
		{extproto.SendResult{MessageID: "m1"}, `"ok":true,"sent":"REF","state":"sent"`},
		{extproto.SendResult{Deferred: true, Reason: "等你发一条消息"}, `"deferred":true,"hint":"已排队还没送达，条件满足后自动发出，不要重发","reason":"等你发一条消息","sent":"REF","state":"deferred"`},
	} {
		sp, _, thread := replySettleHub(t, func() (any, error) { return tc.answer, nil })
		rec := httptest.NewRecorder()
		sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(`{"thread":"`+thread+`","text":"好"}`)))
		var resp struct{ Sent string }
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("superReply = %d: %s", rec.Code, rec.Body.String())
		}
		if got, want := strings.TrimSpace(rec.Body.String()), "{"+strings.ReplaceAll(tc.want, "REF", resp.Sent)+"}"; got != want {
			t.Fatalf("superReply = %s, want %s", got, want)
		}
	}
}

func TestReplyRefusedWithWakeTimeoutLeavesNoTimer(t *testing.T) {
	sp, _, thread := replySettleHub(t, func() (any, error) {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "picture rejected")
	})
	sp.s.token = "tok"
	sp.s.auths = newAuth(sp.db, sp.s.token)
	req := httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(`{"thread":"`+thread+`","text":"图","wake_timeout":"2h","wake_from":["u1"]}`))
	req.Header.Set("Authorization", "Bearer "+sp.s.token)
	rec := httptest.NewRecorder()
	sp.s.superReply(rec, req)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "wake_timer") {
		t.Fatalf("superReply = %d: %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	timers := len(sp.st.Timers)
	sp.mu.Unlock()
	var rows int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM timers`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if timers != 0 || rows != 0 {
		t.Fatalf("refused send left %d timers in memory, %d rows", timers, rows)
	}
}

func TestReplyReportsUncertainSend(t *testing.T) {
	sp, _, thread := replySettleHub(t, func() (any, error) {
		return nil, extproto.Errorf(extproto.ErrUncertain, "no receipt")
	})
	rec := httptest.NewRecorder()
	sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(`{"thread":"`+thread+`","text":"好"}`)))
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"uncertain":true`) || strings.Contains(body, `"ok"`) {
		t.Fatalf("superReply = %d: %s", rec.Code, body)
	}
}

// An extension reports an expired send through channel.delivery before it
// answers the send itself.
func TestReplyReportsExpiredSend(t *testing.T) {
	var h *extHost
	sp, h, thread := replySettleHub(t, func() (any, error) {
		for _, o := range h.store.outs(`state = ?`, outPending) {
			o.State, o.Reason = extproto.DeliveryExpired, "window closed"
			if err := h.store.putOutIf(o, outPending); err != nil {
				return nil, err
			}
		}
		return nil, extproto.Errorf(extproto.ErrCannotSend, "expired")
	})
	rec := httptest.NewRecorder()
	sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(`{"thread":"`+thread+`","text":"好"}`)))
	if body := rec.Body.String(); rec.Code != http.StatusBadGateway || !strings.Contains(body, `"state":"expired"`) || !strings.Contains(body, "window closed") {
		t.Fatalf("superReply = %d: %s", rec.Code, body)
	}
}
