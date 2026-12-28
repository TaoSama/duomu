package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	fileDiffPath             = "/api/file/diff"
	fileDiffTimeout          = 5 * time.Second
	fileDiffForwardTimeout   = 8 * time.Second
	fileDiffInputMax         = 4 << 20
	fileDiffPatchMax         = 1 << 20
	fileDiffMaxLines         = 50_000
	fileDiffMaxFrontierSteps = 2_000_000
	fileDiffMaxTraceInts     = 2_000_000
	fileDiffConcurrency      = 2
	fileDiffIOConcurrency    = 4
	fileDiffStderrMax        = 8 << 10
	fileDiffReadChunk        = 64 << 10
	fileDiffContextLines     = 3
	fileDiffWarnInterval     = time.Minute
)

var fileDiffCapProbeTimeout = 5 * time.Second

type fileDiffResult struct {
	Status    string `json:"status"`
	Base      string `json:"base,omitempty"`
	RelPath   string `json:"rel_path,omitempty"`
	Added     int    `json:"added,omitempty"`
	Removed   int    `json:"removed,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Patch     string `json:"patch,omitempty"`
}

var (
	errFileDiffOutputLimit = errors.New("git output limit exceeded")
	errFileDiffBudget      = errors.New("diff computation budget exceeded")
	errFileDiffNotRepo     = errors.New("not eligible for git diff")
	errFileDiffBinary      = errors.New("binary file")
)

type fileDiffGitCap struct {
	supported       bool
	noLazyFetchFlag bool
}

var (
	fileDiffGitCapMu        sync.Mutex
	fileDiffGitCapDone      bool
	fileDiffGitCapVal       fileDiffGitCap
	fileDiffGitCapCh        chan struct{}
	fileDiffGitCapProbeHook func(ctx context.Context) fileDiffGitCap // test-only override
	fileDiffReadHook        func(ctx context.Context, path string, f *os.File, limit int) ([]byte, error)
	fileDiffAfterOpenHook   func(ctx context.Context, canonicalPath string)
	fileDiffMetaHook        func(ctx context.Context, canonicalPath string)
	fileDiffIgnoreReadHook  func(ctx context.Context, name string, r io.Reader, limit int) error
	fileDiffHeadTreeHook    func(ctx context.Context, target string)
	fileDiffGitExecHook     func(args []string)

	fileDiffWarnMu         sync.Mutex
	fileDiffWarnLast       = map[string]time.Time{}
	fileDiffWarnSuppressed = map[string]int{}
	fileDiffWarnNowHook    func() time.Time
	fileDiffWarnLogHook    func(format string, args ...any)
)

func fileDiffResetWarnLimiter() {
	fileDiffWarnMu.Lock()
	clear(fileDiffWarnLast)
	clear(fileDiffWarnSuppressed)
	fileDiffWarnMu.Unlock()
}

// fileDiffWarn emits sanitized, rate-limited diagnostic warnings for abnormal
// /api/file/diff failures without logging file paths, repository names, or
// file contents. key must belong to a small static set of failure categories.
func fileDiffWarn(key, format string, args ...any) {
	fileDiffWarnMu.Lock()
	nowFn := fileDiffWarnNowHook
	logFn := fileDiffWarnLogHook
	now := time.Now()
	if nowFn != nil {
		now = nowFn()
	}
	if last, ok := fileDiffWarnLast[key]; ok && now.Sub(last) < fileDiffWarnInterval {
		fileDiffWarnSuppressed[key]++
		fileDiffWarnMu.Unlock()
		return
	}
	sup := fileDiffWarnSuppressed[key]
	fileDiffWarnLast[key] = now
	fileDiffWarnSuppressed[key] = 0
	fileDiffWarnMu.Unlock()

	msg := fmt.Sprintf(format, args...)
	if sup > 0 {
		msg = fmt.Sprintf("%s (suppressed=%d)", msg, sup)
	}
	if logFn != nil {
		logFn("file diff: %s", msg)
		return
	}
	log.Printf("file diff: %s", msg)
}

func fileDiffLogGitErr(op string, limit, code int, err error, elapsed time.Duration, exit1Expected bool) {
	if err == nil && code == 0 {
		return
	}
	if errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		fileDiffWarn("git_timeout:"+op, "git command timed out op=%s elapsed=%dms", op, elapsed.Milliseconds())
		return
	}
	if errors.Is(err, errFileDiffOutputLimit) {
		fileDiffWarn("git_output_limit:"+op, "git output exceeded limit op=%s limit=%d elapsed=%dms", op, limit, elapsed.Milliseconds())
		return
	}
	if exit1Expected && code == 1 {
		return
	}
	if code >= 0 {
		fileDiffWarn("git_exit:"+op, "git command exited unexpectedly op=%s exit=%d elapsed=%dms", op, code, elapsed.Milliseconds())
		return
	}
	fileDiffWarn("git_exec:"+op, "git command exec failed op=%s elapsed=%dms", op, elapsed.Milliseconds())
}

func fileDiffHook[T any](slot *T) T {
	fileDiffGitCapMu.Lock()
	defer fileDiffGitCapMu.Unlock()
	return *slot
}

func fileDiffResetGitCapCache() {
	fileDiffGitCapMu.Lock()
	fileDiffGitCapDone = false
	fileDiffGitCapVal = fileDiffGitCap{}
	fileDiffGitCapCh = nil
	fileDiffGitCapMu.Unlock()
}

func fileDiffCachedGitCap() fileDiffGitCap {
	fileDiffGitCapMu.Lock()
	defer fileDiffGitCapMu.Unlock()
	if fileDiffGitCapDone {
		return fileDiffGitCapVal
	}
	return fileDiffGitCap{}
}

type fileDiffCapProbeResult struct {
	cap        fileDiffGitCap
	definitive bool
	reason     string
}

// fileDiffCheckGitCapability verifies that the installed git binary enforces
// boolean core.fsmonitor=false (>= 2.37) and in-process lazy-fetch disabling
// (--no-lazy-fetch on >= 2.45 or empirically verified GIT_NO_LAZY_FETCH=1 on
// patched 2.37-2.44). Waiting callers respect ctx.Done() immediately so the
// request's 5s budget covers first-time detection too. Only definitive results
// are cached permanently; probe timeouts and transient OS/exec failures allow
// subsequent requests to retry.
func fileDiffCheckGitCapability(ctx context.Context) (fileDiffGitCap, bool) {
	if err := ctx.Err(); err != nil {
		return fileDiffGitCap{}, false
	}
	fileDiffGitCapMu.Lock()
	if fileDiffGitCapDone {
		val := fileDiffGitCapVal
		fileDiffGitCapMu.Unlock()
		return val, val.supported
	}
	ch := fileDiffGitCapCh
	if ch == nil {
		ch = make(chan struct{})
		fileDiffGitCapCh = ch
		probeFn := fileDiffGitCapProbeHook
		probeTimeout := fileDiffCapProbeTimeout
		go func() {
			probeStart := time.Now()
			probeCtx, cancel := context.WithTimeout(context.Background(), probeTimeout)
			defer cancel()
			var res fileDiffCapProbeResult
			if probeFn != nil {
				capVal := probeFn(probeCtx)
				switch {
				case capVal.supported:
					res = fileDiffCapProbeResult{cap: capVal, definitive: true}
				case probeCtx.Err() != nil:
					res = fileDiffCapProbeResult{definitive: false, reason: "cap_probe_timeout"}
				default:
					res = fileDiffCapProbeResult{definitive: true, reason: "cap_probe_unsupported"}
				}
			} else {
				res = fileDiffProbeGitCapability(probeCtx)
			}
			var shouldLog bool
			fileDiffGitCapMu.Lock()
			if fileDiffGitCapCh == ch {
				if res.definitive {
					fileDiffGitCapVal = res.cap
					fileDiffGitCapDone = true
				}
				fileDiffGitCapCh = nil
				shouldLog = !res.cap.supported
			}
			fileDiffGitCapMu.Unlock()
			if shouldLog {
				reason := res.reason
				if reason == "" {
					reason = "unknown"
				}
				fileDiffWarn("cap_probe:"+reason, "git capability probe failed reason=%s definitive=%t elapsed=%dms",
					reason, res.definitive, time.Since(probeStart).Milliseconds())
			}
			close(ch)
		}()
	}
	fileDiffGitCapMu.Unlock()

	select {
	case <-ch:
		fileDiffGitCapMu.Lock()
		val := fileDiffGitCapVal
		done := fileDiffGitCapDone
		fileDiffGitCapMu.Unlock()
		return val, done && val.supported
	case <-ctx.Done():
		return fileDiffGitCap{}, false
	}
}

func fileDiffProbeGitCapability(ctx context.Context) fileDiffCapProbeResult {
	out, _, _, code, err := fileDiffGitRawWithStderr(ctx, "", nil, 1024, 0, "--version")
	if ctx.Err() != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "version_probe_timeout"}
	}
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fileDiffCapProbeResult{definitive: false, reason: "git_not_found"}
		}
		if code >= 0 {
			return fileDiffCapProbeResult{definitive: false, reason: "version_probe_exit"}
		}
		return fileDiffCapProbeResult{definitive: false, reason: "version_probe_exec"}
	}
	if code != 0 {
		return fileDiffCapProbeResult{definitive: false, reason: "version_probe_exit"}
	}
	// Git 2.37 introduced boolean core.fsmonitor=false in fsmonitor-settings.c.
	// Earlier versions interpret "false" as an external hook command path.
	major, minor, parsed := parseGitVersion(string(out))
	if !parsed {
		return fileDiffCapProbeResult{definitive: false, reason: "version_probe_unparseable"}
	}
	if major < 2 || (major == 2 && minor < 37) {
		return fileDiffCapProbeResult{definitive: true, reason: "git_version_unsupported"}
	}
	// Git 2.45+ exposes --no-lazy-fetch as a top-level option enforced in-process.
	_, flagStderr, _, flagCode, flagErr := fileDiffGitRawWithStderr(ctx, "", nil, 1024, fileDiffStderrMax, "--no-lazy-fetch", "--version")
	if flagErr == nil && flagCode == 0 {
		return fileDiffCapProbeResult{cap: fileDiffGitCap{supported: true, noLazyFetchFlag: true}, definitive: true}
	}
	if ctx.Err() != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "lazy_fetch_flag_timeout"}
	}
	if errors.Is(flagErr, exec.ErrNotFound) {
		return fileDiffCapProbeResult{definitive: false, reason: "git_not_found"}
	}
	if flagErr != nil && flagCode == -1 {
		return fileDiffCapProbeResult{definitive: false, reason: "lazy_fetch_flag_exec"}
	}
	if flagCode != 129 && !strings.Contains(strings.ToLower(string(flagStderr)), "unknown option") {
		return fileDiffCapProbeResult{definitive: false, reason: "lazy_fetch_flag_exit"}
	}
	// On patched 2.37-2.44 builds (e.g. distro backports), empirically verify
	// that GIT_NO_LAZY_FETCH=1 disables promisor lazy fetch in-process before
	// enabling the feature.
	return fileDiffProbeEnvNoLazyFetch(ctx)
}

func fileDiffProbeEnvNoLazyFetch(ctx context.Context) fileDiffCapProbeResult {
	tmpDir, err := os.MkdirTemp("", "duomu-git-cap-*")
	if err != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_tmpdir"}
	}
	defer os.RemoveAll(tmpDir)
	gitDir := filepath.Join(tmpDir, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "objects"), 0o700); err != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_setup"}
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "refs"), 0o700); err != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_setup"}
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_setup"}
	}
	cfg := "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tpartialclone = origin\n[remote \"origin\"]\n\turl = file:///nonexistent-promisor\n\tpromisor = true\n"
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(cfg), 0o600); err != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_setup"}
	}
	_, stderr, _, code, err := fileDiffGitRawWithStderr(ctx, tmpDir, nil, 1024, fileDiffStderrMax,
		"--no-optional-locks",
		"--no-pager",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath="+os.DevNull,
		"-c", "protocol.allow=never",
		"cat-file", "-s", "0123456789abcdef0123456789abcdef01234567",
	)
	if ctx.Err() != nil {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_timeout"}
	}
	if errors.Is(err, exec.ErrNotFound) {
		return fileDiffCapProbeResult{definitive: false, reason: "git_not_found"}
	}
	if err != nil && code == -1 {
		return fileDiffCapProbeResult{definitive: false, reason: "env_probe_exec"}
	}
	lowerStderr := strings.ToLower(string(stderr))
	if code != 0 && strings.Contains(lowerStderr, "lazy fetching disabled") {
		return fileDiffCapProbeResult{cap: fileDiffGitCap{supported: true, noLazyFetchFlag: false}, definitive: true}
	}
	// Only treat the probe as definitively unsupported when Git demonstrably
	// attempted a promisor lazy fetch (blocked by protocol.allow=never) or
	// rejected an unsupported option; other exit codes (e.g. transient EIO /
	// exit 128, even alongside unrelated warnings) must remain retryable.
	if code != 0 && (strings.Contains(lowerStderr, "transport 'file' not allowed") ||
		strings.Contains(lowerStderr, "unknown option")) {
		return fileDiffCapProbeResult{definitive: true, reason: "env_no_lazy_fetch_unsupported"}
	}
	return fileDiffCapProbeResult{definitive: false, reason: "env_probe_exit"}
}

func parseGitVersion(out string) (major, minor int, ok bool) {
	fields := strings.Fields(out)
	for _, f := range fields {
		parts := strings.Split(f, ".")
		if len(parts) < 2 {
			continue
		}
		maj, err1 := strconv.Atoi(parts[0])
		min, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			continue
		}
		return maj, min, true
	}
	return 0, 0, false
}

func parseGitVersionAtLeast(out string, minMajor, minMinor int) bool {
	major, minor, ok := parseGitVersion(out)
	if !ok {
		return false
	}
	return major > minMajor || (major == minMajor && minor >= minMinor)
}

func (s *Server) initFileDiffPools() {
	s.fileDiffOnce.Do(func() {
		s.fileDiffSlots = make(chan struct{}, fileDiffConcurrency)
		s.fileDiffIOSlots = make(chan struct{}, fileDiffIOConcurrency)
	})
}

func (s *Server) fileDiffSem() chan struct{} {
	s.initFileDiffPools()
	return s.fileDiffSlots
}

func (s *Server) fileDiffIOSem() chan struct{} {
	s.initFileDiffPools()
	return s.fileDiffIOSlots
}

func (s *Server) getFileDiff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	reqStart := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), fileDiffTimeout)
	defer cancel()

	if _, ok := fileDiffCheckGitCapability(ctx); !ok {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fileDiffWarn("cap_wait_timeout", "capability wait timed out elapsed=%dms", time.Since(reqStart).Milliseconds())
		}
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	sem := s.fileDiffSem()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fileDiffWarn("slot_timeout", "concurrency slot wait timed out elapsed=%dms", time.Since(reqStart).Milliseconds())
		}
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	// Execute all potentially blocking filesystem and git subprocess operations
	// on an independently bounded pool so handler cancellation/5s timeout always
	// returns promptly and releases the handler slot while bounding background I/O.
	ioSem := s.fileDiffIOSem()
	select {
	case ioSem <- struct{}{}:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fileDiffWarn("io_slot_timeout", "io slot wait timed out elapsed=%dms", time.Since(reqStart).Milliseconds())
		}
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	resCh := make(chan fileDiffResult, 1)
	go func() {
		defer func() { <-ioSem }()
		resCh <- s.computeFileDiff(ctx, rawPath)
	}()

	select {
	case res := <-resCh:
		if res.Status == "not_repo" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fileDiffWarn("compute_timeout", "diff computation timed out elapsed=%dms", time.Since(reqStart).Milliseconds())
		}
		writeJSON(w, http.StatusOK, res)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fileDiffWarn("compute_timeout", "diff computation timed out elapsed=%dms", time.Since(reqStart).Milliseconds())
		}
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
	}
}

func (s *Server) isWithinWorkbenchRouterDir(p string) bool {
	if p == "" {
		return false
	}
	if s.isWorkbenchRouterDir(p) || s.isWorkbenchRouterDir(filepath.Dir(p)) {
		return true
	}
	router := s.workbenchRouterDir()
	if router == "" {
		return false
	}
	if abs, err := filepath.Abs(router); err == nil {
		if pathWithin(abs, p) {
			return true
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil && pathWithin(real, p) {
			return true
		}
	}
	return false
}

func (s *Server) computeFileDiff(ctx context.Context, rawPath string) fileDiffResult {
	notRepo := fileDiffResult{Status: "not_repo"}
	binaryRes := fileDiffResult{Status: "binary"}

	raw := filepath.Clean(s.expand(rawPath))
	if raw == "" || !filepath.IsAbs(raw) {
		return notRepo
	}

	// Map only trusted outer OS/home symlink aliases, then walk every remaining
	// directory component with O_NOFOLLOW down to the leaf file so no symlink
	// inside the workspace (even above the repo root) can escape repo boundaries.
	trustedRoot, tailParts, ok := fileDiffResolveTrustedAnchor(raw, s.home)
	if !ok || len(tailParts) == 0 {
		return notRepo
	}
	canonicalPath := filepath.Clean(filepath.Join(append([]string{trustedRoot}, tailParts...)...))

	priv := newDeliveryArtifacts(s)
	if priv.privatePath(raw) || priv.privatePath(canonicalPath) ||
		s.isWithinWorkbenchRouterDir(raw) || s.isWithinWorkbenchRouterDir(canonicalPath) {
		return notRepo
	}

	// Step B: open component-by-component with O_NOFOLLOW from trustedRoot down
	// to the leaf file (O_NONBLOCK), pin directory/file (dev, ino) identities
	// across open -> repo discovery -> git reads, verify ownership, and read.
	repo, anchor, rel, parts, worktreeBytes, err := s.fileDiffOpenAndReadAnchored(ctx, trustedRoot, tailParts, canonicalPath, priv)
	if err != nil {
		return notRepo
	}
	defer anchor.Close()

	// Read partial-clone and EOL git config keys in a single subprocess, and
	// guard against partial clones / promisor remotes before any object lookup.
	repoCfg, ok := fileDiffReadRepoConfig(ctx, repo.realToplevel)
	if !ok || repoCfg.hasPartialClone || fileDiffHasPromisorPack(repo.realCommonDir) {
		return notRepo
	}

	// Step C.1: attributes & built-in working-tree conversion checks (0 filters).
	attrs, err := fileDiffCheckAttrs(ctx, repo.realToplevel, rel)
	if err != nil {
		if errors.Is(err, errFileDiffBinary) {
			return binaryRes
		}
		return notRepo
	}
	eolPolicy, err := fileDiffCheckEOLPolicy(repoCfg, attrs)
	if err != nil {
		return notRepo
	}
	if eolPolicy.skipAlways {
		return notRepo
	}
	if eolPolicy.skipIfCR && bytes.IndexByte(worktreeBytes, '\r') >= 0 {
		return notRepo
	}

	// Step C.2: resolve HEAD state FIRST so unborn repos skip all HEAD queries
	// cleanly instead of aborting on ls-tree HEAD exit 128, and pin all
	// subsequent HEAD tree lookups to one immutable commit OID.
	headCommitOID, ok := fileDiffResolveHead(ctx, repo.realToplevel)
	if !ok {
		return notRepo
	}

	ancestors := fileDiffAncestors(parts)

	// Step C.3: index entry & unmerged ancestor checks.
	inIndex, ok := fileDiffCheckIndex(ctx, repo.realToplevel, rel, ancestors)
	if !ok {
		return notRepo
	}

	// Step C.4: HEAD entry & ancestor gitlink checks (only when HEAD exists).
	var inHead bool
	var headOID string
	var headNonTreeAnc string
	if headCommitOID != "" {
		inHead, headOID, headNonTreeAnc, ok = fileDiffCheckHeadTree(ctx, repo.realToplevel, headCommitOID, rel, ancestors)
		if !ok {
			return notRepo
		}
	}

	// Step C.4b: stage-0 ancestor checks when rel itself is not staged, using
	// headNonTreeAnc + diff-index against the pinned HEAD commit OID.
	if len(ancestors) > 0 && !inIndex {
		if !fileDiffCheckStage0Ancestors(ctx, repo.realToplevel, headCommitOID, headNonTreeAnc, ancestors) {
			return notRepo
		}
	}

	// Step C.5: ignore check for files absent from both HEAD and index.
	if !inHead && !inIndex {
		ignored, ok := fileDiffCheckIgnored(ctx, repo, rel, parts)
		if !ok || ignored {
			return notRepo
		}
	}

	// Step C.6: read HEAD blob directly from local object store (no filters).
	var headBytes []byte
	if inHead {
		headBytes, err = fileDiffReadHeadBlob(ctx, repo.realToplevel, headOID)
		if err != nil {
			return notRepo
		}
		if eolPolicy.skipIfCR && bytes.IndexByte(headBytes, '\r') >= 0 {
			return notRepo
		}
	}

	// Re-verify pinned directory/file (dev, ino) identities after all Git
	// subprocesses so a concurrent directory swap can never pair a worktree
	// file from one directory with HEAD metadata from another.
	if !anchor.verify() {
		return notRepo
	}

	// Step D: binary gate on both sides + in-process bounded Myers unified diff.
	if isBinaryBytes(worktreeBytes) || (inHead && isBinaryBytes(headBytes)) {
		return binaryRes
	}

	if inHead && bytes.Equal(headBytes, worktreeBytes) {
		return fileDiffResult{
			Status:  "clean",
			Base:    "HEAD",
			RelPath: rel,
		}
	}

	status := "modified"
	base := "HEAD"
	oldHeader := "--- a/" + rel
	if !inHead && !inIndex {
		status = "untracked"
		base = ""
		oldHeader = "--- /dev/null"
	} else if !inHead {
		oldHeader = "--- /dev/null"
	}
	newHeader := "+++ b/" + rel

	diffStart := time.Now()
	patch, added, removed, truncated, err := buildUnifiedDiff(ctx, oldHeader, newHeader, headBytes, worktreeBytes, fileDiffPatchMax)
	if err != nil {
		if errors.Is(err, errFileDiffBudget) {
			fileDiffWarn("diff_budget", "myers diff budget exceeded old_bytes=%d new_bytes=%d elapsed=%dms",
				len(headBytes), len(worktreeBytes), time.Since(diffStart).Milliseconds())
		} else if errors.Is(err, context.DeadlineExceeded) {
			fileDiffWarn("compute_timeout", "myers diff timed out old_bytes=%d new_bytes=%d elapsed=%dms",
				len(headBytes), len(worktreeBytes), time.Since(diffStart).Milliseconds())
		}
		return notRepo
	}
	return fileDiffResult{
		Status:    status,
		Base:      base,
		RelPath:   rel,
		Added:     added,
		Removed:   removed,
		Truncated: truncated,
		Patch:     patch,
	}
}

type fileDiffRepo struct {
	realToplevel  string
	realGitDir    string
	realCommonDir string
}

func fileDiffDiscoverRepo(ctx context.Context, dir string) (fileDiffRepo, error) {
	if dir == "" {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	t0 := time.Now()
	out, stderr, _, code, err := fileDiffGitWithStdinStderr(ctx, dir, nil, 64<<10, fileDiffStderrMax, "rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir", "--is-inside-work-tree")
	if err != nil || code != 0 {
		if !fileDiffIsExpectedNotRepoExit(code, err, stderr) {
			fileDiffLogGitErr("rev-parse", 64<<10, code, err, time.Since(t0), false)
		}
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != 4 || strings.TrimSpace(lines[3]) != "true" {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	toplevel := strings.TrimSpace(lines[0])
	gitDir := strings.TrimSpace(lines[1])
	commonDir := strings.TrimSpace(lines[2])
	if toplevel == "" || gitDir == "" || commonDir == "" {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	realToplevel, err := filepath.EvalSymlinks(toplevel)
	if err != nil {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	realGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	realCommonDir, err := filepath.EvalSymlinks(commonDir)
	if err != nil {
		return fileDiffRepo{}, errFileDiffNotRepo
	}
	return fileDiffRepo{
		realToplevel:  filepath.Clean(realToplevel),
		realGitDir:    filepath.Clean(realGitDir),
		realCommonDir: filepath.Clean(realCommonDir),
	}, nil
}

// fileDiffResolveTrustedAnchor maps only trusted outer OS/home symlink aliases
// (s.home, os.UserHomeDir, os.TempDir, and OS-level root aliases /var, /tmp,
// /etc) onto their canonical root and returns the remaining relative path
// segments. Every segment after trustedRoot will be traversed with O_NOFOLLOW.
func fileDiffResolveTrustedAnchor(raw, serverHome string) (trustedRoot string, tailParts []string, ok bool) {
	cleanRaw := filepath.Clean(raw)
	if !filepath.IsAbs(cleanRaw) || cleanRaw == string(filepath.Separator) {
		return "", nil, false
	}

	candidates := make([]string, 0, 6)
	if serverHome != "" {
		candidates = append(candidates, filepath.Clean(serverHome))
	}
	if uh, err := os.UserHomeDir(); err == nil && uh != "" {
		candidates = append(candidates, filepath.Clean(uh))
	}
	if td := os.TempDir(); td != "" {
		candidates = append(candidates, filepath.Clean(td))
	}
	for _, sysAlias := range []string{"/var", "/tmp", "/etc"} {
		if info, err := os.Lstat(sysAlias); err == nil && info.Mode()&os.ModeSymlink != 0 {
			candidates = append(candidates, sysAlias)
		}
	}

	bestPrefix := ""
	bestReal := ""
	for _, cand := range candidates {
		if cand == "" || cand == string(filepath.Separator) || !filepath.IsAbs(cand) {
			continue
		}
		if pathWithin(cand, cleanRaw) && cleanRaw != cand {
			if real, err := filepath.EvalSymlinks(cand); err == nil && real != "" {
				if len(cand) > len(bestPrefix) {
					bestPrefix = cand
					bestReal = filepath.Clean(real)
				}
			}
		}
		// Also accept the already-canonical form of a trusted prefix so we anchor
		// at bestReal instead of walking above it.
		if real, err := filepath.EvalSymlinks(cand); err == nil && real != "" {
			cleanReal := filepath.Clean(real)
			if pathWithin(cleanReal, cleanRaw) && cleanRaw != cleanReal && len(cleanReal) > len(bestPrefix) {
				bestPrefix = cleanReal
				bestReal = cleanReal
			}
		}
	}

	var relOS string
	var err error
	if bestPrefix != "" {
		trustedRoot = bestReal
		relOS, err = filepath.Rel(bestPrefix, cleanRaw)
	} else {
		trustedRoot = string(filepath.Separator)
		relOS, err = filepath.Rel(trustedRoot, cleanRaw)
	}
	if err != nil || relOS == "" || relOS == "." || relOS == ".." || filepath.IsAbs(relOS) ||
		strings.HasPrefix(relOS, ".."+string(filepath.Separator)) {
		return "", nil, false
	}
	parts := strings.Split(filepath.ToSlash(relOS), "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || part == ".git" {
			return "", nil, false
		}
	}
	return trustedRoot, parts, true
}

type fileDiffNodeID struct {
	dev uint64
	ino uint64
}

func fileDiffIDFromStat(st *unix.Stat_t) fileDiffNodeID {
	return fileDiffNodeID{dev: uint64(st.Dev), ino: uint64(st.Ino)}
}

// fileDiffAnchorIdentity keeps the opened repo-root and parent-directory fds
// alive for the duration of computeFileDiff (preventing inode reuse) and lets
// us verify that the symlink-free path from trustedRoot still resolves to the
// exact same (dev, ino) directories, .git marker, and leaf file.
type fileDiffAnchorIdentity struct {
	trustedRoot string
	tailParts   []string
	repoDepth   int // number of tailParts leading to repo.realToplevel (-1 if above trustedRoot)
	repoRootFd  int
	parentDirFd int
	repoRootID  fileDiffNodeID
	hasGitEntry bool
	gitEntryID  fileDiffNodeID
	parentDirID fileDiffNodeID
	leafID      fileDiffNodeID
}

func (a *fileDiffAnchorIdentity) Close() {
	if a == nil {
		return
	}
	if a.repoRootFd >= 0 {
		_ = unix.Close(a.repoRootFd)
		a.repoRootFd = -1
	}
	if a.parentDirFd >= 0 {
		_ = unix.Close(a.parentDirFd)
		a.parentDirFd = -1
	}
}

func (a *fileDiffAnchorIdentity) verify() bool {
	if a == nil || a.parentDirFd < 0 || len(a.tailParts) == 0 {
		return false
	}
	dirFd, err := unix.Open(a.trustedRoot, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer func() {
		if dirFd >= 0 {
			_ = unix.Close(dirFd)
		}
	}()

	checkRepoRoot := func(fd int) bool {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || fileDiffIDFromStat(&st) != a.repoRootID {
			return false
		}
		if a.hasGitEntry {
			var gst unix.Stat_t
			if err := unix.Fstatat(fd, ".git", &gst, unix.AT_SYMLINK_NOFOLLOW); err != nil || fileDiffIDFromStat(&gst) != a.gitEntryID {
				return false
			}
		}
		return true
	}

	if a.repoDepth == 0 {
		if !checkRepoRoot(dirFd) {
			return false
		}
	}
	for i, part := range a.tailParts[:len(a.tailParts)-1] {
		nextFd, err := unix.Openat(dirFd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return false
		}
		_ = unix.Close(dirFd)
		dirFd = nextFd
		if a.repoDepth == i+1 {
			if !checkRepoRoot(dirFd) {
				return false
			}
		}
	}

	var pst unix.Stat_t
	if err := unix.Fstat(dirFd, &pst); err != nil || fileDiffIDFromStat(&pst) != a.parentDirID {
		return false
	}
	leafName := a.tailParts[len(a.tailParts)-1]
	var lst unix.Stat_t
	if err := unix.Fstatat(dirFd, leafName, &lst, unix.AT_SYMLINK_NOFOLLOW); err != nil || fileDiffIDFromStat(&lst) != a.leafID {
		return false
	}
	if a.repoDepth < 0 && a.repoRootFd >= 0 {
		// Repo root sits above trustedRoot; confirm the pinned fd still has a live .git if recorded.
		if a.hasGitEntry {
			var gst unix.Stat_t
			if err := unix.Fstatat(a.repoRootFd, ".git", &gst, unix.AT_SYMLINK_NOFOLLOW); err != nil || fileDiffIDFromStat(&gst) != a.gitEntryID {
				return false
			}
		}
	}
	return true
}

// fileDiffIsOwnedLinkedWorktree returns true ONLY when outerDir discovers a
// valid outer repository that explicitly owns repo as a linked worktree.
// Any discovery error on a known outer .git marker fails closed (returns false).
func fileDiffIsOwnedLinkedWorktree(ctx context.Context, repo fileDiffRepo, outerDir string) bool {
	if outerDir == "" || outerDir == repo.realToplevel {
		return false
	}
	outer, err := fileDiffDiscoverRepo(ctx, outerDir)
	if err != nil {
		return false
	}
	return repo.realGitDir != repo.realCommonDir &&
		repo.realCommonDir == outer.realCommonDir &&
		pathWithin(filepath.Join(repo.realCommonDir, "worktrees"), repo.realGitDir)
}

// fileDiffHasOuterNonOwnerRepoAbove checks every ancestor strictly above
// repo.realToplevel for an enclosing .git marker, skipping outer dirs already
// verified as owning linked-worktree roots in verifiedOuter. Any stat error
// (other than ENOENT) or unparseable outer .git fails closed (returns true).
func fileDiffHasOuterNonOwnerRepoAbove(ctx context.Context, repo fileDiffRepo, verifiedOuter map[string]bool) bool {
	for anc := filepath.Dir(repo.realToplevel); anc != "" && anc != repo.realToplevel; {
		if err := ctx.Err(); err != nil {
			return true
		}
		if !verifiedOuter[anc] {
			_, err := os.Lstat(filepath.Join(anc, ".git"))
			if err == nil {
				if !fileDiffIsOwnedLinkedWorktree(ctx, repo, anc) {
					return true
				}
			} else if !os.IsNotExist(err) {
				return true
			}
		}
		parent := filepath.Dir(anc)
		if parent == anc {
			break
		}
		anc = parent
	}
	return false
}

type fileDiffGitMarker struct {
	path       string
	depth      int
	dirID      fileDiffNodeID
	gitEntryID fileDiffNodeID
}

func (s *Server) fileDiffOpenAndReadAnchored(
	ctx context.Context,
	trustedRoot string,
	tailParts []string,
	canonicalPath string,
	priv *deliveryArtifacts,
) (repo fileDiffRepo, anchor *fileDiffAnchorIdentity, rel string, parts []string, data []byte, err error) {
	if err := ctx.Err(); err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, err
	}
	if hook := fileDiffHook(&fileDiffMetaHook); hook != nil {
		hook(ctx, canonicalPath)
		if err := ctx.Err(); err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
	}

	dirFd, err := unix.Open(trustedRoot, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, err
	}
	repoRootFd := -1
	defer func() {
		if dirFd >= 0 {
			_ = unix.Close(dirFd)
		}
		if repoRootFd >= 0 {
			_ = unix.Close(repoRootFd)
		}
	}()

	var gitMarkers []fileDiffGitMarker
	recordDotGit := func(fd int, curPath string, depth int) error {
		var gst unix.Stat_t
		if err := unix.Fstatat(fd, ".git", &gst, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			var dst unix.Stat_t
			if ferr := unix.Fstat(fd, &dst); ferr != nil {
				return errFileDiffNotRepo
			}
			dupFd, derr := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
			if derr != nil {
				return errFileDiffNotRepo
			}
			if repoRootFd >= 0 {
				_ = unix.Close(repoRootFd)
			}
			repoRootFd = dupFd
			gitMarkers = append(gitMarkers, fileDiffGitMarker{
				path:       curPath,
				depth:      depth,
				dirID:      fileDiffIDFromStat(&dst),
				gitEntryID: fileDiffIDFromStat(&gst),
			})
			return nil
		} else if errors.Is(err, unix.ENOENT) {
			return nil
		} else {
			return errFileDiffNotRepo
		}
	}
	if err := recordDotGit(dirFd, trustedRoot, 0); err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, err
	}

	curDir := trustedRoot
	for i, part := range tailParts[:len(tailParts)-1] {
		if err := ctx.Err(); err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
		nextFd, err := unix.Openat(dirFd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
		_ = unix.Close(dirFd)
		dirFd = nextFd
		curDir = filepath.Join(curDir, part)
		if err := recordDotGit(dirFd, curDir, i+1); err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
	}

	var parentSt unix.Stat_t
	if err := unix.Fstat(dirFd, &parentSt); err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	leafName := tailParts[len(tailParts)-1]
	leafFd, err := unix.Openat(dirFd, leafName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, err
	}

	f := os.NewFile(uintptr(leafFd), canonicalPath)
	defer f.Close()

	var leafSt unix.Stat_t
	if err := unix.Fstat(leafFd, &leafSt); err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > fileDiffInputMax {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	if priv.privatePath(canonicalPath) || s.isWithinWorkbenchRouterDir(canonicalPath) {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	if hook := fileDiffHook(&fileDiffAfterOpenHook); hook != nil {
		hook(ctx, canonicalPath)
		if err := ctx.Err(); err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
	}

	// Build pinned directory/file identity before calling Git so any directory
	// swap between openat and rev-parse is detected immediately.
	candAnchor := &fileDiffAnchorIdentity{
		trustedRoot: trustedRoot,
		tailParts:   tailParts,
		repoDepth:   -1,
		repoRootFd:  repoRootFd,
		parentDirFd: dirFd,
		parentDirID: fileDiffIDFromStat(&parentSt),
		leafID:      fileDiffIDFromStat(&leafSt),
	}
	if len(gitMarkers) > 0 {
		deepest := gitMarkers[len(gitMarkers)-1]
		candAnchor.repoDepth = deepest.depth
		candAnchor.repoRootID = deepest.dirID
		candAnchor.hasGitEntry = true
		candAnchor.gitEntryID = deepest.gitEntryID
	}
	// Ownership of repoRootFd and dirFd transfers to candAnchor.
	repoRootFd = -1
	dirFd = -1
	keepAnchor := false
	defer func() {
		if !keepAnchor {
			candAnchor.Close()
		}
	}()

	if !candAnchor.verify() {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	// Determine the owning repository from the symlink-free directory walk.
	repo, err = fileDiffDiscoverRepo(ctx, curDir)
	if err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}
	var verifiedOuter map[string]bool
	if len(gitMarkers) > 0 {
		deepest := gitMarkers[len(gitMarkers)-1]
		if repo.realToplevel != deepest.path {
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
		// Every known shallower .git marker encountered along the walk MUST
		// prove it owns repo as a linked worktree; discovery failure fails closed.
		if len(gitMarkers) > 1 {
			verifiedOuter = make(map[string]bool, len(gitMarkers)-1)
		}
		for i := len(gitMarkers) - 2; i >= 0; i-- {
			if !fileDiffIsOwnedLinkedWorktree(ctx, repo, gitMarkers[i].path) {
				return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
			}
			verifiedOuter[gitMarkers[i].path] = true
		}
	} else {
		// No .git encountered under trustedRoot: repo must enclose trustedRoot itself.
		if !pathWithin(repo.realToplevel, trustedRoot) {
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
		rFd, rerr := unix.Open(repo.realToplevel, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if rerr != nil {
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
		var rst, gst unix.Stat_t
		if ferr := unix.Fstat(rFd, &rst); ferr != nil {
			_ = unix.Close(rFd)
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
		candAnchor.repoRootFd = rFd
		candAnchor.repoRootID = fileDiffIDFromStat(&rst)
		if gerr := unix.Fstatat(rFd, ".git", &gst, unix.AT_SYMLINK_NOFOLLOW); gerr == nil {
			candAnchor.hasGitEntry = true
			candAnchor.gitEntryID = fileDiffIDFromStat(&gst)
		} else {
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
	}

	// Also reject nested repos whose enclosing outer .git sits above repo.realToplevel.
	if fileDiffHasOuterNonOwnerRepoAbove(ctx, repo, verifiedOuter) {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	// Re-verify pinned identity after rev-parse discovery.
	if !candAnchor.verify() {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}

	relOS, err := filepath.Rel(repo.realToplevel, canonicalPath)
	if err != nil || relOS == "" || relOS == "." || relOS == ".." || filepath.IsAbs(relOS) ||
		strings.HasPrefix(relOS, ".."+string(filepath.Separator)) {
		return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
	}
	rel = filepath.ToSlash(relOS)
	parts = strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || part == ".git" {
			return fileDiffRepo{}, nil, "", nil, nil, errFileDiffNotRepo
		}
	}

	if hook := fileDiffHook(&fileDiffReadHook); hook != nil {
		data, err = hook(ctx, canonicalPath, f, fileDiffInputMax)
		if err != nil {
			return fileDiffRepo{}, nil, "", nil, nil, err
		}
		keepAnchor = true
		return repo, candAnchor, rel, parts, data, nil
	}

	data, err = readFileBounded(ctx, f, fileDiffInputMax)
	if err != nil {
		return fileDiffRepo{}, nil, "", nil, nil, err
	}
	keepAnchor = true
	return repo, candAnchor, rel, parts, data, nil
}

func readFileBounded(ctx context.Context, r io.Reader, limit int) ([]byte, error) {
	var out bytes.Buffer
	buf := make([]byte, fileDiffReadChunk)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			if out.Len()+n > limit {
				return nil, errFileDiffNotRepo
			}
			out.Write(buf[:n])
		}
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func fileDiffIsExpectedNotRepoExit(code int, err error, stderr []byte) bool {
	if code != 128 || errors.Is(err, errFileDiffOutputLimit) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	msg := strings.ToLower(string(stderr))
	return strings.Contains(msg, "not a git repository") || strings.Contains(msg, "must be run in a work tree")
}

type fileDiffRepoConfig struct {
	hasPartialClone bool
	autocrlf        string
	autocrlfPresent bool
	coreEOL         string
	coreEOLPresent  bool
}

func fileDiffReadRepoConfig(ctx context.Context, toplevel string) (fileDiffRepoConfig, bool) {
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "config", "--null", "--get-regexp",
		`^(extensions\.partialclone|remote\..*\.promisor|core\.autocrlf|core\.eol)$`)
	if err != nil {
		if code == 1 && len(out) == 0 && !errors.Is(err, errFileDiffOutputLimit) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return fileDiffRepoConfig{}, true
		}
		fileDiffLogGitErr("config", 64<<10, code, err, time.Since(t0), len(out) == 0)
		return fileDiffRepoConfig{}, false
	}
	if code != 0 {
		fileDiffLogGitErr("config", 64<<10, code, nil, time.Since(t0), false)
		return fileDiffRepoConfig{}, false
	}
	var cfg fileDiffRepoConfig
	if len(out) == 0 {
		return cfg, true
	}
	if out[len(out)-1] != 0 {
		return fileDiffRepoConfig{}, false
	}
	for _, rec := range strings.Split(string(out[:len(out)-1]), "\x00") {
		key, val, hasNL := strings.Cut(rec, "\n")
		if !hasNL {
			val = ""
		}
		switch {
		case key == "extensions.partialclone":
			cfg.hasPartialClone = true
		case strings.HasPrefix(key, "remote.") && strings.HasSuffix(key, ".promisor"):
			cfg.hasPartialClone = true
		case key == "core.autocrlf":
			cfg.autocrlf = strings.TrimRight(val, "\r\n")
			cfg.autocrlfPresent = true
		case key == "core.eol":
			cfg.coreEOL = strings.TrimRight(val, "\r\n")
			cfg.coreEOLPresent = true
		}
	}
	return cfg, true
}

func fileDiffHasPromisorPack(commonDir string) bool {
	entries, err := os.ReadDir(filepath.Join(commonDir, "objects", "pack"))
	if err != nil {
		// Fail closed on I/O or permission errors listing objects/pack.
		return !os.IsNotExist(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".promisor") {
			return true
		}
	}
	return false
}

type fileDiffAttrs struct {
	text string
	crlf string
	eol  string
}

func fileDiffCheckAttrs(ctx context.Context, toplevel, rel string) (fileDiffAttrs, error) {
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10,
		"--literal-pathspecs", "check-attr", "-z",
		"filter", "diff", "binary", "text", "crlf", "eol", "ident", "working-tree-encoding",
		"--", rel,
	)
	if err != nil || code != 0 {
		fileDiffLogGitErr("check-attr", 64<<10, code, err, time.Since(t0), false)
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	if len(out) == 0 || out[len(out)-1] != 0 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	fields := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(fields) != 8*3 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	vals := make(map[string]string, 8)
	for i := 0; i < len(fields); i += 3 {
		if fields[i] != rel {
			return fileDiffAttrs{}, errFileDiffNotRepo
		}
		vals[fields[i+1]] = fields[i+2]
	}
	if len(vals) != 8 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	if filter := vals["filter"]; filter != "unspecified" && filter != "unset" {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	if vals["binary"] == "set" || vals["diff"] == "unset" {
		return fileDiffAttrs{}, errFileDiffBinary
	}
	if wtEnc := vals["working-tree-encoding"]; vals["ident"] == "set" || (wtEnc != "unspecified" && wtEnc != "unset") {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	return fileDiffAttrs{
		text: vals["text"],
		crlf: vals["crlf"],
		eol:  vals["eol"],
	}, nil
}

type fileDiffEOLPolicy struct {
	skipAlways bool
	skipIfCR   bool
}

func parseGitBoolVal(raw string) (val bool, ok bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "true", "yes", "on":
		return true, true
	case "false", "no", "off":
		return false, true
	}
	if n, err := strconv.ParseInt(s, 0, 64); err == nil {
		return n != 0, true
	}
	return false, false
}

func fileDiffCheckEOLPolicy(repoCfg fileDiffRepoConfig, attrs fileDiffAttrs) (fileDiffEOLPolicy, error) {
	// Validate attribute values strictly (fail-closed on unknown tokens).
	if !slices.Contains([]string{"unspecified", "unset", "set", "auto"}, attrs.text) ||
		!slices.Contains([]string{"unspecified", "unset", "set", "input"}, attrs.crlf) ||
		!slices.Contains([]string{"unspecified", "unset", "lf", "crlf"}, attrs.eol) {
		return fileDiffEOLPolicy{}, errFileDiffNotRepo
	}

	// Per Git convert.c, when text is unspecified, legacy crlf falls back to
	// equivalent text/eol semantics: crlf -> text=set, -crlf -> text=unset,
	// crlf=input -> text=set with LF check-in normalization.
	effText := attrs.text
	effEOL := attrs.eol
	if effText == "unspecified" {
		switch attrs.crlf {
		case "set":
			effText = "set"
		case "unset":
			effText = "unset"
		case "input":
			effText = "set"
			if effEOL == "unspecified" {
				effEOL = "lf"
			}
		}
	}

	var autocrlfTrue, autocrlfInput bool
	if repoCfg.autocrlfPresent {
		if strings.EqualFold(strings.TrimSpace(repoCfg.autocrlf), "input") {
			autocrlfInput = true
		} else if b, valid := parseGitBoolVal(repoCfg.autocrlf); valid {
			autocrlfTrue = b
		} else {
			return fileDiffEOLPolicy{}, errFileDiffNotRepo
		}
	}

	coreEOL := ""
	if repoCfg.coreEOLPresent {
		coreEOL = strings.ToLower(strings.TrimSpace(repoCfg.coreEOL))
		switch coreEOL {
		case "", "native", "lf", "crlf":
		default:
			return fileDiffEOLPolicy{}, errFileDiffNotRepo
		}
	}

	// Explicit CRLF checkout rules: always skip in v1.
	if effEOL == "crlf" ||
		(autocrlfTrue && effText != "unset") ||
		(coreEOL == "crlf" && (effText == "set" || effText == "auto")) {
		return fileDiffEOLPolicy{skipAlways: true}, nil
	}

	// Check-in normalization (CRLF -> LF): safe when neither side has CR,
	// fail-closed when either side contains CR.
	if effEOL == "lf" ||
		effText == "set" ||
		effText == "auto" ||
		(effText == "unspecified" && autocrlfInput) {
		return fileDiffEOLPolicy{skipIfCR: true}, nil
	}

	return fileDiffEOLPolicy{}, nil
}

func fileDiffIsHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// fileDiffResolveHead resolves HEAD to an immutable commit OID, distinguishing
// a valid commit HEAD from a genuine unborn HEAD (fresh git init with zero
// commits, returned as "", true). Any unexpected git error fails closed.
func fileDiffResolveHead(ctx context.Context, toplevel string) (headCommitOID string, ok bool) {
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 4096, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if err == nil && code == 0 {
		oid := strings.TrimSpace(string(out))
		if fileDiffIsHexOID(oid) {
			return oid, true
		}
		return "", false
	}
	if code != 1 || errors.Is(err, errFileDiffOutputLimit) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		fileDiffLogGitErr("rev-parse", 4096, code, err, time.Since(t0), true)
		return "", false
	}
	t1 := time.Now()
	symOut, symCode, symErr := fileDiffGit(ctx, toplevel, 4096, "symbolic-ref", "-q", "HEAD")
	if symErr != nil || symCode != 0 {
		fileDiffLogGitErr("symbolic-ref", 4096, symCode, symErr, time.Since(t1), false)
		return "", false
	}
	ref := strings.TrimSpace(string(symOut))
	if ref == "" {
		return "", false
	}
	// Confirm the symbolic ref target genuinely does not exist yet (unborn).
	t2 := time.Now()
	_, refCode, refErr := fileDiffGit(ctx, toplevel, 4096, "show-ref", "--verify", "-q", ref)
	if refCode == 1 && !errors.Is(refErr, errFileDiffOutputLimit) && !errors.Is(refErr, context.DeadlineExceeded) && !errors.Is(refErr, context.Canceled) {
		return "", true
	}
	if refErr != nil || refCode != 0 {
		fileDiffLogGitErr("show-ref", 4096, refCode, refErr, time.Since(t2), true)
	}
	return "", false
}

func fileDiffAncestors(parts []string) []string {
	if len(parts) <= 1 {
		return nil
	}
	out := make([]string, 0, len(parts)-1)
	for i := 1; i < len(parts); i++ {
		out = append(out, strings.Join(parts[:i], "/"))
	}
	return out
}

func fileDiffProbeIndexStages(ctx context.Context, toplevel string, ancestors, stages []string) bool {
	for _, anc := range ancestors {
		for _, stage := range stages {
			stStart := time.Now()
			_, c, e := fileDiffGit(ctx, toplevel, 4096, "rev-parse", "--verify", "-q", ":"+stage+":"+anc)
			if e == nil && c == 0 {
				// Exact ancestor path exists as an index entry (e.g. 160000 gitlink or unmerged D/F conflict).
				return false
			}
			if c != 1 || errors.Is(e, errFileDiffOutputLimit) || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) {
				fileDiffLogGitErr("rev-parse", 4096, c, e, time.Since(stStart), true)
				return false
			}
		}
	}
	return true
}

func fileDiffAncestorSet(ancestors []string) map[string]struct{} {
	ancSet := make(map[string]struct{}, len(ancestors))
	for _, anc := range ancestors {
		ancSet[anc] = struct{}{}
	}
	return ancSet
}

func fileDiffCheckUnmergedAncestors(ctx context.Context, toplevel string, ancestors []string) bool {
	ancSet := fileDiffAncestorSet(ancestors)
	// Fast path: one pathspec-free unmerged scan returns 0 bytes in the common
	// conflict-free case, avoiding 3*len(ancestors) serial rev-parse calls.
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "ls-files", "--unmerged", "-z")
	if err == nil && code == 0 {
		if len(out) == 0 {
			return true
		}
		if out[len(out)-1] != 0 {
			return false
		}
		for _, rec := range strings.Split(string(out[:len(out)-1]), "\x00") {
			_, pathPart, found := strings.Cut(rec, "\t")
			if !found {
				return false
			}
			if _, hit := ancSet[pathPart]; hit {
				return false
			}
		}
		return true
	}
	if errors.Is(err, errFileDiffOutputLimit) {
		// Huge conflict (>64 KiB): fall back silently to exact ancestor probes.
		return fileDiffProbeIndexStages(ctx, toplevel, ancestors, []string{"1", "2", "3"})
	}
	fileDiffLogGitErr("ls-files", 64<<10, code, err, time.Since(t0), false)
	return false
}

func fileDiffCheckStage0Ancestors(ctx context.Context, toplevel, headCommitOID, headNonTreeAnc string, ancestors []string) bool {
	ancSet := fileDiffAncestorSet(ancestors)
	if headCommitOID == "" {
		// Unborn HEAD: scan stage entries in one call when small, falling back
		// silently to exact :0:<anc> probes if the index output exceeds 64 KiB.
		t0 := time.Now()
		out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "ls-files", "--stage", "-z")
		if err == nil && code == 0 {
			if len(out) == 0 {
				return true
			}
			if out[len(out)-1] != 0 {
				return false
			}
			for _, rec := range strings.Split(string(out[:len(out)-1]), "\x00") {
				_, pathPart, found := strings.Cut(rec, "\t")
				if !found {
					return false
				}
				if _, hit := ancSet[pathPart]; hit {
					return false
				}
			}
			return true
		}
		if errors.Is(err, errFileDiffOutputLimit) {
			return fileDiffProbeIndexStages(ctx, toplevel, ancestors, []string{"0"})
		}
		fileDiffLogGitErr("ls-files", 64<<10, code, err, time.Since(t0), false)
		return false
	}

	// If HEAD already has a non-tree ancestor (e.g. symlink/blob replaced on
	// disk), check whether that exact stage-0 entry is still in the index.
	if headNonTreeAnc != "" {
		if !fileDiffProbeIndexStages(ctx, toplevel, []string{headNonTreeAnc}, []string{"0"}) {
			return false
		}
	}

	// Any other stage-0 ancestor entry (gitlink, symlink, file) was either
	// absent or a 040000 tree in headCommitOID, so it must appear as Added or
	// Typechanged in diff-index --cached against headCommitOID.
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10,
		"diff-index", "--cached", "--no-renames", "--ignore-submodules=none",
		"--diff-filter=AT", "--name-only", "-z", headCommitOID,
	)
	if err == nil && code == 0 {
		if len(out) == 0 {
			return true
		}
		if out[len(out)-1] != 0 {
			return false
		}
		for _, pathPart := range strings.Split(string(out[:len(out)-1]), "\x00") {
			if _, hit := ancSet[pathPart]; hit {
				return false
			}
		}
		return true
	}
	if errors.Is(err, errFileDiffOutputLimit) {
		return fileDiffProbeIndexStages(ctx, toplevel, ancestors, []string{"0"})
	}
	fileDiffLogGitErr("diff-index", 64<<10, code, err, time.Since(t0), false)
	return false
}

func fileDiffCheckIndex(ctx context.Context, toplevel, rel string, ancestors []string) (inIndex bool, ok bool) {
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "--literal-pathspecs", "ls-files", "--stage", "-z", "--", rel)
	if err != nil || code != 0 {
		fileDiffLogGitErr("ls-files", 64<<10, code, err, time.Since(t0), false)
		return false, false
	}
	if len(out) > 0 {
		if out[len(out)-1] != 0 {
			return false, false
		}
		records := strings.Split(string(out[:len(out)-1]), "\x00")
		matched := 0
		for _, rec := range records {
			meta, pathPart, found := strings.Cut(rec, "\t")
			if !found {
				return false, false
			}
			if pathPart != rel {
				continue
			}
			matched++
			if matched > 1 {
				return false, false
			}
			fields := strings.Fields(meta)
			if len(fields) != 3 {
				return false, false
			}
			mode, stage := fields[0], fields[2]
			if stage != "0" || (mode != "100644" && mode != "100755") {
				return false, false
			}
		}
		inIndex = matched == 1
	}

	if len(ancestors) > 0 && !fileDiffCheckUnmergedAncestors(ctx, toplevel, ancestors) {
		return false, false
	}
	return inIndex, true
}

func fileDiffHeadTreeEntry(ctx context.Context, toplevel, headCommitOID, target string) (found bool, mode, objType, oid string, ok bool) {
	if hook := fileDiffHook(&fileDiffHeadTreeHook); hook != nil {
		hook(ctx, target)
		if ctx.Err() != nil {
			return false, "", "", "", false
		}
	}
	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "--literal-pathspecs", "ls-tree", "-z", headCommitOID, "--", target)
	if err != nil || code != 0 {
		fileDiffLogGitErr("ls-tree", 64<<10, code, err, time.Since(t0), false)
		return false, "", "", "", false
	}
	if len(out) == 0 {
		return false, "", "", "", true
	}
	if out[len(out)-1] != 0 {
		return false, "", "", "", false
	}
	records := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(records) != 1 {
		return false, "", "", "", false
	}
	meta, pathPart, hasTab := strings.Cut(records[0], "\t")
	if !hasTab || pathPart != target {
		return false, "", "", "", false
	}
	fields := strings.Fields(meta)
	if len(fields) != 3 {
		return false, "", "", "", false
	}
	return true, fields[0], fields[1], fields[2], true
}

func fileDiffCheckHeadTree(ctx context.Context, toplevel, headCommitOID, rel string, ancestors []string) (inHead bool, oid string, nonTreeAnc string, ok bool) {
	// Query rel alone first against the pinned immutable commit OID so Git never
	// descends into ancestor trees and enumerates sibling entries (which
	// overflows the 64 KiB output cap on large directories), and concurrent HEAD
	// updates cannot mix entries across commits. A valid blob at rel already
	// proves every ancestor in that tree is a 040000 tree, not a 160000 gitlink.
	found, mode, objType, objOID, ok := fileDiffHeadTreeEntry(ctx, toplevel, headCommitOID, rel)
	if !ok {
		return false, "", "", false
	}
	if found {
		if objType != "blob" || (mode != "100644" && mode != "100755") {
			return false, "", "", false
		}
		return true, objOID, "", true
	}
	if len(ancestors) == 0 {
		return false, "", "", true
	}
	// Ancestor existence in headCommitOID is monotonic: once an ancestor exists,
	// every shallower ancestor must be a 040000 tree. Check the deepest ancestor
	// first (1 call for a new file in an existing tracked directory), and
	// binary-search shallower ancestors only when absent.
	last := len(ancestors) - 1
	ancFound, ancMode, ancType, _, ancOK := fileDiffHeadTreeEntry(ctx, toplevel, headCommitOID, ancestors[last])
	if !ancOK {
		return false, "", "", false
	}
	if ancFound {
		if ancMode == "160000" {
			return false, "", "", false
		}
		if ancType != "tree" {
			return false, "", ancestors[last], true
		}
		return false, "", "", true
	}
	lo, hi := 0, last-1
	bestIdx := -1
	bestMode := ""
	bestType := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		f, m, t, _, fOK := fileDiffHeadTreeEntry(ctx, toplevel, headCommitOID, ancestors[mid])
		if !fOK {
			return false, "", "", false
		}
		if f {
			bestIdx = mid
			bestMode = m
			bestType = t
			if t != "tree" {
				break
			}
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestIdx >= 0 {
		if bestMode == "160000" {
			return false, "", "", false
		}
		if bestType != "tree" {
			return false, "", ancestors[bestIdx], true
		}
	}
	return false, "", "", true
}

func fileDiffDrainIgnoreReader(ctx context.Context, name string, r io.Reader, limit int) error {
	if hook := fileDiffHook(&fileDiffIgnoreReadHook); hook != nil {
		return hook(ctx, name, r, limit)
	}
	var total int
	buf := make([]byte, fileDiffReadChunk)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(buf)
		if n > 0 {
			total += n
			if total > limit {
				return errFileDiffNotRepo
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func fileDiffVerifyReadableIgnoreFile(ctx context.Context, dirFd int, name string) bool {
	fd, err := unix.Openat(dirFd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.Is(err, unix.ENOENT)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > fileDiffInputMax {
		return false
	}
	return fileDiffDrainIgnoreReader(ctx, name, f, fileDiffInputMax) == nil
}

func fileDiffVerifyReadableIgnorePath(ctx context.Context, p string) bool {
	if p == "" {
		return true
	}
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR)
	}
	f := os.NewFile(uintptr(fd), p)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > fileDiffInputMax {
		return false
	}
	return fileDiffDrainIgnoreReader(ctx, p, f, fileDiffInputMax) == nil
}

// fileDiffVerifyIgnoreFilesReadable checks every ignore rule file that Git may
// consult for rel (.gitignore at toplevel and ancestor dirs, info/exclude, and
// core.excludesFile / default global ignore), reading each file completely
// within budget. Relative core.excludesFile values are resolved from
// repo.realToplevel, matching check-ignore's working directory.
func fileDiffVerifyIgnoreFilesReadable(ctx context.Context, repo fileDiffRepo, parts []string) bool {
	if err := ctx.Err(); err != nil {
		return false
	}
	dirFd, err := unix.Open(repo.realToplevel, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer func() {
		if dirFd >= 0 {
			_ = unix.Close(dirFd)
		}
	}()
	if !fileDiffVerifyReadableIgnoreFile(ctx, dirFd, ".gitignore") {
		return false
	}
	for _, part := range parts[:len(parts)-1] {
		if err := ctx.Err(); err != nil {
			return false
		}
		nextFd, err := unix.Openat(dirFd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return false
		}
		_ = unix.Close(dirFd)
		dirFd = nextFd
		if !fileDiffVerifyReadableIgnoreFile(ctx, dirFd, ".gitignore") {
			return false
		}
	}

	if !fileDiffVerifyReadableIgnorePath(ctx, filepath.Join(repo.realGitDir, "info", "exclude")) {
		return false
	}
	if repo.realCommonDir != repo.realGitDir {
		if !fileDiffVerifyReadableIgnorePath(ctx, filepath.Join(repo.realCommonDir, "info", "exclude")) {
			return false
		}
	}

	t0 := time.Now()
	out, code, err := fileDiffGit(ctx, repo.realToplevel, 4096, "config", "--path", "--get", "core.excludesFile")
	if err == nil && code == 0 {
		exPath := strings.TrimRight(string(out), "\r\n")
		if exPath != "" {
			if !filepath.IsAbs(exPath) {
				exPath = filepath.Join(repo.realToplevel, exPath)
			}
			if !fileDiffVerifyReadableIgnorePath(ctx, exPath) {
				return false
			}
		}
	} else if code != 1 || errors.Is(err, errFileDiffOutputLimit) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		fileDiffLogGitErr("config", 4096, code, err, time.Since(t0), true)
		return false
	} else {
		// Default global ignore file when core.excludesFile is unset.
		var defIgnore string
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			defIgnore = filepath.Join(xdg, "git", "ignore")
		} else if uh, herr := os.UserHomeDir(); herr == nil && uh != "" {
			defIgnore = filepath.Join(uh, ".config", "git", "ignore")
		}
		if defIgnore != "" && !fileDiffVerifyReadableIgnorePath(ctx, defIgnore) {
			return false
		}
	}
	return true
}

func fileDiffCheckIgnored(ctx context.Context, repo fileDiffRepo, rel string, parts []string) (ignored bool, ok bool) {
	if !fileDiffVerifyIgnoreFilesReadable(ctx, repo, parts) {
		return false, false
	}
	// Do NOT pass --literal-pathspecs to check-ignore (causes exit 128).
	// Prefix with "./" via NUL-delimited stdin so names starting with ":" or "-"
	// are always interpreted literally.
	stdin := "./" + rel + "\x00"
	t0 := time.Now()
	_, _, stderrSawData, code, err := fileDiffGitWithStdinStderr(ctx, repo.realToplevel, strings.NewReader(stdin), 4096, fileDiffStderrMax, "check-ignore", "-q", "--stdin", "-z")
	if err == nil && code == 0 {
		return true, true
	}
	if code == 1 && !errors.Is(err, errFileDiffOutputLimit) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		if stderrSawData {
			fileDiffWarn("git_stderr:check-ignore", "git check-ignore wrote stderr exit=1 elapsed=%dms", time.Since(t0).Milliseconds())
			return false, false
		}
		return false, true
	}
	fileDiffLogGitErr("check-ignore", 4096, code, err, time.Since(t0), true)
	return false, false
}

func fileDiffReadHeadBlob(ctx context.Context, toplevel, oid string) ([]byte, error) {
	if oid == "" {
		return nil, errFileDiffNotRepo
	}
	t0 := time.Now()
	sizeOut, code, err := fileDiffGit(ctx, toplevel, 1024, "cat-file", "-s", oid)
	if err != nil || code != 0 {
		fileDiffLogGitErr("cat-file", 1024, code, err, time.Since(t0), false)
		return nil, errFileDiffNotRepo
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil || size < 0 || size > fileDiffInputMax {
		return nil, errFileDiffNotRepo
	}
	t1 := time.Now()
	blob, code, err := fileDiffGit(ctx, toplevel, fileDiffInputMax+1, "cat-file", "blob", oid)
	if err != nil || code != 0 || len(blob) > fileDiffInputMax {
		if err != nil || code != 0 {
			fileDiffLogGitErr("cat-file", fileDiffInputMax+1, code, err, time.Since(t1), false)
		}
		return nil, errFileDiffNotRepo
	}
	return blob, nil
}

func fileDiffGitEnv() []string {
	base := worktreeGitEnv()
	env := make([]string, 0, len(base)+8)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch {
		case k == "LC_ALL",
			k == "LANG",
			k == "LANGUAGE",
			strings.HasPrefix(k, "LC_"),
			k == "GIT_OBJECT_DIRECTORY",
			k == "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			k == "GIT_REPLACE_REFS",
			k == "GIT_NO_REPLACE_OBJECTS",
			k == "GIT_EXTERNAL_DIFF",
			k == "GIT_DIFF_OPTS",
			k == "GIT_ASKPASS",
			k == "SSH_ASKPASS",
			k == "GIT_SSH",
			k == "GIT_SSH_COMMAND",
			k == "GIT_CONFIG_PARAMETERS",
			k == "GIT_CONFIG_COUNT",
			strings.HasPrefix(k, "GIT_CONFIG_KEY_"),
			strings.HasPrefix(k, "GIT_CONFIG_VALUE_"),
			k == "GIT_PAGER",
			k == "GIT_ALLOW_PROTOCOL",
			k == "GIT_NO_LAZY_FETCH",
			k == "GIT_OPTIONAL_LOCKS",
			k == "GIT_TERMINAL_PROMPT",
			k == "GIT_LITERAL_PATHSPECS",
			k == "GIT_GLOB_PATHSPECS",
			k == "GIT_NOGLOB_PATHSPECS",
			k == "GIT_ICASE_PATHSPECS":
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"LC_ALL=C",
		"LANG=C",
		"LANGUAGE=C",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_PAGER=cat",
	)
}

func fileDiffGit(ctx context.Context, dir string, limit int, args ...string) ([]byte, int, error) {
	out, _, _, code, err := fileDiffGitWithStdinStderr(ctx, dir, nil, limit, 0, args...)
	return out, code, err
}

func fileDiffGitWithStdinStderr(ctx context.Context, dir string, stdin io.Reader, limit, stderrLimit int, args ...string) ([]byte, []byte, bool, int, error) {
	if hook := fileDiffHook(&fileDiffGitExecHook); hook != nil {
		hook(args)
	}
	capInfo := fileDiffCachedGitCap()
	prefix := make([]string, 0, 12)
	if capInfo.noLazyFetchFlag {
		prefix = append(prefix, "--no-lazy-fetch")
	}
	prefix = append(prefix,
		"--no-optional-locks",
		"--no-pager",
		"--no-replace-objects",
		"-c", "core.fsmonitor=false",
		"-c", "core.quotepath=false",
		"-c", "core.hooksPath="+os.DevNull,
		"-c", "protocol.allow=never",
	)
	fullArgs := make([]string, 0, len(prefix)+len(args))
	fullArgs = append(fullArgs, prefix...)
	fullArgs = append(fullArgs, args...)
	return fileDiffGitRawWithStderr(ctx, dir, stdin, limit, stderrLimit, fullArgs...)
}

type fileDiffCappedStderr struct {
	dst       bytes.Buffer
	remaining int
	sawAny    bool
	truncated bool
}

func (w *fileDiffCappedStderr) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.sawAny = true
	take := min(len(p), max(w.remaining, 0))
	if take > 0 {
		_, _ = w.dst.Write(p[:take])
		w.remaining -= take
	}
	if take < len(p) {
		w.truncated = true
	}
	return len(p), nil
}

func fileDiffGitRawWithStderr(ctx context.Context, dir string, stdin io.Reader, limit, stderrLimit int, args ...string) ([]byte, []byte, bool, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, false, -1, err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = fileDiffGitEnv()
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second

	var stdout bytes.Buffer
	writer := &limitedSectionWriter{dst: &stdout, remaining: limit}
	cmd.Stdout = writer
	var stderrBuf *fileDiffCappedStderr
	if stderrLimit > 0 {
		stderrBuf = &fileDiffCappedStderr{remaining: stderrLimit}
		cmd.Stderr = stderrBuf
	} else {
		cmd.Stderr = io.Discard
	}

	err := cmd.Run()
	var stderrBytes []byte
	var stderrSawData bool
	if stderrBuf != nil {
		stderrBytes = stderrBuf.dst.Bytes()
		stderrSawData = stderrBuf.sawAny || stderrBuf.truncated
	}
	if ctx.Err() != nil {
		return nil, stderrBytes, stderrSawData, -1, ctx.Err()
	}
	if writer.truncated {
		return nil, stderrBytes, stderrSawData, -1, errFileDiffOutputLimit
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return stdout.Bytes(), stderrBytes, stderrSawData, ee.ExitCode(), err
		}
		return nil, stderrBytes, stderrSawData, -1, err
	}
	return stdout.Bytes(), stderrBytes, stderrSawData, 0, nil
}

// ------------------------------------------------ in-process bounded Myers diff

type diffOpKind uint8

const (
	diffEqual diffOpKind = iota
	diffDelete
	diffInsert
)

type diffOp struct {
	kind diffOpKind
	text string // without trailing \n
	noNL bool   // true if this was the final line and lacked a trailing \n
}

type splitLine struct {
	text string
	noNL bool
}

func splitDiffLines(b []byte) ([]splitLine, error) {
	if len(b) == 0 {
		return nil, nil
	}
	lines := make([]splitLine, 0, min(bytes.Count(b, []byte{'\n'})+1, fileDiffMaxLines+1))
	for row := range bytes.Lines(b) {
		text, terminated := bytes.CutSuffix(row, []byte{'\n'})
		lines = append(lines, splitLine{text: string(text), noNL: !terminated})
		if len(lines) > fileDiffMaxLines {
			return nil, errFileDiffBudget
		}
	}
	return lines, nil
}

func computeMyersOps(ctx context.Context, a, b []splitLine) ([]diffOp, error) {
	return computeMyersOpsWithLimits(ctx, a, b, fileDiffMaxFrontierSteps, fileDiffMaxTraceInts)
}

func computeMyersOpsWithLimits(ctx context.Context, a, b []splitLine, maxSteps, maxTraceInts int) ([]diffOp, error) {
	// Trim common prefix and suffix first to minimize DP work on real edits.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
		if prefix&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	aEnd, bEnd := len(a), len(b)
	for aEnd > prefix && bEnd > prefix && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
		if (len(a)-aEnd)&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}

	midA := a[prefix:aEnd]
	midB := b[prefix:bEnd]
	n, m := len(midA), len(midB)

	ops := make([]diffOp, 0, prefix+(len(a)-aEnd)+n+m)
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffEqual, text: a[i].text, noNL: a[i].noNL})
	}

	switch {
	case n == 0 && m == 0:
		// identical
	case n == 0 || m == 0:
		lines, kind := midB, diffInsert
		if m == 0 {
			lines, kind = midA, diffDelete
		}
		for i, line := range lines {
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			ops = append(ops, diffOp{kind: kind, text: line.text, noNL: line.noNL})
		}
	default:
		midOps, err := myersCore(ctx, midA, midB, maxSteps, maxTraceInts)
		if err != nil {
			return nil, err
		}
		ops = append(ops, midOps...)
	}

	for i := aEnd; i < len(a); i++ {
		if (i-aEnd)&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		ops = append(ops, diffOp{kind: diffEqual, text: a[i].text, noNL: a[i].noNL})
	}
	return ops, nil
}

func myersCore(ctx context.Context, a, b []splitLine, maxSteps, maxTraceInts int) ([]diffOp, error) {
	n, m := len(a), len(b)
	maxD := n + m
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, 64)
	steps := 0
	advance := func() error {
		steps++
		if steps > maxSteps {
			return errFileDiffBudget
		}
		if steps&1023 == 0 {
			return ctx.Err()
		}
		return nil
	}
	traceInts := 0

	foundD := -1
	for d := 0; d <= maxD; d++ {
		width := 2*d + 1
		if traceInts+width > maxTraceInts {
			return nil, errFileDiffBudget
		}
		snap := make([]int, width)
		copy(snap, v[offset-d:offset+d+1])
		trace = append(trace, snap)
		traceInts += width

		for k := -d; k <= d; k += 2 {
			if err := advance(); err != nil {
				return nil, err
			}
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
				if err := advance(); err != nil {
					return nil, err
				}
			}
			v[offset+k] = x
			if x >= n && y >= m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, errFileDiffBudget
	}

	// Backtrack using compact snapshots trace[d][k+d].
	rev := make([]diffOp, 0, n+m)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		snap := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && snap[k-1+d] < snap[k+1+d]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := snap[prevK+d]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x--
			y--
			rev = append(rev, diffOp{kind: diffEqual, text: a[x].text, noNL: a[x].noNL})
			if err := advance(); err != nil {
				return nil, err
			}
		}
		if x == prevX {
			y--
			rev = append(rev, diffOp{kind: diffInsert, text: b[y].text, noNL: b[y].noNL})
		} else {
			x--
			rev = append(rev, diffOp{kind: diffDelete, text: a[x].text, noNL: a[x].noNL})
		}
		steps++
		if steps > maxSteps {
			return nil, errFileDiffBudget
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		rev = append(rev, diffOp{kind: diffEqual, text: a[x].text, noNL: a[x].noNL})
		if err := advance(); err != nil {
			return nil, err
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	ops      []diffOp
}

func groupHunks(ops []diffOp, ctxLines int) ([]diffHunk, int, int) {
	added, removed := 0, 0
	for _, op := range ops {
		switch op.kind {
		case diffInsert:
			added++
		case diffDelete:
			removed++
		}
	}
	if added == 0 && removed == 0 {
		return nil, 0, 0
	}

	// Find contiguous ranges of changed ops expanded by ctxLines and merged.
	type span struct{ start, end int }
	var spans []span
	for i, op := range ops {
		if op.kind == diffEqual {
			continue
		}
		s := max(0, i-ctxLines)
		e := min(len(ops), i+ctxLines+1)
		if len(spans) > 0 && s <= spans[len(spans)-1].end {
			spans[len(spans)-1].end = max(spans[len(spans)-1].end, e)
		} else {
			spans = append(spans, span{s, e})
		}
	}

	// Precompute 1-based line numbers before each op index.
	oldPos := make([]int, len(ops)+1)
	newPos := make([]int, len(ops)+1)
	o, nw := 1, 1
	for i, op := range ops {
		oldPos[i], newPos[i] = o, nw
		switch op.kind {
		case diffEqual:
			o++
			nw++
		case diffDelete:
			o++
		case diffInsert:
			nw++
		}
	}
	oldPos[len(ops)], newPos[len(ops)] = o, nw

	hunks := make([]diffHunk, 0, len(spans))
	for _, sp := range spans {
		oc := oldPos[sp.end] - oldPos[sp.start]
		nc := newPos[sp.end] - newPos[sp.start]
		os := oldPos[sp.start]
		ns := newPos[sp.start]
		if oc == 0 {
			os--
		}
		if nc == 0 {
			ns--
		}
		hunks = append(hunks, diffHunk{
			oldStart: os,
			oldCount: oc,
			newStart: ns,
			newCount: nc,
			ops:      ops[sp.start:sp.end],
		})
	}
	return hunks, added, removed
}

func formatHunkRange(start, count int) string {
	if count == 1 {
		return strconv.Itoa(start)
	}
	return fmt.Sprintf("%d,%d", start, count)
}

func renderHunkLines(h diffHunk) []string {
	lines := make([]string, 0, len(h.ops)+2)
	for _, op := range h.ops {
		switch op.kind {
		case diffEqual:
			lines = append(lines, " "+op.text)
		case diffDelete:
			lines = append(lines, "-"+op.text)
		case diffInsert:
			lines = append(lines, "+"+op.text)
		}
		if op.noNL {
			lines = append(lines, `\ No newline at end of file`)
		}
	}
	return lines
}

func buildUnifiedDiff(ctx context.Context, oldHeader, newHeader string, oldBytes, newBytes []byte, patchMax int) (patch string, added, removed int, truncated bool, err error) {
	oldLines, err := splitDiffLines(oldBytes)
	if err != nil {
		return "", 0, 0, false, err
	}
	newLines, err := splitDiffLines(newBytes)
	if err != nil {
		return "", 0, 0, false, err
	}
	ops, err := computeMyersOps(ctx, oldLines, newLines)
	if err != nil {
		return "", 0, 0, false, err
	}
	hunks, added, removed := groupHunks(ops, fileDiffContextLines)
	if len(hunks) == 0 {
		return "", 0, 0, false, nil
	}

	var out strings.Builder
	fileHdr := oldHeader + "\n" + newHeader + "\n"
	if len(fileHdr) > patchMax {
		return trimUTF8(fileHdr, patchMax), added, removed, true, nil
	}
	out.WriteString(fileHdr)

	// Prefer clean complete-hunk truncation when at least one complete hunk fits
	// inside patchMax so copied patches remain cleanly structured.
	for i, h := range hunks {
		if err := ctx.Err(); err != nil {
			return "", 0, 0, false, err
		}
		hdr := fmt.Sprintf("@@ -%s +%s @@\n", formatHunkRange(h.oldStart, h.oldCount), formatHunkRange(h.newStart, h.newCount))
		bodyLines := renderHunkLines(h)
		var hb strings.Builder
		hb.WriteString(hdr)
		for _, ln := range bodyLines {
			hb.WriteString(ln)
			hb.WriteByte('\n')
		}
		hunkText := hb.String()
		if out.Len()+len(hunkText) <= patchMax {
			out.WriteString(hunkText)
			continue
		}
		truncated = true
		if i > 0 {
			// Earlier complete hunks already written: stop on clean hunk boundary.
			break
		}
		// Even the very first hunk exceeds patchMax: emit as many whole lines
		// as fit with a matching truncated hunk header so the snippet stays valid.
		avail := patchMax - out.Len()
		// Reserve space for the hunk header (generous upper bound 48 bytes).
		var kept []diffOp
		used := 48
		oc, nc := 0, 0
		for _, op := range h.ops {
			need := 1 + len(op.text) + 1
			if op.noNL {
				need += len(`\ No newline at end of file`) + 1
			}
			if used+need > avail {
				break
			}
			used += need
			kept = append(kept, op)
			switch op.kind {
			case diffEqual:
				oc++
				nc++
			case diffDelete:
				oc++
			case diffInsert:
				nc++
			}
		}
		if len(kept) > 0 {
			subHunk := diffHunk{
				oldStart: h.oldStart,
				oldCount: oc,
				newStart: h.newStart,
				newCount: nc,
				ops:      kept,
			}
			out.WriteString(fmt.Sprintf("@@ -%s +%s @@\n", formatHunkRange(subHunk.oldStart, subHunk.oldCount), formatHunkRange(subHunk.newStart, subHunk.newCount)))
			for _, ln := range renderHunkLines(subHunk) {
				out.WriteString(ln)
				out.WriteByte('\n')
			}
		} else {
			// Single giant line exceeds patchMax: truncate on UTF-8 rune boundary.
			out.WriteString(trimUTF8(hunkText, avail))
		}
		break
	}
	return out.String(), added, removed, truncated, nil
}
