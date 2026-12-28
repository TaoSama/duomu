package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newProjectScopeTestEnv(t *testing.T) (*Super, *Server, func(method, path string, body any) *httptest.ResponseRecorder) {
	t.Helper()
	sp, _, _ := newPendingTestEnv(t)
	srv := sp.s
	mux := http.NewServeMux()
	srv.superRoutes(mux)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: srv.token})
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	return sp, srv, call
}

func TestProjectScopeConfigCRUDInheritanceAndPersistence(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	// Exact 2048-byte UTF-8 body is accepted; 2049-byte body is rejected.
	exact := strings.Repeat("a", maxProjectInstructionsBytes)
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Cwd:                "~/Workspaces/alpha",
		Instructions:       exact,
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatalf("2048-byte instructions rejected: %v", err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "project",
		Name:         "alpha",
		Instructions: exact + "x",
	}); err == nil {
		t.Fatal("expected 2049-byte instructions to fail")
	}

	// Multi-byte UTF-8 counts bytes (not runes): 683 Chinese chars = 2049 bytes.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "project",
		Name:         "alpha",
		Instructions: strings.Repeat("中", 683),
	}); err == nil {
		t.Fatal("expected 2049 UTF-8 bytes of CJK instructions to fail")
	}

	// Update project alpha with concise rules.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Cwd:                "~/Workspaces/alpha",
		Instructions:       "Always run go test -race before commit.",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatalf("save alpha: %v", err)
	}

	// Unconfigured topic inherits from parent project.
	effInherited := sp.ResolveProjectScopeConfig("topic:deploy", "alpha")
	if effInherited.Instructions != "Always run go test -race before commit." || effInherited.InstructionsSource != "project" {
		t.Fatalf("inherited instructions = %+v", effInherited)
	}
	if !effInherited.StrictProjectScope || effInherited.StrictSource != "project" {
		t.Fatalf("inherited strict = %+v", effInherited)
	}
	if effInherited.Cwd != "~/Workspaces/alpha" {
		t.Fatalf("inherited cwd = %q", effInherited.Cwd)
	}

	// Topic config overrides instructions while still inheriting strict=true and cwd when unset.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "topic",
		Name:         "deploy",
		Project:      "alpha",
		Instructions: "Deploy canary first and wait for metrics.",
	}); err != nil {
		t.Fatalf("save topic deploy: %v", err)
	}
	effOverride := sp.ResolveProjectScopeConfig("topic:deploy", "")
	if effOverride.Instructions != "Deploy canary first and wait for metrics." || effOverride.InstructionsSource != "topic" {
		t.Fatalf("topic override = %+v", effOverride)
	}
	if !effOverride.StrictProjectScope || effOverride.StrictSource != "project" {
		t.Fatalf("expected strict inherited from project: %+v", effOverride)
	}
	if effOverride.Cwd != "~/Workspaces/alpha" {
		t.Fatalf("expected cwd inherited from project, got %q", effOverride.Cwd)
	}

	// Explicit topic strict=false overrides project strict=true.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "topic",
		Name:               "deploy",
		Project:            "alpha",
		Instructions:       "Deploy canary first and wait for metrics.",
		StrictProjectScope: boolPtr(false),
	}); err != nil {
		t.Fatalf("save topic strict override: %v", err)
	}
	effRelaxed := sp.ResolveProjectScopeConfig("topic:deploy", "")
	if effRelaxed.StrictProjectScope || effRelaxed.StrictSource != "topic" {
		t.Fatalf("expected topic strict=false override: %+v", effRelaxed)
	}

	// Reload from the same SQLite database to verify kv persistence.
	reloaded, err := newSuper(sp.s, sp.dir)
	if err != nil {
		t.Fatalf("reload super: %v", err)
	}
	t.Cleanup(func() {
		reloaded.stopSearchBackfill()
		_ = reloaded.db.Close()
	})
	gotAlpha, ok := reloaded.GetProjectScopeConfig("project:alpha")
	if !ok || gotAlpha.Instructions != "Always run go test -race before commit." || gotAlpha.StrictProjectScope == nil || !*gotAlpha.StrictProjectScope {
		t.Fatalf("reloaded alpha mismatch: ok=%v cfg=%+v", ok, gotAlpha)
	}

	// Clearing topic config falls back to project instructions & strictness cleanly.
	deleted, err := sp.DeleteProjectScopeConfig("topic:deploy")
	if err != nil || !deleted {
		t.Fatalf("delete topic: deleted=%v err=%v", deleted, err)
	}
	effAfterDelete := sp.ResolveProjectScopeConfig("topic:deploy", "alpha")
	if effAfterDelete.Instructions != "Always run go test -race before commit." || !effAfterDelete.StrictProjectScope {
		t.Fatalf("expected fallback after delete: %+v", effAfterDelete)
	}
}

func TestProjectScopeConfigHTTPAPIAndNotes(t *testing.T) {
	sp, _, call := newProjectScopeTestEnv(t)

	// Save project scope via HTTP.
	rec := call("POST", "/api/super/project-scopes", map[string]any{
		"kind":                 "project",
		"name":                 "beacon",
		"cwd":                  "~/Workspaces/beacon",
		"instructions":         "Keep schema migrations backwards-compatible.",
		"strict_project_scope": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST project-scopes status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Reject oversized instructions with 400.
	rec = call("POST", "/api/super/project-scopes", map[string]any{
		"kind":         "project",
		"name":         "beacon",
		"instructions": strings.Repeat("b", maxProjectInstructionsBytes+1),
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >2048B instructions, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Create project note and inspect note status transitions.
	rec = call("POST", "/api/super/project-scopes/note", map[string]any{
		"project": "beacon",
		"text":    "# beacon\n- Keep API v1 stable.\n",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST note status=%d body=%s", rec.Code, rec.Body.String())
	}

	// GET project-scopes returns project + note status + strict_projects in snapshot.
	rec = call("GET", "/api/super/project-scopes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET project-scopes status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		MaxInstructionsBytes int                    `json:"max_instructions_bytes"`
		Projects             []projectScopeItemView `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode project-scopes: %v", err)
	}
	if listResp.MaxInstructionsBytes != maxProjectInstructionsBytes {
		t.Fatalf("max_instructions_bytes = %d", listResp.MaxInstructionsBytes)
	}
	foundBeacon := false
	for _, p := range listResp.Projects {
		if p.Name == "beacon" {
			foundBeacon = true
			if p.Note == nil || !p.Note.Exists || p.Note.Mode != "direct" {
				t.Fatalf("expected direct note mode, got %+v", p.Note)
			}
			if !p.Effective.StrictProjectScope {
				t.Fatalf("expected effective strict_project_scope=true: %+v", p.Effective)
			}
		}
	}
	if !foundBeacon {
		t.Fatalf("beacon missing from projects: %+v", listResp.Projects)
	}

	// Verify snapshot includes strict_projects for sidebar lock indicator.
	snapRec := call("GET", "/api/super?entries=0", nil)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("GET /api/super status=%d", snapRec.Code)
	}
	var compact struct {
		StrictProjects []string `json:"strict_projects"`
	}
	if err := json.Unmarshal(snapRec.Body.Bytes(), &compact); err != nil {
		t.Fatalf("decode compact snapshot: %v", err)
	}
	if len(compact.StrictProjects) != 1 || compact.StrictProjects[0] != "beacon" {
		t.Fatalf("strict_projects = %v, want [beacon]", compact.StrictProjects)
	}

	// Deleting scope config keeps memory/notes/beacon.md intact.
	delRec := call("POST", "/api/super/project-scopes/delete", map[string]any{"key": "project:beacon"})
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	if ns := sp.projectNoteStatus("beacon"); !ns.Exists {
		t.Fatalf("deleting scope config must not delete %s", filepath.Join("notes", "beacon.md"))
	}

	// Path traversal in note endpoint is rejected with 400.
	badRec := call("GET", "/api/super/project-scopes/note?project=../secret", nil)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal project name, got %d", badRec.Code)
	}
}

func TestWriteProjectNoteRejectsSymlinkEscapeAndNonRegularTargets(t *testing.T) {
	sp, _, call := newProjectScopeTestEnv(t)

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "sentinel.txt")
	if err := os.WriteFile(outsideFile, []byte("DO_NOT_OVERWRITE"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Symlinked file inside memory/notes/<project>.md pointing outside memory/ MUST be rejected.
	notesDir := filepath.Join(sp.memDir(), "notes")
	if err := os.MkdirAll(notesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(notesDir, "escape.md")
	if err := os.Symlink(outsideFile, linkFile); err != nil {
		t.Fatal(err)
	}
	rec := call("POST", "/api/super/project-scopes/note", map[string]any{
		"project": "escape",
		"text":    "malicious overwrite",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for symlinked note target, got %d body=%s", rec.Code, rec.Body.String())
	}
	gotOutside, err := os.ReadFile(outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOutside) != "DO_NOT_OVERWRITE" {
		t.Fatalf("outside symlink target was modified: %q", string(gotOutside))
	}

	// 2. Symlinked memory/notes directory pointing outside memory/ MUST be rejected.
	sp2, _, _ := newProjectScopeTestEnv(t)
	if err := os.MkdirAll(sp2.memDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(sp2.memDir(), "notes")); err != nil {
		t.Fatal(err)
	}
	if _, err := sp2.writeProjectNote("escape2", "# should fail\n"); !errors.Is(err, errUnsafeNoteTarget) {
		t.Fatalf("expected errUnsafeNoteTarget for symlinked notes dir, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "escape2.md")); !os.IsNotExist(err) {
		t.Fatalf("symlinked notes dir allowed file creation outside root")
	}
}

func TestProjectScopeConfigConcurrencyRace(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = sp.SetProjectScopeConfig(ProjectScopeConfig{
					Kind:               "project",
					Name:               "concurrent",
					Instructions:       "Rule version",
					StrictProjectScope: boolPtr(j%2 == 0),
				})
				_ = sp.ResolveProjectScopeConfig("project:concurrent", "concurrent")
				_ = sp.FormatProjectInstructionsBlock("project:concurrent", "concurrent")
				_ = sp.ListProjectScopeConfigs()
			}
		}(i)
	}
	wg.Wait()
}
