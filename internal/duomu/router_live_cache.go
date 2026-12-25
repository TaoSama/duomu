package duomu

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	superLiveAgentsTimeout     = 2 * time.Second
	superLiveAgentsColdTimeout = 5 * time.Second
	routerLiveCacheTTL         = 15 * time.Second
	closeRecordTTL             = 60 * time.Second
)

func isASCIIUint(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isCanonicalUint(s string) bool {
	return len(s) > 0 && s[0] >= '1' && s[0] <= '9' && isASCIIUint(s)
}

func isCanonicalWorkspaceID(local string) bool {
	return len(local) >= 2 && local[0] == 'w' && isCanonicalUint(local[1:])
}

func isCanonicalPaneID(local string) bool {
	ws, p, ok := strings.Cut(local, ":")
	return ok && isCanonicalWorkspaceID(ws) && len(p) >= 2 && p[0] == 'p' && isCanonicalUint(p[1:])
}

// isCanonicalCloseID reports whether localID is already a canonical stable
// Herdr workspace ("w<N>") or pane ("w<N>:p<M>") ID. Every other spelling
// (including "1", "+1", "01", "w_1", "+1:p1", "w_1:p1", "w2-2", etc.) is
// resolved on the target machine's Herdr instead of guessing statically.
func isCanonicalCloseID(method, localID string) bool {
	switch method {
	case "workspace.close":
		return isCanonicalWorkspaceID(localID)
	case "pane.close":
		return isCanonicalPaneID(localID)
	default:
		return false
	}
}

// parseHerdrPositiveUint matches Rust usize::from_str for positive integers
// (optional leading '+', leading zeros allowed, e.g. "1", "+1", "01", "+02").
func parseHerdrPositiveUint(s string) (int, bool) {
	s = strings.TrimPrefix(s, "+")
	if !isASCIIUint(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// stableHyphenPaneID maps a pane alias with a canonical stable workspace prefix
// and stable public pane number ("w2-2", "w2-+2", "w2-02") to "w2:p2". Neither
// side is positional, so this mapping cannot shift under concurrent closes.
func stableHyphenPaneID(local string) (string, bool) {
	ws, numStr, ok := strings.Cut(local, "-")
	if !ok || !isCanonicalWorkspaceID(ws) {
		return "", false
	}
	paneNum, ok := parseHerdrPositiveUint(numStr)
	if !ok {
		return "", false
	}
	return ws + ":p" + strconv.Itoa(paneNum), true
}

// resolveCloseTarget resolves a non-canonical close ID on the target machine.
// authoritative is true only when Herdr's own workspace.get / pane.get
// resolved the ID (safe to rewrite the close request to eliminate get->close
// TOCTOU). When get fails (e.g. EOF or older Herdr), positional aliases return
// ok=false so Hub forwards the original alias untouched and falls back to
// machine-scoped close invalidation instead of guessing from a potentially
// stale list; only stable-workspace hyphen aliases ("w2-2" -> "w2:p2") retain
// exact target tracking with authoritative=false.
func (h *Herdr) resolveCloseTarget(ctx context.Context, mc *Machine, method, localID string) (resolved string, authoritative, ok bool) {
	if mc == nil || mc.conn == nil || localID == "" || ctx.Err() != nil {
		return "", false, false
	}
	switch method {
	case "workspace.close":
		raw, err := mc.conn.call(ctx, "workspace.get", map[string]any{"workspace_id": localID})
		if err == nil {
			var out struct {
				Workspace struct {
					ID string `json:"workspace_id"`
				} `json:"workspace"`
			}
			if json.Unmarshal(raw, &out) == nil && out.Workspace.ID != "" {
				return out.Workspace.ID, true, true
			}
		}
		return "", false, false
	case "pane.close":
		raw, err := mc.conn.call(ctx, "pane.get", map[string]any{"pane_id": localID})
		if err == nil {
			var out struct {
				Pane struct {
					ID string `json:"pane_id"`
				} `json:"pane"`
			}
			if json.Unmarshal(raw, &out) == nil && out.Pane.ID != "" {
				return out.Pane.ID, true, true
			}
		} else if notFound(err) || ctx.Err() != nil {
			return "", false, false
		}
		if id, ok := stableHyphenPaneID(localID); ok {
			return id, false, true
		}
		return "", false, false
	default:
		return "", false, false
	}
}

func wsPrefixOfPane(pane string) string {
	local, machine := split(pane)
	ws, _, ok := strings.Cut(local, ":")
	if !ok || ws == "" {
		return ""
	}
	return join(ws, machine)
}

func matchesClosedTarget(pane, workspaceID, method, closedID string) bool {
	if closedID == "" {
		return true
	}
	_, closedMachine := split(closedID)
	_, paneMachine := split(pane)
	if closedMachine != paneMachine {
		return false
	}
	switch method {
	case "pane.close":
		return pane == closedID
	case "workspace.close":
		return workspaceID == closedID || wsPrefixOfPane(pane) == closedID
	default:
		return false
	}
}

type closedTarget struct {
	method string
	id     string
	seq    uint64
	at     time.Time
}

type machineCloses struct {
	seq   uint64
	items []closedTarget
}

func (h *Herdr) recordClose(machine, method, fullID string) {
	now := time.Now()
	h.closeMu.Lock()
	defer h.closeMu.Unlock()
	if h.closes == nil {
		h.closes = map[string]*machineCloses{}
	}
	mc := h.closes[machine]
	if mc == nil {
		mc = &machineCloses{}
		h.closes[machine] = mc
	}
	mc.seq++
	keep := mc.items[:0]
	for _, it := range mc.items {
		if now.Sub(it.at) <= closeRecordTTL {
			keep = append(keep, it)
		}
	}
	mc.items = append(keep, closedTarget{method: method, id: fullID, seq: mc.seq, at: now})
}

func (h *Herdr) machineCloseSeq(machine string) uint64 {
	if h == nil {
		return 0
	}
	h.closeMu.Lock()
	defer h.closeMu.Unlock()
	if mc := h.closes[machine]; mc != nil {
		return mc.seq
	}
	return 0
}

func (h *Herdr) targetClosedSince(machine, pane, ws string, sinceSeq uint64, sampledAt time.Time) bool {
	if h == nil {
		return false
	}
	h.closeMu.Lock()
	defer h.closeMu.Unlock()
	mc := h.closes[machine]
	if mc == nil {
		return false
	}
	for _, it := range mc.items {
		if !matchesClosedTarget(pane, ws, it.method, it.id) {
			continue
		}
		if it.seq > sinceSeq || (!sampledAt.IsZero() && sampledAt.Before(it.at)) {
			return true
		}
	}
	return false
}

type routerLiveCache struct {
	agent    liveAgent
	machine  string
	name     string
	gen      uint64
	closeSeq uint64
	epoch    uint64
	sampleAt time.Time
	at       time.Time
}

type routerCacheIdentity struct {
	gen      uint64
	machine  string
	name     string
	closeSeq uint64
	epoch    uint64
}

func (sp *Super) herdrMachineCloseSeq(machine string) uint64 {
	if sp.s == nil || sp.s.herdr == nil {
		return 0
	}
	return sp.s.herdr.machineCloseSeq(machine)
}

func (sp *Super) routerClosedSince(machine, pane, ws string, sinceSeq uint64, sampledAt time.Time) bool {
	if sp.s == nil || sp.s.herdr == nil {
		return false
	}
	return sp.s.herdr.targetClosedSince(machine, pane, ws, sinceSeq, sampledAt)
}

func (sp *Super) invalidateRouterLiveLocked() {
	sp.routerCacheGen++
	sp.routerInvalidatedAt = time.Now()
	sp.routerLiveKnown = false
	sp.lastRouterLive = nil
	sp.routerLiveSampleAt = time.Time{}
}

func (sp *Super) routerCacheIdentity() routerCacheIdentity {
	sp.mu.Lock()
	gen, machine, name := sp.routerCacheGen, sp.routerOnLocked(), sp.routerAgentLocked()
	sp.mu.Unlock()
	if sp.s != nil && sp.s.herdr != nil {
		// Initialize an attachment before capturing its epoch. A machine
		// without a connection is represented by epoch zero.
		if _, err := sp.s.herdr.machine(machine); err != nil {
			return routerCacheIdentity{gen: gen, machine: machine, name: name}
		}
	}
	return routerCacheIdentity{
		gen: gen, machine: machine, name: name,
		closeSeq: sp.herdrMachineCloseSeq(machine), epoch: sp.herdrMachineEpoch(machine),
	}
}

func (sp *Super) routerIdentityCurrentLocked(id routerCacheIdentity, sampledAt time.Time) bool {
	if sp.routerCacheGen != id.gen || sp.routerOnLocked() != id.machine ||
		sp.routerAgentLocked() != id.name || sp.herdrMachineEpoch(id.machine) != id.epoch {
		return false
	}
	if !sampledAt.IsZero() && !sp.routerInvalidatedAt.IsZero() && sampledAt.Before(sp.routerInvalidatedAt) {
		return false
	}
	return true
}

func (sp *Super) routerLiveSampleValidLocked(id routerCacheIdentity, a liveAgent, sampledAt time.Time) bool {
	if !sp.routerIdentityCurrentLocked(id, sampledAt) || machineOf(a.Pane) != id.machine {
		return false
	}
	return !sp.routerClosedSince(id.machine, a.Pane, a.WorkspaceID, id.closeSeq, sampledAt)
}

func (sp *Super) recordRouterLive(id routerCacheIdentity, byName map[string]liveAgent, answered map[string]bool, sampledAt map[string]time.Time) {
	now := time.Now()
	sampleAt := sampledAt[id.machine]
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.routerIdentityCurrentLocked(id, sampleAt) || (!sp.routerLiveSampleAt.IsZero() && !sampleAt.After(sp.routerLiveSampleAt)) {
		return
	}
	if a, ok := byName[routerName]; ok {
		if !sp.routerLiveSampleValidLocked(id, a, sampleAt) {
			return
		}
		sp.confirmRouterCallerLocked(a)
		cp := a
		if old := sp.lastRouterLive; old != nil && old.agent.Status == "blocked" &&
			(cp.Status != "blocked" || !sameRouterLoginAgent(old.agent, cp)) {
			sp.clearRouterConfirmedLoginLocked(old.agent.Pane)
		}
		if sp.routerConfirmedLoginPane != "" && (cp.Pane != sp.routerConfirmedLoginPane ||
			(sp.routerConfirmedLoginWorkspace != "" && cp.WorkspaceID != "" && cp.WorkspaceID != sp.routerConfirmedLoginWorkspace) ||
			cp.Status != "blocked" ||
			(strings.TrimSpace(cp.Session) != "" && strings.TrimSpace(cp.Session) != sp.routerConfirmedLoginSession)) {
			sp.clearRouterConfirmedLoginLocked("")
		}
		sp.lastRouterLive = &routerLiveCache{
			agent: cp, machine: id.machine, name: id.name,
			gen: id.gen, closeSeq: id.closeSeq, epoch: id.epoch, sampleAt: sampleAt, at: now,
		}
		sp.routerLiveKnown = true
		sp.routerLiveKnownAt = now
		sp.routerLiveSampleAt = sampleAt
		return
	}
	if answered[id.machine] {
		// The last confirmed login can still be cancelled after its pane exits,
		// but unfinished reads must not recreate that confirmation.
		if sp.lastRouterLive != nil {
			sp.routerLoginRevokeSeq++
		}
		sp.lastRouterLive = nil
		sp.routerLiveKnown = true
		sp.routerLiveKnownAt = now
		sp.routerLiveSampleAt = sampleAt
	}
}

func (sp *Super) hasFreshRouterCacheLocked(now time.Time) bool {
	if !sp.routerLiveKnown || now.Sub(sp.routerLiveKnownAt) > routerLiveCacheTTL {
		return false
	}
	if c := sp.lastRouterLive; c != nil {
		_, ok := sp.cachedRouterLiveLocked(now)
		return ok
	}
	return true
}

func (sp *Super) cachedRouterLiveLocked(now time.Time) (liveAgent, bool) {
	c := sp.lastRouterLive
	if c == nil {
		return liveAgent{}, false
	}
	if c.gen != sp.routerCacheGen || c.machine != sp.routerOnLocked() ||
		c.name != sp.routerAgentLocked() || c.epoch != sp.herdrMachineEpoch(c.machine) || now.Sub(c.at) > routerLiveCacheTTL {
		return liveAgent{}, false
	}
	if sp.routerClosedSince(c.machine, c.agent.Pane, c.agent.WorkspaceID, c.closeSeq, c.sampleAt) {
		return liveAgent{}, false
	}
	return c.agent, true
}
