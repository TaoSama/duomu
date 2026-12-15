package duomu

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteWorkerStopRequiresConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		status     int
	}{
		{"offline", "claude", http.StatusConflict},
		{"close rejected", "claude", http.StatusConflict},
		{"probe timed out", "codex", http.StatusConflict},
		{"daemon interrupt rejected", "codex", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := newFakeHerdr(t)
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			node := &Machine{ID: "test-node", Online: tc.name != "offline", conn: &herdrConn{dial: remote.dial}}
			interruptThreads := make(chan string, 2)
			var rejectInterrupt atomic.Bool
			rejectInterrupt.Store(tc.name == "daemon interrupt rejected")
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Thread string }
				if !decode(w, r, &body) {
					return
				}
				if rejectInterrupt.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				interruptThreads <- body.Thread
				w.WriteHeader(http.StatusOK)
			}))
			defer api.Close()
			node.client = &http.Client{Transport: rewriteHost{strings.TrimPrefix(api.URL, "http://")}}
			sp.s.herdr.attach(node)
			if tc.name == "close rejected" {
				remote.closeError = &HerdrError{Code: "close_failed", Message: "fixture close rejected"}
			}
			if tc.name == "probe timed out" {
				remote.agentGetError = &HerdrError{Code: "timeout", Message: "fixture probe timed out"}
			}
			localPane := remote.add("test-workspace", "fixture", "w1", tc.kind, sp.s.home)
			fixtureSession := "fixture-session"
			remote.panes[localPane].screen = workerIdleScreen(tc.kind)
			if tc.kind == "codex" {
				fixtureSession = "12345678-1234-1234-1234-123456789abc"
				remote.panes[localPane].sessionPath = true
				remote.panes[localPane].log = "/test/rollout-2026-12-05-" + fixtureSession + ".jsonl"
			}
			pane, workspace := join(localPane, node.ID), join("test-workspace", node.ID)
			worker := &Worker{Name: "w1", Kind: tc.kind, Thread: mainThread, Machine: node.ID, Status: "idle",
				Session: fixtureSession, PaneID: pane, WorkspaceID: workspace}
			sp.st.Workers[worker.Name] = worker
			th := sp.threadLocked(mainThread)
			th.Subscribers = []string{worker.Name}
			sp.changed()
			sp.flush()

			stop := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", "/api/super/stop", strings.NewReader(`{"worker":"w1"}`))
				rec := httptest.NewRecorder()
				sp.s.superStop(rec, req)
				return rec
			}
			if got := stop(); got.Code != tc.status {
				t.Errorf("stop status = %d, want %d: %s", got.Code, tc.status, got.Body)
			}
			saved, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range []*Worker{worker, saved.Workers[worker.Name]} {
				if w.Stopped || w.Ended || !w.EndedAt.IsZero() || w.Status != "idle" || w.PaneID != pane || w.WorkspaceID != workspace {
					t.Errorf("unconfirmed stop changed the worker: %+v", w)
				}
			}
			remote.mu.Lock()
			alive := remote.panes[localPane] != nil
			remote.closeError, remote.agentGetError = nil, nil
			remote.mu.Unlock()
			if !alive || !slices.Contains(th.Subscribers, worker.Name) || strings.Contains(chatEvents(sp), "w1 已停止") {
				t.Fatal("unconfirmed stop closed the pane, removed the subscription, or announced success")
			}

			sp.s.herdr.mu.Lock()
			node.Online = true
			sp.s.herdr.mu.Unlock()
			rejectInterrupt.Store(false)
			if got := stop(); got.Code != http.StatusOK {
				t.Fatalf("retry status = %d: %s", got.Code, got.Body)
			}
			remote.mu.Lock()
			alive = remote.panes[localPane] != nil
			remote.mu.Unlock()
			if alive || !worker.Stopped || !worker.Ended || worker.EndedAt.IsZero() || worker.WorkspaceID != "" || worker.PaneID != "" ||
				slices.Contains(th.Subscribers, worker.Name) || strings.Count(chatEvents(sp), "w1 已停止") != 1 {
				t.Fatalf("confirmed retry did not finish the stop: %+v", worker)
			}
			if tc.kind == "codex" {
				select {
				case thread := <-interruptThreads:
					if thread != fixtureSession {
						t.Fatalf("daemon interrupt got %q, want normalized session %q", thread, fixtureSession)
					}
				default:
					t.Fatal("stop did not interrupt the Codex daemon")
				}
			}
		})
	}
}

func TestWorkerStopInFlightPausesDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle",
		WorkspaceID: "test-workspace", Session: "fixture-session"}
	w.PaneID = f.add(w.WorkspaceID, "fixture", w.Name, w.Kind, sp.s.home)
	f.panes[w.PaneID].screen = workerIdleScreen(w.Kind)
	sp.st.Workers[w.Name] = w
	entered, release := make(chan struct{}), make(chan struct{})
	releasePane := sync.OnceFunc(func() { close(release) })
	defer releasePane()
	f.beforeClose = func() {
		close(entered)
		<-release
	}
	stopped := make(chan error, 1)
	go func() { stopped <- sp.s.stopWorker(t.Context(), w.Name) }()
	defer func() {
		releasePane()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not reach the fixture pane")
	}

	sp.mu.Lock()
	reportedStopped := w.Stopped || w.Ended || w.WorkspaceID == ""
	tr := sp.ingestLocked("system", mainThread, routerName, "queued during stop", "", w.Name, "")
	began := sp.beginDeliveryLocked(w.Name, w.PaneID, []*Trigger{tr}, false)
	sp.mu.Unlock()
	if reportedStopped || began {
		t.Errorf("pending stop published final status or allowed delivery: stopped=%t, delivered=%t", reportedStopped, began)
	}
	req := httptest.NewRequest("POST", "/api/super/stop", strings.NewReader(`{"worker":"w1"}`))
	rec := httptest.NewRecorder()
	sp.s.superStop(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("overlapping stop = %d, want 409: %s", rec.Code, rec.Body)
	}
}

func TestStoppedWorkerStaysStoppedAfterReload(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{
		Name: "w1", Kind: "claude", Thread: mainThread, Cwd: sp.s.home, Status: "idle",
		CreatedAt: time.Now().Add(-time.Hour), WorkspaceID: "w-old", Session: "original-session", ResumeAt: time.Now().Add(-time.Minute),
		Resumed: 2, RuntimeError: true, resumeSending: true,
	}
	w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, w.Cwd)
	f.panes[w.PaneID].screen = workerIdleScreen(w.Kind)
	sp.st.Workers[w.Name] = w
	th := sp.threadLocked(mainThread)
	th.Subscribers = []string{w.Name, "other"}
	single := sp.ingestLocked("system", mainThread, routerName, "old task", "", w.Name, "")
	shared := sp.ingestLocked("system", mainThread, routerName, "shared task", "", w.Name, "")
	shared.Targets = append(shared.Targets, "other")
	tracked := sp.ingestLocked("router", mainThread, routerName, "old tracked task", "", w.Name, "")
	tracked.Receipt = &deliveryReceipt{Target: w.Name}
	oldPane, oldWorkspace := w.PaneID, w.WorkspaceID

	stopFromBrowser := func(createdAt time.Time) *httptest.ResponseRecorder {
		body := `{"worker":"w1","created_at":"` + createdAt.Format(time.RFC3339Nano) + `"}`
		req := httptest.NewRequest("POST", "/api/super/stop", strings.NewReader(body))
		rec := httptest.NewRecorder()
		sp.s.superStop(rec, req)
		return rec
	}
	if rec := stopFromBrowser(w.CreatedAt.Add(-time.Minute)); rec.Code != http.StatusConflict {
		t.Fatalf("stop for an older generation = %d, want 409: %s", rec.Code, rec.Body)
	}
	if w.Stopped || f.count("pane.send_keys") != 0 || f.count("pane.close") != 0 {
		t.Fatal("stale browser request interrupted the current worker")
	}
	if rec := stopFromBrowser(w.CreatedAt); rec.Code != http.StatusOK {
		t.Fatalf("stop from browser = %d, want 200: %s", rec.Code, rec.Body)
	}
	endedAt := w.EndedAt
	if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
		t.Fatal(err)
	}
	if w.resumeSending {
		t.Fatal("stop left the automatic retry marked as sending")
	}
	if f.count("pane.send_keys") != 1 || f.count("pane.close") != 1 {
		t.Fatal("repeated stop interrupted or closed the pane again")
	}
	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.st = st
	w = st.Workers[w.Name]
	if endedAt.IsZero() || !w.EndedAt.Equal(endedAt) {
		t.Fatalf("repeated stop or reload changed the end time: got %v, want %v", w.EndedAt, endedAt)
	}
	if w.PaneID != "" || w.WorkspaceID != "" || w.Resumed != 0 || !w.ResumeAt.IsZero() || w.RuntimeError {
		t.Fatalf("stopped worker still has pane or retry state: %+v", w)
	}
	if got := st.Threads[mainThread].Subscribers; !slices.Equal(got, []string{"other"}) {
		t.Fatalf("subscribers after stop: %v", got)
	}
	if got := st.trigger(single.ID); got.Status != "ignored" || len(got.Targets) != 0 {
		t.Fatalf("queued task after stop: %+v", got)
	}
	if got := st.trigger(shared.ID); got.Status != "queued" || !slices.Equal(got.Targets, []string{"other"}) {
		t.Fatalf("shared task after stop: %+v", got)
	}
	if got := st.trigger(tracked.ID); got.Status != "failed" || len(got.Targets) != 0 || got.Receipt.State != "failed" || got.Receipt.RoutedBack {
		t.Fatalf("queued receipt after stop: %+v, receipt %+v", got, got.Receipt)
	}

	f.mu.Lock()
	restoredPane := f.add(oldWorkspace, w.Name, w.Name, w.Kind, w.Cwd)
	f.mu.Unlock()
	if restoredPane != oldPane {
		t.Fatalf("restored pane = %s, want %s", restoredPane, oldPane)
	}
	sp.tick(t.Context())
	if !w.Stopped || !w.Ended || w.Status != "gone" || w.PaneID != "" {
		t.Fatalf("restored pane brought the worker back: %+v", w)
	}
	if heard := routerHeard(sp); len(heard) != 0 {
		t.Fatalf("Router received a worker event after stop: %q", heard)
	}
	if events := chatEvents(sp); strings.Count(events, "w1 已停止") != 1 || strings.Contains(events, "回来了") {
		t.Fatalf("unexpected stop or recovery events: %s", events)
	}
}

func TestStoppedWorkerCanExplicitlyResume(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	alias := "collie-test-claude"
	old := &Worker{
		Name: "w1", Kind: "claude", Thread: mainThread, Cwd: sp.s.home, Status: "idle",
		WorkspaceID: "w-old", Session: "original-session", Alias: &alias,
	}
	old.PaneID = f.add(old.WorkspaceID, old.Name, old.Name, old.Kind, old.Cwd)
	f.panes[old.PaneID].screen = workerIdleScreen(old.Kind)
	sp.st.Workers[old.Name] = old
	sp.s.herdr.Remember(old.PaneID, old.Name)
	sp.s.aliases.put(old.Machine, aliasReport{Aliases: []LauncherAlias{{Name: alias, Kind: "claude"}}}, nil)
	f.onCreate = func(p *fakePane) {
		p.screen = "$"
		p.onKeys = func(keys []string) {
			if slices.Equal(keys, []string{"enter"}) && strings.HasPrefix(p.box, alias+" ") {
				p.kind = "claude"
			}
		}
	}
	if err := sp.s.stopWorker(t.Context(), old.Name); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/super/spawn", bytes.NewBufferString(`{"resume":"w1","task":"carry on"}`))
	rec := httptest.NewRecorder()
	sp.s.superSpawn(rec, req)
	if rec.Code != 202 {
		t.Fatalf("resume status = %d: %s", rec.Code, rec.Body.String())
	}
	w := sp.st.Workers[old.Name]
	if w == old || w.Stopped || w.Ended || w.Status != "idle" || w.Session != old.Session || w.StopSession != old.Session ||
		w.Machine != old.Machine || w.Cwd != old.Cwd || workerAlias(w) != alias || w.PaneID == "" {
		t.Fatalf("resumed worker: %+v", w)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.panes[w.PaneID]
	if p == nil || !strings.HasPrefix(p.box, alias+" --resume "+old.Session+" ") {
		t.Fatalf("resume did not launch original session through its alias: %+v", p)
	}
}

func TestStoppedWorkerDuringLaunchCanReuseName(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			creating, release := make(chan struct{}), make(chan struct{})
			releaseCreate := sync.OnceFunc(func() { close(release) })
			defer releaseCreate()
			f.onCreate = func(p *fakePane) {
				p.screen = workerIdleScreen(kind)
				if f.next == 1 {
					close(creating)
					<-release
				}
			}
			spec := SpawnSpec{Name: "w1", Kind: kind, Cwd: sp.s.home, Task: "first", Conv: "test:conversation"}
			if kind == "codex" {
				spec.Resume = "fixture-session"
			}
			w, started, err := sp.Spawn(spec)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-creating:
			case <-time.After(5 * time.Second):
				t.Fatal("first launch did not reach workspace.create")
			}
			if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
				t.Fatal(err)
			}
			if _, resumeErr := sp.resumeFrom(w.Name); resumeErr == nil {
				t.Fatal("resume was allowed before the stopped launch closed its pane")
			}
			releaseCreate()
			select {
			case err := <-started:
				if err == nil {
					t.Fatal("stopped launch reported success")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("stopped launch did not return")
			}
			if !w.Stopped || !w.Ended || w.PaneID != "" || w.WorkspaceID != "" || f.count("pane.close") != 1 {
				t.Fatalf("launch did not clean up after stop: %+v", w)
			}

			next, started, err := sp.Spawn(spec)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-started:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("same-name launch did not return")
			}
			if next.Name != w.Name || next.Stopped || next.PaneID == "" {
				t.Fatalf("replacement worker did not reuse its name: %+v", next)
			}
		})
	}
}

func TestStoppedWorkerCancelsInflightDeliveryOnRetry(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle", WorkspaceID: "w-old"}
	pane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	f.panes[pane].screen = workerIdleScreen(w.Kind)
	w.PaneID = pane
	sp.st.Workers[w.Name] = w
	sp.mu.Lock()
	pending := sp.ingestLocked("router", mainThread, routerName, "first message", "", w.Name, "")
	pending.Receipt = &deliveryReceipt{Target: w.Name}
	batch := []*Trigger{pending}
	began := sp.beginDeliveryLocked(w.Name, pane, batch, false)
	sp.mu.Unlock()
	if !began {
		t.Fatal("could not journal delivery")
	}
	if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
		t.Fatal(err)
	}
	if f.count("pane.close") != 1 {
		t.Fatal("stop did not reclaim the pane")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if pending.Status != "queued" || pending.Deliveries[w.Name].Pane != pane {
		t.Fatalf("stop discarded the in-flight journal: %+v", pending)
	}
	sp.finishDeliveryLocked(w.Name, batch, true, "")
	if pending.Status != "failed" || len(pending.Targets) != 0 || len(pending.Deliveries) != 0 ||
		pending.Receipt.State != "failed" || pending.Receipt.RoutedBack {
		t.Fatalf("stopped target became eligible for retry: %+v, receipt %+v", pending, pending.Receipt)
	}

	stale := sp.ingestLocked("system", mainThread, routerName, "stale batch", "", w.Name, "")
	if sp.beginDeliveryLocked(w.Name, pane, []*Trigger{stale}, false) {
		t.Fatal("stale batch began a new delivery to the stopped worker")
	}
}

func TestLegacyGoneWorkerRecoversRestoredPane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	const legacy = `{"name":"w1","kind":"claude","thread":"chat:main","status":"gone","ended":true,"pane_id":"w-old:p1","workspace_id":"w-old"}`
	if _, err := sp.db.Exec(`INSERT INTO workers(name,created_at,data) VALUES(?,?,?)`, "w1", time.Now().UnixMilli(), legacy); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp.st = st
	sp.st.Settings.Paused = true
	w := st.Workers["w1"]
	if w == nil || w.Stopped || !w.Ended {
		t.Fatalf("legacy worker loaded incorrectly: %+v", w)
	}
	pane := f.add(w.WorkspaceID, w.Name, w.Name, w.Kind, sp.s.home)
	if pane != w.PaneID {
		t.Fatalf("restored pane = %s, want %s", pane, w.PaneID)
	}
	sp.tick(t.Context())
	if w.Ended || w.Stopped || w.Status != "idle" || w.PaneID != pane {
		t.Fatalf("legacy worker did not recover: %+v", w)
	}
	heard := routerHeard(sp)
	if len(heard) != 1 || !strings.Contains(heard[0], "w1 is back") {
		t.Fatalf("Router did not receive one recovery event: %q", heard)
	}
}
