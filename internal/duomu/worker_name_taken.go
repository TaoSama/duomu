package duomu

import (
	"context"
	"log"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// nameTakenCandidate is one parsed entry from herdr's `agent_name_taken`
// error message (e.g. "foo is already used; candidates: terminal_id=... pane_id=...").
type nameTakenCandidate struct {
	TerminalID  string `json:"terminal_id,omitempty"`
	PaneID      string `json:"pane_id,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	TabID       string `json:"tab_id,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	Status      string `json:"status,omitempty"`
}

// startAgentAnchor carries a worker's prior pane/workspace/session anchor into
// launch so `agent_name_taken` can distinguish a still-alive original pane
// (safe to re-bind) from a dead binding or an unrelated live agent.
type startAgentAnchor struct {
	paneID    string
	wsID      string
	sessionID string
	resume    bool
}

var nameTakenKeyRe = regexp.MustCompile(`(?i)\b(terminal_id|pane_id|workspace_id|tab_id|cwd|status)=`)

func parseNameTakenCandidates(msg, machine string) []nameTakenCandidate {
	if msg == "" {
		return nil
	}
	sub := msg
	if idx := strings.Index(strings.ToLower(sub), "candidates:"); idx >= 0 {
		sub = sub[idx+len("candidates:"):]
	}
	locs := nameTakenKeyRe.FindAllStringSubmatchIndex(sub, -1)
	if len(locs) == 0 {
		return nil
	}
	var out []nameTakenCandidate
	seenKeys := map[string]bool{}
	var cur nameTakenCandidate
	hasField := false
	flush := func() {
		if !hasField {
			return
		}
		if cur.PaneID != "" && machine != "" && !strings.Contains(cur.PaneID, "@") {
			cur.PaneID = join(cur.PaneID, machine)
		}
		if cur.WorkspaceID != "" && machine != "" && !strings.Contains(cur.WorkspaceID, "@") {
			cur.WorkspaceID = join(cur.WorkspaceID, machine)
		}
		if cur.TabID != "" && machine != "" && !strings.Contains(cur.TabID, "@") {
			cur.TabID = join(cur.TabID, machine)
		}
		dup := false
		for _, prev := range out {
			if prev.PaneID == cur.PaneID && prev.WorkspaceID == cur.WorkspaceID && prev.TerminalID == cur.TerminalID {
				dup = true
				break
			}
		}
		if !dup && (cur.PaneID != "" || cur.WorkspaceID != "" || cur.TabID != "") {
			out = append(out, cur)
		}
		cur = nameTakenCandidate{}
		seenKeys = map[string]bool{}
		hasField = false
	}
	for i, loc := range locs {
		key := strings.ToLower(sub[loc[2]:loc[3]])
		valStart := loc[1]
		valEnd := len(sub)
		if i+1 < len(locs) {
			valEnd = locs[i+1][0]
		}
		val := strings.TrimSpace(sub[valStart:valEnd])
		val = strings.TrimRight(val, ",;| \t\r\n")
		val = strings.TrimSpace(val)
		if seenKeys[key] {
			flush()
		}
		seenKeys[key] = true
		hasField = true
		switch key {
		case "terminal_id":
			cur.TerminalID = val
		case "pane_id":
			cur.PaneID = val
		case "workspace_id":
			cur.WorkspaceID = val
		case "tab_id":
			cur.TabID = val
		case "cwd":
			cur.Cwd = val
		case "status":
			cur.Status = val
		}
	}
	flush()
	return out
}

func appendUniqueWorkspace(list []string, wsIDs ...string) []string {
	out := append([]string(nil), list...)
	for _, ws := range wsIDs {
		ws = strings.TrimSpace(ws)
		if ws == "" {
			continue
		}
		exists := false
		for _, prev := range out {
			if prev == ws {
				exists = true
				break
			}
		}
		if !exists {
			out = append(out, ws)
		}
	}
	return out
}

// sameCleanPath compares two working directories after normalizing cleanup
// and symlink prefixes. A home directory reached through a symlink makes a
// Clean-only comparison miss what is physically the same directory. Remote
// paths do not exist on the hub machine: EvalSymlinks fails there and the
// comparison falls back to Clean.
func sameCleanPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if ca, cb := filepath.Clean(a), filepath.Clean(b); ca == cb {
		return true
	} else if ra, err := filepath.EvalSymlinks(ca); err == nil {
		if rb, err := filepath.EvalSymlinks(cb); err == nil && ra == rb {
			return true
		}
	}
	return false
}

func candidateMatchesAnchor(cand nameTakenCandidate, candKind, candSession, wantKind, wantCwd string, anchor startAgentAnchor) bool {
	if cand.PaneID == "" {
		return false
	}
	if anchor.sessionID != "" && candSession != "" && anchor.sessionID != candSession {
		return false
	}
	if candKind != "" && wantKind != "" && canonicalKind(candKind) != canonicalKind(wantKind) {
		return false
	}
	if anchor.paneID != "" && cand.PaneID == anchor.paneID {
		return true
	}
	if anchor.sessionID != "" && candSession != "" && candSession == anchor.sessionID {
		return true
	}
	if anchor.resume && (cand.Cwd == "" || wantCwd == "" || sameCleanPath(cand.Cwd, wantCwd)) {
		return true
	}
	return false
}

// resolveAgentNameTaken inspects `agent_name_taken` candidates returned by
// herdr. If a candidate points to the still-alive original pane / same
// session, it signals a lossless re-bind (skipping duplicate agent.start). If
// all candidates are dead stale bindings (e.g. status=Unknown after process
// exit), it closes those workspaces to release the name so the caller can
// retry once. Unrelated live agents are never hijacked or killed.
func (s *Server) resolveAgentNameTaken(ctx context.Context, machine, herdrKind, name, cwd, newPaneID, newWSID string, anchor startAgentAnchor, he *HerdrError) (rebindPane, rebindWS string, rebound bool, retryStart bool) {
	if s == nil || s.herdr == nil || he == nil {
		return "", "", false, false
	}
	candidates := parseNameTakenCandidates(he.Message, machine)
	parsedEmpty := len(candidates) == 0
	agents, _ := s.herdr.Agents(ctx)
	agentByPane := make(map[string]Agent, len(agents))
	for _, a := range agents {
		if a.PaneID != "" {
			agentByPane[a.PaneID] = a
		}
		if parsedEmpty && a.Name != nil && *a.Name == name && machineOf(a.PaneID) == machine {
			if a.PaneID == newPaneID || a.WorkspaceID == newWSID {
				continue
			}
			candidates = append(candidates, nameTakenCandidate{
				PaneID:      a.PaneID,
				WorkspaceID: a.WorkspaceID,
				Cwd:         deref(a.Cwd),
				Status:      a.AgentStatus,
			})
		}
	}
	if len(candidates) == 0 {
		return "", "", false, false
	}

	paneByID := map[string]Pane{}
	panesListed := false
	if panes, answered, err := s.herdr.PanesListed(ctx, machine); err == nil && answered[machine] {
		panesListed = true
		for _, p := range panes {
			paneByID[p.ID] = p
		}
	}

	now := time.Now()
	var deadWS []string
	var hasUnrelatedLive bool
	// inconclusive marks a candidate whose pane could not be conclusively
	// probed (a read timeout or offline node). Such a pane is neither rebound
	// nor closed: the whole resolution bails conservatively.
	var inconclusive bool
	for _, c := range candidates {
		if (c.PaneID != "" && c.PaneID == newPaneID) || (c.WorkspaceID != "" && c.WorkspaceID == newWSID) {
			continue
		}
		var candKind, candSession, candTitle string
		if ag, ok := agentByPane[c.PaneID]; ok {
			if c.WorkspaceID == "" {
				c.WorkspaceID = ag.WorkspaceID
			}
			if c.Cwd == "" {
				c.Cwd = deref(ag.Cwd)
			}
			candKind = deref(ag.Agent)
			if ag.Session != nil {
				candSession = sessionID(ag.Session.Kind, ag.Session.Value)
			}
			candTitle = ag.TerminalTitle
		}
		paneExists := true
		_, knownAgent := agentByPane[c.PaneID]
		// A candidate without a resolvable pane id cannot be proven dead: keep
		// it untouched so a transient list gap never closes a live workspace.
		if c.PaneID == "" && !knownAgent {
			if panesListed && c.WorkspaceID != "" {
				for _, p := range paneByID {
					if p.WorkspaceID == c.WorkspaceID {
						c.PaneID = p.ID
						break
					}
				}
			}
			if c.PaneID == "" {
				continue
			}
		}
		if panesListed && c.PaneID != "" {
			if p, ok := paneByID[c.PaneID]; ok {
				if c.WorkspaceID == "" {
					c.WorkspaceID = p.WorkspaceID
				}
				if c.Cwd == "" {
					c.Cwd = deref(p.Cwd)
				}
				if candKind == "" {
					candKind = deref(p.Agent)
				}
				if pt := strings.TrimSpace(deref(p.Title)); pt != "" {
					candTitle = pt
				}
			} else if !knownAgent {
				// The pane list omitted a pane the agent list did not mention
				// either: only a conclusive not-found point lookup declares it
				// gone. A timeout or offline node keeps the binding untouched.
				if _, perr := s.herdr.Pane(ctx, c.PaneID); perr != nil && notFound(perr) {
					paneExists = false
				}
			}
		}

		alive := false
		if paneExists && c.PaneID != "" {
			// The agent list is authoritative: when it binds a recognized agent
			// to this pane with an active status, the pane is alive even if the
			// terminal has no distinctive TUI content yet (or the aggregated
			// pane list is empty on a restarting remote node).
			if ag, known := agentByPane[c.PaneID]; known && candKind != "" && isActiveAgentStatus(ag.AgentStatus) {
				alive = true
			} else if isActiveAgentStatus(c.Status) && candKind != "" {
				alive = true
			} else {
				checkSess := candSession
				if checkSess == "" && (anchor.paneID == "" || c.PaneID == anchor.paneID) {
					checkSess = anchor.sessionID
				}
				var why string
				alive, why = s.checkPaneLiveness(ctx, c.PaneID, firstNonEmpty(candKind, herdrKind), checkSess, firstNonEmpty(c.Cwd, cwd), candTitle, now.Add(-60*time.Second))
				if alive && why == livenessInconclusive {
					// A read timeout must never be read as a live pane we can
					// rebind to (especially on --resume), nor as a dead one to
					// close. Skip it and make the whole resolution bail out.
					inconclusive = true
					continue
				}
			}
		}
		if alive {
			if candidateMatchesAnchor(c, candKind, candSession, herdrKind, cwd, anchor) {
				return c.PaneID, c.WorkspaceID, true, false
			}
			hasUnrelatedLive = true
			continue
		}
		if c.WorkspaceID != "" && c.WorkspaceID != newWSID {
			deadWS = appendUniqueWorkspace(deadWS, c.WorkspaceID)
		}
	}
	if inconclusive || hasUnrelatedLive || len(deadWS) == 0 {
		return "", "", false, false
	}

	closedAny := false
	for _, ws := range deadWS {
		closeCtx, closeCancel := context.WithTimeout(ctx, 5*time.Second)
		cerr := s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": ws}, nil)
		closeCancel()
		if cerr == nil || notFound(cerr) {
			closedAny = true
			log.Printf("startAgent %s: closed stale agent_name_taken workspace %s", name, ws)
		} else {
			log.Printf("startAgent %s: failed to close stale workspace %s: %v", name, ws, cerr)
		}
	}
	if closedAny {
		for _, c := range candidates {
			if c.PaneID != "" {
				s.herdr.forgetRememberedName(c.PaneID, name)
			}
		}
	}
	return "", "", false, closedAny
}

// invalidateBypassVerificationLocked drops a pane's cached bypass verification

func (sp *Super) reconcileNameTakenLaunch(ctx context.Context, machine, kind, name, cwd string, alias *LauncherAlias, args []string, resume, failedPane, failedWS string, he *HerdrError) (paneID, wsID string, ok bool, err error) {
	return sp.reconcileNameTakenLaunchWithEnv(ctx, machine, kind, name, cwd, alias, args, nil, resume, failedPane, failedWS, he)
}

func (sp *Super) reconcileNameTakenLaunchWithEnv(ctx context.Context, machine, kind, name, cwd string, alias *LauncherAlias, args []string, env map[string]string, resume, failedPane, failedWS string, he *HerdrError) (paneID, wsID string, ok bool, err error) {
	// The failed launch's own pane is explicitly excluded from the candidates
	// above, so it must never be the anchor pane either: anchoring on it would
	// make every real candidate miss the pane-id match and fall through to a
	// workspace close. Session and cwd remain the identity anchors.
	anchor := startAgentAnchor{wsID: failedWS, sessionID: resume, resume: resume != ""}
	rebindPane, rebindWS, rebound, retryStart := sp.s.resolveAgentNameTaken(ctx, machine, kinds[kind], name, cwd, failedPane, failedWS, anchor, he)
	if rebound {
		if failedWS != "" && failedWS != rebindWS {
			closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = sp.closeWorkspace(closeCtx, failedWS)
			cancel()
		}
		sp.s.herdr.Remember(rebindPane, name)
		return rebindPane, rebindWS, true, nil
	}
	if !retryStart {
		return failedPane, failedWS, false, he
	}
	if failedWS != "" {
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = sp.closeWorkspace(closeCtx, failedWS)
		cancel()
	}
	newPane, newWS, retryErr := sp.s.startPreparedAgent(ctx, machine, kinds[kind], name, cwd, name, alias, args, env)
	return newPane, newWS, true, retryErr
}
