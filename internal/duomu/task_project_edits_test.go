package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestTaskEditProjectsCrossRepoAndExclusions(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	config := filepath.Join(home, "claude-fixture")
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	cwd := filepath.Join(home, "first")
	repos := []string{"first", "second", "old", "failed", "read-only", "traversal", "private"}
	repoFile := func(name string) string { return filepath.Join(home, name, "item.md") }
	for _, name := range repos {
		path := repoFile(name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := deliveryGit(ctx, filepath.Dir(path), "init", "-q"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(home, "private", ".env")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(home, "private", "alias.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repoFile("traversal"), filepath.Join(cwd, "escape.md")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(config, "projects", "project", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	write := func(kind, cwd string, blocks ...map[string]any) {
		t.Helper()
		row := map[string]any{"type": kind, "cwd": cwd, "timestamp": time.Now(), "message": map[string]any{"content": blocks}}
		if err := json.NewEncoder(f).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	call := func(id, tool, file string) map[string]any {
		return map[string]any{"type": "tool_use", "name": tool, "id": id, "input": map[string]string{"file_path": file}}
	}
	result := func(id string, failed bool) map[string]any {
		return map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": failed}
	}
	write("assistant", cwd, call("old", "Edit", repoFile("old")), call("old-unreturned", "Write", repoFile("old")))
	write("user", cwd, result("old", false))
	s := &Server{home: home}
	req := taskDeliveryRequest{Kind: "claude", Cwd: cwd, Session: "session"}
	req.Cursor = s.captureDeliveryCursor(ctx, req)
	if req.Cursor == nil {
		t.Fatal("assignment cursor was not captured")
	}
	write("assistant", cwd, call("first", "Edit", "item.md"), call("second", "Write", repoFile("second")),
		call("second-again", "MultiEdit", repoFile("second")), call("failed", "Edit", repoFile("failed")),
		call("read", "Read", repoFile("read-only")), call("escape", "Write", "../traversal/item.md"),
		call("escape-link", "Write", "escape.md"), call("secret", "Write", secret),
		call("secret-link", "Edit", filepath.Join(home, "private", "alias.md")))
	write("user", cwd, result("first", false), result("second", false), result("second-again", false),
		result("failed", true), result("read", false), result("escape", false), result("escape-link", false),
		result("secret", false), result("secret-link", false), result("old-unreturned", false))

	got := s.taskEditProjects(ctx, req, "worker-machine")
	var names []string
	for _, project := range got {
		names = append(names, project.Name)
		want := resolveTaskProject(ctx, filepath.Join(home, project.Name), home, "worker-machine", true)
		if want == nil || want.ID != project.ID {
			t.Fatalf("project identity differs from launch root: got %+v, want %+v", project, want)
		}
	}
	slices.Sort(names)
	if want := []string{"first", "second"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("projects = %v, want %v", names, want)
	}
	req.Cursor.Anchor = "invalid"
	if got := s.taskEditProjects(ctx, req, "worker-machine"); len(got) != 0 {
		t.Fatalf("stale assignment cursor returned %+v", got)
	}
}

func TestTaskEditCollectorCodexEvidence(t *testing.T) {
	cwd := t.TempDir()
	dir := func(name string) string { return filepath.Join(cwd, name) }
	for _, name := range []string{"patch", "shell", "patch-context", "bad-patch", "failed-shell", "nonwrite"} {
		if err := os.Mkdir(dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir(name), "edit.md"), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := newTaskEditCollector(&Server{home: cwd}, cwd)
	at := time.Now().Add(-time.Second)
	row := func(payload map[string]any) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"type": "response_item", "payload": payload, "timestamp": at})
		if err != nil {
			t.Fatal(err)
		}
		c.read(data, "codex")
	}
	for _, test := range []struct {
		id, tool, args string
		out            any
	}{
		{"patch", "apply_patch", "", map[string]any{"output": "Success. Updated the following files:\nM patch/edit.md", "metadata": map[string]int{"exit_code": 0}}},
		{"bad-patch", "apply_patch", "", map[string]any{"output": "Success. Updated the following files:\nA bad-patch/edit.md", "metadata": map[string]int{"exit_code": 1}}},
		{"shell", "exec_command", `{"cmd":"cat > shell/edit.md <<'EOF'\ndocument\nEOF"}`, "Process exited with code 0\nFinal output:\n"},
		{"failed-shell", "exec_command", `{"cmd":"echo hello > failed-shell/edit.md"}`, "Process exited with code 1\nFinal output:\nProcess exited with code 0"},
		{"quoted", "exec_command", `{"cmd":"echo 'write > nonwrite/edit.md'"}`, "Process exited with code 0"},
		{"comment", "exec_command", `{"cmd":"echo nothing # > nonwrite/edit.md"}`, "Process exited with code 0"},
	} {
		row(map[string]any{"type": "function_call", "call_id": test.id, "name": test.tool, "arguments": test.args})
		row(map[string]any{"type": "function_call_output", "call_id": test.id, "output": test.out})
	}
	contextRow, err := json.Marshal(map[string]any{"type": "turn_context", "payload": map[string]string{"cwd": dir("patch-context")}})
	if err != nil {
		t.Fatal(err)
	}
	c.read(contextRow, "codex")
	row(map[string]any{"type": "custom_tool_call", "name": "apply_patch", "call_id": "context-patch"})
	row(map[string]any{"type": "custom_tool_call_output", "call_id": "context-patch", "output": "Success. Updated the following files:\nM edit.md"})
	want := map[string]bool{dir("patch"): true, dir("shell"): true, dir("patch-context"): true}
	if !reflect.DeepEqual(c.dirs, want) {
		t.Fatalf("edit dirs = %v, want %v", c.dirs, want)
	}
}
