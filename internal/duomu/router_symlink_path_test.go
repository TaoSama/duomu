package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newSymlinkHomeFixture(t *testing.T) (linkHome, realHome string) {
	t.Helper()
	base := t.TempDir()
	rawReal := filepath.Join(base, "real-home")
	if err := os.MkdirAll(rawReal, 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome = filepath.Join(base, "link-home")
	if err := os.Symlink(rawReal, linkHome); err != nil {
		t.Fatal(err)
	}
	realHome = resolvedPath(rawReal)
	return linkHome, realHome
}

func newQueuedRouterTrigger(id, text string) *Trigger {
	return &Trigger{ID: id, Source: "chat", Thread: mainThread, From: "you", Text: text, At: time.Now(), Status: "queued", Targets: []string{routerName}}
}

func attachFakeRemoteMachine(t *testing.T, sp *Super, id, home, realHome string, f *fakeHerdr, routerDir string) {
	t.Helper()
	m := &Machine{
		ID:       id,
		Name:     id,
		Home:     home,
		RealHome: realHome,
		Online:   true,
		Agents:   []string{"claude"},
		conn:     &herdrConn{dial: f.dial},
		snap:     &listSnap{},
		epoch:    1,
		client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/router/files":
					b, _ := json.Marshal(routerFiles{Protocol: routerPeerProtocol, Dir: routerDir, Files: map[string]routerFile{}})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(b)), Header: make(http.Header)}, nil
				case r.Method == http.MethodPost && r.URL.Path == "/api/router/files":
					var req routerCommit
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						return nil, err
					}
					b, err := json.Marshal(routerReceipt{ID: req.ID})
					if err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(b)), Header: make(http.Header)}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
				}
			}),
		},
	}
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote[id] = m
	sp.s.herdr.mu.Unlock()
}

func TestLocalSymlinkHomeRouterDeliveryAndStatus(t *testing.T) {
	linkHome, realHome := newSymlinkHomeFixture(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	logicalDataDir := filepath.Join(linkHome, ".duomu")
	if err := os.MkdirAll(filepath.Join(logicalDataDir, "router"), 0o700); err != nil {
		t.Fatal(err)
	}
	sp.dir = logicalDataDir
	sp.s.home = linkHome
	sp.s.herdr.mu.Lock()
	sp.s.herdr.local.Home = linkHome
	sp.s.herdr.local.RealHome = realHome
	sp.s.herdr.mu.Unlock()

	physicalRouterDir := filepath.Join(realHome, ".duomu", "router")
	pane := f.add("w1", routerLabel, routerName, "claude", physicalRouterDir)
	f.panes[pane].sim = true

	live, ok := sp.liveAgents(t.Context())
	if !ok {
		t.Fatal("liveAgents failed")
	}
	if live[routerName].Pane != pane {
		t.Fatalf("liveAgents Router pane = %q, want %q", live[routerName].Pane, pane)
	}
	if got := sp.routerPane(t.Context()); got != pane {
		t.Fatalf("routerPane() = %q, want %q", got, pane)
	}

	sp.mu.Lock()
	if got := sp.listedRouterPaneLocked(); got != pane {
		sp.mu.Unlock()
		t.Fatalf("listedRouterPaneLocked() = %q, want %q", got, pane)
	}
	sp.mu.Unlock()

	// Verify sampleLocalAgents also populates normalized h.located entries.
	if _, _, err := sp.s.herdr.sampleLocalAgents(t.Context()); err != nil {
		t.Fatalf("sampleLocalAgents: %v", err)
	}
	if got := sp.s.herdr.listedPaneAt(agentLocation{routerName, "", sp.routerCwd("")}); got != pane {
		t.Fatalf("listedPaneAt after sampleLocalAgents = %q, want %q", got, pane)
	}

	// Deliver a queued chat trigger to Router and confirm it is not stuck queued.
	tr := newQueuedRouterTrigger("t1", "hello over symlink home")
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tr)
	sp.mu.Unlock()

	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr})

	f.mu.Lock()
	said := append([]string(nil), f.panes[pane].said...)
	f.mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], "hello over symlink home") {
		t.Fatalf("Router pane received %v, want delivered prompt", said)
	}
	sp.mu.Lock()
	status := tr.Status
	sp.mu.Unlock()
	if status == "queued" {
		t.Fatalf("trigger status remained %q after delivery", status)
	}
}

func TestRemoteSymlinkHomeRouterStatusDeliveryAndColdSwitch(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-box"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
		siblingDir  = "/data/home/testuser2/.duomu/router"
	)

	// Simulate remote Linux herdr resolving logical cwd to physical cwd on workspace.create.
	remoteF.onCreate = func(p *fakePane) {
		if strings.HasPrefix(p.cwd, remoteHome+"/") {
			p.cwd = remoteReal + strings.TrimPrefix(p.cwd, remoteHome)
		}
		p.sim = true
	}

	attachFakeRemoteMachine(t, sp, machine, remoteHome, remoteReal, remoteF, logicalDir)
	sp.mu.Lock()
	sp.st.Settings.RouterMachine = machine
	sp.setRouterOn(machine, "")
	sp.mu.Unlock()
	sp.rsync.mu.Lock()
	sp.rsync.machine = machine
	sp.rsync.dir = logicalDir
	sp.rsync.mu.Unlock()

	paneLocal := remoteF.add("w1", routerLabel, routerName, "claude", physicalDir)
	remoteF.panes[paneLocal].sim = true
	paneFull := join(paneLocal, machine)

	// Boundary safety: a sibling user directory on the same node must not match.
	if sp.s.herdr.samePath(machine, siblingDir, logicalDir) {
		t.Fatalf("sibling path %q falsely matched %q", siblingDir, logicalDir)
	}
	rName, rKind, rSib := routerName, "claude", siblingDir
	if sp.s.herdr.isRouterAgent(Agent{PaneID: join("wSib:p1", machine), Name: &rName, Agent: &rKind, Cwd: &rSib}, routerName, machine, logicalDir) {
		t.Fatalf("isRouterAgent falsely matched sibling path %q", siblingDir)
	}

	live, ok := sp.liveAgents(t.Context())
	if !ok {
		t.Fatal("liveAgents failed")
	}
	if live[routerName].Pane != paneFull {
		t.Fatalf("remote liveAgents Router pane = %q, want %q", live[routerName].Pane, paneFull)
	}
	if got := sp.routerPane(t.Context()); got != paneFull {
		t.Fatalf("remote routerPane() = %q, want %q", got, paneFull)
	}

	// ensureRouter must keep the running remote Router instead of launching collie-2.
	launchRouter(t, sp)
	if n := remoteF.count("workspace.create"); n != 0 {
		t.Fatalf("ensureRouter launched %d duplicate remote Routers", n)
	}

	// Deliver queued trigger to remote symlinked Router.
	tr := newQueuedRouterTrigger("t2", "hello remote symlink node")
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tr)
	sp.mu.Unlock()

	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr})

	remoteF.mu.Lock()
	said := append([]string(nil), remoteF.panes[paneLocal].said...)
	remoteF.mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], "hello remote symlink node") {
		t.Fatalf("remote Router pane received %v, want delivered prompt", said)
	}

	// Cold switch to the same remote symlinked machine must succeed despite
	// workspace.create receiving logicalDir and herdr reporting physicalDir.
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	const gen = 9
	target := routerTargetRef{SlotID: "backup", Kind: "claude", Machine: machine, Model: "backup-model", Effort: "high"}
	sp.mu.Lock()
	sp.routerFallback = routerFallbackRuntime{
		HubInstanceID: "cafebabe",
		SwitchGen:     gen,
		Phase:         fallbackSwitching,
		Intent: &routerSwitchIntent{
			Gen:             gen,
			State:           coldSwitchPlanned,
			Target:          target,
			TargetActive:    true,
			TargetSlotID:    target.SlotID,
			OldPane:         paneFull,
			LaunchStartedAt: now.Add(-2 * coldSwitchLaunchGrace),
		},
		PendingTail: &coldSwitchTailRef{Gen: gen, CreatedAt: now},
	}
	sp.mu.Unlock()
	saveColdRouterTest(t, sp)

	if err := coldRouterPass(t, sp); err != nil {
		t.Fatalf("remote symlink cold switch failed: %v", err)
	}
	sp.mu.Lock()
	intent := sp.routerFallback.Intent
	sp.mu.Unlock()
	if intent == nil || intent.State != coldSwitchAwaitingReceipt || intent.NewPane == "" {
		t.Fatalf("remote cold switch intent = %+v, want awaiting_receipt with NewPane", intent)
	}
	if _, ok := sp.liveAgents(t.Context()); !ok {
		t.Fatal("liveAgents after cold switch failed")
	}
	if got := sp.routerPane(t.Context()); got != intent.NewPane {
		t.Fatalf("routerPane after cold switch = %q, want %q", got, intent.NewPane)
	}
}

func TestRouterMissingPaneDeliveryWarningDeduplicated(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	tr1 := newQueuedRouterTrigger("t10", "first queued message")
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tr1)
	sp.mu.Unlock()

	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr1})
	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr1})

	if got := strings.Count(buf.String(), "router delivery skipped:"); got != 1 {
		t.Fatalf("missing-pane warning count = %d, want 1; log:\n%s", got, buf.String())
	}

	// Bring Router pane online so delivery succeeds and clears the dedup key.
	pane := f.add("w1", routerLabel, routerName, "claude", sp.routerCwd(""))
	f.panes[pane].sim = true
	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr1})

	// Remove the pane again: a new missing-pane event should warn once more.
	f.mu.Lock()
	delete(f.panes, pane)
	delete(f.ws, "w1")
	f.mu.Unlock()
	if _, _, err := sp.s.herdr.AgentsListed(t.Context()); err != nil {
		t.Fatalf("AgentsListed: %v", err)
	}

	tr2 := newQueuedRouterTrigger("t11", "second queued message")
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tr2)
	sp.mu.Unlock()

	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr2})
	sp.deliverWithoutCompact(t.Context(), routerName, []*Trigger{tr2})

	if got := strings.Count(buf.String(), "router delivery skipped:"); got != 2 {
		t.Fatalf("missing-pane warning count after recovery = %d, want 2; log:\n%s", got, buf.String())
	}
}

func TestRemoteSymlinkRouterStateTitleAndEndedTranscriptRole(t *testing.T) {
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-box"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		logicalDir  = "/home/testuser/.duomu/router"
		physicalDir = "/data/home/testuser/.duomu/router"
	)

	attachFakeRemoteMachine(t, sp, machine, remoteHome, remoteReal, remoteF, logicalDir)
	sp.mu.Lock()
	sp.setRouterOn(machine, "")
	sp.mu.Unlock()
	sp.rsync.mu.Lock()
	sp.rsync.machine = machine
	sp.rsync.dir = logicalDir
	sp.rsync.mu.Unlock()

	// Plain shell (non-agent) opened in remote Router's physical cwd should still
	// have its private title masked to "Duomu" in shared state (server_state.go:240).
	shellLocal := remoteF.add("wShell", routerLabel, "", "", physicalDir)
	remoteF.panes[shellLocal].title = "private remote shell title"

	st := sp.s.state(context.Background())
	if !st.OK || len(st.Shells) != 1 {
		t.Fatalf("state shells = %+v, want 1 shell", st.Shells)
	}
	if st.Shells[0].Title != "Duomu" || st.Shells[0].Topic != "" {
		t.Fatalf("remote Router shell title = %q topic = %q, want Duomu / empty", st.Shells[0].Title, st.Shells[0].Topic)
	}

	// Legacy ended record on remote symlinked node (IsRouter == nil, spare name)
	// must be classified as endedTranscriptRouter (history.go:195).
	history.Lock()
	prevHistory := history.list
	prevLoaded := history.loaded
	history.list = []*Ended{{
		Kind:    "claude",
		Machine: machine,
		Name:    "collie-2",
		Cwd:     physicalDir,
		Session: "sess-remote-router",
		Ended:   time.Now(),
	}}
	history.loaded = true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list = prevHistory
		history.loaded = prevLoaded
		history.Unlock()
	})

	if role := sp.s.endedTranscriptRole("claude", "sess-remote-router", machine); role != endedTranscriptRouter {
		t.Fatalf("endedTranscriptRole = %q, want %q", role, endedTranscriptRouter)
	}
}

func TestWorktreeHubSymlinkPathMatching(t *testing.T) {
	linkHome, realHome := newSymlinkHomeFixture(t)
	localF := newFakeHerdr(t)
	remoteF := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localF)

	const (
		machine     = "node-box"
		remoteHome  = "/home/testuser"
		remoteReal  = "/data/home/testuser"
		remoteLogWT = "/home/testuser/repo-wt"
		remotePhyWT = "/data/home/testuser/repo-wt"
	)

	attachFakeRemoteMachine(t, sp, machine, remoteHome, remoteReal, remoteF, "/home/testuser/.duomu/router")

	localLogWT := filepath.Join(linkHome, "local-wt")
	localPhyWT := filepath.Join(realHome, "local-wt")
	if err := os.MkdirAll(localPhyWT, 0o700); err != nil {
		t.Fatal(err)
	}
	sp.s.herdr.mu.Lock()
	sp.s.herdr.local.Home = linkHome
	sp.s.herdr.local.RealHome = realHome
	sp.s.herdr.mu.Unlock()

	sp.mu.Lock()
	defer sp.mu.Unlock()

	now := time.Now()
	sp.registerManagedWorktreeLocked(&ManagedWorktree{
		Machine:     machine,
		Repo:        "/home/testuser/repo",
		Path:        remoteLogWT,
		Managed:     true,
		ReclaimedAt: now,
	})
	if err := sp.checkResumeWorktreeAvailableLocked(machine, remotePhyWT); err == nil {
		t.Fatalf("checkResumeWorktreeAvailableLocked missed remote symlinked reclaimed worktree")
	}

	sp.worktreeReclaiming = map[string]bool{worktreeKey(machine, remoteLogWT): true}
	if !sp.isWorktreeReclaimingLocked(machine, remotePhyWT) {
		t.Fatalf("isWorktreeReclaimingLocked missed remote physical path for logical worktree")
	}

	sp.st.TaskFollowups = map[string]*TaskFollowup{
		"tasks/remote.md": {
			Path:      "tasks/remote.md",
			Worktrees: []TaskWorktree{{Machine: machine, Path: remoteLogWT, Managed: true}},
		},
		"tasks/local.md": {
			Path:      "tasks/local.md",
			Worktrees: []TaskWorktree{{Machine: "", Path: localLogWT, Managed: true}},
		},
	}
	if got := sp.openTaskForWorktreeLocked(machine, remotePhyWT, "", time.Time{}); got != "tasks/remote.md" {
		t.Fatalf("openTaskForWorktreeLocked(remote) = %q, want tasks/remote.md", got)
	}
	if got := sp.openTaskForWorktreeLocked("", localPhyWT, "", time.Time{}); got != "tasks/local.md" {
		t.Fatalf("openTaskForWorktreeLocked(local) = %q, want tasks/local.md", got)
	}

	sp.st.Workers = map[string]*Worker{
		"w-remote": {Name: "w-remote", Machine: machine, Cwd: remoteLogWT + "/sub", Status: "working"},
		"w-local":  {Name: "w-local", Machine: "", Cwd: filepath.Join(localLogWT, "sub"), Status: "working"},
	}
	if got := sp.activeWorkerForWorktreeLocked(machine, remotePhyWT); got == nil || got.Name != "w-remote" {
		t.Fatalf("activeWorkerForWorktreeLocked(remote) = %v, want w-remote", got)
	}
	if got := sp.activeWorkerForWorktreeLocked("", localPhyWT); got == nil || got.Name != "w-local" {
		t.Fatalf("activeWorkerForWorktreeLocked(local) = %v, want w-local", got)
	}
}

func TestIsRouterSessionDirLegacySymlinkHome(t *testing.T) {
	linkHome, realHome := newSymlinkHomeFixture(t)
	s := &Server{
		home:  linkHome,
		herdr: newHerdr("", "test", linkHome),
	}
	s.setSuper(&Super{s: s, dir: filepath.Join(linkHome, ".duomu")})

	// Even when ~/.collie/router no longer exists on disk, a historical session
	// recorded under the physical path /real-home/.collie/router must still be
	// recognized as a Router session dir (search_session_node.go:414).
	legacyPhysical := filepath.Join(realHome, ".collie", "router")
	if !s.isRouterSessionDir(legacyPhysical) {
		t.Fatalf("isRouterSessionDir(%q) = false, want true", legacyPhysical)
	}
}

func TestUniqueAgyTranscriptAcrossSymlinkedWorkspace(t *testing.T) {
	linkHome, realHome := newSymlinkHomeFixture(t)
	projReal := filepath.Join(realHome, "proj")
	projLink := filepath.Join(linkHome, "proj")
	if err := os.MkdirAll(projReal, 0o700); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	const convID = "11111111-2222-3333-4444-555555555555"
	transcriptPath := filepath.Join(root, "brain", convID, agyTranscriptRelPath)
	if err := os.MkdirAll(filepath.Dir(transcriptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcriptPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	since := time.Now().Add(-time.Minute)
	// Index recorded logical path; herdr reports physical path.
	if got := uniqueAgyTranscript(root, projReal, since, map[string][]string{convID: {projLink}}, nil); got != transcriptPath {
		t.Fatalf("uniqueAgyTranscript(physical cwd, logical index) = %q, want %q", got, transcriptPath)
	}
	// Index recorded physical path; herdr reports logical path.
	if got := uniqueAgyTranscript(root, projLink, since, map[string][]string{convID: {projReal}}, nil); got != transcriptPath {
		t.Fatalf("uniqueAgyTranscript(logical cwd, physical index) = %q, want %q", got, transcriptPath)
	}
}
