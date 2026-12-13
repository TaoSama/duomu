package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reviewLeaderSetup(t *testing.T, sp *Super) {
	t.Helper()
	book, err := loadLeaderBook(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.leaders = book
}

func TestLeaderWebPushDecisionHasOneDurableOutcome(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)
	post := func(route string, body any, want int) {
		t.Helper()
		response := call("POST", "/api/super/"+route, body)
		if response.Code != want {
			t.Fatalf("%s: got %d, want %d (%s)", route, response.Code, want, response.Body)
		}
	}
	root := addLeaderTreeRun(t, sp, "root", "")
	if err := sp.newLeaderDecisionLocked(root, nil, "blocked", "确认后续操作", leaderProceed); err != nil {
		t.Fatal(err)
	}
	entry := sp.leaders.runs[root.ID].Decision
	if d := sp.decisionLocked(entry); d.Status != decisionOpen {
		t.Fatalf("pending decision: %+v", d)
	}
	post("dismiss", map[string]string{"id": entry}, http.StatusConflict)
	if pending := sp.pendingLocked(time.Now()); len(pending) != 1 || !pending[0].RequireChoice {
		t.Fatalf("pending options: %+v", pending)
	}
	mux := http.NewServeMux()
	sp.s.auths = newAuth(db, sp.s.token)
	machineToken := "fixture-machine"
	sp.s.auths.devices[hashToken(machineToken)] = &Device{ID: "fixture", Kind: "machine"}
	sp.s.superRoutes(mux)
	req := httptest.NewRequest("POST", "/api/super/decide", bytes.NewBufferString(fmt.Sprintf(`{"id":%q,"choice":%q}`, entry, leaderProceed)))
	req.Header.Set("Authorization", "Bearer "+machineToken)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden {
		t.Fatalf("machine can answer: %d", response.Code)
	}

	post("decide", map[string]string{"id": entry, "choice": "invalid"}, http.StatusUnprocessableEntity)
	post("decide", map[string]string{"id": entry, "choice": leaderProceed}, http.StatusOK)
	post("say", map[string]string{"text": leaderProceed, "re": entry}, http.StatusConflict)
	if len(sp.st.Triggers) != 0 || len(sp.pendingLocked(time.Now())) != 0 || sp.leaders.runs[root.ID].Decision != "" {
		t.Fatal("decision reached Router or stayed pending")
	}
	sp.st.Entries = nil
	reviewLeaderSetup(t, sp)
	if d := sp.decisionLocked(entry); d.Status != decisionDone || d.Answer == nil || d.Answer.Choice != leaderProceed {
		t.Fatalf("lost persisted decision: %+v", d)
	}
	if err := sp.newLeaderDecisionLocked(sp.leaders.runs[root.ID], nil, "blocked", "再次确认", leaderProceed); err != nil {
		t.Fatal(err)
	}
	pendingID := sp.leaders.runs[root.ID].Decision
	post("leaders/root/stop", nil, http.StatusAccepted)
	if d := sp.decisionLocked(pendingID); d.Status != decisionGone {
		t.Fatalf("stopped decision stayed open: %+v", d)
	}
	post("decide", map[string]string{"id": pendingID, "choice": leaderProceed}, http.StatusConflict)
}

func TestLeaderResolveRemoteHomeAndAliasFailure(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	remoteHome := t.TempDir()
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/aliases":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/api/dirs":
			if r.URL.Query().Get("path") != "" {
				t.Error("used local worker directory on a remote machine")
			}
			writeJSON(w, 200, map[string]string{"path": remoteHome})
		default:
			http.NotFound(w, r)
		}
	}))
	defer node.Close()
	address, err := url.Parse(node.URL)
	if err != nil {
		t.Fatal(err)
	}
	sp.s.herdr.attach(&Machine{ID: "remote", Name: "laptop", Online: true, Home: remoteHome,
		Agents: []string{"claude"}, client: &http.Client{Transport: rewriteHost{address.Host}}})
	st := sp.st.Settings
	st.WorkerKind, st.WorkerCwd = "claude", filepath.Join(sp.dir, "local-only")
	command := "fix build on laptop"
	got, err := sp.s.resolveLeader(t.Context(), st, "/goal", command, "", "/goal "+command)
	if err != nil || got.Cwd != remoteHome || got.Title != command || got.Alias != "" {
		t.Fatalf("remote resolution: %+v, %v", got, err)
	}
	if _, _, err := leaderSchedule("5m    "); err == nil {
		t.Fatal("accepted whitespace-only schedule")
	}
}

func TestLeaderReportCompletesUnconfirmedActiveRuns(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)
	for _, state := range []string{"running", "activating", "uncertain"} {
		run := addLeaderTreeRun(t, sp, state, "")
		run.State = state
		if err := sp.leaderReportLocked(run, leaderOp{Actor: run.ID, Request: "done"}, "DONE: verified three files"); err != nil {
			t.Fatal(err)
		}
		if sp.leaders.runs[run.ID].State != "completed" {
			t.Fatalf("DONE was dropped in %s", state)
		}
	}
}

func TestLeaderSnapshotBoundsHistoryWithoutLosingCounts(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)
	root := addLeaderTreeRun(t, sp, "root", "")
	for i := range leaderRecentTerminalLimit + 3 {
		child := addLeaderTreeRun(t, sp, fmt.Sprintf("child-%d", i), root.ID)
		child.State = "completed"
		if err := sp.saveLeaderLocked(&child, nil); err != nil {
			t.Fatal(err)
		}
	}
	views := sp.leaderViewsLocked()
	if len(views) != leaderRecentTerminalLimit+1 || views[len(views)-1].Children.Completed != leaderRecentTerminalLimit+3 {
		t.Fatalf("bounded view: %+v", views)
	}
	got := call("GET", "/api/super/leaders/root", nil)
	var snapshot struct{ Children []leaderView }
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &snapshot) != nil || len(snapshot.Children) != leaderRecentTerminalLimit+3 {
		t.Fatalf("history snapshot: %d %s", got.Code, got.Body)
	}
}

func TestLeaderLoopStopRetriesAndConverges(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)
	run := addLeaderTreeRun(t, sp, "loop", "")
	run.State, run.Primitive, run.SentAt = "stopping", "/loop", time.Now()
	pane := f.add("wloop", run.Name, run.Name, "claude", "/")
	f.panes[pane].screen = "──────────────\n❯\n──────────────\n"
	f.promptError = &HerdrError{Code: "agent_blocked"}
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(t.Context(), run)
	run = sp.leaders.runs[run.ID]
	if run.CancelSent || run.CancelAttempt.IsZero() || run.State != "stopping" {
		t.Fatalf("failed attempt persisted as sent: %+v", run)
	}
	sp.closeLeader(t.Context(), run)
	if f.count("agent.prompt") != 1 {
		t.Fatal("cancellation did not back off")
	}
	run.CancelAttempt = time.Now().Add(-leaderStopRetry)
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(t.Context(), run)
	if f.count("agent.prompt") != 2 {
		t.Fatal("cancellation did not retry")
	}
	run = sp.leaders.runs[run.ID]
	run.CancelStarted = time.Now().Add(-leaderStopWindow)
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(t.Context(), run)
	run = sp.leaders.runs[run.ID]
	if run.State != "stopped" || run.Evidence != leaderStopUnconfirmed || f.count("workspace.close") != 1 {
		t.Fatalf("did not converge after timeout: %+v", run)
	}
	run.State = "stopping"
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.closeLeader(t.Context(), run)
	if sp.leaders.runs[run.ID].State != "stopped" {
		t.Fatal("missing workspace stayed in stopping")
	}
	for _, prefix := range []string{"⎿", "⏺"} {
		if !leaderLoopCancelled.MatchString(prefix+" Pending wakeup cancelled") ||
			leaderNativeEvidence(leaderRun{Primitive: "/loop"}, prefix+" Scheduled task abcd created") != 1 ||
			leaderNativeEvidence(leaderRun{Primitive: "/goal"}, prefix+" Goal set: ready") != 1 {
			t.Errorf("did not recognize terminal prefix %s", prefix)
		}
	}
}

func TestLeaderFailedLaunchCleansWorkspaceAndKeepsError(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)
	root := addLeaderTreeRun(t, sp, "root", "")
	child := addLeaderTreeRun(t, sp, "leaf", root.ID)
	child.Evidence = leaderLaunchError(fmt.Errorf("native launcher rejected fixture flag"))
	child.Workspace = "wleaf"
	f.add(child.Workspace, child.Name, child.Name, "claude", "/")
	sp.cleanFailedLeader(context.Background(), child)
	got := sp.leaders.runs[child.ID]
	if got.State != "failed" || got.Pane != "" || got.Workspace != "" || !strings.Contains(got.Evidence, "fixture flag") ||
		sp.leaderSizeLocked(root.ID) != 0 || f.count("workspace.close") != 1 {
		t.Fatalf("launch did not clean up: %+v", got)
	}
}

func TestLeaderReadyTimeoutCleansUnusablePane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)
	run := addLeaderTreeRun(t, sp, "ready", "")
	run.State, run.Workspace, run.ReadyAt = "ready", "wready", time.Now().Add(-leaderReadyWindow)
	f.add(run.Workspace, run.Name, run.Name, "claude", "/")
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	sp.activateLeader(t.Context(), run)
	failed := sp.leaders.runs[run.ID]
	if failed.State != "failed" || !strings.Contains(failed.Evidence, "超时") || f.count("agent.prompt") != 0 || f.count("workspace.close") != 1 {
		t.Fatalf("ready timeout: %+v", failed)
	}
}

func TestLeaderEmptyInputAcceptsPlaceholdersAndRejectsDrafts(t *testing.T) {
	tests := []struct {
		name, kind, screen string
		want               bool
	}{
		{
			name:   "codex dimmed placeholder",
			kind:   "codex",
			screen: "  >_ OpenAI Codex (v0.173.0)\n\x1b[0m\x1b[1m›\x1b[0m \x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\n",
			want:   true,
		},
		{
			name:   "codex bare prompt",
			kind:   "codex",
			screen: "›\n",
			want:   true,
		},
		{
			name:   "codex typed draft",
			kind:   "codex",
			screen: "\x1b[0m\x1b[1m›\x1b[0m fix failing test\n",
			want:   false,
		},
		{
			name:   "claude empty with inverse cursor",
			kind:   "claude",
			screen: "──────\n❯\u00a0\x1b[0m\x1b[7m \x1b[0m\n──────\n",
			want:   true,
		},
		{
			name:   "claude ansi suggestion placeholder",
			kind:   "claude",
			screen: "──────\n❯ \x1b[7mT\x1b[0m\x1b[2mry \"check build\"\x1b[0m\n──────\n",
			want:   true,
		},
		{
			name:   "claude typed draft",
			kind:   "claude",
			screen: "──────\n❯ fix build\x1b[7m \x1b[0m\n──────\n",
			want:   false,
		},
		{
			name:   "agy gray mode hint",
			kind:   "agy",
			screen: "──────\n\x1b[0m\x1b[38;5;12m> \x1b[0m\x1b[38;5;8mAuto mode: edits & safe commands auto-approved (shift+tab to cycle)\x1b[0m\n──────\n",
			want:   true,
		},
		{
			name:   "agy typed draft",
			kind:   "agy",
			screen: "──────\n> check status\n──────\n",
			want:   false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := leaderEmptyInput(tc.screen, tc.kind); got != tc.want {
				t.Fatalf("leaderEmptyInput(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestLeaderActivateCodexPlaceholderAndNativeReceipts(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)

	run := addLeaderTreeRun(t, sp, "codex-goal", "")
	run.Kind, run.Primitive, run.Native = "codex", "/goal", "/goal check build"
	run.State, run.Workspace, run.ReadyAt = "ready", "wcodex", time.Now()
	pane := f.add(run.Workspace, run.Name, run.Name, "codex", "/")
	run.Pane = pane
	f.panes[pane].screen = "\x1b[0m\x1b[1m›\x1b[0m \x1b[0m\x1b[2mAsk Codex to do anything\x1b[0m\n"
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}

	sp.activateLeader(t.Context(), run)
	if !f.hasRead("visible", "ansi") {
		t.Fatalf("activateLeader did not read visible/ansi screen; reads=%v", f.reads)
	}
	if f.count("agent.prompt") != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (codex dimmed placeholder must count as empty)", f.count("agent.prompt"))
	}

	// A real typed draft (non-dim) must still hold activation back.
	draft := addLeaderTreeRun(t, sp, "codex-draft", "")
	draft.Kind, draft.Primitive, draft.Native = "codex", "/goal", "/goal check build"
	draft.State, draft.Workspace, draft.ReadyAt = "ready", "wdraft", time.Now()
	draftPane := f.add(draft.Workspace, draft.Name, draft.Name, "codex", "/")
	draft.Pane = draftPane
	f.panes[draftPane].screen = "\x1b[0m\x1b[1m›\x1b[0m unsent user draft\n"
	if err := sp.saveLeaderLocked(&draft, nil); err != nil {
		t.Fatal(err)
	}
	sp.activateLeader(t.Context(), draft)
	if f.count("agent.prompt") != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (typed draft must block activation)", f.count("agent.prompt"))
	}

	f.panes[pane].screen = "• Goal active Objective: check build\n\n• OK\n\n› Ask Codex to do anything\n"
	sp.reconcileLeader(t.Context(), sp.leaders.runs[run.ID])
	if got := sp.leaders.runs[run.ID]; got.State != "running" {
		t.Fatalf("reconcileLeader state = %q (%q), want running for Codex Goal active receipt", got.State, got.Evidence)
	}

	for _, line := range []string{
		"• Goal active Objective: check build",
		"● Goal started",
		"✔ Goal achieved (3s · 1 turn · 66 tokens)",
		"  ⎿  Goal set: check build",
	} {
		if leaderNativeEvidence(leaderRun{Primitive: "/goal"}, line) == 0 {
			t.Errorf("leaderNativeEvidence(/goal) missed receipt line %q", line)
		}
	}
}

func TestLeaderLoopReceiptsAcrossEngines(t *testing.T) {
	// Claude CronCreate prints "Scheduled <id> (Every N minutes)"; Antigravity
	// prints "Scheduling N cron (...)"; legacy wording uses scheduled/cron task.
	for _, line := range []string{
		"scheduled job #cron-1 created",
		"scheduled job abcd created",
		"cron task worker-7 registered",
		"Scheduled recurring job #cron-1 created",
		"Scheduled job created",
		"Scheduled job was created",
		"  ⎿  Scheduled 56adf098 (Every 2 minutes)",
		"○ Scheduling 1 cron (*/2 * * * *: check README)",
		"○ Scheduling 1 cron (*/2 * * * *: explain why the last run failed and inspect invalid expression logs)",
		// Real Claude receipts add a next-run sentence after the schedule.
		"Scheduled recurring job 13f2f120 (Every 10 minutes). Next run: Dec 13 5:50pm. Session-only.",
		"Scheduled 80a517e5 (Every 10 minutes, next run 5:53 PM)",
		// Claude pads the ⎿ glyph with a non-breaking space (U+00A0).
		"  ⎿  Scheduled ddded6b3 (Every 3 minutes)",
		// The full human-schedule vocabulary Claude renders inside the parens.
		"Scheduled 9f2c1a02 (Every minute)",
		"Scheduled 9f2c1a02 (Every hour at :30)",
		"Scheduled 9f2c1a02 (Every 4 hours)",
		"Scheduled 9f2c1a02 (Every day at 9:00 AM)",
		"Scheduled 9f2c1a02 (Every Monday at 9:00 AM)",
		"Scheduled 9f2c1a02 (Weekdays at 9:00 AM)",
		// Unrecognized crons fall back to the raw five-field expression.
		"Scheduled 9f2c1a02 (*/15 * * * *)",
	} {
		if leaderNativeEvidence(leaderRun{Primitive: "/loop"}, line) == 0 {
			t.Errorf("leaderNativeEvidence(/loop) missed receipt %q", line)
		}
	}
	for _, line := range []string{
		"I scheduled the meeting (please attend)",
		"scheduling conflicts arise often",
		"plain prose with no schedule receipt",
		// Near-misses that share wording but are not tool receipts: a pending
		// deployment and cron registration failures must stay unconfirmed.
		"Scheduled deployment (pending approval)",
		"Scheduling 1 cron job failed: invalid expression",
		"Scheduling 1 cron failed: bad syntax",
		"cron task pending",
		"cron job disabled",
		// Legacy bare tokens may be ids or status words; only an explicit
		// created/registered tail confirms these older formats.
		"⎿ Scheduled task abcd",
		"Scheduled recurring task abcd",
		"● Scheduled task pending.",
		"● Scheduled job disabled.",
		"● Scheduled recurring job disabled.",
		"Scheduled job never created",
		"cron task not created",
		"cron job never created",
		"Scheduled job\tnot created",
		// R2 variants: digit-leading paren prose and a parenthesized cron failure.
		"● Scheduled deployment (1 approval pending)",
		"● Scheduling 1 cron (failed: invalid expression)",
		// Real ids are exactly eight lowercase hex chars; short tokens do not count.
		"Scheduled abc12 (Every 5 minutes)",
		// Even with a well-formed id, the parens must hold a schedule, not prose.
		"Scheduled deadbeef (1 approval pending)",
		"Scheduled 9f2c1a02 (pending)",
	} {
		if got := leaderNativeEvidence(leaderRun{Primitive: "/loop"}, line); got != 0 {
			t.Errorf("leaderNativeEvidence(/loop) matched non-receipt %q -> %d", line, got)
		}
	}
}

func TestLeaderLoopReconcileRejectsNearMissScreens(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)

	run := addLeaderTreeRun(t, sp, "claude-loop", "")
	run.Kind, run.Primitive, run.Native = "claude", "/loop", "/loop check README every 2 minutes"
	run.State, run.Workspace, run.SentAt = "activating", "wloop", time.Now()
	pane := f.add(run.Workspace, run.Name, run.Name, "claude", "/")
	run.Pane = pane
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}

	for _, screen := range []string{
		"● Scheduled deployment (1 approval pending)\n",
		"● Scheduling 1 cron (failed: invalid expression)\n",
		"Scheduled deployment (pending approval)\n",
		"Scheduling 1 cron job failed: invalid expression\n",
	} {
		f.panes[pane].screen = screen
		sp.reconcileLeader(t.Context(), sp.leaders.runs[run.ID])
		if got := sp.leaders.runs[run.ID]; got.State == "running" {
			t.Fatalf("near-miss screen %q wrongly confirmed as running (evidence %q)", screen, got.Evidence)
		}
	}

	// A genuine receipt on the same pane still flips the run to running.
	f.panes[pane].screen = "● CronCreate(*/2 * * * *: check README)\n  ⎿  Scheduled 56adf098 (Every 2 minutes)\n"
	sp.reconcileLeader(t.Context(), sp.leaders.runs[run.ID])
	if got := sp.leaders.runs[run.ID]; got.State != "running" {
		t.Fatalf("real receipt screen did not confirm: state=%q evidence=%q", got.State, got.Evidence)
	}
}
