package duomu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestTaggedProcsOnlyThisWorkersPane(t *testing.T) {
	tags := func(instance, pane string) map[string]string {
		return map[string]string{workerInstanceEnv: instance, "HERDR_PANE_ID": pane}
	}
	ps := map[int]*proc{
		1: {pid: 1}, 10: {pid: 10, ppid: 1}, 11: {pid: 11, ppid: 10},
		20: {pid: 20, ppid: 1}, 21: {pid: 21, ppid: 1}, 22: {pid: 22, ppid: 1},
		23: {pid: 23, ppid: 1}, 24: {pid: 24, ppid: 1},
	}
	env := map[int]map[string]string{
		10: tags("inst-a", "w1:p1"),       // an ancestor of the caller
		11: tags("inst-a", "w1:p1"),       // the caller itself
		20: tags("inst-a", "w1:p1"),       // the orphan
		21: tags("inst-b", "w1:p1"),       // another worker in a reused pane ID
		22: tags("inst-a", "w9:p1"),       // the same worker resumed in a new pane
		23: {"HERDR_PANE_ID": "w1:p1"},    // a human terminal with that pane ID
		24: tags("inst-a", "w1:p1-extra"), // a pane ID that only shares a prefix
	}
	got := taggedProcs(ps, 11, "w1:p1", "inst-a", func(pid int) map[string]string { return env[pid] })
	if !slices.Equal(got, []int{20}) {
		t.Fatalf("tagged = %v, want [20]", got)
	}
}

// standInIgnoreTerm makes the test binary's stand-in ignore SIGTERM.
const standInIgnoreTerm = "ignore-term"

// startTagged starts a stand-in in a session of its own, tagged like a
// worker's tool process; done is closed once it has exited.
func startTagged(t *testing.T, standIn, instance string) (*exec.Cmd, chan struct{}) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no process environment here")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = []string{"COLLIE_STAND_IN=" + standIn, workerInstanceEnv + "=" + instance, "HERDR_PANE_ID=w1:p1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	for i := 0; i < 100 && procEnv(cmd.Process.Pid)[workerInstanceEnv] != instance; i++ {
		time.Sleep(20 * time.Millisecond) // until it has exec'd with its tags
	}
	return cmd, done
}

func uniqueInstance(t *testing.T) string {
	return "reap-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + time.Now().Format("150405.000000")
}

func exited(t *testing.T, done chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s is still running", what)
	}
}

func shortOrphanGrace(t *testing.T) {
	prev := orphanGrace
	orphanGrace = 300 * time.Millisecond
	t.Cleanup(func() { orphanGrace = prev })
}

// A real process left by a killed agent: its own session, the worker's tags.
func TestReapPaneProcessesEndsOnlyTaggedProcesses(t *testing.T) {
	instance := uniqueInstance(t)
	_, orphanDone := startTagged(t, "1", instance)
	_, otherDone := startTagged(t, "1", instance+"-other")

	n, err := reapPaneProcesses(context.Background(), "w1:p1", instance)
	if err != nil || n != 1 {
		t.Fatalf("reaped %d, %v; want 1", n, err)
	}
	exited(t, orphanDone, "the tagged orphan")
	select {
	case <-otherDone:
		t.Fatal("another worker's process was ended")
	case <-time.After(200 * time.Millisecond):
	}
	if n, err := reapPaneProcesses(context.Background(), "w1:p1", "no-such-instance"); err != nil || n != 0 {
		t.Fatalf("an unknown instance reaped %d, %v", n, err)
	}
}

// A leftover that ignores SIGTERM is killed after the grace period, even when
// the pane was closed by a caller already out of time.
func TestReapWorkerOrphansKillsWhatIgnoresTermAfterCallerTimesOut(t *testing.T) {
	shortOrphanGrace(t)
	testReaper.use(t, reapPaneProcesses)
	instance := uniqueInstance(t)
	_, done := startTagged(t, standInIgnoreTerm, instance)

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the closing caller has no time left
	sp.s.herdr.reapWorkerOrphans(ctx, "w1:p1", instance)
	sp.s.herdr.orphanReaps.Wait()
	exited(t, done, "the leftover that ignores SIGTERM")
}

// testReaper is the local reaper of every test. A reap may outlive the test
// that closed the pane, so the next test must not write reapLocalOrphans itself.
var testReaper orphanReaper

type orphanReaper struct {
	mu   sync.Mutex
	reap func(ctx context.Context, pane, instance string) (int, error) // nil finds nothing
}

func (r *orphanReaper) reapLocal(ctx context.Context, pane, instance string) (int, error) {
	r.mu.Lock()
	reap := r.reap
	r.mu.Unlock()
	if reap == nil {
		return 0, nil
	}
	return reap(ctx, pane, instance)
}

func (r *orphanReaper) use(t *testing.T, reap func(ctx context.Context, pane, instance string) (int, error)) {
	set := func(f func(context.Context, string, string) (int, error)) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reap = f
	}
	set(reap)
	t.Cleanup(func() { set(nil) })
}

type orphanCall struct{ pane, instance string }

// recordLocalReaps replaces the local reaper; the returned func lists its
// calls once every background reap of h has finished.
func recordLocalReaps(t *testing.T, h *Herdr) func() []orphanCall {
	t.Helper()
	var mu sync.Mutex
	var calls []orphanCall
	testReaper.use(t, func(_ context.Context, pane, instance string) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, orphanCall{pane, instance})
		return 1, nil
	})
	return func() []orphanCall {
		h.orphanReaps.Wait()
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func TestCloseWorkerPaneEndsItsLeftovers(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	calls := recordLocalReaps(t, sp.s.herdr)
	w := killedWorkerPane(t, f, sp, "closed-job")
	w.InstanceID = "inst-closed"
	pane := w.PaneID
	if err := sp.s.herdr.closeWorkerPane(context.Background(), pane, w.Name, w.InstanceID); err != nil {
		t.Fatal(err)
	}
	if got := calls(); f.panes[pane] != nil || !slices.Equal(got, []orphanCall{{pane, "inst-closed"}}) {
		t.Fatalf("pane left %v, reaps %v", f.panes[pane] != nil, got)
	}
	// Without an instance ID nothing is tagged, so nothing is reaped.
	other := killedWorkerPane(t, f, sp, "old-job")
	if err := sp.s.herdr.closeWorkerPane(context.Background(), other.PaneID, other.Name, ""); err != nil {
		t.Fatal(err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("reaped without an instance: %v", got)
	}
}

// The killed-agent path end to end: failed, its shell closed, its leftovers ended.
func TestKilledAgentCleanupEndsItsLeftovers(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	calls := recordLocalReaps(t, sp.s.herdr)
	w := killedWorkerPane(t, f, sp, "killed-tools")
	w.InstanceID = "inst-killed"
	pane := w.PaneID
	now := time.Now()
	if !sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: pane, since: now.Add(-time.Minute)}, now) {
		t.Fatalf("expected the worker failed: %+v", w)
	}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if got := calls(); f.panes[pane] != nil || !slices.Equal(got, []orphanCall{{pane, "inst-killed"}}) {
		t.Fatalf("pane left %v, reaps %v", f.panes[pane] != nil, got)
	}
}

func TestRemoteWorkerLeftoversEndOnTheirNode(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	var mu sync.Mutex
	var got struct{ Pane, Instance string }
	var path string
	status := http.StatusOK
	sp.s.herdr.attach(&Machine{ID: "box", Name: "box", Online: true, client: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			path = r.Method + " " + r.URL.Path
			b, _ := io.ReadAll(r.Body)
			json.Unmarshal(b, &got)
			rec := httptest.NewRecorder()
			if status != http.StatusOK {
				rec.WriteHeader(status)
			} else {
				writeJSON(rec, http.StatusOK, map[string]any{"ended": 2})
			}
			return rec.Result(), nil
		}),
	}})
	calls := recordLocalReaps(t, sp.s.herdr)
	sp.s.herdr.reapWorkerOrphans(context.Background(), "w5:p1@box", "inst-remote")
	local := calls()
	mu.Lock()
	if path != "POST "+workerOrphansPath || got.Pane != "w5:p1" || got.Instance != "inst-remote" || len(local) != 0 {
		t.Fatalf("path %q body %+v local %v", path, got, local)
	}
	// An older node without the route: nothing else happens.
	status, path = http.StatusNotFound, ""
	mu.Unlock()
	sp.s.herdr.reapWorkerOrphans(context.Background(), "w6:p1@box", "inst-remote")
	local = calls()
	mu.Lock()
	defer mu.Unlock()
	if path == "" || len(local) != 0 {
		t.Fatalf("expected one quiet request to the old node, path %q", path)
	}
}

func TestWorkerOrphansRouteNeedsPaneAndInstance(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	calls := recordLocalReaps(t, sp.s.herdr)
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		sp.s.NodeRoutes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, workerOrphansPath, strings.NewReader(body)))
		return rec
	}
	if rec := post(`{"pane":"w1:p1"}`); rec.Code != http.StatusBadRequest || len(calls()) != 0 {
		t.Fatalf("missing instance: %d %v", rec.Code, calls())
	}
	rec := post(`{"pane":"w1:p1","instance":"inst-x"}`)
	if got := calls(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ended":1`) || !slices.Equal(got, []orphanCall{{"w1:p1", "inst-x"}}) {
		t.Fatalf("got %d %s %v", rec.Code, rec.Body.String(), got)
	}
}

// Only a hub reaches the route, through its node's tunnel: the routes a hub
// also serves to browsers do not have it.
func TestWorkerOrphansRouteIsNodeOnly(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	calls := recordLocalReaps(t, sp.s.herdr)
	mux := http.NewServeMux()
	sp.s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return h })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, workerOrphansPath, strings.NewReader(`{"pane":"w1:p1","instance":"inst-x"}`)))
	if rec.Code == http.StatusOK || len(calls()) != 0 {
		t.Fatalf("the shared machine routes serve %s: %d %v", workerOrphansPath, rec.Code, calls())
	}
}
