package duomu

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// A managed session fires only after this many consecutive API replies
	// below the hit-rate threshold. A healthy reply resets the streak.
	cacheGuardWindow = 20
	cacheGuardMinHit = 0.80
	// Retry owner matching for an unmanaged or temporarily unlisted session.
	cacheGuardOwnerRetry = 5 * time.Minute
	cacheGuardAdvice     = "建议手动检查网关或账号"

	cacheRoleRouter = "router"
	cacheRoleWorker = "worker"
)

type cacheSessionKey struct {
	Machine string
	Session string
}

type cacheOwner struct {
	Role string // router | worker
	Name string
}

type cacheSessionState struct {
	lowStreak    int
	alerted      bool
	handling     bool
	mutedUntil   time.Time
	ownerCheckAt time.Time
	lastAt       time.Time
	since        time.Time
	lastHit      float64
	owner        cacheOwner
	worker       *Worker
	label        string
}

func (st *cacheSessionState) alertLive() bool {
	return st.alerted
}

func cacheAlertTag(key cacheSessionKey) string {
	return "cache-low:" + key.Machine + ":" + key.Session
}

func parseCacheAlertTag(tag string) (cacheSessionKey, bool) {
	rest, ok := strings.CutPrefix(tag, "cache-low:")
	if !ok {
		return cacheSessionKey{}, false
	}
	sep := strings.LastIndex(rest, ":")
	if sep < 0 {
		return cacheSessionKey{}, false
	}
	return cacheSessionKey{Machine: rest[:sep], Session: rest[sep+1:]}, true
}

type cacheGuard struct {
	mu       sync.Mutex
	sessions map[cacheSessionKey]*cacheSessionState
	// Node event sequences are only unique within one collector process.
	instances map[string]string
	lastSeq   map[string]int64
	// Unresolved low calls get one ownership retry on the next collection.
	pending map[string][]cacheCallEvent

	// Test seam for matching a session to its managed Router or worker.
	owner func(context.Context, string, string) (cacheOwner, bool)
}

type cacheObservation struct {
	call   cacheCallEvent
	replay bool
}

type cacheRouterList struct {
	agent liveAgent
	ok    bool
}

type cacheOwnerResolver struct {
	routers map[string]cacheRouterList
}

func (sp *Super) observeCacheCalls(ctx context.Context, machine, instance string, calls []cacheCallEvent) {
	if sp == nil {
		return
	}
	g := &sp.cacheGuard
	g.mu.Lock()
	if g.sessions == nil {
		g.sessions = map[cacheSessionKey]*cacheSessionState{}
		g.instances = map[string]string{}
		g.lastSeq = map[string]int64{}
		g.pending = map[string][]cacheCallEvent{}
	}
	if g.pending == nil {
		g.pending = map[string][]cacheCallEvent{}
	}
	previous := g.pending[machine]
	if instance != "" && g.instances[machine] != instance {
		previous = nil
	}
	delete(g.pending, machine)
	if len(calls) == 0 && len(previous) == 0 {
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()

	now := sp.now()
	_, workersBySession := sp.cacheWorkerSnapshot()
	resolver := &cacheOwnerResolver{routers: map[string]cacheRouterList{}}
	observations := make([]cacheObservation, 0, len(calls)+len(previous))
	for _, call := range previous {
		observations = append(observations, cacheObservation{call: call, replay: true})
	}
	for _, call := range calls {
		observations = append(observations, cacheObservation{call: call})
	}

	// Resolve ownership before retaining a low-call streak. Unmanaged sessions
	// never enter the map; unresolved calls are replayed once next collection.
	unknown := map[cacheSessionKey]struct{}{}
	g.mu.Lock()
	for _, observation := range observations {
		call := observation.call
		if cacheCallHitRate(call.Input, call.CacheRead, call.CacheWrite) >= cacheGuardMinHit {
			continue
		}
		key := cacheSessionKey{Machine: machine, Session: call.Session}
		if _, ok := workersBySession[key]; ok {
			continue
		}
		st := g.sessions[key]
		if st == nil || st.owner.Role == "" {
			unknown[key] = struct{}{}
		}
	}
	g.mu.Unlock()
	owners := map[cacheSessionKey]cacheOwner{}
	for key := range unknown {
		if owner, ok := sp.resolveCacheOwner(ctx, key.Machine, key.Session, resolver); ok {
			owners[key] = owner
		}
	}

	var candidates []cacheSessionKey
	nextPending := []cacheCallEvent{}
	recovered := false
	reset := map[cacheSessionKey]struct{}{}
	g.mu.Lock()
	if instance != "" && g.instances[machine] != instance {
		g.instances[machine] = instance
		g.lastSeq[machine] = 0
		for key := range g.sessions {
			if key.Machine == machine {
				delete(g.sessions, key)
			}
		}
	}
	lastSeq := g.lastSeq[machine]
	for _, observation := range observations {
		call := observation.call
		if !observation.replay {
			if call.Seq > 0 && call.Seq <= lastSeq {
				continue
			}
			if call.Seq > lastSeq {
				lastSeq = call.Seq
			}
		}
		hit := cacheCallHitRate(call.Input, call.CacheRead, call.CacheWrite)
		key := cacheSessionKey{Machine: machine, Session: call.Session}
		currentWorker, hasWorker := workersBySession[key]
		owner, resolved := owners[key]
		if hasWorker {
			owner, resolved = currentWorker.owner, true
		}
		st := g.sessions[key]
		if hit >= cacheGuardMinHit {
			nextPending = slices.DeleteFunc(nextPending, func(pending cacheCallEvent) bool {
				return pending.Session == call.Session
			})
			if st == nil {
				continue
			}
			if st.alerted {
				recovered = true
			}
			st.lowStreak = 0
			st.handling = false
			st.ownerCheckAt = time.Time{}
			st.alerted = false
			reset[key] = struct{}{}
			continue
		}

		ownerChanged := st != nil && resolved && st.owner.Role != "" && st.owner != owner
		workerReplaced := hasWorker && st != nil && st.worker != nil && st.worker != currentWorker.ptr
		mutedUntil := time.Time{}
		if ownerChanged || workerReplaced {
			if st.alerted {
				recovered = true
			}
			mutedUntil = st.mutedUntil
			delete(g.sessions, key)
			st = nil
		}
		if st == nil || st.owner.Role == "" {
			if !resolved {
				if st != nil {
					delete(g.sessions, key)
				}
				if !observation.replay && len(nextPending) < cacheEventLimit {
					nextPending = append(nextPending, call)
				}
				continue
			}
			if st == nil {
				st = &cacheSessionState{owner: owner, mutedUntil: mutedUntil}
				g.sessions[key] = st
			} else {
				st.owner = owner
			}
		}
		if hasWorker {
			st.worker = currentWorker.ptr
		}
		st.lastAt, st.lastHit = now, hit
		st.lowStreak++
		if st.lowStreak >= cacheGuardWindow && !st.alerted && !st.handling && !now.Before(st.ownerCheckAt) {
			st.handling = true
			st.ownerCheckAt = now.Add(cacheGuardOwnerRetry)
			candidates = append(candidates, key)
		}
	}
	for key := range reset {
		st := g.sessions[key]
		if st != nil && !st.alerted && st.lowStreak == 0 && !now.Before(st.mutedUntil) {
			delete(g.sessions, key)
		}
	}
	if len(nextPending) > 0 {
		g.pending[machine] = nextPending
	}
	g.lastSeq[machine] = lastSeq
	g.mu.Unlock()
	if recovered {
		sp.resourceAlertChanged()
	}

	for _, key := range candidates {
		sp.handleCacheLow(ctx, key, resolver)
	}
}

func (sp *Super) handleCacheLow(ctx context.Context, key cacheSessionKey, resolver *cacheOwnerResolver) {
	g := &sp.cacheGuard
	owner, ok := sp.resolveCacheOwner(ctx, key.Machine, key.Session, resolver)
	if !ok {
		g.mu.Lock()
		if st := g.sessions[key]; st != nil {
			st.handling = false
		}
		g.mu.Unlock()
		return
	}
	now := sp.now()
	label := sp.cacheMachineLabel(key.Machine)
	workers, _ := sp.cacheWorkerSnapshot()

	g.mu.Lock()
	st := g.sessions[key]
	if st == nil || st.lowStreak < cacheGuardWindow || st.alerted {
		if st != nil {
			st.handling = false
		}
		g.mu.Unlock()
		return
	}
	if st.worker != nil && !cacheWorkerMatches(st, key, workers) {
		st.handling = false
		g.mu.Unlock()
		return
	}
	st.alerted = true
	st.handling = false
	st.owner = owner
	st.label = label
	st.since = now
	hit := st.lastHit
	muted := now.Before(st.mutedUntil)
	g.mu.Unlock()

	summary := cacheAlertSummary(key, owner, hit) + "；" + cacheGuardAdvice
	tag := cacheAlertTag(key)
	sp.resourceAlertBecameVisible(summary, tag, muted)
	sp.resourceAlertChanged()
}

func (sp *Super) finishCacheGuardPass() {
	if sp == nil || sp.st == nil {
		return
	}
	workers, _ := sp.cacheWorkerSnapshot()
	now := sp.now()

	g := &sp.cacheGuard
	changed := false
	g.mu.Lock()
	for key, st := range g.sessions {
		if st == nil || st.owner.Role == "" {
			delete(g.sessions, key)
			changed = true
			continue
		}
		if !st.alerted && st.lowStreak == 0 && !now.Before(st.mutedUntil) {
			delete(g.sessions, key)
			continue
		}
		if st.owner.Role == cacheRoleWorker && !cacheWorkerMatches(st, key, workers) {
			delete(g.sessions, key)
			changed = true
		}
	}
	g.mu.Unlock()
	if changed {
		sp.resourceAlertChanged()
	}
}

func (sp *Super) forgetCacheSession(machine, session string) {
	if sp == nil || session == "" {
		return
	}
	key := cacheSessionKey{Machine: machine, Session: session}
	g := &sp.cacheGuard
	g.mu.Lock()
	st := g.sessions[key]
	if st == nil {
		g.mu.Unlock()
		return
	}
	alerted := st.alerted
	delete(g.sessions, key)
	g.mu.Unlock()
	if alerted {
		sp.resourceAlertChanged()
	}
}

func (sp *Super) cacheMachineLabel(machine string) string {
	if sp.s != nil && sp.s.herdr != nil {
		if label := sp.machineLabel(machine); label != "" {
			return label
		}
	}
	return orStr(machine, "hub")
}

func shortCacheSession(session string) string {
	if len(session) > 12 {
		return session[:8]
	}
	return session
}

func cacheAlertSummary(key cacheSessionKey, owner cacheOwner, hit float64) string {
	who := "Router"
	if owner.Role == cacheRoleWorker {
		who = "Worker " + owner.Name
	}
	return fmt.Sprintf("%s 会话 %s 提示词缓存命中率 %d%%，连续 %d 次低于 %d%%",
		who, shortCacheSession(key.Session), int(hit*100), cacheGuardWindow, int(cacheGuardMinHit*100))
}

func (sp *Super) resolveCacheOwner(ctx context.Context, machine, session string, resolver *cacheOwnerResolver) (cacheOwner, bool) {
	if sp == nil {
		return cacheOwner{}, false
	}
	if sp.cacheGuard.owner != nil {
		return sp.cacheGuard.owner(ctx, machine, session)
	}

	sp.mu.Lock()
	routerMachine := sp.routerOnLocked()
	var worker *Worker
	bestName := ""
	for name, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Machine != machine || w.Session != session {
			continue
		}
		if worker == nil || name < bestName {
			worker, bestName = w, name
		}
	}
	sp.mu.Unlock()
	if worker != nil {
		return cacheOwner{Role: cacheRoleWorker, Name: bestName}, true
	}
	if machine != routerMachine || sp.s == nil || sp.s.herdr == nil {
		return cacheOwner{}, false
	}

	listed, cached := resolver.routers[machine]
	if !cached {
		listCtx, cancel := context.WithTimeout(ctx, tickListWait)
		list, answered, err := sp.s.herdr.AgentsListed(listCtx, machine)
		cancel()
		listed.ok = err == nil && answered[machine]
		if listed.ok {
			listed.agent = sp.byName(list)[routerName]
		}
		resolver.routers[machine] = listed
	}
	if !listed.ok || listed.agent.Session != session {
		return cacheOwner{}, false
	}
	return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
}

func (sp *Super) cacheAlertViews(now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	g := &sp.cacheGuard
	g.mu.Lock()
	defer g.mu.Unlock()
	items := []resourceAlertView{}
	for key, st := range g.sessions {
		if st == nil || !st.alertLive() {
			continue
		}
		machineID := key.Machine
		if machineID == "" {
			machineID = "hub"
		}
		label := orStr(st.label, machineID)
		since := st.since
		if since.IsZero() {
			since = st.lastAt
		}
		summary := cacheAlertSummary(key, st.owner, st.lastHit)
		item := resourceAlertView{
			ID: "cache:" + key.Machine + ":" + key.Session, MachineID: machineID,
			Machine: label, Kind: "cache_low", Severity: "warn",
			Summary: summary, Reason: label + " · " + summary + "；" + cacheGuardAdvice, Since: since,
		}
		if now.Before(st.mutedUntil) {
			item.MutedUntil = st.mutedUntil
		}
		items = append(items, item)
	}
	return items
}

func (sp *Super) muteCacheAlerts(machine string, now time.Time) bool {
	g := &sp.cacheGuard
	g.mu.Lock()
	defer g.mu.Unlock()
	found := false
	for key, st := range g.sessions {
		if key.Machine == machine && st != nil && st.alerted {
			st.mutedUntil = now.Add(resourceAlertMuteDuration)
			found = true
		}
	}
	return found
}

func (g *cacheGuard) forgetMachine(machine string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.instances, machine)
	delete(g.lastSeq, machine)
	delete(g.pending, machine)
	for key := range g.sessions {
		if key.Machine == machine {
			delete(g.sessions, key)
		}
	}
}
