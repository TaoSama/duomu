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

type machinePathSnapshot struct {
	machine  string
	home     string
	realHome string
}

func (h *Herdr) pathSnapshot(machine string) machinePathSnapshot {
	snap := machinePathSnapshot{machine: machine}
	if h != nil {
		h.mu.RLock()
		snap.home, snap.realHome = h.machineHomesLocked(machine)
		h.mu.RUnlock()
	}
	return snap
}

func (s machinePathSnapshot) normalize(dir string) string {
	return normalizeMachinePath(s.machine, s.home, s.realHome, dir)
}

func (s machinePathSnapshot) same(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return s.normalize(a) == s.normalize(b)
}

func (h *Herdr) normalizePath(machine, dir string) string {
	return h.pathSnapshot(machine).normalize(dir)
}

func (h *Herdr) samePath(machine, a, b string) bool {
	return h.pathSnapshot(machine).same(a, b)
}

type locatedPane struct {
	pane   string
	rawCwd string
}

func putLocatedEntry(located map[agentLocation]string, entries *map[agentLocation][]locatedPane, loc agentLocation, pane, rawCwd string) {
	if pane == "" {
		return
	}
	if rawCwd == "" {
		rawCwd = loc.cwd
	}
	prev := located[loc]
	located[loc] = pane
	if entries == nil {
		return
	}
	if *entries == nil {
		*entries = map[agentLocation][]locatedPane{}
	}
	cur := (*entries)[loc]
	next := make([]locatedPane, 0, len(cur)+2)
	next = append(next, locatedPane{pane: pane, rawCwd: rawCwd})
	seen := map[string]bool{pane: true}
	if prev != "" && prev != pane {
		prevRaw := loc.cwd
		for _, e := range cur {
			if e.pane == prev && e.rawCwd != "" {
				prevRaw = e.rawCwd
				break
			}
		}
		next = append(next, locatedPane{pane: prev, rawCwd: prevRaw})
		seen[prev] = true
	}
	for _, e := range cur {
		if e.pane == "" || seen[e.pane] {
			continue
		}
		if e.rawCwd == "" {
			e.rawCwd = loc.cwd
		}
		next = append(next, e)
		seen[e.pane] = true
	}
	(*entries)[loc] = next
}

func (h *Herdr) locatedPaneLocked(loc agentLocation) string {
	if pane := h.located[loc]; pane != "" {
		return pane
	}
	if entries := h.locatedEntries[loc]; len(entries) > 0 {
		return entries[0].pane
	}
	return ""
}

func (h *Herdr) locatedListForKeyLocked(loc agentLocation) []locatedPane {
	cur := h.locatedEntries[loc]
	primary := h.located[loc]
	if primary == "" && len(cur) == 0 {
		return nil
	}
	out := make([]locatedPane, 0, len(cur)+1)
	seen := map[string]bool{}
	if primary != "" {
		raw := loc.cwd
		for _, e := range cur {
			if e.pane == primary && e.rawCwd != "" {
				raw = e.rawCwd
				break
			}
		}
		out = append(out, locatedPane{pane: primary, rawCwd: raw})
		seen[primary] = true
	}
	for _, e := range cur {
		if e.pane == "" || seen[e.pane] {
			continue
		}
		if e.rawCwd == "" {
			e.rawCwd = loc.cwd
		}
		out = append(out, e)
		seen[e.pane] = true
	}
	return out
}

func (h *Herdr) removeLocatedLocked(matchLoc func(agentLocation) bool, removePane func(string) bool) {
	if h == nil || (len(h.located) == 0 && len(h.locatedEntries) == 0) {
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
	for loc := range h.locatedEntries {
		if !seen[loc] && matchLoc(loc) {
			locs = append(locs, loc)
		}
	}
	for _, loc := range locs {
		list := h.locatedListForKeyLocked(loc)
		var keep []locatedPane
		for _, e := range list {
			if e.pane != "" && !removePane(e.pane) {
				keep = append(keep, e)
			}
		}
		if len(keep) == 0 {
			delete(h.located, loc)
			delete(h.locatedEntries, loc)
			continue
		}
		if h.located == nil {
			h.located = map[agentLocation]string{}
		}
		if h.locatedEntries == nil {
			h.locatedEntries = map[agentLocation][]locatedPane{}
		}
		h.located[loc] = keep[0].pane
		h.locatedEntries[loc] = keep
	}
}

// rekeyLocatedLocked rebuilds cached h.located / h.locatedEntries keys for
// machine from every live pane's preserved rawCwd using the machine's current
// (Home, RealHome) metadata, whether RealHome was added, changed, or cleared.
// Entries staying on the same key keep their existing registration rank; when
// distinct old keys merge onto a target key, entries already on the target key
// win and displaced live panes are retained in deterministic order.
func (h *Herdr) rekeyLocatedLocked(machine string) {
	if h == nil || (len(h.located) == 0 && len(h.locatedEntries) == 0) {
		return
	}
	seenLoc := map[agentLocation]bool{}
	var locs []agentLocation
	for loc := range h.located {
		if loc.machine == machine && loc.cwd != "" {
			seenLoc[loc] = true
			locs = append(locs, loc)
		}
	}
	for loc := range h.locatedEntries {
		if !seenLoc[loc] && loc.machine == machine && loc.cwd != "" {
			locs = append(locs, loc)
		}
	}
	if len(locs) == 0 {
		return
	}

	type rekeyItem struct {
		entry       locatedPane
		oldLoc      agentLocation
		sameKey     bool
		oldLocClean bool
		rank        int
	}
	grouped := map[agentLocation][]rekeyItem{}
	for _, loc := range locs {
		list := h.locatedListForKeyLocked(loc)
		delete(h.located, loc)
		delete(h.locatedEntries, loc)
		for rank, e := range list {
			raw := e.rawCwd
			if raw == "" {
				raw = loc.cwd
			}
			norm := h.normalizePathLocked(machine, raw)
			if norm == "" {
				norm = raw
			}
			newLoc := agentLocation{loc.name, machine, norm}
			grouped[newLoc] = append(grouped[newLoc], rekeyItem{
				entry:       locatedPane{pane: e.pane, rawCwd: raw},
				oldLoc:      loc,
				sameKey:     loc == newLoc,
				oldLocClean: cleanNonEmptyPath(loc.cwd) == norm,
				rank:        rank,
			})
		}
	}
	if len(grouped) == 0 {
		return
	}
	if h.located == nil {
		h.located = map[agentLocation]string{}
	}
	if h.locatedEntries == nil {
		h.locatedEntries = map[agentLocation][]locatedPane{}
	}
	for newLoc, items := range grouped {
		sort.Slice(items, func(i, j int) bool {
			if items[i].sameKey != items[j].sameKey {
				return items[i].sameKey
			}
			if items[i].oldLocClean != items[j].oldLocClean {
				return items[i].oldLocClean
			}
			if items[i].oldLoc.cwd != items[j].oldLoc.cwd {
				return items[i].oldLoc.cwd < items[j].oldLoc.cwd
			}
			if items[i].rank != items[j].rank {
				return items[i].rank < items[j].rank
			}
			if items[i].entry.rawCwd != items[j].entry.rawCwd {
				return items[i].entry.rawCwd < items[j].entry.rawCwd
			}
			return items[i].entry.pane < items[j].entry.pane
		})
		dedup := make([]locatedPane, 0, len(items))
		seenPane := map[string]bool{}
		for _, item := range items {
			if item.entry.pane == "" || seenPane[item.entry.pane] {
				continue
			}
			seenPane[item.entry.pane] = true
			dedup = append(dedup, item.entry)
		}
		if len(dedup) == 0 {
			continue
		}
		h.located[newLoc] = dedup[0].pane
		h.locatedEntries[newLoc] = dedup
	}
}

func (sp *Super) herdr() *Herdr {
	if sp == nil || sp.s == nil {
		return nil
	}
	return sp.s.herdr
}

func (sp *Super) machinePathSnapshot(machine string) machinePathSnapshot {
	return sp.herdr().pathSnapshot(machine)
}

func (sp *Super) normalizeMachinePath(machine, dir string) string {
	return sp.herdr().normalizePath(machine, dir)
}

func (sp *Super) sameMachinePath(machine, a, b string) bool {
	return sp.herdr().samePath(machine, a, b)
}
