package collie

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func (p Pane) workingDir() string {
	return firstNonEmpty(deref(p.ForegroundCwd), deref(p.Cwd))
}

// A snapshot of resolutions on the machine that owns the sessions. Empty
// values (including failed lookups) let callers use the original path.
type projectPaths map[string]string

const (
	projectPathTTL       = 30 * time.Second
	projectPathCacheSize = 512
)

type projectPathCache struct {
	mu      sync.Mutex
	paths   projectPaths
	expires time.Time
}

func (s *Server) projectPath(dir string) string {
	return s.projectPaths.resolve(dir, time.Now())
}

func (c *projectPathCache) resolve(dir string, now time.Time) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	c.mu.Lock()
	if !now.Before(c.expires) {
		c.paths = make(projectPaths)
		c.expires = now.Add(projectPathTTL)
	}
	expires := c.expires
	path, ok := c.paths[dir]
	c.mu.Unlock()
	if ok {
		return path
	}
	// Filesystem I/O stays outside the cache lock so a slow mount can
	// only hold up requests that need to resolve that path.
	path = resolveProjectPath(dir)
	c.mu.Lock()
	if c.expires == expires {
		if cached, ok := c.paths[dir]; ok {
			path = cached
		} else if len(c.paths) < projectPathCacheSize {
			c.paths[dir] = path
		}
	}
	c.mu.Unlock()
	return path
}

func resolveProjectPath(dir string) string {
	suffix := ""
	for parent := dir; ; parent = filepath.Dir(parent) {
		real, err := filepath.EvalSymlinks(parent)
		if err == nil {
			path := filepath.Join(real, suffix)
			if path != dir {
				return path
			}
			return ""
		}
		if !errors.Is(err, os.ErrNotExist) || parent == filepath.Dir(parent) {
			return ""
		}
		// A cleaned-up worktree can still be grouped by its existing
		// repository. Preserve the missing suffix for worktree detection.
		suffix = filepath.Join(filepath.Base(parent), suffix)
	}
}

func (paths projectPaths) changed() projectPaths {
	changed := make(projectPaths)
	for dir, path := range paths {
		if path != "" {
			changed[dir] = path
		}
	}
	return changed
}

func cachedProjectPaths(machine string) projectPaths {
	titles.Lock()
	defer titles.Unlock()
	if c := titles.by[machine]; c != nil {
		return c.projectPaths
	}
	return nil
}

func (s *Server) endedProjectDirsOn(machine string) []string {
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	seen := make(map[string]bool)
	var dirs []string
	for _, e := range history.list {
		if e.Machine != machine {
			continue
		}
		for _, dir := range []string{e.Cwd, e.WorkDir} {
			if dir != "" && !seen[dir] {
				dirs = append(dirs, dir)
				seen[dir] = true
			}
		}
	}
	return dirs
}
