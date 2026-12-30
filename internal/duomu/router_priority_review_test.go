package duomu

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMidTurnDialogFlicker(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	sp.st.Settings.RouterKind = "agy"
	p := f.panes[f.add("router", routerLabel, routerName, "agy", sp.routerDir())]
	p.sim, p.status = true, "working"
	worker := f.panes[w.PaneID]
	sp.tick(t.Context())
	q := sp.st.Triggers[0]
	flicker := func() {
		worker.screen, worker.status = "", "working"
		sp.tick(t.Context())
		worker.screen, worker.status = testDialog, "blocked"
		sp.tick(t.Context())
	}
	flicker()
	if q.Status != "queued" || len(sp.st.Triggers) != 1 || sp.lastAskLocked(w.PaneID).ID != q.WorkerDecision {
		t.Fatalf("reopened decision lost original trigger: %s", q.Status)
	}
	p.status = "idle"
	sp.tick(t.Context())
	flicker()
	p.status = "idle"
	sp.tick(t.Context())
	if len(p.said) != 1 || q.Status != "delivered" || !strings.Contains(p.said[0], "#"+q.ID+" · ") {
		t.Fatalf("wanted one delivery, got %v", p.said)
	}
}

func TestMidTurnLateEvidence(t *testing.T) {
	old := promptConfirmWait
	promptConfirmWait = 450 * time.Millisecond
	t.Cleanup(func() { promptConfirmWait = old })
	for _, kind := range []string{"question", "watch"} {
		t.Run(kind, func(t *testing.T) {
			sp, f, p := questionRouter(t, "codex")
			var q *Trigger
			if kind == "watch" {
				setupQuestionInbox(t, sp)
				q = questionWatch(sp, watchReplyModeApproval, larkMember)
			} else {
				q = questionReport(t, sp, "BLOCKED: choose one", "")
			}
			var prompt string
			p.onPrompt = func(text string) { prompt = text }
			sp.tick(t.Context())
			a := q.Deliveries[routerName]
			if a.ReadBack == nil || a.ReadBack.Submitted == nil || q.Status != "queued" || q.Receipt != nil {
				t.Fatalf("wanted durable grace without UI receipt, got status=%s attempt=%+v", q.Status, a)
			}
			reloadQuestionRouter(t, sp)
			q = sp.st.trigger(q.ID)
			live := map[string]liveAgent{routerName: {Pane: a.Pane, Kind: "codex", Status: "working"}}
			sp.reconcilePendingReceipts(t.Context(), time.Now().Add(time.Minute), live, nil)
			if q.Status != "queued" || q.Deliveries[routerName].ReadBack == nil {
				t.Fatal("busy readback expired prematurely")
			}
			if kind == "watch" && (sp.routerCallerScopeLocked().Tier != callerTierScopedExt || !sp.routerSearchBlockedLocked() || !sp.routerOnExternalLocked(false)) {
				t.Fatal("unconfirmed watch has owner permissions after reload")
			}
			f.mu.Lock()
			p.onPrompt = nil
			p.box = prompt
			p.enter()
			f.mu.Unlock()
			sp.reconcilePendingReceipts(t.Context(), time.Now(), live, nil)
			if sp.routerTurn == nil || !slices.Equal(sp.routerTurn.Triggers, []string{q.ID}) || q.Status != "delivered" || len(q.Deliveries) != 0 || f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
				t.Fatalf("late echo did not settle exactly once: %s %+v", q.Status, sp.routerTurn)
			}
			if kind == "watch" && sp.routerCallerScopeLocked().Tier != callerTierScopedExt {
				t.Fatal("confirmation dropped scope")
			}
		})
	}
}

func TestMidTurnInternalScope(t *testing.T) {
	for _, source := range []string{"chat", "worker"} {
		t.Run(source, func(t *testing.T) {
			sp, _, p := questionRouter(t, "claude")
			setupQuestionInbox(t, sp)
			now := time.Now()
			sp.nowFn = func() time.Time { return now }
			var first *Trigger
			if source == "chat" {
				first = sp.Ingest("chat", mainThread, "you", "mine", "", routerName, "")
				trackReceipt(sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: now, Text: first.Text}), first, routerName, "")
			} else {
				first = questionReport(t, sp, "internal work", "")
				p.status = "idle"
			}
			sp.tick(t.Context())
			if first.Status != "delivered" {
				t.Fatal("failed to open internal turn")
			}
			external := questionWatch(sp, watchReplyModeApproval, larkMember)
			sp.tick(t.Context())
			if external.Status != "queued" || sp.routerCallerScopeLocked().Tier != callerTierOwner || sp.routerSearchBlockedLocked() || sp.routerOnExternalLocked(false) {
				t.Fatal("non-owner watch changed internal turn permissions")
			}
			own := questionWatch(sp, watchReplyModeAuto, larkOwner)
			sp.tick(t.Context())
			if own.Status != "delivered" || external.Status != "queued" {
				t.Fatal("deferred watch blocked owner watch")
			}
			regular := questionReport(t, sp, "progress", "")
			now = now.Add(time.Minute)
			p.status = "idle"
			sp.tick(t.Context())
			if external.Status != "delivered" || regular.Status != "queued" || sp.routerCallerScopeLocked().Tier != callerTierScopedExt {
				t.Fatalf("idle turn did not prioritize restricted watch: %s / %s", external.Status, regular.Status)
			}
		})
	}
}

func TestMidTurnShortBudget(t *testing.T) {
	sp, _, p := questionRouter(t, "codex")
	old := promptConfirmWait
	promptConfirmWait = 9 * time.Second
	t.Cleanup(func() { promptConfirmWait = old })
	q := questionReport(t, sp, "BLOCKED: waiting", "")
	p.onPrompt = func(string) {}
	start := time.Now()
	sp.tick(t.Context())
	if elapsed := time.Since(start); elapsed > 7*time.Second || q.Deliveries[routerName].ReadBack == nil {
		t.Fatalf("busy send took %v, status=%s", elapsed, q.Status)
	}
}

// Watch batching orders messages by source time, which can be the reverse
// of the order in which SQLite restores their trigger rows.
func TestMidTurnWatchBatchReadBack(t *testing.T) {
	sp, f, p := questionRouter(t, "codex")
	setupQuestionInbox(t, sp)
	old := promptConfirmWait
	promptConfirmWait = 450 * time.Millisecond
	t.Cleanup(func() { promptConfirmWait = old })
	latest := questionWatch(sp, watchReplyModeAuto, larkMember)
	early := questionWatch(sp, watchReplyModeAuto, larkMember)
	latest.WatchOriginAt = time.Now()
	early.WatchOriginAt = latest.WatchOriginAt.Add(-time.Minute)
	var prompt string
	var scoped bool
	p.onPrompt = func(text string) {
		sp.mu.Lock()
		scoped = sp.routerTurn == nil && sp.routerCallerScopeLocked().Tier == callerTierScopedExt && sp.routerSearchBlockedLocked()
		sp.mu.Unlock()
		prompt = text
	}
	sp.tick(t.Context())
	f.mu.Lock()
	head, _, _ := strings.Cut(prompt, "\n#"+latest.ID+" · ")
	p.onPrompt = nil
	p.box = head
	p.enter()
	f.mu.Unlock()
	if !scoped || !strings.Contains(head, "#"+early.ID+" · ") {
		t.Fatal("watch was not scoped before confirmation or had the wrong head")
	}
	a := early.Deliveries[routerName]
	if a.ReadBack == nil {
		t.Fatal("missing grace")
	}
	reloadQuestionRouter(t, sp)
	live := map[string]liveAgent{routerName: {Pane: a.Pane, Kind: "codex", Status: "working"}}
	sp.reconcilePendingReceipts(t.Context(), time.Now(), live, nil)
	if sp.routerTurn == nil || !slices.Equal(sp.routerTurn.Triggers, []string{early.ID, latest.ID}) || sp.st.trigger(early.ID).Status != "delivered" || sp.st.trigger(latest.ID).Status != "delivered" || f.count("agent.prompt") != 1 {
		t.Fatalf("head echo did not confirm the whole batch: %+v", sp.routerTurn)
	}
}

func TestMidTurnOwnerWatchScope(t *testing.T) {
	sp, _, p := questionRouter(t, "codex")
	setupQuestionInbox(t, sp)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	own := questionWatch(sp, watchReplyModeAuto, larkOwner)
	sp.tick(t.Context())
	if own.Status != "delivered" || sp.routerCallerScopeLocked().Tier != callerTierOwner {
		t.Fatal("owner watch did not open an owner turn")
	}
	regular := questionReport(t, sp, "progress", "")
	member := questionWatch(sp, watchReplyModeApproval, larkMember)
	sp.tick(t.Context())
	if member.Status != "queued" || sp.routerCallerScopeLocked().Tier != callerTierOwner || sp.routerSearchBlockedLocked() {
		t.Fatalf("member watch changed owner turn: %s, tier=%v", member.Status, sp.routerCallerScopeLocked().Tier)
	}
	now = now.Add(time.Minute)
	p.status = "idle"
	sp.tick(t.Context())
	if member.Status != "delivered" || regular.Status != "queued" || sp.routerCallerScopeLocked().Tier != callerTierScopedExt {
		t.Fatalf("idle priority: member=%s regular=%s", member.Status, regular.Status)
	}
}

func TestMidTurnChatDuringReadBack(t *testing.T) {
	old := promptConfirmWait
	promptConfirmWait = 500 * time.Millisecond
	t.Cleanup(func() { promptConfirmWait = old })
	for _, kind := range []string{"question", "watch", "typed"} {
		t.Run(kind, func(t *testing.T) {
			sp, f, p := questionRouter(t, "codex")
			var q *Trigger
			if kind == "watch" {
				setupQuestionInbox(t, sp)
				q = questionWatch(sp, watchReplyModeApproval, larkMember)
			} else {
				q = questionReport(t, sp, "BLOCKED: choose one", "")
			}
			if kind == "typed" {
				p.dropEnters = 10
			} else {
				p.dropPrompts = 1
			}
			sp.tick(t.Context())
			a := q.Deliveries[routerName]
			if a.ReadBack == nil || a.MidTurnPosition == 0 || (a.ReadBack.Reason == promptTyped.why()) != (kind == "typed") {
				t.Fatalf("unexpected pending delivery: %+v", a.ReadBack)
			}
			// Drive reconciliation synchronously, keeping the same busy pane.
			sp.receiptReconciling = true
			live := map[string]liveAgent{routerName: {Pane: a.Pane, Kind: "codex", Status: "working"}}
			if kind != "typed" {
				sp.reconcilePendingReceipts(t.Context(), time.Now().Add(6*time.Minute), live, nil)
				if rb := q.Deliveries[routerName].ReadBack; rb == nil || !rb.Until.IsZero() {
					t.Fatal("expected read-back paused on busy Router")
				}
			}
			other := questionReport(t, sp, "BLOCKED: second question", "")
			chat := sp.Ingest("chat", mainThread, "you", "my message", "", routerName, "")
			trackReceipt(sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: time.Now(), Text: chat.Text}), chat, routerName, "")
			start := time.Now()
			sp.tick(t.Context())
			if kind == "typed" {
				if chat.Status != "queued" || f.count("agent.prompt") != 1 || !strings.Contains(p.box, "#"+q.ID+" · ") || strings.Contains(p.box, chat.Text) {
					t.Fatalf("chat overwrote pending input: %q", p.box)
				}
				return
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second || chat.Status != "delivered" || len(p.said) != 1 ||
				!strings.Contains(p.said[0], "#"+chat.ID+" · ") || strings.Contains(p.said[0], "#"+q.ID+" · ") ||
				other.Status != "queued" || q.Deliveries[routerName].ReadBack == nil || f.count("agent.prompt") != 2 {
				t.Fatalf("expected separate chat in one tick, elapsed=%v status=%s prompts=%v", elapsed, chat.Status, p.said)
			}
		})
	}
}
