package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestOutboxMaintenance(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	st := newExtStore(db)
	cutoff := time.Unix(1000, 500)
	older := cutoff.Add(-time.Second)
	sameSecondBefore := cutoff.Add(-time.Nanosecond)
	sameSecondAfter := cutoff.Add(time.Nanosecond)

	t.Run("expiration", func(t *testing.T) {
		for _, o := range []OutboxItem{
			{Ref: "expire-older", At: older, State: outPending},
			{Ref: "expire-before", At: sameSecondBefore, State: outPending},
			{Ref: "expire-equal", At: cutoff, State: outPending},
			{Ref: "expire-after", At: sameSecondAfter, State: outPending},
			{Ref: "expire-sent", At: older, State: extproto.DeliverySent},
		} {
			st.putOut(&o)
		}
		st.expireStale(cutoff)
		for ref, want := range map[string]string{
			"expire-older": "expired", "expire-before": "expired",
			"expire-equal": outPending, "expire-after": outPending, "expire-sent": extproto.DeliverySent,
		} {
			if o := st.out(ref); o == nil || o.State != want {
				t.Errorf("%s = %+v, want state %s", ref, o, want)
			}
		}
	})

	t.Run("retention", func(t *testing.T) {
		dir := t.TempDir()
		for _, tt := range []struct {
			ref, state     string
			at             time.Time
			wantRow        bool
			wantAttachment bool
		}{
			{"trim-older", extproto.DeliverySent, older, false, false},
			{"trim-before", extproto.DeliverySent, sameSecondBefore, true, false},
			{"trim-equal", extproto.DeliverySent, cutoff, true, true},
			{"trim-after", extproto.DeliverySent, sameSecondAfter, true, true},
			{"trim-pending", outPending, older, true, true},
			{"trim-deferred", extproto.DeliveryDeferred, older, false, false},
		} {
			t.Run(tt.ref, func(t *testing.T) {
				path := filepath.Join(dir, tt.ref)
				if err := os.WriteFile(path, []byte("attachment"), 0o600); err != nil {
					t.Fatal(err)
				}
				st.putOut(&OutboxItem{Ref: tt.ref, At: tt.at, State: tt.state, Files: []OutFile{{Path: path}}})
				st.trimOutbox(cutoff.Add(outboxKeep))
				if got := st.out(tt.ref) != nil; got != tt.wantRow {
					t.Errorf("row kept = %t, want %t", got, tt.wantRow)
				}
				_, err := os.Stat(path)
				if tt.wantAttachment && err != nil || !tt.wantAttachment && !os.IsNotExist(err) {
					t.Errorf("attachment stat error = %v, want file present = %t", err, tt.wantAttachment)
				}
			})
		}
	})

	t.Run("retry", func(t *testing.T) {
		for _, o := range []OutboxItem{
			{Ref: "retry-new", Conv: "fake:new", At: cutoff, State: outPending},
			{Ref: "retry-other", Conv: "fakew:old", At: older, State: outPending},
			{Ref: "retry-case", Conv: "Fake:old", At: older, State: outPending},
			{Ref: "retry-sent", Conv: "fake:sent", At: older, State: extproto.DeliverySent},
			{Ref: "retry-old", Conv: "fake:old", At: older, State: outPending},
		} {
			st.putOut(&o)
		}
		var refs []string
		for _, o := range st.pendingOutsFor("fake") {
			refs = append(refs, o.Ref)
		}
		if want := []string{"retry-old", "retry-new"}; !slices.Equal(refs, want) {
			t.Errorf("retry candidates = %v, want %v", refs, want)
		}
	})
}

func TestDeliveryAcknowledgesPersistedState(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	h := &extHost{store: newExtStore(db)}
	r := &extRun{h: h, man: &ExtManifest{ID: "wechat"}}
	ref := "reply"
	h.store.putOut(&OutboxItem{Ref: ref, Conv: "wechat:chat", At: time.Now(), State: extproto.DeliveryDeferred})
	raw, err := json.Marshal(extproto.Delivery{Ref: ref, State: extproto.DeliverySent, MessageID: "wx-message"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_save BEFORE UPDATE ON ext_outbox BEGIN SELECT RAISE(ABORT, 'write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handle(t.Context(), extproto.MChannelDelivery, raw); err == nil {
		t.Fatal("acknowledged a failed write")
	}
	if got := h.store.out(ref); got.State != extproto.DeliveryDeferred {
		t.Fatalf("after failed write: %+v", got)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_save`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.handle(t.Context(), extproto.MChannelDelivery, raw); err != nil {
		t.Fatal(err)
	}
	got := h.store.out(ref)
	if got.State != extproto.DeliverySent || got.MessageID != "wx-message" || got.DoneAt.IsZero() {
		t.Fatalf("after replay: %+v", got)
	}
	if _, err := r.handle(t.Context(), extproto.MChannelDelivery, raw); err != nil {
		t.Fatal(err)
	}
	if again := h.store.out(ref); !again.DoneAt.Equal(got.DoneAt) {
		t.Fatalf("duplicate changed the receipt: %+v", again)
	}
}

func TestOutboxWakeRetriesNotReadySend(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	r := &extRun{h: h, man: h.manifest("fakew"), proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
	client, server := net.Pipe()
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	ready := make(chan struct{})
	r.peer = extproto.NewPeer(client, client, "h", nil, nil)
	remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			t.Errorf("unexpected request %s", method)
		}
		select {
		case <-ready:
			return extproto.SendResult{MessageID: "message"}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrNotReady, "starting")
		}
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())

	conv := "fakew:chat"
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: "fakew", Chat: "chat"}
	h.store.mu.Unlock()
	o := &OutboxItem{Ref: "warming-up", Conv: conv, At: time.Now(), State: outPending}
	h.store.putOut(o)
	if h.trySend(r, o) || h.store.out(o.Ref).State != outPending {
		t.Fatal("starting extension must leave the send pending")
	}

	close(ready)
	r.event(extproto.EChanged, json.RawMessage(`{"scope":"outbox"}`))
	if len(r.pull) != 0 {
		t.Error("outbox event also scheduled an archive pull")
	}
	waitFor(t, "pending send retried by the outbox event", func() bool {
		got := h.store.out(o.Ref)
		return got.State == extproto.DeliverySent && got.MessageID == "message"
	})
}

func TestRouterLarkxReplyUsesCurrentTurnAndExplicitTarget(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	for _, tc := range []struct {
		name, kind, topic     string
		requestAge, turnAge   time.Duration
		afterTimer            bool
		replyTo, mode, footer string
	}{
		{name: "forward to DM", kind: "dm", turnAge: 2*time.Hour + 4*time.Minute, footer: "2小时4分"},
		{name: "direct to an ordinary group", kind: chatGroup, turnAge: 2*time.Hour + 4*time.Minute, footer: "2小时4分"},
		{name: "direct to an ordinary group with no known query start", kind: chatGroup},
		{name: "quote a DM", kind: "dm", requestAge: 3*time.Hour + 7*time.Minute, turnAge: 2*time.Hour + 4*time.Minute, replyTo: "222", mode: "quote", footer: "2小时4分"},
		{name: "quote a DM received during the turn", kind: "dm", requestAge: 5 * time.Minute, turnAge: 2*time.Hour + 4*time.Minute, replyTo: "222", mode: "quote", footer: "5分"},
		{name: "reply to a specific group message", kind: chatGroup, requestAge: 3*time.Hour + 7*time.Minute, turnAge: 2*time.Hour + 4*time.Minute, replyTo: "222", footer: "2小时4分"},
		{name: "reply to a group message received during the turn", kind: chatGroup, requestAge: 5 * time.Minute, turnAge: 2*time.Hour + 4*time.Minute, replyTo: "222", footer: "5分"},
		{name: "reply in a topic", kind: chatGroup, topic: "333", turnAge: 2*time.Hour + 4*time.Minute, replyTo: "333", footer: "2小时4分"},
		{name: "reply in a topic with no known query start", kind: chatGroup, topic: "333", replyTo: "333"},
		{name: "reply to a specific topic message", kind: chatGroup, topic: "333", requestAge: 5 * time.Minute, replyTo: "222", footer: "5分"},
		{name: "no known query start", kind: "dm"},
		{name: "direct to self", kind: chatSelf},
		{name: "quote a message to self", kind: chatSelf, requestAge: 5 * time.Minute, replyTo: "222", mode: "quote", footer: "5分"},
		{name: "group reply keeps its explicit request after a timer", kind: chatGroup, requestAge: 5 * time.Minute, afterTimer: true, replyTo: "222", footer: "5分"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := InboxConv{ID: "larkx:c1", Ext: larkxID, Chat: "c1", Kind: tc.kind}
			c.setAsk(tc.topic, func(a *ConvAsk) {
				a.AskMsg, a.AskAt, a.AskBy = "111", time.Now().Add(-24*time.Hour), "previous sender"
			})
			h.store.mu.Lock()
			h.store.convs[c.ID] = &c
			h.store.mu.Unlock()
			thread := c.threadOf(tc.topic)
			var re string
			wantBy := ""
			if tc.requestAge != 0 {
				request := sp.Ingest(larkSource, thread, "request sender", "question", "", routerName, "222")
				sp.mu.Lock()
				request.At = time.Now().Add(-tc.requestAge)
				sp.mu.Unlock()
				re = request.ID
				wantBy = request.From
			}
			if tc.afterTimer {
				sp.Ingest("timer", thread, "timer", "timer result requested", "", routerName, "timer1")
			}
			sp.mu.Lock()
			sp.st.Settings.ExtFooter = "Elapsed {elapsed} by {by}"
			sp.routerTurn = nil
			if tc.turnAge != 0 {
				sp.routerTurn = &routerTurn{Pane: "router:p1", StartedAt: time.Now().Add(-tc.turnAge)}
			}
			sp.mu.Unlock()

			payload, err := json.Marshal(map[string]string{"thread": thread, "text": "answer", "re": re})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			sp.s.superReply(rec, httptest.NewRequest("POST", "/api/super/reply", strings.NewReader(string(payload))))
			var response struct{ Sent string }
			if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code != 200 || err != nil {
				t.Fatalf("reply status %d: %s (%v)", rec.Code, rec.Body, err)
			}
			o := h.store.out(response.Sent)
			var parts []string
			parts = append(parts, "Elapsed")
			if tc.footer != "" {
				parts = append(parts, tc.footer)
			}
			parts = append(parts, "by")
			if wantBy != "" {
				parts = append(parts, wantBy)
			}
			wantFooter := strings.Join(parts, " ")
			if o == nil || o.Kind != extproto.KindAnswer || o.ReplyTo != tc.replyTo || o.ReplyMode != tc.mode || o.Footer != wantFooter {
				t.Fatalf("outbox = %+v, want kind %q, reply_to %q, mode %q and footer %q", o, extproto.KindAnswer, tc.replyTo, tc.mode, wantFooter)
			}
		})
	}
}

func TestRouterReplyToClosedExtThreadWithSubscriberRetriesAfterNotReady(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	putTestManifest(h, m)
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
	h.mu.Lock()
	h.runs[larkxID] = r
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
	ready := make(chan struct{})
	firstTry := make(chan struct{}, 1)
	r.peer = extproto.NewPeer(client, client, "h", nil, nil)
	remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MChannelSend {
			t.Errorf("unexpected request %s", method)
		}
		select {
		case firstTry <- struct{}{}:
		default:
		}
		select {
		case <-ready:
			return extproto.SendResult{MessageID: "lark-msg-1"}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrNotReady, "starting")
		}
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())

	conv := larkxID + ":c_dm"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "c_dm", On: false, Handler: handlerAgent, Worker: "larkx-sub"}
	h.store.mu.Unlock()
	sp.mu.Lock()
	sp.st.Workers["larkx-sub"] = &Worker{Name: "larkx-sub", Thread: thread, Status: "done", Conv: conv}
	sp.threadLocked(thread).Subscribers = []string{"larkx-sub"}
	sp.mu.Unlock()

	rec := httptest.NewRecorder()
	sp.s.superReply(rec, httptest.NewRequest("POST", "/api/super/reply", strings.NewReader(
		`{"thread":"`+thread+`","text":"六方分工表已建好"}`)))
	if rec.Code != 200 {
		t.Fatalf("superReply = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK   bool   `json:"ok"`
		Sent string `json:"sent"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || resp.Sent == "" {
		t.Fatalf("unexpected superReply response: %s", rec.Body.String())
	}
	<-firstTry
	if got := h.store.out(resp.Sent); got == nil || got.State != outPending {
		t.Fatalf("send should remain pending on not_ready, got %+v", got)
	}

	close(ready)
	r.event(extproto.EChanged, json.RawMessage(`{"scope":"outbox"}`))
	waitFor(t, "router reply delivered after outbox wake", func() bool {
		got := h.store.out(resp.Sent)
		return got != nil && got.State == extproto.DeliverySent && got.MessageID == "lark-msg-1"
	})
}

func TestConvWorkerInternalErrorsStayInCollie(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}

	conv := larkxID + ":c_dm"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "c_dm", Name: "示例乙"}
	h.store.mu.Unlock()

	w := &Worker{Name: "larkx-5edd68", Kind: "codex", Thread: thread, PaneID: pane, Conv: conv, Status: "done"}
	w.ConvTrigger = sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask").ID

	// 1. Missing transcript must notify Collie (chat:main) and never send to the external chat.
	f.panes[pane].title = "codex | me"
	sp.workerSettled(t.Context(), w, false)
	if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
		t.Fatalf("missing transcript leaked %d message(s) to external chat: %+v", len(outs), outs)
	}
	sp.mu.Lock()
	entries := append([]*Entry(nil), sp.st.Entries...)
	sp.mu.Unlock()
	if len(entries) != 1 || entries[0].Thread != mainThread || entries[0].Tone != "error" || !strings.Contains(entries[0].Text, "示例乙") {
		t.Fatalf("expected error notice in chat:main, got %+v", entries)
	}

	// 2. An account verification failure must name the agent error, not a missing transcript.
	w.ConvTrigger = sp.Ingest(larkSource, thread, "owner", "verification request", "", w.Name, "verify").ID
	f.panes[pane].screen = "⚠ Verification Required\nError ID: test-error-121\n❯"
	sp.workerSettled(t.Context(), w, false)
	if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
		t.Fatalf("verification failure leaked %d message(s) to external chat: %+v", len(outs), outs)
	}
	sp.mu.Lock()
	entries = append([]*Entry(nil), sp.st.Entries...)
	sp.mu.Unlock()
	if len(entries) != 2 || entries[1].Thread != mainThread || entries[1].Tone != "error" ||
		!strings.Contains(entries[1].Text, "出错") || !strings.Contains(entries[1].Text, "Verification Required") ||
		strings.Contains(entries[1].Text, "找不到会话记录") {
		t.Fatalf("expected verification error notice in chat:main, got %+v", entries)
	}

	// 3. Startup failure (failConvStart) must notify Collie (chat:main) and never send to the external chat.
	trig := sp.Ingest(larkSource, thread, "owner", "next request", "", w.Name, "next")
	h.failConvStart(InboxConv{ID: conv, Ext: larkxID, Chat: "c_dm", Name: "示例乙"}, trig, "hub 不跑 agent")
	if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
		t.Fatalf("failConvStart leaked %d message(s) to external chat: %+v", len(outs), outs)
	}
	sp.mu.Lock()
	entries = append([]*Entry(nil), sp.st.Entries...)
	sp.mu.Unlock()
	if len(entries) != 3 || entries[2].Thread != mainThread || entries[2].Tone != "error" || !strings.Contains(entries[2].Text, "hub 不跑 agent") {
		t.Fatalf("expected startup failure notice in chat:main, got %+v", entries)
	}
}

func TestConvLastReplyRetriesUntilCodexIndexAppears(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 5, 10*time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	log := strings.Replace(zstRollout, `"payload":{}`, `"payload":{"cwd":"/tmp"}`, 1)
	writeFiles(t, s.home, map[string]string{
		"sessions/2026/11/26/rollout-date-id.jsonl": log,
	})
	f.panes[pane].title = "Topic | me"
	sp := &Super{s: s, transcripts: map[string]*transcript{}}
	w := &Worker{Name: "larkx-59c4de", Kind: "codex", PaneID: pane, Conv: "larkx:c_dm"}

	// Every try starts by asking for the agent: the index appears at the start of the second.
	tries := 0
	f.onAgentGet = func() {
		if tries++; tries == 2 {
			if err := os.WriteFile(filepath.Join(s.home, "session_index.jsonl"), []byte(`{"id":"id","thread_name":"Topic"}`+"\n"), 0o600); err != nil {
				t.Errorf("publish session index: %v", err)
			}
		}
	}

	if got := sp.convLastReplyDetails(t.Context(), w, "").text; got != "Two files." {
		t.Fatalf("convLastReply = %q, want Two files.", got)
	}
}

func TestFastTurnBetweenTicksSettlesWorker(t *testing.T) {
	s, f, pane := chatServer(t, 0, "codex")
	s.home = t.TempDir()
	t.Setenv("CODEX_HOME", s.home)
	log := strings.Replace(zstRollout, `"payload":{}`, `"payload":{"cwd":"/tmp"}`, 1)
	writeFiles(t, s.home, map[string]string{
		"session_index.jsonl":                       `{"id":"id","thread_name":"Topic"}` + "\n",
		"sessions/2026/11/26/rollout-date-id.jsonl": log,
	})
	f.panes[pane].name = "larkx-fast"
	f.panes[pane].title = "Topic | me"
	f.panes[pane].status = "done"

	sp, h, _ := newExtTestHubOn(t, s)
	sp.transcripts = map[string]*transcript{}

	conv := larkxID + ":c_fast"
	thread := "ext:" + conv
	h.store.mu.Lock()
	h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "c_fast", Name: "示例丙"}
	h.store.mu.Unlock()
	w := &Worker{Name: "larkx-fast", Kind: "codex", Thread: thread, PaneID: pane, Conv: conv, Status: "idle", CreatedAt: time.Now()}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	request := sp.ingestLocked(larkSource, thread, "owner", "request", "", w.Name, "ask")
	request.Status, w.ConvTrigger = "delivered", request.ID
	sp.mu.Unlock()

	// Fast turn went idle -> working -> done between ticks: it arms the
	// background wait first, then settles and enqueues its reply once the
	// footer grace passes without any background task appearing.
	sp.tick(t.Context())
	sp.mu.Lock()
	if w.Background == nil {
		sp.mu.Unlock()
		t.Fatal("a dedicated agent's completion must arm the background wait")
	}
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.mu.Unlock()
	sp.tick(t.Context())
	waitFor(t, "fast turn reply queued", func() bool {
		outs := h.store.outs("conv = ?", conv)
		return len(outs) == 1 && strings.Contains(outs[0].Text, "Two files.")
	})
}

func TestLarkxDedicatedReplyUsesIncomingTopicAndRequest(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest(larkxID, "receive")
	man.Defaults.Handler = handlerAgent
	for _, tc := range []struct {
		name, chat, kind, id, topic, quote, suffix, mode string
	}{
		{"ordinary group", "31", chatGroup, "101", "101", "", "#101", ""},
		{"ordinary group quote", "31", chatGroup, "102", "102", "older message", "#102", ""},
		{"real topic follow-up", "31", chatGroup, "103", "101", "a comment", "#101", ""},
		{"private quote", "32", "dm", "104", "", "earlier DM", "", "quote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, request, err := h.fileIncoming(man, incomingMsg{
				Chat: tc.chat, ChatKind: tc.kind, ID: tc.id, Topic: tc.topic,
				Owner: true, Text: "/ai question", Quote: tc.quote, Live: true, At: time.Now(),
			})
			if err != nil || request == nil {
				t.Fatalf("incoming request: %+v, %v", request, err)
			}
			if want := "ext:larkx:" + tc.chat + tc.suffix; request.Thread != want || !request.WaitForConvWorker {
				t.Fatalf("request must reach dedicated worker for %q: %+v", want, request)
			}
			if tc.quote != "" && !strings.Contains(request.Text, "引用："+tc.quote) {
				t.Fatalf("request dropped quote context: %q", request.Text)
			}
			reply, err := h.sendOut(request.Thread, "answer", extproto.KindAnswer, runInfo{}, request.ID)
			if err != nil {
				t.Fatal(err)
			}
			if reply.ReplyTo != tc.id || reply.ReplyMode != tc.mode {
				t.Fatalf("outbox reply = %+v, want reply_to %q and mode %q", reply, tc.id, tc.mode)
			}
		})
	}
}
