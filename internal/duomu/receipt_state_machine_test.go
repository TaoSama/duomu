package duomu

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func queueRouterChat(t *testing.T, sp *Super, text string) *Trigger {
	t.Helper()
	_, tr, err := sp.sayLocked(text, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestAgyRouterQueuesChatUntilIdle(t *testing.T) {
	for _, kind := range []string{"agy", "antigravity"} {
		t.Run(kind, func(t *testing.T) {
			f, sp, p := simAgent(t)
			p.name, p.cwd, p.kind, p.status = routerName, sp.routerDir(), kind, "working"
			first := queueRouterChat(t, sp, "first request")
			second := queueRouterChat(t, sp, "second request")

			sp.tick(t.Context())
			for _, tr := range []*Trigger{first, second} {
				if got := sp.receiptViewLocked(tr, sp.s.receiptMachines()).State; got != "queued" {
					t.Fatalf("working Router receipt = %s", got)
				}
			}
			if f.count("agent.prompt") != 0 {
				t.Fatal("working Router received a prompt")
			}

			f.mu.Lock()
			p.status = "idle"
			f.mu.Unlock()
			sp.tick(t.Context())
			for _, tr := range []*Trigger{first, second} {
				assertReconciledReceipt(t, sp, tr, "delivered")
			}
			if f.count("agent.prompt") != 1 || !slices.Equal(sp.routerTurn.Triggers, []string{first.ID, second.ID}) {
				t.Fatalf("idle Router did not receive one batch: %+v", sp.routerTurn)
			}
		})
	}
}

func TestCodexFoldedReceiptAllowsMidTurnDelivery(t *testing.T) {
	f, sp, pane := simAgent(t)
	const paneID = "wA:p1"
	pane.kind, pane.sim, pane.screen = "codex", false, "›"
	t.Setenv("CODEX_HOME", t.TempDir())
	first := queueBatchReceipt(t, sp, paneID)
	first.Text = strings.Repeat("A long first task.\n", 40)
	pane.onPrompt = func(text string) {
		pane.status = "working"
		pane.screen = "› " + strings.Join(strings.Fields(text), " ") + "\n    + Show details\n\n›"
	}
	sp.tick(t.Context())

	second := queueBatchReceipt(t, sp, paneID)
	f.mu.Lock()
	pane.onPrompt = func(text string) {
		pane.screen = "› " + text + "\n›"
	}
	f.mu.Unlock()
	sp.tick(t.Context())

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if prompts := f.count("agent.prompt"); first.Status != "delivered" || second.Status != "delivered" ||
		sp.st.Workers["worker-1"].Status != "working" || prompts != 2 {
		t.Fatalf("first=%s, second=%s, worker=%s, prompts=%d", first.Status, second.Status, sp.st.Workers["worker-1"].Status, prompts)
	}
}

func TestCodexReadBackUsesTruncatedTitleAfterScroll(t *testing.T) {
	f, sp, pane := simAgent(t)
	const paneID, worker = "wA:p1", "worker-1"
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	first := queueBatchReceipt(t, sp, paneID)
	prefix := "[collie] 1 new event #" + first.ID + " · chat:main · sy"
	pane.kind, pane.title, pane.cwd = "codex", prefix+"...", cwd
	pane.status, pane.sim, pane.screen = "working", false, "Working through the task\n\n›"
	batch := []*Trigger{first}
	if !sp.beginDeliveryLocked(worker, paneID, batch, false) ||
		!sp.deferDeliveryReadBackLocked(worker, batch, promptMissing.why(), receiptTime()) {
		t.Fatal("could not defer delivery for read-back")
	}
	live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "working"}}
	sp.reconcilePendingReceipts(t.Context(), time.Now(), live, nil)
	if first.Status != "queued" {
		t.Fatalf("receipt without screen or rollout evidence = %s", first.Status)
	}

	path := writeCodexTitleFixture(t, home, cwd, "first-session", prefix+"stem · from co…")
	log, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	must(t, err)
	item := map[string]any{"type": "response_item", "payload": map[string]any{
		"type": "message", "role": "user", "content": "[collie] 1 new event\n\n" + receiptProbe(first.ID) + "chat:main",
	}}
	must(t, json.NewEncoder(log).Encode(item))
	must(t, log.Close())
	sp.reconcilePendingReceipts(t.Context(), time.Now(), live, nil)
	assertReconciledReceipt(t, sp, first, "in_session")

	second := queueBatchReceipt(t, sp, paneID)
	f.mu.Lock()
	pane.onPrompt = func(text string) { pane.screen = "› " + text + "\n›" }
	f.mu.Unlock()
	sp.tick(t.Context())
	assertReconciledReceipt(t, sp, second, "in_session")
	if got := f.count("agent.prompt"); got != 1 {
		t.Fatalf("agent prompts = %d, want only the second event", got)
	}
}

func TestPendingReceiptWaitsForWorkingPane(t *testing.T) {
	f, sp, pane := simAgent(t)
	const paneID, worker = "wA:p1", "worker-1"
	ack := queueBatchReceipt(t, sp, paneID)
	ackSibling := queueBatchReceipt(t, sp, paneID)
	interrupted := queueBatchReceipt(t, sp, paneID)
	draft := queueBatchReceipt(t, sp, paneID)
	type batch struct {
		list      []*Trigger
		submitted *time.Time
	}
	submitted := receiptTime()
	batches := []batch{
		{[]*Trigger{ack, ackSibling}, submitted},
		{[]*Trigger{interrupted}, nil},
		{[]*Trigger{draft}, submitted},
	}
	for _, b := range batches {
		if !sp.beginDeliveryLocked(worker, paneID, b.list, false) {
			t.Fatal("could not journal the batch")
		}
	}
	for _, b := range batches {
		if !sp.deferDeliveryReadBackLocked(worker, b.list, promptMissing.why(), b.submitted) {
			t.Fatal("could not defer the batch")
		}
	}
	pane.box = receiptProbe(draft.ID) + "still typed"
	live := map[string]liveAgent{worker: {Pane: paneID, Kind: "claude", Status: "working"}}
	at := submitted.Add(2 * receiptReadBackWait)
	reads := f.count("pane.read")
	sp.reconcilePendingReceipts(t.Context(), at, live, nil)
	if got := f.count("pane.read") - reads; got != 1 {
		t.Fatalf("same pane read %d times", got)
	}
	for _, tr := range []*Trigger{ack, ackSibling} {
		if back := tr.Deliveries[worker].ReadBack; back == nil || !back.Until.IsZero() {
			t.Fatalf("working batch deadline was not paused: %+v", back)
		}
	}
	for _, tr := range []*Trigger{interrupted, draft} {
		if tr.Receipt.State != "unknown" {
			t.Fatalf("only acknowledged submissions should wait: %+v", tr.Receipt)
		}
	}

	sp = reopenRouterHub(t, sp)
	ack, ackSibling = sp.st.trigger(ack.ID), sp.st.trigger(ackSibling.ID)
	at = at.Add(time.Minute)
	sp.reconcilePendingReceipts(t.Context(), at, live, nil)
	live[worker] = liveAgent{Pane: paneID, Kind: "claude", Status: compacting}
	sp.reconcilePendingReceipts(t.Context(), at.Add(time.Second), live, nil)
	live[worker] = liveAgent{Pane: paneID, Kind: "claude", Status: "idle"}
	idleAt := at.Add(30 * time.Second)
	sp.reconcilePendingReceipts(t.Context(), idleAt, live, nil)
	deadline := idleAt.Add(receiptReadBackWait)
	sp.reconcilePendingReceipts(t.Context(), deadline.Add(-time.Nanosecond), live, nil)
	for _, tr := range []*Trigger{ack, ackSibling} {
		if back := tr.Deliveries[worker].ReadBack; back == nil || !back.Until.Equal(deadline) {
			t.Fatalf("batch did not get the full idle grace period: %+v", back)
		}
	}
	sp.reconcilePendingReceipts(t.Context(), deadline, live, nil)
	for _, tr := range []*Trigger{ack, ackSibling} {
		if tr.Receipt.State != "unknown" {
			t.Fatalf("idle batch did not expire: %+v", tr.Receipt)
		}
	}
}

func TestPendingTypedReceiptKeepsDeadlineIfScreenUnavailable(t *testing.T) {
	for _, mode := range []string{"read failed", "empty screen"} {
		t.Run(mode, func(t *testing.T) {
			_, sp, pane := simAgent(t)
			const paneID, worker = "wA:p1", "worker-1"
			tr := queueBatchReceipt(t, sp, paneID)
			list := []*Trigger{tr}
			submitted := receiptTime()
			if !sp.beginDeliveryLocked(worker, paneID, list, false) ||
				!sp.deferDeliveryReadBackLocked(worker, list, promptTyped.why(), submitted) {
				t.Fatal("could not stage the typed receipt")
			}
			pane.sim = false // A successful read now returns an empty screen.
			if mode == "read failed" {
				sp.s.herdr.local.conn.dial = func(context.Context) (net.Conn, error) {
					return nil, context.DeadlineExceeded
				}
			}

			live := map[string]liveAgent{worker: {Pane: paneID, Kind: "claude", Status: "working"}}
			deadline := submitted.Add(receiptReadBackWait)
			sp.reconcilePendingReceipts(t.Context(), deadline.Add(-time.Second), live, nil)
			back := tr.Deliveries[worker].ReadBack
			if mode == "empty screen" {
				if back == nil || !back.Until.IsZero() {
					t.Fatalf("successful empty screen did not pause the deadline: %+v", back)
				}
				return
			}
			if back == nil || !back.Until.Equal(deadline) {
				t.Fatalf("failed screen read changed the typed receipt deadline: %+v", back)
			}
			sp.reconcilePendingReceipts(t.Context(), deadline, live, nil)
			if tr.Receipt.State != "unknown" || tr.Receipt.Reason != promptTyped.why() {
				t.Fatalf("typed receipt did not expire at its original deadline: %+v", tr.Receipt)
			}
		})
	}
}

func TestLateRouterReceiptRecordsTurn(t *testing.T) {
	for _, mode := range []string{"background", "duplicate name", "reply", "concurrent", "replaced", "private", "switching", "handover", "dream"} {
		t.Run(mode, func(t *testing.T) {
			f, sp, p := simAgent(t)
			const paneID = "wA:p1"
			p.name, p.cwd, p.dropPrompts = routerName, sp.routerDir(), 1
			promptConfirmWait = 120 * time.Millisecond
			tr := queueRouterChat(t, sp, "late request")
			sp.deliver(t.Context(), routerName, []*Trigger{tr})
			expireTestReceipt(t, sp, tr, routerName)
			if tr.Receipt.State != "unknown" || sp.routerTurn != nil {
				t.Fatalf("expected an unsettled receipt and no turn: %+v", tr.Receipt)
			}
			live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "claude"}}
			p.said = []string{"[collie]\n" + receiptProbe(tr.ID) + "late request"}
			reconcile := func() { sp.reconcileUnknownReceipts(t.Context(), time.Now(), live) }
			reply := func() { sp.Reply(mainThread, "received", tr.ID, nil) }
			switch mode {
			case "background":
				reconcile()
			case "duplicate name":
				old := newFakeHerdr(t)
				old.add("old", routerLabel, routerName, "claude", t.TempDir())
				sp.s.herdr.attach(&Machine{ID: "old", Online: true, conn: &herdrConn{dial: old.dial}})
				if _, ok := sp.liveAgents(t.Context()); !ok {
					t.Fatal("could not list both Routers")
				}
				reconcile()
			case "reply":
				reply()
			case "concurrent":
				var wg sync.WaitGroup
				wg.Go(reconcile)
				wg.Go(reply)
				wg.Wait()
			case "replaced":
				p.name = "previous"
				other := f.add("replacement", routerLabel, routerName, "claude", sp.routerDir())
				if _, ok := sp.liveAgents(t.Context()); !ok {
					t.Fatal("could not list the replacement Router")
				}
				active := &routerTurn{Pane: other, Triggers: []string{"t999"}}
				if !sp.saveRouterProgressLocked(active, false) {
					t.Fatal("could not persist the replacement turn")
				}
				reply()
				assertReconciledReceipt(t, sp, tr, "delivered")
				if sp.routerTurn != active {
					t.Fatalf("late receipt modified a different Router turn: %+v", sp.routerTurn)
				}
				return
			case "private", "switching", "handover", "dream":
				switch mode {
				case "private":
					if err := sp.setPrivateAskPaneLocked(paneID); err != nil {
						t.Fatal(err)
					}
				case "switching":
					sp.routerSwitch = &routerSelection{}
				case "handover":
					sp.handover = &handover{}
				case "dream":
					sp.dream = &dreamRun{}
				}
				reconcile()
				assertReconciledReceipt(t, sp, tr, "delivered")
				sp = reopenRouterHub(t, sp)
				if sp.routerTurn != nil {
					t.Fatalf("late receipt recorded a turn during %s: %+v", mode, sp.routerTurn)
				}
				if mode == "private" && sp.privateAskPane != paneID {
					t.Fatalf("late receipt cleared the private pane: %q", sp.privateAskPane)
				}
				return
			}

			assertReconciledReceipt(t, sp, tr, "delivered")
			sp = reopenRouterHub(t, sp)
			if turn := sp.routerTurn; turn == nil || turn.Pane != paneID || !slices.Equal(turn.Triggers, []string{tr.ID}) {
				t.Fatalf("late receipt did not record exactly one durable turn: %+v", turn)
			}
			f.mu.Lock()
			p.sim, p.status, p.screen = false, "idle", "429\n❯"
			f.mu.Unlock()
			ageRouterTurn(t, sp, false)
			sp.routerSettled(t.Context(), paneID)
			if !sp.routerTurn.Failed || sp.routerTurn.RetryAt.IsZero() {
				t.Fatalf("late delivery did not enter Router recovery: %+v", sp.routerTurn)
			}
			if err := sp.queueRouterHandoffLocked("replacement:p1"); err != nil {
				t.Fatal(err)
			}
			handoff := sp.st.trigger(sp.routerTurn.Handoff)
			if handoff == nil || !strings.Contains(handoff.Text, "- "+tr.ID+" · late request") {
				t.Fatalf("handoff omitted the late delivery: %+v", handoff)
			}
		})
	}
}

func TestAgyReceiptLogReadsBatchInputs(t *testing.T) {
	_, sp, p := simAgent(t)
	p.kind = "antigravity"
	const paneID, worker = "wA:p1", "worker-1"
	a := queueBatchReceipt(t, sp, paneID)
	b := queueBatchReceipt(t, sp, paneID)
	c := queueBatchReceipt(t, sp, paneID)
	for _, tr := range []*Trigger{a, b, c} {
		failBatchReceipt(t, sp, tr, paneID)
	}
	dir := filepath.Join(sp.s.agyCLIHome(), "brain", "test-session")
	path := filepath.Join(dir, agyTranscriptRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// The fake herdr derives its reported session ID from the log name.
	p.log = filepath.Join(dir, "test-session.jsonl")
	input := map[string]string{
		"type": "USER_INPUT", "source": "USER_EXPLICIT",
		"content": "<USER_REQUEST>\n[collie]\n" + receiptProbe(a.ID) + "first\n" + receiptProbe(b.ID) + "second\n</USER_REQUEST>",
	}
	quoted := map[string]string{"type": "PLANNER_RESPONSE", "content": "[collie]\n" + receiptProbe(c.ID) + "quoted"}
	var log strings.Builder
	for _, row := range []map[string]string{input, quoted} {
		if err := json.NewEncoder(&log).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(log.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, found, ok := sp.s.promptLogged(t.Context(), paneID, "\n"+receiptProbe(a.ID), -promptLogTail); !ok || !found {
		t.Fatal("single-event lookup missed Antigravity input")
	}
	live := map[string]liveAgent{worker: {Pane: paneID, Kind: p.kind}}
	sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
	assertReconciledReceipt(t, sp, a, "in_session")
	assertReconciledReceipt(t, sp, b, "in_session")
	if c.Receipt.State != "unknown" {
		t.Fatalf("agent output confirmed a receipt: %+v", c.Receipt)
	}
}

func TestAwaitReceiptBacksOffWhenLogIsMissing(t *testing.T) {
	f, sp, _ := simAgent(t)
	promptConfirmWait = 4 * time.Second
	h := sp.s.herdr
	var calls []time.Time
	h.logged = func(_ context.Context, _, _ string, _ int64) (int64, bool, bool) {
		calls = append(calls, time.Now())
		found := len(calls) == 2
		return 0, found, found
	}
	var r deliveryReceipt
	start := time.Now()
	if err := h.awaitReceipt(t.Context(), "wA:p1", receiptProbe("t1"), promptLook{}, promptMark{}, false, &r); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Sub(start) < promptMissingLogPoll || calls[1].Sub(calls[0]) < promptMissingLogPoll || r.Confirmed == nil {
		t.Fatalf("log retry did not back off and confirm: %v, %+v", calls, r)
	}
	if f.count("agent.get") != 0 || f.count("pane.read") != 0 {
		t.Fatal("receipt polling read the terminal without a baseline")
	}
}
