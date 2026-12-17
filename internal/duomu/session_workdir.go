package duomu

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// An agent is often started in ~ or a repository root and then edits a
// checkout elsewhere: a worktree, or another repository. Its transcript says
// where it worked; the sidebar groups and badges the session by that checkout
// instead of the directory it was started in.

// sessionWorkDirTail bounds the first read of a transcript. Later reads only
// parse what was appended since.
const sessionWorkDirTail = 1 << 20

// workDir is the checkout a session last worked in.
type workDir struct {
	// Checkout: the root of the checkout, which carries the branch and PRs.
	Checkout string
	// Repo: the main worktree of its repository, which names the project. A
	// linked worktree shares its repository's project.
	Repo string
}

// Candidates are ranked: a path the agent wrote to, changed into or ran a
// command in says more than the session's own directory, which says more
// than a file it only read (another repository's docs, say).
const (
	workDirWrite = iota
	workDirContext
	workDirRead
	workDirTiers
)

type sessionWorkDirCache struct {
	mu      sync.Mutex
	files   map[string]workDirScan
	dirs    map[string]workDirLookup
	sidebar map[sidebarWorkDirKey]sidebarWorkDirSample
}

type sidebarWorkDirKey struct{ path, kind, launchDir string }

type sidebarWorkDirSample struct {
	shown, candidate workDir
	next             time.Time
}

const (
	sidebarWorkDirInterval = 20 * time.Second
	sidebarWorkDirConfirm  = 10 * time.Second
)

// Keep the project, checkout and branch together when a command briefly
// works in another repository. Other session fields retain their usual cadence.
func (s *Server) sidebarWorkDir(path, kind, launchDir string, now time.Time) workDir {
	if path == "" {
		return workDir{}
	}
	key := sidebarWorkDirKey{path, kind, launchDir}
	c := &s.sessionWorkDirs
	c.mu.Lock()
	sample := c.sidebar[key]
	c.mu.Unlock()
	if now.Before(sample.next) {
		return sample.shown
	}
	got := s.sessionWorkDir(path, kind)
	c.mu.Lock()
	defer c.mu.Unlock()
	sample = c.sidebar[key]
	if now.Before(sample.next) {
		return sample.shown
	}
	if sample.next.IsZero() {
		if got.Checkout == "" {
			return workDir{}
		}
		// Present the first known checkout without delaying discovery.
		sample.shown = got
	}
	if got == sample.candidate {
		sample.shown = got
	}
	sample.candidate = got
	delay := sidebarWorkDirInterval
	if got != sample.shown {
		delay = sidebarWorkDirConfirm
	}
	sample.next = now.Add(delay)
	cacheSessionGit(&c.sidebar, key, sample)
	return sample.shown
}

type workDirScan struct {
	size   int64
	mtime  time.Time
	offset int64 // end of the last complete line parsed
	found  [workDirTiers]workDir
	// defaultCwd: where a Codex command runs unless it says otherwise.
	defaultCwd string
}

type workDirLookup struct {
	dir   workDir
	until time.Time
}

// sessionWorkDir reads the transcript at path (of an agent kind) for the
// checkout it last worked in; empty when none is known, so callers keep the
// launch directory.
func (s *Server) sessionWorkDir(path, kind string) workDir {
	if path == "" || compressedCodex(path, kind) {
		return workDir{}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return workDir{}
	}
	c := &s.sessionWorkDirs
	c.mu.Lock()
	scan, ok := c.files[path]
	c.mu.Unlock()
	size := info.Size()
	if ok && scan.size == size && scan.mtime.Equal(info.ModTime()) {
		return scan.result()
	}
	// An appended transcript is read from where the last read stopped; a
	// rewritten or truncated one is read again. Only the last part of a long
	// stretch is read, and what was found before it still stands.
	if !ok || size < scan.size {
		scan = workDirScan{}
		if kind == "codex" {
			// The tail may hold no turn context; the session's start says
			// where its commands run by default.
			scan.defaultCwd = codexSessionCwd(path)
		}
	}
	start := max(scan.offset, size-sessionWorkDirTail-1)
	chunk, consumed, read := readCompleteLines(path, start, size)
	if !read {
		return scan.result()
	}
	cands := workDirCandidates{defaultCwd: scan.defaultCwd}
	for line := range bytes.SplitSeq(chunk, []byte{'\n'}) {
		cands.readLine(line, kind)
	}
	for tier, list := range cands.tiers {
		for i := len(list) - 1; i >= 0; i-- {
			if dir := s.workDirOf(list[i]); dir.Checkout != "" {
				scan.found[tier] = dir
				break
			}
		}
	}
	scan.offset, scan.defaultCwd = consumed, cands.defaultCwd
	scan.size, scan.mtime = size, info.ModTime()
	c.mu.Lock()
	cacheSessionGit(&c.files, path, scan)
	c.mu.Unlock()
	return scan.result()
}

func (w workDirScan) result() workDir {
	for _, dir := range w.found {
		if dir.Checkout != "" {
			return dir
		}
	}
	return workDir{}
}

// readCompleteLines returns the whole lines in [start, size) and where the
// last one ends. A start inside the file drops the line it cuts, unless the
// byte before it ends a line.
func readCompleteLines(path string, start, size int64) ([]byte, int64, bool) {
	if start >= size {
		return nil, start, true
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	defer f.Close()
	from := start
	if start > 0 {
		from = start - 1
	}
	buf := make([]byte, size-from)
	if _, err := f.ReadAt(buf, from); err != nil {
		return nil, 0, false
	}
	if start > 0 {
		if buf[0] == '\n' {
			buf = buf[1:]
		} else if _, rest, found := bytes.Cut(buf, []byte{'\n'}); found {
			buf = rest
		} else {
			return nil, start, true
		}
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, size - int64(len(buf)), true
	}
	return buf[:end], size - int64(len(buf)) + int64(end) + 1, true
}

// workDirOf finds the checkout enclosing a path from a transcript. Agent and
// Collie state directories, and the home directory itself, are no project.
func (s *Server) workDirOf(candidate string) workDir {
	path := filePath(unquoteArg(candidate))
	if strings.HasPrefix(path, "~/") && s.home != "" {
		path = filepath.Join(s.home, path[2:])
	}
	if !filepath.IsAbs(path) {
		return workDir{}
	}
	path = filepath.Clean(path)
	data := collieDir()
	if excludedWorkDir(path, s.home, data) {
		return workDir{}
	}
	dir := path
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		dir = filepath.Dir(path)
	}
	c := &s.sessionWorkDirs
	now := time.Now()
	c.mu.Lock()
	lookup, ok := c.dirs[dir]
	c.mu.Unlock()
	if ok && now.Before(lookup.until) {
		return lookup.dir
	}
	// Resolve symlinks first, including the existing part of the path of a
	// file not created yet, so a checkout is named by one path.
	resolved := firstNonEmpty(s.projectPath(dir), dir)
	home := firstNonEmpty(s.projectPath(s.home), s.home)
	data = firstNonEmpty(s.projectPath(data), data)
	var found workDir
	if !excludedWorkDir(resolved, home, data) {
		for d := resolved; d != home; d = filepath.Dir(d) {
			if info, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
				if info.IsDir() {
					found = workDir{Checkout: d, Repo: d}
					break
				}
				if info.Mode().IsRegular() {
					found = workDir{Checkout: d, Repo: firstNonEmpty(linkedWorktreeRepo(d), d)}
					break
				}
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	c.mu.Lock()
	cacheSessionGit(&c.dirs, dir, workDirLookup{found, now.Add(projectPathTTL)})
	c.mu.Unlock()
	return found
}

// linkedWorktreeRepo is the main worktree of the repository a linked
// worktree belongs to, from its .git file and the commondir Git keeps for it
// ("gitdir: <repo>/.git/worktrees/<name>", commondir "../.."). Empty for a
// submodule or a bare repository.
func linkedWorktreeRepo(checkout string) string {
	raw, err := os.ReadFile(filepath.Join(checkout, ".git"))
	if err != nil {
		return ""
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
	if !ok {
		return ""
	}
	gitDir = checkoutGitPath(checkout, strings.TrimSpace(gitDir))
	common, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	commonDir := checkoutGitPath(gitDir, strings.TrimSpace(string(common)))
	if filepath.Base(commonDir) != ".git" {
		return ""
	}
	return filepath.Dir(commonDir)
}

// checkoutGitPath makes a path Git printed relative to dir absolute.
func checkoutGitPath(dir, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

func excludedWorkDir(path, home, data string) bool {
	if path == home {
		return true
	}
	if home != "" {
		for _, name := range []string{".gemini", ".codex", ".claude", ".duomu", ".collie"} {
			if pathWithin(filepath.Join(home, name), path) {
				return true
			}
		}
	}
	return data != "" && pathWithin(data, path)
}
