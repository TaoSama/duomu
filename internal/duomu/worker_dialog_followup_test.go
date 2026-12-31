package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkerBlockedEventNamesItsNativeDecision(t *testing.T) {
	sp, herdr, worker, _ := decisionTestSuper(t)
	sp.st.Settings.Paused = true
	for range 2 {
		sp.tick(t.Context())
	}
	entry := sp.lastAskLocked(worker.PaneID)
	if entry == nil || len(sp.st.Entries) != 1 || len(sp.notifyBuf) != 1 || len(sp.st.Triggers) != 1 {
		t.Fatalf("already-blocked worker should create one card, notice and event: entries=%v notices=%v triggers=%v",
			sp.st.Entries, sp.notifyBuf, sp.st.Triggers)
	}
	event := sp.st.Triggers[0]
	if event.Source != "worker" || event.Ref != worker.Name || !strings.Contains(event.Text, "decision entry "+entry.ID) {
		t.Fatalf("blocked event lacks the live decision %s: %+v", entry.ID, event)
	}

	herdr.panes[worker.PaneID].screen = strings.Replace(testDialog, "Do you want to proceed?", "Allow the next command?", 1)
	sp.tick(t.Context())
	if next := sp.lastAskLocked(worker.PaneID); next == nil || next.ID == entry.ID || len(sp.st.Triggers) != 2 || entry.Ask.Done == nil {
		t.Fatalf("the next dialog should replace the old decision: %v → %v, triggers=%v", entry, next, sp.st.Triggers)
	}
}

func TestWorkerAnswersQueuedCodexQuestionAtNode(t *testing.T) {
	const firstLabel, secondLabel = "电子表格（推荐）", "Markdown 表格"
	queued := readDialogFixture(t, "codex-question-queued-linux")
	expanded := readDialogFixture(t, "codex-question-expanded-linux")
	if !codexQueuedAsk(queued) || codexQueuedAsk(expanded) {
		t.Fatal("the Linux question must only be detected while folded")
	}
	if codexQueuedAsk(strings.Replace(queued, "? 1 question", "1 queued message", 1)) {
		t.Fatal("a shortcut without a question count must not trigger unfolding")
	}
	for _, test := range []struct {
		choice, label string
		keys          []string
	}{
		{"1", firstLabel, []string{"shift+left", "shift+left", "enter"}},
		{"2", secondLabel, []string{"shift+left", "shift+left", "down", "enter"}},
		{secondLabel, secondLabel, []string{"shift+left", "shift+left", "down", "enter"}},
	} {
		t.Run(test.choice, func(t *testing.T) {
			sp, f, worker, _ := decisionTestSuper(t)
			node := &Server{herdr: sp.s.herdr, node: true}
			hub, machine := remoteNode(t, f, node.NodeRoutes(), true)
			sp.s.herdr = hub
			pane := f.panes[worker.PaneID]
			pane.screen, pane.unfolded = queued, expanded
			worker.PaneID = join(worker.PaneID, machine.ID)
			worker.Kind = "codex"

			sp.workerDialog(t.Context(), worker)
			entry := sp.lastAskLocked(worker.PaneID)
			if entry == nil || len(entry.Ask.Choices) < 2 || entry.Ask.Choices[0] != firstLabel || entry.Ask.Choices[1] != secondLabel ||
				len(sp.st.Triggers) != 1 || !strings.Contains(sp.st.Triggers[0].Text, "1. "+firstLabel+"\n  2. "+secondLabel) ||
				!strings.Contains(sp.st.Triggers[0].Text, "answer "+worker.Name+" <choice>") {
				t.Fatalf("decision and BLOCKED event should show the CLI choice: entry=%+v, triggers=%+v", entry, sp.st.Triggers)
			}

			// The user can return to the main prompt before answering.
			pane.screen = queued
			body, err := json.Marshal(map[string]string{"worker": worker.Name, "choice": test.choice})
			if err != nil {
				t.Fatal(err)
			}
			resp := httptest.NewRecorder()
			sp.s.superAnswer(resp, httptest.NewRequest(http.MethodPost, "/api/super/answer", strings.NewReader(string(body))))
			if resp.Code != http.StatusOK || entry.Ask.Done == nil || entry.Ask.Done.Choice != test.label ||
				!slices.Equal(pane.sentKeys, test.keys) {
				t.Fatalf("answer = %d %s, decision = %+v, keys = %v", resp.Code, resp.Body, entry.Ask.Done, pane.sentKeys)
			}
		})
	}
}

func TestWorkerAutoTrustDoesNotCreateADecisionOrBlockedEvent(t *testing.T) {
	sp, herdr, worker, _ := decisionTestSuper(t)
	p := herdr.panes[worker.PaneID]
	worker.Cwd = "/workspaces/project"
	p.screen = readDialogFixture(t, "claude-folder-trust")
	p.onKeys = func(_ []string) { p.screen = codexHooksReview }

	sp.workerDialog(t.Context(), worker)

	if worker.Status != "idle" || len(sp.st.Triggers) != 0 || len(sp.st.Entries) != 0 || len(sp.notifyBuf) != 0 ||
		!slices.Equal(p.sentKeys, []string{"down", "enter"}) {
		t.Fatalf("auto-trust should stay quiet: status=%s, triggers=%v, entries=%v, notices=%v, keys=%v",
			worker.Status, sp.st.Triggers, sp.st.Entries, sp.notifyBuf, p.sentKeys)
	}

	sp.lastAnswer[worker.PaneID] = time.Now().Add(-dialogRedraw)
	sp.mu.Lock()
	worker.Status = "blocked"
	sp.mu.Unlock()
	sp.workerDialog(t.Context(), worker)
	sp.workerDialog(t.Context(), worker)
	if next := sp.lastAskLocked(worker.PaneID); next == nil || len(sp.st.Triggers) != 1 ||
		!slices.Equal(next.Ask.Choices, []string{"Review hooks", "Trust all and continue"}) || len(p.sentKeys) != 2 {
		t.Fatalf("hooks immediately after trust should surface once: %v, triggers=%v, keys=%v", next, sp.st.Triggers, p.sentKeys)
	}
}

func TestWorkerAutoTrustRechecksRemoteDialog(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	p := f.panes[worker.PaneID]
	p.screen = strings.Replace(readDialogFixture(t, "claude-folder-trust"), "/workspaces/project", "~/project", 1)
	node := sp.s.NodeRoutes()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/decide") {
			f.mu.Lock()
			p.screen = codexHooksReview
			f.mu.Unlock()
		}
		node.ServeHTTP(w, r)
	})
	h, machine := remoteNode(t, f, handler, true)
	machine.Home = "/Users/remote"
	sp.s.herdr = h
	worker.PaneID, worker.Cwd = join(worker.PaneID, machine.ID), "/Users/remote/project"
	sp.workerSettled(t.Context(), worker, true)
	if len(p.sentKeys) != 0 || len(sp.st.Entries) != 0 {
		t.Fatalf("stale trust snapshot applied: keys=%v, entries=%v", p.sentKeys, sp.st.Entries)
	}
	sp.workerSettled(t.Context(), worker, true)
	if entry := sp.lastAskLocked(worker.PaneID); entry == nil || len(p.sentKeys) != 0 {
		t.Fatalf("replacement did not surface: entry=%v, keys=%v", entry, p.sentKeys)
	}
}

func TestWorkerDialogCountdownKeepsDecisionAndSignedAnswer(t *testing.T) {
	const screen = `Bash command
  printf '%s' '12:50'
  echo '⚠ Claude Code will automatically block this request in 4:32, to avoid holding up an unattended session'

 Claude Code can't be sure it read this command the way the shell will.
<warning>

 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend`
	for _, tt := range []struct {
		name     string
		warnings []string
	}{
		{"numeric", []string{
			" ⚠ Claude Code will automatically block this request in 1:56, to avoid holding up an unattended session",
			" ⚠ Claude Code will automatically block this request in 1:53, to avoid holding\n  up an unattended session",
			" ⚠ Claude Code will automatically block this request in\n  1:46, to avoid holding\n  up an unattended session",
		}},
		{"reduced motion", []string{
			" ⚠️ Claude Code will automatically block this request in about 2 minutes, to avoid holding up an unattended session",
			" ⚠️ Claude Code will automatically block this request in about\n  1 minute, to avoid holding up an unattended session",
			" ⚠️ Claude Code will automatically block this request in about 59\n  seconds, to avoid holding up an unattended session",
			" ⚠️ Claude Code will automatically block this request in about 1 second, to avoid holding up an unattended session",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sp, herdr, worker, _ := decisionTestSuper(t)
			sp.st.Settings.Paused = true
			pane := herdr.panes[worker.PaneID]
			show := func(screen string) { herdr.set(worker.PaneID, func(p *fakePane) { p.screen = screen }) }
			show(strings.Replace(screen, "<warning>", tt.warnings[0], 1))
			sp.tick(t.Context())
			entry := sp.lastAskLocked(worker.PaneID)
			if entry == nil || entry.Ask.Sig == "" {
				t.Fatal("the initial approval was not recorded")
			}
			for _, warning := range tt.warnings[1:] {
				show(strings.Replace(screen, "<warning>", warning, 1))
				sp.tick(t.Context())
			}
			if sp.lastAskLocked(worker.PaneID) != entry || entry.Ask.Done != nil ||
				len(sp.st.Entries) != 1 || len(sp.st.Triggers) != 1 || len(sp.notifyBuf) != 1 {
				t.Fatalf("countdown should keep one open decision: entries=%d triggers=%d notices=%d",
					len(sp.st.Entries), len(sp.st.Triggers), len(sp.notifyBuf))
			}

			selection := map[string]any{"id": entry.ID, "choice": "Yes"}
			current := pane.screen
			for _, commandTime := range []string{"12:50", "4:32"} {
				show(strings.Replace(current, commandTime, "9:59", 1))
				if status, _ := decide(t, sp, selection); status != 409 || len(pane.sentKeys) != 0 {
					t.Fatalf("a changed command time %s must require a fresh signature: status=%d keys=%v", commandTime, status, pane.sentKeys)
				}
			}
			show(current)
			if status, out := decide(t, sp, selection); status != 200 || out["picked"] != "Yes" ||
				entry.Ask.Done == nil || entry.Ask.Done.Choice != "Yes" || !slices.Equal(pane.sentKeys, []string{"enter"}) {
				t.Fatalf("the original decision should still be answerable: status=%d result=%v keys=%v", status, out, pane.sentKeys)
			}
		})
	}
}

func TestWorkerDialogReopensWithoutAnotherRouterEvent(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	sp.st.Settings.Paused = true
	sp.tick(t.Context())
	entry := sp.lastAskLocked(worker.PaneID)
	p := f.panes[worker.PaneID]
	p.screen, p.status = "", "idle"
	sp.tick(t.Context())
	if entry == nil || entry.Ask.Done == nil {
		t.Fatal("the decision did not settle when the menu cleared")
	}
	p.screen, p.status = testDialog, "blocked"
	sp.tick(t.Context())
	if sp.lastAskLocked(worker.PaneID) != entry || entry.Ask.Done != nil ||
		len(sp.st.Triggers) != 1 || len(sp.notifyBuf) != 1 {
		t.Fatalf("redraw should reopen without a new event: entries=%v triggers=%v notices=%v",
			sp.st.Entries, sp.st.Triggers, sp.notifyBuf)
	}
}

func TestWorkerDialogRetriesFailedReads(t *testing.T) {
	for _, recoverRead := range []bool{true, false} {
		sp, f, worker, _ := decisionTestSuper(t)
		pane := f.panes[worker.PaneID]
		worker.Cwd = "/workspaces/project"
		delete(f.panes, worker.PaneID)
		for range workerDialogReadAttempts - 1 {
			sp.workerSettled(t.Context(), worker, true)
		}
		if len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 || len(sp.notifyBuf) != 0 {
			t.Fatal("transient read errors should be quiet")
		}
		if recoverRead {
			f.panes[worker.PaneID] = pane
			pane.screen = readDialogFixture(t, "claude-folder-trust")
			sp.workerSettled(t.Context(), worker, true)
			if !slices.Equal(pane.sentKeys, []string{"down", "enter"}) || len(sp.st.Entries) != 0 ||
				len(sp.st.Triggers) != 0 || len(sp.notifyBuf) != 0 {
				t.Fatalf("recovered trust should be silent: keys=%v entries=%v triggers=%v", pane.sentKeys, sp.st.Entries, sp.st.Triggers)
			}
		} else {
			for range 2 {
				sp.workerSettled(t.Context(), worker, true)
			}
			if entry := sp.lastAskLocked(worker.PaneID); entry == nil || len(entry.Ask.Choices) != 0 ||
				len(sp.st.Entries) != 1 || len(sp.st.Triggers) != 1 || len(sp.notifyBuf) != 1 {
				t.Fatalf("exhausted retries should surface once: entries=%v triggers=%v", sp.st.Entries, sp.st.Triggers)
			}
		}
	}
}

func TestWorkerDialogReadFailuresResetAfterAnswer(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	paneID := worker.PaneID
	pane := f.panes[paneID]
	delete(f.panes, paneID)
	for range workerDialogReadAttempts - 1 {
		sp.workerSettled(t.Context(), worker, true)
	}
	f.panes[paneID] = pane
	if _, err := sp.answerPane(t.Context(), paneID, byYou, dialogSelection{Choice: "Yes"}); err != nil {
		t.Fatal(err)
	}

	// The next menu keeps the same pane blocked after the redraw grace period.
	sp.lastAnswer[paneID] = time.Now().Add(-dialogRedraw)
	worker.Status = "blocked"
	delete(f.panes, paneID)
	sp.workerSettled(t.Context(), worker, true)
	if worker.dialogReadFailures != 1 || len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 || len(sp.notifyBuf) != 0 {
		t.Fatalf("the next menu should have its own retry budget: failures=%d entries=%v triggers=%v",
			worker.dialogReadFailures, sp.st.Entries, sp.st.Triggers)
	}
}

func TestTrustAttemptsClearWhenNonWorkerPanesMoveOn(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	sp.st.Settings.Paused = true
	router := f.add("w2", routerLabel, routerName, "claude", sp.routerDir())
	dream := f.add("w3", dreamLabel, dreamName, "claude", sp.routerDir())
	sp.lastTrust = map[string]string{router: "router", dream: "dream", worker.PaneID: "worker", "closed:p1": "closed"}
	sp.tick(t.Context())
	if len(sp.lastTrust) != 1 || sp.lastTrust[worker.PaneID] != "worker" {
		t.Fatalf("only the still-blocked pane should retain its signature: %v", sp.lastTrust)
	}
}

const codexHooksReview = `Hooks need review
 1 hook is new or changed.
 Hooks can run outside the sandbox after you trust them.
› 1. Review hooks
  2. Trust all and continue`
