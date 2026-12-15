package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkBotGroupKindCannotChange(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: "dm", ID: "fake-dm", Sender: botOwner, Text: "hello"})
	c, _ := f.h.store.conv(convID(larkBotID, botGroup))
	if c.Kind != chatGroup || len(f.sp.st.Triggers) != 0 || c.Preview != "" {
		t.Fatalf("accepted a chat kind change: %+v, triggers=%v", c, f.sp.st.Triggers)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "ping", Sender: botOwner, Text: "/ai", Addressed: true})
	if len(f.sp.st.Triggers) != 1 || !strings.Contains(f.sp.st.Triggers[0].LarkText, "只发了触发词") {
		t.Fatalf("expected the empty command prompt, got %v", f.sp.st.Triggers)
	}
}

func TestLarkBotGroupSendsAsBot(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	id := convID(larkBotID, botGroup)
	c, _ := f.h.store.conv(id)
	if as, media, _ := f.h.convSendCaps(c); as != "bot" || media != "none" {
		t.Fatalf("send caps = %s %s", as, media)
	}
	rec := httptest.NewRecorder()
	f.sp.s.inboxDraftStart(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/draft", strings.NewReader(fmt.Sprintf(`{"id":%q}`, id))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bot draft accepted: %d %s", rec.Code, rec.Body)
	}
	o, err := f.h.sendInboxReply(c, "test", false, runInfo{}, nil, "", "")
	if err != nil || o.State != extproto.DeliverySent {
		t.Fatalf("bot manual reply %v, %v", o, err)
	}
	var found bool
	for _, m := range f.h.store.msgs(id, time.Time{}) {
		if m.Ref == o.Ref {
			found = true
			if m.Human {
				t.Fatal("bot send recorded as a human message")
			}
		}
	}
	if !found {
		t.Fatal("sent message missing")
	}
}

func TestLarkBotRouterTimerReplyUsesExactTrigger(t *testing.T) {
	f := newBotTestFixture(t)
	msg := extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "ask", Sender: botOwner, Text: "hello"}
	botReceive(t, f.bot, msg)
	thread := larkBotSource + ":" + botDM
	timer := f.sp.Ingest("timer", thread, "timer", "run", "", "", "timer-1")
	msg.ID = "next"
	botReceive(t, f.bot, msg)
	reply := func(target, id string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		f.sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply",
			strings.NewReader(fmt.Sprintf(`{"thread":%q,"text":"result","re":%q}`, target, "#"+id))))
		return rec.Code
	}
	if got := reply(thread, timer.ID); got != http.StatusOK {
		t.Fatalf("timer reply status %d", got)
	}
	recv := func() extproto.Send {
		t.Helper()
		select {
		case s := <-f.sends:
			return s
		case <-time.After(3 * time.Second):
			t.Fatal("reply not sent")
			return extproto.Send{}
		}
	}
	s := recv()
	if s.Kind != extproto.KindResult || s.ReplyTo != "" || s.Chat != botDM {
		t.Fatalf("timer result %+v", s)
	}
	f.openGroup(t)
	if got := reply(larkBotSource+":"+botGroup, timer.ID); got != http.StatusBadRequest {
		t.Fatalf("accepted timer from another thread: %d", got)
	}
}

func TestLarkBotHomeConversationUsesLiveBinding(t *testing.T) {
	f := newBotTestFixture(t)
	first := extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "old", Sender: botOwner, Text: "hello"}
	botReceive(t, f.bot, first)
	f.binding.Store(&extproto.ChannelBinding{ID: "app-2", Owner: botOwner})
	if c, ok := f.h.homeConv(t.Context(), larkBotID); ok {
		t.Fatalf("selected stale DM %+v", c)
	}
	first.ChatID, first.ID = "app-2/oc_new", "new"
	first.At = time.Now().Add(-time.Second).Format(time.RFC3339Nano) // older in the inbox than the previous DM
	botReceive(t, f.bot, first)
	c, ok := f.h.homeConv(t.Context(), larkBotID)
	if !ok || c.Chat != first.ChatID {
		t.Fatalf("current DM = %+v, %t", c, ok)
	}
}

func TestLarkBotSettledTurnDoesNotReuseAnchor(t *testing.T) {
	f := newBotTestFixture(t)
	node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/panes/pane/last" {
			writeJSON(w, http.StatusOK, map[string]string{"text": "answer", "trigger": r.URL.Query().Get("trigger")})
			return
		}
		http.NotFound(w, r)
	})
	f.sp.s.herdr, _ = remoteNode(t, f.terminal, node, true)
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "ask", Sender: botOwner, Text: "hello"})
	tg := f.sp.st.Triggers[0]
	w := &Worker{Name: "bot-dm", Thread: tg.Thread, PaneID: "pane@mac", Conv: convID(larkBotID, botDM), ConvTrigger: tg.ID,
		Status: "done", RuntimeError: true, ResumeAt: time.Now().Add(time.Minute), Resumed: 1}
	f.sp.st.Workers[w.Name] = w
	f.sp.workerSettled(t.Context(), w, false)
	if w.ConvTrigger != "" {
		t.Fatalf("completed turn retained %q", w.ConvTrigger)
	}
	f.sp.workerSettled(t.Context(), w, false)
	if outs := f.h.store.outs("conv = ?", w.Conv); len(outs) != 1 || outs[0].ReplyTo != "ask" {
		t.Fatalf("expected one anchored answer, got %v", outs)
	}
	persisted, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if got := persisted.Workers[w.Name]; got.ConvTrigger != "" || got.RuntimeError || !got.ResumeAt.IsZero() || got.Resumed != 0 {
		t.Fatalf("completed turn retained its durable anchor or recovery: %+v", got)
	}
}

func TestLarkxWorkerOnlySendsAnchoredAnswers(t *testing.T) {
	for _, tt := range []struct{ name, kind, topic, mode string }{
		{name: "direct message", kind: "dm", mode: "quote"},
		{name: "group", kind: chatGroup},
		{name: "group topic", kind: chatGroup, topic: "topic"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotTestFixture(t)
			node := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/panes/pane/last":
					writeJSON(w, http.StatusOK, map[string]string{"text": "worker answer"})
				case "/api/titles":
					writeJSON(w, http.StatusOK, map[string]any{"sessions": map[string]paneSession{"pane": {Ran: &[2]string{"claude", ""}}}})
				default:
					http.NotFound(w, r)
				}
			})
			f.sp.s.herdr, _ = remoteNode(t, f.terminal, node, true)
			botReceive(t, f.account, extproto.Message{ChatID: "chat", ChatKind: tt.kind, ID: "ask"})
			conv, _ := f.h.store.conv(convID(larkxID, "chat"))
			thread := conv.threadOf(tt.topic)
			w := &Worker{Name: "worker", Thread: thread, PaneID: "pane@mac", Conv: conv.convKey(tt.topic)}
			f.sp.st.Workers[w.Name] = w
			request := f.sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask")
			f.sp.mu.Lock()
			started := f.sp.beginDeliveryLocked(w.Name, w.PaneID, []*Trigger{request}, false)
			f.sp.mu.Unlock()
			if !started || w.ConvTrigger != request.ID {
				t.Fatal("request was not bound to the worker")
			}
			f.sp.workerSettled(t.Context(), w, false)
			select {
			case sent := <-f.sends:
				if sent.Chat != "chat" || sent.ReplyTo != "ask" || sent.ReplyMode != tt.mode || !strings.HasPrefix(sent.Text, "worker answer") {
					t.Fatalf("wrong reply: %+v", sent)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no channel.send for the request")
			}
			f.sp.workerSettled(t.Context(), w, false)
			if outs := f.h.store.outs("conv = ?", conv.ID); w.ConvTrigger != "" || len(outs) != 1 {
				t.Fatalf("unrelated turn sent an answer or kept the anchor: %+v, %q", outs, w.ConvTrigger)
			}
		})
	}
}
