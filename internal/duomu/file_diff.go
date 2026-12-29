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
	"strconv"
	"strings"
	"sync"
	"time"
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
