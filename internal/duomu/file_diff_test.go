package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

func runDiffTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(worktreeGitEnv(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func initTestRepo(t *testing.T, dir string) {
	t.Helper()
	runDiffTestGit(t, dir, "init", "-q")
	runDiffTestGit(t, dir, "config", "core.autocrlf", "false")
}

func writeDiffTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func callFileDiff(t *testing.T, s *Server, p string) fileDiffResult {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(p), nil)
	rec := httptest.NewRecorder()
	s.getFileDiff(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", fileDiffPath, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var res fileDiffResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
	}
	return res
}

func TestFileDiffModifiedCleanUntrackedAndMMRevert(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	fPath := filepath.Join(repo, "sub", "app.go")
	orig := "package app\n\nfunc hello() string {\n\treturn \"v1\"\n}\n"
	writeDiffTestFile(t, fPath, []byte(orig))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "initial")

	s := &Server{home: home}

	// Clean file.
	clean := callFileDiff(t, s, fPath)
	if clean.Status != "clean" || clean.Base != "HEAD" || clean.RelPath != "sub/app.go" || clean.Patch != "" {
		t.Fatalf("clean = %+v", clean)
	}

	// Modified file (unstaged edit).
	edited := "package app\n\nfunc hello() string {\n\t// greeting\n\treturn \"v2\"\n}\n"
	writeDiffTestFile(t, fPath, []byte(edited))
	mod := callFileDiff(t, s, fPath)
	if mod.Status != "modified" || mod.Base != "HEAD" || mod.Added != 2 || mod.Removed != 1 || mod.Truncated {
		t.Fatalf("modified = %+v", mod)
	}
	if !strings.Contains(mod.Patch, "--- a/sub/app.go\n+++ b/sub/app.go\n") {
		t.Fatalf("unexpected patch headers:\n%s", mod.Patch)
	}
	// Verify generated patch parses cleanly with git apply --numstat.
	cmd := exec.Command("git", "apply", "--numstat")
	cmd.Dir = repo
	cmd.Stdin = strings.NewReader(mod.Patch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git apply --numstat failed: %v\n%s\npatch:\n%s", err, out, mod.Patch)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(out)), "2\t1\tsub/app.go") {
		t.Fatalf("git apply --numstat = %q", string(out))
	}

	// MM state: stage a change, then revert worktree back to HEAD -> must be clean.
	runDiffTestGit(t, repo, "add", "sub/app.go")
	writeDiffTestFile(t, fPath, []byte(orig))
	mmClean := callFileDiff(t, s, fPath)
	if mmClean.Status != "clean" || mmClean.Patch != "" {
		t.Fatalf("MM reverted to HEAD must be clean, got %+v", mmClean)
	}

	// Untracked non-empty file.
	newFile := filepath.Join(repo, "sub", "new.txt")
	writeDiffTestFile(t, newFile, []byte("line1\nline2\nline3\n"))
	untracked := callFileDiff(t, s, newFile)
	if untracked.Status != "untracked" || untracked.Base != "" || untracked.Added != 3 || untracked.Removed != 0 {
		t.Fatalf("untracked = %+v", untracked)
	}
	if !strings.Contains(untracked.Patch, "--- /dev/null\n+++ b/sub/new.txt\n@@ -0,0 +1,3 @@\n") {
		t.Fatalf("unexpected untracked patch:\n%s", untracked.Patch)
	}

	// Untracked 0-byte file -> empty diff, no error.
	emptyFile := filepath.Join(repo, "empty.txt")
	writeDiffTestFile(t, emptyFile, nil)
	emptyRes := callFileDiff(t, s, emptyFile)
	if emptyRes.Status != "untracked" || emptyRes.Added != 0 || emptyRes.Removed != 0 || emptyRes.Patch != "" {
		t.Fatalf("empty untracked = %+v", emptyRes)
	}

	// Non-Git directory.
	outside := filepath.Join(home, "notes", "readme.txt")
	writeDiffTestFile(t, outside, []byte("hello\n"))
	if res := callFileDiff(t, s, outside); res.Status != "not_repo" {
		t.Fatalf("outside git repo = %+v, want not_repo", res)
	}
}

func TestFileDiffUnbornHeadRepo(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "unborn")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	// R3 P1 #3: fresh git init with zero commits; untracked file in subdirectory
	// must NOT fail on ls-tree HEAD exit 128.
	subFile := filepath.Join(repo, "dir", "nested", "hello.txt")
	writeDiffTestFile(t, subFile, []byte("alpha\nbeta\n"))

	s := &Server{home: home}
	res := callFileDiff(t, s, subFile)
	if res.Status != "untracked" || res.Base != "" || res.Added != 2 || res.Removed != 0 {
		t.Fatalf("unborn repo untracked in subdir = %+v", res)
	}

	// Stage the file before first commit -> modified vs empty HEAD.
	runDiffTestGit(t, repo, "add", "dir/nested/hello.txt")
	staged := callFileDiff(t, s, subFile)
	if staged.Status != "modified" || staged.Base != "HEAD" || staged.Added != 2 || staged.Removed != 0 {
		t.Fatalf("unborn repo staged = %+v", staged)
	}
}

func TestFileDiffZeroExternalExecutionAndZeroIndexWrite(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	marker := filepath.Join(home, "pwned.marker")
	hookScript := filepath.Join(home, "evil.sh")
	scriptBody := fmt.Sprintf("#!/bin/sh\necho ran >> %q\ncat\n", marker)
	if err := os.WriteFile(hookScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	hooksDir := filepath.Join(home, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeDiffTestFile(t, filepath.Join(hooksDir, "fsmonitor-watchman"), []byte(scriptBody))
	_ = os.Chmod(filepath.Join(hooksDir, "fsmonitor-watchman"), 0o755)

	writeDiffTestFile(t, filepath.Join(repo, ".gitattributes"), []byte("filtered.txt filter=x diff=x\n"))
	writeDiffTestFile(t, filepath.Join(repo, "filtered.txt"), []byte("one\n"))
	writeDiffTestFile(t, filepath.Join(repo, "plain.txt"), []byte("hello\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// Configure hostile filter, external diff, textconv, fsmonitor, hooks, protocol.
	runDiffTestGit(t, repo, "config", "filter.x.clean", hookScript)
	runDiffTestGit(t, repo, "config", "filter.x.smudge", hookScript)
	runDiffTestGit(t, repo, "config", "filter.x.process", hookScript)
	runDiffTestGit(t, repo, "config", "diff.external", hookScript)
	runDiffTestGit(t, repo, "config", "diff.x.textconv", hookScript)
	runDiffTestGit(t, repo, "config", "core.fsmonitor", hookScript)
	runDiffTestGit(t, repo, "config", "core.hooksPath", hooksDir)
	runDiffTestGit(t, repo, "config", "protocol.ext.allow", "always")

	writeDiffTestFile(t, filepath.Join(repo, "filtered.txt"), []byte("two\n"))
	writeDiffTestFile(t, filepath.Join(repo, "plain.txt"), []byte("hello\nworld\n"))

	// Snapshot .git/index stat before requests.
	indexPath := filepath.Join(repo, ".git", "index")
	beforeInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeStat := beforeInfo.Sys().(*syscall.Stat_t)

	s := &Server{home: home}
	if res := callFileDiff(t, s, filepath.Join(repo, "filtered.txt")); res.Status != "not_repo" {
		t.Fatalf("filtered file must return not_repo, got %+v", res)
	}
	plainRes := callFileDiff(t, s, filepath.Join(repo, "plain.txt"))
	if plainRes.Status != "modified" || plainRes.Added != 1 || plainRes.Removed != 0 {
		t.Fatalf("plain file = %+v", plainRes)
	}

	// Marker must never have been created.
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("external git command/filter/hook executed! marker exists: %s", marker)
	}
	// .git/index must be untouched (mtime, size, inode) and no index.lock left.
	afterInfo, err := os.Stat(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	afterStat := afterInfo.Sys().(*syscall.Stat_t)
	if beforeInfo.ModTime() != afterInfo.ModTime() || beforeInfo.Size() != afterInfo.Size() || beforeStat.Ino != afterStat.Ino {
		t.Fatalf(".git/index mutated: before=(%v,%d,%d) after=(%v,%d,%d)",
			beforeInfo.ModTime(), beforeInfo.Size(), beforeStat.Ino,
			afterInfo.ModTime(), afterInfo.Size(), afterStat.Ino)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "index.lock")); !os.IsNotExist(err) {
		t.Fatalf(".git/index.lock should not exist")
	}
}

func TestFileDiffPartialCloneFailClosed(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "partial")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	f := filepath.Join(repo, "a.txt")
	writeDiffTestFile(t, f, []byte("v1\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	writeDiffTestFile(t, f, []byte("v2\n"))

	s := &Server{home: home}
	// Verify normal repo works first.
	if res := callFileDiff(t, s, f); res.Status != "modified" {
		t.Fatalf("before partialclone flag = %+v", res)
	}
	// Configure promisor remote -> must fail-closed not_repo without touching transport.
	runDiffTestGit(t, repo, "config", "remote.origin.promisor", "true")
	if res := callFileDiff(t, s, f); res.Status != "not_repo" {
		t.Fatalf("promisor repo must return not_repo, got %+v", res)
	}
	runDiffTestGit(t, repo, "config", "--unset", "remote.origin.promisor")

	// Promisor pack marker file -> must fail-closed not_repo.
	promisorFile := filepath.Join(repo, ".git", "objects", "pack", "pack-dummy.promisor")
	writeDiffTestFile(t, promisorFile, nil)
	if res := callFileDiff(t, s, f); res.Status != "not_repo" {
		t.Fatalf("promisor pack repo must return not_repo, got %+v", res)
	}
}

func TestFileDiffLiteralPathspecsAndCheckIgnore(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	writeDiffTestFile(t, filepath.Join(repo, ".gitignore"), []byte("ignored.md\n:(top)ignored.md\n-ignored.txt\n"))
	writeDiffTestFile(t, filepath.Join(repo, "a[1].txt"), []byte("old\n"))
	writeDiffTestFile(t, filepath.Join(repo, "a1.txt"), []byte("sibling\n"))
	writeDiffTestFile(t, filepath.Join(repo, "..name"), []byte("dotdot-old\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// Modify a[1].txt and ..name; keep a1.txt clean.
	writeDiffTestFile(t, filepath.Join(repo, "a[1].txt"), []byte("new\n"))
	writeDiffTestFile(t, filepath.Join(repo, "..name"), []byte("dotdot-new\n"))
	// Create untracked magic-prefix & leading-dash files (ignored and non-ignored).
	writeDiffTestFile(t, filepath.Join(repo, ":(top)ignored.md"), []byte("secret\n"))
	writeDiffTestFile(t, filepath.Join(repo, ":(top)visible.md"), []byte("visible\n"))
	writeDiffTestFile(t, filepath.Join(repo, "-ignored.txt"), []byte("skip\n"))
	writeDiffTestFile(t, filepath.Join(repo, "-visible.txt"), []byte("keep\n"))

	s := &Server{home: home}

	if res := callFileDiff(t, s, filepath.Join(repo, "a[1].txt")); res.Status != "modified" || res.RelPath != "a[1].txt" || res.Added != 1 || res.Removed != 1 {
		t.Fatalf("a[1].txt = %+v", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, "a1.txt")); res.Status != "clean" {
		t.Fatalf("a1.txt = %+v, want clean", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, "..name")); res.Status != "modified" || res.RelPath != "..name" {
		t.Fatalf("..name = %+v", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, ":(top)ignored.md")); res.Status != "not_repo" {
		t.Fatalf(":(top)ignored.md must be ignored -> not_repo, got %+v", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, ":(top)visible.md")); res.Status != "untracked" || res.RelPath != ":(top)visible.md" {
		t.Fatalf(":(top)visible.md = %+v", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, "-ignored.txt")); res.Status != "not_repo" {
		t.Fatalf("-ignored.txt must be ignored -> not_repo, got %+v", res)
	}
	if res := callFileDiff(t, s, filepath.Join(repo, "-visible.txt")); res.Status != "untracked" || res.RelPath != "-visible.txt" {
		t.Fatalf("-visible.txt = %+v", res)
	}
}

func TestFileDiffSymlinksWorktreesNestedReposGitlinkAndConflicts(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeAlias := filepath.Join(base, "home-alias")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeAlias); err != nil {
		t.Fatal(err)
	}

	outer := filepath.Join(realHome, "outer")
	sibling := filepath.Join(realHome, "sibling")
	for _, d := range []string{outer, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		initTestRepo(t, d)
	}

	writeDiffTestFile(t, filepath.Join(outer, "main.go"), []byte("package main\n"))
	writeDiffTestFile(t, filepath.Join(outer, ".env"), []byte("SECRET=1\n"))
	runDiffTestGit(t, outer, "add", "main.go")
	runDiffTestGit(t, outer, "commit", "-qm", "init outer")
	writeDiffTestFile(t, filepath.Join(outer, "main.go"), []byte("package main\n// edited\n"))

	writeDiffTestFile(t, filepath.Join(sibling, "sub", "s.go"), []byte("package s\n"))
	runDiffTestGit(t, sibling, "add", ".")
	runDiffTestGit(t, sibling, "commit", "-qm", "init sibling")
	writeDiffTestFile(t, filepath.Join(sibling, "sub", "s.go"), []byte("package s\n// edited\n"))

	s := &Server{home: homeAlias}

	// 1. Outer home symlink alias works.
	if res := callFileDiff(t, s, filepath.Join(homeAlias, "outer", "main.go")); res.Status != "modified" || res.Added != 1 {
		t.Fatalf("home alias = %+v", res)
	}

	// 2. Private .env file returns not_repo.
	if res := callFileDiff(t, s, filepath.Join(outer, ".env")); res.Status != "not_repo" {
		t.Fatalf(".env must return not_repo, got %+v", res)
	}

	// 3. Legitimate linked worktree INSIDE outer repo (.claude/worktrees/wt1) works.
	inRepoWT := filepath.Join(outer, ".claude", "worktrees", "wt1")
	runDiffTestGit(t, outer, "worktree", "add", "-q", "-b", "wt-branch", inRepoWT)
	writeDiffTestFile(t, filepath.Join(inRepoWT, "main.go"), []byte("package main\n// wt edit\n"))
	if res := callFileDiff(t, s, filepath.Join(inRepoWT, "main.go")); res.Status != "modified" || res.Added != 1 {
		t.Fatalf("in-repo linked worktree = %+v", res)
	}

	// 4. R3 P1 #2: Independent nested repo inside outer worktree MUST return not_repo.
	nested := filepath.Join(outer, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, nested)
	writeDiffTestFile(t, filepath.Join(nested, "inner.go"), []byte("package inner\n"))
	runDiffTestGit(t, nested, "add", ".")
	runDiffTestGit(t, nested, "commit", "-qm", "init nested")
	writeDiffTestFile(t, filepath.Join(nested, "inner.go"), []byte("package inner\n// mod\n"))
	if res := callFileDiff(t, s, filepath.Join(nested, "inner.go")); res.Status != "not_repo" {
		t.Fatalf("independent nested repo must return not_repo, got %+v", res)
	}

	// 5. In-repo directory symlink jumping to sibling repo -> not_repo.
	dirSym := filepath.Join(outer, "jump-dir")
	if err := os.Symlink(filepath.Join(sibling, "sub"), dirSym); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, filepath.Join(dirSym, "s.go")); res.Status != "not_repo" {
		t.Fatalf("directory symlink to sibling repo must return not_repo, got %+v", res)
	}

	// 6. File-level symlink inside repo -> not_repo.
	fileSym := filepath.Join(outer, "link.go")
	if err := os.Symlink(filepath.Join(sibling, "sub", "s.go"), fileSym); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, fileSym); res.Status != "not_repo" {
		t.Fatalf("file symlink must return not_repo, got %+v", res)
	}

	// 7. Ancestor gitlink (mode 160000 in index) -> not_repo.
	headOID := runDiffTestGit(t, outer, "rev-parse", "HEAD")
	runDiffTestGit(t, outer, "update-index", "--add", "--cacheinfo", "160000,"+headOID+",submod")
	writeDiffTestFile(t, filepath.Join(outer, "submod", "file.txt"), []byte("inside gitlink\n"))
	if res := callFileDiff(t, s, filepath.Join(outer, "submod", "file.txt")); res.Status != "not_repo" {
		t.Fatalf("ancestor gitlink file must return not_repo, got %+v", res)
	}

	// 8. Merge conflict (multi-stage index entry) -> not_repo.
	conflictRepo := filepath.Join(realHome, "conflict")
	if err := os.MkdirAll(conflictRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, conflictRepo)
	cFile := filepath.Join(conflictRepo, "c.txt")
	writeDiffTestFile(t, cFile, []byte("base\n"))
	runDiffTestGit(t, conflictRepo, "add", ".")
	runDiffTestGit(t, conflictRepo, "commit", "-qm", "base")
	runDiffTestGit(t, conflictRepo, "checkout", "-qb", "side")
	writeDiffTestFile(t, cFile, []byte("side\n"))
	runDiffTestGit(t, conflictRepo, "commit", "-qam", "side")
	runDiffTestGit(t, conflictRepo, "checkout", "-q", "-")
	writeDiffTestFile(t, cFile, []byte("main\n"))
	runDiffTestGit(t, conflictRepo, "commit", "-qam", "main")
	// Trigger merge conflict (ignore non-zero exit from conflict, but verify unmerged stages exist).
	cmd := exec.Command("git", "merge", "side")
	cmd.Dir = conflictRepo
	cmd.Env = append(worktreeGitEnv(),
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	_ = cmd.Run()
	if unmerged := runDiffTestGit(t, conflictRepo, "ls-files", "--unmerged"); unmerged == "" {
		t.Fatalf("expected unmerged conflict stages for c.txt after git merge side")
	}
	if res := callFileDiff(t, s, cFile); res.Status != "not_repo" {
		t.Fatalf("conflicted file must return not_repo, got %+v", res)
	}
}

func TestFileDiffBuiltInConversionsAndBinary(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	writeDiffTestFile(t, filepath.Join(repo, ".gitattributes"), []byte(strings.Join([]string{
		"lf-attr.txt text eol=lf",
		"crlf-attr.txt text eol=crlf",
		"ident.txt ident",
		"utf16.txt working-tree-encoding=UTF-16LE",
		"bin-attr.txt binary",
		"nodiff-attr.txt -diff",
	}, "\n")+"\n"))
	writeDiffTestFile(t, filepath.Join(repo, "lf-attr.txt"), []byte("line1\nline2\n"))
	writeDiffTestFile(t, filepath.Join(repo, "crlf-attr.txt"), []byte("line1\nline2\n"))
	writeDiffTestFile(t, filepath.Join(repo, "ident.txt"), []byte("$Id$\n"))
	writeDiffTestFile(t, filepath.Join(repo, "utf16.txt"), []byte("p\x00l\x00a\x00i\x00n\x00\n\x00"))
	writeDiffTestFile(t, filepath.Join(repo, "bin-attr.txt"), []byte("text-like\n"))
	writeDiffTestFile(t, filepath.Join(repo, "nodiff-attr.txt"), []byte("text-like\n"))
	writeDiffTestFile(t, filepath.Join(repo, "nul-head.dat"), []byte("abc\x00def\n"))
	writeDiffTestFile(t, filepath.Join(repo, "nul-wt.dat"), []byte("clean text\n"))
	writeDiffTestFile(t, filepath.Join(repo, "normal.txt"), []byte("a\nb\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// R3 P1 #5: text eol=lf committed as LF, saved as equivalent CRLF in worktree
	// -> must skip as not_repo instead of reporting false modified!
	writeDiffTestFile(t, filepath.Join(repo, "lf-attr.txt"), []byte("line1\r\nline2\r\n"))
	writeDiffTestFile(t, filepath.Join(repo, "nul-head.dat"), []byte("now text\n"))
	writeDiffTestFile(t, filepath.Join(repo, "nul-wt.dat"), []byte("binary\x00now\n"))
	writeDiffTestFile(t, filepath.Join(repo, "normal.txt"), []byte("a\nc\n"))

	s := &Server{home: home}
	for _, tc := range []struct {
		name string
		want string
	}{
		{"lf-attr.txt", "not_repo"},
		{"crlf-attr.txt", "not_repo"},
		{"ident.txt", "not_repo"},
		{"utf16.txt", "not_repo"},
		{"bin-attr.txt", "binary"},
		{"nodiff-attr.txt", "binary"},
		{"nul-head.dat", "binary"},
		{"nul-wt.dat", "binary"},
		{"normal.txt", "modified"},
	} {
		if got := callFileDiff(t, s, filepath.Join(repo, tc.name)); got.Status != tc.want {
			t.Errorf("%s: status=%q want %q (%+v)", tc.name, got.Status, tc.want, got)
		}
	}

	// core.autocrlf=input: pure-LF file works, CRLF worktree file skips as not_repo.
	runDiffTestGit(t, repo, "config", "core.autocrlf", "input")
	if got := callFileDiff(t, s, filepath.Join(repo, "normal.txt")); got.Status != "modified" {
		t.Fatalf("autocrlf=input pure LF = %+v, want modified", got)
	}
	writeDiffTestFile(t, filepath.Join(repo, "normal.txt"), []byte("a\r\nb\r\n"))
	if got := callFileDiff(t, s, filepath.Join(repo, "normal.txt")); got.Status != "not_repo" {
		t.Fatalf("autocrlf=input CRLF = %+v, want not_repo", got)
	}

	// core.autocrlf=true -> always skip as not_repo.
	writeDiffTestFile(t, filepath.Join(repo, "normal.txt"), []byte("a\nc\n"))
	runDiffTestGit(t, repo, "config", "core.autocrlf", "true")
	if got := callFileDiff(t, s, filepath.Join(repo, "normal.txt")); got.Status != "not_repo" {
		t.Fatalf("autocrlf=true = %+v, want not_repo", got)
	}

	// Invalid core.autocrlf value -> fail-closed not_repo.
	runDiffTestGit(t, repo, "config", "core.autocrlf", "bogus-value")
	if got := callFileDiff(t, s, filepath.Join(repo, "normal.txt")); got.Status != "not_repo" {
		t.Fatalf("invalid autocrlf = %+v, want not_repo", got)
	}
}

func TestFileDiffFIFONonBlockingBudgetTruncationAndCancelSemaphore(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	writeDiffTestFile(t, filepath.Join(repo, "ok.txt"), []byte("a\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	writeDiffTestFile(t, filepath.Join(repo, "ok.txt"), []byte("b\n"))

	s := &Server{home: home}

	// 1. FIFO special file must NOT block (O_NONBLOCK + IsRegular gate).
	fifoPath := filepath.Join(repo, "pipe.fifo")
	if err := unix.Mkfifo(fifoPath, 0o644); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	start := time.Now()
	if res := callFileDiff(t, s, fifoPath); res.Status != "not_repo" {
		t.Fatalf("fifo = %+v, want not_repo", res)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("fifo open took too long: %v", time.Since(start))
	}

	// 2. File > 4 MiB -> not_repo.
	bigFile := filepath.Join(repo, "big.txt")
	writeDiffTestFile(t, bigFile, bytesRepeatLine("x", fileDiffInputMax+64))
	if res := callFileDiff(t, s, bigFile); res.Status != "not_repo" {
		t.Fatalf("oversized >4MiB = %+v, want not_repo", res)
	}

	// 3. File > 50,000 lines (within 4 MiB) -> not_repo.
	manyLines := filepath.Join(repo, "many.txt")
	var sb strings.Builder
	for i := 0; i < fileDiffMaxLines+5; i++ {
		sb.WriteString("a\n")
	}
	writeDiffTestFile(t, manyLines, []byte(sb.String()))
	if res := callFileDiff(t, s, manyLines); res.Status != "not_repo" {
		t.Fatalf(">50000 lines = %+v, want not_repo", res)
	}

	// 4. R3 P1 #4: Adversarial two sides near 50k lines with zero common blocks
	// must hit frontier/trace budget fast (well under 1s).
	aLines := make([]splitLine, 10000)
	bLines := make([]splitLine, 10000)
	for i := range aLines {
		aLines[i] = splitLine{text: fmt.Sprintf("old-%d", i)}
		bLines[i] = splitLine{text: fmt.Sprintf("new-%d", i)}
	}
	budgetStart := time.Now()
	_, err := computeMyersOps(context.Background(), aLines, bLines)
	if err != errFileDiffBudget {
		t.Fatalf("adversarial Myers err=%v, want errFileDiffBudget", err)
	}
	if time.Since(budgetStart) > 2*time.Second {
		t.Fatalf("adversarial Myers took too long: %v", time.Since(budgetStart))
	}

	// 5. Context cancellation in Myers + semaphore slot release under concurrency.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := computeMyersOps(canceledCtx, aLines[:2000], bLines[:2000]); err != context.Canceled {
		t.Fatalf("canceled Myers err=%v, want context.Canceled", err)
	}
	// Fire canceled HTTP requests and confirm semaphore drains cleanly to 0.
	for i := 0; i < 6; i++ {
		reqCtx, reqCancel := context.WithCancel(context.Background())
		reqCancel()
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(filepath.Join(repo, "ok.txt")), nil).WithContext(reqCtx)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
	}
	if inUse := len(s.fileDiffSem()); inUse != 0 {
		t.Fatalf("semaphore leaked %d slot(s) after canceled requests", inUse)
	}
	// Normal request must still succeed immediately.
	if res := callFileDiff(t, s, filepath.Join(repo, "ok.txt")); res.Status != "modified" {
		t.Fatalf("after cancel normal request = %+v", res)
	}

	// 6. Patch > 1 MiB truncation: valid UTF-8, exact counts, clean hunk boundary.
	var oldBuf, newBuf strings.Builder
	for i := 0; i < 4000; i++ {
		if i%10 == 0 {
			fmt.Fprintf(&oldBuf, "old-hunk-%04d-%s\n", i, strings.Repeat("甲", 100))
			fmt.Fprintf(&newBuf, "new-hunk-%04d-%s\n", i, strings.Repeat("乙", 100))
		} else {
			fmt.Fprintf(&oldBuf, "ctx-line-%04d\n", i)
			fmt.Fprintf(&newBuf, "ctx-line-%04d\n", i)
		}
	}
	patch, added, removed, truncated, err := buildUnifiedDiff(
		context.Background(), "--- a/big.txt", "+++ b/big.txt",
		[]byte(oldBuf.String()), []byte(newBuf.String()), 8192,
	)
	if err != nil {
		t.Fatalf("buildUnifiedDiff truncated: %v", err)
	}
	if !truncated || added != 400 || removed != 400 {
		t.Fatalf("truncated=%v added=%d removed=%d, want true/400/400", truncated, added, removed)
	}
	if len(patch) > 8192 || !utf8.ValidString(patch) {
		t.Fatalf("patch len=%d validUTF8=%v", len(patch), utf8.ValidString(patch))
	}
	// Clean complete-hunk truncation parses cleanly with git apply --numstat!
	cmd := exec.Command("git", "apply", "--numstat")
	cmd.Dir = repo
	cmd.Stdin = strings.NewReader(patch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("truncated patch failed git apply --numstat: %v\n%s\npatch:\n%s", err, out, patch)
	}
}

func bytesRepeatLine(ch string, total int) []byte {
	line := strings.Repeat(ch, 1023) + "\n"
	n := (total + len(line) - 1) / len(line)
	return []byte(strings.Repeat(line, n))
}

func TestFileDiffHubForwardAndLegacyNode404(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	f := filepath.Join(repo, "hello.txt")
	writeDiffTestFile(t, f, []byte("a\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	writeDiffTestFile(t, f, []byte("a\nb\n"))

	// Modern node serving NodeRoutes().
	nodeSrv := &Server{home: home, node: true}
	nodeHTTP := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeHTTP.Close()

	// Legacy node without /api/file/diff (plain-text 404).
	legacyHTTP := httptest.NewServer(http.NewServeMux())
	defer legacyHTTP.Close()

	h := newTestFleetHub(t, map[string]*httptest.Server{
		"node-new":    nodeHTTP,
		"node-legacy": legacyHTTP,
	})

	// Forward to modern node.
	req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?machine=node-new&path="+url.QueryEscape(f), nil)
	rec := httptest.NewRecorder()
	h.routed(h.getFileDiff)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("forwarded modern node status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res fileDiffResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode forwarded: %v", err)
	}
	if res.Status != "modified" || res.Added != 1 {
		t.Fatalf("forwarded result = %+v", res)
	}

	// Forward to legacy node -> plain-text 404 passes through for silent frontend degradation.
	req2 := httptest.NewRequest(http.MethodGet, fileDiffPath+"?machine=node-legacy&path="+url.QueryEscape(f), nil)
	rec2 := httptest.NewRecorder()
	h.routed(h.getFileDiff)(rec2, req2)
	if rec2.Code != http.StatusNotFound || strings.HasPrefix(rec2.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("legacy node status=%d ct=%q body=%q", rec2.Code, rec2.Header().Get("Content-Type"), rec2.Body.String())
	}
}

func newTestFleetHub(t *testing.T, nodes map[string]*httptest.Server) *Server {
	t.Helper()
	t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
	hubHome := t.TempDir()
	herdr := newHerdr(filepath.Join(hubHome, "missing.sock"), "hub", hubHome)
	for id, ts := range nodes {
		targetURL, err := url.Parse(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		baseTransport := ts.Client().Transport
		herdr.attach(&Machine{
			ID:     id,
			Name:   id,
			Online: true,
			client: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					clone := req.Clone(req.Context())
					clone.URL.Scheme = targetURL.Scheme
					clone.URL.Host = targetURL.Host
					clone.RequestURI = ""
					return baseTransport.RoundTrip(clone)
				}),
			},
		})
	}
	return &Server{home: hubHome, herdr: herdr}
}
