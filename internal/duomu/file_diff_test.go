package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// ------------------------------------------------ R1 P1 targeted regressions

func TestFileDiffR1P1GitCapabilityAndPackReadDirFailClosed(t *testing.T) {
	for _, tc := range []struct {
		out       string
		wantMaj   int
		wantMin   int
		wantOK    bool
		supported bool
	}{
		{"git version 2.27.0", 2, 27, true, false},
		{"git version 2.36.9", 2, 36, true, false},
		{"git version 2.37.0", 2, 37, true, true},
		{"git version 2.45.0", 2, 45, true, true},
		{"invalid", 0, 0, false, false},
	} {
		maj, min, ok := parseGitVersion(tc.out)
		if ok != tc.wantOK || maj != tc.wantMaj || min != tc.wantMin {
			t.Fatalf("parseGitVersion(%q) = (%d, %d, %v), want (%d, %d, %v)", tc.out, maj, min, ok, tc.wantMaj, tc.wantMin, tc.wantOK)
		}
		gotSupported := ok && (maj > 2 || (maj == 2 && min >= 37))
		if gotSupported != tc.supported {
			t.Fatalf("git version %q supported=%v, want %v", tc.out, gotSupported, tc.supported)
		}
	}

	// Host git must pass empirical capability probe.
	fileDiffResetGitCapCache()
	if capInfo, ok := fileDiffCheckGitCapability(context.Background()); !ok || !capInfo.supported {
		t.Fatalf("host git capability probe failed: %+v ok=%v", capInfo, ok)
	}

	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	f := filepath.Join(repo, "a.txt")
	writeDiffTestFile(t, f, []byte("old\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	writeDiffTestFile(t, f, []byte("new\n"))

	s := &Server{home: home}

	// Simulated unsupported old Git -> handler fails closed with not_repo.
	fileDiffGitCapMu.Lock()
	fileDiffGitCapProbeHook = func(context.Context) fileDiffGitCap { return fileDiffGitCap{supported: false} }
	fileDiffGitCapMu.Unlock()
	fileDiffResetGitCapCache()
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffGitCapProbeHook = nil
		fileDiffGitCapMu.Unlock()
		fileDiffResetGitCapCache()
	}()
	if res := callFileDiff(t, s, f); res.Status != "not_repo" {
		t.Fatalf("unsupported old git must fail closed with not_repo, got %+v", res)
	}

	// Restore real capability probe and verify objects/pack ReadDir error fails closed.
	fileDiffGitCapMu.Lock()
	fileDiffGitCapProbeHook = nil
	fileDiffGitCapMu.Unlock()
	fileDiffResetGitCapCache()
	packPath := filepath.Join(repo, ".git", "objects", "pack")
	if err := os.RemoveAll(packPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packPath, []byte("not-a-dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, f); res.Status != "not_repo" {
		t.Fatalf("unreadable/non-dir objects/pack must fail closed with not_repo, got %+v", res)
	}
}

func TestFileDiffR1P2AncestorSymlinkAboveRepoRoot(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	linkHome := filepath.Join(base, "link-home")
	outer := filepath.Join(realHome, "outer")
	parentDir := filepath.Join(realHome, "other-parent")
	sibling := filepath.Join(parentDir, "sibling-repo")
	for _, d := range []string{outer, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}

	initTestRepo(t, outer)
	writeDiffTestFile(t, filepath.Join(outer, "a.txt"), []byte("v1\n"))
	runDiffTestGit(t, outer, "add", ".")
	runDiffTestGit(t, outer, "commit", "-qm", "init outer")
	writeDiffTestFile(t, filepath.Join(outer, "a.txt"), []byte("v2\n"))

	initTestRepo(t, sibling)
	writeDiffTestFile(t, filepath.Join(sibling, "s.txt"), []byte("s1\n"))
	runDiffTestGit(t, sibling, "add", ".")
	runDiffTestGit(t, sibling, "commit", "-qm", "init sibling")
	writeDiffTestFile(t, filepath.Join(sibling, "s.txt"), []byte("s2\n"))

	// Symlink inside outer repo pointing to parentDir so sibling-repo itself is
	// a real directory while its ancestor inside outer is a symlink.
	if err := os.MkdirAll(filepath.Join(outer, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(parentDir, filepath.Join(outer, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	// Symlink inside home above a repo root.
	if err := os.Symlink(parentDir, filepath.Join(realHome, "link-parent")); err != nil {
		t.Fatal(err)
	}
	// Legitimate linked worktree inside outer repo.
	wtDir := filepath.Join(outer, ".worktrees", "wt1")
	runDiffTestGit(t, outer, "worktree", "add", "-q", "-b", "wt1-branch", wtDir)
	writeDiffTestFile(t, filepath.Join(wtDir, "a.txt"), []byte("wt-edit\n"))

	s := &Server{home: linkHome}

	// 1. Ancestor symlink inside outer repo -> must reject as not_repo.
	if res := callFileDiff(t, s, filepath.Join(linkHome, "outer", "sub", "link", "sibling-repo", "s.txt")); res.Status != "not_repo" {
		t.Fatalf("in-workspace ancestor symlink into sibling repo must return not_repo, got %+v", res)
	}
	// 2. Ancestor symlink above repo root inside home -> must reject as not_repo.
	if res := callFileDiff(t, s, filepath.Join(linkHome, "link-parent", "sibling-repo", "s.txt")); res.Status != "not_repo" {
		t.Fatalf("symlink ancestor above repo root must return not_repo, got %+v", res)
	}
	// 3. Trusted outer home alias -> still works.
	if res := callFileDiff(t, s, filepath.Join(linkHome, "outer", "a.txt")); res.Status != "modified" {
		t.Fatalf("trusted outer home alias must return modified, got %+v", res)
	}
	// 4. Legitimate linked worktree -> still works.
	if res := callFileDiff(t, s, filepath.Join(linkHome, "outer", ".worktrees", "wt1", "a.txt")); res.Status != "modified" {
		t.Fatalf("linked worktree must return modified, got %+v", res)
	}
}

func TestFileDiffR1P3LegacyCRLFAttr(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	writeDiffTestFile(t, filepath.Join(repo, ".gitattributes"), []byte(strings.Join([]string{
		"legacy-crlf.txt crlf",
		"legacy-input.txt crlf=input",
		"legacy-unset.txt -crlf",
		"legacy-bogus.txt crlf=bogus",
	}, "\n")+"\n"))
	for _, name := range []string{"legacy-crlf.txt", "legacy-input.txt", "legacy-unset.txt", "legacy-bogus.txt"} {
		writeDiffTestFile(t, filepath.Join(repo, name), []byte("line1\nline2\n"))
	}
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// Equivalent CRLF in worktree for crlf and crlf=input must skip (not_repo), not report whole-file diff!
	writeDiffTestFile(t, filepath.Join(repo, "legacy-crlf.txt"), []byte("line1\r\nline2\r\n"))
	writeDiffTestFile(t, filepath.Join(repo, "legacy-input.txt"), []byte("line1\r\nline2\r\n"))
	writeDiffTestFile(t, filepath.Join(repo, "legacy-unset.txt"), []byte("line1\r\nline2\r\n"))
	writeDiffTestFile(t, filepath.Join(repo, "legacy-bogus.txt"), []byte("line1\nline3\n"))

	s := &Server{home: home}
	for _, tc := range []struct {
		name string
		want string
	}{
		{"legacy-crlf.txt", "not_repo"},
		{"legacy-input.txt", "not_repo"},
		{"legacy-unset.txt", "modified"},
		{"legacy-bogus.txt", "not_repo"},
	} {
		if res := callFileDiff(t, s, filepath.Join(repo, tc.name)); res.Status != tc.want {
			t.Errorf("%s: status=%q want %q (%+v)", tc.name, res.Status, tc.want, res)
		}
	}

	// Pure LF edit under crlf / crlf=input still diffs cleanly.
	writeDiffTestFile(t, filepath.Join(repo, "legacy-crlf.txt"), []byte("line1\nline2-lf\n"))
	writeDiffTestFile(t, filepath.Join(repo, "legacy-input.txt"), []byte("line1\nline2-lf\n"))
	for _, name := range []string{"legacy-crlf.txt", "legacy-input.txt"} {
		if res := callFileDiff(t, s, filepath.Join(repo, name)); res.Status != "modified" {
			t.Errorf("%s pure LF edit: got %+v, want modified", name, res)
		}
	}
}

func TestFileDiffR1P4UnreadableIgnoreRulesFailClosed(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	writeDiffTestFile(t, filepath.Join(repo, "tracked.txt"), []byte("ok\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	secret := filepath.Join(repo, "sub", "secret.log")
	writeDiffTestFile(t, secret, []byte("top-secret\n"))
	s := &Server{home: home}

	// Baseline: readable repo with no ignore rule marks it untracked.
	if res := callFileDiff(t, s, secret); res.Status != "untracked" {
		t.Fatalf("baseline untracked = %+v", res)
	}

	// 1. Directory at sub/.gitignore (fails even as root) -> fail closed not_repo.
	subIgnore := filepath.Join(repo, "sub", ".gitignore")
	if err := os.Mkdir(subIgnore, 0o755); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, secret); res.Status != "not_repo" {
		t.Fatalf("directory .gitignore must fail closed with not_repo, got %+v", res)
	}
	if err := os.Remove(subIgnore); err != nil {
		t.Fatal(err)
	}

	// 2. Dangling symlink at .gitignore -> fail closed not_repo.
	rootIgnore := filepath.Join(repo, ".gitignore")
	if err := os.Symlink(filepath.Join(repo, "missing-ignore-target"), rootIgnore); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, secret); res.Status != "not_repo" {
		t.Fatalf("symlink .gitignore must fail closed with not_repo, got %+v", res)
	}
	if err := os.Remove(rootIgnore); err != nil {
		t.Fatal(err)
	}

	// 3. Unreadable 0000 .gitignore (when non-root) -> fail closed not_repo.
	if os.Geteuid() != 0 {
		writeDiffTestFile(t, rootIgnore, []byte("*.log\n"))
		if err := os.Chmod(rootIgnore, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(rootIgnore, 0o644)
		if res := callFileDiff(t, s, secret); res.Status != "not_repo" {
			t.Fatalf("chmod 000 .gitignore must fail closed with not_repo, got %+v", res)
		}
		_ = os.Chmod(rootIgnore, 0o644)
		_ = os.Remove(rootIgnore)
	}

	// 4. Unreadable .git/info/exclude (replaced with directory) -> fail closed not_repo.
	infoExclude := filepath.Join(repo, ".git", "info", "exclude")
	_ = os.Remove(infoExclude)
	if err := os.Mkdir(infoExclude, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(infoExclude)
	if res := callFileDiff(t, s, secret); res.Status != "not_repo" {
		t.Fatalf("unreadable info/exclude must fail closed with not_repo, got %+v", res)
	}
}

type blockingTestReader struct {
	enteredOnce sync.Once
	entered     chan struct{}
	release     chan struct{}
}

func (b *blockingTestReader) Read(p []byte) (int, error) {
	b.enteredOnce.Do(func() { close(b.entered) })
	<-b.release
	return 0, io.EOF
}
func (b *blockingTestReader) Close() error                    { return nil }
func (b *blockingTestReader) SetReadDeadline(time.Time) error { return nil }

func TestFileDiffR1P5CapProbeCancelAndInFlightSlotHandoff(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	slow1 := filepath.Join(repo, "slow1.txt")
	slow2 := filepath.Join(repo, "slow2.txt")
	fast := filepath.Join(repo, "fast.txt")
	for _, p := range []string{slow1, slow2, fast} {
		writeDiffTestFile(t, p, []byte("a\n"))
	}
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	for _, p := range []string{slow1, slow2, fast} {
		writeDiffTestFile(t, p, []byte("a\nb\n"))
	}

	s := &Server{home: home}

	// Part A: Request cancelled while first-time Git capability probe is blocked
	// returns promptly instead of blocking on sync.Once.
	probeRelease := make(chan struct{})
	probeStarted := make(chan struct{})
	var probeStartOnce sync.Once
	fileDiffGitCapMu.Lock()
	fileDiffGitCapProbeHook = func(context.Context) fileDiffGitCap {
		probeStartOnce.Do(func() { close(probeStarted) })
		<-probeRelease
		return fileDiffGitCap{supported: true}
	}
	fileDiffGitCapMu.Unlock()
	fileDiffResetGitCapCache()
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffGitCapProbeHook = nil
		fileDiffReadHook = nil
		fileDiffGitCapMu.Unlock()
		fileDiffResetGitCapCache()
	}()

	ctxProbe, cancelProbe := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelProbe()
	start := time.Now()
	reqProbe := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(fast), nil).WithContext(ctxProbe)
	recProbe := httptest.NewRecorder()
	s.getFileDiff(recProbe, reqProbe)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("cancelled request waited %v on blocked capability probe", elapsed)
	}
	<-probeStarted
	close(probeRelease)
	// Restore real capability probe for Part B.
	fileDiffGitCapMu.Lock()
	fileDiffGitCapProbeHook = nil
	fileDiffGitCapMu.Unlock()
	fileDiffResetGitCapCache()
	if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
		t.Fatal("real capability probe failed")
	}

	// Part B: Occupy both concurrency slots on the same Server with blocked reads,
	// cancel request #1 mid-flight, verify slot is released and request #3 takes over!
	r1 := &blockingTestReader{entered: make(chan struct{}), release: make(chan struct{})}
	r2 := &blockingTestReader{entered: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-r1.release:
		default:
			close(r1.release)
		}
		select {
		case <-r2.release:
		default:
			close(r2.release)
		}
	}()

	fileDiffGitCapMu.Lock()
	fileDiffReadHook = func(ctx context.Context, p string, f *os.File, limit int) ([]byte, error) {
		switch filepath.Base(p) {
		case "slow1.txt":
			return readFileBounded(ctx, r1, limit)
		case "slow2.txt":
			return readFileBounded(ctx, r2, limit)
		default:
			return readFileBounded(ctx, f, limit)
		}
	}
	fileDiffGitCapMu.Unlock()

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	done1 := make(chan fileDiffResult, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(slow1), nil).WithContext(ctx1)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
		var res fileDiffResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		done1 <- res
	}()
	done2 := make(chan fileDiffResult, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(slow2), nil).WithContext(ctx2)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
		var res fileDiffResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		done2 <- res
	}()

	// Wait until BOTH slow requests are genuinely inside their blocked reads and holding both slots.
	<-r1.entered
	<-r2.entered
	if used := len(s.fileDiffSem()); used != fileDiffConcurrency {
		t.Fatalf("expected %d slots occupied, got %d", fileDiffConcurrency, used)
	}

	// Launch 3rd request; it must wait while both slots are held.
	done3 := make(chan fileDiffResult, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(fast), nil)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
		var res fileDiffResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		done3 <- res
	}()
	select {
	case res := <-done3:
		t.Fatalf("3rd request unexpectedly bypassed full semaphore: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}

	// Cancel req #1 mid-flight: req #1 returns immediately AND req #3 takes over the freed slot!
	cancel1()
	select {
	case res1 := <-done1:
		if res1.Status != "not_repo" {
			t.Fatalf("cancelled req1 status=%q, want not_repo", res1.Status)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("cancelled req1 did not return promptly from blocked read")
	}
	select {
	case res3 := <-done3:
		if res3.Status != "modified" || res3.Added != 1 {
			t.Fatalf("req3 after slot handoff = %+v, want modified/+1", res3)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("req3 did not acquire freed slot after req1 cancellation")
	}

	// Release slow readers and cancel req #2; verify both handler and I/O semaphores drain to 0.
	cancel2()
	close(r1.release)
	close(r2.release)
	<-done2
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(s.fileDiffSem()) == 0 && len(s.fileDiffIOSem()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("semaphores did not drain: handler=%d io=%d", len(s.fileDiffSem()), len(s.fileDiffIOSem()))
}

// ------------------------------------------------ R2 P1 targeted regressions

func TestFileDiffR2P1DirectorySwapAndBrokenOuterDotGit(t *testing.T) {
	home := t.TempDir()
	repoA := filepath.Join(home, "repoA")
	repoB := filepath.Join(home, "repoB")
	repoOld := filepath.Join(home, "repoOld")
	for _, d := range []string{repoA, repoB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		initTestRepo(t, d)
	}
	writeDiffTestFile(t, filepath.Join(repoA, "a.txt"), []byte("repoA-v1\n"))
	runDiffTestGit(t, repoA, "add", ".")
	runDiffTestGit(t, repoA, "commit", "-qm", "init A")
	writeDiffTestFile(t, filepath.Join(repoA, "a.txt"), []byte("repoA-v2\n"))

	writeDiffTestFile(t, filepath.Join(repoB, "a.txt"), []byte("repoB-v1\n"))
	runDiffTestGit(t, repoB, "add", ".")
	runDiffTestGit(t, repoB, "commit", "-qm", "init B")
	writeDiffTestFile(t, filepath.Join(repoB, "a.txt"), []byte("repoB-v2\n"))

	s := &Server{home: home}

	// 1. Concurrent directory swap right after leaf openat -> (dev, ino) mismatch -> not_repo.
	var swapOnce sync.Once
	fileDiffGitCapMu.Lock()
	fileDiffAfterOpenHook = func(_ context.Context, canonicalPath string) {
		if filepath.Base(canonicalPath) == "a.txt" {
			swapOnce.Do(func() {
				_ = os.Rename(repoA, repoOld)
				_ = os.Rename(repoB, repoA)
			})
		}
	}
	fileDiffGitCapMu.Unlock()
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffAfterOpenHook = nil
		fileDiffGitCapMu.Unlock()
	}()
	if res := callFileDiff(t, s, filepath.Join(repoA, "a.txt")); res.Status != "not_repo" {
		t.Fatalf("concurrent directory swap must fail closed with not_repo, got %+v", res)
	}
	fileDiffGitCapMu.Lock()
	fileDiffAfterOpenHook = nil
	fileDiffGitCapMu.Unlock()

	// 2. Broken / unparseable outer .git marker must fail closed and NEVER allow inner repo.
	outerBroken := filepath.Join(home, "outer-broken")
	innerRepo := filepath.Join(outerBroken, "inner")
	if err := os.MkdirAll(innerRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	// Corrupted gitfile pointing to a nonexistent gitdir so rev-parse fails on outerBroken.
	writeDiffTestFile(t, filepath.Join(outerBroken, ".git"), []byte("gitdir: /nonexistent/broken-gitdir\n"))
	initTestRepo(t, innerRepo)
	innerFile := filepath.Join(innerRepo, "f.txt")
	writeDiffTestFile(t, innerFile, []byte("v1\n"))
	runDiffTestGit(t, innerRepo, "add", ".")
	runDiffTestGit(t, innerRepo, "commit", "-qm", "init inner")
	writeDiffTestFile(t, innerFile, []byte("v2\n"))

	if res := callFileDiff(t, s, innerFile); res.Status != "not_repo" {
		t.Fatalf("broken outer .git marker must fail closed with not_repo, got %+v", res)
	}
}

func TestFileDiffR2P2RelativeExcludesMidReadFailureAndWhitespaceStderr(t *testing.T) {
	// 1. fileDiffCappedStderr tracks whitespace-only output AND truncation.
	ws := &fileDiffCappedStderr{remaining: 8}
	_, _ = ws.Write([]byte("   \n"))
	if !ws.sawAny || ws.truncated {
		t.Fatalf("whitespace stderr: sawAny=%v truncated=%v, want true/false", ws.sawAny, ws.truncated)
	}
	trunc := &fileDiffCappedStderr{remaining: 4}
	_, _ = trunc.Write([]byte("123456"))
	if !trunc.sawAny || !trunc.truncated {
		t.Fatalf("truncated stderr: sawAny=%v truncated=%v, want true/true", trunc.sawAny, trunc.truncated)
	}

	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	writeDiffTestFile(t, filepath.Join(repo, "tracked.txt"), []byte("ok\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// 2. Relative core.excludesFile resolved against repo root (not server cwd).
	relExcludes := filepath.Join("rules", "my-ignore")
	writeDiffTestFile(t, filepath.Join(repo, relExcludes), []byte("*.secret\n"))
	runDiffTestGit(t, repo, "config", "core.excludesFile", relExcludes)

	secretFile := filepath.Join(repo, "data.secret")
	normalFile := filepath.Join(repo, "note.txt")
	writeDiffTestFile(t, secretFile, []byte("secret\n"))
	writeDiffTestFile(t, normalFile, []byte("hello\n"))

	s := &Server{home: home}
	if res := callFileDiff(t, s, secretFile); res.Status != "not_repo" {
		t.Fatalf("relative excludesFile ignored file = %+v, want not_repo", res)
	}
	if res := callFileDiff(t, s, normalFile); res.Status != "untracked" {
		t.Fatalf("relative excludesFile non-ignored file = %+v, want untracked", res)
	}

	// Make the relative excludesFile unreadable (directory at repo/rules/my-ignore) -> fail closed!
	if err := os.Remove(filepath.Join(repo, relExcludes)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, relExcludes), 0o755); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, normalFile); res.Status != "not_repo" {
		t.Fatalf("unreadable relative excludesFile must fail closed with not_repo, got %+v", res)
	}
	_ = os.Remove(filepath.Join(repo, relExcludes))
	writeDiffTestFile(t, filepath.Join(repo, relExcludes), []byte("*.secret\n"))

	// 3. Mid-read I/O failure after byte 1 of .gitignore -> fail closed (not untracked).
	writeDiffTestFile(t, filepath.Join(repo, ".gitignore"), []byte("# header\n*.ignored\n"))
	fileDiffGitCapMu.Lock()
	fileDiffIgnoreReadHook = func(_ context.Context, name string, r io.Reader, _ int) error {
		if filepath.Base(name) == ".gitignore" {
			var b [1]byte
			_, _ = r.Read(b[:]) // first byte succeeds
			return errors.New("simulated EIO mid-read")
		}
		_, err := io.Copy(io.Discard, r)
		return err
	}
	fileDiffGitCapMu.Unlock()
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffIgnoreReadHook = nil
		fileDiffGitCapMu.Unlock()
	}()
	if res := callFileDiff(t, s, normalFile); res.Status != "not_repo" {
		t.Fatalf("mid-read failure on .gitignore must fail closed with not_repo, got %+v", res)
	}
}

func TestFileDiffR2P3MetadataAndIgnorePhaseCancelSlotHandoff(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	slow1 := filepath.Join(repo, "meta1.txt")
	slow2 := filepath.Join(repo, "meta2.txt")
	fast := filepath.Join(repo, "fast.txt")
	for _, p := range []string{slow1, slow2, fast} {
		writeDiffTestFile(t, p, []byte("a\n"))
	}
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	for _, p := range []string{slow1, slow2, fast} {
		writeDiffTestFile(t, p, []byte("a\nb\n"))
	}
	untracked1 := filepath.Join(repo, "ign1.txt")
	untracked2 := filepath.Join(repo, "ign2.txt")
	writeDiffTestFile(t, filepath.Join(repo, ".gitignore"), []byte("*.tmp\n"))
	writeDiffTestFile(t, untracked1, []byte("u1\n"))
	writeDiffTestFile(t, untracked2, []byte("u2\n"))

	s := &Server{home: home}
	if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
		t.Fatal("capability probe failed")
	}
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffMetaHook = nil
		fileDiffIgnoreReadHook = nil
		fileDiffGitCapMu.Unlock()
	}()

	// Phase A: Block 2 requests in metadata/open phase (before leaf Stat),
	// cancel #1 mid-flight -> #1 returns promptly, releases handler slot, #3 succeeds!
	entered1, entered2 := make(chan struct{}), make(chan struct{})
	releaseMeta := make(chan struct{})
	var o1, o2 sync.Once
	fileDiffGitCapMu.Lock()
	fileDiffMetaHook = func(_ context.Context, p string) {
		switch filepath.Base(p) {
		case "meta1.txt":
			o1.Do(func() { close(entered1) })
			<-releaseMeta
		case "meta2.txt":
			o2.Do(func() { close(entered2) })
			<-releaseMeta
		}
	}
	fileDiffGitCapMu.Unlock()

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel1()
	defer cancel2()

	done1, done2, done3 := make(chan fileDiffResult, 1), make(chan fileDiffResult, 1), make(chan fileDiffResult, 1)
	fire := func(ctx context.Context, p string, ch chan<- fileDiffResult) {
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(p), nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
		var res fileDiffResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		ch <- res
	}
	go fire(ctx1, slow1, done1)
	go fire(ctx2, slow2, done2)
	<-entered1
	<-entered2

	go fire(context.Background(), fast, done3)
	select {
	case res := <-done3:
		t.Fatalf("3rd request bypassed full handler slots during metadata block: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}

	cancel1()
	select {
	case res1 := <-done1:
		if res1.Status != "not_repo" {
			t.Fatalf("cancelled metadata req1 = %+v, want not_repo", res1)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("cancelled metadata req1 did not return promptly")
	}
	select {
	case res3 := <-done3:
		if res3.Status != "modified" {
			t.Fatalf("req3 after metadata cancel handoff = %+v, want modified", res3)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("req3 did not acquire freed handler slot after metadata cancel")
	}
	// Background blocked goroutines still hold independent ioSem until released.
	if ioUsed := len(s.fileDiffIOSem()); ioUsed == 0 {
		t.Fatal("expected blocked metadata goroutines to remain accounted in fileDiffIOSem")
	}
	cancel2()
	close(releaseMeta)
	<-done2
	fileDiffGitCapMu.Lock()
	fileDiffMetaHook = nil
	fileDiffGitCapMu.Unlock()

	// Wait for Phase A background goroutines to drain before Phase B.
	deadlineA := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineA) && (len(s.fileDiffSem()) != 0 || len(s.fileDiffIOSem()) != 0) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(s.fileDiffSem()) != 0 || len(s.fileDiffIOSem()) != 0 {
		t.Fatalf("Phase A semaphores did not drain: handler=%d io=%d", len(s.fileDiffSem()), len(s.fileDiffIOSem()))
	}

	// Phase B: Block 2 untracked requests inside ignore-rule reading, cancel #1 -> #3 takes over!
	ignEntered1, ignEntered2 := make(chan struct{}), make(chan struct{})
	releaseIgn := make(chan struct{})
	var ignCount int
	var ignMu sync.Mutex
	fileDiffGitCapMu.Lock()
	fileDiffIgnoreReadHook = func(_ context.Context, name string, r io.Reader, _ int) error {
		if filepath.Base(name) == ".gitignore" {
			ignMu.Lock()
			ignCount++
			c := ignCount
			ignMu.Unlock()
			if c == 1 {
				close(ignEntered1)
				<-releaseIgn
			} else if c == 2 {
				close(ignEntered2)
				<-releaseIgn
			}
		}
		_, err := io.Copy(io.Discard, r)
		return err
	}
	fileDiffGitCapMu.Unlock()

	ic1, icancel1 := context.WithCancel(context.Background())
	ic2, icancel2 := context.WithCancel(context.Background())
	defer icancel1()
	defer icancel2()

	idone1, idone2, idone3 := make(chan fileDiffResult, 1), make(chan fileDiffResult, 1), make(chan fileDiffResult, 1)
	go fire(ic1, untracked1, idone1)
	go fire(ic2, untracked2, idone2)
	<-ignEntered1
	<-ignEntered2

	go fire(context.Background(), fast, idone3)
	select {
	case res := <-idone3:
		t.Fatalf("3rd request bypassed full handler slots during ignore-read block: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}

	icancel1()
	select {
	case res1 := <-idone1:
		if res1.Status != "not_repo" {
			t.Fatalf("cancelled ignore req1 = %+v, want not_repo", res1)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("cancelled ignore req1 did not return promptly")
	}
	select {
	case res3 := <-idone3:
		if res3.Status != "modified" {
			t.Fatalf("req3 after ignore-read cancel handoff = %+v, want modified", res3)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("req3 did not acquire freed handler slot after ignore-read cancel")
	}

	icancel2()
	close(releaseIgn)
	<-idone2
	deadlineB := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadlineB) && (len(s.fileDiffSem()) != 0 || len(s.fileDiffIOSem()) != 0) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(s.fileDiffSem()) != 0 || len(s.fileDiffIOSem()) != 0 {
		t.Fatalf("Phase B semaphores did not drain: handler=%d io=%d", len(s.fileDiffSem()), len(s.fileDiffIOSem()))
	}
}

func TestFileDiffLargeDirectoryAndHeadOnlyGitlink(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	pkgDir := filepath.Join(repo, "large", "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Populate >64 KiB of HEAD ls-tree entries inside large/pkg so passing
	// ancestor + target together to git ls-tree would overflow the 64 KiB cap.
	for i := 0; i < 900; i++ {
		name := fmt.Sprintf("generated_module_entry_%04d.go", i)
		if err := os.WriteFile(filepath.Join(pkgDir, name), []byte("package pkg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(pkgDir, "target.go")
	writeDiffTestFile(t, target, []byte("package pkg\n\nconst version = 1\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "large directory")

	// Confirm the combined ancestor+target ls-tree output really exceeds 64 KiB.
	cmd := exec.Command("git", "--literal-pathspecs", "ls-tree", "-z", "HEAD", "--", "large", "large/pkg", "large/pkg/target.go")
	cmd.Dir = repo
	cmd.Env = worktreeGitEnv()
	combinedOut, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-tree verification failed: %v", err)
	}
	if len(combinedOut) <= 64<<10 {
		t.Fatalf("expected combined ls-tree output > 64 KiB, got %d bytes", len(combinedOut))
	}

	s := &Server{home: home}

	// 1. Clean tracked file in large directory.
	clean := callFileDiff(t, s, target)
	if clean.Status != "clean" || clean.Base != "HEAD" || clean.RelPath != "large/pkg/target.go" || clean.Patch != "" {
		t.Fatalf("large dir clean = %+v", clean)
	}

	// 2. Modified tracked file in large directory.
	writeDiffTestFile(t, target, []byte("package pkg\n\nconst version = 2\n"))
	mod := callFileDiff(t, s, target)
	if mod.Status != "modified" || mod.Base != "HEAD" || mod.RelPath != "large/pkg/target.go" || mod.Added != 1 || mod.Removed != 1 {
		t.Fatalf("large dir modified = %+v", mod)
	}
	if !strings.Contains(mod.Patch, "--- a/large/pkg/target.go\n+++ b/large/pkg/target.go\n") {
		t.Fatalf("unexpected large dir patch:\n%s", mod.Patch)
	}

	// 3. Untracked file directly in large directory.
	untracked := filepath.Join(pkgDir, "new_file.go")
	writeDiffTestFile(t, untracked, []byte("package pkg\n// new\n"))
	untrackedRes := callFileDiff(t, s, untracked)
	if untrackedRes.Status != "untracked" || untrackedRes.RelPath != "large/pkg/new_file.go" || untrackedRes.Added != 2 || untrackedRes.Removed != 0 {
		t.Fatalf("large dir untracked = %+v", untrackedRes)
	}

	// 4. Untracked file inside a nested directory under the large directory.
	nested := filepath.Join(pkgDir, "nested", "extra.go")
	writeDiffTestFile(t, nested, []byte("package nested\n"))
	nestedRes := callFileDiff(t, s, nested)
	if nestedRes.Status != "untracked" || nestedRes.RelPath != "large/pkg/nested/extra.go" || nestedRes.Added != 1 || nestedRes.Removed != 0 {
		t.Fatalf("large dir nested untracked = %+v", nestedRes)
	}

	// 5. HEAD-only ancestor gitlink (removed from index so fileDiffCheckHeadTree
	// must reject it) still fails closed with not_repo.
	headOID := runDiffTestGit(t, repo, "rev-parse", "HEAD")
	runDiffTestGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+headOID+",headmod")
	runDiffTestGit(t, repo, "commit", "-qm", "add head gitlink")
	runDiffTestGit(t, repo, "rm", "--cached", "-q", "headmod")
	headModFile := filepath.Join(repo, "headmod", "inside.txt")
	writeDiffTestFile(t, headModFile, []byte("inside head gitlink\n"))
	if res := callFileDiff(t, s, headModFile); res.Status != "not_repo" {
		t.Fatalf("HEAD-only ancestor gitlink must return not_repo, got %+v", res)
	}

	// 6. HEAD ancestor is a 120000 symlink, replaced on disk by a real directory:
	// while the symlink remains at index stage 0 -> not_repo; once replaced/removed
	// from the index, fileDiffCheckHeadTree preserves existing non-gitlink semantics.
	if err := os.Symlink("large", filepath.Join(repo, "symdir")); err != nil {
		t.Fatal(err)
	}
	runDiffTestGit(t, repo, "add", "symdir")
	runDiffTestGit(t, repo, "commit", "-qm", "add ancestor symlink")
	if err := os.Remove(filepath.Join(repo, "symdir")); err != nil {
		t.Fatal(err)
	}
	symChild := filepath.Join(repo, "symdir", "sub", "inside.txt")
	writeDiffTestFile(t, symChild, []byte("real directory replacement\n"))
	if res := callFileDiff(t, s, symChild); res.Status != "not_repo" {
		t.Fatalf("HEAD+index ancestor symlink replaced on disk = %+v, want not_repo", res)
	}
	runDiffTestGit(t, repo, "rm", "--cached", "-q", "symdir")
	symUntracked := callFileDiff(t, s, symChild)
	if symUntracked.Status != "untracked" || symUntracked.RelPath != "symdir/sub/inside.txt" || symUntracked.Added != 1 || symUntracked.Removed != 0 {
		t.Fatalf("HEAD-only ancestor symlink replaced by real dir (untracked) = %+v", symUntracked)
	}
	runDiffTestGit(t, repo, "add", "symdir/sub/inside.txt")
	symStaged := callFileDiff(t, s, symChild)
	if symStaged.Status != "modified" || symStaged.Base != "HEAD" || symStaged.RelPath != "symdir/sub/inside.txt" || symStaged.Added != 1 || symStaged.Removed != 0 {
		t.Fatalf("HEAD-only ancestor symlink replaced by real dir (staged) = %+v", symStaged)
	}
	if !strings.Contains(symStaged.Patch, "--- /dev/null\n+++ b/symdir/sub/inside.txt\n") {
		t.Fatalf("unexpected HEAD-only ancestor symlink staged patch:\n%s", symStaged.Patch)
	}
}

func TestFileDiffHeadTreePinnedImmutableOID(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	// Base commit needed to have a valid target OID for the 160000 gitlink.
	writeDiffTestFile(t, filepath.Join(repo, "README.md"), []byte("init\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "base")
	baseOID := runDiffTestGit(t, repo, "rev-parse", "HEAD")

	// Commit A: submod is a 160000 gitlink (stable not_repo for submod/file.txt).
	runDiffTestGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+baseOID+",submod")
	runDiffTestGit(t, repo, "commit", "-qm", "commit A gitlink")
	commitA := runDiffTestGit(t, repo, "rev-parse", "HEAD")

	// Commit B: submod/file.txt is a normal tracked blob (stable clean).
	runDiffTestGit(t, repo, "rm", "--cached", "-q", "submod")
	target := filepath.Join(repo, "submod", "file.txt")
	writeDiffTestFile(t, target, []byte("hello from B\n"))
	runDiffTestGit(t, repo, "add", "submod/file.txt")
	runDiffTestGit(t, repo, "commit", "-qm", "commit B normal file")
	commitB := runDiffTestGit(t, repo, "rev-parse", "HEAD")

	s := &Server{home: home}
	defer func() {
		fileDiffGitCapMu.Lock()
		fileDiffHeadTreeHook = nil
		fileDiffGitCapMu.Unlock()
	}()

	// Case 1: HEAD starts at Commit A (gitlink), index & worktree have Commit B's
	// file. Move HEAD from A -> B right between the target ls-tree and ancestor
	// ls-tree calls. All HEAD queries must stay pinned to Commit A -> not_repo
	// (never a mixed modified /dev/null patch).
	runDiffTestGit(t, repo, "update-ref", "HEAD", commitA)
	movedAtoB := false
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = func(_ context.Context, qTarget string) {
		if qTarget == "submod" && !movedAtoB {
			movedAtoB = true
			runDiffTestGit(t, repo, "update-ref", "HEAD", commitB)
		}
	}
	fileDiffGitCapMu.Unlock()

	resA := callFileDiff(t, s, target)
	if !movedAtoB {
		t.Fatal("expected head-tree hook to fire between target and ancestor ls-tree")
	}
	if resA.Status != "not_repo" {
		t.Fatalf("HEAD moved A->B between ls-tree calls = %+v, want not_repo (pinned to A)", resA)
	}

	// Now HEAD is Commit B; without interference, the file is stably clean.
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = nil
	fileDiffGitCapMu.Unlock()
	if cleanB := callFileDiff(t, s, target); cleanB.Status != "clean" || cleanB.Base != "HEAD" || cleanB.RelPath != "submod/file.txt" {
		t.Fatalf("stable commit B = %+v, want clean", cleanB)
	}

	// Case 2: HEAD starts at Commit B, then moves B -> A after fileDiffResolveHead
	// and before the target ls-tree. All HEAD queries must stay pinned to Commit B -> clean.
	movedBtoA := false
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = func(_ context.Context, qTarget string) {
		if qTarget == "submod/file.txt" && !movedBtoA {
			movedBtoA = true
			runDiffTestGit(t, repo, "update-ref", "HEAD", commitA)
		}
	}
	fileDiffGitCapMu.Unlock()

	resB := callFileDiff(t, s, target)
	if !movedBtoA {
		t.Fatal("expected head-tree hook to fire before target ls-tree")
	}
	if resB.Status != "clean" || resB.Base != "HEAD" || resB.RelPath != "submod/file.txt" {
		t.Fatalf("HEAD moved B->A after resolve = %+v, want clean (pinned to B)", resB)
	}

	// Case 3: Concurrent git replace on Commit A -> Commit B between target
	// ls-tree and ancestor ls-tree must not produce a torn read (modified /dev/null).
	runDiffTestGit(t, repo, "update-ref", "HEAD", commitA)
	replacedCommit := false
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = func(_ context.Context, qTarget string) {
		if qTarget == "submod" && !replacedCommit {
			replacedCommit = true
			runDiffTestGit(t, repo, "replace", commitA, commitB)
		}
	}
	fileDiffGitCapMu.Unlock()

	resReplaceCommit := callFileDiff(t, s, target)
	if !replacedCommit {
		t.Fatal("expected head-tree hook to install git replace between target and ancestor ls-tree")
	}
	if resReplaceCommit.Status != "not_repo" {
		t.Fatalf("concurrent git replace commit A->B = %+v, want not_repo", resReplaceCommit)
	}
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = nil
	fileDiffGitCapMu.Unlock()
	if steadyReplace := callFileDiff(t, s, target); steadyReplace.Status != "not_repo" {
		t.Fatalf("steady git replace commit A->B = %+v, want not_repo", steadyReplace)
	}
	runDiffTestGit(t, repo, "replace", "-d", commitA)

	// Case 4: Concurrent git replace on blob OID before cat-file must not
	// alter the immutable blob read for Commit B.
	runDiffTestGit(t, repo, "update-ref", "HEAD", commitB)
	blobB := runDiffTestGit(t, repo, "rev-parse", commitB+":submod/file.txt")
	otherBlob := runDiffTestGit(t, repo, "rev-parse", commitB+":README.md")
	replacedBlob := false
	fileDiffGitCapMu.Lock()
	fileDiffHeadTreeHook = func(_ context.Context, qTarget string) {
		if qTarget == "submod/file.txt" && !replacedBlob {
			replacedBlob = true
			runDiffTestGit(t, repo, "replace", blobB, otherBlob)
		}
	}
	fileDiffGitCapMu.Unlock()

	resReplaceBlob := callFileDiff(t, s, target)
	if !replacedBlob {
		t.Fatal("expected head-tree hook to install blob git replace before cat-file")
	}
	if resReplaceBlob.Status != "clean" || resReplaceBlob.Base != "HEAD" || resReplaceBlob.RelPath != "submod/file.txt" {
		t.Fatalf("concurrent git replace on blob OID = %+v, want clean", resReplaceBlob)
	}
}

func captureFileDiffWarnings(t *testing.T) (lines func() []string, clearLines func(), advance func(time.Duration)) {
	t.Helper()
	var mu sync.Mutex
	var logs []string
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	fileDiffResetWarnLimiter()
	fileDiffWarnMu.Lock()
	fileDiffWarnNowHook = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	fileDiffWarnLogHook = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	fileDiffWarnMu.Unlock()
	t.Cleanup(func() {
		fileDiffWarnMu.Lock()
		fileDiffWarnNowHook = nil
		fileDiffWarnLogHook = nil
		fileDiffWarnMu.Unlock()
		fileDiffResetWarnLimiter()
	})
	return func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), logs...)
		}, func() {
			mu.Lock()
			defer mu.Unlock()
			logs = nil
		}, func(d time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			now = now.Add(d)
		}
}

func TestFileDiffGitCapProbeRetryAndCaching(t *testing.T) {
	t.Run("timeout_allows_retry_and_logs", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)

		fileDiffGitCapMu.Lock()
		origTimeout := fileDiffCapProbeTimeout
		fileDiffCapProbeTimeout = 40 * time.Millisecond
		var callsMu sync.Mutex
		calls := 0
		fileDiffGitCapProbeHook = func(ctx context.Context) fileDiffGitCap {
			callsMu.Lock()
			calls++
			n := calls
			callsMu.Unlock()
			if n == 1 {
				<-ctx.Done()
				return fileDiffGitCap{supported: false}
			}
			return fileDiffGitCap{supported: true}
		}
		fileDiffGitCapMu.Unlock()
		fileDiffResetGitCapCache()
		t.Cleanup(func() {
			fileDiffGitCapMu.Lock()
			fileDiffGitCapProbeHook = nil
			fileDiffCapProbeTimeout = origTimeout
			fileDiffGitCapMu.Unlock()
			fileDiffResetGitCapCache()
		})

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("timed-out capability probe must return ok=false")
		}
		fileDiffGitCapMu.Lock()
		doneAfterTimeout := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if doneAfterTimeout {
			t.Fatal("timed-out capability probe must not set fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=cap_probe_timeout") || !strings.Contains(gotLogs[0], "definitive=false") {
			t.Fatalf("expected single transient probe warning, got %v", gotLogs)
		}

		// Subsequent call retries and succeeds, then caches permanently.
		if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
			t.Fatal("retry after transient timeout should succeed")
		}
		if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
			t.Fatal("cached supported capability should return ok=true")
		}
		callsMu.Lock()
		gotCalls := calls
		callsMu.Unlock()
		if gotCalls != 2 {
			t.Fatalf("expected exactly 2 probe invocations (1 timeout + 1 cached success), got %d", gotCalls)
		}
	})

	t.Run("definitive_unsupported_caches_and_logs_once", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)

		var callsMu sync.Mutex
		calls := 0
		fileDiffGitCapMu.Lock()
		fileDiffGitCapProbeHook = func(context.Context) fileDiffGitCap {
			callsMu.Lock()
			calls++
			callsMu.Unlock()
			return fileDiffGitCap{supported: false}
		}
		fileDiffGitCapMu.Unlock()
		fileDiffResetGitCapCache()
		t.Cleanup(func() {
			fileDiffGitCapMu.Lock()
			fileDiffGitCapProbeHook = nil
			fileDiffGitCapMu.Unlock()
			fileDiffResetGitCapCache()
		})

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("definitive unsupported probe must return ok=false")
		}
		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("cached definitive unsupported probe must return ok=false")
		}
		fileDiffGitCapMu.Lock()
		done := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if !done {
			t.Fatal("definitive unsupported probe must set fileDiffGitCapDone=true")
		}
		callsMu.Lock()
		gotCalls := calls
		callsMu.Unlock()
		if gotCalls != 1 {
			t.Fatalf("definitive unsupported must not re-probe, got %d calls", gotCalls)
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "definitive=true") {
			t.Fatalf("expected 1 definitive unsupported warning, got %v", gotLogs)
		}
	})

	t.Run("transient_tmpdir_failure_is_not_definitive", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing", "nested"))
		res := fileDiffProbeEnvNoLazyFetch(context.Background())
		if res.cap.supported || res.definitive || res.reason != "env_probe_tmpdir" {
			t.Fatalf("transient MkdirTemp failure = %+v, want supported=false definitive=false reason=env_probe_tmpdir", res)
		}
	})

	t.Run("missing_git_binary_is_retryable", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		res := fileDiffProbeGitCapability(context.Background())
		if res.cap.supported || res.definitive || res.reason != "git_not_found" {
			t.Fatalf("missing git binary = %+v, want supported=false definitive=false reason=git_not_found", res)
		}
	})
}

func TestFileDiffAbnormalFailureLoggingSanitizedAndRateLimited(t *testing.T) {
	// Ensure capability probe is already cached so we isolate handler/compute warnings.
	if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
		t.Fatal("git capability probe failed")
	}

	home := t.TempDir()
	secretDir := "secret-project-999"
	secretFile := "private-token-note.txt"
	secretContent := "TOP_SECRET_MARKER_VALUE\n"

	// 1. Normal non-repo file must return not_repo with ZERO warning logs.
	outsidePath := filepath.Join(home, secretDir, secretFile)
	writeDiffTestFile(t, outsidePath, []byte(secretContent))
	logs, clearLogs, advance := captureFileDiffWarnings(t)
	s := &Server{home: home}
	if res := callFileDiff(t, s, outsidePath); res.Status != "not_repo" {
		t.Fatalf("outside repo = %+v, want not_repo", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("normal non-repo file must not emit warning logs, got %v", got)
	}

	// Set up a normal repo for abnormal failure tests.
	repo := filepath.Join(home, secretDir, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	target := filepath.Join(repo, secretFile)
	writeDiffTestFile(t, target, []byte("line1\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")
	writeDiffTestFile(t, target, []byte(secretContent))

	assertNoSecretLeaked := func(t *testing.T, entries []string) {
		t.Helper()
		for _, ln := range entries {
			if strings.Contains(ln, secretDir) || strings.Contains(ln, secretFile) || strings.Contains(ln, "TOP_SECRET") {
				t.Fatalf("warning log leaked sensitive path or content: %q", ln)
			}
		}
	}

	// 2. Client context.Canceled must NOT emit server warning logs.
	cancelCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	reqCancel := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(target), nil).WithContext(cancelCtx)
	recCancel := httptest.NewRecorder()
	s.getFileDiff(recCancel, reqCancel)
	if recCancel.Code != http.StatusOK {
		t.Fatalf("canceled status = %d, want 200", recCancel.Code)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("client context.Canceled must not log warnings, got %v", got)
	}

	// 3. Concurrency slot saturation -> HTTP 200 not_repo + rate-limited slot_timeout warning.
	sem := s.fileDiffSem()
	for i := 0; i < cap(sem); i++ {
		sem <- struct{}{}
	}
	callWithShortDeadline := func() fileDiffResult {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest(http.MethodGet, fileDiffPath+"?path="+url.QueryEscape(target), nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		s.getFileDiff(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP status = %d, want 200", rec.Code)
		}
		var res fileDiffResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return res
	}
	if res := callWithShortDeadline(); res.Status != "not_repo" {
		t.Fatalf("saturated slot = %+v, want not_repo", res)
	}
	got := logs()
	if len(got) != 1 || !strings.Contains(got[0], "concurrency slot wait timed out") {
		t.Fatalf("expected slot_timeout warning, got %v", got)
	}
	assertNoSecretLeaked(t, got)

	// Repeat within rate-limit window: suppressed, then emitted with suppressed=2 after interval.
	advance(5 * time.Second)
	_ = callWithShortDeadline()
	_ = callWithShortDeadline()
	if len(logs()) != 1 {
		t.Fatalf("expected rate limiter to suppress repeated slot_timeout logs, got %v", logs())
	}
	advance(fileDiffWarnInterval + time.Second)
	_ = callWithShortDeadline()
	got = logs()
	if len(got) != 2 || !strings.Contains(got[1], "(suppressed=2)") {
		t.Fatalf("expected suppressed=2 after rate-limit window, got %v", got)
	}
	for i := 0; i < cap(sem); i++ {
		<-sem
	}
	clearLogs()

	// 4. Compute timeout -> HTTP 200 not_repo + compute_timeout warning.
	blockRelease := make(chan struct{})
	fileDiffGitCapMu.Lock()
	fileDiffReadHook = func(ctx context.Context, _ string, _ *os.File, _ int) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-blockRelease:
			return []byte("done\n"), nil
		}
	}
	fileDiffGitCapMu.Unlock()
	t.Cleanup(func() {
		fileDiffGitCapMu.Lock()
		fileDiffReadHook = nil
		fileDiffGitCapMu.Unlock()
	})
	if res := callWithShortDeadline(); res.Status != "not_repo" {
		t.Fatalf("compute timeout = %+v, want not_repo", res)
	}
	close(blockRelease)
	fileDiffGitCapMu.Lock()
	fileDiffReadHook = nil
	fileDiffGitCapMu.Unlock()
	got = logs()
	if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "diff computation timed out") {
		t.Fatalf("expected compute_timeout warning, got %v", got)
	}
	assertNoSecretLeaked(t, got)
	clearLogs()

	// 5. Myers budget overflow (>50k lines) -> HTTP 200 not_repo + diff_budget warning.
	manyLines := strings.Repeat("a\n", fileDiffMaxLines+5)
	writeDiffTestFile(t, target, []byte(manyLines))
	if res := callFileDiff(t, s, target); res.Status != "not_repo" {
		t.Fatalf("myers budget overflow = %+v, want not_repo", res)
	}
	got = logs()
	if len(got) != 1 || !strings.Contains(got[0], "myers diff budget exceeded") {
		t.Fatalf("expected diff_budget warning, got %v", got)
	}
	assertNoSecretLeaked(t, got)
	clearLogs()

	// 6. 64 KiB output truncation (dir in index with >64 KiB entries replaced by leaf file on disk).
	truncRepo := filepath.Join(home, secretDir, "trunc-repo")
	if err := os.MkdirAll(filepath.Join(truncRepo, "blobdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, truncRepo)
	for i := 0; i < 900; i++ {
		name := fmt.Sprintf("indexed_child_entry_%04d.txt", i)
		if err := os.WriteFile(filepath.Join(truncRepo, "blobdir", name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runDiffTestGit(t, truncRepo, "add", ".")
	runDiffTestGit(t, truncRepo, "commit", "-qm", "many children")
	if err := os.RemoveAll(filepath.Join(truncRepo, "blobdir")); err != nil {
		t.Fatal(err)
	}
	writeDiffTestFile(t, filepath.Join(truncRepo, "blobdir"), []byte("now a file\n"))
	if res := callFileDiff(t, s, filepath.Join(truncRepo, "blobdir")); res.Status != "not_repo" {
		t.Fatalf("output limit truncation = %+v, want not_repo", res)
	}
	got = logs()
	if len(got) != 1 || !strings.Contains(got[0], "git output exceeded limit") || !strings.Contains(got[0], "op=ls-files") {
		t.Fatalf("expected git_output_limit warning for ls-files, got %v", got)
	}
	assertNoSecretLeaked(t, got)
	clearLogs()

	// 7. Unexpected git exit code (corrupt .git/config causes git config exit 128).
	badCfgRepo := filepath.Join(home, secretDir, "badcfg-repo")
	if err := os.MkdirAll(badCfgRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, badCfgRepo)
	badFile := filepath.Join(badCfgRepo, secretFile)
	writeDiffTestFile(t, badFile, []byte("ok\n"))
	runDiffTestGit(t, badCfgRepo, "add", ".")
	runDiffTestGit(t, badCfgRepo, "commit", "-qm", "init")
	writeDiffTestFile(t, filepath.Join(badCfgRepo, ".git", "config"), []byte("[core\n\tbroken syntax\n"))
	if res := callFileDiff(t, s, badFile); res.Status != "not_repo" {
		t.Fatalf("corrupt git config = %+v, want not_repo", res)
	}
	got = logs()
	if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "git command exited unexpectedly") || !strings.Contains(strings.Join(got, "\n"), "exit=128") {
		t.Fatalf("expected unexpected git exit warning, got %v", got)
	}
	assertNoSecretLeaked(t, got)
}

func TestFileDiffLargeUnmergedSubtreeAndMergedConfig(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	pkgDir := filepath.Join(repo, "big", "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cleanFile := filepath.Join(pkgDir, "clean.go")
	modFile := filepath.Join(pkgDir, "mod.go")
	writeDiffTestFile(t, cleanFile, []byte("package pkg\n\nconst a = 1\n"))
	writeDiffTestFile(t, modFile, []byte("package pkg\n\nconst b = 1\n"))
	specialDir := filepath.Join(repo, "dir:a*b[0]", "sub^1")
	specialFile := filepath.Join(specialDir, "item.txt")
	writeDiffTestFile(t, specialFile, []byte("v1\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init")

	// Inject >64 KiB of unmerged conflict entries inside big/pkg so enumerating
	// ls-files --unmerged on ancestor directories would overflow the 64 KiB cap.
	blobOID := runDiffTestGit(t, repo, "rev-parse", "HEAD:big/pkg/clean.go")
	var idxInput strings.Builder
	for i := 0; i < 400; i++ {
		name := fmt.Sprintf("big/pkg/conflicted_generated_file_entry_%04d.go", i)
		fmt.Fprintf(&idxInput, "100644 %s 1\t%s\n", blobOID, name)
		fmt.Fprintf(&idxInput, "100644 %s 2\t%s\n", blobOID, name)
		fmt.Fprintf(&idxInput, "100644 %s 3\t%s\n", blobOID, name)
	}
	cmd := exec.Command("git", "update-index", "--index-info")
	cmd.Dir = repo
	cmd.Env = worktreeGitEnv()
	cmd.Stdin = strings.NewReader(idxInput.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-index --index-info failed: %v\n%s", err, out)
	}

	// Confirm the ancestor ls-files --unmerged output really exceeds 64 KiB.
	uCmd := exec.Command("git", "--literal-pathspecs", "ls-files", "--unmerged", "-z", "--", "big", "big/pkg")
	uCmd.Dir = repo
	uCmd.Env = worktreeGitEnv()
	uOut, err := uCmd.Output()
	if err != nil {
		t.Fatalf("git ls-files --unmerged verification failed: %v", err)
	}
	if len(uOut) <= 64<<10 {
		t.Fatalf("expected ancestor unmerged output > 64 KiB, got %d bytes", len(uOut))
	}

	s := &Server{home: home}
	logs, clearLogs, _ := captureFileDiffWarnings(t)

	// 1. Clean, modified, and untracked files under big/pkg all work without hitting 64 KiB limit.
	if res := callFileDiff(t, s, cleanFile); res.Status != "clean" || res.RelPath != "big/pkg/clean.go" {
		t.Fatalf("large unmerged subtree clean = %+v", res)
	}
	writeDiffTestFile(t, modFile, []byte("package pkg\n\nconst b = 2\n"))
	if res := callFileDiff(t, s, modFile); res.Status != "modified" || res.Added != 1 || res.Removed != 1 {
		t.Fatalf("large unmerged subtree modified = %+v", res)
	}
	untrackedFile := filepath.Join(pkgDir, "fresh.go")
	writeDiffTestFile(t, untrackedFile, []byte("package pkg\n// new\n"))
	if res := callFileDiff(t, s, untrackedFile); res.Status != "untracked" || res.Added != 2 {
		t.Fatalf("large unmerged subtree untracked = %+v", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("large unmerged subtree valid files must not emit warnings, got %v", got)
	}

	// 2. Special-character ancestor path works, then fails closed once that exact ancestor has an unmerged stage.
	writeDiffTestFile(t, specialFile, []byte("v2\n"))
	if res := callFileDiff(t, s, specialFile); res.Status != "modified" || res.RelPath != "dir:a*b[0]/sub^1/item.txt" {
		t.Fatalf("special-char ancestor modified = %+v", res)
	}
	dfCmd := exec.Command("git", "update-index", "--index-info")
	dfCmd.Dir = repo
	dfCmd.Env = worktreeGitEnv()
	dfCmd.Stdin = strings.NewReader(fmt.Sprintf("100644 %s 2\tdir:a*b[0]/sub^1\n", blobOID))
	if out, err := dfCmd.CombinedOutput(); err != nil {
		t.Fatalf("add unmerged D/F ancestor: %v\n%s", err, out)
	}
	if res := callFileDiff(t, s, specialFile); res.Status != "not_repo" {
		t.Fatalf("exact unmerged D/F ancestor must fail closed with not_repo, got %+v", res)
	}

	// 3. Unmerged ancestor gitlink (stage 2, 160000) and unmerged ancestor symlink (stage 3, 120000) fail closed.
	headOID := runDiffTestGit(t, repo, "rev-parse", "HEAD")
	for _, tc := range []struct {
		name string
		line string
	}{
		{"unmerged_gitlink", fmt.Sprintf("160000 %s 2\tdfmod\n", headOID)},
		{"unmerged_symlink", fmt.Sprintf("120000 %s 3\tdfsym\n", blobOID)},
	} {
		c := exec.Command("git", "update-index", "--index-info")
		c.Dir = repo
		c.Env = worktreeGitEnv()
		c.Stdin = strings.NewReader(tc.line)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s update-index: %v\n%s", tc.name, err, out)
		}
		dirName := strings.TrimSpace(strings.Split(tc.line, "\t")[1])
		child := filepath.Join(repo, dirName, "child.txt")
		writeDiffTestFile(t, child, []byte("inside\n"))
		if res := callFileDiff(t, s, child); res.Status != "not_repo" {
			t.Fatalf("%s must fail closed with not_repo, got %+v", tc.name, res)
		}
	}

	// 4. Merged git config preserves multi-valued last-wins, bare boolean key, and promisor detection.
	clearLogs()
	cfgRepo := filepath.Join(home, "cfg-repo")
	if err := os.MkdirAll(cfgRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, cfgRepo)
	cfgFile := filepath.Join(cfgRepo, "f.txt")
	writeDiffTestFile(t, cfgFile, []byte("a\n"))
	runDiffTestGit(t, cfgRepo, "add", ".")
	runDiffTestGit(t, cfgRepo, "commit", "-qm", "init")
	writeDiffTestFile(t, cfgFile, []byte("a\r\nb\r\n"))

	// Multi-valued core.autocrlf: first true, later false -> last value (false) wins.
	runDiffTestGit(t, cfgRepo, "config", "--add", "core.autocrlf", "true")
	runDiffTestGit(t, cfgRepo, "config", "--add", "core.autocrlf", "false")
	if res := callFileDiff(t, s, cfgFile); res.Status != "modified" {
		t.Fatalf("multi-valued core.autocrlf=false (last wins) = %+v, want modified", res)
	}

	// Bare boolean key [core]\n\tautocrlf\n (no '= value') means true -> skipAlways (not_repo).
	cfgPath := filepath.Join(cfgRepo, ".git", "config")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	writeDiffTestFile(t, cfgPath, append(rawCfg, []byte("\n[core]\n\tautocrlf\n")...))
	if res := callFileDiff(t, s, cfgFile); res.Status != "not_repo" {
		t.Fatalf("bare core.autocrlf key must be treated as true (not_repo), got %+v", res)
	}

	// Promisor remote config detected by merged config -> not_repo.
	writeDiffTestFile(t, cfgPath, append(rawCfg, []byte("\n[remote \"Origin\"]\n\tpromisor = true\n")...))
	if res := callFileDiff(t, s, cfgFile); res.Status != "not_repo" {
		t.Fatalf("promisor remote must be rejected by merged config, got %+v", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("normal merged config skips must not emit warnings, got %v", got)
	}
}

func TestFileDiffGitCapProbeTransientExit128AndDefinitiveUnsupported(t *testing.T) {
	installFakeGit := func(t *testing.T, script string) string {
		t.Helper()
		binDir := t.TempDir()
		gitPath := filepath.Join(binDir, "git")
		if err := os.WriteFile(gitPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		fileDiffResetGitCapCache()
		t.Cleanup(fileDiffResetGitCapCache)
		return binDir
	}

	t.Run("env_probe_eio_exit_128_retries_and_recovers", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		marker := filepath.Join(t.TempDir(), "catfile-attempt")
		installFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "--version")
    echo "git version 2.39.5"
    exit 0
    ;;
  "--no-lazy-fetch --version")
    echo "unknown option: --no-lazy-fetch" >&2
    exit 129
    ;;
  *"cat-file"*)
    if [ ! -f %q ]; then
      touch %q
      echo "fatal: unable to read object: Input/output error" >&2
      exit 128
    fi
    echo "warning: lazy fetching disabled; some objects may not be available" >&2
    echo "fatal: git cat-file: could not get object info" >&2
    exit 128
    ;;
esac
exit 128
`, marker, marker))

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("transient EIO exit 128 must return ok=false on first attempt")
		}
		fileDiffGitCapMu.Lock()
		doneAfterEIO := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if doneAfterEIO {
			t.Fatal("transient EIO exit 128 must not permanently cache fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=env_probe_exit") || !strings.Contains(gotLogs[0], "definitive=false") {
			t.Fatalf("expected non-definitive env_probe_exit warning, got %v", gotLogs)
		}

		// Next request retries and succeeds once transient EIO clears.
		capInfo, ok := fileDiffCheckGitCapability(context.Background())
		if !ok || !capInfo.supported || capInfo.noLazyFetchFlag {
			t.Fatalf("retry after transient EIO = %+v ok=%v, want supported=true noLazyFetchFlag=false", capInfo, ok)
		}
		fileDiffGitCapMu.Lock()
		doneAfterRecovery := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if !doneAfterRecovery {
			t.Fatal("recovered capability probe must cache fileDiffGitCapDone=true")
		}
	})

	t.Run("flag_probe_eio_exit_128_retries_and_recovers", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		marker := filepath.Join(t.TempDir(), "flag-attempt")
		installFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "--version")
    echo "git version 2.45.0"
    exit 0
    ;;
  "--no-lazy-fetch --version")
    if [ ! -f %q ]; then
      touch %q
      echo "fatal: Input/output error" >&2
      exit 128
    fi
    echo "git version 2.45.0"
    exit 0
    ;;
esac
exit 128
`, marker, marker))

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("transient flag probe exit 128 must return ok=false on first attempt")
		}
		fileDiffGitCapMu.Lock()
		doneAfterEIO := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if doneAfterEIO {
			t.Fatal("transient flag probe exit 128 must not permanently cache fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=lazy_fetch_flag_exit") || !strings.Contains(gotLogs[0], "definitive=false") {
			t.Fatalf("expected non-definitive lazy_fetch_flag_exit warning, got %v", gotLogs)
		}

		capInfo, ok := fileDiffCheckGitCapability(context.Background())
		if !ok || !capInfo.supported || !capInfo.noLazyFetchFlag {
			t.Fatalf("retry after flag EIO = %+v ok=%v, want supported=true noLazyFetchFlag=true", capInfo, ok)
		}
	})

	t.Run("unpatched_env_probe_transport_not_allowed_is_definitive", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		counter := filepath.Join(t.TempDir(), "calls")
		installFakeGit(t, fmt.Sprintf(`#!/bin/sh
echo x >> %q
case "$*" in
  "--version")
    echo "git version 2.39.5"
    exit 0
    ;;
  "--no-lazy-fetch --version")
    echo "unknown option: --no-lazy-fetch" >&2
    exit 129
    ;;
  *"cat-file"*)
    echo "fatal: transport 'file' not allowed" >&2
    echo "fatal: git cat-file: could not get object info" >&2
    exit 128
    ;;
esac
exit 128
`, counter))

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("unpatched git without GIT_NO_LAZY_FETCH support must return ok=false")
		}
		fileDiffGitCapMu.Lock()
		done := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if !done {
			t.Fatal("definitive transport-not-allowed probe must cache fileDiffGitCapDone=true")
		}
		firstCount, err := os.ReadFile(counter)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("cached unsupported probe must stay ok=false")
		}
		secondCount, err := os.ReadFile(counter)
		if err != nil {
			t.Fatal(err)
		}
		if len(secondCount) != len(firstCount) {
			t.Fatalf("definitive unsupported probe must not re-invoke git (%d -> %d)", len(firstCount), len(secondCount))
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=env_no_lazy_fetch_unsupported") || !strings.Contains(gotLogs[0], "definitive=true") {
			t.Fatalf("expected definitive env_no_lazy_fetch_unsupported warning, got %v", gotLogs)
		}
	})

	t.Run("old_git_version_is_definitive", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		installFakeGit(t, `#!/bin/sh
echo "git version 2.34.1"
exit 0
`)
		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("git 2.34.1 must return ok=false")
		}
		fileDiffGitCapMu.Lock()
		done := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if !done {
			t.Fatal("git < 2.37 must cache fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=git_version_unsupported") || !strings.Contains(gotLogs[0], "definitive=true") {
			t.Fatalf("expected definitive git_version_unsupported warning, got %v", gotLogs)
		}
	})

	t.Run("non_executable_git_recovers_after_chmod_x", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		binDir := t.TempDir()
		gitPath := filepath.Join(binDir, "git")
		script := `#!/bin/sh
case "$*" in
  "--version")
    echo "git version 2.45.0"
    exit 0
    ;;
  "--no-lazy-fetch --version")
    echo "git version 2.45.0"
    exit 0
    ;;
esac
exit 128
`
		if err := os.WriteFile(gitPath, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		fileDiffResetGitCapCache()
		t.Cleanup(fileDiffResetGitCapCache)

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("non-executable git must return ok=false")
		}
		fileDiffGitCapMu.Lock()
		doneBeforeChmod := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if doneBeforeChmod {
			t.Fatal("non-executable git (LookPath ErrNotFound) must not permanently cache fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=git_not_found") || !strings.Contains(gotLogs[0], "definitive=false") {
			t.Fatalf("expected retryable git_not_found warning, got %v", gotLogs)
		}

		if err := os.Chmod(gitPath, 0o755); err != nil {
			t.Fatal(err)
		}
		capInfo, ok := fileDiffCheckGitCapability(context.Background())
		if !ok || !capInfo.supported || !capInfo.noLazyFetchFlag {
			t.Fatalf("probe after chmod +x = %+v ok=%v, want supported=true noLazyFetchFlag=true", capInfo, ok)
		}
		fileDiffGitCapMu.Lock()
		doneAfterChmod := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if !doneAfterChmod {
			t.Fatal("recovered probe after chmod +x must cache fileDiffGitCapDone=true")
		}
	})

	t.Run("env_probe_promisor_warning_with_eio_exit_128_retries_and_recovers", func(t *testing.T) {
		logs, _, _ := captureFileDiffWarnings(t)
		marker := filepath.Join(t.TempDir(), "promisor-warn-attempt")
		installFakeGit(t, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "--version")
    echo "git version 2.39.5"
    exit 0
    ;;
  "--no-lazy-fetch --version")
    echo "unknown option: --no-lazy-fetch" >&2
    exit 129
    ;;
  *"cat-file"*)
    if [ ! -f %q ]; then
      touch %q
      echo "warning: promisor remote 'origin' could not be inspected" >&2
      echo "fatal: unable to read object: Input/output error" >&2
      exit 128
    fi
    echo "warning: lazy fetching disabled; some objects may not be available" >&2
    echo "fatal: git cat-file: could not get object info" >&2
    exit 128
    ;;
esac
exit 128
`, marker, marker))

		if _, ok := fileDiffCheckGitCapability(context.Background()); ok {
			t.Fatal("promisor warning + EIO exit 128 must return ok=false on first attempt")
		}
		fileDiffGitCapMu.Lock()
		doneAfterEIO := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		if doneAfterEIO {
			t.Fatal("unrelated promisor remote warning + EIO exit 128 must not permanently cache fileDiffGitCapDone=true")
		}
		gotLogs := logs()
		if len(gotLogs) != 1 || !strings.Contains(gotLogs[0], "reason=env_probe_exit") || !strings.Contains(gotLogs[0], "definitive=false") {
			t.Fatalf("expected non-definitive env_probe_exit warning, got %v", gotLogs)
		}

		capInfo, ok := fileDiffCheckGitCapability(context.Background())
		if !ok || !capInfo.supported || capInfo.noLazyFetchFlag {
			t.Fatalf("retry after promisor warning + EIO = %+v ok=%v, want supported=true noLazyFetchFlag=false", capInfo, ok)
		}
	})
}

func TestFileDiffLocalizedGitLocaleForcedToC(t *testing.T) {
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("LANG", "zh_CN.UTF-8")
	t.Setenv("LANGUAGE", "zh_CN:zh")
	t.Setenv("LC_MESSAGES", "zh_CN.UTF-8")

	fileDiffResetGitCapCache()
	t.Cleanup(fileDiffResetGitCapCache)
	logs, _, _ := captureFileDiffWarnings(t)

	if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
		t.Fatal("git capability probe must succeed under localized host env")
	}

	home := t.TempDir()
	s := &Server{home: home}

	// Non-repo file under localized locale must return not_repo with ZERO warning logs.
	outside := filepath.Join(home, "outside-note.txt")
	writeDiffTestFile(t, outside, []byte("plain text\n"))
	if res := callFileDiff(t, s, outside); res.Status != "not_repo" {
		t.Fatalf("outside repo under zh_CN locale = %+v, want not_repo", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("non-repo file under zh_CN locale must not emit warning logs, got %v", got)
	}

	// UTF-8 repo and file paths must continue to diff cleanly under LC_ALL=C.
	repo := filepath.Join(home, "中文仓")
	if err := os.MkdirAll(filepath.Join(repo, "中文目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)
	utf8File := filepath.Join(repo, "中文目录", "测试文件.txt")
	writeDiffTestFile(t, utf8File, []byte("第一行\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init utf8")
	writeDiffTestFile(t, utf8File, []byte("第一行\n第二行\n"))

	res := callFileDiff(t, s, utf8File)
	if res.Status != "modified" || res.RelPath != "中文目录/测试文件.txt" || res.Added != 1 || res.Removed != 0 {
		t.Fatalf("utf8 file diff under LC_ALL=C = %+v", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("utf8 file diff must not emit warning logs, got %v", got)
	}
}

func TestFileDiffDeepDirectorySubprocessBudgetAndBoundaries(t *testing.T) {
	// Mirror a symlinked home directory (linkHome -> realHome) to verify both
	// bounded git subprocess counts and strict EvalSymlinks/O_NOFOLLOW boundaries.
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	linkHome := filepath.Join(base, "link-home")
	if err := os.MkdirAll(realHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(realHome, "deep-repo")
	deepRelDir := filepath.Join("l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9", "l10")
	deepDir := filepath.Join(repo, deepRelDir)
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, repo)

	trackedFile := filepath.Join(deepDir, "main.go")
	writeDiffTestFile(t, trackedFile, []byte("package deep\n\nconst v = 1\n"))
	writeDiffTestFile(t, filepath.Join(repo, "other.txt"), []byte("base\n"))
	runDiffTestGit(t, repo, "add", ".")
	runDiffTestGit(t, repo, "commit", "-qm", "init deep")

	var mu sync.Mutex
	var calls [][]string
	resetCalls := func() {
		mu.Lock()
		calls = nil
		mu.Unlock()
	}
	snapshotCalls := func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		out := make([][]string, len(calls))
		copy(out, calls)
		return out
	}
	countStageRevParse := func(recorded [][]string) int {
		n := 0
		for _, args := range recorded {
			if len(args) >= 4 && args[0] == "rev-parse" && strings.HasPrefix(args[3], ":") {
				n++
			}
		}
		return n
	}
	countDiscover := func(recorded [][]string) int {
		n := 0
		for _, args := range recorded {
			if len(args) >= 2 && args[0] == "rev-parse" && args[1] == "--show-toplevel" {
				n++
			}
		}
		return n
	}

	fileDiffGitCapMu.Lock()
	fileDiffGitExecHook = func(args []string) {
		cp := append([]string(nil), args...)
		mu.Lock()
		calls = append(calls, cp)
		mu.Unlock()
	}
	fileDiffGitCapMu.Unlock()
	t.Cleanup(func() {
		fileDiffGitCapMu.Lock()
		fileDiffGitExecHook = nil
		fileDiffGitCapMu.Unlock()
	})

	s := &Server{home: linkHome}
	logs, _, _ := captureFileDiffWarnings(t)

	// Warm capability probe once before counting per-request git invocations.
	if _, ok := fileDiffCheckGitCapability(context.Background()); !ok {
		t.Fatal("git capability probe failed")
	}

	// 1. 10-level tracked modified file via symlinked home: O(1) git calls, 0 stage rev-parse calls.
	writeDiffTestFile(t, trackedFile, []byte("package deep\n\nconst v = 2\n"))
	resetCalls()
	modRes := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", deepRelDir, "main.go"))
	if modRes.Status != "modified" || modRes.RelPath != filepath.ToSlash(filepath.Join(deepRelDir, "main.go")) || modRes.Added != 1 || modRes.Removed != 1 {
		t.Fatalf("deep tracked modified = %+v", modRes)
	}
	gotCalls := snapshotCalls()
	if len(gotCalls) > 10 || countStageRevParse(gotCalls) != 0 {
		t.Fatalf("deep tracked modified spawned %d git calls (stage rev-parse=%d), want <=10 and 0 stage rev-parse: %v",
			len(gotCalls), countStageRevParse(gotCalls), gotCalls)
	}

	// 2. 10-level untracked file inside existing tracked directory: O(1) git calls, 0 stage rev-parse calls.
	untrackedExisting := filepath.Join(deepDir, "new.go")
	writeDiffTestFile(t, untrackedExisting, []byte("package deep\n// fresh\n"))
	resetCalls()
	utRes := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", deepRelDir, "new.go"))
	if utRes.Status != "untracked" || utRes.Added != 2 || utRes.Removed != 0 {
		t.Fatalf("deep untracked in existing dir = %+v", utRes)
	}
	gotCalls = snapshotCalls()
	if len(gotCalls) > 12 || countStageRevParse(gotCalls) != 0 {
		t.Fatalf("deep untracked existing dir spawned %d git calls (stage rev-parse=%d), want <=12 and 0 stage rev-parse: %v",
			len(gotCalls), countStageRevParse(gotCalls), gotCalls)
	}

	// 3. 10-level untracked file inside brand-new nested dirs: O(log depth) HEAD checks, 0 stage rev-parse calls.
	brandNewRel := filepath.Join("n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9", "n10", "fresh.go")
	writeDiffTestFile(t, filepath.Join(repo, brandNewRel), []byte("package brandnew\n"))
	resetCalls()
	bnRes := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", brandNewRel))
	if bnRes.Status != "untracked" || bnRes.Added != 1 {
		t.Fatalf("deep untracked brand-new dir = %+v", bnRes)
	}
	gotCalls = snapshotCalls()
	if len(gotCalls) > 16 || countStageRevParse(gotCalls) != 0 {
		t.Fatalf("deep untracked brand-new dir spawned %d git calls (stage rev-parse=%d), want <=16 and 0 stage rev-parse: %v",
			len(gotCalls), countStageRevParse(gotCalls), gotCalls)
	}

	// 4. Linked worktree under outer repo via symlinked home: outer owner discovery is NOT duplicated,
	//    while independent nested repo and in-workspace symlink remain strictly blocked.
	wtDir := filepath.Join(repo, ".worktrees", "wt-deep")
	runDiffTestGit(t, repo, "worktree", "add", "-q", "-b", "wt-deep-branch", wtDir)
	wtFile := filepath.Join(wtDir, deepRelDir, "main.go")
	writeDiffTestFile(t, wtFile, []byte("package deep\n\nconst v = 3\n"))
	resetCalls()
	wtRes := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", ".worktrees", "wt-deep", deepRelDir, "main.go"))
	if wtRes.Status != "modified" || wtRes.Added != 1 || wtRes.Removed != 1 {
		t.Fatalf("linked worktree deep modified = %+v", wtRes)
	}
	gotCalls = snapshotCalls()
	if d := countDiscover(gotCalls); d != 2 {
		t.Fatalf("linked worktree rev-parse --show-toplevel count = %d, want 2 (no duplicate outer check): %v", d, gotCalls)
	}

	nestedRepo := filepath.Join(repo, "nested-sub")
	if err := os.MkdirAll(nestedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, nestedRepo)
	nestedFile := filepath.Join(nestedRepo, "f.txt")
	writeDiffTestFile(t, nestedFile, []byte("nested\n"))
	runDiffTestGit(t, nestedRepo, "add", ".")
	runDiffTestGit(t, nestedRepo, "commit", "-qm", "nested")
	if res := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", "nested-sub", "f.txt")); res.Status != "not_repo" {
		t.Fatalf("independent nested repo must return not_repo, got %+v", res)
	}

	symEscape := filepath.Join(repo, "sym-escape")
	if err := os.Symlink(deepDir, symEscape); err != nil {
		t.Fatal(err)
	}
	if res := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", "sym-escape", "main.go")); res.Status != "not_repo" {
		t.Fatalf("in-workspace symlink must return not_repo, got %+v", res)
	}

	// 5. Small unmerged conflict elsewhere in repo (<=64 KiB) uses single ls-files --unmerged -z
	//    with 0 stage rev-parse calls, and exact ancestor conflict still fails closed.
	blobOID := runDiffTestGit(t, repo, "rev-parse", "HEAD:other.txt")
	headOID := runDiffTestGit(t, repo, "rev-parse", "HEAD")
	idxCmd := exec.Command("git", "update-index", "--index-info")
	idxCmd.Dir = repo
	idxCmd.Env = worktreeGitEnv()
	idxCmd.Stdin = strings.NewReader(fmt.Sprintf("100644 %s 2\tunrelated-conflict.txt\n", blobOID))
	if out, err := idxCmd.CombinedOutput(); err != nil {
		t.Fatalf("inject small unmerged entry: %v\n%s", err, out)
	}
	resetCalls()
	if res := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", deepRelDir, "main.go")); res.Status != "modified" {
		t.Fatalf("small unrelated conflict blocked valid file: %+v", res)
	}
	if n := countStageRevParse(snapshotCalls()); n != 0 {
		t.Fatalf("small unmerged conflict should not fall back to stage rev-parse, got %d", n)
	}

	// Exact ancestor unmerged D/F conflict must fail closed via the ls-files --unmerged -z fast path.
	dfCmd := exec.Command("git", "update-index", "--index-info")
	dfCmd.Dir = repo
	dfCmd.Env = worktreeGitEnv()
	dfCmd.Stdin = strings.NewReader(fmt.Sprintf("100644 %s 2\tl1/l2/l3\n", blobOID))
	if out, err := dfCmd.CombinedOutput(); err != nil {
		t.Fatalf("inject ancestor unmerged entry: %v\n%s", err, out)
	}
	if res := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", deepRelDir, "main.go")); res.Status != "not_repo" {
		t.Fatalf("small ancestor unmerged conflict must return not_repo, got %+v", res)
	}
	runDiffTestGit(t, repo, "read-tree", "HEAD")

	// 6. Stage-0 ancestor traps on deep untracked paths: staged gitlink, staged symlink,
	//    intent-to-add ancestor, and large (>64 KiB) staged Added fallback.
	stageCases := []struct {
		name  string
		setup func()
		path  string
	}{
		{
			name: "staged_gitlink_replacing_dir",
			setup: func() {
				runDiffTestGit(t, repo, "rm", "-rfq", "--cached", "l1/l2/l3")
				runDiffTestGit(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+headOID+",l1/l2/l3")
			},
			path: filepath.Join(linkHome, "deep-repo", deepRelDir, "new.go"),
		},
		{
			name: "staged_symlink_ancestor",
			setup: func() {
				runDiffTestGit(t, repo, "update-index", "--add", "--cacheinfo", "120000,"+blobOID+",n1/n2/n3")
			},
			path: filepath.Join(linkHome, "deep-repo", brandNewRel),
		},
		{
			name: "intent_to_add_ancestor",
			setup: func() {
				itaPath := filepath.Join(repo, "ita_anc")
				writeDiffTestFile(t, itaPath, []byte("tmp\n"))
				runDiffTestGit(t, repo, "add", "-N", "ita_anc")
				if err := os.Remove(itaPath); err != nil {
					t.Fatal(err)
				}
				writeDiffTestFile(t, filepath.Join(repo, "ita_anc", "sub", "child.txt"), []byte("x\n"))
			},
			path: filepath.Join(linkHome, "deep-repo", "ita_anc", "sub", "child.txt"),
		},
	}
	for _, tc := range stageCases {
		runDiffTestGit(t, repo, "read-tree", "HEAD")
		tc.setup()
		if res := callFileDiff(t, s, tc.path); res.Status != "not_repo" {
			t.Fatalf("%s must return not_repo, got %+v", tc.name, res)
		}
	}

	// Large (>64 KiB) staged Added set triggers silent fallback to :0:<anc> probes with 0 warnings.
	runDiffTestGit(t, repo, "read-tree", "HEAD")
	var bigAdded strings.Builder
	for i := 0; i < 1600; i++ {
		fmt.Fprintf(&bigAdded, "100644 %s 0\tstaged_bulk/generated_added_file_entry_%04d.txt\n", blobOID, i)
	}
	addCmd := exec.Command("git", "update-index", "--index-info")
	addCmd.Dir = repo
	addCmd.Env = worktreeGitEnv()
	addCmd.Stdin = strings.NewReader(bigAdded.String())
	if out, err := addCmd.CombinedOutput(); err != nil {
		t.Fatalf("inject large staged Added set: %v\n%s", err, out)
	}
	if res := callFileDiff(t, s, filepath.Join(linkHome, "deep-repo", deepRelDir, "new.go")); res.Status != "untracked" {
		t.Fatalf("large staged Added fallback untracked = %+v, want untracked", res)
	}
	if got := logs(); len(got) != 0 {
		t.Fatalf("deep directory tests and silent fallbacks must not emit warnings, got %v", got)
	}

	// 7. Unborn repo: deep untracked file works in O(1) git calls, staged ancestor gitlink fails closed.
	unborn := filepath.Join(realHome, "unborn-deep")
	if err := os.MkdirAll(filepath.Join(unborn, deepRelDir), 0o755); err != nil {
		t.Fatal(err)
	}
	initTestRepo(t, unborn)
	unbornFile := filepath.Join(unborn, deepRelDir, "init.go")
	writeDiffTestFile(t, unbornFile, []byte("package initpkg\n"))
	resetCalls()
	if res := callFileDiff(t, s, filepath.Join(linkHome, "unborn-deep", deepRelDir, "init.go")); res.Status != "untracked" {
		t.Fatalf("unborn deep untracked = %+v, want untracked", res)
	}
	if n := countStageRevParse(snapshotCalls()); n != 0 {
		t.Fatalf("unborn deep untracked should use single ls-files --stage fast path, got %d stage rev-parse calls", n)
	}
	runDiffTestGit(t, unborn, "update-index", "--add", "--cacheinfo", "160000,"+headOID+",l1/l2")
	if res := callFileDiff(t, s, filepath.Join(linkHome, "unborn-deep", deepRelDir, "init.go")); res.Status != "not_repo" {
		t.Fatalf("unborn staged ancestor gitlink must return not_repo, got %+v", res)
	}
}

func TestBuildUnifiedDiffFirstHunkTruncatedPurePrefixLineNumbers(t *testing.T) {
	ctx := context.Background()

	// Case 1: Pure insertions at the start of the file followed by trailing context
	// lines, truncated so kept prefix contains only insertions (oc == 0, h.oldCount > 0).
	// Unified diff header must use -0,0 rather than -1,0.
	oldText := []byte("keep1\nkeep2\nkeep3\n")
	var newBuf strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&newBuf, "inserted-line-%02d-padding-padding\n", i)
	}
	newBuf.Write(oldText)
	patch, added, removed, truncated, err := buildUnifiedDiff(ctx, "--- a/f.txt", "+++ b/f.txt", oldText, []byte(newBuf.String()), 260)
	if err != nil {
		t.Fatalf("buildUnifiedDiff insert prefix: %v", err)
	}
	if !truncated || added != 40 || removed != 0 {
		t.Fatalf("insert prefix stats: added=%d removed=%d truncated=%v", added, removed, truncated)
	}
	if !strings.Contains(patch, "@@ -0,0 +1,") {
		t.Fatalf("expected -0,0 hunk header for pure-insert truncated prefix, got:\n%s", patch)
	}

	// Case 2: Pure deletions at the start of the file followed by trailing context
	// lines, truncated so kept prefix contains only deletions (nc == 0, h.newCount > 0).
	// Unified diff header must use +0,0 rather than +1,0.
	var oldBuf strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&oldBuf, "deleted-line-%02d-padding-padding\n", i)
	}
	oldBuf.Write(oldText)
	patch, added, removed, truncated, err = buildUnifiedDiff(ctx, "--- a/f.txt", "+++ b/f.txt", []byte(oldBuf.String()), oldText, 260)
	if err != nil {
		t.Fatalf("buildUnifiedDiff delete prefix: %v", err)
	}
	if !truncated || added != 0 || removed != 40 {
		t.Fatalf("delete prefix stats: added=%d removed=%d truncated=%v", added, removed, truncated)
	}
	if !strings.Contains(patch, "+0,0 @@") {
		t.Fatalf("expected +0,0 hunk header for pure-delete truncated prefix, got:\n%s", patch)
	}

	// Case 3: Pure-insert file (old empty, h.oldCount == 0 already) truncated on
	// first hunk must keep -0,0 and never double-decrement to -1,0.
	var pureIns strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&pureIns, "brand-new-line-%02d-padding-padding\n", i)
	}
	patch, added, removed, truncated, err = buildUnifiedDiff(ctx, "--- /dev/null", "+++ b/new.txt", nil, []byte(pureIns.String()), 260)
	if err != nil {
		t.Fatalf("buildUnifiedDiff pure insert: %v", err)
	}
	if !truncated || added != 40 || removed != 0 {
		t.Fatalf("pure insert stats: added=%d removed=%d truncated=%v", added, removed, truncated)
	}
	if !strings.Contains(patch, "@@ -0,0 +1,") {
		t.Fatalf("expected -0,0 without double-decrement, got:\n%s", patch)
	}
}
