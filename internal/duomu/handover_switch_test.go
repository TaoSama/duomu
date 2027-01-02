package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newHandoverTestEnv(t *testing.T) (*Server, *fakeHerdr) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	return sp.s, f
}

func handoverProj(t *testing.T, s *Server) string {
	t.Helper()
	dir := filepath.Join(s.home, "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeClaudeGoalFixture(t *testing.T, dir, goal string) string {
	t.Helper()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"user","message":{"content":"<command-name>/clear</command-name>"}}`,
		`{"type":"user","message":{"content":"` + goal + `"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"已经看过方案"}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func callSwitch(s *Server, req agentSwitchRequest) (int, map[string]any, *handoverError) {
	return s.switchAgentHandover(context.Background(), req)
}

func TestHandoverPaneIdleExtractsBriefAndClosesOnlyPane(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws-label", "old-agent", "claude", proj)
	goalPath := writeClaudeGoalFixture(t, t.TempDir(), "把交接功能的后端做完")
	f.panes[pane].log = goalPath
	f.panes[pane].sessionPath = true

	var newPaneID string
	f.onCreate = func(p *fakePane) {
		p.sim = true
	}

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane,
		TargetKind: "codex", Note: "优先补失败用例",
	})
	if he != nil {
		t.Fatalf("handover error: %+v", he)
	}
	if status != 200 {
		t.Fatalf("status = %d body=%v", status, body)
	}
	newPaneID, _ = body["pane_id"].(string)
	if newPaneID == "" || newPaneID == pane {
		t.Fatalf("new pane_id missing or same: %v", body["pane_id"])
	}
	if body["warning"] != nil {
		t.Fatalf("unexpected warning: %v", body["warning"])
	}
	var gotPrompt string
	if np := f.panes[newPaneID]; np != nil {
		gotPrompt = strings.Join(np.said, "\n")
	}
	if !strings.Contains(gotPrompt, "把交接功能的后端做完") || !strings.Contains(gotPrompt, "优先补失败用例") {
		t.Fatalf("prompt missing goal/note: %s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "are what the user asked for there") {
		t.Fatal("prompt must present the old goal as the user's request")
	}
	if f.count("pane.close") != 1 {
		t.Fatalf("pane.close calls = %d, want 1", f.count("pane.close"))
	}
	if f.count("workspace.close") != 0 {
		t.Fatalf("must not close whole workspace, calls=%d", f.count("workspace.close"))
	}
	if f.panes[pane] != nil {
		t.Fatal("source pane should be closed")
	}
	meta, _ := body["brief"].(map[string]any)
	if meta == nil || meta["found"] != true {
		t.Fatalf("brief meta = %v", body["brief"])
	}
}

func TestHandoverPaneRunning409HasNoSideEffectsThenConfirms(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	f.panes[pane].status = "working"

	req := agentSwitchRequest{SourceKind: "pane", SourceID: pane, TargetKind: "claude"}
	status, body, he := callSwitch(s, req)
	if he == nil || he.code != handoverCodeInterruptRequired || he.status != 409 {
		t.Fatalf("want 409 interrupt_required, status=%d he=%v body=%v", status, he, body)
	}
	if he.fields["running"] != true {
		t.Fatalf("409 must report running: %v", he.fields)
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("409 must have no side effects: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
	if f.panes[pane] == nil {
		t.Fatal("source pane must survive the unconfirmed request")
	}

	req.InterruptConfirmed = true
	status, _, he = callSwitch(s, req)
	if he != nil {
		t.Fatalf("confirmed handover failed: %+v", he)
	}
	if status != 200 {
		t.Fatalf("confirmed status = %d", status)
	}
	if f.count("pane.close") != 1 || f.count("workspace.create") != 1 {
		t.Fatalf("after confirm close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
}

func TestHandoverSourceBecomingBusyBeforeStopRequiresConfirmation(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	reads := 0
	f.onAgentGet = func() {
		reads++
		if reads == 2 {
			f.panes[pane].status = "working"
		}
	}
	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude",
	})
	if he == nil || he.code != handoverCodeInterruptRequired || he.status != 409 {
		t.Fatalf("second authoritative read must gate the switch, status=%d he=%v body=%v", status, he, body)
	}
	if reads != 2 {
		t.Fatalf("agent.get reads = %d, want initial + locked revalidation", reads)
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("busy transition must have no side effects: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
}

func TestHandoverPaneLaunchFailureReturns202WithPaneAndWarning(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	f.promptError = &HerdrError{Code: "prompt_boom", Message: "boom"}

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude", InterruptConfirmed: true,
	})
	if he != nil {
		t.Fatalf("handover error: %+v", he)
	}
	if status != 202 {
		t.Fatalf("status = %d, want 202; body=%v", status, body)
	}
	if body["pane_id"] == "" {
		t.Fatalf("202 must still carry pane_id: %v", body)
	}
	w, _ := body["warning"].(string)
	if !strings.Contains(w, "第一个任务发送失败") || !strings.Contains(w, "boom") {
		t.Fatalf("warning = %q", w)
	}
}

func TestHandoverLaunchRetriesTransientWorkingAndDeliversPromptOnce(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	goalPath := writeClaudeGoalFixture(t, t.TempDir(), "瞬时工作态交接目标")
	f.panes[pane].log = goalPath
	f.panes[pane].sessionPath = true
	f.promptWorking = 1
	f.onCreate = func(p *fakePane) { p.sim = true }

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude", Note: "只送达一次",
	})
	if he != nil || status != 200 {
		t.Fatalf("transient working should recover, status=%d he=%v body=%v", status, he, body)
	}
	if got := f.count("agent.prompt"); got != 2 {
		t.Fatalf("agent.prompt attempts = %d, want one retry", got)
	}
	newPane, _ := body["pane_id"].(string)
	if newPane == "" || f.panes[newPane] == nil {
		t.Fatalf("target pane missing: %v", body)
	}
	if said := f.panes[newPane].said; len(said) != 1 || !strings.Contains(said[0], "瞬时工作态交接目标") {
		t.Fatalf("first prompt must be delivered exactly once: %v", said)
	}
	if _, err := os.Stat(goalPath); err != nil {
		t.Fatalf("source transcript must remain recoverable: %v", err)
	}
}

func TestHandoverLaunchBlockedDialogStaysVisibleWithoutRetry(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	goalPath := writeClaudeGoalFixture(t, t.TempDir(), "真实阻塞交接目标")
	f.panes[pane].log = goalPath
	f.panes[pane].sessionPath = true
	f.promptError = &HerdrError{Code: "agent_blocked", Message: "agent is blocked"}
	f.onCreate = func(p *fakePane) { p.sim = true }

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude",
	})
	if he != nil || status != 202 {
		t.Fatalf("blocked dialog must be partial success, status=%d he=%v body=%v", status, he, body)
	}
	if got := f.count("agent.prompt"); got != 1 {
		t.Fatalf("blocked dialog must not be retried, attempts=%d", got)
	}
	newPane, _ := body["pane_id"].(string)
	if newPane == "" || f.panes[newPane] == nil {
		t.Fatalf("202 must keep a visible continuation target: %v", body)
	}
	if warning, _ := body["warning"].(string); !strings.Contains(warning, "agent is blocked") {
		t.Fatalf("blocked warning must reach the caller: %v", body)
	}
	if _, err := os.Stat(goalPath); err != nil {
		t.Fatalf("source transcript must remain recoverable: %v", err)
	}
}

func TestHandoverWorkerPreservesThread(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "job", "claude", proj)
	f.panes[pane].status = "idle"
	sp := s.currentSuper()
	sp.mu.Lock()
	sp.st.Threads["t-job"] = &Thread{ID: "t-job", Subscribers: []string{"job"}}
	sp.st.Threads["t-ops"] = &Thread{ID: "t-ops", Subscribers: []string{"job"}}
	sp.st.Threads["t-other"] = &Thread{ID: "t-other", Subscribers: []string{"another"}}
	sp.st.Workers["job"] = &Worker{
		Name: "job", Kind: "claude", Machine: "", Cwd: proj, Thread: "t-job",
		PaneID: pane, WorkspaceID: "w1", Status: "idle", CreatedBy: "router",
	}
	sp.mu.Unlock()

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude", Note: "换模型继续",
	})
	if he != nil {
		t.Fatalf("worker handover: %+v", he)
	}
	if status != 202 {
		t.Fatalf("worker status=%d body=%v", status, body)
	}
	if body["worker"] != "job" || body["thread"] != "t-job" {
		t.Fatalf("worker continuity body=%v", body)
	}
	sp.mu.Lock()
	th := sp.st.Threads["t-job"]
	subscribed := th != nil && containsString(th.Subscribers, "job")
	ops := sp.st.Threads["t-ops"]
	extraSubscribed := ops != nil && containsString(ops.Subscribers, "job")
	other := sp.st.Threads["t-other"]
	unrelatedUntouched := other != nil && containsString(other.Subscribers, "another") && !containsString(other.Subscribers, "job")
	var newPane string
	if nw := sp.st.Workers["job"]; nw != nil {
		newPane = nw.PaneID
	}
	sp.mu.Unlock()
	if !subscribed {
		t.Fatal("new worker must stay subscribed to the same thread")
	}
	if !extraSubscribed || !unrelatedUntouched {
		t.Fatal("handover must restore every original subscription and no others")
	}
	if newPane == "" {
		t.Fatal("new worker should have a pane")
	}
}

func TestHandoverWorkerStartFailureWithPaneBecomes202(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "job", "claude", proj)
	f.panes[pane].status = "idle"
	// A name-shaped terminal code makes herdrStart stop immediately (its retry
	// loop only retries transient codes); the exact agent_name_taken code would
	// enter the rename-reconcile branch, so use a non-taken name rejection.
	f.startError = &HerdrError{Code: "agent_name_invalid", Message: "worker start failed"}
	sp := s.currentSuper()
	sp.mu.Lock()
	sp.st.Threads["t-job"] = &Thread{ID: "t-job", Subscribers: []string{"job"}}
	sp.st.Workers["job"] = &Worker{
		Name: "job", Kind: "claude", Cwd: proj, Thread: "t-job",
		PaneID: pane, WorkspaceID: "w1", Status: "idle", CreatedBy: "router",
	}
	sp.mu.Unlock()

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude",
	})
	if he != nil {
		t.Fatalf("worker partial start must not be a handover error: %+v", he)
	}
	if status != http.StatusAccepted {
		t.Fatalf("worker status=%d want 202; body=%v", status, body)
	}
	if body["pane_id"] == "" {
		t.Fatalf("worker 202 must keep the created pane_id: %v", body)
	}
	if w, _ := body["warning"].(string); !strings.Contains(w, "启动") {
		t.Fatalf("worker warning should explain incomplete start: %q", w)
	}
}

func TestHandoverUnsafeWorkersRejected(t *testing.T) {
	// Pure gate covers the special shapes.
	for _, w := range []*Worker{
		{Name: "wt", WorktreeManaged: true, PaneID: "p-wt", Thread: "t"},
		{Name: "ext", Conv: "conv-1", PaneID: "p-ext", Thread: "t"},
		{Name: "bot", BotAgentLaunch: "bot", PaneID: "p-bot", Thread: "t"},
		{Name: "launching", launching: true, Thread: "t"},
		{Name: "stopping", stopping: true, Thread: "t"},
	} {
		if herr := checkWorkerHandoverSafe(w); herr == nil || herr.status != 409 {
			t.Fatalf("worker %s should be unsafe: %v", w.Name, herr)
		}
	}

	// A managed worktree worker is rejected through the orchestrator with no
	// close side effect. This env has no successful spawn, so no background
	// launch goroutine touches the fake.
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	wtPane := f.add("wwt", "ww", "wt", "claude", proj)
	sp := s.currentSuper()
	sp.mu.Lock()
	sp.st.Workers["wt"] = &Worker{Name: "wt", WorktreeManaged: true, PaneID: wtPane, Thread: "t"}
	sp.mu.Unlock()
	before := f.count("pane.close")
	if _, _, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: wtPane, TargetKind: "claude", InterruptConfirmed: true,
	}); he == nil || he.code != handoverCodeUnsafeSource {
		t.Fatalf("worktree pane want unsafe_source, got %v", he)
	}
	if f.count("pane.close") != before {
		t.Fatal("unsafe worker must not close anything")
	}
}

func TestHandoverHTTPHandler409Contract(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	f.panes[pane].status = "working"
	body, _ := json.Marshal(agentSwitchRequest{SourceKind: "pane", SourceID: pane, TargetKind: "claude"})
	w := httptest.NewRecorder()
	s.handoverSwitch(w, httptest.NewRequest(http.MethodPost, "/api/handover/switch", bytes.NewReader(body)))
	if w.Code != http.StatusConflict {
		t.Fatalf("code = %d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["error_code"] != "interrupt_required" || resp["code"] != "interrupt_required" || resp["running"] != true {
		t.Fatalf("bad 409 contract: %v", resp)
	}
}

func TestHandoverValidationAndMissingCwd(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	if _, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "nope", SourceID: "x", TargetKind: "claude"}); he == nil || he.status != 400 {
		t.Fatalf("bad source kind: %v", he)
	}
	if _, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "pane", SourceID: "x", TargetKind: "gpt"}); he == nil || he.status != 400 {
		t.Fatalf("bad target kind: %v", he)
	}
	if _, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "pane", SourceID: "missing-pane", TargetKind: "claude"}); he == nil || he.code != handoverCodeSourceNotFound {
		t.Fatalf("missing pane: %v", he)
	}
	// A shell pane has no agent record in herdr and is rejected.
	shell := f.add("w2", "ws2", "", "", "")
	if _, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "pane", SourceID: shell, TargetKind: "claude"}); he == nil || (he.code != handoverCodeNotAgent && he.code != handoverCodeSourceNotFound) {
		t.Fatalf("shell pane: %v", he)
	}

	// The supervised Router must use its own switch flow, not a generic close.
	routerPane := f.add("wr", routerLabel, routerName, "claude", s.home)
	before := f.count("pane.close")
	if _, _, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: routerPane, TargetKind: "codex", InterruptConfirmed: true,
	}); he == nil || he.code != handoverCodeUnsafeSource {
		t.Fatalf("router pane want unsafe_source, got %v", he)
	}
	if f.count("pane.close") != before {
		t.Fatal("router pane must not be closed by the generic handover")
	}
}

func TestHandoverLivePaneTerminalFallbackUsesOwnScreenAndWorkerGoal(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "codex", proj)
	f.panes[pane].status = "working"
	f.panes[pane].screen = "近期画面：正在等待长任务"
	src := &agentSwitchSource{kind: "codex", fullID: pane, cwd: proj, worker: &Worker{Task: "受管任务首轮目标"}}
	goal, msgs, err := s.localHandoverMessages(context.Background(), src)
	if err != nil {
		t.Fatalf("terminal fallback: %v", err)
	}
	if goal != "受管任务首轮目标" {
		t.Fatalf("goal should come from the Super task, got %q", goal)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "正在等待长任务") {
		t.Fatalf("recent context should come from the same pane: %v", msgs)
	}
}

// ---- partial success and lock normalization ----

func TestHandoverLaunchErrorWithPaneBecomes202(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)
	// workspace/pane creation succeeds, but agent.start fails after the pane
	// exists. A terminal name-shaped code returns without the 10s retry budget.
	f.startError = &HerdrError{Code: "agent_name_invalid", Message: "start failed"}

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "claude", InterruptConfirmed: true,
	})
	if he != nil {
		t.Fatalf("partial launch must not return a handover error: %+v", he)
	}
	if status != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%v", status, body)
	}
	if body["pane_id"] == "" {
		t.Fatalf("202 must preserve the created pane_id: %v", body)
	}
	w, _ := body["warning"].(string)
	if !strings.Contains(w, "启动") {
		t.Fatalf("warning should explain the incomplete start: %q", w)
	}
}

func TestHandoverLockSharesTakeoverSessionLockAcrossEntries(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	history := &agentSwitchSource{kind: "claude", machine: "", session: "sess-1", fullID: "hist-token"}
	external := &agentSwitchSource{kind: "claude", machine: "", session: "sess-1", fullID: "claude-42"}
	pane := &agentSwitchSource{kind: "claude", machine: "", session: "sess-1", fullID: "w1:p1"}
	historyKey := sessionLaunchKey(history.machine, history.kind, history.lockToken())
	if historyKey != sessionLaunchKey(external.machine, external.kind, external.lockToken()) ||
		historyKey != sessionLaunchKey(pane.machine, pane.kind, pane.lockToken()) {
		t.Fatal("same session must share the takeover/resume lock key")
	}
	other := &agentSwitchSource{kind: "claude", machine: "", session: "sess-2", fullID: "hist-2"}
	if historyKey == sessionLaunchKey(other.machine, other.kind, other.lockToken()) {
		t.Fatal("different sessions must use different lock keys")
	}

	// resumeExternal acquires this exact primitive before stopping its source.
	release, ok := s.sessionLaunches.tryAcquire("", "claude", "sess-1")
	if !ok {
		t.Fatal("first acquire should succeed")
	}
	if _, ok := s.sessionLaunches.tryAcquire(external.machine, external.kind, external.lockToken()); ok {
		t.Fatal("handover must exclude an in-flight takeover of the same session")
	}
	release()
	release2, ok := s.sessionLaunches.tryAcquire(external.machine, external.kind, external.lockToken())
	if !ok {
		t.Fatal("lock should be reusable after release")
	}
	release2()
}

func TestHandoverSwitchCompletesLaunchWhenCallerDisconnectsMidCommit(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("w1", "ws", "old", "claude", proj)

	// Canceling before mutation aborts without stopping the source or launching a target.
	canceledCtx, cancelBefore := context.WithCancel(context.Background())
	cancelBefore()
	_, _, he := s.switchAgentHandover(canceledCtx, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "codex", InterruptConfirmed: true,
	})
	if he == nil {
		t.Fatal("expected error when request context is already canceled before commit")
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("canceled pre-commit request mutated state: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}

	// Cancel caller ctx right as pane.close runs: the detached server commit
	// must still launch the replacement agent and record an activity log entry.
	reqCtx, cancelMid := context.WithCancel(context.Background())
	defer cancelMid()
	f.beforeClose = cancelMid

	status, body, he := s.switchAgentHandover(reqCtx, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane, TargetKind: "codex", InterruptConfirmed: true,
	})
	if he != nil {
		t.Fatalf("mid-commit disconnect aborted handover: %+v", he)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%v", status, body)
	}
	newPane, _ := body["pane_id"].(string)
	if newPane == "" || newPane == pane {
		t.Fatalf("expected new target pane_id, got %q (body=%v)", newPane, body)
	}
	if f.count("pane.close") != 1 || f.count("workspace.create") != 1 {
		t.Fatalf("expected source closed and target launched, got close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}

	page, err := s.currentSuper().queryActivityLogs(t.Context(), ActivityLogQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range page.Items {
		if item.Kind == "handover_switch" && item.Detail["pane_id"] == newPane {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("disconnected handover outcome not recorded in activity_logs: %+v", page.Items)
	}
}
