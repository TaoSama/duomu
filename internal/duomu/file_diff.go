package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	fileDiffPath             = "/api/file/diff"
	fileDiffTimeout          = 5 * time.Second
	fileDiffForwardTimeout   = 8 * time.Second
	fileDiffInputMax         = 4 << 20
	fileDiffPatchMax         = 1 << 20
	fileDiffGitOutMax        = 2 << 20
	fileDiffMaxLines         = 50_000
	fileDiffMaxFrontierSteps = 2_000_000
	fileDiffMaxTraceInts     = 2_000_000
	fileDiffConcurrency      = 2
	fileDiffReadChunk        = 64 << 10
	fileDiffContextLines     = 3
)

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

var (
	fileDiffGitVersionOnce sync.Once
	fileDiffGitVersionOK   bool
)

func fileDiffCheckGitVersion() bool {
	fileDiffGitVersionOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, code, err := fileDiffGitRaw(ctx, "", nil, 1024, "--version")
		if err != nil || code != 0 {
			return
		}
		fileDiffGitVersionOK = parseGitVersionAtLeast(string(out), 2, 27)
	})
	return fileDiffGitVersionOK
}

func parseGitVersionAtLeast(out string, minMajor, minMinor int) bool {
	fields := strings.Fields(out)
	for _, f := range fields {
		parts := strings.Split(f, ".")
		if len(parts) < 2 {
			continue
		}
		major, err1 := strconv.Atoi(parts[0])
		minor, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			continue
		}
		return major > minMajor || (major == minMajor && minor >= minMinor)
	}
	return false
}

func (s *Server) fileDiffSem() chan struct{} {
	s.fileDiffOnce.Do(func() {
		s.fileDiffSlots = make(chan struct{}, fileDiffConcurrency)
	})
	return s.fileDiffSlots
}

func (s *Server) getFileDiff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !fileDiffCheckGitVersion() {
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), fileDiffTimeout)
	defer cancel()

	sem := s.fileDiffSem()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		writeJSON(w, http.StatusOK, fileDiffResult{Status: "not_repo"})
		return
	}

	res := s.computeFileDiff(ctx, rawPath)
	writeJSON(w, http.StatusOK, res)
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

	// Normalize outer home symlink alias (e.g. /home/user -> /mnt/home/user)
	// without resolving symlinks inside the workspace itself.
	logicalP := raw
	if s.home != "" && pathWithin(s.home, raw) {
		if realHome, err := filepath.EvalSymlinks(s.home); err == nil && realHome != "" {
			if relHome, err := filepath.Rel(s.home, raw); err == nil {
				logicalP = filepath.Clean(filepath.Join(realHome, relHome))
			}
		}
	}

	priv := newDeliveryArtifacts(s)
	if priv.privatePath(raw) || priv.privatePath(logicalP) ||
		s.isWithinWorkbenchRouterDir(raw) || s.isWithinWorkbenchRouterDir(logicalP) {
		return notRepo
	}

	// Step B: discover worktree, anchor logical path without in-repo symlinks,
	// reject nested repos/submodules (keeping legitimate linked worktrees),
	// open component-by-component with O_NOFOLLOW and O_NONBLOCK leaf open.
	repo, err := fileDiffDiscoverRepo(ctx, filepath.Dir(logicalP))
	if err != nil {
		return notRepo
	}

	anchorRoot, ok := fileDiffAnchorRoot(logicalP, repo.realToplevel)
	if !ok {
		return notRepo
	}

	relOS, err := filepath.Rel(anchorRoot, logicalP)
	if err != nil || relOS == "" || relOS == "." || relOS == ".." || filepath.IsAbs(relOS) ||
		strings.HasPrefix(relOS, ".."+string(filepath.Separator)) {
		return notRepo
	}
	rel := filepath.ToSlash(relOS)
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || part == ".git" {
			return notRepo
		}
	}

	// Reject nested independent repos and submodules inside an outer worktree,
	// while permitting linked worktrees that share the outer repo's common dir.
	if fileDiffInsideOuterNonOwnerRepo(ctx, repo, filepath.Dir(repo.realToplevel)) {
		return notRepo
	}
	if anchorParent := filepath.Dir(anchorRoot); anchorParent != filepath.Dir(repo.realToplevel) {
		if fileDiffInsideOuterNonOwnerRepo(ctx, repo, anchorParent) {
			return notRepo
		}
	}

	// Open file safely relative to the anchored worktree root without following
	// any symlink inside the worktree and without blocking on FIFOs/devices.
	worktreeBytes, err := fileDiffReadWorktreeFile(ctx, repo, relOS, parts, priv, s)
	if err != nil {
		return notRepo
	}

	// Guard against partial clones / promisor remotes before any object lookup
	// (Git 2.27 lacks GIT_NO_LAZY_FETCH enforcement in its local object reader).
	if fileDiffIsPartialClone(ctx, repo.realToplevel, repo.realCommonDir) {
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
	eolPolicy, err := fileDiffCheckEOLPolicy(ctx, repo.realToplevel, attrs)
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
	// cleanly instead of aborting on ls-tree HEAD exit 128.
	hasHead, ok := fileDiffResolveHead(ctx, repo.realToplevel)
	if !ok {
		return notRepo
	}

	ancestors := fileDiffAncestors(parts)

	// Step C.3: index entry & ancestor gitlink / conflict checks.
	inIndex, ok := fileDiffCheckIndex(ctx, repo.realToplevel, rel, ancestors)
	if !ok {
		return notRepo
	}

	// Step C.4: HEAD entry & ancestor gitlink checks (only when HEAD exists).
	var inHead bool
	var headOID string
	if hasHead {
		inHead, headOID, ok = fileDiffCheckHeadTree(ctx, repo.realToplevel, rel, ancestors)
		if !ok {
			return notRepo
		}
	}

	// Step C.5: ignore check for files absent from both HEAD and index.
	if !inHead && !inIndex {
		ignored, ok := fileDiffCheckIgnored(ctx, repo.realToplevel, rel)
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

	patch, added, removed, truncated, err := buildUnifiedDiff(ctx, oldHeader, newHeader, headBytes, worktreeBytes, fileDiffPatchMax)
	if err != nil {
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
	out, code, err := fileDiffGit(ctx, dir, 64<<10, "rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir", "--is-inside-work-tree")
	if err != nil || code != 0 {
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

// fileDiffAnchorRoot finds the ancestor directory of logicalP that corresponds
// to realToplevel without accepting a symlinked directory as the worktree root.
// This permits outer OS/home symlink aliases (e.g. /var -> /private/var) while
// blocking in-repo directory symlinks that jump into a sibling repository.
func fileDiffAnchorRoot(logicalP, realToplevel string) (string, bool) {
	if pathWithin(realToplevel, logicalP) && logicalP != realToplevel {
		return realToplevel, true
	}
	for cand := filepath.Dir(logicalP); cand != "" && cand != filepath.Dir(cand); cand = filepath.Dir(cand) {
		info, err := os.Lstat(cand)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(cand); err == nil && filepath.Clean(resolved) == realToplevel {
			return cand, true
		}
	}
	return "", false
}

// fileDiffInsideOuterNonOwnerRepo returns true if parentDir lies inside an
// outer Git worktree that does not own repo as a linked worktree.
func fileDiffInsideOuterNonOwnerRepo(ctx context.Context, repo fileDiffRepo, parentDir string) bool {
	if parentDir == "" || parentDir == repo.realToplevel {
		return false
	}
	outer, err := fileDiffDiscoverRepo(ctx, parentDir)
	if err != nil {
		return false
	}
	// Linked worktree exception: .git is a gitdir pointer under
	// <outerCommonDir>/worktrees/<name>, sharing the exact common dir.
	isLinkedWorktree := repo.realGitDir != repo.realCommonDir &&
		repo.realCommonDir == outer.realCommonDir &&
		pathWithin(filepath.Join(repo.realCommonDir, "worktrees"), repo.realGitDir)
	return !isLinkedWorktree
}

func fileDiffReadWorktreeFile(ctx context.Context, repo fileDiffRepo, relOS string, parts []string, priv *deliveryArtifacts, s *Server) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dirFd, err := unix.Open(repo.realToplevel, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() {
		if dirFd >= 0 {
			_ = unix.Close(dirFd)
		}
	}()

	for _, part := range parts[:len(parts)-1] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		nextFd, err := unix.Openat(dirFd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		_ = unix.Close(dirFd)
		dirFd = nextFd

		var st unix.Stat_t
		if err := unix.Fstatat(dirFd, ".git", &st, unix.AT_SYMLINK_NOFOLLOW); err == nil || !errors.Is(err, unix.ENOENT) {
			return nil, errFileDiffNotRepo
		}
	}

	leafName := parts[len(parts)-1]
	leafFd, err := unix.Openat(dirFd, leafName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	_ = unix.Close(dirFd)
	dirFd = -1

	canonicalPath := filepath.Join(repo.realToplevel, relOS)
	f := os.NewFile(uintptr(leafFd), canonicalPath)
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > fileDiffInputMax {
		return nil, errFileDiffNotRepo
	}

	if priv.privatePath(canonicalPath) || s.isWithinWorkbenchRouterDir(canonicalPath) {
		return nil, errFileDiffNotRepo
	}

	// Secondary worktree identity confirmation after anchored path resolution.
	confirmRepo, err := fileDiffDiscoverRepo(ctx, filepath.Dir(canonicalPath))
	if err != nil || confirmRepo.realToplevel != repo.realToplevel || confirmRepo.realGitDir != repo.realGitDir {
		return nil, errFileDiffNotRepo
	}

	return readFileBounded(ctx, f, fileDiffInputMax)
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

func fileDiffIsPartialClone(ctx context.Context, toplevel, commonDir string) bool {
	if _, code, err := fileDiffGit(ctx, toplevel, 4096, "config", "--get", "extensions.partialclone"); err != nil {
		if code != 1 {
			return true
		}
	} else if code == 0 {
		return true
	}
	if _, code, err := fileDiffGit(ctx, toplevel, 4096, "config", "--get-regexp", `^remote\..*\.promisor$`); err != nil {
		if code != 1 {
			return true
		}
	} else if code == 0 {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(commonDir, "objects", "pack"))
	if err == nil {
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".promisor") {
				return true
			}
		}
	}
	return false
}

type fileDiffAttrs struct {
	filter  string
	diff    string
	binary  string
	text    string
	eol     string
	ident   string
	wtEnc   string
}

func fileDiffCheckAttrs(ctx context.Context, toplevel, rel string) (fileDiffAttrs, error) {
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10,
		"--literal-pathspecs", "check-attr", "-z",
		"filter", "diff", "binary", "text", "eol", "ident", "working-tree-encoding",
		"--", rel,
	)
	if err != nil || code != 0 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	if len(out) == 0 || out[len(out)-1] != 0 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	fields := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(fields) != 7*3 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	vals := make(map[string]string, 7)
	for i := 0; i < len(fields); i += 3 {
		if fields[i] != rel {
			return fileDiffAttrs{}, errFileDiffNotRepo
		}
		vals[fields[i+1]] = fields[i+2]
	}
	if len(vals) != 7 {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	attrs := fileDiffAttrs{
		filter: vals["filter"],
		diff:   vals["diff"],
		binary: vals["binary"],
		text:   vals["text"],
		eol:    vals["eol"],
		ident:  vals["ident"],
		wtEnc:  vals["working-tree-encoding"],
	}
	if attrs.filter != "unspecified" && attrs.filter != "unset" {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	if attrs.binary == "set" || attrs.diff == "unset" {
		return fileDiffAttrs{}, errFileDiffBinary
	}
	if attrs.ident == "set" || (attrs.wtEnc != "unspecified" && attrs.wtEnc != "unset") {
		return fileDiffAttrs{}, errFileDiffNotRepo
	}
	return attrs, nil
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

func fileDiffGetConfig(ctx context.Context, toplevel, key string) (val string, present bool, ok bool) {
	out, code, err := fileDiffGit(ctx, toplevel, 4096, "config", "--get", key)
	if err == nil && code == 0 {
		return strings.TrimRight(string(out), "\r\n"), true, true
	}
	if code == 1 && len(out) == 0 {
		return "", false, true
	}
	return "", false, false
}

func fileDiffCheckEOLPolicy(ctx context.Context, toplevel string, attrs fileDiffAttrs) (fileDiffEOLPolicy, error) {
	// Validate attribute values strictly (fail-closed on unknown tokens).
	switch attrs.text {
	case "unspecified", "unset", "set", "auto":
	default:
		return fileDiffEOLPolicy{}, errFileDiffNotRepo
	}
	switch attrs.eol {
	case "unspecified", "unset", "lf", "crlf":
	default:
		return fileDiffEOLPolicy{}, errFileDiffNotRepo
	}

	autoRaw, autoPresent, ok := fileDiffGetConfig(ctx, toplevel, "core.autocrlf")
	if !ok {
		return fileDiffEOLPolicy{}, errFileDiffNotRepo
	}
	var autocrlfTrue, autocrlfInput bool
	if autoPresent {
		if strings.EqualFold(strings.TrimSpace(autoRaw), "input") {
			autocrlfInput = true
		} else if b, valid := parseGitBoolVal(autoRaw); valid {
			autocrlfTrue = b
		} else {
			return fileDiffEOLPolicy{}, errFileDiffNotRepo
		}
	}

	eolRaw, eolPresent, ok := fileDiffGetConfig(ctx, toplevel, "core.eol")
	if !ok {
		return fileDiffEOLPolicy{}, errFileDiffNotRepo
	}
	coreEOL := ""
	if eolPresent {
		coreEOL = strings.ToLower(strings.TrimSpace(eolRaw))
		switch coreEOL {
		case "", "native", "lf", "crlf":
		default:
			return fileDiffEOLPolicy{}, errFileDiffNotRepo
		}
	}

	// Explicit CRLF checkout rules: always skip in v1.
	if attrs.eol == "crlf" ||
		(autocrlfTrue && attrs.text != "unset") ||
		(coreEOL == "crlf" && (attrs.text == "set" || attrs.text == "auto")) {
		return fileDiffEOLPolicy{skipAlways: true}, nil
	}

	// Check-in normalization (CRLF -> LF): safe when neither side has CR,
	// fail-closed when either side contains CR.
	if attrs.eol == "lf" ||
		attrs.text == "set" ||
		attrs.text == "auto" ||
		(attrs.text == "unspecified" && autocrlfInput) {
		return fileDiffEOLPolicy{skipIfCR: true}, nil
	}

	return fileDiffEOLPolicy{}, nil
}

// fileDiffResolveHead distinguishes a valid commit HEAD from a genuine unborn
// HEAD (fresh git init with zero commits). Any unexpected git error fails closed.
func fileDiffResolveHead(ctx context.Context, toplevel string) (hasHead bool, ok bool) {
	out, code, err := fileDiffGit(ctx, toplevel, 4096, "rev-parse", "--verify", "-q", "HEAD")
	if err == nil && code == 0 && strings.TrimSpace(string(out)) != "" {
		return true, true
	}
	if code != 1 {
		return false, false
	}
	symOut, symCode, symErr := fileDiffGit(ctx, toplevel, 4096, "symbolic-ref", "-q", "HEAD")
	if symErr != nil || symCode != 0 {
		return false, false
	}
	ref := strings.TrimSpace(string(symOut))
	if ref == "" {
		return false, false
	}
	// Confirm the symbolic ref target genuinely does not exist yet (unborn).
	_, refCode, _ := fileDiffGit(ctx, toplevel, 4096, "show-ref", "--verify", "-q", ref)
	if refCode == 1 {
		return false, true
	}
	return false, false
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

func fileDiffCheckIndex(ctx context.Context, toplevel, rel string, ancestors []string) (inIndex bool, ok bool) {
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, "--literal-pathspecs", "ls-files", "--stage", "-z", "--", rel)
	if err != nil || code != 0 {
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

	// Check ancestor gitlinks / unmerged D/F entries in the index without
	// enumerating tracked files inside ancestor directories.
	if len(ancestors) > 0 {
		unmergedArgs := append([]string{"--literal-pathspecs", "ls-files", "--unmerged", "-z", "--"}, ancestors...)
		uOut, uCode, uErr := fileDiffGit(ctx, toplevel, 64<<10, unmergedArgs...)
		if uErr != nil || uCode != 0 {
			return false, false
		}
		if len(uOut) > 0 {
			ancSet := make(map[string]struct{}, len(ancestors))
			for _, anc := range ancestors {
				ancSet[anc] = struct{}{}
			}
			for _, rec := range strings.Split(strings.TrimSuffix(string(uOut), "\x00"), "\x00") {
				if rec == "" {
					continue
				}
				_, pathPart, found := strings.Cut(rec, "\t")
				if !found {
					return false, false
				}
				if _, hit := ancSet[pathPart]; hit {
					return false, false
				}
			}
		}
		if !inIndex {
			for _, anc := range ancestors {
				_, c, e := fileDiffGit(ctx, toplevel, 4096, "rev-parse", "--verify", "-q", ":0:"+anc)
				if e == nil && c == 0 {
					// Exact ancestor path exists as an index entry (e.g. 160000 gitlink).
					return false, false
				}
				if c != 1 {
					return false, false
				}
			}
		}
	}
	return inIndex, true
}

func fileDiffCheckHeadTree(ctx context.Context, toplevel, rel string, ancestors []string) (inHead bool, oid string, ok bool) {
	args := make([]string, 0, 5+len(ancestors)+1)
	args = append(args, "--literal-pathspecs", "ls-tree", "-z", "HEAD", "--")
	args = append(args, ancestors...)
	args = append(args, rel)
	out, code, err := fileDiffGit(ctx, toplevel, 64<<10, args...)
	if err != nil || code != 0 {
		return false, "", false
	}
	if len(out) == 0 {
		return false, "", true
	}
	if out[len(out)-1] != 0 {
		return false, "", false
	}
	ancSet := make(map[string]struct{}, len(ancestors))
	for _, anc := range ancestors {
		ancSet[anc] = struct{}{}
	}
	records := strings.Split(string(out[:len(out)-1]), "\x00")
	matched := 0
	for _, rec := range records {
		meta, pathPart, found := strings.Cut(rec, "\t")
		if !found {
			return false, "", false
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return false, "", false
		}
		mode, objType, objOID := fields[0], fields[1], fields[2]
		if _, isAnc := ancSet[pathPart]; isAnc {
			if mode == "160000" {
				return false, "", false
			}
			continue
		}
		if pathPart != rel {
			continue
		}
		matched++
		if matched > 1 {
			return false, "", false
		}
		if objType != "blob" || (mode != "100644" && mode != "100755") {
			return false, "", false
		}
		oid = objOID
	}
	return matched == 1, oid, true
}

func fileDiffCheckIgnored(ctx context.Context, toplevel, rel string) (ignored bool, ok bool) {
	// Do NOT pass --literal-pathspecs to check-ignore (causes exit 128).
	// Prefix with "./" via NUL-delimited stdin so names starting with ":" or "-"
	// are always interpreted literally.
	stdin := "./" + rel + "\x00"
	_, code, err := fileDiffGitWithStdin(ctx, toplevel, strings.NewReader(stdin), 4096, "check-ignore", "-q", "--stdin", "-z")
	if err == nil && code == 0 {
		return true, true
	}
	if code == 1 {
		return false, true
	}
	return false, false
}

func fileDiffReadHeadBlob(ctx context.Context, toplevel, oid string) ([]byte, error) {
	if oid == "" {
		return nil, errFileDiffNotRepo
	}
	sizeOut, code, err := fileDiffGit(ctx, toplevel, 1024, "cat-file", "-s", oid)
	if err != nil || code != 0 {
		return nil, errFileDiffNotRepo
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil || size < 0 || size > fileDiffInputMax {
		return nil, errFileDiffNotRepo
	}
	blob, code, err := fileDiffGit(ctx, toplevel, fileDiffInputMax+1, "cat-file", "blob", oid)
	if err != nil || code != 0 || len(blob) > fileDiffInputMax {
		return nil, errFileDiffNotRepo
	}
	return blob, nil
}

func fileDiffGitEnv() []string {
	base := worktreeGitEnv()
	env := make([]string, 0, len(base)+4)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch {
		case k == "GIT_OBJECT_DIRECTORY",
			k == "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			k == "GIT_REPLACE_REFS",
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
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_PAGER=cat",
	)
}

func fileDiffGit(ctx context.Context, dir string, limit int, args ...string) ([]byte, int, error) {
	return fileDiffGitWithStdin(ctx, dir, nil, limit, args...)
}

func fileDiffGitWithStdin(ctx context.Context, dir string, stdin io.Reader, limit int, args ...string) ([]byte, int, error) {
	prefix := []string{
		"--no-optional-locks",
		"--no-pager",
		"-c", "core.fsmonitor=false",
		"-c", "core.quotepath=false",
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "protocol.allow=never",
	}
	fullArgs := make([]string, 0, len(prefix)+len(args))
	fullArgs = append(fullArgs, prefix...)
	fullArgs = append(fullArgs, args...)
	return fileDiffGitRaw(ctx, dir, stdin, limit, fullArgs...)
}

type fileDiffLimitedWriter struct {
	dst       *bytes.Buffer
	remaining int
	truncated bool
}

func (w *fileDiffLimitedWriter) Write(p []byte) (int, error) {
	if len(p) <= w.remaining {
		w.remaining -= len(p)
		return w.dst.Write(p)
	}
	if w.remaining > 0 {
		_, _ = w.dst.Write(p[:w.remaining])
		w.remaining = 0
	}
	w.truncated = true
	return 0, errFileDiffOutputLimit
}

func fileDiffGitRaw(ctx context.Context, dir string, stdin io.Reader, limit int, args ...string) ([]byte, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, -1, err
	}
	if limit <= 0 {
		limit = fileDiffGitOutMax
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
	writer := &fileDiffLimitedWriter{dst: &stdout, remaining: limit}
	cmd.Stdout = writer
	cmd.Stderr = io.Discard

	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, -1, ctx.Err()
	}
	if writer.truncated {
		return nil, -1, errFileDiffOutputLimit
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return stdout.Bytes(), ee.ExitCode(), err
		}
		return nil, -1, err
	}
	return stdout.Bytes(), 0, nil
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
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			lines = append(lines, splitLine{text: string(b[start:i])})
			if len(lines) > fileDiffMaxLines {
				return nil, errFileDiffBudget
			}
			start = i + 1
		}
	}
	if start < len(b) {
		lines = append(lines, splitLine{text: string(b[start:]), noNL: true})
		if len(lines) > fileDiffMaxLines {
			return nil, errFileDiffBudget
		}
	}
	return lines, nil
}

func linesEqual(a, b splitLine) bool {
	return a.text == b.text && a.noNL == b.noNL
}

func computeMyersOps(ctx context.Context, a, b []splitLine) ([]diffOp, error) {
	return computeMyersOpsWithLimits(ctx, a, b, fileDiffMaxFrontierSteps, fileDiffMaxTraceInts)
}

func computeMyersOpsWithLimits(ctx context.Context, a, b []splitLine, maxSteps, maxTraceInts int) ([]diffOp, error) {
	// Trim common prefix and suffix first to minimize DP work on real edits.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && linesEqual(a[prefix], b[prefix]) {
		prefix++
		if prefix&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	aEnd, bEnd := len(a), len(b)
	for aEnd > prefix && bEnd > prefix && linesEqual(a[aEnd-1], b[bEnd-1]) {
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
	case n == 0:
		for j := 0; j < m; j++ {
			if j&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			ops = append(ops, diffOp{kind: diffInsert, text: midB[j].text, noNL: midB[j].noNL})
		}
	case m == 0:
		for i := 0; i < n; i++ {
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			ops = append(ops, diffOp{kind: diffDelete, text: midA[i].text, noNL: midA[i].noNL})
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
			steps++
			if steps > maxSteps {
				return nil, errFileDiffBudget
			}
			if steps&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && linesEqual(a[x], b[y]) {
				x++
				y++
				steps++
				if steps > maxSteps {
					return nil, errFileDiffBudget
				}
				if steps&1023 == 0 {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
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
			steps++
			if steps > maxSteps {
				return nil, errFileDiffBudget
			}
			if steps&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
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
		steps++
		if steps > maxSteps {
			return nil, errFileDiffBudget
		}
		if steps&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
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
		oc, nc := 0, 0
		for _, op := range ops[sp.start:sp.end] {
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

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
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
		return truncateUTF8(fileHdr, patchMax), added, removed, true, nil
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
			out.WriteString(truncateUTF8(hunkText, avail))
		}
		break
	}
	return out.String(), added, removed, truncated, nil
}
