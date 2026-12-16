package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWBAskRouterDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wb-ask-router", "router", routerName, "claude", sp.routerCwd(""))
	router := f.panes[pane]
	router.sim = true

	question := strings.Repeat("摘要", 400) + "\n私有问题的末尾"
	ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "private-turn", Question: question}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ask := sp.st.trigger(ack.Trigger)
	ordinary := sp.Ingest("timer", mainThread, "timer", "其他事件", "", routerName, "")
	ordinary.At = ask.At.Add(time.Second)

	sp.deliver(t.Context(), "worker", []*Trigger{ask})
	if ask.Status != "queued" {
		t.Fatalf("private event was taken by a worker: %s", ask.Status)
	}
	sp.deliver(t.Context(), routerName, []*Trigger{ordinary, ask})
	if len(router.said) != 1 || ask.Status != "delivered" || ordinary.Status != "queued" {
		t.Fatalf("expected exactly one private delivery; prompts=%d, ask=%s, ordinary=%s", len(router.said), ask.Status, ordinary.Status)
	}
	prompt := router.said[0]
	for _, part := range []string{"#" + ask.ID + " · " + wbAskSource, "Private Workbench question.", "duomu reply --re " + wbAskReplyPrefix, "  " + strings.ReplaceAll(question, "\n", "\n  ")} {
		if !strings.Contains(prompt, part) {
			t.Fatalf("private Router prompt missing required text")
		}
	}
	legacyPrompt := strings.Replace(prompt, wbAskPromptIntro, legacyWBAskPromptIntro, 1)
	if !isWBAskPrompt(prompt) || !isWBAskPrompt(legacyPrompt) {
		t.Fatal("isWBAskPrompt must recognize both duomu and legacy collie private prompts")
	}
	if strings.Contains(prompt, "duomu show") || strings.Contains(prompt, "collie show") || strings.Contains(prompt, ordinary.Text) {
		t.Fatal("private prompt used generic spill or batched another event")
	}
	if sp.routerTurn != nil || sp.privateAskPane != pane {
		t.Fatal("private turn inherited an ordinary error scan")
	}

	// A stale idle result cannot put private pane errors into the public
	// timeline or arm the ordinary provider retry.
	before := len(f.calls)
	sp.routerTurn = &routerTurn{Pane: pane, StartedAt: time.Now().Add(-time.Minute)}
	sp.routerSettled(t.Context(), pane)
	if len(f.calls) != before || len(sp.st.Entries) != 0 {
		t.Fatal("generic error checker inspected a private turn")
	}
	restarted := &Super{db: sp.db}
	if err := restarted.loadPrivateAskPane(); err != nil || restarted.privateAskPane != pane {
		t.Fatalf("private Router turn must survive a hub restart: %q, %v", restarted.privateAskPane, err)
	}
	sp.routerTurn = nil
	sp.deliver(t.Context(), routerName, []*Trigger{ordinary})
	if len(router.said) != 2 || ordinary.Status != "delivered" || sp.privateAskPane != "" || sp.routerTurn == nil {
		t.Fatal("regular delivery should resume ordinary turn tracking")
	}
	if err := restarted.loadPrivateAskPane(); err != nil || restarted.privateAskPane != "" {
		t.Fatalf("released private Router turn remained durable: %q, %v", restarted.privateAskPane, err)
	}
}

func TestReceiptPrivateWorkbenchNeverAppearsInMainSnapshot(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		f, sp, router := simAgent(t)
		promptConfirmWait = 120 * time.Millisecond
		const pane = "wA:p1"
		router.name, router.cwd = routerName, sp.routerDir()
		ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "private-turn", Question: "私有问题"}, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		ask := sp.st.trigger(ack.Trigger)
		var text string
		router.onPrompt = func(prompt string) { text = prompt }
		sp.deliver(t.Context(), routerName, []*Trigger{ask})
		pending := ask.Deliveries[routerName].ReadBack
		if pending == nil {
			t.Fatal("expected private read-back to enter its grace period")
		}
		if confirmed {
			router.said = []string{text}
		}
		live := map[string]liveAgent{routerName: {Pane: pane, Kind: "claude"}}
		sp.reconcilePendingReceipts(t.Context(), pending.Until, live, nil)
		want := "unknown"
		if confirmed {
			want = "in_session"
		}
		if ask.Receipt.State != want || len(sp.lateReceipts) != 0 {
			t.Fatalf("unexpected private receipt or public update: %s, %v", ask.Receipt.State, sp.lateReceipts)
		}
		sp.rememberReceiptLocked(ask)
		if got := sp.s.superState(t.Context()).LateReceipts; len(got) != 0 || f.count("agent.prompt") != 1 {
			t.Fatal("private receipt entered the main snapshot or was resent")
		}
	}
}

func TestWBAskRouterStallLetsChatThrough(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wb-ask-stall", "router", routerName, "claude", sp.routerCwd(""))
	router := f.panes[pane]
	router.sim = true
	router.onKeys = func(keys []string) {
		if slices.Equal(keys, []string{"esc"}) {
			router.status = "idle"
		}
	}
	const secret = "私有问题与模块摘要"
	ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "stuck", Question: secret}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ask := sp.st.trigger(ack.Trigger)
	sp.deliver(t.Context(), routerName, []*Trigger{ask})
	if len(router.said) != 1 || router.status != "working" {
		t.Fatal("private turn did not start")
	}
	chat := sp.Ingest("chat", mainThread, "you", "继续普通对话", "", routerName, "")
	sp.routerScreen = screenMark{
		hash: progressHash(router.simScreen()), since: time.Now().Add(-time.Hour),
	}

	sp.tick(t.Context())
	if !slices.Equal(router.sentKeys, []string{"esc"}) || len(router.said) != 1 ||
		chat.Status != "queued" || sp.privateAskPane != pane || sp.routerTurn != nil {
		t.Fatal("private stall should interrupt without a prompt or clearing its privacy marker")
	}
	if len(sp.st.Entries) != 1 {
		t.Fatalf("expected one ordinary event after the interrupt, got %d", len(sp.st.Entries))
	}
	e := sp.st.Entries[0]
	if e.Role != "event" || e.Thread != mainThread || !strings.Contains(e.Text, "已自动打断") ||
		strings.Contains(e.Text, secret) || strings.Contains(e.Text, wbAskReplyPrefix) {
		t.Fatal("the timeline must show a generic stall event")
	}

	sp.tick(t.Context())
	if len(router.said) != 2 || !strings.Contains(router.said[1], chat.Text) ||
		chat.Status != "delivered" || sp.privateAskPane != "" {
		t.Fatal("queued chat did not resume after the private turn interrupted")
	}
}

func TestWBAskReplyRejectsGenericRoutes(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "public-reference", Question: "私有问题"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reply := func(body map[string]any, want int) {
		t.Helper()
		body["text"] = "私有回复"
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		sp.s.superReply(w, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(data)))
		if w.Code != want {
			t.Fatalf("reply %s: got %d %s, want %d", data, w.Code, w.Body, want)
		}
	}

	unknown := "#" + wbAskReplyPrefix + "unknown"
	reply(map[string]any{"re": unknown}, http.StatusNotFound)
	reply(map[string]any{"re": ack.ID}, http.StatusBadRequest)
	reply(map[string]any{"re": "#" + ack.Trigger}, http.StatusBadRequest)
	reply(map[string]any{"thread": wbAskThread}, http.StatusBadRequest)
	for _, option := range []map[string]any{
		{"thread": "ext:larkx:room"}, {"to": "larkx"}, {"check": true}, {"options": []string{"option"}},
		{"progress": true}, {"inbox": "#/inbox"}, {"draft": "草稿"}, {"files": []map[string]string{{"name": "draft.md"}}},
	} {
		option["re"] = unknown
		reply(option, http.StatusBadRequest)
	}

	sp.st.Triggers = nil // The private event has left the recent window.
	reply(map[string]any{"re": ack.Trigger}, http.StatusBadRequest)
	if len(sp.st.Entries) != 0 || len(sp.notifyBuf) != 0 {
		t.Fatal("a private reference wrote to generic history or notifications")
	}
}

func TestWBAskWaitsForRouterNodePrivacy(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	ack, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "old-node", Question: "私有问题"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ask := sp.st.trigger(ack.Trigger)
	const machine = "remote-node"
	pane := join("router:p1", machine)
	sp.s.herdr.attach(&Machine{ID: machine, Online: true})
	if prompt, _, ok := sp.prepareWBAskDelivery(pane, ask); ok || prompt != "" || len(ask.Deliveries) != 0 {
		t.Fatal("prepared a private delivery to a node without transcript redaction")
	}
	sp.s.herdr.attach(&Machine{ID: machine, Online: true, wbPrivate: true})
	if prompt, _, ok := sp.prepareWBAskDelivery(pane, ask); !ok || !strings.Contains(prompt, "私有问题") {
		t.Fatal("upgraded node did not resume the queued private delivery")
	}
}

func TestWBAskReplyCLIRejectsFileBeforeStaging(t *testing.T) {
	args := []string{"--re", "#" + wbAskReplyPrefix + "private", "--file", "missing.md", "私有答复"}
	if _, err := parseReply(args, strings.NewReader(""), false); err == nil || !strings.Contains(err.Error(), "不支持 --file") {
		t.Fatalf("private reply was not rejected before reading its file: %v", err)
	}
}

func TestWBAskRouterDialogSkipsBrowserPush(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	privatePane := f.add("private-router", "private", routerName, "claude", sp.routerCwd(""))
	ordinaryPane := f.add("other-session", "ordinary", "agent", "claude", "/work")
	f.panes[privatePane].status = "blocked"
	f.panes[ordinaryPane].status = "blocked"
	sp.privateAskPane = privatePane
	push, err := newWebPush(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.push = push
	notes := sp.dialogNotes(t.Context(), []string{privatePane, ordinaryPane})
	if len(notes) != 1 || notes[0].Tag != ordinaryPane {
		t.Fatalf("expected only the ordinary dialog notification, got %+v", notes)
	}
}
