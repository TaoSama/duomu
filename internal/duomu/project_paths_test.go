package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func projectPathFixture(t *testing.T) (alias, real string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real = filepath.Join(dir, "storage", "repo")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	alias = filepath.Join(dir, "repo")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	return alias, real
}

func retargetProjectAlias(t *testing.T, alias string) string {
	t.Helper()
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestProjectPathsFromSessionMachine(t *testing.T) {
	alias, real := projectPathFixture(t)
	worktree := filepath.Join(".claude", "worktrees", "removed", "nested")
	oldAlias := filepath.Join(alias, worktree)
	unresolved := filepath.Join(filepath.Dir(alias), "unknown", "repo")

	f := newFakeHerdr(t)
	pane := f.add("w1", "workspace", "agent", "claude", alias)
	node := &Server{herdr: newHerdr("", "node", t.TempDir()), node: true}
	node.herdr.local.conn.dial = f.dial
	h, machine := remoteNode(t, f, node.NodeRoutes(), true)
	s := lifecycleFixture(t)
	s.herdr = h
	s.currentSuper().st = &State{}
	installTitleCacheForTest(t, "", &titleCache{})
	installTitleCacheForTest(t, machine.ID, &titleCache{})
	resetGlobalHistory(t)
	historical := &Ended{ID: "past", Machine: machine.ID, Kind: "claude", Session: "older-session", Cwd: oldAlias}
	history.Lock()
	history.list = []*Ended{
		historical,
		{ID: "missing", Machine: machine.ID, Cwd: unresolved},
		{ID: "other", Machine: "other-node", Cwd: oldAlias},
	}
	s.saveHistory()
	history.Unlock()

	// The mock node and hub share a process. Load the node metadata first,
	// then give the hub an independent local cache before it reads the state.
	s.titlesFor(machine.ID, t.Context())
	installTitleCacheForTest(t, "", &titleCache{})
	state := (&Server{herdr: h}).state(t.Context())
	if len(state.Agents) != 1 || state.Agents[0].PaneID != join(pane, machine.ID) {
		t.Fatalf("missing remote agent: %+v", state)
	}
	a := state.Agents[0]
	if a.Cwd != alias || a.ProjectPath != real {
		t.Fatalf("remote pane cwd/project = %q / %q, want %q / %q", a.Cwd, a.ProjectPath, alias, real)
	}
	if got := cachedProjectPaths("")[alias]; got != "" {
		t.Fatalf("hub resolved remote path on its own filesystem: %q", got)
	}

	h.detach(machine.ID, nil)
	installTitleCacheForTest(t, machine.ID, nil)
	a.Session = "recent-session"
	ended := s.endedAgent(a, "claude", nil)
	if ended.ProjectPath != real {
		t.Fatalf("ending snapshot dropped the live project's path: %+v", ended)
	}
	ended.Ended = time.Now()
	s.remember(&ended)

	// Force a fresh database read with no remote metadata available.
	history.Lock()
	history.list, history.loaded = nil, false
	history.Unlock()
	w := httptest.NewRecorder()
	s.listHistory(w, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	var body struct{ Sessions []Ended }
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"past":    {oldAlias, filepath.Join(real, worktree)},
		"missing": {unresolved, ""},
		"other":   {oldAlias, ""},
		ended.ID:  {alias, real},
	}
	if len(body.Sessions) != len(want) {
		t.Fatalf("history = %+v, want %d rows", body.Sessions, len(want))
	}
	for _, row := range body.Sessions {
		if expected, ok := want[row.ID]; !ok || [2]string{row.Cwd, row.ProjectPath} != expected {
			t.Fatalf("history %q cwd/project = %q / %q, want %q / %q", row.ID, row.Cwd, row.ProjectPath, expected[0], expected[1])
		}
	}
	if historical.Cwd != oldAlias || historical.ProjectPath != "" {
		t.Fatalf("published snapshot was mutated during backfill: %+v", historical)
	}
}

func TestProjectPathCacheReusesResultsUntilExpiry(t *testing.T) {
	alias, real := projectPathFixture(t)
	missing := filepath.Join(filepath.Dir(alias), "missing")
	var cache projectPathCache
	start := time.Now()
	if got := cache.resolve(alias, start); got != real {
		t.Fatalf("first resolution = %q, want %q", got, real)
	}
	if got := cache.resolve(missing, start); got != "" {
		t.Fatalf("unknown directory resolution = %q, want original path", got)
	}
	target := retargetProjectAlias(t, alias)
	if err := os.Symlink(target, missing); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dir, cached string }{
		{alias, real},
		{missing, ""},
	} {
		if got := cache.resolve(tc.dir, start.Add(time.Second)); got != tc.cached {
			t.Fatalf("%q before expiry = %q, want cached %q", tc.dir, got, tc.cached)
		}
	}
	for _, dir := range []string{alias, missing} {
		if got := cache.resolve(dir, start.Add(projectPathTTL)); got != target {
			t.Fatalf("%q after expiry = %q, want %q", dir, got, target)
		}
	}
}

func TestExternalSnapshotCachesResolvedProjectPath(t *testing.T) {
	alias, real := projectPathFixture(t)
	s := &Server{home: t.TempDir(), node: true}
	desktopCache.Lock()
	desktopCache.at, desktopCache.app = time.Now(), false
	desktopCache.rows = []desktopRow{{id: "external", kind: "claude", cwd: s.home, projectDir: alias}}
	desktopCache.Unlock()
	t.Cleanup(forgetDesktopRows)
	stubExternalProcs(t, func() (map[int]*proc, error) { return map[int]*proc{}, nil })
	forgetExternal()

	readPath := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		s.listExternal(w, httptest.NewRequest(http.MethodGet, "/api/external", nil))
		var body struct{ Sessions []External }
		if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Sessions) != 1 || body.Sessions[0].ProjectDir != alias || body.Sessions[0].Cwd != s.home {
			t.Fatalf("unexpected external sessions: %+v", body.Sessions)
		}
		return body.Sessions[0].ProjectPath
	}
	if got := readPath(); got != real {
		t.Fatalf("first snapshot = %q, want %q", got, real)
	}
	target := retargetProjectAlias(t, alias)
	if got := s.projectPaths.resolve(alias, time.Now().Add(projectPathTTL)); got != target {
		t.Fatalf("refreshed path cache = %q, want %q", got, target)
	}
	if got := readPath(); got != real {
		t.Fatalf("cache-hit snapshot = %q, want original snapshot path %q", got, real)
	}
	forgetExternal()
	if got := readPath(); got != target {
		t.Fatalf("refreshed snapshot = %q, want %q", got, target)
	}
}
