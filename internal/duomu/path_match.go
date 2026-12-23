package duomu

import (
	"path/filepath"
	"sort"
)

func cleanNonEmptyPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// normalizeMachinePath canonicalizes dir for equality and containment matching
// on machine while preserving significant path bytes such as trailing spaces.
// Local paths resolve OS symlinks before folding realHome onto home; remote
// paths never touch the local filesystem and instead fold the node-reported
// realHome onto home.
func normalizeMachinePath(machine, home, realHome, dir string) string {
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
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return h.normalizePath(machine, a) == h.normalizePath(machine, b)
}

// rekeyLocatedLocked re-normalizes cached h.located entries for machine after
// its Home/RealHome metadata changes (for example when a node reconnects).
// Already-canonical entries win on collision, and remaining ties break
// deterministically by original cwd.
func (h *Herdr) rekeyLocatedLocked(machine string) {
	if h == nil || len(h.located) == 0 {
		return
	}
	type locatedMove struct {
		oldLoc agentLocation
		newLoc agentLocation
		pane   string
	}
	var moves []locatedMove
	for loc, pane := range h.located {
		if loc.machine != machine || loc.cwd == "" {
			continue
		}
		norm := h.normalizePathLocked(machine, loc.cwd)
		if norm == "" || norm == loc.cwd {
			continue
		}
		moves = append(moves, locatedMove{
			oldLoc: loc,
			newLoc: agentLocation{loc.name, loc.machine, norm},
			pane:   pane,
		})
	}
	if len(moves) == 0 {
		return
	}
	sort.Slice(moves, func(i, j int) bool {
		if moves[i].oldLoc.name != moves[j].oldLoc.name {
			return moves[i].oldLoc.name < moves[j].oldLoc.name
		}
		return moves[i].oldLoc.cwd < moves[j].oldLoc.cwd
	})
	for _, mv := range moves {
		delete(h.located, mv.oldLoc)
	}
	for _, mv := range moves {
		if _, exists := h.located[mv.newLoc]; !exists {
			h.located[mv.newLoc] = mv.pane
		}
	}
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
