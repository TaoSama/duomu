package duomu

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouterReadOnlyWrites(t *testing.T) {
	s, sp := newTestSessionSearchServer(t)
	t.Cleanup(sp.releaseHubLiveLock)
	s.ha = newHAManager(s, sp.db, sp.dir, HAOptions{PeerToken: "synthetic"})
	s.ha.routerStatus = HARouterStatus{ReadOnly: true, Error: "checkpoint missing"}
	dir := sp.routerDir()
	writeTestFile(t, dir, "ROUTER.md", []byte("manual"))
	writeTestFile(t, dir, "memory/notes/keep.md", []byte("old"))
	writeTestFile(t, dir, "memory/tasks/t.md", []byte("old"))
	writeTestFile(t, dir, "wb/demo/2020-01-01.md", []byte("old"))
	assertFile := func(name, want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != want {
			t.Errorf("%s changed: %q, %v", name, data, err)
		}
	}
	absent := func(name string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected %s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		handler http.HandlerFunc
		body    string
	}{
		{s.superSaveMemory, `{"path":"notes/new.md","text":"new"}`},
		{s.superDeleteMemory, `{"path":"notes/keep.md"}`},
	} {
		w := httptest.NewRecorder()
		tc.handler(w, httptest.NewRequest("POST", "/", strings.NewReader(tc.body)))
		if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("checkpoint missing")) {
			t.Errorf("memory write: %d %s", w.Code, w.Body)
		}
	}
	assertFile("memory/notes/keep.md", "old")
	absent("memory/notes/new.md")
	sp.writeMessages()
	sp.refreshTaskIndex()
	absent("memory/messages.md")
	absent("memory/" + taskIndexPath)
	sp.ensureMemory()
	absent("memory/instructions.md")
	sp.routerReadsFresh()
	absent(routerReadFile)
	if _, err := sp.writeProjectNote("demo", "new"); err == nil {
		t.Error("project note allowed")
	}
	if err := sp.writeDreamInput(t.Context()); err == nil {
		t.Error("dream input allowed")
	}
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		if _, err := w.Write([]byte("new")); err != nil {
			t.Error(err)
		}
	}))
	defer feed.Close()
	if err := sp.wb.snapshot(t.Context(), webModule("demo", feed.URL+"/agent.md", wbShareKeep), now); err == nil || !strings.Contains(err.Error(), "checkpoint missing") {
		t.Errorf("snapshot: %v", err)
	}
	absent("wb/demo/2026-12-29.md")
	if err := sp.wb.prune(now); err == nil {
		t.Error("prune allowed")
	}
	assertFile("wb/demo/2020-01-01.md", "old")
	if err := sp.wb.purge("demo"); err == nil {
		t.Error("purge allowed")
	}
	if err := sp.wb.writeIndex(); err == nil {
		t.Error("workbench index allowed")
	}
	assertFile("wb/demo/2020-01-01.md", "old")
	absent("wb/index.md")
	s.ha.routerStatus.ReadOnly = false
	sp.ensureMemory()
	assertFile("memory/instructions.md", "# Instructions from the human\n")
}

func TestRouterReadOnlyLedger(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	s := sp.s
	s.token = "synthetic"
	s.auths = newAuth(sp.db, s.token)
	s.ha = newHAManager(s, sp.db, sp.dir, HAOptions{PeerToken: "synthetic"})
	s.ha.routerStatus = HARouterStatus{ReadOnly: true, Error: "checkpoint missing"}
	mux := http.NewServeMux()
	s.superRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	t.Setenv("DUOMU_HOME", sp.dir)
	t.Setenv("DUOMU_CALLER_TOKEN", s.token)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("local ledger edit reached a different Hub")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer other.Close()
	t.Setenv("DUOMU_HUB_URL", other.URL)
	writeTestFile(t, sp.dir, "addr", []byte(ts.URL))
	writeTestFile(t, sp.dir, "token", []byte(s.token))
	writeTestFile(t, sp.routerDir(), "ROUTER.md", []byte("manual"))
	t.Chdir(sp.routerDir())
	add := func() error { return cliLedgerAdd([]string{"--kind", "todo", "--re", "e1", "test"}) }
	if err := add(); err == nil || !strings.Contains(err.Error(), "checkpoint missing") {
		t.Errorf("read-only ledger add: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sp.routerDir(), "memory")); !os.IsNotExist(err) {
		t.Errorf("unexpected ledger dir: %v", err)
	}
	s.ha.mu.Lock()
	s.ha.routerStatus.ReadOnly = false
	s.ha.mu.Unlock()
	if err := add(); err != nil {
		t.Fatal(err)
	}
	l, err := loadLedger(sp.routerDir())
	if err != nil || len(l.Entries) != 1 {
		t.Fatalf("ledger=%+v err=%v", l, err)
	}
	s.ha.mu.Lock()
	s.ha.routerStatus.ReadOnly = true
	s.ha.mu.Unlock()
	if err := cliLedgerDone([]string{l.Entries[0].ID}); err == nil || !strings.Contains(err.Error(), "checkpoint missing") {
		t.Errorf("read-only ledger done: %v", err)
	}
}

func TestRouterReadOnlyHandover(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.s.ha = newHAManager(sp.s, sp.db, sp.dir, HAOptions{PeerToken: "synthetic"})
	sp.s.ha.routerStatus = HARouterStatus{ReadOnly: true, Error: "checkpoint missing"}
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].sim = true
	machine := ""
	target := sp.routerSelectionLocked(routerSwitchRequest{Kind: "claude", Machine: &machine, Model: "chosen-model", Effort: "high"})
	target.pane, target.session, target.requestedAt = pane, "old-session", time.Now()
	sp.routerSwitch = &target
	tick := func() {
		sp.checkHandover(t.Context(), map[string]liveAgent{routerName: {Pane: pane, Kind: "claude", Status: "idle", Session: target.session}}, map[string]bool{"": true}, false)
	}
	tick()
	if sp.handover != nil || f.count("agent.prompt") != 0 {
		t.Fatal("asked an existing Router to write memories while read only")
	}
	sp.s.ha.routerStatus.ReadOnly = false
	tick()
	if sp.handover == nil || f.count("agent.prompt") != 1 {
		t.Fatal("handover did not resume after verification")
	}
}
