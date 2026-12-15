package duomu

import (
	"cmp"
	"path/filepath"
	"strings"
)

type recoveryWorkerTarget struct {
	name     string
	machine  string
	paneID   string
	wsID     string
	wantKind string
	session  string
	cwd      string
	home     string
	realHome string
}

type recoveryCandidate struct {
	paneID string
	wsID   string
	agent  *Agent
	pane   *Pane
}

type recoveryMatch struct {
	paneID         string
	wsID           string
	agent          *Agent
	pane           *Pane
	fromLabel      bool
	requireWS      string
	requireName    string
	requireSession string
	conflictReason string
	emptyWS        string
}

func newRecoveryMatch(c recoveryCandidate, w recoveryWorkerTarget, fromLabel, fromName bool) recoveryMatch {
	m := recoveryMatch{
		paneID:         c.paneID,
		wsID:           c.wsID,
		agent:          c.agent,
		pane:           c.pane,
		fromLabel:      fromLabel,
		requireWS:      cmp.Or(w.wsID, c.wsID),
		requireSession: cmp.Or(w.session, c.observedSession()),
	}
	if (fromName || c.observedName() == w.name) && w.name != "" {
		m.requireName = w.name
	}
	return m
}

type recoverySnapshot struct {
	wss                 []Workspace
	agentByPane         map[string]Agent
	agentsByWS          map[string][]Agent
	agentsByNameMachine map[string][]Agent
	paneByID            map[string]Pane
	panesByWS           map[string][]Pane
}

func buildRecoverySnapshot(wss []Workspace, panes []Pane, agents []Agent) recoverySnapshot {
	snap := recoverySnapshot{
		wss:                 wss,
		agentByPane:         make(map[string]Agent, len(agents)),
		agentsByWS:          make(map[string][]Agent, len(agents)),
		agentsByNameMachine: make(map[string][]Agent, len(agents)),
		paneByID:            make(map[string]Pane, len(panes)),
		panesByWS:           make(map[string][]Pane, len(panes)),
	}
	for _, a := range agents {
		if a.PaneID != "" {
			snap.agentByPane[a.PaneID] = a
		}
		if a.WorkspaceID != "" {
			snap.agentsByWS[a.WorkspaceID] = append(snap.agentsByWS[a.WorkspaceID], a)
		}
		if a.Name != nil && *a.Name != "" {
			key := *a.Name + "\x00" + machineOf(a.PaneID)
			snap.agentsByNameMachine[key] = append(snap.agentsByNameMachine[key], a)
		}
	}
	for _, p := range panes {
		if p.ID != "" {
			snap.paneByID[p.ID] = p
		}
		if p.WorkspaceID != "" {
			snap.panesByWS[p.WorkspaceID] = append(snap.panesByWS[p.WorkspaceID], p)
		}
	}
	return snap
}

func (c recoveryCandidate) observedKind() string {
	if c.agent != nil {
		if k := deref(c.agent.Agent); k != "" {
			return k
		}
	}
	if c.pane != nil {
		return deref(c.pane.Agent)
	}
	return ""
}

func (c recoveryCandidate) observedCwd() string {
	if c.agent != nil {
		if cwd := deref(c.agent.Cwd); cwd != "" {
			return cwd
		}
	}
	if c.pane != nil {
		return deref(c.pane.Cwd)
	}
	return ""
}

func (c recoveryCandidate) observedName() string {
	if c.agent != nil {
		return deref(c.agent.Name)
	}
	return ""
}

func (c recoveryCandidate) observedSession() string {
	if c.agent != nil {
		return workerAgentSession(*c.agent)
	}
	return ""
}

// resolveRealHome returns the symlink-resolved absolute path of home. It
// returns "" when home is empty or cannot be resolved, so older nodes and
// unresolvable homes keep the exact logical-path comparison.
func resolveRealHome(home string) string {
	home = strings.TrimSpace(home)
	if home == "" {
		return ""
	}
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		return ""
	}
	return filepath.Clean(real)
}

// foldRealHome maps a physical path under realHome back onto the logical home
// alias, e.g. /data00/home/u/x -> /home/u/x when home=/home/u and
// realHome=/data00/home/u. The prefix match is path-boundary aware so a
// sibling such as /data00/home/u2 stays a distinct directory.
func foldRealHome(home, realHome, dir string) string {
	if home == "" || realHome == "" || home == realHome || dir == "" {
		return dir
	}
	if dir == realHome {
		return home
	}
	if strings.HasPrefix(dir, realHome+string(filepath.Separator)) {
		return filepath.Join(home, strings.TrimPrefix(dir, realHome))
	}
	return dir
}

func normalizeRecoveryCwd(home, realHome, dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if home != "" {
		dir = expandTilde(dir, home)
	}
	dir = filepath.Clean(dir)
	return foldRealHome(home, realHome, dir)
}

func recoveryCwdComparable(home, realHome, a, b string) (string, string, bool) {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return "", "", false
	}
	if home == "" && (strings.HasPrefix(a, "~") != strings.HasPrefix(b, "~")) {
		return "", "", false
	}
	return normalizeRecoveryCwd(home, realHome, a), normalizeRecoveryCwd(home, realHome, b), true
}

func checkRecoveryCandidate(c recoveryCandidate, w recoveryWorkerTarget, claimedPane, claimedWS map[string]string) (valid bool, conflict bool) {
	if c.paneID == "" || machineOf(c.paneID) != w.machine {
		return false, true
	}
	if c.wsID != "" && machineOf(c.wsID) != w.machine {
		return false, true
	}
	if owner := claimedPane[c.paneID]; owner != "" && owner != w.name {
		return false, true
	}
	if c.wsID != "" {
		if owner := claimedWS[c.wsID]; owner != "" && owner != w.name {
			return false, true
		}
	}
	// Cross-check agent and pane observations for internal consistency so a pane
	// replaced between agent.list and pane.list is never trusted on stale fields.
	if c.agent != nil && c.pane != nil {
		if c.agent.WorkspaceID != "" && c.pane.WorkspaceID != "" && c.agent.WorkspaceID != c.pane.WorkspaceID {
			return false, true
		}
		agKind, paneKind := deref(c.agent.Agent), deref(c.pane.Agent)
		if (agKind != "" && paneKind != "" && agKind != paneKind) || (agKind != "" && paneKind == "") {
			return false, true
		}
		if ca, cb, ok := recoveryCwdComparable(w.home, w.realHome, deref(c.agent.Cwd), deref(c.pane.Cwd)); ok && ca != cb {
			return false, true
		}
	}
	if w.wsID != "" {
		if c.wsID != "" && c.wsID != w.wsID {
			return false, true
		}
		if c.agent != nil && c.agent.WorkspaceID != "" && c.agent.WorkspaceID != w.wsID {
			return false, true
		}
		if c.pane != nil && c.pane.WorkspaceID != "" && c.pane.WorkspaceID != w.wsID {
			return false, true
		}
	}
	if name := c.observedName(); name != "" && name != w.name {
		return false, true
	}
	if w.wantKind != "" {
		if c.agent != nil {
			if k := deref(c.agent.Agent); k != "" && k != w.wantKind {
				return false, true
			}
		}
		if c.pane != nil {
			if k := deref(c.pane.Agent); k != "" && k != w.wantKind {
				return false, true
			}
		}
	}
	if w.session != "" {
		if sid := c.observedSession(); sid != "" && sid != w.session {
			return false, true
		}
	}
	if c.agent != nil {
		if ca, cb, ok := recoveryCwdComparable(w.home, w.realHome, w.cwd, deref(c.agent.Cwd)); ok && ca != cb {
			return false, true
		}
	}
	if c.pane != nil {
		if ca, cb, ok := recoveryCwdComparable(w.home, w.realHome, w.cwd, deref(c.pane.Cwd)); ok && ca != cb {
			return false, true
		}
	}
	return true, false
}

func hasPositiveOwnership(c recoveryCandidate, w recoveryWorkerTarget) bool {
	if c.observedName() == w.name && w.name != "" {
		return true
	}
	if w.session != "" && c.observedSession() == w.session {
		return true
	}
	if ca, cb, ok := recoveryCwdComparable(w.home, w.realHome, w.cwd, c.observedCwd()); ok && ca == cb {
		return true
	}
	return false
}

// hasLabelOwnershipEvidence requires concrete launch-attribution proof before
// an unbound worker (no persisted PaneID/WorkspaceID) may claim a pane by
// workspace label alone: matching kind without name, session, or cwd evidence
// is insufficient.
func hasLabelOwnershipEvidence(c recoveryCandidate, w recoveryWorkerTarget) bool {
	obsKind := c.observedKind()
	if w.wantKind != "" && obsKind != "" && obsKind != w.wantKind {
		return false
	}
	if w.session != "" {
		if sid := c.observedSession(); sid == "" || sid != w.session {
			return false
		}
	}
	if c.observedName() == w.name && w.name != "" {
		return w.wantKind == "" || obsKind == w.wantKind
	}
	if w.session != "" && c.observedSession() == w.session {
		return w.wantKind == "" || obsKind == w.wantKind
	}
	if ca, cb, ok := recoveryCwdComparable(w.home, w.realHome, w.cwd, c.observedCwd()); ok && ca == cb {
		return obsKind == "" || w.wantKind == "" || obsKind == w.wantKind
	}
	return false
}

func (snap recoverySnapshot) candidatesInWorkspace(wsID string) []recoveryCandidate {
	seen := map[string]bool{}
	var out []recoveryCandidate
	for _, p := range snap.panesByWS[wsID] {
		if p.ID == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		cp := p
		c := recoveryCandidate{paneID: p.ID, wsID: wsID, pane: &cp}
		if ag, ok := snap.agentByPane[p.ID]; ok {
			acp := ag
			c.agent = &acp
		}
		out = append(out, c)
	}
	for _, ag := range snap.agentsByWS[wsID] {
		if ag.PaneID == "" || seen[ag.PaneID] {
			continue
		}
		seen[ag.PaneID] = true
		acp := ag
		c := recoveryCandidate{paneID: ag.PaneID, wsID: wsID, agent: &acp}
		if p, ok := snap.paneByID[ag.PaneID]; ok {
			cp := p
			c.pane = &cp
		}
		out = append(out, c)
	}
	return out
}

func matchStartingWorker(snap recoverySnapshot, w recoveryWorkerTarget, claimedPane, claimedWS map[string]string) recoveryMatch {
	// 1. Direct PaneID lookup.
	if w.paneID != "" {
		ag, hasAg := snap.agentByPane[w.paneID]
		p, hasP := snap.paneByID[w.paneID]
		if hasAg || hasP {
			c := recoveryCandidate{paneID: w.paneID}
			if hasAg {
				acp := ag
				c.agent = &acp
				c.wsID = ag.WorkspaceID
			}
			if hasP {
				cp := p
				c.pane = &cp
				c.wsID = cmp.Or(c.wsID, p.WorkspaceID)
			}
			c.wsID = cmp.Or(c.wsID, w.wsID)
			ok, conflict := checkRecoveryCandidate(c, w, claimedPane, claimedWS)
			if !ok || conflict {
				return recoveryMatch{conflictReason: "worker pane was taken over by another session across hub restart"}
			}
			return newRecoveryMatch(c, w, false, false)
		}
	}

	// 2. Direct WorkspaceID lookup.
	var emptyMatchedWS string
	if w.wsID != "" {
		cands := snap.candidatesInWorkspace(w.wsID)
		var valid []recoveryCandidate
		anyConflict := false
		for _, c := range cands {
			ok, conflict := checkRecoveryCandidate(c, w, claimedPane, claimedWS)
			if ok {
				valid = append(valid, c)
			} else if conflict {
				anyConflict = true
			}
		}
		switch len(valid) {
		case 1:
			if anyConflict && !hasPositiveOwnership(valid[0], w) {
				return recoveryMatch{conflictReason: "worker workspace is occupied by another session across hub restart"}
			}
			return newRecoveryMatch(valid[0], w, false, false)
		default:
			if len(valid) > 1 {
				rootPane := joinRootPane(w.wsID)
				var strong []recoveryCandidate
				for _, c := range valid {
					if c.observedName() == w.name || (w.wantKind != "" && c.observedKind() == w.wantKind && hasPositiveOwnership(c, w)) {
						strong = append(strong, c)
					}
				}
				if len(strong) == 1 && strong[0].paneID == rootPane {
					return newRecoveryMatch(strong[0], w, false, false)
				}
				return recoveryMatch{conflictReason: "worker workspace has multiple candidate panes across hub restart"}
			}
			if anyConflict {
				return recoveryMatch{conflictReason: "worker workspace is occupied by another session across hub restart"}
			}
			if len(cands) == 0 {
				for _, ws := range snap.wss {
					if ws.ID == w.wsID && machineOf(ws.ID) == w.machine {
						emptyMatchedWS = w.wsID
						break
					}
				}
			}
		}
	}

	// 3. Fallback workspace lookup by label + machine (only when no bound IDs exist).
	labelConflict := false
	if w.paneID == "" && w.wsID == "" && w.name != routerName {
		var labelMatches []recoveryCandidate
		var emptyWSs []string
		ambiguous := false
		anyConflict := false
		for _, ws := range snap.wss {
			if ws.ID == "" || ws.Label != w.name || machineOf(ws.ID) != w.machine {
				continue
			}
			if owner := claimedWS[ws.ID]; owner != "" && owner != w.name {
				continue
			}
			cands := snap.candidatesInWorkspace(ws.ID)
			if len(cands) == 0 {
				emptyWSs = append(emptyWSs, ws.ID)
				continue
			}
			wsConflict := false
			var valid []recoveryCandidate
			for _, c := range cands {
				ok, conflict := checkRecoveryCandidate(c, w, claimedPane, claimedWS)
				if conflict || !ok {
					wsConflict = true
					anyConflict = true
					break
				}
				valid = append(valid, c)
			}
			if wsConflict {
				continue
			}
			if len(valid) > 1 {
				ambiguous = true
				continue
			}
			if len(valid) == 1 && hasLabelOwnershipEvidence(valid[0], w) {
				labelMatches = append(labelMatches, valid[0])
			}
		}
		if len(labelMatches) == 1 && !ambiguous {
			return newRecoveryMatch(labelMatches[0], w, true, false)
		}
		if len(labelMatches) > 1 || ambiguous {
			return recoveryMatch{conflictReason: "multiple candidate workspaces matched worker label across hub restart"}
		}
		if len(emptyWSs) == 1 && !anyConflict {
			emptyMatchedWS = emptyWSs[0]
		}
		labelConflict = anyConflict
	}

	// 4. Fallback live agent lookup by exact name + machine.
	var nameMatches []recoveryCandidate
	for _, ag := range snap.agentsByNameMachine[w.name+"\x00"+w.machine] {
		if ag.PaneID == "" {
			continue
		}
		acp := ag
		c := recoveryCandidate{paneID: ag.PaneID, wsID: cmp.Or(ag.WorkspaceID, w.wsID), agent: &acp}
		if p, ok := snap.paneByID[ag.PaneID]; ok {
			cp := p
			c.pane = &cp
			c.wsID = cmp.Or(c.wsID, p.WorkspaceID)
		}
		ok, conflict := checkRecoveryCandidate(c, w, claimedPane, claimedWS)
		if !ok || conflict {
			continue
		}
		if w.wantKind != "" && c.observedKind() != w.wantKind {
			continue
		}
		nameMatches = append(nameMatches, c)
	}
	if len(nameMatches) == 1 {
		return newRecoveryMatch(nameMatches[0], w, false, true)
	}
	if len(nameMatches) > 1 {
		return recoveryMatch{conflictReason: "multiple live agents matched worker name across hub restart"}
	}
	if labelConflict {
		return recoveryMatch{conflictReason: "worker workspace is occupied by another session across hub restart"}
	}
	return recoveryMatch{emptyWS: emptyMatchedWS}
}
