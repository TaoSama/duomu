package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRouterScreenErrors(t *testing.T) {
	for _, tc := range []struct {
		line string
		kind agentStop
	}{
		{"You've hit your usage limit", stopQuota},
		{"limit reached", stopQuota},
		{"429", stopQuota},
		{"RESOURCE_EXHAUSTED", stopQuota},
		{"Too many requests", stopQuota},
		{"Not logged in", stopHandOff},
		{"stream disconnected", stopBlip},
	} {
		t.Run(tc.line, func(t *testing.T) {
			msg, kind := routerScreenError("Reply with `collie reply`\n"+tc.line+"\n────\n❯\n────", false)
			if msg != tc.line || kind != tc.kind {
				t.Fatalf("got %q (%d), want %q (%d)", msg, kind, tc.line, tc.kind)
			}
		})
	}
	if msg, _ := routerScreenError("429\n❯ "+routerRetryMark+" on an API error\nDone\n❯", false); msg != "" {
		t.Fatalf("counted an earlier attempt's error: %q", msg)
	}
}

func ageRouterTurn(t *testing.T, sp *Super, retryDue bool) {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	turn := *sp.routerTurn
	turn.LastAt = time.Now().Add(-5 * time.Second)
	if retryDue {
		turn.RetryAt = turn.LastAt
	}
	if !sp.saveRouterProgressLocked(&turn, sp.routerFresh) {
		t.Fatal("save turn")
	}
}

func reopenRouterHub(t *testing.T, sp *Super) *Super {
	t.Helper()
	if err := sp.db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	restarted.routerDebounceDisabled = sp.routerDebounceDisabled
	restarted.bin = sp.bin // or the messages differ by where the test binary is
	// Reopened fixtures must not start wall-clock scheduled dreams either.
	restarted.st.Settings.DreamAt = "off"
	sp.s.setSuper(restarted)
	// These tests use the state without its lock, so let the search backfill of
	// the new hub finish reading it first.
	if !searchBackfillEnded(restarted) {
		t.Fatal("the search backfill of the reopened hub did not end")
	}
	return restarted
}

func TestRouterTurnSurvivesLateChatErrorAndHubRestart(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	old := f.panes[pane]
	old.sim = true
	if !sp.saveRouterProgressLocked(nil, true) {
		t.Fatal("save fresh state")
	}
	sp = reopenRouterHub(t, sp)
	if !sp.routerFresh {
		t.Fatal("new pane lost its memory prompt across a Hub restart")
	}

	_, first, err := sp.sayLocked("first request", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tickFully(t, sp)
	initial := sp.routerTurn
	if initial == nil || first.Status != "delivered" || sp.routerFresh || !strings.Contains(old.said[0], "Session start.") {
		t.Fatalf("first delivery did not open a turn: %+v", initial)
	}
	reply := sp.addEntryLocked("collie", mainThread, "replied before second request", "", "")
	_, second, err := sp.sayLocked("late human request", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tickFully(t, sp) // still working: the human's next message is inserted
	turn := sp.routerTurn
	if second.Status != "delivered" || !turn.StartedAt.Equal(initial.StartedAt) || !turn.LastAt.After(reply.At) ||
		!slices.Equal(turn.Triggers, []string{first.ID, second.ID}) {
		t.Fatalf("mid-turn delivery was not recorded: %+v", turn)
	}

	old.sim, old.status = false, "idle"
	old.screen = old.simScreen() + "\n429\n❯"
	ageRouterTurn(t, sp, false)
	reply.At = sp.routerTurn.LastAt.Add(-time.Second)
	_, queued, err := sp.sayLocked("wait for recovery", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tickFully(t, sp)
	if !sp.routerTurn.Failed || sp.routerTurn.FailReason != "429" || sp.routerTurn.RetryAt.IsZero() ||
		queued.Status != "queued" || len(old.said) != 2 {
		t.Fatalf("failed Router received new work or lost the retry: %+v, %s", sp.routerTurn, queued.Status)
	}
	if err := sp.StartDream(t.Context(), "test"); err == nil || sp.handover != nil {
		t.Fatal("an unsettled turn allowed rotation or a dream")
	}
	sp = reopenRouterHub(t, sp)
	if turn := sp.routerTurn; turn == nil || !turn.Failed || turn.Pane != pane || turn.RetryAt.IsZero() ||
		!slices.Equal(turn.Triggers, []string{first.ID, second.ID}) || sp.routerFresh {
		t.Fatalf("failed turn did not survive reopening SQLite: %+v", turn)
	}
	ageRouterTurn(t, sp, true)
	old.onPrompt = func(text string) {
		old.screen = "429\n❯ " + text + "\nFinished the pending work\n❯"
		old.box = text
		old.enter()
	}
	sp.routerSettled(t.Context(), pane)
	if sp.routerTurn == nil || !sp.routerTurn.Failed || sp.routerTurn.Retries != 1 || len(old.said) != 3 || !strings.HasPrefix(old.said[2], routerRetryMark) {
		t.Fatalf("restart did not resume the retry on its original pane: %+v", sp.routerTurn)
	}
	old.sim, old.status = false, "idle"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	sp = reopenRouterHub(t, sp)
	if sp.routerTurn != nil {
		t.Fatalf("normal settlement did not clear the persisted turn: %+v", sp.routerTurn)
	}
	for _, id := range []string{first.ID, second.ID} {
		event, err := triggerByID(sp.db, id)
		if err != nil || event == nil || event.Status != "delivered" {
			t.Fatalf("settlement changed receipt %s: %+v %v", id, event, err)
		}
	}
}

func TestRouterTurnCommitsWithDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	old := f.panes[pane]
	old.sim = true
	if !sp.saveRouterProgressLocked(nil, true) {
		t.Fatal("save fresh state")
	}
	_, event, err := sp.sayLocked("journaled", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`CREATE TRIGGER fail_turn BEFORE INSERT ON kv
		WHEN NEW.k='router_turn' BEGIN SELECT RAISE(ABORT,'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	tickFully(t, sp)
	saved, err := triggerByID(sp.db, event.ID)
	if err != nil || saved == nil || saved.Status != "queued" || saved.Deliveries[routerName].Pane != pane || sp.routerTurn != nil || !sp.routerFresh {
		t.Fatalf("a failed turn write split the transaction: %+v %v", saved, err)
	}
	if _, err := sp.db.Exec(`DROP TRIGGER fail_turn`); err != nil {
		t.Fatal(err)
	}
	sp = reopenRouterHub(t, sp)
	tickFully(t, sp)
	waitFor(t, "journal read-back", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.st.trigger(event.ID).Status == "delivered"
	})
	sp.mu.Lock()
	turn, fresh := sp.routerTurn, sp.routerFresh
	sp.mu.Unlock()
	f.mu.Lock()
	prompts := len(old.said)
	f.mu.Unlock()
	saved, err = triggerByID(sp.db, event.ID)
	if err != nil || saved == nil || saved.Status != "delivered" || prompts != 1 || fresh ||
		turn == nil || !slices.Equal(turn.Triggers, []string{event.ID}) {
		t.Fatalf("journal recovery should consume fresh and record delivery without resending: %+v %+v %v", saved, turn, err)
	}
}

func TestRouterUnsettledHandoff(t *testing.T) {
	isolateHistory(t)
	for _, action := range []string{"switch", "same settings", "hard restart", "unavailable session", "exited"} {
		t.Run(action, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
			old := f.panes[pane]
			old.sim = true
			f.onCreate = func(p *fakePane) { p.sim = true }

			private, err := sp.s.createWBAsk([32]byte{}, wbAskRequest{ClientID: "private", Question: "secret private question"}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			tickFully(t, sp)
			if sp.routerTurn != nil || sp.st.trigger(private.Trigger).Status != "delivered" {
				t.Fatal("private delivery entered the public turn")
			}
			old.status = "idle"
			_, event, err := sp.sayLocked("pending work\nsecond line", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			tickFully(t, sp)
			sp.addEntryLocked("collie", mainThread, "partially done", "", "")
			sp.st.Workers["partly-started"] = &Worker{Name: "partly-started", Thread: mainThread, CreatedAt: time.Now()}

			old.status = "idle"
			if action == "switch" || action == "same settings" {
				old.log = filepath.Join(t.TempDir(), "old-session.jsonl")
				if err := os.WriteFile(old.log, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				old.sim, old.screen = false, "■ Not logged in"
				ageRouterTurn(t, sp, false)
				sp.routerSettled(t.Context(), pane)
				if !sp.routerTurn.Failed || !sp.routerTurn.RetryAt.IsZero() {
					t.Fatalf("login failure should require human action: %+v", sp.routerTurn)
				}
			}
			switch action {
			case "exited":
				if err := sp.s.herdr.Call(t.Context(), "workspace.close", map[string]any{"workspace_id": old.ws}, nil); err != nil {
					t.Fatal(err)
				}
				tickFully(t, sp)
			case "hard restart":
				sp.routerNudged = true
				if err := sp.RestartRouter(t.Context()); err != nil {
					t.Fatal(err)
				}
			default:
				model := ""
				if action == "switch" {
					model = "new-model"
				}
				w := httptest.NewRecorder()
				body := `{"kind":"claude","machine":"","model":"` + model + `","confirm":true}`
				sp.s.superSwitchAgent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
				if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":false`) {
					t.Fatalf("failed or unusable Router selection returned %d: %s", w.Code, w.Body)
				}
				tickFully(t, sp)
			}
			launchRouter(t, sp)
			if len(old.said) != 2 || sp.routerNudged || !sp.routerFresh {
				t.Fatal("replacement prompted the old pane or inherited old pane state")
			}
			if action == "hard restart" {
				live, ok := sp.liveAgents(t.Context())
				if !ok || live[routerName].Pane == "" {
					t.Fatal("replacement not running")
				}
				replacement := f.panes[live[routerName].Pane]
				replacement.status = "working"
				tickFully(t, sp) // enqueue, but leave submission for the next tick
				handoffID := sp.routerTurn.Handoff
				if handoffID == "" || sp.st.trigger(handoffID).Status != "queued" {
					t.Fatal("replacement should have a pending handoff")
				}
				sp = reopenRouterHub(t, sp)
				if sp.routerTurn.Handoff != handoffID {
					t.Fatal("hub restart lost the pending handoff ID")
				}
				replacement.status = "idle"
			}
			tickFully(t, sp)
			turn := sp.routerTurn
			if turn == nil || turn.Pane == pane || turn.Failed || !slices.Equal(turn.Triggers, []string{event.ID}) {
				t.Fatalf("replacement did not inherit the original event IDs: %+v", turn)
			}
			newPane := f.panes[turn.Pane]
			if len(newPane.said) != 1 {
				t.Fatalf("expected one handoff prompt: %q", newPane.said)
			}
			brief := newPane.said[0]
			for _, s := range []string{"Session start.", event.ID, "pending work", "1 Duomu replies", "partly-started", "duomu show"} {
				if !strings.Contains(brief, s) {
					t.Fatalf("handoff lacks %q: %q", s, brief)
				}
			}
			if strings.Contains(brief, "secret private question") || strings.Contains(brief, "- "+private.Trigger+" · ") ||
				strings.Contains(brief, "#"+event.ID+" · ") || event.Status != "delivered" {
				t.Fatalf("handoff exposed private work or resent an original trigger: %q", brief)
			}
			if err := sp.RestartRouter(t.Context()); err != nil {
				t.Fatal(err)
			}
			launchRouter(t, sp)
			tickFully(t, sp)
			second := sp.routerTurn
			if second == nil || second.Pane == turn.Pane || !second.StartedAt.Equal(turn.StartedAt) ||
				!slices.Equal(second.Triggers, []string{event.ID}) {
				t.Fatalf("second handoff lost the original turn: %+v", second)
			}
			brief = f.panes[second.Pane].said[0]
			if !strings.Contains(brief, "1 Duomu replies") || !strings.Contains(brief, "partly-started") {
				t.Fatalf("second handoff lost facts from the original turn: %q", brief)
			}
		})
	}
}

func TestRouterScreenErrorSeparatesCLIStopsFromOutput(t *testing.T) {
	const codexFooter = "\n\n› Ask Codex to do anything\n\n  GPT-6.2 Astra low fast · Context 4% used · 23.1K used · 258K window\n  ← for agents · ? for shortcuts"
	const claudeFooter = "\n────\n❯\n────\n  ? for shortcuts"
	for _, tc := range []struct {
		name, screen, want string
		replied            bool
	}{
		{"Codex rate limit", "› [collie] Delivered event\n\n■ unexpected status 429 Too Many Requests" + codexFooter, "■ unexpected status 429 Too Many Requests", false},
		{"Codex login after reply", "• Sent the first reply.\n\n■ Not logged in" + codexFooter, "■ Not logged in", true},
		{"Codex tool output", "• Ran curl /test\n  └ 429\n    Error: 401 forbidden\n    API Error: 403 authentication" + codexFooter, "", false},
		{"Claude tool wrapper", "⏺ Bash(test command)\n  ⎿  API Error: 429 Too Many Requests\n     401\n     Error: authentication" + claudeFooter, "", false},
		{"Claude assistant explanation", "⏺ Error cause found.\n  The server returned 401 and 403.\n  Authentication is required." + claudeFooter, "", false},
		{"Completed reply followed by plain status", "429" + codexFooter, "", true},
		{"Plain auth terms", "401\n403\nauthentication\nforbidden" + codexFooter, "", false},
		{"Old failure followed by successful output", "■ unexpected status 429\n• Verified the fix." + codexFooter, "", false},
		{"Footer only", "• Finished." + codexFooter + " · 429", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if msg, _ := routerScreenError(tc.screen, tc.replied); msg != tc.want {
				t.Fatalf("stop line = %q, want %q", msg, tc.want)
			}
		})
	}
}

func TestRouterScreenErrorAfterClaudeTool(t *testing.T) {
	const tool = "⏺ Read(memory/instructions.md)\n  ⎿  Read 24 lines\n"
	const footer = "\n────\n❯\n────\n  ? for shortcuts"
	for _, tc := range []struct {
		line    string
		kind    agentStop
		replied bool
	}{
		{"● Please run /login · API Error: 403 Forbidden", stopHandOff, true},
		{"⎿  API Error: 529 overloaded", stopBlip, true},
		{"API Error: 429 Too Many Requests", stopQuota, true},
		{"You've hit your usage limit", stopQuota, false},
		{"Error: invalid api key", stopHandOff, false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got, kind := routerScreenError(tool+tc.line+footer, tc.replied); got != tc.line || kind != tc.kind {
				t.Fatalf("stop = %q (%d), want %q (%d)", got, kind, tc.line, tc.kind)
			}
			if got, _ := routerScreenError(tool+"    "+tc.line+footer, false); got != "" {
				t.Fatalf("indented tool output reported a stop: %q", got)
			}
		})
	}
}

func TestRouterHandoffReceiptConfirmsAfterFastReadBack(t *testing.T) {
	f, sp, replacement := simAgent(t)
	promptConfirmWait = 120 * time.Millisecond
	const pane = "wA:p1"
	replacement.name, replacement.cwd = routerName, sp.routerDir()
	_, original, err := sp.sayLocked("original work", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !sp.beginDeliveryLocked(routerName, "old:p1", []*Trigger{original}, false) {
		t.Fatal("journal original delivery")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{original}, false, "")
	if err := sp.queueRouterHandoffLocked(pane); err != nil {
		t.Fatal(err)
	}
	handoff := sp.st.trigger(sp.routerTurn.Handoff)
	var text string
	replacement.onPrompt = func(prompt string) { text = prompt }
	sp.deliver(t.Context(), routerName, []*Trigger{handoff})
	pending := handoff.Deliveries[routerName].ReadBack
	if text == "" || pending == nil || pending.Submitted == nil || handoff.Receipt != nil || sp.routerTurn.HandoffUnconfirmed {
		t.Fatalf("handoff did not enter its grace period: %+v", handoff)
	}
	live := map[string]liveAgent{routerName: {Pane: pane, Kind: "claude"}}
	sp.reconcilePendingReceipts(t.Context(), pending.Until.Add(-time.Second), live, nil)
	if handoff.Status != "queued" || sp.routerTurn.HandoffUnconfirmed {
		t.Fatal("handoff failed before its deadline")
	}

	replacement.said = []string{text}
	sp.reconcilePendingReceipts(t.Context(), pending.Until.Add(-time.Second), live, nil)
	turn := sp.routerTurn
	if handoff.Status != "delivered" || turn.Pane != pane || turn.HandoffUnconfirmed ||
		!slices.Equal(turn.Triggers, []string{original.ID}) || len(sp.lateReceipts) != 0 ||
		f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
		t.Fatalf("late handoff was not confirmed exactly once: %+v, %+v", handoff, turn)
	}
}

func TestRouterUnconfirmedHandoffCanSwitchAgain(t *testing.T) {
	isolateHistory(t)
	for _, mode := range []string{"prompt unconfirmed", "restore journal", "upgrade failed handoff"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("replacement", routerLabel, routerName, "claude", sp.routerDir())
			f.panes[pane].sim = true
			f.onCreate = func(p *fakePane) { p.sim = true }
			_, event, err := sp.sayLocked("original work", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if !sp.beginDeliveryLocked(routerName, "closed:p1", []*Trigger{event}, false) {
				t.Fatal("journal original delivery")
			}
			sp.finishDeliveryLocked(routerName, []*Trigger{event}, false, "")
			if err := sp.queueRouterHandoffLocked(pane); err != nil {
				t.Fatal(err)
			}
			id := sp.routerTurn.Handoff
			handoff := sp.st.trigger(id)
			switch mode {
			case "prompt unconfirmed":
				f.promptError = &HerdrError{Code: "prompt_unconfirmed", Message: "test unconfirmed"}
				sp.deliver(t.Context(), routerName, []*Trigger{handoff})
				f.promptError = nil
			case "upgrade failed handoff":
				if !sp.updateDeliveryLocked([]*Trigger{handoff}, nil, func(t *Trigger) {
					t.Status = "failed"
				}) {
					t.Fatal("simulate older failed handoff")
				}
			case "restore journal":
				if !sp.beginDeliveryLocked(routerName, pane, []*Trigger{handoff}, true) {
					t.Fatal("journal interrupted submission")
				}
			}
			sp = reopenRouterHub(t, sp)
			if mode == "upgrade failed handoff" {
				tickFully(t, sp)
			} else {
				live := map[string]liveAgent{routerName: {Pane: pane, Kind: "claude"}}
				sp.recoverDeliveries(t.Context(), nil, live)
				pending := sp.st.trigger(id).Deliveries[routerName].ReadBack
				if pending == nil {
					t.Fatal("handoff lacks a read-back grace period")
				}
				sp.reconcilePendingReceipts(t.Context(), pending.Until, live, nil)
			}
			turn := sp.routerTurn
			failed, err := triggerByID(sp.db, id)
			if err != nil || failed == nil || failed.Status != "failed" ||
				turn == nil || turn.Pane != pane || !turn.Failed || !turn.HandoffUnconfirmed ||
				turn.Handoff != "" || turn.HandoffPane != "" ||
				!slices.Equal(turn.Triggers, []string{event.ID}) || sp.routerProblem == "" {
				t.Fatalf("handoff failure did not advance to recoverable state: turn=%+v trigger=%+v err=%v", turn, failed, err)
			}
			sp = reopenRouterHub(t, sp)
			_, queued, err := sp.sayLocked("work waiting for recovery", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			tickFully(t, sp)
			sp.routerSettled(t.Context(), pane)
			if queued.Status != "queued" || sp.routerTurn == nil || sp.routerProblem == "" {
				t.Fatal("an idle screen silently cleared uncertain work or its recovery action")
			}
			w := httptest.NewRecorder()
			sp.s.superSwitchAgent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				`{"kind":"claude","model":"replacement-model","machine":"","confirm":true}`)))
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":false`) {
				t.Fatalf("manual recovery is blocked: %d %s", w.Code, w.Body)
			}
			tickFully(t, sp)
			launchRouter(t, sp)
			tickFully(t, sp)
			if next := sp.routerTurn; next == nil || next.Failed || next.Pane == pane ||
				!slices.Equal(next.Triggers, []string{event.ID}) || !strings.Contains(f.panes[next.Pane].said[0], event.ID) {
				t.Fatalf("replacement did not get the original work: %+v", next)
			}
			if event.Status != "delivered" || failed.Status != "failed" {
				t.Fatal("a recovery resubmitted an old trigger")
			}
			f.panes[sp.routerTurn.Pane].status = "idle"
			ageRouterTurn(t, sp, false)
			tickFully(t, sp)
			if queued.Status != "delivered" {
				t.Fatal("queued chat did not resume after the replacement accepted the handoff")
			}
		})
	}
}

func TestRouterTurnRedactionAndTerminalAlertSurviveHubRestart(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[pane]
	p.sim = true
	ext := sp.Ingest("system", "ext:private:room", "fixture", "private work", "", routerName, "")
	tickFully(t, sp)
	_, chat, err := sp.sayLocked("follow-up from the human", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tickFully(t, sp)
	if chat.Status != "delivered" || ext.Status != "delivered" || sp.routerTurn == nil || !sp.routerTurn.RedactError {
		t.Fatalf("interleaved public chat cleared redaction: %+v", sp.routerTurn)
	}
	p.sim, p.status, p.screen = false, "idle", "■ API Error: 401 (private provider details)\n❯"
	ageRouterTurn(t, sp, false)
	sp.routerSettled(t.Context(), pane)
	entries := chatEvents(sp)
	if !strings.Contains(entries, "换 Agent 重试") || strings.Contains(entries, "private provider details") {
		t.Fatalf("unexpected terminal alert: %q", entries)
	}
	sp = reopenRouterHub(t, sp)
	if !strings.Contains(chatEvents(sp), "换 Agent 重试") {
		t.Fatal("the first alert was not persisted with its turn")
	}
	before := len(sp.st.Entries)
	sp.routerSettled(t.Context(), pane)
	if sp.routerProblem == "" || len(sp.st.Entries) != before || sp.routerTurn.FailReason != "Agent API error" {
		t.Fatalf("terminal error did not restore without another alert: %+v", sp.routerTurn)
	}
}
