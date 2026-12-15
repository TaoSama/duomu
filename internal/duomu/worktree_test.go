package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(worktreeGitEnv(),
		"GIT_AUTHOR_NAME=Collie Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Collie Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// initTempGitRepo creates an isolated repository in t.TempDir() with an optional
// bare origin remote so all tests run completely isolated from the host workspace.
func initTempGitRepo(t *testing.T, withRemote bool) (repoDir, remoteDir string) {
	t.Helper()
	base := t.TempDir()
	repoDir = filepath.Join(base, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoDir, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "sub", "file.txt"), []byte("sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "initial commit")

	if withRemote {
		remoteDir = filepath.Join(base, "origin.git")
		runTestGit(t, base, "init", "--bare", remoteDir)
		runTestGit(t, repoDir, "remote", "add", "origin", remoteDir)
		runTestGit(t, repoDir, "push", "-u", "origin", "main")
		runTestGit(t, remoteDir, "symbolic-ref", "HEAD", "refs/heads/main")
		runTestGit(t, repoDir, "remote", "set-head", "origin", "main")
	}
	if real, err := filepath.EvalSymlinks(repoDir); err == nil {
		repoDir = real
	}
	return repoDir, remoteDir
}

func newWorktreeTestSuper(t *testing.T) (*Super, *fakeHerdr) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "claude"
	sp.mu.Unlock()
	return sp, f
}

func managedReclaimReq(wt worktreeCreateResult, dryRun bool) worktreeReclaimRequest {
	return worktreeReclaimRequest{
		Repo:       wt.Repo,
		Path:       wt.Path,
		Branch:     wt.Branch,
		BaseRef:    wt.BaseRef,
		GitDir:     wt.GitDir,
		WorktreeID: wt.WorktreeID,
		Managed:    true,
		DryRun:     dryRun,
	}
}

func TestManagedWorktreeSpawnBindingAndPersistence(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	repoDir, _ := initTempGitRepo(t, true)
	subDir := filepath.Join(repoDir, "sub")
	none := ""

	// Default spawn without --worktree keeps the original directory unchanged.
	plain, startedPlain, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "plain-w", Cwd: repoDir, Task: "normal work", Alias: &none,
	})
	if err != nil {
		t.Fatalf("plain spawn failed: %v", err)
	}
	if err := <-startedPlain; err != nil {
		t.Fatalf("plain worker start failed: %v", err)
	}
	if plain.WorktreeManaged || plain.Cwd != repoDir {
		t.Fatalf("plain spawn unexpectedly altered worktree/cwd: managed=%v cwd=%q", plain.WorktreeManaged, plain.Cwd)
	}

	// Managed worktree spawn from a subdirectory creates under <repo>/.claude/worktrees/<slug>
	// and preserves the relative subdirectory for the worker Cwd.
	w, started, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "wt-worker", Cwd: subDir, Task: "isolated task", Alias: &none,
		Worktree: true,
	})
	if err != nil {
		t.Fatalf("worktree spawn failed: %v", err)
	}
	if err := <-started; err != nil {
		t.Fatalf("worktree worker start failed: %v", err)
	}
	wantWT := filepath.Join(repoDir, ".claude", "worktrees", "wt-worker")
	if !w.WorktreeManaged || w.WorktreeRepo != repoDir || w.WorktreePath != wantWT || w.WorktreeBranch != "collie/wt-worker" {
		t.Fatalf("unexpected worker worktree metadata: %+v", w)
	}
	if w.Cwd != filepath.Join(wantWT, "sub") {
		t.Fatalf("expected worker cwd in worktree subdir %q, got %q", filepath.Join(wantWT, "sub"), w.Cwd)
	}

	// Spawning another managed worktree from inside an existing worktree must NOT nest.
	w2, started2, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "wt-sibling", Cwd: wantWT, Task: "sibling task", Alias: &none,
		Worktree: true, WorktreeBranch: "feat/custom-wt",
	})
	if err != nil {
		t.Fatalf("sibling worktree spawn failed: %v", err)
	}
	if err := <-started2; err != nil {
		t.Fatalf("sibling worker start failed: %v", err)
	}
	wantWT2 := filepath.Join(repoDir, ".claude", "worktrees", "wt-sibling")
	if w2.WorktreePath != wantWT2 || w2.WorktreeBranch != "feat/custom-wt" || w2.WorktreeRepo != repoDir {
		t.Fatalf("unexpected sibling worktree metadata: %+v", w2)
	}

	// Bind worker to a task follow-up and verify TaskWorktree + ManagedWorktree persistence.
	task, err := sp.updateTask(TaskUpdate{
		Action: "start", Path: "tasks/wt-demo.md", Worker: w.Name, Detail: "implement feature",
	})
	if err != nil {
		t.Fatalf("task start failed: %v", err)
	}
	if len(task.Worktrees) != 1 || task.Worktrees[0].Path != wantWT || task.Worktrees[0].Branch != "collie/wt-worker" {
		t.Fatalf("task worktree binding missing: %+v", task.Worktrees)
	}

	// Verify collie show displays worktree metadata.
	shown := sp.showWorker(context.Background(), *w, time.Time{})
	if !strings.Contains(shown, "worktree: "+wantWT) || !strings.Contains(shown, "collie/wt-worker") {
		t.Fatalf("showWorker missing worktree info:\n%s", shown)
	}

	// Verify SQLite persistence across reload, including GitDir & WorktreeID.
	sp.flush()
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState failed: %v", err)
	}
	rec := reloaded.ManagedWorktrees[worktreeKey("", wantWT)]
	if rec == nil || !rec.Managed || rec.Repo != repoDir || rec.Branch != "collie/wt-worker" ||
		rec.TaskPath != "tasks/wt-demo.md" || rec.GitDir == "" || rec.WorktreeID == "" {
		t.Fatalf("reloaded managed_worktrees record mismatch: %+v", rec)
	}
	reloadedWorker := reloaded.Workers[w.Name]
	if reloadedWorker == nil || !reloadedWorker.WorktreeManaged || reloadedWorker.WorktreePath != wantWT {
		t.Fatalf("reloaded worker metadata mismatch: %+v", reloadedWorker)
	}

	// Non-git directory with --worktree must fail with a configuration error.
	nonGit := t.TempDir()
	if _, _, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "bad-nongit", Cwd: nonGit, Task: "fail", Alias: &none, Worktree: true,
	}); err == nil {
		t.Fatal("expected error when spawning --worktree in a non-git directory")
	}

	// Combining --worktree with --resume must fail.
	if _, _, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "bad-resume", Cwd: repoDir, Task: "fail", Alias: &none, Worktree: true, Resume: "sess-1",
	}); err == nil {
		t.Fatal("expected error when combining --worktree with --resume")
	}
}

func TestManagedWorktreeFiveSafetyGates(t *testing.T) {
	ctx := context.Background()
	repoDir, _ := initTempGitRepo(t, true)
	noProcs := func(string) ([]int, error) { return nil, nil }

	t.Run("gate1_ownership_blocks_unregistered_external_main_and_locked", func(t *testing.T) {
		// Unregistered worktree under .claude/worktrees/
		unregPath := filepath.Join(repoDir, ".claude", "worktrees", "manual-wt")
		runTestGit(t, repoDir, "worktree", "add", "-b", "manual/branch", unregPath, "origin/main")
		res := evaluateAndReclaimWorktreeLocal(ctx, worktreeReclaimRequest{
			Repo: repoDir, Path: unregPath, Branch: "manual/branch", Managed: false,
		}, noProcs)
		if res.Reclaimed || res.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for unregistered worktree, got %+v", res)
		}
		if _, err := os.Stat(unregPath); err != nil {
			t.Fatalf("unregistered worktree should still exist: %v", err)
		}

		// Main repo path itself must NEVER be deleted even if Managed=true.
		resMain := evaluateAndReclaimWorktreeLocal(ctx, worktreeReclaimRequest{
			Repo: repoDir, Path: repoDir, Managed: true, WorktreeID: "fake",
		}, noProcs)
		if resMain.Reclaimed || resMain.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for main repo, got %+v", resMain)
		}

		// External directory outside <repo>/.claude/worktrees/
		extDir := filepath.Join(t.TempDir(), "external-wt")
		runTestGit(t, repoDir, "worktree", "add", "-b", "ext/branch", extDir, "origin/main")
		resExt := evaluateAndReclaimWorktreeLocal(ctx, worktreeReclaimRequest{
			Repo: repoDir, Path: extDir, Branch: "ext/branch", Managed: true, WorktreeID: "fake",
		}, noProcs)
		if resExt.Reclaimed || resExt.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for external worktree, got %+v", resExt)
		}

		// Symlink inside .claude/worktrees/ pointing to external directory
		symPath := filepath.Join(repoDir, ".claude", "worktrees", "sym-escape")
		if err := os.Symlink(extDir, symPath); err != nil {
			t.Fatal(err)
		}
		resSym := evaluateAndReclaimWorktreeLocal(ctx, worktreeReclaimRequest{
			Repo: repoDir, Path: symPath, Managed: true, WorktreeID: "fake",
		}, noProcs)
		if resSym.Reclaimed || resSym.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for symlink path, got %+v", resSym)
		}
		_ = os.Remove(symPath)

		// Locked worktree under .claude/worktrees/
		lockedWT, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "locked-wt"})
		if err != nil {
			t.Fatal(err)
		}
		runTestGit(t, repoDir, "worktree", "lock", lockedWT.Path)
		resLocked := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(lockedWT, false), noProcs)
		if resLocked.Reclaimed || resLocked.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for locked worktree, got %+v", resLocked)
		}
		runTestGit(t, repoDir, "worktree", "unlock", lockedWT.Path)
	})

	t.Run("gate1_ownership_blocks_impostor_worktree_and_branch_mismatch", func(t *testing.T) {
		// Create a genuine managed worktree, then manually remove it and recreate
		// a different linked worktree at the exact same path.
		orig, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "impostor-wt"})
		if err != nil {
			t.Fatal(err)
		}
		runTestGit(t, repoDir, "worktree", "remove", orig.Path)
		runTestGit(t, repoDir, "worktree", "add", "-b", "user/impostor-branch", orig.Path, "origin/main")

		resImpostor := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(orig, false), noProcs)
		if resImpostor.Reclaimed || resImpostor.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for impostor worktree at same path, got %+v", resImpostor)
		}
		if _, err := os.Stat(orig.Path); err != nil {
			t.Fatalf("impostor worktree directory must be preserved: %v", err)
		}
		if !gitRefExists(ctx, repoDir, "refs/heads/user/impostor-branch") {
			t.Fatalf("impostor branch must be preserved")
		}

		// Even if recreated on the exact same branch name, the missing/mismatched
		// collie-managed-id token must block reclamation.
		runTestGit(t, repoDir, "worktree", "remove", orig.Path)
		runTestGit(t, repoDir, "worktree", "add", orig.Path, orig.Branch)
		resSameBranchImpostor := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(orig, false), noProcs)
		if resSameBranchImpostor.Reclaimed || resSameBranchImpostor.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block for same-branch impostor, got %+v", resSameBranchImpostor)
		}
		if _, err := os.Stat(orig.Path); err != nil {
			t.Fatalf("same-branch impostor worktree must be preserved: %v", err)
		}
		runTestGit(t, repoDir, "worktree", "remove", orig.Path)

		// Switching an authentic managed worktree to another branch must also be preserved.
		switched, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "switched-wt"})
		if err != nil {
			t.Fatal(err)
		}
		runTestGit(t, switched.Path, "checkout", "-b", "feat/manual-switch")
		resSwitched := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(switched, false), noProcs)
		if resSwitched.Reclaimed || resSwitched.Gate != worktreeGateOwnership {
			t.Fatalf("expected ownership gate block when checked-out branch differs from registration, got %+v", resSwitched)
		}
		if _, err := os.Stat(switched.Path); err != nil {
			t.Fatalf("branch-switched worktree must be preserved: %v", err)
		}
	})

	t.Run("gate1_create_rejects_claude_symlink_escape", func(t *testing.T) {
		symRepo, _ := initTempGitRepo(t, false)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(symRepo, ".claude")); err != nil {
			t.Fatal(err)
		}
		if _, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: symRepo, Slug: "escape-1"}); err == nil {
			t.Fatal("expected createManagedWorktreeLocal to reject .claude symlink escaping repo")
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Fatalf("expected nothing created in symlink target %s, found %d entries", outside, len(entries))
		}

		// Also reject when .claude is real but .claude/worktrees is a symlink outside.
		symRepo2, _ := initTempGitRepo(t, false)
		outside2 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(symRepo2, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside2, filepath.Join(symRepo2, ".claude", "worktrees")); err != nil {
			t.Fatal(err)
		}
		if _, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: symRepo2, Slug: "escape-2"}); err == nil {
			t.Fatal("expected createManagedWorktreeLocal to reject .claude/worktrees symlink escaping repo")
		}
		if entries, _ := os.ReadDir(outside2); len(entries) != 0 {
			t.Fatalf("expected nothing created in symlink target %s, found %d entries", outside2, len(entries))
		}
	})

	t.Run("gate1_missing_target_does_not_prune_unrelated_worktrees", func(t *testing.T) {
		isoRepo, _ := initTempGitRepo(t, true)
		runTestGit(t, isoRepo, "config", "gc.worktreePruneExpire", "now")

		// Create a managed worktree A and an unrelated external linked worktree B.
		wtA, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: isoRepo, Slug: "missing-a"})
		if err != nil {
			t.Fatal(err)
		}
		extBase := t.TempDir()
		extB := filepath.Join(extBase, "ext-b")
		extBMoved := filepath.Join(extBase, "ext-b-away")
		runTestGit(t, isoRepo, "worktree", "add", "-b", "feat/ext-b", extB, "origin/main")
		extBGitDir := runTestGit(t, extB, "rev-parse", "--path-format=absolute", "--git-dir")

		// Temporarily move B aside and remove A's directory directly (leaving stale admin dirs).
		if err := os.Rename(extB, extBMoved); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(wtA.Path); err != nil {
			t.Fatal(err)
		}

		res := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wtA, false), noProcs)
		if !res.Reclaimed || !res.AlreadyGone {
			t.Fatalf("expected missing managed worktree A to be cleanly reconciled, got %+v", res)
		}
		// A's own admin dir was removed, while B's git metadata MUST remain untouched!
		if _, err := os.Stat(wtA.GitDir); !os.IsNotExist(err) {
			t.Fatalf("expected stale managed admin dir %s removed, stat err=%v", wtA.GitDir, err)
		}
		if _, err := os.Stat(extBGitDir); err != nil {
			t.Fatalf("unrelated linked worktree metadata %s must NOT be pruned: %v", extBGitDir, err)
		}
		if err := os.Rename(extBMoved, extB); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("gate2_active_use_blocks_busy_worker_and_live_os_process", func(t *testing.T) {
		wt, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "active-wt"})
		if err != nil {
			t.Fatal(err)
		}
		reqBusy := managedReclaimReq(wt, false)
		reqBusy.BusyPaths = map[string]string{filepath.Join(wt.Path, "sub"): "active worker w1 (working)"}
		resBusy := evaluateAndReclaimWorktreeLocal(ctx, reqBusy, noProcs)
		if resBusy.Reclaimed || resBusy.Gate != worktreeGateActiveUse {
			t.Fatalf("expected active_use block for busy path, got %+v", resBusy)
		}

		// Real OS process holding CWD inside the worktree on Linux
		if runtime.GOOS == "linux" {
			cmd := exec.Command("sleep", "30")
			cmd.Dir = wt.Path
			if err := cmd.Start(); err != nil {
				t.Fatalf("start sleep process: %v", err)
			}
			t.Cleanup(func() {
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			resProc := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), findProcessesInDir)
			if resProc.Reclaimed || resProc.Gate != worktreeGateActiveUse {
				t.Fatalf("expected active_use block for live process in dir, got %+v", resProc)
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			resAfter := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, true), findProcessesInDir)
			if !resAfter.Eligible {
				t.Fatalf("expected eligible after process exited, got %+v", resAfter)
			}
		}

		// Fail-closed when process inspector returns an error
		resErr := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), func(string) ([]int, error) {
			return nil, os.ErrPermission
		})
		if resErr.Reclaimed || resErr.Gate != worktreeGateActiveUse {
			t.Fatalf("expected fail-closed active_use on procCheck error, got %+v", resErr)
		}
	})

	t.Run("gate3_clean_tree_blocks_dirty_staged_untracked_and_git_ignored", func(t *testing.T) {
		isoRepo, _ := initTempGitRepo(t, true)
		// Configure repo .gitignore, .git/info/exclude, and core.excludesFile.
		if err := os.WriteFile(filepath.Join(isoRepo, ".gitignore"), []byte(".env.local\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, isoRepo, "add", ".gitignore")
		runTestGit(t, isoRepo, "commit", "-m", "add gitignore")
		runTestGit(t, isoRepo, "push", "origin", "main")

		if err := os.WriteFile(filepath.Join(isoRepo, ".git", "info", "exclude"), []byte("shared-exclude.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		globalIgnore := filepath.Join(t.TempDir(), "global-excludes")
		if err := os.WriteFile(globalIgnore, []byte("private-scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, isoRepo, "config", "core.excludesFile", globalIgnore)

		wt, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: isoRepo, Slug: "dirty-wt"})
		if err != nil {
			t.Fatal(err)
		}

		// P0 regression: git-ignored local files from .gitignore, .git/info/exclude,
		// and core.excludesFile must ALL block both dry-run and real reclamation.
		for _, ignoredName := range []string{".env.local", "shared-exclude.txt", "private-scratch"} {
			p := filepath.Join(wt.Path, ignoredName)
			if err := os.WriteFile(p, []byte("unique local note\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			resDry := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, true), noProcs)
			if resDry.Eligible || resDry.Gate != worktreeGateCleanTree || !strings.Contains(resDry.Reason, "ignored") {
				t.Fatalf("dry-run must block ignored file %s with clean_tree reason, got %+v", ignoredName, resDry)
			}
			resReal := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
			if resReal.Reclaimed || resReal.Gate != worktreeGateCleanTree {
				t.Fatalf("reclaim must block ignored file %s, got %+v", ignoredName, resReal)
			}
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("ignored file %s must NOT be deleted: %v", ignoredName, err)
			}
			_ = os.Remove(p)
		}

		// Untracked file inside nested directory
		nested := filepath.Join(wt.Path, "scratch")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nested, "note.txt"), []byte("wip\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resUntracked := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resUntracked.Reclaimed || resUntracked.Gate != worktreeGateCleanTree {
			t.Fatalf("expected clean_tree block for untracked file, got %+v", resUntracked)
		}
		_ = os.RemoveAll(nested)

		// Unstaged modification
		if err := os.WriteFile(filepath.Join(wt.Path, "README.md"), []byte("modified\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resMod := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resMod.Reclaimed || resMod.Gate != worktreeGateCleanTree {
			t.Fatalf("expected clean_tree block for unstaged edit, got %+v", resMod)
		}

		// Staged modification
		runTestGit(t, wt.Path, "add", "README.md")
		resStaged := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resStaged.Reclaimed || resStaged.Gate != worktreeGateCleanTree {
			t.Fatalf("expected clean_tree block for staged edit, got %+v", resStaged)
		}
	})

	t.Run("gate4_no_unpushed_blocks_local_commits_and_local_upstream_allows_pushed_or_merged", func(t *testing.T) {
		wt, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "unpushed-wt"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt.Path, "feature.txt"), []byte("v1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, wt.Path, "add", "feature.txt")
		runTestGit(t, wt.Path, "commit", "-m", "feat: local only")

		// Local-only commit must be blocked by Gate 4.
		resBlocked := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resBlocked.Reclaimed || resBlocked.Gate != worktreeGateNoUnpushed {
			t.Fatalf("expected no_unpushed block for unpushed commit, got %+v", resBlocked)
		}

		// P1 regression: pointing branch upstream to a local branch (remote = ".")
		// must NOT fool Gate 4 when a real remote exists and commit is unpushed!
		runTestGit(t, wt.Path, "branch", "local-mirror", "HEAD")
		runTestGit(t, wt.Path, "branch", "--set-upstream-to=local-mirror")
		resLocalUp := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resLocalUp.Reclaimed || resLocalUp.Gate != worktreeGateNoUnpushed {
			t.Fatalf("expected no_unpushed block when upstream is a local branch (remote=.), got %+v", resLocalUp)
		}
		runTestGit(t, wt.Path, "branch", "--unset-upstream")

		// Push branch to real origin: now Gate 4 passes, worktree is reclaimed, unmerged local branch stays.
		runTestGit(t, wt.Path, "push", "-u", "origin", wt.Branch)
		resDry := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, true), noProcs)
		if !resDry.Eligible || resDry.Reclaimed {
			t.Fatalf("expected dry-run eligible without removal, got %+v", resDry)
		}
		if _, err := os.Stat(wt.Path); err != nil {
			t.Fatalf("dry-run must not delete worktree: %v", err)
		}

		resReclaimed := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if !resReclaimed.Reclaimed || resReclaimed.BranchDeleted {
			t.Fatalf("expected pushed unmerged worktree reclaimed while keeping branch, got %+v", resReclaimed)
		}
		if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
			t.Fatalf("reclaimed worktree directory should be removed, stat err=%v", err)
		}
		if !gitRefExists(ctx, repoDir, "refs/heads/"+wt.Branch) {
			t.Fatalf("unmerged pushed local branch %s should be retained", wt.Branch)
		}

		// Second worktree whose commit is merged into origin/main: reclaimed AND local branch deleted.
		wtMerged, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "merged-wt"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wtMerged.Path, "merged.txt"), []byte("done\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, wtMerged.Path, "add", "merged.txt")
		runTestGit(t, wtMerged.Path, "commit", "-m", "feat: to merge")
		runTestGit(t, repoDir, "merge", "--no-ff", wtMerged.Branch, "-m", "merge wt")
		runTestGit(t, repoDir, "push", "origin", "main")

		resMerged := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wtMerged, false), noProcs)
		if !resMerged.Reclaimed || !resMerged.BranchDeleted {
			t.Fatalf("expected merged worktree reclaimed and local branch deleted, got %+v", resMerged)
		}
		if gitRefExists(ctx, repoDir, "refs/heads/"+wtMerged.Branch) {
			t.Fatalf("merged local branch %s should have been safely deleted", wtMerged.Branch)
		}
	})

	t.Run("gate4_pure_local_repo_without_remote", func(t *testing.T) {
		localRepo, _ := initTempGitRepo(t, false)
		wt, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: localRepo, Slug: "local-wt"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt.Path, "local.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, wt.Path, "add", "local.txt")
		runTestGit(t, wt.Path, "commit", "-m", "local commit")

		resBlocked := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if resBlocked.Reclaimed || resBlocked.Gate != worktreeGateNoUnpushed {
			t.Fatalf("expected no_unpushed block for unmerged local-only commit, got %+v", resBlocked)
		}

		// Merge into local main: now safe to reclaim.
		runTestGit(t, localRepo, "merge", "--no-ff", wt.Branch, "-m", "merge local")
		resOK := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wt, false), noProcs)
		if !resOK.Reclaimed || !resOK.BranchDeleted {
			t.Fatalf("expected local merged worktree reclaimed, got %+v", resOK)
		}
	})

	t.Run("gate5_branch_safety_blocks_detached_protected_and_inprogress_op", func(t *testing.T) {
		// Detached HEAD at origin/main (0 unpushed commits, clean tree)
		wtDet, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "detached-wt"})
		if err != nil {
			t.Fatal(err)
		}
		runTestGit(t, wtDet.Path, "checkout", "--detach", "origin/main")
		resDet := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wtDet, false), noProcs)
		if resDet.Reclaimed || resDet.Gate != worktreeGateBranchSafety {
			t.Fatalf("expected branch_safety block for detached HEAD, got %+v", resDet)
		}

		// Protected branch (e.g. release/v1) pushed to origin (0 unpushed, clean tree)
		wtProt, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "prot-wt"})
		if err != nil {
			t.Fatal(err)
		}
		runTestGit(t, wtProt.Path, "checkout", "-b", "release/v1")
		runTestGit(t, wtProt.Path, "push", "-u", "origin", "release/v1")
		reqProt := managedReclaimReq(wtProt, false)
		reqProt.Branch = "release/v1"
		resProt := evaluateAndReclaimWorktreeLocal(ctx, reqProt, noProcs)
		if resProt.Reclaimed || resProt.Gate != worktreeGateBranchSafety {
			t.Fatalf("expected branch_safety block for protected branch, got %+v", resProt)
		}

		// In-progress git operation marker (BISECT_LOG on clean tree)
		wtOp, err := createManagedWorktreeLocal(ctx, t.TempDir(), worktreeCreateRequest{Cwd: repoDir, Slug: "bisect-wt"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wtOp.GitDir, "BISECT_LOG"), []byte("# bisect\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		resOp := evaluateAndReclaimWorktreeLocal(ctx, managedReclaimReq(wtOp, false), noProcs)
		if resOp.Reclaimed || resOp.Gate != worktreeGateBranchSafety {
			t.Fatalf("expected branch_safety block for in-progress git op, got %+v", resOp)
		}
		_ = os.Remove(filepath.Join(wtOp.GitDir, "BISECT_LOG"))
	})
}

func TestManagedWorktreeConcurrentPruneAndResumeMutex(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	repoDir, _ := initTempGitRepo(t, true)
	none := ""

	w, started, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "race-wt", Cwd: repoDir, Task: "initial", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	w.Session = "sess-race-1"
	sp.mu.Unlock()
	wtPath := w.WorktreePath
	if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
		t.Fatal(err)
	}

	// Pause PruneWorktrees inside procCheck and attempt concurrent resume + ordinary spawn.
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	sp.worktreeProcCheck = func(string) ([]int, error) {
		once.Do(func() { close(entered) })
		<-release
		return nil, nil
	}

	pruneDone := make(chan worktreePruneResult, 1)
	go func() {
		res, _ := sp.PruneWorktrees(context.Background(), worktreePruneRequest{Worker: w.Name})
		pruneDone <- res
	}()

	<-entered

	// While prune is in-flight, resume MUST fail fast instead of binding to a doomed directory.
	if _, _, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: w.Name, Cwd: wtPath, Task: "resume during prune", Alias: &none, Resume: "sess-race-1",
	}); err == nil || !strings.Contains(err.Error(), "reclaimed") {
		close(release)
		t.Fatalf("expected retryable error on resume during in-flight prune, got %v", err)
	}

	// Ordinary spawn targeting the reclaiming worktree MUST also fail fast.
	if _, _, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "bystander", Cwd: wtPath, Task: "spawn during prune", Alias: &none,
	}); err == nil || !strings.Contains(err.Error(), "reclaimed") {
		close(release)
		t.Fatalf("expected retryable error on ordinary spawn during in-flight prune, got %v", err)
	}

	close(release)
	pruneRes := <-pruneDone
	if pruneRes.Reclaimed != 1 {
		t.Fatalf("expected prune to reclaim cleanly after blocking concurrent spawns, got %+v", pruneRes)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed, stat err=%v", wtPath, err)
	}

	// After prune completes, resume MUST fail with already-reclaimed and NOT recreate the directory.
	if _, _, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: w.Name, Cwd: wtPath, Task: "resume after prune", Alias: &none, Resume: "sess-race-1",
	}); err == nil || !strings.Contains(err.Error(), "reclaimed") {
		t.Fatalf("expected error on resume after prune, got %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("resume after prune must NOT recreate empty directory %s", wtPath)
	}

	// Reverse order: an active spawn/resume reservation MUST block prune immediately.
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	w2, started2, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "reserve-wt", Cwd: repoDir, Task: "second", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-started2; err != nil {
		t.Fatal(err)
	}
	wt2Path := w2.WorktreePath
	if err := sp.s.stopWorker(context.Background(), w2.Name); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	rKey, err := sp.reserveWorktreeDirLocked("", wt2Path)
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	resBlocked, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{Worker: w2.Name})
	if err != nil {
		t.Fatal(err)
	}
	if resBlocked.Reclaimed != 0 || len(resBlocked.Results) != 1 || resBlocked.Results[0].Gate != worktreeGateActiveUse {
		t.Fatalf("expected active_use block while reservation held, got %+v", resBlocked)
	}
	if _, err := os.Stat(wt2Path); err != nil {
		t.Fatalf("reserved worktree must remain intact: %v", err)
	}
	sp.mu.Lock()
	sp.releaseWorktreeDirLocked(rKey)
	sp.mu.Unlock()
}

func TestManagedWorktreeRepoFilterSymlinkCanonicalization(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	repoDir, _ := initTempGitRepo(t, true)
	none := ""

	// Create a symlink alias to the repository (e.g. a home directory that is itself a symlink).
	aliasDir := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(repoDir, aliasDir); err != nil {
		t.Fatal(err)
	}

	w, started, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "alias-wt", Cwd: aliasDir, Task: "via alias", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
		t.Fatal(err)
	}

	// List must find the worktree via canonical path, symlink alias, AND subdirectory.
	for _, filter := range []string{repoDir, aliasDir, filepath.Join(aliasDir, "sub")} {
		got := sp.ListWorktreesCtx(context.Background(), "", filter, false)
		if len(got) != 1 || got[0].Path != w.WorktreePath {
			t.Fatalf("ListWorktreesCtx(repo=%q) = %+v, want 1 match (%s)", filter, got, w.WorktreePath)
		}
	}

	// Dry-run prune via symlink alias must also match and evaluate the worktree.
	dry, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{DryRun: true, Repo: aliasDir})
	if err != nil {
		t.Fatal(err)
	}
	if dry.Checked != 1 || dry.Eligible != 1 {
		t.Fatalf("PruneWorktrees(repo=%q) = %+v, want checked=1 eligible=1", aliasDir, dry)
	}
}

func TestManagedWorktreeLifecycleStopTaskCloseCooldownAndResume(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	repoDir, _ := initTempGitRepo(t, true)
	none := ""

	// 1. Worker bound to an open task: stopping worker must NOT reclaim while task is open.
	sp.setWorktreeCooldown(0)
	w, started, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "task-wt-worker", Cwd: repoDir, Task: "work on task", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatalf("spawn failed: %v", err)
	}
	if err := <-started; err != nil {
		t.Fatalf("worker start failed: %v", err)
	}
	wtPath := w.WorktreePath
	if _, err := sp.updateTask(TaskUpdate{
		Action: "start", Path: "tasks/open-work.md", Worker: w.Name, Detail: "started",
	}); err != nil {
		t.Fatalf("task start failed: %v", err)
	}
	if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
		t.Fatalf("stopWorker failed: %v", err)
	}
	if _, err := os.Stat(wtPath); err != nil {
		t.Fatalf("worktree must stay intact while bound task is still open: %v", err)
	}
	// Even manual prune must keep it while the bound task is open!
	pruneOpen, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{Worker: w.Name})
	if err != nil {
		t.Fatalf("PruneWorktrees failed: %v", err)
	}
	if pruneOpen.Reclaimed != 0 || len(pruneOpen.Results) != 1 || pruneOpen.Results[0].Gate != worktreeGateActiveUse {
		t.Fatalf("expected active_use block for open task during prune, got %+v", pruneOpen)
	}

	// Closing the task now makes the clean worktree eligible and reclaims it (cooldown == 0).
	if _, err := sp.updateTask(TaskUpdate{
		Action: "close", Path: "tasks/open-work.md", Outcome: taskOutcomeDone, Detail: "shipped",
	}); err != nil {
		t.Fatalf("task close failed: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree reclaimed after task close (cooldown=0), stat err=%v", err)
	}

	// 2. Cooldown test (default 24h) + resume cancels pending reclaim.
	sp.setWorktreeCooldown(24 * time.Hour)
	w2, started2, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "cooldown-worker", Cwd: repoDir, Task: "cooldown test", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatalf("spawn 2 failed: %v", err)
	}
	if err := <-started2; err != nil {
		t.Fatalf("start 2 failed: %v", err)
	}
	sp.mu.Lock()
	w2.Session = "sess-resume-1"
	sp.mu.Unlock()
	wt2Path := w2.WorktreePath
	if err := sp.s.stopWorker(context.Background(), w2.Name); err != nil {
		t.Fatalf("stopWorker 2 failed: %v", err)
	}
	// Before 24h elapses, reclaimDueWorktrees must NOT delete it.
	dueEarly := sp.reclaimDueWorktrees(context.Background(), nil, time.Now().Add(2*time.Hour))
	if len(dueEarly) != 0 {
		t.Fatalf("expected 0 due worktrees before cooldown, got %+v", dueEarly)
	}
	if _, err := os.Stat(wt2Path); err != nil {
		t.Fatalf("worktree deleted prematurely before cooldown: %v", err)
	}

	// Resuming the stopped worker cancels the pending ReclaimAfter.
	w2Resumed, startedResume, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: w2.Name, Cwd: wt2Path, Task: "resume work", Alias: &none, Resume: "sess-resume-1",
	})
	if err != nil {
		t.Fatalf("resume spawn failed: %v", err)
	}
	if err := <-startedResume; err != nil {
		t.Fatalf("resume start failed: %v", err)
	}
	if !w2Resumed.WorktreeManaged || w2Resumed.WorktreePath != wt2Path {
		t.Fatalf("resumed worker lost managed worktree metadata: %+v", w2Resumed)
	}
	sp.mu.Lock()
	rec2 := sp.st.ManagedWorktrees[worktreeKey("", wt2Path)]
	reclaimCleared := rec2 != nil && rec2.ReclaimAfter.IsZero()
	sp.mu.Unlock()
	if !reclaimCleared {
		t.Fatalf("expected resume to clear ReclaimAfter, got %+v", rec2)
	}

	// Stop again and simulate 25 hours passing -> automatic reclaim cleans it up!
	if err := sp.s.stopWorker(context.Background(), w2Resumed.Name); err != nil {
		t.Fatalf("stopWorker resumed failed: %v", err)
	}
	dueLate := sp.reclaimDueWorktrees(context.Background(), nil, time.Now().Add(25*time.Hour))
	if len(dueLate) != 1 || !dueLate[0].Reclaimed {
		t.Fatalf("expected worktree reclaimed after 25h cooldown, got %+v", dueLate)
	}
	if _, err := os.Stat(wt2Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree removed after cooldown elapsed, stat err=%v", err)
	}
}

func TestManagedWorktreePruneDryRunUnregisteredAndHTTPAPI(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	repoDir, _ := initTempGitRepo(t, true)
	none := ""

	// Create one managed clean worktree (stopped) and one historical unregistered clean + dirty pair.
	w, started, err := sp.Spawn(SpawnSpec{
		Kind: "claude", Name: "managed-clean", Cwd: repoDir, Task: "clean", Alias: &none, Worktree: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
		t.Fatal(err)
	}

	legacyClean := filepath.Join(repoDir, ".claude", "worktrees", "legacy-clean")
	runTestGit(t, repoDir, "worktree", "add", "-b", "feat/legacy-clean", legacyClean, "origin/main")
	legacyDirty := filepath.Join(repoDir, ".claude", "worktrees", "legacy-dirty")
	runTestGit(t, repoDir, "worktree", "add", "-b", "feat/legacy-dirty", legacyDirty, "origin/main")
	if err := os.WriteFile(filepath.Join(legacyDirty, "untracked.tmp"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Default prune (without --include-unregistered) only touches managed worktrees.
	dryRes, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{DryRun: true, Repo: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if dryRes.Checked != 1 || dryRes.Eligible != 1 || dryRes.Reclaimed != 0 {
		t.Fatalf("unexpected default dry-run result: %+v", dryRes)
	}

	// Prune with --include-unregistered + --dry-run sees all 3: 2 eligible, 1 kept (dirty).
	unregDry, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{
		DryRun: true, Repo: repoDir, IncludeUnregistered: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if unregDry.Checked != 3 || unregDry.Eligible != 2 || unregDry.Reclaimed != 0 || unregDry.Kept != 1 {
		t.Fatalf("unexpected include-unregistered dry-run result: %+v", unregDry)
	}

	// Exercise Hub HTTP API endpoints: GET /api/super/worktrees and POST /api/super/worktrees/prune.
	sp.s.token = "test-tok"
	srv := httptest.NewServer(sp.s.Routes())
	defer srv.Close()

	reqList, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/super/worktrees", nil)
	reqList.Header.Set("Authorization", "Bearer test-tok")
	respList, err := http.DefaultClient.Do(reqList)
	if err != nil || respList.StatusCode != 200 {
		t.Fatalf("GET /api/super/worktrees failed: resp=%v err=%v", respList, err)
	}
	var listPayload struct {
		Worktrees []ManagedWorktree `json:"worktrees"`
	}
	if err := json.NewDecoder(respList.Body).Decode(&listPayload); err != nil {
		t.Fatal(err)
	}
	respList.Body.Close()
	if len(listPayload.Worktrees) != 1 || listPayload.Worktrees[0].Path != w.WorktreePath {
		t.Fatalf("unexpected HTTP worktree list: %+v", listPayload.Worktrees)
	}

	pruneBody, _ := json.Marshal(worktreePruneRequest{
		DryRun: false, Repo: repoDir, IncludeUnregistered: true,
	})
	reqPrune, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/super/worktrees/prune", bytes.NewReader(pruneBody))
	reqPrune.Header.Set("Authorization", "Bearer test-tok")
	reqPrune.Header.Set("Content-Type", "application/json")
	respPrune, err := http.DefaultClient.Do(reqPrune)
	if err != nil || respPrune.StatusCode != 200 {
		t.Fatalf("POST /api/super/worktrees/prune failed: resp=%v err=%v", respPrune, err)
	}
	var pruneOut worktreePruneResult
	if err := json.NewDecoder(respPrune.Body).Decode(&pruneOut); err != nil {
		t.Fatal(err)
	}
	respPrune.Body.Close()
	if pruneOut.Checked != 3 || pruneOut.Reclaimed != 2 || pruneOut.Kept != 1 {
		t.Fatalf("unexpected HTTP prune result: %+v", pruneOut)
	}
	if _, err := os.Stat(w.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("managed-clean should be removed")
	}
	if _, err := os.Stat(legacyClean); !os.IsNotExist(err) {
		t.Fatalf("legacy-clean should be removed")
	}
	if _, err := os.Stat(legacyDirty); err != nil {
		t.Fatalf("legacy-dirty MUST be preserved: %v", err)
	}
}

func TestManagedWorktreeConcurrentCreationConflictSafety(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	repoDir, _ := initTempGitRepo(t, true)
	m, err := sp.s.herdr.machine("")
	if err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	results := make([]worktreeCreateResult, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := sp.s.createManagedWorktreeOn(context.Background(), m, repoDir, "parallel-slug", "")
			results[idx] = res
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	paths := map[string]bool{}
	branches := map[string]bool{}
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent worktree creation %d failed: %v", i, errs[i])
		}
		if paths[results[i].Path] {
			t.Fatalf("duplicate worktree path allocated concurrently: %s", results[i].Path)
		}
		if branches[results[i].Branch] {
			t.Fatalf("duplicate worktree branch allocated concurrently: %s", results[i].Branch)
		}
		paths[results[i].Path] = true
		branches[results[i].Branch] = true
		if _, err := os.Stat(results[i].Path); err != nil {
			t.Fatalf("created worktree missing on disk: %s (%v)", results[i].Path, err)
		}
	}
}

func TestManagedWorktreeRemoteNodeRoundTrip(t *testing.T) {
	nodeBase := t.TempDir()
	nodeRealHome := filepath.Join(nodeBase, "real-home")
	nodeAliasHome := filepath.Join(nodeBase, "alias-home")
	nodeRepo := filepath.Join(nodeRealHome, "repo")
	if err := os.MkdirAll(nodeRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nodeRealHome, nodeAliasHome); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, nodeRepo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(nodeRepo, "a.txt"), []byte("node\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, nodeRepo, "add", ".")
	runTestGit(t, nodeRepo, "commit", "-m", "init")
	if real, err := filepath.EvalSymlinks(nodeRepo); err == nil {
		nodeRepo = real
	}

	nodeSrv := &Server{home: nodeAliasHome, node: true, web: fstest.MapFS{}}
	nodeHTTP := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeHTTP.Close()
	nodeURL, _ := url.Parse(nodeHTTP.URL)

	sp, _ := newWorktreeTestSuper(t)
	box := &Machine{
		ID: "remote-1", Name: "worker-box", Home: nodeAliasHome, Online: true,
		client: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cp := req.Clone(req.Context())
				cp.URL.Scheme, cp.URL.Host, cp.RequestURI = nodeURL.Scheme, nodeURL.Host, ""
				return http.DefaultTransport.RoundTrip(cp)
			}),
		},
	}
	sp.s.herdr.attach(box)

	created, err := sp.s.createManagedWorktreeOn(context.Background(), box, "~/repo", "node-wt", "")
	if err != nil {
		t.Fatalf("remote createManagedWorktreeOn failed: %v", err)
	}
	if created.Repo != nodeRepo || !strings.HasPrefix(created.Path, filepath.Join(nodeRepo, ".claude", "worktrees")) ||
		created.GitDir == "" || created.WorktreeID == "" {
		t.Fatalf("unexpected remote worktree result: %+v", created)
	}

	// Register on Hub and verify remote symlink alias filtering works for list & prune!
	sp.mu.Lock()
	sp.registerManagedWorktreeLocked(&ManagedWorktree{
		Machine:    box.ID,
		Repo:       created.Repo,
		Path:       created.Path,
		Branch:     created.Branch,
		BaseRef:    created.BaseRef,
		GitDir:     created.GitDir,
		WorktreeID: created.WorktreeID,
		Managed:    true,
		CreatedAt:  time.Now(),
	})
	sp.mu.Unlock()

	aliasFilter := filepath.Join(nodeAliasHome, "repo")
	listed := sp.ListWorktreesCtx(context.Background(), box.Name, aliasFilter, false)
	if len(listed) != 1 || listed[0].Path != created.Path {
		t.Fatalf("remote ListWorktreesCtx(repo=%q) = %+v, want 1 match", aliasFilter, listed)
	}

	// Scan should find the created linked worktree.
	scanned, err := sp.s.scanRepoWorktreesOn(context.Background(), box.ID, "~/repo")
	if err != nil {
		t.Fatalf("remote scanRepoWorktreesOn failed: %v", err)
	}
	if len(scanned.Entries) != 1 || scanned.Entries[0].Path != created.Path {
		t.Fatalf("unexpected remote scan entries: %+v", scanned)
	}

	// Prune via remote alias filter should pass all 5 gates and remove the clean worktree.
	pruned, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{
		Machine: box.Name, Repo: aliasFilter,
	})
	if err != nil {
		t.Fatalf("remote PruneWorktrees failed: %v", err)
	}
	if pruned.Reclaimed != 1 || len(pruned.Results) != 1 || !pruned.Results[0].BranchDeleted {
		t.Fatalf("expected remote worktree reclaimed and branch deleted, got %+v", pruned)
	}
	if _, err := os.Stat(created.Path); !os.IsNotExist(err) {
		t.Fatalf("remote worktree directory should be removed, stat err=%v", err)
	}
}

func TestManagedWorktreeSuperSpawnHTTPAndTickSweep(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	repoDir, _ := initTempGitRepo(t, true)
	sp.s.token = "test-tok"
	srv := httptest.NewServer(sp.s.Routes())
	defer srv.Close()

	// POST /api/super/spawn with worktree=true returns worktree metadata.
	body, _ := json.Marshal(map[string]any{
		"kind": "claude", "name": "http-wt", "cwd": repoDir, "task": "do isolated work",
		"alias": "", "worktree": true,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/super/spawn", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 202 {
		t.Fatalf("POST /api/super/spawn failed: resp=%v err=%v", resp, err)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wtPath, _ := out["worktree_path"].(string)
	wtBranch, _ := out["worktree_branch"].(string)
	if wtPath != filepath.Join(repoDir, ".claude", "worktrees", "http-wt") || wtBranch != "collie/http-wt" {
		t.Fatalf("unexpected superSpawn worktree response: %+v", out)
	}

	// POST /api/super/spawn rejecting --worktree + --resume.
	badBody, _ := json.Marshal(map[string]any{
		"resume": "http-wt", "task": "resume", "worktree": true,
	})
	badReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/super/spawn", bytes.NewReader(badBody))
	badReq.Header.Set("Authorization", "Bearer test-tok")
	badReq.Header.Set("Content-Type", "application/json")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil || badResp.StatusCode != 400 {
		t.Fatalf("expected 400 for --worktree + --resume, got resp=%v err=%v", badResp, err)
	}
	badResp.Body.Close()

	// Stop worker with default 24h cooldown, then invoke tickManagedWorktrees at +25h.
	if err := sp.s.stopWorker(context.Background(), "http-wt"); err != nil {
		t.Fatal(err)
	}
	sp.tickManagedWorktrees(context.Background(), map[string]bool{"": true}, time.Now().Add(25*time.Hour))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(wtPath); os.IsNotExist(err) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected tickManagedWorktrees to reclaim %s asynchronously", wtPath)
	}
	// Wait for the background sweep goroutine to clear worktreeSweeping cleanly.
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		sweeping := sp.worktreeSweeping
		sp.mu.Unlock()
		if !sweeping {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestManagedWorktreeSpawnCreateVsUnregisteredPrune(t *testing.T) {
	sp, _ := newWorktreeTestSuper(t)
	sp.worktreeProcCheck = func(string) ([]int, error) { return nil, nil }
	repoDir, _ := initTempGitRepo(t, true)
	none := ""

	// Pause Spawn right after node worktree creation and BEFORE Hub registers
	// the ManagedWorktree or reserves its path. A concurrent --include-unregistered
	// prune must classify the newly-created checkout as active_use and preserve it.
	createdCh := make(chan worktreeCreateResult, 1)
	releaseSpawn := make(chan struct{})
	sp.mu.Lock()
	sp.worktreeAfterCreateHook = func(res worktreeCreateResult) {
		createdCh <- res
		<-releaseSpawn
	}
	sp.mu.Unlock()

	type spawnOut struct {
		w       *Worker
		started <-chan error
		err     error
	}
	spawnDone := make(chan spawnOut, 1)
	go func() {
		w, started, err := sp.Spawn(SpawnSpec{
			Kind: "claude", Name: "creating-wt", Cwd: repoDir, Task: "concurrent create", Alias: &none, Worktree: true,
		})
		spawnDone <- spawnOut{w: w, started: started, err: err}
	}()

	created := <-createdCh

	// Interleave both dry-run and real unregistered prune while Spawn is paused.
	pruneRes, err := sp.PruneWorktrees(context.Background(), worktreePruneRequest{
		DryRun: false, Repo: repoDir, IncludeUnregistered: true,
	})
	if err != nil {
		close(releaseSpawn)
		t.Fatalf("PruneWorktrees failed: %v", err)
	}
	if pruneRes.Reclaimed != 0 || pruneRes.Kept != 1 || len(pruneRes.Results) != 1 || pruneRes.Results[0].Gate != worktreeGateActiveUse {
		close(releaseSpawn)
		t.Fatalf("expected unregistered prune to keep in-flight created worktree via active_use, got %+v", pruneRes)
	}

	close(releaseSpawn)
	out := <-spawnDone
	if out.err != nil {
		t.Fatalf("Spawn failed after concurrent unregistered prune: %v", out.err)
	}
	if err := <-out.started; err != nil {
		t.Fatalf("worker start failed: %v", err)
	}
	if !out.w.WorktreeManaged || out.w.WorktreePath != created.Path {
		t.Fatalf("worker missing managed worktree binding: %+v", out.w)
	}
	if _, err := os.Stat(created.Path); err != nil {
		t.Fatalf("newly-created worktree directory must still exist: %v", err)
	}
	if !gitRefExists(context.Background(), repoDir, "refs/heads/"+created.Branch) {
		t.Fatalf("newly-created worktree branch %s must still exist", created.Branch)
	}
}
