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
	var home, realHome string
	if h != nil {
		h.mu.RLock()
		home, realHome = h.machineHomesLocked(machine)
		h.mu.RUnlock()
	}
	return normalizeMachinePath(machine, home, realHome, a) == normalizeMachinePath(machine, home, realHome, b)
}

func putLocatedEntry(located map[agentLocation]string, alts *map[agentLocation][]string, loc agentLocation, pane string) {
	if pane == "" {
		return
	}
	prev := located[loc]
	if prev == pane {
		return
	}
	located[loc] = pane
	if prev == "" {
		if alts != nil && *alts != nil {
			if cur := (*alts)[loc]; len(cur) > 0 {
				var next []string
				for _, p := range cur {
					if p != "" && p != pane {
						next = append(next, p)
					}
				}
				if len(next) == 0 {
					delete(*alts, loc)
				} else {
					(*alts)[loc] = next
				}
			}
		}
		return
	}
	if alts == nil {
		return
	}
	if *alts == nil {
		*alts = map[agentLocation][]string{}
	}
	next := []string{prev}
	for _, p := range (*alts)[loc] {
		if p != "" && p != pane && p != prev {
			next = append(next, p)
		}
	}
	(*alts)[loc] = next
}

func addLocatedFallback(located map[agentLocation]string, alts *map[agentLocation][]string, loc agentLocation, pane string) {
	if pane == "" {
		return
	}
	if cur := located[loc]; cur == "" {
		located[loc] = pane
		return
	} else if cur == pane {
		return
	}
	if alts == nil {
		return
	}
	if *alts == nil {
		*alts = map[agentLocation][]string{}
	}
	for _, p := range (*alts)[loc] {
		if p == pane {
			return
		}
	}
	(*alts)[loc] = append((*alts)[loc], pane)
}

func (h *Herdr) locatedPaneLocked(loc agentLocation) string {
	if pane := h.located[loc]; pane != "" {
		return pane
	}
	if alts := h.locatedAlts[loc]; len(alts) > 0 {
		return alts[0]
	}
	return ""
}

func (h *Herdr) removeLocatedLocked(matchLoc func(agentLocation) bool, removePane func(string) bool) {
	if h == nil || (len(h.located) == 0 && len(h.locatedAlts) == 0) {
		return
	}
	seen := map[agentLocation]bool{}
	var locs []agentLocation
	for loc := range h.located {
		if matchLoc(loc) {
			seen[loc] = true
			locs = append(locs, loc)
		}
	}
	for loc := range h.locatedAlts {
		if !seen[loc] && matchLoc(loc) {
			locs = append(locs, loc)
		}
	}
	for _, loc := range locs {
		var keep []string
		addKeep := func(p string) {
			if p == "" || removePane(p) {
				return
			}
			for _, existing := range keep {
				if existing == p {
					return
				}
			}
			keep = append(keep, p)
		}
		addKeep(h.located[loc])
		for _, p := range h.locatedAlts[loc] {
			addKeep(p)
		}
		if len(keep) == 0 {
			delete(h.located, loc)
			delete(h.locatedAlts, loc)
			continue
		}
		if h.located == nil {
			h.located = map[agentLocation]string{}
		}
		h.located[loc] = keep[0]
		if len(keep) > 1 {
			if h.locatedAlts == nil {
				h.locatedAlts = map[agentLocation][]string{}
			}
			h.locatedAlts[loc] = keep[1:]
		} else {
			delete(h.locatedAlts, loc)
		}
	}
}

// rekeyLocatedLocked re-normalizes cached h.located entries for machine after
// its Home/RealHome metadata changes (for example when a node reconnects).
// Already-canonical entries win on collision, remaining ties break
// deterministically by original cwd, and displaced live panes are retained in
// h.locatedAlts so deleting the winner exposes them.
func (h *Herdr) rekeyLocatedLocked(machine string) {
	if h == nil || (len(h.located) == 0 && len(h.locatedAlts) == 0) {
		return
	}
	type locatedMove struct {
		oldLoc agentLocation
		newLoc agentLocation
		panes  []string
	}
	seen := map[agentLocation]bool{}
	var moves []locatedMove
	collect := func(loc agentLocation) {
		if seen[loc] || loc.machine != machine || loc.cwd == "" {
			return
		}
		seen[loc] = true
		norm := h.normalizePathLocked(machine, loc.cwd)
		if norm == "" || norm == loc.cwd {
			return
		}
		var panes []string
		if p := h.located[loc]; p != "" {
			panes = append(panes, p)
		}
		for _, p := range h.locatedAlts[loc] {
			if p != "" {
				panes = append(panes, p)
			}
		}
		if len(panes) == 0 {
			return
		}
		moves = append(moves, locatedMove{
			oldLoc: loc,
			newLoc: agentLocation{loc.name, loc.machine, norm},
			panes:  panes,
		})
	}
	for loc := range h.located {
		collect(loc)
	}
	for loc := range h.locatedAlts {
		collect(loc)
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
	if h.located == nil {
		h.located = map[agentLocation]string{}
	}
	for _, mv := range moves {
		delete(h.located, mv.oldLoc)
		delete(h.locatedAlts, mv.oldLoc)
	}
	for _, mv := range moves {
		for _, pane := range mv.panes {
			addLocatedFallback(h.located, &h.locatedAlts, mv.newLoc, pane)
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
