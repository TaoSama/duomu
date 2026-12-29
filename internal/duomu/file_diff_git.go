package duomu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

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
