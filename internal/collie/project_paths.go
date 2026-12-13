package collie

import "path/filepath"

func (p Pane) workingDir() string {
	return firstNonEmpty(deref(p.ForegroundCwd), deref(p.Cwd))
}

// A snapshot of resolutions on the machine that owns the sessions. Empty
// values (including failed lookups) let callers use the original path.
type projectPaths map[string]string

func (paths projectPaths) resolve(dir string) string {
	if path, ok := paths[dir]; ok {
		return path
	}
	var path string
	if filepath.IsAbs(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
			path = real
		}
	}
	paths[dir] = path
	return path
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
		if e.Machine == machine && e.Cwd != "" && !seen[e.Cwd] {
			dirs = append(dirs, e.Cwd)
			seen[e.Cwd] = true
		}
	}
	return dirs
}

func externalProjectPaths(list []*External) []*External {
	paths := make(projectPaths)
	out := make([]*External, 0, len(list))
	for _, e := range list {
		if path := paths.resolve(firstNonEmpty(e.ProjectDir, e.Cwd)); path != "" {
			cp := *e
			cp.ProjectPath = path
			e = &cp
		}
		out = append(out, e)
	}
	return out
}
