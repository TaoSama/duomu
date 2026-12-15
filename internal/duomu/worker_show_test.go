package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShowWorkerActivity(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	const session = "show-fixture"
	now := time.Now().Truncate(time.Minute)
	updated := now.Add(-2 * time.Minute)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(sp.dir, "claude"))
	dir := filepath.Join(claudeRoot(sp.dir), "projects", "test")
	must(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, session+".jsonl")
	const log = `{"type":"user","message":{"content":"Verify the release"}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[{"content":"Read the spec","status":"completed"},{"content":"Verify the release","status":"in_progress"},{"content":"Report the result","status":"pending"}]}}]}}
`
	must(t, os.WriteFile(path, []byte(log), 0o600))
	must(t, os.Chtimes(path, updated, updated))
	worker := &Worker{Name: "show-fixture", Kind: "claude", Session: session, Status: "working",
		CreatedAt: now.Add(-time.Hour), ReportAt: now.Add(-10 * time.Minute), LastReport: "Read the spec",
		Thread: mainThread, PaneID: "p1", Task: "Verify the release"}
	sp.st.Workers[worker.Name] = worker
	node := &Server{node: true, home: sp.dir}
	ts := httptest.NewServer(http.HandlerFunc(node.getTranscript))
	t.Cleanup(ts.Close)
	_, offset := updated.Zone()
	nodeZone := time.FixedZone("node", offset+2*60*60)
	remoteZone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, transcriptActivity{
			UpdatedAt: updated.In(nodeZone),
			Plan:      []planStep{{Text: "Read the spec", Status: "completed"}, {Text: "Verify the release", Status: "in_progress"}, {Text: "Report the result", Status: "pending"}},
		})
	}))
	t.Cleanup(remoteZone.Close)
	sp.s.herdr = &Herdr{remote: map[string]*Machine{
		"node":       {Online: true, client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(ts.URL, "http://")}}},
		"other-zone": {Online: true, client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteZone.URL, "http://")}}},
	}}

	for _, tc := range []struct {
		name, machine string
		last          time.Time
		progress      string
	}{
		{"local", "", updated, "1/3 steps complete · Verify the release"},
		{"remote", "node", updated, "1/3 steps complete · Verify the release"},
		{"remote timezone", "other-zone", updated, "1/3 steps complete · Verify the release"},
		{"offline", "missing-node", worker.ReportAt, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker.Machine = tc.machine
			rec := call("GET", "/api/super/show/"+worker.Name, nil)
			out := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(out, "last active: "+tc.last.Local().Format("01-02 15:04")) ||
				!strings.Contains(out, "last report ("+worker.ReportAt.Format("01-02 15:04")+"):\nRead the spec") ||
				!strings.Contains(out, "terminal: herdr pane read p1") {
				t.Fatal(out)
			}
			if got := strings.Contains(out, "progress: "); got != (tc.progress != "") ||
				got && !strings.Contains(out, "progress: "+tc.progress) {
				t.Fatal(out)
			}
		})
	}

	t.Run("canceled cold plan scan keeps activity", func(t *testing.T) {
		worker.Machine = ""
		must(t, os.WriteFile(path, []byte(log+longPlanTestTail(maxMessages)), 0o600))
		must(t, os.Chtimes(path, updated, updated))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got := sp.workerShowTranscript(ctx, *worker)
		if !got.UpdatedAt.Equal(updated) || len(got.Plan) != 0 {
			t.Fatalf("activity after canceled plan scan: %+v", got)
		}
	})
}

func TestShowCodexWorkerActivityWithoutSessionHook(t *testing.T) {
	_, nodeSuper, pane := simAgent(t)
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const prefix = "[collie] 1 new event #t7 · chat:main · sy"
	pane.kind, pane.title, pane.cwd = "codex", prefix+"...", cwd
	node := nodeSuper.s
	node.node = true
	ts := httptest.NewServer(node.NodeRoutes())
	t.Cleanup(ts.Close)

	sp, _, call := newPendingTestEnv(t)
	const machine, paneID = "codex-show-node", "wA:p1"
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machine)
		titles.Unlock()
	})
	sp.s.herdr = &Herdr{remote: map[string]*Machine{
		machine: {Online: true, client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(ts.URL, "http://")}}},
	}}
	// Prime the hub cache before the new session is indexed, then make it stale.
	sp.s.titlesFor(machine, t.Context())
	titles.Lock()
	titles.by[machine].at = time.Time{}
	titles.Unlock()
	path := writeCodexTitleFixture(t, home, cwd, "fresh-session", prefix+"stem · from co…")
	now := time.Now().Truncate(time.Minute)
	worker := &Worker{Name: "worker-1", Kind: "codex", Status: "working", CreatedAt: now.Add(-time.Hour),
		Thread: mainThread, PaneID: paneID + "@" + machine, Cwd: cwd}
	sp.st.Workers[worker.Name] = worker
	for _, updated := range []time.Time{now.Add(-2 * time.Minute), now.Add(-time.Minute)} {
		must(t, os.Chtimes(path, updated, updated))
		out := call("GET", "/api/super/show/"+worker.Name, nil)
		if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "last active: "+updated.Local().Format("01-02 15:04")) {
			t.Errorf("expected worker activity at %v, got %s", updated, out.Body)
		}
	}

	worker.Ended = true
	out := call("GET", "/api/super/show/"+worker.Name, nil)
	if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "last active: "+worker.CreatedAt.Local().Format("01-02 15:04")) {
		t.Fatalf("ended worker used a live pane's activity: %s", out.Body)
	}
}

func TestTickPersistsOnlyRuntimeCodexWorkerSession(t *testing.T) {
	_, sp, pane := simAgent(t)
	const paneID, name, session = "wA:p1", "worker-1", "actual-session"
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	const prefix = "[collie] 1 new event #t7 · chat:main · sy"
	pane.kind, pane.title, pane.cwd, pane.status = "codex", prefix+"...", cwd, "working"
	writeCodexTitleFixture(t, home, cwd, "title-candidate", prefix+"stem · from co…")
	sp.st.Workers[name] = &Worker{Name: name, Kind: "codex", Status: "working",
		Thread: mainThread, PaneID: paneID, Cwd: cwd}
	sp.tick(t.Context())
	if w := sp.st.Workers[name]; w.Session != "" || w.FirstSession != "" || w.SessionConfirmed {
		t.Fatalf("title candidate became a worker binding: %+v", w)
	}

	pane.log = filepath.Join(home, session+".jsonl")
	sp.tick(t.Context())
	sp.flush()

	saved, err := loadState(sp.db)
	must(t, err)
	if w := saved.Workers[name]; w == nil || w.Session != session || w.FirstSession != session || !w.SessionConfirmed {
		t.Fatalf("runtime session was not persisted: %+v", w)
	}
}
