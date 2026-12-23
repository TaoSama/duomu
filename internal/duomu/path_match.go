package duomu

import (
	"path/filepath"
	"strings"
)

func cleanNonEmptyPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// normalizeMachinePath canonicalizes dir for equality and containment matching
// on machine. Local paths resolve OS symlinks before folding realHome onto
// home; remote paths never touch the local filesystem and instead fold the
// node-reported realHome onto home.
func normalizeMachinePath(machine, home, realHome, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	home = cleanNonEmptyPath(home)
	realHome = cleanNonEmptyPath(realHome)
	if home != "" {
		dir = expandTilde(dir, home)
	}
	dir = filepath.Clean(dir)
	if machine == "" {
		dir = resolvedPath(dir)
	}
	return foldRealHome(home, realHome, dir)
}

func (h *Herdr) machineHomesLocked(machine string) (home, realHome string) {
	if h == nil {
		return "", ""
	}
	if machine == "" {
		if h.local != nil {
			return h.local.Home, h.local.RealHome
		}
		return "", ""
	}
	if m := h.remote[machine]; m != nil {
		return m.Home, m.RealHome
	}
	return "", ""
}

func (h *Herdr) normalizePathLocked(machine, dir string) string {
	home, realHome := h.machineHomesLocked(machine)
	return normalizeMachinePath(machine, home, realHome, dir)
}

func (h *Herdr) normalizePath(machine, dir string) string {
	var home, realHome string
	if h != nil {
		h.mu.RLock()
		home, realHome = h.machineHomesLocked(machine)
		h.mu.RUnlock()
	}
	return normalizeMachinePath(machine, home, realHome, dir)
}

func (h *Herdr) samePath(machine, a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if a == b {
		return true
	}
	return h.normalizePath(machine, a) == h.normalizePath(machine, b)
}

func (sp *Super) herdr() *Herdr {
	if sp == nil || sp.s == nil {
		return nil
	}
	return sp.s.herdr
}

func (sp *Super) normalizeMachinePath(machine, dir string) string {
	return sp.herdr().normalizePath(machine, dir)
}

func (sp *Super) sameMachinePath(machine, a, b string) bool {
	return sp.herdr().samePath(machine, a, b)
}
