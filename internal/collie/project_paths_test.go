package collie

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectPathsFromSessionMachine(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "storage", "repo")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "repo")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(alias, "missing")

	f := newFakeHerdr(t)
	pane := f.add("w1", "workspace", "agent", "claude", alias)
	node := &Server{herdr: newHerdr("", "node", t.TempDir()), node: true}
	node.herdr.local.conn.dial = f.dial
	h, machine := remoteNode(t, f, node.NodeRoutes(), true)
	s := &Server{herdr: h}
	installTitleCacheForTest(t, "", &titleCache{})
	installTitleCacheForTest(t, machine.ID, &titleCache{})
	resetGlobalHistory(t)
	oldAlias := filepath.Join(dir, "historical-repo")
	if err := os.Symlink(real, oldAlias); err != nil {
		t.Fatal(err)
	}
	historical := &Ended{ID: "past", Machine: machine.ID, Kind: "claude", Cwd: oldAlias}
	history.Lock()
	history.list = []*Ended{historical, {ID: "missing", Machine: machine.ID, Cwd: missing}}
	history.Unlock()

	// The mock node and hub share a process. Load the node metadata first,
	// then give the hub an independent local cache before it reads the state.
	s.titlesFor(machine.ID, t.Context())
	installTitleCacheForTest(t, "", &titleCache{})
	state := s.state(t.Context())
	if len(state.Agents) != 1 || state.Agents[0].PaneID != join(pane, machine.ID) {
		t.Fatalf("missing remote agent: %+v", state)
	}
	if a := state.Agents[0]; a.Cwd != alias || a.ProjectPath != real {
		t.Fatalf("remote pane cwd/project = %q / %q, want %q / %q", a.Cwd, a.ProjectPath, alias, real)
	}

	if got := cachedProjectPaths("")[alias]; got != "" {
		t.Fatalf("hub resolved remote path on its own filesystem: %q", got)
	}

	w := httptest.NewRecorder()
	s.listHistory(w, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	var body struct{ Sessions []Ended }
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sessions) != 2 {
		t.Fatalf("history = %+v, want two rows", body.Sessions)
	}
	for _, row := range body.Sessions {
		switch row.ID {
		case "past":
			if row.Cwd != oldAlias || row.ProjectPath != real {
				t.Fatalf("history cwd/project = %q / %q, want %q / %q", row.Cwd, row.ProjectPath, oldAlias, real)
			}
		case "missing":
			if row.Cwd != missing || row.ProjectPath != "" {
				t.Fatalf("unresolvable history cwd/project = %q / %q", row.Cwd, row.ProjectPath)
			}
		}
	}
	if historical.Cwd != oldAlias || historical.ProjectPath != "" {
		t.Fatalf("stored history changed: %+v", historical)
	}

	ext := &External{Cwd: missing, ProjectDir: alias}
	got := externalProjectPaths([]*External{ext})[0]
	if got.Cwd != missing || got.ProjectDir != alias || got.ProjectPath != real || ext.ProjectPath != "" {
		t.Fatalf("external cwd/project = %q / %q / %q, cached project = %q", got.Cwd, got.ProjectDir, got.ProjectPath, ext.ProjectPath)
	}
}
