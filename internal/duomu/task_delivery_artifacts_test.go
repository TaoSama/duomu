package duomu

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryArtifactsUseSuccessfulWritesAttachmentsAndReplyLinks(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"preview.html", "failed.md", "shot.png", "notes.md", "shell.md", "changed.go", "wrapped.go",
		"bad-patch.go", "experiment.ipynb", "literal%20.md", "escaped name.md", ".env"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("preview.html", filepath.Join(dir, "alias.html")); err != nil {
		t.Fatal(err)
	}
	files := newDeliveryArtifacts(&Server{home: t.TempDir()})
	read := func(format string, row any) {
		t.Helper()
		body, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		files.read(body, format, dir)
	}
	claude := func(kind string, blocks ...map[string]any) {
		read("claude", map[string]any{"type": kind, "timestamp": time.Now().Add(-time.Second),
			"message": map[string]any{"content": blocks}})
	}
	claude("assistant",
		map[string]any{"type": "tool_use", "id": "write", "name": "Write", "input": map[string]string{"file_path": "preview.html"}},
		map[string]any{"type": "tool_use", "id": "failed", "name": "Edit", "input": map[string]string{"file_path": "failed.md"}},
		map[string]any{"type": "tool_use", "id": "notebook", "name": "NotebookEdit", "input": map[string]string{"notebook_path": "experiment.ipynb"}},
		map[string]any{"type": "tool_use", "id": "literal", "name": "Write", "input": map[string]string{"file_path": "literal%20.md"}},
		map[string]any{"type": "tool_use", "id": "shell", "name": "Bash", "input": map[string]string{"command": "cat > shell.md <<'EOF'\nreport\nEOF"}})
	claude("user",
		map[string]any{"type": "tool_result", "tool_use_id": "write", "content": "Written"},
		map[string]any{"type": "tool_result", "tool_use_id": "failed", "is_error": true},
		map[string]any{"type": "tool_result", "tool_use_id": "notebook"},
		map[string]any{"type": "tool_result", "tool_use_id": "literal"},
		map[string]any{"type": "tool_result", "tool_use_id": "shell", "content": ""})
	read("claude", map[string]any{"type": "attachment", "attachment": map[string]string{"type": "screenshot", "path": "shot.png"}})
	claude("assistant", map[string]any{"type": "text", "text": "[Preview](alias.html) [Notes](notes.md) [Missing](missing.md) [Config](.env) [Escaped](escaped%20name.md)"})
	read("codex", map[string]any{"type": "response_item", "payload": map[string]string{
		"type": "custom_tool_call", "name": "apply_patch", "call_id": "patch"}})
	read("codex", map[string]any{"type": "response_item", "payload": map[string]string{
		"type": "custom_tool_call_output", "call_id": "patch", "output": "Success. Updated the following files:\nM changed.go"}})
	for _, wrapped := range []struct{ file, exitCode string }{{"wrapped.go", "0"}, {"bad-patch.go", "1"}} {
		read("codex", map[string]any{"type": "response_item", "payload": map[string]string{
			"type": "custom_tool_call", "name": "apply_patch", "call_id": wrapped.file}})
		read("codex", map[string]any{"type": "response_item", "payload": map[string]string{
			"type": "custom_tool_call_output", "call_id": wrapped.file,
			"output": `{"output":"Success. Updated the following files:\nM ` + wrapped.file + `\n","metadata":{"exit_code":` + wrapped.exitCode + `,"duration_seconds":0.005}}`}})
	}
	want := map[string]string{"preview.html": "html", "shot.png": "image", "notes.md": "document", "shell.md": "document",
		"changed.go": "file", "wrapped.go": "file", "experiment.ipynb": "file", "literal%20.md": "document", "escaped name.md": "document"}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range files.items {
		if want[item.Name] != item.Kind || item.Path != filepath.Join(canonical, item.Name) {
			t.Fatalf("unexpected artifact %+v", item)
		}
		delete(want, item.Name)
	}
	if len(want) > 0 {
		t.Fatalf("missing artifacts: %v", want)
	}
}

func TestDeliveryArtifactsProtectCanonicalHomeAndRejectEscapes(t *testing.T) {
	root := t.TempDir()
	realHome, home := filepath.Join(root, "home"), filepath.Join(root, "alias")
	data, workspace := filepath.Join(realHome, "custom-data"), filepath.Join(realHome, "work")
	tmp := filepath.Join(root, "tmp")
	outside := filepath.Join(root, "outside.md")
	for _, path := range []string{outside, filepath.Join(tmp, "report.md"),
		filepath.Join(workspace, "preview.html"), filepath.Join(data, "router/wb/snapshot.md"),
		filepath.Join(realHome, ".collie/node.json"), filepath.Join(data, "token"),
		filepath.Join(data, "uploads/file.txt"), filepath.Join(realHome, ".aws/credentials"),
		filepath.Join(realHome, ".netrc"), filepath.Join(realHome, ".codex/auth.json"),
		filepath.Join(realHome, ".claude/.credentials.json"), filepath.Join(realHome, "other.md")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{{realHome, home}, {filepath.Join(data, "token"), filepath.Join(workspace, "private")},
		{filepath.Join(realHome, "other.md"), filepath.Join(workspace, "outside-link")}} {
		if err := os.Symlink(link[0], link[1]); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("COLLIE_HOME", filepath.Join(home, "custom-data"))
	s := &Server{home: home, node: true}
	canonicalRouter, err := filepath.EvalSymlinks(filepath.Join(data, "router"))
	if err != nil {
		t.Fatal(err)
	}
	if !s.isWorkbenchRouterDir(canonicalRouter) {
		t.Fatal("canonical router directory was not identified")
	}
	files := newDeliveryArtifacts(s)
	for _, path := range []string{"~/custom-data/router/wb/snapshot.md", "~/custom-data/token", "~/.collie/node.json", "~/.aws/credentials",
		"~/.netrc", "~/.codex/auth.json", "~/.claude/.credentials.json", "private", "../other.md", "outside-link", outside, "/etc/hosts"} {
		files.add(filepath.Join(home, "work"), path)
	}
	files.references(filepath.Join(home, "work"), "`"+outside+"` [escape](..%2Fother.md)")
	if len(files.items) != 0 {
		t.Fatalf("private or escaped files included: %+v", files.items)
	}
	for _, path := range []string{"preview.html", "~/custom-data/uploads/file.txt", filepath.Join(tmp, "report.md")} {
		files.add(filepath.Join(home, "work"), path)
	}
	if len(files.items) != 3 {
		t.Fatalf("permitted files missing: %+v", files.items)
	}
}

func TestDeliveryBranchUsesPushAfterCheckoutChanges(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	checkout, remote := filepath.Join(root, "checkout"), filepath.Join(root, "remote repo.git")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := deliveryGit(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git(root, "init", "--bare", remote)
	git(root, "init", "-b", "master", checkout)
	git(checkout, "remote", "add", "origin", remote)
	git(checkout, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Base")
	base := git(checkout, "rev-parse", "HEAD")
	git(checkout, "push", "origin", "master")
	git(checkout, "checkout", "-b", "work")
	git(checkout, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "Deliver report")
	sha := git(checkout, "rev-parse", "HEAD")
	started := time.Now()
	cmd := exec.CommandContext(ctx, "git", "push", "-u", "origin", "work")
	cmd.Dir = checkout
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("push: %v %s", err, out)
	}
	pushes := deliveryResultPushes(deliveryPushCall{dir: checkout, at: started}, time.Now(), string(out))
	if len(pushes) != 1 || pushes[0].Destination != remote {
		t.Fatalf("push evidence = %+v; output = %q", pushes, out)
	}
	got := discoverDeliveryBranch(ctx, checkout, pushes)
	if got == nil || got.Name != "work" || got.SHA != sha || got.Title != "Deliver report" || got.Merged != "" {
		t.Fatalf("pushed branch = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(checkout, ".git", "refs", "remotes", "origin", "HEAD"), []byte("ref: --all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = discoverDeliveryBranch(ctx, checkout, pushes)
	if got == nil || got.target != "refs/remotes/origin/master" {
		t.Fatalf("invalid remote HEAD did not fall back to master: %+v", got)
	}
	if change := findDeliveryChange(ctx, checkout, &deliveryCursor{}, got); change == nil || change.Base != base || change.Head != sha {
		t.Fatalf("pushed change = %+v", change)
	}
	git(checkout, "checkout", "master")
	git(checkout, "merge", "--ff-only", "work")
	git(checkout, "push", "origin", "master")
	got = discoverDeliveryBranch(ctx, checkout, pushes)
	if got == nil || got.SHA != sha || got.Merged != "master" {
		t.Fatalf("merged task branch = %+v", got)
	}
	if change := findDeliveryChange(ctx, checkout, &deliveryCursor{}, got); change == nil || change.Base != base || change.Head != sha {
		t.Fatalf("merged change = %+v", change)
	}
	alias := filepath.Join(root, "remote alias.git")
	if err := os.Symlink(remote, alias); err != nil {
		t.Fatal(err)
	}
	pushes[0].Destination = alias
	if got := discoverDeliveryBranch(ctx, checkout, pushes); got == nil || got.SHA != sha {
		t.Fatalf("remote symlink did not identify the repository: %+v", got)
	}
	pushes[0].Head = strings.Repeat("f", 8)
	if got := discoverDeliveryBranch(ctx, checkout, pushes); got != nil {
		t.Fatalf("unverified commit was associated: %+v", got)
	}
}

func TestDeliveryRemoteMatchesRedactedPushURL(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	configured := "https://alice:secret@git.example.com/example/repo.git"
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "project:repo.git"},
		{"config", "url." + configured + ".insteadOf", "project:repo.git"}} {
		if _, err := deliveryGit(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	push := deliveryPush{Dir: dir, Destination: "https://git.example.com/example/repo"}
	if got := deliveryBranchRemote(ctx, push); got != "origin" {
		t.Fatalf("redacted and rewritten remote matched %q", got)
	}
	push.Destination = "https://git.example.com/another/repo"
	if got := deliveryBranchRemote(ctx, push); got != "" {
		t.Fatalf("unrelated repository matched %q", got)
	}
}
