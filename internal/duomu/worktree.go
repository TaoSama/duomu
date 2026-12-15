package duomu

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// Five fail-closed safety gates evaluated before reclaiming any worktree.
	worktreeGateOwnership    = "ownership"     // Gate 1: managed registration, identity token, & safe <repo>/.claude/worktrees/<slug> path
	worktreeGateActiveUse    = "active_use"    // Gate 2: no active worker/open task binding and no live process in dir
	worktreeGateCleanTree    = "clean_tree"    // Gate 3: no staged, unstaged, untracked, or git-ignored files
	worktreeGateNoUnpushed   = "no_unpushed"   // Gate 4: ahead == 0 (pushed to real remote tracking ref or merged into target branch)
	worktreeGateBranchSafety = "branch_safety" // Gate 5: not detached HEAD, no in-progress git op, not a protected branch

	worktreeRelRoot         = ".claude/worktrees"
	worktreeBranchPrefix    = "collie/"
	worktreeIdentityFile    = "collie-managed-id"
	defaultWorktreeCooldown = 24 * time.Hour
	worktreeSweepInterval   = 10 * time.Minute
	worktreeGitTimeout      = 15 * time.Second
	worktreeMaxSlugAttempts = 32
)

// ManagedWorktree is the durable Hub record of a Collie-created git worktree.
type ManagedWorktree struct {
	Machine        string    `json:"machine,omitempty"` // "" = hub machine
	Repo           string    `json:"repo"`              // canonical main repository root on that machine
	Path           string    `json:"path"`              // canonical worktree root (<repo>/.claude/worktrees/<slug>)
	Branch         string    `json:"branch"`            // branch created for this worktree
	BaseRef        string    `json:"base_ref,omitempty"`
	GitDir         string    `json:"git_dir,omitempty"`     // canonical linked worktree admin dir (<repo>/.git/worktrees/<name>)
	WorktreeID     string    `json:"worktree_id,omitempty"` // unique identity token stored in <git_dir>/collie-managed-id
	Managed        bool      `json:"managed"`
	Worker         string    `json:"worker,omitempty"`
	WorkerCreated  time.Time `json:"worker_created,omitzero"`
	TaskPath       string    `json:"task_path,omitempty"`
	CreatedAt      time.Time `json:"created_at,omitzero"`
	ReclaimAfter   time.Time `json:"reclaim_after,omitzero"`
	ReclaimedAt    time.Time `json:"reclaimed_at,omitzero"`
	LastCheckAt    time.Time `json:"last_check_at,omitzero"`
	LastSkipGate   string    `json:"last_skip_gate,omitempty"`
	LastSkipReason string    `json:"last_skip_reason,omitempty"`
}

// TaskWorktree records a managed worktree bound to a TaskFollowup.
type TaskWorktree struct {
	Machine string `json:"machine,omitempty"`
	Repo    string `json:"repo"`
	Path    string `json:"path"`
	Branch  string `json:"branch,omitempty"`
	Managed bool   `json:"managed"`
}

type worktreeCreateRequest struct {
	Cwd    string `json:"cwd"`
	Slug   string `json:"slug"`
	Branch string `json:"branch,omitempty"`
}

type worktreeCreateResult struct {
	Repo       string `json:"repo"`
	Path       string `json:"path"`
	Cwd        string `json:"cwd"`
	Branch     string `json:"branch"`
	BaseRef    string `json:"base_ref,omitempty"`
	GitDir     string `json:"git_dir,omitempty"`
	WorktreeID string `json:"worktree_id,omitempty"`
}

type worktreeReclaimRequest struct {
	Repo              string            `json:"repo"`
	Path              string            `json:"path"`
	Branch            string            `json:"branch,omitempty"`
	BaseRef           string            `json:"base_ref,omitempty"`
	GitDir            string            `json:"git_dir,omitempty"`
	WorktreeID        string            `json:"worktree_id,omitempty"`
	Managed           bool              `json:"managed"`
	AllowUnregistered bool              `json:"allow_unregistered,omitempty"`
	DryRun            bool              `json:"dry_run,omitempty"`
	BusyPaths         map[string]string `json:"busy_paths,omitempty"` // path -> human-readable reason
}

type worktreeReclaimResult struct {
	Machine       string `json:"machine,omitempty"`
	Repo          string `json:"repo"`
	Path          string `json:"path"`
	Branch        string `json:"branch,omitempty"`
	Worker        string `json:"worker,omitempty"`
	TaskPath      string `json:"task_path,omitempty"`
	Managed       bool   `json:"managed"`
	DryRun        bool   `json:"dry_run,omitempty"`
	Eligible      bool   `json:"eligible"`
	Reclaimed     bool   `json:"reclaimed"`
	AlreadyGone   bool   `json:"already_gone,omitempty"`
	BranchDeleted bool   `json:"branch_deleted,omitempty"`
	Gate          string `json:"gate,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type worktreeScanRequest struct {
	Repo string `json:"repo"`
}

type worktreeScanEntry struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Branch string `json:"branch,omitempty"`
}

type worktreeScanResult struct {
	Repo    string              `json:"repo"`
	Entries []worktreeScanEntry `json:"entries"`
}

type worktreeResolveRepoRequest struct {
	Repo string `json:"repo"`
}

type worktreeResolveRepoResult struct {
	Repo string `json:"repo"`
}

type worktreePruneRequest struct {
	DryRun              bool   `json:"dry_run,omitempty"`
	Machine             string `json:"machine,omitempty"`
	Repo                string `json:"repo,omitempty"`
	Worker              string `json:"worker,omitempty"`
	IncludeUnregistered bool   `json:"include_unregistered,omitempty"`
}

type worktreePruneResult struct {
	DryRun    bool                    `json:"dry_run"`
	Checked   int                     `json:"checked"`
	Eligible  int                     `json:"eligible"`
	Reclaimed int                     `json:"reclaimed"`
	Kept      int                     `json:"kept"`
	Results   []worktreeReclaimResult `json:"results"`
}

func worktreeKey(machine, path string) string {
	return machine + "\x00" + filepath.Clean(path)
}

func pathWithinDir(target, dir string) bool {
	target, dir = filepath.Clean(target), filepath.Clean(dir)
	if target == dir {
		return true
	}
	return strings.HasPrefix(target, dir+string(filepath.Separator))
}

func isDirectChild(parent, child string) bool {
	parent, child = filepath.Clean(parent), filepath.Clean(child)
	if child == parent {
		return false
	}
	base := filepath.Base(child)
	if base == "" || base == "." || base == ".." {
		return false
	}
	return filepath.Dir(child) == parent
}

func cleanWorktreeSlug(raw string) string {
	s := cleanWorkerName(raw)
	s = strings.Trim(s, "._-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "._-")
	}
	if s == "" || s == "." || s == ".." {
		return "worker"
	}
	return s
}

func randomWorktreeTag() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano()%1000000, 16)
	}
	return hex.EncodeToString(b[:])
}

func newWorktreeIdentityToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate worktree identity token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func worktreeGitEnv() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_DIR=") ||
			strings.HasPrefix(kv, "GIT_WORK_TREE=") ||
			strings.HasPrefix(kv, "GIT_INDEX_FILE=") ||
			strings.HasPrefix(kv, "GIT_COMMON_DIR=") ||
			strings.HasPrefix(kv, "GIT_PREFIX=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

func worktreeGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, worktreeGitTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = worktreeGitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

func resolveGitRepoRoot(ctx context.Context, dir string) (repoRoot, commonDir, toplevel string, err error) {
	out, stderr, gitErr := worktreeGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel", "--is-inside-work-tree")
	if gitErr != nil {
		msg := stderr
		if msg == "" {
			msg = gitErr.Error()
		}
		return "", "", "", fmt.Errorf("%q is not inside a git repository: %s", dir, msg)
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 3 || lines[2] != "true" {
		return "", "", "", fmt.Errorf("%q is not inside a git work tree", dir)
	}
	commonDir = filepath.Clean(lines[0])
	if real, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = filepath.Clean(real)
	}
	toplevel = filepath.Clean(lines[1])
	if real, err := filepath.EvalSymlinks(toplevel); err == nil {
		toplevel = filepath.Clean(real)
	}
	repoRoot = commonDir
	if filepath.Base(commonDir) == ".git" {
		repoRoot = filepath.Dir(commonDir)
	}
	if real, err := filepath.EvalSymlinks(repoRoot); err == nil {
		repoRoot = filepath.Clean(real)
	}
	return repoRoot, commonDir, toplevel, nil
}

// resolveRepoRootLocal resolves an input path (including ~, symlinks, or
// subdirectories/worktrees inside a repository) to the canonical main repo root.
func resolveRepoRootLocal(ctx context.Context, home, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	dir := raw
	if resolved, err := resolveDir(home, raw); err == nil {
		dir = resolved
	}
	if realDir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = filepath.Clean(realDir)
		if root, _, _, err := resolveGitRepoRoot(ctx, dir); err == nil {
			return root
		}
		return dir
	}
	return filepath.Clean(dir)
}

// verifyManagedWorktreeParent verifies that <repoRoot>/.claude and
// <repoRoot>/.claude/worktrees are real directories inside repoRoot (never
// symlinks escaping outside repoRoot). When create is true, missing segments
// are created through os.OpenRoot so symlinks can never be followed out.
func verifyManagedWorktreeParent(repoRoot string, create bool) (string, error) {
	realRepo, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repository root %q: %w", repoRoot, err)
	}
	realRepo = filepath.Clean(realRepo)
	claudeDir := filepath.Join(realRepo, ".claude")
	parentDir := filepath.Join(claudeDir, "worktrees")

	checkNoSymlinkDir := func(p string) (bool, error) {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("refusing symlink directory %q under repository root", p)
		}
		if !info.IsDir() {
			return false, fmt.Errorf("path %q exists and is not a directory", p)
		}
		return true, nil
	}

	claudeExists, err := checkNoSymlinkDir(claudeDir)
	if err != nil {
		return "", err
	}
	parentExists := false
	if claudeExists {
		parentExists, err = checkNoSymlinkDir(parentDir)
		if err != nil {
			return "", err
		}
	}
	if !parentExists {
		if !create {
			return parentDir, nil
		}
		root, err := os.OpenRoot(realRepo)
		if err != nil {
			return "", fmt.Errorf("open repository root %q: %w", realRepo, err)
		}
		defer root.Close()
		if err := root.MkdirAll(filepath.Join(".claude", "worktrees"), 0o755); err != nil {
			return "", fmt.Errorf("create %s: %w", parentDir, err)
		}
	}
	// Re-verify canonical resolution matches <realRepo>/.claude/worktrees.
	if _, err := checkNoSymlinkDir(claudeDir); err != nil {
		return "", err
	}
	if _, err := checkNoSymlinkDir(parentDir); err != nil {
		return "", err
	}
	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", parentDir, err)
	}
	if filepath.Clean(realParent) != parentDir {
		return "", fmt.Errorf("managed worktree root %q resolves outside repository (%q)", parentDir, realParent)
	}
	return parentDir, nil
}

func resolveWorktreeBaseRef(ctx context.Context, repoRoot string) (string, error) {
	if _, _, err := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", "HEAD"); err != nil {
		return "", errors.New("repository has no commits yet; cannot create a git worktree")
	}
	if ref, _, err := worktreeGit(ctx, repoRoot, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil && strings.HasPrefix(ref, "refs/remotes/origin/") {
		if _, _, verifyErr := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", ref); verifyErr == nil {
			return ref, nil
		}
	}
	for _, ref := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, _, err := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", ref); err == nil {
			return ref, nil
		}
	}
	if sym, _, err := worktreeGit(ctx, repoRoot, "symbolic-ref", "--quiet", "HEAD"); err == nil && strings.HasPrefix(sym, "refs/heads/") {
		return sym, nil
	}
	return "HEAD", nil
}

func defaultBranchNames(ctx context.Context, repoRoot string) (remoteTarget, localTarget, defaultShort string) {
	if ref, _, err := worktreeGit(ctx, repoRoot, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil && strings.HasPrefix(ref, "refs/remotes/origin/") {
		if _, _, verifyErr := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", ref); verifyErr == nil {
			remoteTarget = ref
			defaultShort = strings.TrimPrefix(ref, "refs/remotes/origin/")
		}
	}
	if remoteTarget == "" {
		for _, name := range []string{"main", "master"} {
			ref := "refs/remotes/origin/" + name
			if _, _, err := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", ref); err == nil {
				remoteTarget = ref
				defaultShort = name
				break
			}
		}
	}
	for _, name := range []string{"main", "master"} {
		ref := "refs/heads/" + name
		if _, _, err := worktreeGit(ctx, repoRoot, "rev-parse", "--verify", ref); err == nil {
			localTarget = ref
			if defaultShort == "" {
				defaultShort = name
			}
			break
		}
	}
	return remoteTarget, localTarget, defaultShort
}

func isProtectedWorktreeBranch(branch, defaultBranch string) bool {
	b := strings.ToLower(strings.TrimSpace(branch))
	if b == "" {
		return true
	}
	if defaultBranch != "" && strings.EqualFold(branch, defaultBranch) {
		return true
	}
	switch b {
	case "main", "master", "develop", "dev", "production", "prod", "trunk", "release", "head":
		return true
	}
	return strings.HasPrefix(b, "release/") || strings.HasPrefix(b, "hotfix/")
}

func gitRefExists(ctx context.Context, repoRoot, ref string) bool {
	_, _, err := worktreeGit(ctx, repoRoot, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

func readWorktreeIdentityToken(wtGitDir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(wtGitDir, worktreeIdentityFile))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func cleanupFailedCreateWorktree(ctx context.Context, repoRoot, wtPath, branch string) {
	if wtPath != "" {
		if _, stderr, err := worktreeGit(ctx, repoRoot, "worktree", "remove", wtPath); err != nil {
			log.Printf("worktree: rollback remove %s: %v (%s)", wtPath, err, stderr)
		}
	}
	if branch != "" && gitRefExists(ctx, repoRoot, "refs/heads/"+branch) {
		if _, stderr, err := worktreeGit(ctx, repoRoot, "branch", "-d", branch); err != nil {
			log.Printf("worktree: rollback delete branch %s: %v (%s)", branch, err, stderr)
		}
	}
}

// createManagedWorktreeLocal creates an isolated git worktree under
// <repo>/.claude/worktrees/<slug> on this machine. Callers on the same Server
// serialize calls via s.worktreeMu.
func createManagedWorktreeLocal(ctx context.Context, home string, req worktreeCreateRequest) (worktreeCreateResult, error) {
	if strings.ContainsRune(req.Cwd, 0) {
		return worktreeCreateResult{}, errors.New("invalid working directory path")
	}
	dir, err := resolveDir(home, req.Cwd)
	if err != nil {
		return worktreeCreateResult{}, err
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return worktreeCreateResult{}, fmt.Errorf("resolve working directory: %w", err)
	}
	repoRoot, _, toplevel, err := resolveGitRepoRoot(ctx, realDir)
	if err != nil {
		return worktreeCreateResult{}, err
	}
	baseRef, err := resolveWorktreeBaseRef(ctx, repoRoot)
	if err != nil {
		return worktreeCreateResult{}, err
	}
	_, _, defaultShort := defaultBranchNames(ctx, repoRoot)

	explicitBranch := strings.TrimSpace(req.Branch)
	if explicitBranch != "" {
		if _, _, err := worktreeGit(ctx, repoRoot, "check-ref-format", "--branch", explicitBranch); err != nil {
			return worktreeCreateResult{}, fmt.Errorf("invalid worktree branch name %q", explicitBranch)
		}
		if isProtectedWorktreeBranch(explicitBranch, defaultShort) {
			return worktreeCreateResult{}, fmt.Errorf("refusing to create managed worktree on protected branch %q", explicitBranch)
		}
		if gitRefExists(ctx, repoRoot, "refs/heads/"+explicitBranch) {
			return worktreeCreateResult{}, fmt.Errorf("branch %q already exists", explicitBranch)
		}
	}

	parentDir, err := verifyManagedWorktreeParent(repoRoot, true)
	if err != nil {
		return worktreeCreateResult{}, err
	}
	baseSlug := cleanWorktreeSlug(req.Slug)

	var lastErr error
	for attempt := 0; attempt < worktreeMaxSlugAttempts; attempt++ {
		slug := baseSlug
		switch {
		case attempt > 0 && attempt < 16:
			slug = fmt.Sprintf("%s-%d", baseSlug, attempt+1)
		case attempt >= 16:
			slug = fmt.Sprintf("%s-%s", baseSlug, randomWorktreeTag())
		}
		wtPath := filepath.Join(parentDir, slug)
		if _, statErr := os.Lstat(wtPath); statErr == nil {
			continue
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return worktreeCreateResult{}, fmt.Errorf("inspect worktree path %s: %w", wtPath, statErr)
		}

		branch := explicitBranch
		if branch == "" {
			branch = worktreeBranchPrefix + slug
			if gitRefExists(ctx, repoRoot, "refs/heads/"+branch) {
				continue
			}
		}

		_, stderr, addErr := worktreeGit(ctx, repoRoot, "worktree", "add", "-b", branch, wtPath, baseRef)
		if addErr != nil {
			lastErr = fmt.Errorf("git worktree add: %s", firstNonEmpty(stderr, addErr.Error()))
			if explicitBranch != "" && gitRefExists(ctx, repoRoot, "refs/heads/"+explicitBranch) {
				return worktreeCreateResult{}, fmt.Errorf("branch %q already exists", explicitBranch)
			}
			continue
		}

		realWT, err := filepath.EvalSymlinks(wtPath)
		if err != nil {
			cleanupFailedCreateWorktree(ctx, repoRoot, wtPath, branch)
			return worktreeCreateResult{}, fmt.Errorf("resolve created worktree %s: %w", wtPath, err)
		}
		realWT = filepath.Clean(realWT)
		if !isDirectChild(parentDir, realWT) {
			cleanupFailedCreateWorktree(ctx, repoRoot, realWT, branch)
			return worktreeCreateResult{}, fmt.Errorf("created worktree %q escaped managed root %q", realWT, parentDir)
		}

		// Record unique identity token inside this linked worktree's private git admin dir.
		wtGitDir, gitDirErr, err := worktreeGit(ctx, realWT, "rev-parse", "--path-format=absolute", "--git-dir")
		if err != nil || wtGitDir == "" {
			cleanupFailedCreateWorktree(ctx, repoRoot, realWT, branch)
			return worktreeCreateResult{}, fmt.Errorf("resolve created worktree git dir: %s", firstNonEmpty(gitDirErr, "missing git dir"))
		}
		if resolved, err := filepath.EvalSymlinks(wtGitDir); err == nil {
			wtGitDir = filepath.Clean(resolved)
		} else {
			wtGitDir = filepath.Clean(wtGitDir)
		}
		token, err := newWorktreeIdentityToken()
		if err != nil {
			cleanupFailedCreateWorktree(ctx, repoRoot, realWT, branch)
			return worktreeCreateResult{}, err
		}
		if err := os.WriteFile(filepath.Join(wtGitDir, worktreeIdentityFile), []byte(token+"\n"), 0o600); err != nil {
			cleanupFailedCreateWorktree(ctx, repoRoot, realWT, branch)
			return worktreeCreateResult{}, fmt.Errorf("persist worktree identity marker: %w", err)
		}

		startCwd := realWT
		if rel, err := filepath.Rel(toplevel, realDir); err == nil && rel != "." && filepath.IsLocal(rel) {
			sub := filepath.Join(realWT, rel)
			if info, err := os.Stat(sub); err == nil && info.IsDir() {
				startCwd = sub
			}
		}
		return worktreeCreateResult{
			Repo:       repoRoot,
			Path:       realWT,
			Cwd:        startCwd,
			Branch:     branch,
			BaseRef:    baseRef,
			GitDir:     wtGitDir,
			WorktreeID: token,
		}, nil
	}
	if lastErr != nil {
		return worktreeCreateResult{}, lastErr
	}
	return worktreeCreateResult{}, fmt.Errorf("could not allocate a unique worktree path under %s", parentDir)
}

type porcelainWorktree struct {
	Path     string
	Head     string
	Branch   string // short branch name if refs/heads/...
	Detached bool
	Locked   bool
	Prunable bool
}

func listWorktreesPorcelain(ctx context.Context, repoRoot string) ([]porcelainWorktree, error) {
	out, stderr, err := worktreeGit(ctx, repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %s", firstNonEmpty(stderr, err.Error()))
	}
	var list []porcelainWorktree
	var cur *porcelainWorktree
	flush := func() {
		if cur != nil && cur.Path != "" {
			if real, err := filepath.EvalSymlinks(cur.Path); err == nil {
				cur.Path = filepath.Clean(real)
			} else {
				cur.Path = filepath.Clean(cur.Path)
			}
			list = append(list, *cur)
		}
		cur = nil
	}
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &porcelainWorktree{Path: strings.TrimPrefix(line, "worktree ")}
		case cur == nil:
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimPrefix(line, "branch ")
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "detached":
			cur.Detached = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.Locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return list, nil
}

func scanRepoWorktreesLocal(ctx context.Context, home, repo string) (worktreeScanResult, error) {
	dir, err := resolveDir(home, repo)
	if err != nil {
		return worktreeScanResult{}, err
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return worktreeScanResult{}, err
	}
	repoRoot, _, _, err := resolveGitRepoRoot(ctx, realDir)
	if err != nil {
		return worktreeScanResult{}, err
	}
	safeParent, err := verifyManagedWorktreeParent(repoRoot, false)
	if err != nil {
		return worktreeScanResult{}, err
	}
	wts, err := listWorktreesPorcelain(ctx, repoRoot)
	if err != nil {
		return worktreeScanResult{}, err
	}
	var entries []worktreeScanEntry
	for i, wt := range wts {
		if i == 0 {
			continue // never include the main repository worktree
		}
		if !isDirectChild(safeParent, wt.Path) {
			continue
		}
		entries = append(entries, worktreeScanEntry{
			Repo:   repoRoot,
			Path:   wt.Path,
			Branch: wt.Branch,
		})
	}
	return worktreeScanResult{Repo: repoRoot, Entries: entries}, nil
}

func inProgressGitOperation(wtGitDir string) string {
	markers := [][2]string{
		{"MERGE_HEAD", "merge"},
		{"REBASE_HEAD", "rebase"},
		{"rebase-merge", "rebase"},
		{"rebase-apply", "rebase"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"},
		{"BISECT_LOG", "bisect"},
	}
	for _, m := range markers {
		if _, err := os.Lstat(filepath.Join(wtGitDir, m[0])); err == nil {
			return m[1]
		}
	}
	return ""
}

// cleanMissingManagedAdminDir removes ONLY this specific worktree's verified
// git admin directory when its working directory is already missing on disk.
// It NEVER runs repo-wide `git worktree prune` so unrelated worktrees are untouched.
func cleanMissingManagedAdminDir(repoCommonDir, cleanPath, gitDir, expectedID string, dryRun bool) error {
	if gitDir == "" || expectedID == "" {
		return nil
	}
	worktreesAdminRoot := filepath.Join(filepath.Clean(repoCommonDir), "worktrees")
	cleanAdmin := filepath.Clean(gitDir)
	info, err := os.Lstat(cleanAdmin)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect stale worktree admin dir: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("stale worktree admin dir %q is not a regular directory", cleanAdmin)
	}
	realAdmin, err := filepath.EvalSymlinks(cleanAdmin)
	if err != nil {
		return fmt.Errorf("resolve stale worktree admin dir: %w", err)
	}
	realAdmin = filepath.Clean(realAdmin)
	if !isDirectChild(worktreesAdminRoot, realAdmin) {
		return fmt.Errorf("stale worktree admin dir %q is outside %q", realAdmin, worktreesAdminRoot)
	}
	token, err := readWorktreeIdentityToken(realAdmin)
	if err != nil || token != expectedID {
		return errors.New("stale worktree admin dir identity does not match Collie registration")
	}
	rawGitDirPtr, err := os.ReadFile(filepath.Join(realAdmin, "gitdir"))
	if err != nil {
		return fmt.Errorf("read stale worktree gitdir pointer: %w", err)
	}
	ptr := filepath.Clean(strings.TrimSpace(string(rawGitDirPtr)))
	wantPtr := filepath.Join(filepath.Clean(cleanPath), ".git")
	if ptr != wantPtr {
		return fmt.Errorf("stale worktree gitdir pointer %q does not match %q", ptr, wantPtr)
	}
	if dryRun {
		return nil
	}
	return os.RemoveAll(realAdmin)
}

// evaluateAndReclaimWorktreeLocal evaluates all 5 fail-closed safety gates on
// this host and, when all 5 pass and !req.DryRun, removes the linked worktree
// via `git worktree remove` (never `--force`) and optionally safe-deletes a
// merged local branch via `git branch -d`.
func evaluateAndReclaimWorktreeLocal(ctx context.Context, req worktreeReclaimRequest, procCheck func(string) ([]int, error)) worktreeReclaimResult {
	res := worktreeReclaimResult{
		Repo:    req.Repo,
		Path:    req.Path,
		Branch:  req.Branch,
		Managed: req.Managed,
		DryRun:  req.DryRun,
	}
	failGate := func(gate, reason string) worktreeReclaimResult {
		res.Eligible = false
		res.Reclaimed = false
		res.Gate = gate
		res.Reason = reason
		return res
	}

	// ---- Gate 1: Path ownership, managed root, & linked-worktree identity verification ----
	if !req.Managed && !req.AllowUnregistered {
		return failGate(worktreeGateOwnership, "worktree is not registered as Collie-managed")
	}
	if req.Repo == "" || req.Path == "" || strings.ContainsRune(req.Repo, 0) || strings.ContainsRune(req.Path, 0) ||
		!filepath.IsAbs(req.Repo) || !filepath.IsAbs(req.Path) {
		return failGate(worktreeGateOwnership, "worktree or repository path is missing or non-absolute")
	}
	realRepo, err := filepath.EvalSymlinks(req.Repo)
	if err != nil {
		return failGate(worktreeGateOwnership, fmt.Sprintf("cannot resolve repository root %q: %v", req.Repo, err))
	}
	repoRoot, repoCommonDir, _, err := resolveGitRepoRoot(ctx, realRepo)
	if err != nil {
		return failGate(worktreeGateOwnership, fmt.Sprintf("repository root check failed: %v", err))
	}
	res.Repo = repoRoot
	safeParent, err := verifyManagedWorktreeParent(repoRoot, false)
	if err != nil {
		return failGate(worktreeGateOwnership, err.Error())
	}

	// Check if path exists on disk before EvalSymlinks.
	linfo, lerr := os.Lstat(req.Path)
	if errors.Is(lerr, os.ErrNotExist) {
		cleanPath := filepath.Clean(req.Path)
		parentReal := filepath.Dir(cleanPath)
		if resolvedParent, perr := filepath.EvalSymlinks(parentReal); perr == nil {
			cleanPath = filepath.Join(filepath.Clean(resolvedParent), filepath.Base(cleanPath))
		}
		if !isDirectChild(safeParent, cleanPath) {
			return failGate(worktreeGateOwnership, fmt.Sprintf("path %q is outside %s", req.Path, safeParent))
		}
		// Never run repo-wide `git worktree prune`; only verify/remove this
		// exact worktree's admin dir if its identity token matches.
		if req.Managed {
			if err := cleanMissingManagedAdminDir(repoCommonDir, cleanPath, req.GitDir, req.WorktreeID, req.DryRun); err != nil {
				return failGate(worktreeGateOwnership, err.Error())
			}
		}
		res.Path = cleanPath
		res.Eligible = true
		res.AlreadyGone = true
		if !req.DryRun {
			res.Reclaimed = true
		}
		return res
	}
	if lerr != nil {
		return failGate(worktreeGateOwnership, fmt.Sprintf("cannot stat worktree path %q: %v", req.Path, lerr))
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return failGate(worktreeGateOwnership, fmt.Sprintf("refusing symlink worktree path %q", req.Path))
	}
	if !linfo.IsDir() {
		return failGate(worktreeGateOwnership, fmt.Sprintf("worktree path %q is not a directory", req.Path))
	}
	realPath, err := filepath.EvalSymlinks(req.Path)
	if err != nil {
		return failGate(worktreeGateOwnership, fmt.Sprintf("cannot resolve worktree path %q: %v", req.Path, err))
	}
	realPath = filepath.Clean(realPath)
	res.Path = realPath

	if realPath == repoRoot || !isDirectChild(safeParent, realPath) {
		return failGate(worktreeGateOwnership, fmt.Sprintf("path %q is outside managed root %s", realPath, safeParent))
	}
	gitMarker, err := os.Lstat(filepath.Join(realPath, ".git"))
	if err != nil || !gitMarker.Mode().IsRegular() {
		return failGate(worktreeGateOwnership, fmt.Sprintf("path %q does not have a linked worktree .git file", realPath))
	}
	wtList, err := listWorktreesPorcelain(ctx, repoRoot)
	if err != nil {
		return failGate(worktreeGateOwnership, err.Error())
	}
	foundIdx := -1
	for i, entry := range wtList {
		if entry.Path == realPath {
			foundIdx = i
			break
		}
	}
	if foundIdx <= 0 {
		return failGate(worktreeGateOwnership, fmt.Sprintf("path %q is not a linked git worktree of %s", realPath, repoRoot))
	}
	if wtList[foundIdx].Locked {
		return failGate(worktreeGateOwnership, "worktree is locked in git")
	}
	wtCommon, stderr, err := worktreeGit(ctx, realPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return failGate(worktreeGateOwnership, fmt.Sprintf("cannot verify git common dir: %s", firstNonEmpty(stderr, err.Error())))
	}
	if resolved, err := filepath.EvalSymlinks(wtCommon); err == nil {
		wtCommon = filepath.Clean(resolved)
	}
	if filepath.Clean(wtCommon) != repoCommonDir {
		return failGate(worktreeGateOwnership, fmt.Sprintf("worktree common dir %q does not match repository %q", wtCommon, repoCommonDir))
	}
	wtGitDir, gitDirErr, err := worktreeGit(ctx, realPath, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil || wtGitDir == "" {
		return failGate(worktreeGateOwnership, fmt.Sprintf("cannot resolve worktree git dir: %s", firstNonEmpty(gitDirErr, "missing git dir")))
	}
	if resolved, err := filepath.EvalSymlinks(wtGitDir); err == nil {
		wtGitDir = filepath.Clean(resolved)
	} else {
		wtGitDir = filepath.Clean(wtGitDir)
	}

	// For Collie-managed records, verify the concrete linked-worktree identity
	// token and admin dir match registration so a manually recreated worktree at
	// the same path can never be mistaken for the original managed worktree.
	if req.Managed {
		if req.WorktreeID == "" {
			return failGate(worktreeGateOwnership, "managed worktree registration lacks identity token")
		}
		if req.GitDir != "" && filepath.Clean(req.GitDir) != wtGitDir {
			return failGate(worktreeGateOwnership, fmt.Sprintf("worktree git dir %q does not match registered %q", wtGitDir, req.GitDir))
		}
		actualToken, err := readWorktreeIdentityToken(wtGitDir)
		if err != nil || actualToken != req.WorktreeID {
			return failGate(worktreeGateOwnership, "worktree identity does not match Collie registration (path may have been recreated outside Collie)")
		}
	}

	// ---- Gate 2: No active worker/task binding or live OS process ----
	for busyPath, busyReason := range req.BusyPaths {
		if busyPath == "" {
			continue
		}
		candidate := filepath.Clean(busyPath)
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			candidate = filepath.Clean(resolved)
		}
		if pathWithinDir(candidate, realPath) {
			reason := busyReason
			if reason == "" {
				reason = "active worker or open task is still bound to this worktree"
			}
			return failGate(worktreeGateActiveUse, reason)
		}
	}
	if procCheck == nil {
		procCheck = findProcessesInDir
	}
	pids, err := procCheck(realPath)
	if err != nil {
		return failGate(worktreeGateActiveUse, fmt.Sprintf("cannot verify active processes: %v", err))
	}
	if len(pids) > 0 {
		parts := make([]string, 0, min(len(pids), 5))
		for i := 0; i < len(pids) && i < 5; i++ {
			parts = append(parts, strconv.Itoa(pids[i]))
		}
		return failGate(worktreeGateActiveUse, fmt.Sprintf("active process(es) still using worktree directory (pid %s)", strings.Join(parts, ", ")))
	}

	// ---- Gate 3: Clean working tree (including git-ignored files) ----
	statusOut, statusErr, err := worktreeGit(ctx, realPath, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return failGate(worktreeGateCleanTree, fmt.Sprintf("git status failed: %s", firstNonEmpty(statusErr, err.Error())))
	}
	if statusOut != "" {
		lines := strings.Split(statusOut, "\n")
		ignoredCount := 0
		for _, l := range lines {
			if strings.HasPrefix(l, "!! ") {
				ignoredCount++
			}
		}
		sample := strings.TrimSpace(lines[0])
		if ignoredCount == len(lines) {
			return failGate(worktreeGateCleanTree, fmt.Sprintf("working tree contains %d git-ignored local file(s) (e.g. %s); refusing to delete", ignoredCount, clip(sample, 80)))
		}
		return failGate(worktreeGateCleanTree, fmt.Sprintf("working tree is dirty (%d change(s), e.g. %s)", len(lines), clip(sample, 80)))
	}

	// ---- Gate 4: No unpushed commits (pushed to real remote or merged into target) ----
	headSHA, headErr, err := worktreeGit(ctx, realPath, "rev-parse", "--verify", "HEAD")
	if err != nil || headSHA == "" {
		return failGate(worktreeGateNoUnpushed, fmt.Sprintf("cannot verify HEAD commit: %s", firstNonEmpty(headErr, "unborn or invalid HEAD")))
	}
	curBranch, _, symErr := worktreeGit(ctx, realPath, "symbolic-ref", "--quiet", "--short", "HEAD")
	if symErr != nil {
		curBranch = ""
	}
	if curBranch != "" {
		res.Branch = curBranch
	}
	// Verify registered branch matches current checkout for managed worktrees
	// (checked before removal so a worktree switched to another branch is preserved).
	if req.Managed && req.Branch != "" && curBranch != "" && curBranch != req.Branch {
		return failGate(worktreeGateOwnership, fmt.Sprintf("worktree is on branch %q, expected registered branch %q", curBranch, req.Branch))
	}

	remoteTarget, localTarget, defaultShort := defaultBranchNames(ctx, repoRoot)

	okPushed, unpushedReason := checkWorktreeCommitsSafe(ctx, repoRoot, realPath, curBranch, req.BaseRef, remoteTarget, localTarget)
	if !okPushed {
		return failGate(worktreeGateNoUnpushed, unpushedReason)
	}

	// ---- Gate 5: Non-detached HEAD, no in-progress git op, not a protected branch ----
	if op := inProgressGitOperation(wtGitDir); op != "" {
		return failGate(worktreeGateBranchSafety, fmt.Sprintf("git %s is in progress", op))
	}
	if curBranch == "" {
		return failGate(worktreeGateBranchSafety, "worktree is in detached HEAD state")
	}
	if isProtectedWorktreeBranch(curBranch, defaultShort) {
		return failGate(worktreeGateBranchSafety, fmt.Sprintf("worktree is checked out on protected branch %q", curBranch))
	}

	// ---- All 5 gates passed ----
	res.Eligible = true
	if req.DryRun {
		return res
	}
	if _, stderr, err := worktreeGit(ctx, repoRoot, "worktree", "remove", realPath); err != nil {
		return failGate(worktreeGateCleanTree, fmt.Sprintf("git worktree remove failed: %s", firstNonEmpty(stderr, err.Error())))
	}
	res.Reclaimed = true

	// Clean up the local branch only if it is already merged into the target branch.
	mergeTarget := remoteTarget
	if mergeTarget == "" {
		mergeTarget = localTarget
	}
	if mergeTarget != "" && mergeTarget != "refs/heads/"+curBranch && !isProtectedWorktreeBranch(curBranch, defaultShort) {
		if _, _, err := worktreeGit(ctx, repoRoot, "merge-base", "--is-ancestor", "refs/heads/"+curBranch, mergeTarget); err == nil {
			if _, stderr, err := worktreeGit(ctx, repoRoot, "branch", "-d", curBranch); err == nil {
				res.BranchDeleted = true
			} else {
				log.Printf("worktree: safe delete merged branch %s in %s: %v (%s)", curBranch, repoRoot, err, stderr)
			}
		}
	}
	return res
}

func checkWorktreeCommitsSafe(ctx context.Context, repoRoot, wtPath, curBranch, baseRef, remoteTarget, localTarget string) (bool, string) {
	remotesOut, _, remErr := worktreeGit(ctx, repoRoot, "remote")
	if remErr != nil {
		return false, "cannot inspect git remotes"
	}
	var remotes []string
	for r := range strings.SplitSeq(remotesOut, "\n") {
		if r = strings.TrimSpace(r); r != "" {
			remotes = append(remotes, r)
		}
	}

	isAncestorOf := func(ref string) bool {
		if ref == "" {
			return false
		}
		if !gitRefExists(ctx, repoRoot, ref) {
			return false
		}
		_, _, err := worktreeGit(ctx, wtPath, "merge-base", "--is-ancestor", "HEAD", ref)
		return err == nil
	}

	aheadCount := func(ref string) (int, bool) {
		out, _, err := worktreeGit(ctx, wtPath, "rev-list", "--count", ref+"..HEAD")
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(strings.TrimSpace(out))
		return n, err == nil
	}

	// validRemoteUpstream returns the full remote-tracking ref (refs/remotes/<r>/...)
	// for curBranch only when branch.<curBranch>.remote names a real configured
	// remote (never "." / local branch upstream).
	validRemoteUpstream := func() string {
		if curBranch == "" {
			return ""
		}
		branchRemote, _, err := worktreeGit(ctx, wtPath, "config", "--get", "branch."+curBranch+".remote")
		branchRemote = strings.TrimSpace(branchRemote)
		if err != nil || branchRemote == "" || branchRemote == "." || !slices.Contains(remotes, branchRemote) {
			return ""
		}
		fullUpstream, _, err := worktreeGit(ctx, wtPath, "rev-parse", "--symbolic-full-name", "@{u}")
		if err != nil {
			return ""
		}
		prefix := "refs/remotes/" + branchRemote + "/"
		if !strings.HasPrefix(fullUpstream, prefix) || !gitRefExists(ctx, repoRoot, fullUpstream) {
			return ""
		}
		return fullUpstream
	}

	if len(remotes) > 0 {
		// 1. Valid remote tracking upstream @{u}: safe if ahead == 0.
		if upstream := validRemoteUpstream(); upstream != "" {
			if n, ok := aheadCount(upstream); ok && n == 0 {
				return true, ""
			}
		}
		// 2. Remote branch with the same name (e.g. pushed without -u).
		if curBranch != "" {
			if slices.Contains(remotes, "origin") {
				if isAncestorOf("refs/remotes/origin/" + curBranch) {
					return true, ""
				}
			}
			for _, remote := range remotes {
				if remote == "origin" {
					continue
				}
				if isAncestorOf("refs/remotes/" + remote + "/" + curBranch) {
					return true, ""
				}
			}
		}
		// 3. Merged into remote default branch (or remote baseRef).
		if isAncestorOf(remoteTarget) {
			return true, ""
		}
		if strings.HasPrefix(baseRef, "refs/remotes/") && isAncestorOf(baseRef) {
			return true, ""
		}
		for _, cand := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master"} {
			if isAncestorOf(cand) {
				return true, ""
			}
		}
		// Build a helpful ahead count message.
		if upstream := validRemoteUpstream(); upstream != "" {
			if n, ok := aheadCount(upstream); ok && n > 0 {
				return false, fmt.Sprintf("branch %q has %d unpushed commit(s) ahead of %s", curBranch, n, strings.TrimPrefix(upstream, "refs/remotes/"))
			}
		}
		if remoteTarget != "" {
			if n, ok := aheadCount(remoteTarget); ok && n > 0 {
				return false, fmt.Sprintf("HEAD has %d unpushed commit(s) ahead of %s", n, strings.TrimPrefix(remoteTarget, "refs/remotes/"))
			}
		}
		return false, "commits are not pushed to remote and not merged into the remote default branch"
	}

	// Pure local repository (no remotes configured): safe only if HEAD is an
	// ancestor of a local default/base branch other than the checked-out branch.
	localRefs := []string{localTarget, "refs/heads/main", "refs/heads/master"}
	if strings.HasPrefix(baseRef, "refs/heads/") {
		localRefs = append(localRefs, baseRef)
	}
	curFullRef := ""
	if curBranch != "" {
		curFullRef = "refs/heads/" + curBranch
	}
	for _, ref := range localRefs {
		if ref == "" || ref == curFullRef {
			continue
		}
		if isAncestorOf(ref) {
			return true, ""
		}
	}
	if localTarget != "" && localTarget != curFullRef {
		if n, ok := aheadCount(localTarget); ok && n > 0 {
			return false, fmt.Sprintf("branch has %d unmerged local commit(s) ahead of %s (no remote configured)", n, strings.TrimPrefix(localTarget, "refs/heads/"))
		}
	}
	return false, "local commits are not merged into the default branch (no remote configured)"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
