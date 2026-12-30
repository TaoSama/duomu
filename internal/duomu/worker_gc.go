package duomu

import (
	"context"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultWorkerGCInterval          = 2 * time.Minute
	defaultWorkerGCGracePeriod       = 2 * time.Minute
	defaultWorkerGCIdle              = 120 * time.Minute
	defaultWorkerGCCapIdle           = 15 * time.Minute
	defaultWorkerGCMaxLivePerMachine = 6
	defaultWorkerGCFailBackoff       = 10 * time.Minute
	workerGCMaxPerCycle              = 2
	workerGCCloseTimeout             = 15 * time.Second
)

// workerGCState holds in-memory scheduling and anti-thrash guards for lossless
// idle managed-worker hibernation GC. All fields are protected by Super.mu.
type workerGCState struct {
	startedAt, lastSweep time.Time
	running              bool
	capacityRunning      map[string]bool
	activity             map[string]time.Time // worker name → last observed activity
	backoff              map[string]time.Time // worker name → retry-after

	// Optional test overrides (0 = default, <0 = 0).
	interval, gracePeriod, failBackoff time.Duration
	maxLivePerMachine                  int
}

type workerGCOpts struct {
	capacity      bool
	emergency     bool
	filterMachine bool
	machine       string
	idleLimit     time.Duration
	reason        string
}

type workerGCCandidate struct {
	capacity  bool
	worker    *Worker
	name      string
	machine   string
	paneID    string
	wsID      string
	createdAt time.Time
	lastAct   time.Time
	reason    string
}

// normalizeWorkerCreatedBy canonicalizes Router/Collie creator aliases
// ("collie", "router") to routerName while leaving manual/cli values intact.
func normalizeWorkerCreatedBy(by string) string {
	trimmed := strings.TrimSpace(by)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case routerName, "router", "duomu":
		return routerName
	default:
		return trimmed
	}
}

func isRouterCreatedBy(by string) bool {
	return normalizeWorkerCreatedBy(by) == routerName
}

// isManagedWorker reports whether w was spawned by Collie/Router and is eligible
// for lossless hibernation GC. Extension conversation bots and manual/cli workers are exempt.
func isManagedWorker(w *Worker) bool {
	return w != nil && w.Name != routerName && w.Conv == "" && isRouterCreatedBy(w.CreatedBy)
}

func (sp *Super) touchWorkerActivityLocked(name string, now time.Time) {
	if sp == nil || name == "" {
		return
	}
	ensureMap(&sp.gc.activity)
	if now.After(sp.gc.activity[name]) {
		sp.gc.activity[name] = now
	}
}

func (sp *Super) workerLastActiveLocked(w *Worker) time.Time {
	if w == nil {
		return time.Time{}
	}
	lastAct := w.CreatedAt
	for _, ts := range []time.Time{
		w.ReportAt,
		sp.gc.activity[w.Name],
		sp.lastScreen[w.Name].since,
	} {
		if ts.After(lastAct) {
			lastAct = ts
		}
	}
	return lastAct
}

func (sp *Super) workerIdleGCDurationLocked() (time.Duration, bool) {
	if sp != nil && sp.st != nil {
		if m := sp.st.Settings.WorkerIdleGCMinutes; m < 0 {
			return 0, false
		} else if m > 0 {
			return time.Duration(m) * time.Minute, true
		}
	}
	if raw := strings.TrimSpace(duomuEnv("WORKER_IDLE_GC_MINUTES")); raw != "" {
		if strings.EqualFold(raw, "off") || strings.EqualFold(raw, "disabled") {
			return 0, false
		}
		if m, err := strconv.Atoi(raw); err == nil {
			if m < 0 {
				return 0, false
			}
			if m > 0 {
				return time.Duration(m) * time.Minute, true
			}
		}
	}
	return defaultWorkerGCIdle, true
}

func (sp *Super) workerHasPendingTriggerLocked(name string) bool {
	for _, t := range sp.st.Triggers {
		if t.Status != "queued" {
			continue
		}
		if slices.Contains(t.Targets, name) {
			return true
		}
	}
	return false
}

// maybeRunWorkerGC schedules the periodic lossless hibernation sweep in the
// background without blocking tick().
func (sp *Super) maybeRunWorkerGC(parent context.Context, live map[string]liveAgent, answered map[string]bool, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || (parent != nil && parent.Err() != nil) {
		return
	}
	sp.mu.Lock()
	if sp.gc.startedAt.IsZero() {
		sp.gc.startedAt = now
	}
	grace := guardDur(sp.gc.gracePeriod, defaultWorkerGCGracePeriod)
	interval := guardDur(sp.gc.interval, defaultWorkerGCInterval)
	idleLimit, enabled := sp.workerIdleGCDurationLocked()
	if !enabled || sp.gc.running || !sp.resourceGuardWindowReadyLocked() ||
		now.Sub(sp.gc.startedAt) < grace ||
		(!sp.gc.lastSweep.IsZero() && now.Sub(sp.gc.lastSweep) < interval) {
		sp.mu.Unlock()
		return
	}
	sp.gc.running = true
	sp.gc.lastSweep = now
	sp.mu.Unlock()

	go func() {
		defer func() {
			sp.mu.Lock()
			sp.gc.running = false
			sp.mu.Unlock()
		}()
		baseCtx := parent
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		sp.runWorkerGC(ctx, live, answered, now, workerGCOpts{
			idleLimit: idleLimit,
			reason:    "idle",
		})
	}()
}

// runWorkerGC selects idle, lossless-resumable managed workers and hibernates
// them after verifying no draft, dialog, background work, or split panes exist.
func (sp *Super) runWorkerGC(ctx context.Context, live map[string]liveAgent, answered map[string]bool, now time.Time, opts workerGCOpts) int {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return 0
	}
	sp.mu.Lock()
	defaultIdle, enabled := sp.workerIdleGCDurationLocked()
	if !enabled || !sp.resourceGuardWindowReadyLocked() {
		sp.mu.Unlock()
		return 0
	}
	idleLimit := opts.idleLimit
	if idleLimit <= 0 {
		idleLimit = defaultIdle
	}
	maxLive := sp.gc.maxLivePerMachine
	if maxLive <= 0 {
		maxLive = defaultWorkerGCMaxLivePerMachine
	}
	// Count live managed workers per machine for soft LRU trimming on routine sweeps.
	liveManagedByMachine := map[string]int{}
	for _, w := range sp.st.Workers {
		if w != nil && !w.Ended && !w.Stopped && isManagedWorker(w) {
			liveManagedByMachine[w.Machine]++
		}
	}

	var candidates []workerGCCandidate
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.launching || w.stopping || w.BotAgentRetiring || (!opts.capacity && !isManagedWorker(w)) {
			continue
		}
		if opts.filterMachine && w.Machine != opts.machine {
			continue
		}
		if answered != nil && !answered[w.Machine] {
			continue
		}
		// Strictly lossless: only hibernate workers whose conversation ID is recorded.
		if strings.TrimSpace(w.Session) == "" || w.PaneID == "" || w.WorkspaceID == "" || w.PaneID != w.workerRootPane() {
			continue
		}
		if w.Status != "idle" && w.Status != "done" {
			continue
		}
		if w.Background != nil || w.DraftTrigger != "" || w.RetryBrief != "" || sp.workerHasPendingTriggerLocked(w.Name) {
			continue
		}
		if live != nil {
			if a, ok := live[w.Name]; ok && a.Status != "idle" && a.Status != "done" {
				continue
			}
		}
		if until := sp.gc.backoff[w.Name]; !until.IsZero() && now.Before(until) {
			continue
		}
		lastAct := sp.workerLastActiveLocked(w)
		if opts.capacity {
			var safe bool
			lastAct, safe = sp.capacityIdleSinceLocked(w)
			if !safe {
				continue
			}
		}
		idleFor := now.Sub(lastAct)
		effLimit := idleLimit
		reason := opts.reason
		if !opts.emergency && liveManagedByMachine[w.Machine] > maxLive && defaultWorkerGCCapIdle < effLimit {
			effLimit = defaultWorkerGCCapIdle
			if idleFor < idleLimit {
				reason = "lru"
			}
		}
		if idleFor < effLimit {
			continue
		}
		candidates = append(candidates, workerGCCandidate{
			worker: w, name: w.Name, machine: w.Machine, paneID: w.PaneID, wsID: w.WorkspaceID,
			createdAt: w.CreatedAt, lastAct: lastAct, reason: reason, capacity: opts.capacity,
		})
	}
	sp.mu.Unlock()

	if len(candidates) == 0 {
		return 0
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].lastAct.Equal(candidates[j].lastAct) {
			return candidates[i].lastAct.Before(candidates[j].lastAct)
		}
		return candidates[i].name < candidates[j].name
	})
	if !opts.emergency && len(candidates) > workerGCMaxPerCycle {
		candidates = candidates[:workerGCMaxPerCycle]
	}

	hibernated := 0
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		if sp.hibernateWorker(ctx, c, now) {
			hibernated++
			if opts.capacity {
				break
			}
		}
	}
	return hibernated
}

func (sp *Super) hibernateWorker(ctx context.Context, c workerGCCandidate, now time.Time) bool {
	sp.mu.Lock()
	if !sp.resourceGuardWindowReadyLocked() {
		sp.mu.Unlock()
		return false
	}
	w, ok := sp.workerMatchesGenerationLocked(c.name, c.worker, c.createdAt)
	if !ok || w.Ended || w.Stopped || w.launching || w.stopping || w.PaneID != c.paneID || w.WorkspaceID != c.wsID ||
		(w.Status != "idle" && w.Status != "done") || strings.TrimSpace(w.Session) == "" ||
		w.Background != nil || w.DraftTrigger != "" || w.RetryBrief != "" || sp.workerHasPendingTriggerLocked(c.name) ||
		(c.capacity && !sp.capacityCandidateCurrentLocked(w, c)) {
		sp.mu.Unlock()
		return false
	}
	w.stopping = true
	snapshot := *w
	sp.mu.Unlock()

	backoff := func() {
		sp.mu.Lock()
		if cur, ok := sp.workerMatchesGenerationLocked(c.name, c.worker, c.createdAt); ok {
			cur.stopping = false
		}
		ensureMap(&sp.gc.backoff)
		sp.gc.backoff[c.name] = now.Add(guardDur(sp.gc.failBackoff, defaultWorkerGCFailBackoff))
		sp.mu.Unlock()
	}

	closeCtx, cancel := context.WithTimeout(ctx, workerGCCloseTimeout)
	defer cancel()

	// Safety veto 1: verify live pane identity, session, status, and screen.
	agent, screen, err := sp.s.workerStopView(closeCtx, snapshot, snapshot.PaneID)
	if err != nil {
		backoff()
		return false
	}
	if c.capacity && !sp.capacityPaneIdle(closeCtx, &snapshot, agent) {
		backoff()
		return false
	}
	if agent.PaneID != "" {
		kind := kinds[snapshot.Kind]
		plain := plainClaudeEffort(screen)
		if (agent.AgentStatus != "idle" && agent.AgentStatus != "done") ||
			workerHasDraft(screen, kind, agent.AgentStatus) ||
			backgroundFooter(plain) != "" ||
			screenCompacting(kind, plain) ||
			screenAsks(plain) {
			backoff()
			return false
		}
		if id := workerAgentSession(agent); id != "" {
			snapshot.Session = id
		}
		// Safety veto 2: only close an exclusive 1-pane workspace.
		if !sp.workspaceHasSinglePane(closeCtx, snapshot.WorkspaceID, snapshot.PaneID) {
			backoff()
			return false
		}
		// Capture the tail before the pane is destroyed. A failed read or
		// persist keeps the pane so the on-screen evidence cannot evaporate.
		tailText, tailLines, tailErr := sp.s.captureTerminalTail(closeCtx, snapshot.PaneID)
		if tailErr != nil {
			log.Printf("worker gc: capture terminal tail %s: %v", snapshot.Name, tailErr)
			backoff()
			return false
		}
		tailKey := ""
		if tailText != "" {
			key, ok := terminalTailKey(snapshot.Machine, snapshot.Kind, snapshot.Session)
			if ok {
				if err := sp.s.saveTerminalTail(key, tailText, terminalTailReasonHibernated, tailLines, now); err != nil {
					log.Printf("worker gc: save terminal tail %s: %v", snapshot.Name, err)
					backoff()
					return false
				}
				tailKey = key
			}
		}
		// Recheck after all probing and tail I/O, immediately before closing.
		veto := c.capacity && !sp.capacityPaneUnchanged(closeCtx, snapshot, agent, screen)
		sp.mu.Lock()
		veto = veto || sp.workerHasPendingTriggerLocked(c.name) || (c.capacity && !sp.capacityCandidateCurrentLocked(w, c))
		sp.mu.Unlock()
		if !veto {
			err = sp.s.herdr.closeWorkerPane(closeCtx, snapshot.PaneID, snapshot.Name, snapshot.InstanceID)
		}
		if veto || err != nil {
			if err != nil {
				log.Printf("worker gc: close pane %s for %s: %v", snapshot.PaneID, snapshot.Name, err)
			}
			if tailKey != "" {
				sp.s.deleteTerminalTail(tailKey)
			}
			backoff()
			return false
		}
	}

	sp.mu.Lock()
	w, ok = sp.workerMatchesGenerationLocked(c.name, c.worker, c.createdAt)
	if !ok || w.Stopped {
		if ok {
			w.stopping = false
		}
		sp.mu.Unlock()
		return false
	}
	if snapshot.Session != "" && snapshot.Session != w.Session {
		sp.setWorkerSessionLocked(w, snapshot.Session)
	}
	w.stopping = false
	w.markEnded(now)
	w.Hibernated = true
	if !w.ReportAt.IsZero() {
		w.Status = "done"
	} else {
		w.Status = "idle"
	}
	// Invalidate the bypass stamp while the old pane id is still known; the
	// hardening-map cleanup below runs after PaneID is cleared.
	sp.invalidateBypassVerificationLocked(w.PaneID)
	w.PaneID, w.WorkspaceID = "", ""
	w.Background = nil
	prevFailed := w.LastFailedTrigger
	w.clearResume()
	sp.clearStoppedWorkerRetryEntriesLocked(w, prevFailed)
	w.resumeSending = false
	delete(sp.noAgent, c.name)
	delete(sp.lastScreen, c.name)
	delete(sp.workerReportState, c.name)
	sp.clearWorkerHardeningStateLocked(c.name)
	for _, th := range sp.st.Threads {
		sp.removeSubscriberLocked(th, c.name)
	}
	if sp.workerContentSearchExcludedLocked(w) {
		sp.markWorkerSearchExcludedLocked(w)
	}
	sp.changed()
	finalCopy := *w
	hasDB := sp.db != nil
	sp.mu.Unlock()

	sp.rememberHibernatedWorker(&finalCopy, "hibernated", now)
	if err := sp.recordActivityLog(ActivityLogInput{
		At: now, Category: "auto", Kind: "worker_gc", Severity: "info", Machine: orStr(finalCopy.Machine, "hub"),
		Session: finalCopy.Name, Summary: "空闲会话 " + finalCopy.Name + " 已无损休眠（下次可原会话续跑）",
		Surfaced: "仅留痕（无需 Duomu 处理）",
		RefID:    "worker-gc:" + finalCopy.Name + ":" + strconv.FormatInt(finalCopy.CreatedAt.Unix(), 10) + ":" + finalCopy.Session,
		Detail: map[string]string{
			"source": "空闲休眠回收", "action": "关闭终端并保留原会话续跑信息",
			"basis": "休眠成功后记录", "raw": c.reason, "session_id": finalCopy.Session,
		},
	}); err != nil {
		log.Printf("record worker hibernation: %v", err)
	}
	log.Printf("worker gc: hibernated %s (reason=%s, machine=%s, session=%s)", finalCopy.Name, c.reason, machineLimitKey(Machine{ID: finalCopy.Machine}), finalCopy.Session)
	if hasDB {
		sp.flush()
	}
	return true
}

func (sp *Super) rememberHibernatedWorker(w *Worker, reason string, now time.Time) {
	if sp == nil || sp.s == nil || w == nil || strings.TrimSpace(w.Session) == "" {
		return
	}
	kind := kinds[w.Kind]
	if kind == "" {
		kind = w.Kind
	}
	isRouter := false
	sp.s.remember(&Ended{
		Kind:            kind,
		Machine:         w.Machine,
		Cwd:             w.Cwd,
		Title:           clip(firstLine(w.Task), 80),
		Name:            w.Name,
		IsRouter:        &isRouter,
		Session:         w.Session,
		Ended:           now,
		WorkerOwned:     true,
		StopReason:      reason,
		WorkerCreatedAt: w.CreatedAt,
	})
}
