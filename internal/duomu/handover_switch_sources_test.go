package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Source-type coverage for the unified handover: external processes, history
// records and remote panes/nodes. Shared harness helpers live in
// handover_switch_test.go.

func TestHandoverExternalStoppedDirectAndRunningConfirmed(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)

	// Exited CLI records rebuilt from the session index carry desktop=true too;
	// their explicit CLI surface must not be rejected as a desktop application.
	seedExternalCache(t, &External{ID: "claude-0", Kind: "claude", Cwd: proj, Session: "stopped-cli", Surface: surfaceCLI, SendVia: "headless", desktop: true})
	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "external", SourceID: "claude-0", TargetKind: "claude",
	})
	if he != nil || status != 200 {
		t.Fatalf("stopped external: status=%d he=%v body=%v", status, he, body)
	}
	if f.count("workspace.create") != 1 {
		t.Fatalf("expected one launch, got %d", f.count("workspace.create"))
	}

	// A live working external requires confirmation; confirmation signals it.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	waitDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitDone) }() // reap so kill(pid,0) sees ESRCH
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waitDone })
	live := &External{ID: "claude-" + strconv.Itoa(cmd.Process.Pid), Kind: "claude", PID: cmd.Process.Pid, Cwd: proj, Status: "working", Live: true}
	seedExternalCache(t, live)

	req := agentSwitchRequest{SourceKind: "external", SourceID: live.ID, TargetKind: "claude"}
	if _, _, he := callSwitch(s, req); he == nil || he.code != handoverCodeInterruptRequired {
		t.Fatalf("want interrupt_required, got %v", he)
	}
	if !alive(cmd.Process.Pid) {
		t.Fatal("unconfirmed request must not signal the process")
	}

	req.InterruptConfirmed = true
	status, _, he = callSwitch(s, req)
	if he != nil {
		t.Fatalf("confirmed external handover: %+v", he)
	}
	if status != 200 {
		t.Fatalf("status=%d", status)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && alive(cmd.Process.Pid) {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(cmd.Process.Pid) {
		t.Fatal("source process should have been interrupted")
	}
	<-waitDone
}

func TestHandoverExternalDesktopSurfaceRejectedWithoutSideEffects(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	seedExternalCache(t, &External{ID: "desktop-1", Kind: "claude", Cwd: proj, Session: "desktop-sess", Surface: surfaceDesktop, desktop: true})
	status, body, he := callSwitch(s, agentSwitchRequest{SourceKind: "external", SourceID: "desktop-1", TargetKind: "claude", InterruptConfirmed: true})
	if he == nil || he.code != handoverCodeUnsafeSource || he.status != http.StatusConflict {
		t.Fatalf("desktop surface should be rejected safely, status=%d he=%v body=%v", status, he, body)
	}
	if f.count("workspace.create") != 0 {
		t.Fatal("desktop rejection must not launch a replacement")
	}
}

func TestHandoverHistoryDirect(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	seedHistory(t, &Ended{ID: "hist1", Kind: "claude", Cwd: proj, Session: "sess-h", Title: "历史目标"})

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "history", SourceID: "hist1", TargetKind: "claude", Note: "接着做",
	})
	if he != nil || status != 200 {
		t.Fatalf("history handover: status=%d he=%v body=%v", status, he, body)
	}
	if body["pane_id"] == "" || f.count("workspace.create") != 1 {
		t.Fatalf("expected launched pane, body=%v calls=%d", body, f.count("workspace.create"))
	}

	if _, _, he := callSwitch(s, agentSwitchRequest{SourceKind: "history", SourceID: "missing", TargetKind: "claude"}); he == nil || he.status != 404 {
		t.Fatalf("missing history want 404, got %v", he)
	}
}

func TestHandoverRemotePaneAndExternal(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("rw1", "rw", "old", "claude", proj)
	f.panes[pane].status = "idle"
	f.panes[pane].log = "remote-sess.jsonl"

	var gotLaunchBody map[string]any
	var stoppedPath string
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch {
		case req.URL.Path == "/api/dirs":
			writeJSON(w, 200, map[string]string{"path": proj})
		case req.URL.Path == "/api/transcript":
			writeJSON(w, 200, transcriptPage{Messages: []*Message{
				{Kind: "user", Text: "远程首轮目标"},
				{Kind: "assistant", Text: "远程进展"},
			}})
		case req.URL.Path == nodeLaunchAgentPath:
			json.NewDecoder(req.Body).Decode(&gotLaunchBody)
			writeJSON(w, 200, map[string]any{"pane_id": "rp1", "workspace_id": "rw2"})
		case strings.Contains(req.URL.Path, "/api/handover/external/"):
			stoppedPath = req.URL.Path
			writeJSON(w, 200, map[string]any{"ok": true})
		case req.URL.Path == "/api/external":
			writeJSON(w, 200, map[string]any{"sessions": []*External{
				{ID: "claude-777", Kind: "claude", PID: 777, Cwd: proj, Session: "s7"},
			}})
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude", "codex"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: transport}})

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane + "@remote", TargetKind: "codex", TargetMachine: "remote",
	})
	if he != nil {
		t.Fatalf("remote pane handover: %+v", he)
	}
	if status != 200 {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if body["pane_id"] != "rp1@remote" {
		t.Fatalf("pane_id should be suffixed, got %v", body["pane_id"])
	}
	if gotLaunchBody["require_cwd"] != true {
		t.Fatalf("remote launch must require_cwd: %v", gotLaunchBody)
	}
	if _, ok := gotLaunchBody["resume"]; ok {
		t.Fatal("must not pass native resume args")
	}
	if prompt, _ := gotLaunchBody["prompt"].(string); !strings.Contains(prompt, "远程首轮目标") {
		t.Fatalf("remote brief missing goal: %v", gotLaunchBody["prompt"])
	}
	if f.count("pane.close") != 1 {
		t.Fatalf("remote pane close routed through herdr, calls=%d", f.count("pane.close"))
	}

	// Remote external source resolves through /api/external and stops via node route.
	status, _, he = callSwitch(s, agentSwitchRequest{
		SourceKind: "external", SourceID: "claude-777@remote", TargetKind: "claude", TargetMachine: "remote",
	})
	if he != nil {
		t.Fatalf("remote external handover: %+v", he)
	}
	if status != 200 || stoppedPath == "" {
		t.Fatalf("status=%d stoppedPath=%q", status, stoppedPath)
	}
	if !strings.Contains(stoppedPath, "/api/handover/external/claude-777/stop") {
		t.Fatalf("unexpected stop path %q", stoppedPath)
	}
}

func TestHandoverRemotePaneWithoutSessionUsesTerminalBrief(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("rw1", "rw", "old", "codex", proj)
	f.panes[pane].screen = "远程原生会话尚未发布时的近期画面"
	f.onCreate = func(p *fakePane) { p.sim = true }
	remoteHits := 0
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			remoteHits++
			return nil, http.ErrUseLastResponse
		})}})

	kind, cwd := "codex", proj
	before := f.count("agent.get")
	_, msgs, err := s.localHandoverMessages(context.Background(), &agentSwitchSource{
		kind: kind, fullID: pane + "@remote", cwd: cwd,
		agent: &agentDetail{Agent: &kind, Cwd: &cwd},
	})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("cached-detail terminal read failed: %v %v", msgs, err)
	}
	if got := f.count("agent.get"); got != before {
		t.Fatalf("brief must not reread an already resolved agent: before=%d after=%d", before, got)
	}
	localPath := writeClaudeGoalFixture(t, t.TempDir(), "绝不应读取的本机目标")
	detail := &agentDetail{Agent: &kind, Cwd: &cwd, Session: &agentSession{Kind: "path", Value: localPath}}
	brief := s.extractHandoverBrief(context.Background(), &agentSwitchSource{
		kind: kind, machine: "remote", fullID: pane + "@remote", cwd: cwd, agent: detail,
	}, "")
	if brief.ContextFailed || brief.Goal != "" || len(brief.Turns) != 1 ||
		!strings.Contains(brief.Turns[0].Text, "近期画面") || strings.Contains(brief.Turns[0].Text, "本机目标") {
		t.Fatalf("remote sessionless pane must use its own screen, never a hub transcript: %+v", brief)
	}

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane + "@remote", TargetKind: "claude", TargetMachine: "", Note: "保留远程终端背景",
	})
	if he != nil || status != 200 {
		t.Fatalf("remote terminal fallback: status=%d he=%v body=%v", status, he, body)
	}
	if remoteHits != 0 {
		t.Fatalf("hub-local launch should not call the node HTTP API: %d", remoteHits)
	}
	meta, _ := body["brief"].(map[string]any)
	if meta["found"] != true || meta["context_failed"] == true || meta["turns"] != 1 {
		t.Fatalf("terminal brief should be complete: %v", meta)
	}
	newPane, _ := body["pane_id"].(string)
	if got := strings.Join(f.panes[newPane].said, "\n"); !strings.Contains(got, "近期画面") || !strings.Contains(got, "保留远程终端背景") {
		t.Fatalf("remote terminal brief not delivered: %s", got)
	}
}

func TestHandoverExplicitEmptyTargetMachineIsHubLocal(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("rw1", "rw", "old", "claude", proj)
	var remoteHits int
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			remoteHits++
			w := httptest.NewRecorder()
			if req.URL.Path == "/api/dirs" {
				writeJSON(w, 200, map[string]string{"path": proj})
			} else {
				writeJSON(w, 200, map[string]any{"pane_id": "rp"})
			}
			return w.Result(), nil
		})}})
	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane + "@remote", TargetKind: "claude", TargetMachine: "",
	})
	if he != nil || status != 200 {
		t.Fatalf("explicit empty target: status=%d he=%v body=%v", status, he, body)
	}
	if remoteHits != 0 {
		t.Fatalf("explicit hub-local target must not call the remote node, hits=%d", remoteHits)
	}
	if body["machine"] != "" {
		t.Fatalf("response machine should be hub-local empty, got %v", body["machine"])
	}
}

// A history record whose native session was restored by a live external
// process must not bypass the running confirmation. First attempt returns
// 409 with no side effects; the confirmed attempt interrupts the holder and
// then launches the new agent.
func TestHandoverHistoryRestoredRunningRequiresConfirm(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	agentCwd := filepath.Join(proj, "agent")
	if err := os.MkdirAll(agentCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	seedHistory(t, &Ended{ID: "h-restore", Kind: "claude", Cwd: agentCwd, Session: "hist-sess", Title: "历史目标"})

	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	waitDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitDone) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waitDone })
	seedExternalCache(t, &External{
		ID: "claude-" + strconv.Itoa(cmd.Process.Pid), Kind: "claude", PID: cmd.Process.Pid,
		Cwd: agentCwd, startDir: proj, Session: "hist-sess", Status: "working", Live: true,
	})

	req := agentSwitchRequest{SourceKind: "history", SourceID: "h-restore", TargetKind: "claude"}
	status, _, he := callSwitch(s, req)
	if he == nil || he.code != handoverCodeInterruptRequired || he.status != 409 {
		t.Fatalf("restored running history want 409 interrupt_required, status=%d he=%v", status, he)
	}
	if f.count("workspace.create") != 0 {
		t.Fatalf("409 must not launch anything, creates=%d", f.count("workspace.create"))
	}
	if !alive(cmd.Process.Pid) {
		t.Fatal("unconfirmed attempt must not signal the restored process")
	}

	req.InterruptConfirmed = true
	status, body, he := callSwitch(s, req)
	if he != nil {
		t.Fatalf("confirmed restored-history handover: %+v", he)
	}
	if status != 200 || body["pane_id"] == "" {
		t.Fatalf("confirmed handover status=%d body=%v", status, body)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && alive(cmd.Process.Pid) {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(cmd.Process.Pid) {
		t.Fatal("confirmed handover must stop the restored external process")
	}
	<-waitDone
}

// A remote transcript endpoint returning 5xx must surface context_failed
// rather than being silently treated as a successful empty brief.
func TestHandoverRemoteTranscriptErrorMarksContextFailed(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	pane := f.add("rw1", "rw", "old", "claude", proj)
	f.panes[pane].log = "sess.jsonl"
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == "/api/transcript" {
				w.WriteHeader(http.StatusInternalServerError)
				writeJSON(w, 500, map[string]string{"error": "boom"})
				return w.Result(), nil
			}
			if req.URL.Path == "/api/dirs" {
				writeJSON(w, 200, map[string]string{"path": proj})
				return w.Result(), nil
			}
			writeJSON(w, 200, map[string]any{"pane_id": "rp"})
			return w.Result(), nil
		})}})

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "pane", SourceID: pane + "@remote", TargetKind: "claude", TargetMachine: "remote",
	})
	if he != nil {
		t.Fatalf("handover should still proceed: %+v", he)
	}
	if status != 200 {
		t.Fatalf("status=%d body=%v", status, body)
	}
	meta, _ := body["brief"].(map[string]any)
	if meta["context_failed"] != true {
		t.Fatalf("remote transcript 5xx must mark context_failed: %v", meta)
	}
	if warning, _ := body["warning"].(string); warning == "" {
		t.Fatalf("context failure must be visible to the user: %v", body)
	}
}

func TestHandoverHistoryStoppedExternalDoesNotMaskLivePane(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	seedHistory(t, &Ended{ID: "h-restore", Kind: "claude", Cwd: proj, Session: "hist-sess"})
	seedExternalCache(t, &External{ID: "claude-old", Kind: "claude", Cwd: proj, Session: "hist-sess", Status: "done"})
	pane := f.add("w1", "ws", "restored", "claude", proj)
	f.panes[pane].status = "working"
	f.panes[pane].log = "hist-sess.jsonl"

	status, body, he := callSwitch(s, agentSwitchRequest{SourceKind: "history", SourceID: "h-restore", TargetKind: "claude"})
	if he == nil || he.code != handoverCodeInterruptRequired || he.status != 409 {
		t.Fatalf("live pane behind stopped external must require interrupt confirmation, status=%d he=%v body=%v", status, he, body)
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("unconfirmed restored pane must not be touched: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
}

func TestHandoverRemoteExternalReadFailureIsNotNotFound(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "external scan unavailable"})
			return w.Result(), nil
		})}})

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "external", SourceID: "claude-9@remote", TargetKind: "claude", TargetMachine: "",
	})
	if he == nil || he.code != "source_unreachable" || he.status != http.StatusServiceUnavailable {
		t.Fatalf("remote external read failure must be retryable, status=%d he=%v body=%v", status, he, body)
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("failed external read must have no side effects: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
}

func TestHandoverHistoryRemoteCheckFailureHasNoSideEffects(t *testing.T) {
	s, f := newHandoverTestEnv(t)
	proj := handoverProj(t, s)
	seedHistory(t, &Ended{ID: "h-remote", Kind: "claude", Machine: "remote", Cwd: proj, Session: "hist-remote"})
	s.herdr.attach(&Machine{ID: "remote", Name: "remote", Online: true, Home: s.home,
		Agents: []string{"claude"}, conn: &herdrConn{dial: f.dial},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "external status unavailable"})
			return w.Result(), nil
		})}})

	status, body, he := callSwitch(s, agentSwitchRequest{
		SourceKind: "history", SourceID: "h-remote", TargetKind: "claude", TargetMachine: "",
	})
	if he == nil || he.code != handoverCodeSessionCheck || he.status != http.StatusServiceUnavailable {
		t.Fatalf("unknown remote holder state must block safely, status=%d he=%v body=%v", status, he, body)
	}
	if f.count("pane.close") != 0 || f.count("workspace.create") != 0 {
		t.Fatalf("failed history check must have no side effects: close=%d create=%d", f.count("pane.close"), f.count("workspace.create"))
	}
}

func TestHandoverExternalStopSharesTakeoverLock(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	seedExternalCache(t, &External{ID: "claude-0", Kind: "claude", Session: "sess-lock", Surface: surfaceCLI})
	release, ok := s.sessionLaunches.tryAcquire("", "claude", "sess-lock")
	if !ok {
		t.Fatal("takeover lock should be available")
	}
	defer release()
	req := httptest.NewRequest(http.MethodPost, "/api/handover/external/claude-0/stop", nil)
	req.SetPathValue("id", "claude-0")
	w := httptest.NewRecorder()
	s.handoverExternalStop(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("stop during takeover must conflict, code=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error_code"] != handoverCodeInProgress {
		t.Fatalf("wrong lock response: %v", body)
	}
}

func seedExternalCache(t *testing.T, e *External) {
	t.Helper()
	externalCache.Lock()
	oldAt, oldList := externalCache.at, externalCache.list
	externalCache.at = time.Now()
	externalCache.list = []*External{e}
	externalCache.Unlock()
	t.Cleanup(func() {
		externalCache.Lock()
		externalCache.at, externalCache.list = oldAt, oldList
		externalCache.Unlock()
	})
}

func seedHistory(t *testing.T, e *Ended) {
	t.Helper()
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.list = []*Ended{e}
	history.loaded = true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
}
