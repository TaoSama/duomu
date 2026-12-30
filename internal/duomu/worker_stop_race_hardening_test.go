package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func interceptHerdrDial(base func(context.Context) (net.Conn, error), hook func(method string, params map[string]any) error) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		client, proxy := net.Pipe()
		go func() {
			defer proxy.Close()
			br := bufio.NewReader(proxy)
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(line, &req) == nil && hook != nil {
				if err := hook(req.Method, req.Params); err != nil {
					return
				}
			}
			backend, err := base(ctx)
			if err != nil {
				return
			}
			defer backend.Close()
			if _, err := backend.Write(line); err != nil {
				return
			}
			_, _ = io.Copy(proxy, backend)
		}()
		return client, nil
	}
}

func TestStopWorkerDuringLaunchPreservesPublishedPaneWithDraft(t *testing.T) {
	t.Run("unsent draft in early-bound agent pane blocks stop and preserves pane", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)

		draftScreen := "────\n❯ unsent draft text\n────"
		if !workerHasDraft(draftScreen, "claude", "idle") {
			t.Fatal("test fixture screen did not trigger workerHasDraft")
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var enteredOnce sync.Once
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, params map[string]any) error {
			if method == "agent.start" {
				paneID, _ := params["pane_id"].(string)
				name, _ := params["name"].(string)
				kind, _ := params["kind"].(string)
				f.mu.Lock()
				if p := f.panes[paneID]; p != nil {
					p.name = name
					p.kind = kind
					p.status = "idle"
					p.screen = draftScreen
				}
				f.mu.Unlock()
				enteredOnce.Do(func() { close(entered) })
				<-release
			}
			return nil
		})

		noAlias := ""
		w, started, err := sp.Spawn(SpawnSpec{
			Name:  "draft-launch",
			Kind:  "claude",
			Cwd:   sp.s.home,
			Task:  "launch with draft",
			Alias: &noAlias,
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("launch did not reach agent.start")
		}

		stopErr := sp.s.stopWorker(t.Context(), w.Name)
		var he *HerdrError
		if !errors.As(stopErr, &he) || he.Code != "worker_pane_in_use" {
			t.Fatalf("stopWorker during launch with draft = %v, want worker_pane_in_use", stopErr)
		}

		sp.mu.Lock()
		stopped, pane, ws := w.Stopped, w.PaneID, w.WorkspaceID
		sp.mu.Unlock()
		if stopped || pane == "" || ws == "" {
			t.Fatalf("rejected stop dropped worker locator: stopped=%v pane=%q ws=%q", stopped, pane, ws)
		}

		close(release)
		select {
		case err := <-started:
			if err != nil {
				t.Fatalf("launch failed after draft-protected stop rejection: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("launch did not complete")
		}

		if f.count("pane.close") != 0 {
			t.Fatalf("pane.close count = %d, want 0", f.count("pane.close"))
		}
		f.mu.Lock()
		_, stillExists := f.panes[pane]
		f.mu.Unlock()
		if !stillExists {
			t.Fatalf("published pane %s was closed despite unsent draft", pane)
		}
	})

	t.Run("foreground process in early-bound shell blocks stop and preserves pane", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		alias := "collie-fg-claude"
		sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: alias, Kind: "claude"}}}, nil)

		entered := make(chan struct{})
		var enteredOnce sync.Once
		f.onCreate = func(p *fakePane) {
			p.status = "unknown"
			p.shellPID = 100
			p.foregroundPID = 200
			p.screen = "$"
			p.onKeys = func(keys []string) {
				enteredOnce.Do(func() { close(entered) })
			}
		}

		w, started, err := sp.Spawn(SpawnSpec{
			Name:  "fg-launch",
			Kind:  "claude",
			Cwd:   sp.s.home,
			Task:  "launch with foreground child",
			Alias: &alias,
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("launch did not reach alias polling")
		}

		stopErr := sp.s.stopWorker(t.Context(), w.Name)
		var he *HerdrError
		if !errors.As(stopErr, &he) || he.Code != "worker_pane_in_use" {
			t.Fatalf("stopWorker with foreground process = %v, want worker_pane_in_use", stopErr)
		}
		if f.count("pane.close") != 0 {
			t.Fatalf("pane.close count = %d, want 0", f.count("pane.close"))
		}
		sp.mu.Lock()
		pane, ws, stopped := w.PaneID, w.WorkspaceID, w.Stopped
		sp.cancelWorkerSpawnLocked(w)
		sp.mu.Unlock()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled launch goroutine did not exit")
		}
		if stopped || pane == "" || ws == "" {
			t.Fatalf("pane locator lost after rejected stop: stopped=%v pane=%q ws=%q", stopped, pane, ws)
		}
	})
}

func TestStaleTickSnapshotDoesNotOverwriteRespawnedWorker(t *testing.T) {
	f := newFakeHerdr(t)
	f.next = 1 // respawn creates wN2:p1 while old generation used wN1:p1
	f.ws["wN1"] = "reused"
	f.panes["wN1:p1"] = &fakePane{
		ws:     "wN1",
		name:   "reused",
		kind:   "claude",
		status: "idle",
		log:    filepath.Join(t.TempDir(), "fixture-old-session.jsonl"),
		screen: workerIdleScreen("claude"),
	}
	sp := newRouterTestSuper(t, f)
	f.ws["r"] = routerName
	f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}
	oldW := &Worker{
		Name:        "reused",
		Kind:        "claude",
		Thread:      mainThread,
		Cwd:         sp.s.home,
		Status:      "idle",
		PaneID:      "wN1:p1",
		WorkspaceID: "wN1",
		Session:     "fixture-old-session",
		CreatedAt:   time.Now().Add(-time.Minute),
	}
	sp.st.Workers[oldW.Name] = oldW

	// Capture the first tick's agent.list response after fakeHerdr replies
	// (without holding fakeHerdr.mu) so stopWorker + Spawn can run concurrently.
	listCaptured := make(chan struct{})
	releaseList := make(chan struct{})
	var listOnce sync.Once
	baseDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		client, proxy := net.Pipe()
		go func() {
			defer proxy.Close()
			br := bufio.NewReader(proxy)
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				Method string `json:"method"`
			}
			_ = json.Unmarshal(line, &req)
			backend, err := baseDial(ctx)
			if err != nil {
				return
			}
			defer backend.Close()
			if _, err := backend.Write(line); err != nil {
				return
			}
			resp, err := io.ReadAll(backend)
			if err != nil {
				return
			}
			if req.Method == "agent.list" {
				listOnce.Do(func() {
					close(listCaptured)
					<-releaseList
				})
			}
			_, _ = proxy.Write(resp)
		}()
		return client, nil
	}
	tickDone := make(chan struct{})
	go func() {
		sp.tick(context.Background())
		close(tickDone)
	}()

	select {
	case <-listCaptured:
	case <-time.After(5 * time.Second):
		t.Fatal("tick did not capture agent.list")
	}

	if err := sp.s.stopWorker(t.Context(), "reused"); err != nil {
		t.Fatalf("stopWorker: %v", err)
	}
	f.mu.Lock()
	f.onCreate = func(p *fakePane) {
		p.screen = workerIdleScreen("claude")
	}
	f.mu.Unlock()
	noAlias := ""
	newW, started, err := sp.Spawn(SpawnSpec{
		Name:  "reused",
		Kind:  "claude",
		Cwd:   sp.s.home,
		Task:  "new generation",
		Alias: &noAlias,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("respawn failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("respawn timed out")
	}
	sp.mu.Lock()
	wantPane := newW.PaneID
	sp.mu.Unlock()

	close(releaseList)
	<-tickDone

	sp.mu.Lock()
	cur := sp.st.Workers["reused"]
	gotPane, gotSession, gotEnded := cur.PaneID, cur.Session, cur.Ended
	sp.mu.Unlock()
	if cur != newW || gotEnded || gotPane != wantPane || gotSession == "fixture-old-session" {
		t.Fatalf("stale tick overwrote respawned worker: same=%v ended=%v pane=%q (want %q) session=%q",
			cur == newW, gotEnded, gotPane, wantPane, gotSession)
	}
}

func TestDetachedCodexStopSkipsInterruptWhenSupersededDuringProbe(t *testing.T) {
	var interrupts atomic.Int32
	nodeMux := http.NewServeMux()
	nodeMux.HandleFunc("POST /api/codex/interrupt", func(w http.ResponseWriter, r *http.Request) {
		interrupts.Add(1)
		w.WriteHeader(http.StatusOK)
	})

	remote := newFakeHerdr(t)
	h, m := remoteNode(t, remote, nodeMux, true)
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	oldW := &Worker{
		Name:        "cx-detached",
		Kind:        "codex",
		Machine:     m.ID,
		Thread:      mainThread,
		Status:      "idle",
		PaneID:      join("w2:p1", m.ID),
		WorkspaceID: join("w1", m.ID),
		Session:     "codex-shared-thread",
		CreatedAt:   time.Now().Add(-time.Minute),
	}
	sp.st.Workers[oldW.Name] = oldW

	// Replace the worker generation while pane.get probes the detached pane.
	m.conn.dial = interceptHerdrDial(remote.dial, func(method string, _ map[string]any) error {
		if method == "pane.get" {
			sp.mu.Lock()
			if sp.st.Workers[oldW.Name] == oldW {
				sp.st.Workers[oldW.Name] = &Worker{
					Name:        oldW.Name,
					Kind:        "codex",
					Machine:     m.ID,
					Thread:      mainThread,
					Status:      "working",
					PaneID:      join("w3:p1", m.ID),
					WorkspaceID: join("w3", m.ID),
					Session:     "codex-shared-thread",
					CreatedAt:   time.Now(),
				}
			}
			sp.mu.Unlock()
		}
		return nil
	})

	if err := sp.s.stopWorker(t.Context(), oldW.Name); err != nil {
		t.Fatalf("stopWorker: %v", err)
	}
	if interrupts.Load() != 0 {
		t.Fatalf("superseded detached codex stop sent %d /api/codex/interrupt calls, want 0", interrupts.Load())
	}
}

func TestAliasLaunchNameConflictPreservesPublishedPaneWithDraft(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.ws["r"] = routerName
	f.panes["r:p1"] = &fakePane{ws: "r", name: routerName, kind: "claude", status: "working", cwd: sp.routerDir(), sim: true}

	draftScreen := "────\n❯ unsent draft text\n────"
	if !workerHasDraft(draftScreen, "claude", "idle") {
		t.Fatal("test fixture screen did not trigger workerHasDraft")
	}

	alias, ok := parseLauncher("cc-draft", "claude")
	if !ok {
		t.Fatal("parseLauncher failed")
	}
	sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)

	const workerName = "alias-conflict"
	f.onCreate = func(p *fakePane) {
		p.screen = "$ "
	}
	baseDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, params map[string]any) error {
		if method == "pane.send_text" {
			paneID, _ := params["pane_id"].(string)
			f.mu.Lock()
			if p := f.panes[paneID]; p != nil {
				p.kind = "claude"
				p.status = "idle"
				p.screen = draftScreen
			}
			// Another pane takes the target name before agent.rename runs.
			if f.panes["wOther:p1"] == nil {
				f.ws["wOther"] = "other"
				f.panes["wOther:p1"] = &fakePane{ws: "wOther", name: workerName, kind: "claude", status: "idle"}
			}
			f.mu.Unlock()
		}
		return nil
	})

	aliasName := alias.Name
	w, started, err := sp.Spawn(SpawnSpec{
		Name:  workerName,
		Kind:  "claude",
		Cwd:   sp.s.home,
		Task:  "alias task",
		Alias: &aliasName,
	})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	select {
	case err := <-started:
		if err == nil || !nameTaken(err) {
			t.Fatalf("started err = %v, want agent_name_taken", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("alias spawn did not finish")
	}

	if f.count("pane.close") != 0 {
		t.Fatalf("published pane with draft was closed on name conflict: pane.close=%d", f.count("pane.close"))
	}
	sp.mu.Lock()
	gotPane, gotWS, gotStatus, gotEnded, gotPending := w.PaneID, w.WorkspaceID, w.Status, w.Ended, w.launchCleanupPending()
	sp.mu.Unlock()
	if gotPane == "" || gotWS == "" || gotStatus != "failed" || !gotEnded || gotPending {
		t.Fatalf("published pane locators lost on name conflict: pane=%q ws=%q status=%q ended=%v cleanupPending=%v",
			gotPane, gotWS, gotStatus, gotEnded, gotPending)
	}
	f.mu.Lock()
	preserved := f.panes[gotPane]
	f.mu.Unlock()
	if preserved == nil {
		t.Fatalf("published pane %q disappeared from herdr", gotPane)
	}

	// A subsequent tick must also keep the preserved pane open.
	sp.tick(t.Context())
	if f.count("pane.close") != 0 {
		t.Fatalf("subsequent tick closed preserved draft pane: pane.close=%d", f.count("pane.close"))
	}
}
