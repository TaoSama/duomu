package duomu

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// workDirFixture is a home with a repository, a linked worktree of it under
// .claude/worktrees, and a second repository.
type workDirFixture struct {
	s                     *Server
	home, repo, wt, other string
}

func newWorkDirFixture(t *testing.T) workDirFixture {
	t.Helper()
	repo, _ := initTempGitRepo(t, false)
	home := filepath.Dir(repo)
	wt := filepath.Join(repo, ".claude", "worktrees", "search-cache")
	runTestGit(t, repo, "worktree", "add", "-b", "feat/search-cache", wt)
	other := filepath.Join(home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, other, "init", "-b", "main")
	t.Setenv("COLLIE_HOME", filepath.Join(t.TempDir(), "collie"))
	return workDirFixture{s: &Server{home: home}, home: home, repo: repo, wt: wt, other: other}
}

func writeTranscript(t *testing.T, path string, lines ...any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, line := range lines {
		raw, ok := line.(string)
		if !ok {
			b, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(b) + "\n"
		}
		if _, err := f.WriteString(raw); err != nil {
			t.Fatal(err)
		}
	}
}

func claudeTool(cwd, name string, input map[string]any) map[string]any {
	return map[string]any{"cwd": cwd, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "name": name, "input": input},
	}}}
}

func TestSessionWorkDirClaude(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeTranscript(t, path,
		map[string]any{"cwd": f.home},
		claudeTool(f.home, "Edit", map[string]any{"file_path": filepath.Join(f.wt, "README.md")}),
		// Reading another repository afterwards does not move the session.
		claudeTool(f.home, "Read", map[string]any{"file_path": filepath.Join(f.other, "notes.md")}),
	)
	want := workDir{Checkout: f.wt, Repo: f.repo}
	if got := f.s.sessionWorkDir(path, "claude"); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// A later cd into another checkout is the most recent work.
	writeTranscript(t, path, claudeTool(f.home, "Bash", map[string]any{"command": "cd " + f.other + " && git status"}))
	want = workDir{Checkout: f.other, Repo: f.other}
	if got := f.s.sessionWorkDir(path, "claude"); got != want {
		t.Fatalf("after cd: got %+v, want %+v", got, want)
	}
}

func TestSessionWorkDirFallbacks(t *testing.T) {
	f := newWorkDirFixture(t)
	dir := t.TempDir()

	// Without writes, the session's own directory beats a file it read.
	ctx := filepath.Join(dir, "context.jsonl")
	writeTranscript(t, ctx, claudeTool(f.repo, "Read", map[string]any{"file_path": filepath.Join(f.other, "x.md")}))
	if got := f.s.sessionWorkDir(ctx, "claude"); got.Checkout != f.repo {
		t.Fatalf("context: got %+v", got)
	}
	// Only a read: that checkout is still better than nothing.
	read := filepath.Join(dir, "read.jsonl")
	writeTranscript(t, read, claudeTool(f.home, "Read", map[string]any{"file_path": filepath.Join(f.other, "x.md")}))
	if got := f.s.sessionWorkDir(read, "claude"); got.Checkout != f.other {
		t.Fatalf("read: got %+v", got)
	}
	// Home, agent state and paths outside any checkout leave the launch directory.
	none := filepath.Join(dir, "none.jsonl")
	writeTranscript(t, none,
		map[string]any{"cwd": f.home},
		claudeTool(f.home, "Write", map[string]any{"file_path": filepath.Join(f.home, ".claude", "memory.md")}),
		claudeTool(f.home, "Write", map[string]any{"file_path": filepath.Join(t.TempDir(), "scratch.txt")}),
		claudeTool(f.home, "Bash", map[string]any{"command": "cd relative/dir"}),
	)
	if got := f.s.sessionWorkDir(none, "claude"); got != (workDir{}) {
		t.Fatalf("none: got %+v", got)
	}
	if got := f.s.sessionWorkDir(filepath.Join(dir, "missing.jsonl"), "claude"); got != (workDir{}) {
		t.Fatalf("missing: got %+v", got)
	}
}

func TestSessionWorkDirCodex(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeTranscript(t, path,
		map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": f.home}},
		map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{
			"type": "CommandExecution", "cwd": "file://" + f.home,
			"command": []any{"/usr/bin/zsh", "-lc", "cd " + f.wt + " && go test ./..."},
		}}},
	)
	if got := f.s.sessionWorkDir(path, "codex"); got != (workDir{Checkout: f.wt, Repo: f.repo}) {
		t.Fatalf("command: got %+v", got)
	}
	writeTranscript(t, path, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{
		"type": "FileChange", "changes": map[string]any{filepath.Join(f.other, "a.go"): map[string]any{"type": "add"}},
	}}})
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.other {
		t.Fatalf("file change: got %+v", got)
	}
	patch := "*** Begin Patch\n*** Update File: " + filepath.Join(f.repo, "README.md") + "\n@@\n-a\n+b\n*** End Patch"
	writeTranscript(t, path, map[string]any{"type": "response_item", "payload": map[string]any{"type": "custom_tool_call", "name": "apply_patch", "input": patch}})
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.repo {
		t.Fatalf("patch: got %+v", got)
	}
}

func TestSessionWorkDirAntigravity(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	// Its arguments are JSON text whose values are quoted again.
	args, _ := json.Marshal(map[string]string{"Path": `"` + filepath.Join(f.wt, "main.go") + `"`, "Content": `"x"`})
	writeTranscript(t, path, map[string]any{"type": "PLANNER_RESPONSE", "tool_calls": []any{
		map[string]any{"name": "write_file", "args": string(args)},
	}})
	if got := f.s.sessionWorkDir(path, "agy"); got != (workDir{Checkout: f.wt, Repo: f.repo}) {
		t.Fatalf("got %+v", got)
	}
}

func TestSessionWorkDirReadsOnlyAppendedLines(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeTranscript(t, path, claudeTool(f.home, "Edit", map[string]any{"file_path": filepath.Join(f.wt, "a")}))
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("first read: %+v", got)
	}
	// A line still being written is not parsed until it ends.
	line, _ := json.Marshal(claudeTool(f.home, "Edit", map[string]any{"file_path": filepath.Join(f.other, "b")}))
	half := len(line) / 2
	writeTranscript(t, path, string(line[:half]))
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("partial line: %+v", got)
	}
	writeTranscript(t, path, string(line[half:])+"\n")
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.other {
		t.Fatalf("completed line: %+v", got)
	}
	scan := f.s.sessionWorkDirs.files[path]
	info, _ := os.Stat(path)
	if scan.offset != info.Size() {
		t.Fatalf("offset %d, size %d", scan.offset, info.Size())
	}

	// A rewritten transcript is read again from the start of its tail.
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, path, claudeTool(f.repo, "Grep", map[string]any{"path": f.repo}))
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.repo {
		t.Fatalf("rewritten: %+v", got)
	}
}

func TestReadCompleteLinesFromTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t")
	if err := os.WriteFile(path, []byte("aaaa\nbbbb\ncc"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		start    int64
		want     string
		consumed int64
	}{
		{0, "aaaa\nbbbb", 10},
		{2, "bbbb", 10}, // starts inside the first line
		{5, "bbbb", 10}, // starts right after a newline
		{10, "", 10},    // only an unfinished line remains
	} {
		got, consumed, ok := readCompleteLines(path, tc.start, 12)
		if !ok || string(got) != tc.want || consumed != tc.consumed {
			t.Errorf("start %d: %q %d %v, want %q %d", tc.start, got, consumed, ok, tc.want, tc.consumed)
		}
	}
}

func TestLeadingCd(t *testing.T) {
	for in, want := range map[string]string{
		"cd /a/b && make":            "/a/b",
		`"cd '/a b' ; ls"`:           "/a b",
		"ls && cd /a":                "",
		"cd":                         "",
		"cd ~/x\tgo test":            "~/x",
		strings.Repeat(" ", 2) + "x": "",
	} {
		if got := leadingCd(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := leadingCd([]any{"zsh", "-lc", "cd /w && ls"}); got != "/w" {
		t.Errorf("argv: %q", got)
	}
}

func TestSessionWorkDirKeepsFindingsAcrossLongLines(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeTranscript(t, path, claudeTool(f.home, "Edit", map[string]any{"file_path": filepath.Join(f.wt, "a")}))
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("first read: %+v", got)
	}
	// One appended line longer than the tail window names no directory.
	big := map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "content": strings.Repeat("x", sessionWorkDirTail+1024)},
	}}}
	writeTranscript(t, path, big)
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("after a long line: %+v", got)
	}
}

func TestSessionWorkDirSkipsSubagents(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	side := claudeTool(f.other, "Edit", map[string]any{"file_path": filepath.Join(f.other, "a.go")})
	side["isSidechain"] = true
	writeTranscript(t, path, claudeTool(f.home, "Edit", map[string]any{"file_path": filepath.Join(f.wt, "a")}), side)
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("got %+v", got)
	}
}

func TestSessionWorkDirRelativeCd(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeTranscript(t, path, claudeTool(f.repo, "Bash", map[string]any{"command": "cd .claude/worktrees/search-cache && go test"}))
	if got := f.s.sessionWorkDir(path, "claude"); got.Checkout != f.wt {
		t.Fatalf("got %+v", got)
	}
}

func TestSessionWorkDirCodexDefaultDirectoryCommands(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	run := func(cwd, cmd string) map[string]any {
		return map[string]any{"type": "event_msg", "payload": map[string]any{"type": "item_completed", "item": map[string]any{
			"type": "CommandExecution", "cwd": "file://" + cwd, "command": []any{"/bin/zsh", "-lc", cmd},
		}}}
	}
	// The turn context can be beyond the tail read; the session's start names
	// the same directory.
	writeTranscript(t, path,
		map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": f.repo}},
		map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": f.repo, "pad": strings.Repeat("x", sessionWorkDirTail)}},
		run(f.wt, "go test ./..."),
		// A report from the session's own directory leaves the worktree.
		run(f.repo, "collie report"),
	)
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.wt {
		t.Fatalf("got %+v", got)
	}
	// The default directory survives an incremental read.
	writeTranscript(t, path, run(f.repo, "git status"))
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.wt {
		t.Fatalf("after append: %+v", got)
	}
	writeTranscript(t, path, run(f.other, "make"))
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.other {
		t.Fatalf("explicit directory: %+v", got)
	}
}

// A status check the call names in the session's own directory does not move
// it out of the worktree it works in, the same as its completion event.
func TestSessionWorkDirCodexDefaultDirectoryToolCall(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	call := func(dir, cmd string) map[string]any {
		args, _ := json.Marshal(map[string]any{"cmd": cmd, "workdir": dir})
		return map[string]any{"type": "response_item", "payload": map[string]any{
			"type": "function_call", "name": "exec_command", "arguments": string(args)}}
	}
	writeTranscript(t, path,
		map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": f.repo}},
		map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": f.repo}},
		call(f.wt, "go test ./..."),
		call(f.repo, "git status"),
	)
	if got := f.s.sessionWorkDir(path, "codex"); got.Checkout != f.wt {
		t.Fatalf("got %+v", got)
	}
}

func TestSidebarWorkDirConfirmsCheckoutAcrossSamples(t *testing.T) {
	f := newWorkDirFixture(t)
	path := filepath.Join(t.TempDir(), "session.jsonl")
	stage := func(dir string) {
		writeTranscript(t, path, claudeTool(dir, "Edit", map[string]any{"file_path": filepath.Join(dir, "source.go")}))
	}
	now := time.Now()
	assertAt := func(after time.Duration, checkout string) {
		t.Helper()
		if got := f.s.sidebarWorkDir(path, "claude", f.repo, now.Add(after)); got.Checkout != checkout {
			t.Fatalf("checkout at %v = %q, want %q", after, got.Checkout, checkout)
		}
	}
	stage(f.repo)
	assertAt(0, f.repo)
	stage(f.other)
	assertAt(time.Second, f.repo)
	assertAt(sidebarWorkDirInterval, f.repo)
	stage(f.repo)
	assertAt(sidebarWorkDirInterval+sidebarWorkDirConfirm, f.repo)
	stage(f.wt)
	second := 2*sidebarWorkDirInterval + sidebarWorkDirConfirm
	assertAt(second, f.repo)
	assertAt(second+sidebarWorkDirConfirm-time.Second, f.repo)
	assertAt(second+sidebarWorkDirConfirm, f.wt)
}
