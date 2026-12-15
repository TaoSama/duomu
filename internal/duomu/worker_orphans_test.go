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

// A real process left by a killed agent: its own session, the worker's tags.
func TestReapPaneProcessesEndsOnlyTaggedProcesses(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no process environment here")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	instance := "reap-test-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + time.Now().Format("150405.000000")
	start := func(inst string) (*exec.Cmd, chan struct{}) {
		cmd := exec.Command(self)
		cmd.Env = []string{"COLLIE_STAND_IN=1", workerInstanceEnv + "=" + inst, "HERDR_PANE_ID=w1:p1"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{}) // closed once the process has been waited for
		go func() { cmd.Wait(); close(done) }()
		t.Cleanup(func() { cmd.Process.Kill(); <-done })
		return cmd, done
	}
	orphan, orphanDone := start(instance)
	other, otherDone := start(instance + "-other")
	for i := 0; i < 100; i++ { // until both have exec'd with their tags
		if procEnv(orphan.Process.Pid)[workerInstanceEnv] == instance && procEnv(other.Process.Pid)[workerInstanceEnv] != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	n, err := reapPaneProcesses(context.Background(), "w1:p1", instance)
	if err != nil || n != 1 {
		t.Fatalf("reaped %d, %v; want 1", n, err)
	}
	select {
	case <-orphanDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the tagged orphan is still running")
	}
	select {
	case <-otherDone:
		t.Fatal("another worker's process was ended")
	case <-time.After(200 * time.Millisecond):
	}
	if n, err := reapPaneProcesses(context.Background(), "w1:p1", "no-such-instance"); err != nil || n != 0 {
		t.Fatalf("an unknown instance reaped %d, %v", n, err)
	}
}

type orphanCall struct{ pane, instance string }

func recordLocalReaps(t *testing.T) *[]orphanCall {
	t.Helper()
	var calls []orphanCall
	prev := reapLocalOrphans
	reapLocalOrphans = func(_ context.Context, pane, instance string) (int, error) {
		calls = append(calls, orphanCall{pane, instance})
		return 1, nil
	}
	t.Cleanup(func() { reapLocalOrphans = prev })
	return &calls
}

func TestCloseWorkerPaneEndsItsLeftovers(t *testing.T) {
	calls := recordLocalReaps(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := killedWorkerPane(t, f, sp, "closed-job")
	w.InstanceID = "inst-closed"
	pane := w.PaneID
	if err := sp.s.herdr.closeWorkerPane(context.Background(), pane, w.Name, w.InstanceID); err != nil {
		t.Fatal(err)
	}
	if f.panes[pane] != nil || !slices.Equal(*calls, []orphanCall{{pane, "inst-closed"}}) {
		t.Fatalf("pane left %v, reaps %v", f.panes[pane] != nil, *calls)
	}
	// Without an instance ID nothing is tagged, so nothing is reaped.
	other := killedWorkerPane(t, f, sp, "old-job")
	if err := sp.s.herdr.closeWorkerPane(context.Background(), other.PaneID, other.Name, ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("reaped without an instance: %v", *calls)
	}
}

// The killed-agent path end to end: failed, its shell closed, its leftovers ended.
func TestKilledAgentCleanupEndsItsLeftovers(t *testing.T) {
	calls := recordLocalReaps(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := killedWorkerPane(t, f, sp, "killed-tools")
	w.InstanceID = "inst-killed"
	pane := w.PaneID
	now := time.Now()
	if !sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: pane, since: now.Add(-time.Minute)}, now) {
		t.Fatalf("expected the worker failed: %+v", w)
	}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || !slices.Equal(*calls, []orphanCall{{pane, "inst-killed"}}) {
		t.Fatalf("pane left %v, reaps %v", f.panes[pane] != nil, *calls)
	}
}

func TestRemoteWorkerLeftoversEndOnTheirNode(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	var got struct{ Pane, Instance string }
	var path string
	status := http.StatusOK
	sp.s.herdr.attach(&Machine{ID: "box", Name: "box", Online: true, client: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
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
	calls := recordLocalReaps(t)
	sp.s.herdr.reapWorkerOrphans(context.Background(), "w5:p1@box", "inst-remote")
	if path != "POST "+workerOrphansPath || got.Pane != "w5:p1" || got.Instance != "inst-remote" || len(*calls) != 0 {
		t.Fatalf("path %q body %+v local %v", path, got, *calls)
	}
	// An older node without the route: nothing else happens.
	status, path = http.StatusNotFound, ""
	sp.s.herdr.reapWorkerOrphans(context.Background(), "w6:p1@box", "inst-remote")
	if path == "" || len(*calls) != 0 {
		t.Fatalf("expected one quiet request to the old node, path %q", path)
	}
}

func TestWorkerOrphansRouteNeedsPaneAndInstance(t *testing.T) {
	calls := recordLocalReaps(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		sp.s.endWorkerOrphans(rec, httptest.NewRequest(http.MethodPost, workerOrphansPath, strings.NewReader(body)))
		return rec
	}
	if rec := post(`{"pane":"w1:p1"}`); rec.Code != http.StatusBadRequest || len(*calls) != 0 {
		t.Fatalf("missing instance: %d %v", rec.Code, *calls)
	}
	rec := post(`{"pane":"w1:p1","instance":"inst-x"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ended":1`) || !slices.Equal(*calls, []orphanCall{{"w1:p1", "inst-x"}}) {
		t.Fatalf("got %d %s %v", rec.Code, rec.Body.String(), *calls)
	}
}
