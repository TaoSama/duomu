package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSuperMemoryTasks(t *testing.T) {
	sp := &Super{dir: t.TempDir()}
	dir := sp.memDir()
	for name, body := range map[string]string{
		"notes/note.md": "note", "tasks/active.md": "active",
		"tasks/done/archived.md": "finished", "tasks/subdir.md/other.md": "other",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resp := httptest.NewRecorder()
	(withTestSuper(&Server{}, sp)).superMemory(resp, httptest.NewRequest("GET", "/api/super/memory?area=tasks", nil))
	var out struct {
		Files []memFile `json:"files"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 1 || out.Files[0].Name != "tasks/active.md" || out.Files[0].Text != "active" {
		t.Fatalf("tasks response = %s", resp.Body)
	}
}

func TestSuperMemoryClosedTasks(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp := &Super{dir: t.TempDir(), st: &State{TaskFollowups: map[string]*TaskFollowup{
		"tasks/archived.md": {ClosedAt: now.Add(-2 * time.Hour), Detail: "按要求取消"},
		"tasks/moving.md":   {ClosedAt: now.Add(-time.Hour), Detail: "通过回归"},
		"tasks/old.md":      {ClosedAt: now.AddDate(0, 0, -4), Detail: "已结案"},
	}}}
	dir := sp.memDir()
	for name, mod := range map[string]time.Time{
		"tasks/active.md":        now,
		"tasks/done/archived.md": now,
		"tasks/done/legacy.md":   now.Add(-3 * time.Hour),
		"tasks/done/stale.md":    now.AddDate(0, 0, -4),
		"tasks/done/old.md":      now,
		"tasks/done/nested/x.md": now,
		"tasks/moving.md":        now,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	files := getClosedTasks(t, sp)
	if len(files) != 3 ||
		files[0].Name != "tasks/moving.md" || files[0].Detail != "通过回归" ||
		!files[0].ClosedAt.Equal(now.Add(-time.Hour)) ||
		files[1].Name != "tasks/done/archived.md" || files[1].Detail != "按要求取消" ||
		files[2].Name != "tasks/done/legacy.md" || !files[2].ClosedAt.IsZero() ||
		files[2].Text != "tasks/done/legacy.md" {
		t.Fatalf("closed tasks response = %+v", files)
	}
}

func getClosedTasks(t *testing.T, sp *Super) []closedTaskFile {
	t.Helper()
	resp := httptest.NewRecorder()
	(withTestSuper(&Server{}, sp)).superMemory(resp, httptest.NewRequest(http.MethodGet, "/api/super/memory?area=closed-tasks", nil))
	if resp.Code != http.StatusOK || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("closed tasks status = %d, headers = %v, body = %s", resp.Code, resp.Header(), resp.Body)
	}
	var out struct {
		Files []closedTaskFile `json:"files"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Files == nil {
		t.Fatalf("closed tasks list missing: %s", resp.Body)
	}
	return out.Files
}

func TestSuperMemoryClosedTasksEmpty(t *testing.T) {
	for _, dir := range []string{"missing-memory", "missing-done", "empty-done"} {
		t.Run(dir, func(t *testing.T) {
			sp := &Super{dir: t.TempDir()}
			if dir == "missing-done" {
				if err := os.MkdirAll(sp.memDir(), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if dir == "empty-done" {
				if err := os.MkdirAll(filepath.Join(sp.memDir(), "tasks", "done"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if files := getClosedTasks(t, sp); len(files) != 0 {
				t.Fatalf("want no closed tasks, got %+v", files)
			}
		})
	}
}

func TestSuperMemoryClosedTasksBounded(t *testing.T) {
	sp := &Super{dir: t.TempDir()}
	dir := filepath.Join(sp.memDir(), "tasks", "done")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const title, summary = "# A 项目结案\n\n", "结论：通过回归"
	doc := title + strings.Repeat("进度", 4*maxClosedTaskBytes) + "\n\n" + summary + "\n\n"
	now := time.Now()
	for i := range maxClosedTasks + 1 {
		path := filepath.Join(dir, fmt.Sprintf("%02d.md", i))
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		at := now.Add(-time.Duration(i) * time.Second)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	files := getClosedTasks(t, sp)
	if len(files) != maxClosedTasks {
		t.Fatalf("got %d closed tasks, want %d", len(files), maxClosedTasks)
	}
	total := 0
	for i, file := range files {
		want := fmt.Sprintf("tasks/done/%02d.md", i)
		if file.Name != want || file.Size != int64(len(doc)) {
			t.Fatalf("file %d has name %q and size %d", i, file.Name, file.Size)
		}
		if len(file.Text) > maxClosedTaskBytes || !utf8.ValidString(file.Text) || strings.ContainsRune(file.Text, '\uFFFD') ||
			!strings.HasPrefix(file.Text, title) || !strings.HasSuffix(file.Text, "\n"+summary) {
			t.Fatalf("invalid preview of %s (%d bytes)", file.Name, len(file.Text))
		}
		total += len(file.Text)
	}
	if total > 256<<10 {
		t.Fatalf("total preview text is %d bytes, want <= 256 KiB", total)
	}
}

func TestDropIndexLine(t *testing.T) {
	index := filepath.Join(t.TempDir(), "index.md")
	in := "# Notes\n\nOne line per file in this folder.\n- agents.md — agent 惯例\n- codex-agents.md — Codex 的\n- [机器](notes/agents.md)\n- agy.md：agy 配置\n"
	if err := os.WriteFile(index, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dropIndexLine(index, "agents.md"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Notes\n\nOne line per file in this folder.\n- codex-agents.md — Codex 的\n- agy.md：agy 配置\n"
	if string(b) != want {
		t.Fatalf("index =\n%s\nwant\n%s", b, want)
	}
	if err := dropIndexLine(filepath.Join(t.TempDir(), "missing.md"), "agents.md"); err != nil {
		t.Fatalf("missing index: %v", err)
	}
}

func TestMemRel(t *testing.T) {
	for path, want := range map[string]bool{
		"notes/agents.md": true, "tasks/done/x.md": true, "instructions.md": true,
		"messages.md": false, "../memory.md": false, "/etc/x.md": false, "notes/x.txt": false,
	} {
		if _, ok := memRel(path); ok != want {
			t.Errorf("memRel(%q) = %v, want %v", path, ok, want)
		}
	}
}
