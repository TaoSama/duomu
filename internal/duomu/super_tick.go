package duomu

import (
	"context"
	"log"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type liveAgent struct {
	Pane          string
	WorkspaceID   string
	Status        string
	Ready         bool
	LaunchPending bool
	Kind          string
	Session       string
	CompletionSeq uint64
}

// Older herdr versions can leave launch_pending set after recognizing the agent.
func (a liveAgent) stillStarting() bool {
	return a.LaunchPending && (a.Kind == "" || a.Status == "unknown")
}

var uuidRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// sessionID is what an agent's conversation is resumed by. herdr gives some
// (Codex) as the path of their log, whose name ends in the id.
func sessionID(kind, value string) string {
	if kind != "path" {
		return value
	}
	ids := uuidRe.FindAllString(filepath.Base(value), -1)
	if len(ids) == 0 {
		return ""
	}
	return ids[len(ids)-1]
}

func (sp *Super) liveAgents(ctx context.Context) (map[string]liveAgent, bool) {
	res := sp.liveAgentsDetailed(ctx)
	return res.byName, res.ok
}

type routerListResult struct {
	identity  routerCacheIdentity
	byName    map[string]liveAgent
	answered  map[string]bool
	timedOut  map[string]bool
	sampledAt map[string]time.Time
	ok        bool

	unsyncedRouter liveAgent
}

func (sp *Super) liveAgentsDetailed(ctx context.Context) routerListResult {
	if sp.s == nil || sp.s.herdr == nil {
		return routerListResult{}
	}
	id := sp.routerCacheIdentity()
	list, answered, timedOut, sampledAt, err := sp.s.herdr.agentsListedDetailed(ctx)
	if err != nil {
		return routerListResult{identity: id, timedOut: timedOut, sampledAt: sampledAt}
	}
	byName := sp.byName(list)
	sp.recordRouterLive(id, byName, answered, sampledAt)
	return routerListResult{identity: id, byName: byName, answered: answered, timedOut: timedOut, sampledAt: sampledAt, ok: true}
}

// byName is the named agents in list: Duomu's workers, and the Router as routerName.
func (sp *Super) byName(list []Agent) map[string]liveAgent {
	m, _ := sp.byNameWithUnsyncedRouter(list)
	return m
}

// A candidate without a synced directory is never included in the live map.
// Auth may use it only to distinguish an incomplete lookup from an absent pane.
func (sp *Super) byNameWithUnsyncedRouter(list []Agent) (map[string]liveAgent, liveAgent) {
	var unsynced liveAgent
	m := map[string]liveAgent{}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	router := sp.routerAgentLocked()
	machine := sp.routerOnLocked()
	cwd := sp.routerCwd(machine)
	for _, a := range list {
		if a.Name == nil {
			continue
		}
		name := *a.Name
		switch name {
		case router:
			if sp.routerRecoveryPaneExcludedLocked(a.PaneID, a.WorkspaceID) {
				continue
			}
			if machine != "" && cwd == "" && a.Agent != nil && machineOf(a.PaneID) == machine {
				unsynced = liveAgent{Pane: a.PaneID, WorkspaceID: a.WorkspaceID, Session: workerAgentSession(a)}
				continue
			}
			if !sp.isRouterAgent(a, router, machine, cwd) {
				continue
			}
			name = routerName
		case routerName:
			continue // another agent took the name the Router could not have
		}
		la := liveAgent{Pane: a.PaneID, WorkspaceID: a.WorkspaceID, Status: a.AgentStatus, Ready: a.Ready, LaunchPending: a.LaunchPending, Kind: deref(a.Agent), CompletionSeq: a.CompletionSeq}
		if a.Session != nil {
			la.Session = sessionID(a.Session.Kind, a.Session.Value)
		}
		m[name] = la
	}
	return m, unsynced
}

func (sp *Super) tick(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	sp.tickRouterFallback(parent)
	if sp.extHost() != nil {
		sp.extHost().advanceActionDrafts(sp.now())
	}
	sp.sweepWbSnoozes()
	if sp.s.workbenchOn() {
		sp.wb.snapshotDue() // feeds are read over the web: herdr need not be up
		sp.checkDaySummary(parent)
		sp.wb.sampleCards(time.Now())
	}
	if sp.hasStartingRecoveryPending() {
		sp.startStartingRecovery(parent)
	}
	// Listing every computer can take seconds. A worker spawned or done
	// starting meanwhile is missing from a list taken before it was named:
	// it isn't gone, and its brief must not go to the Router instead. Only
	// the workers already up before the list can be missing from it.
	sp.mu.Lock()
	startedAt := sp.now()
	sp.tickListStartedAt = startedAt
	// Retirements recorded after this snapshot need their own agent list.
	retired := maps.Clone(sp.st.retiredRouters)
	observed := maps.Clone(sp.st.Workers)
	settled := map[string]*Worker{}
	for name, w := range sp.st.Workers {
		if w.Status != "starting" {
			settled[name] = w
		}
	}
	fences := sp.tickAgentFencesLocked(observed)
	sp.mu.Unlock()
	list, answered, samples, listAt := sp.pollTickAgents(parent, startedAt, fences)
	if len(answered) == 0 {
		// The follow-up clock and the daily batch do not need a live pane.
		now := time.Now()
		if sp.s.herdr != nil {
			sp.startReceiptReconcile(parent, now, nil, sp.awayMachines(answered, now))
		}
		sp.mu.Lock()
		sp.expireAgentSwitchLocked(now)
		sp.housekeepWatchesLocked(now)
		sp.tickTaskFollowupsLocked(now, nil)
		sp.remindPendingLocked(now)
		sp.refreshTaskIndexDueLocked(now)
		sp.mu.Unlock()
		return
	}
	sp.mu.Lock()
	sp.tickListStartedAt = listAt
	sp.mu.Unlock()
	sp.push.watchForAnswered(list, sp.hasPushTargets(), answered)
	sp.finishLaunchCleanup(ctx, answered)
	sp.closeRetiredRouters(ctx, retired, list, answered)
	sp.startTellingCodexResumes(parent, list)
	live := sp.byName(list)
	if sample, ok := samples[fences.routerMachine]; ok && !sample.sampledAt.IsZero() && time.Since(sample.sampledAt) <= routerLiveCacheTTL {
		id := routerCacheIdentity{gen: fences.routerGen, machine: fences.routerMachine, name: fences.routerName,
			epoch: sample.epoch, closeSeq: sample.closeSeq}
		sp.recordRouterLive(id, live, answered, map[string]time.Time{id.machine: sample.sampledAt})
	}
	sp.closeRetiredRecoveryPanes(ctx, answered)
	go sp.closeFinishedKeptPanes(parent, maps.Clone(answered))
	unconfirmed := sp.findAbandonedLaunchPanes(ctx, settled, live, answered)
	sp.markCompacting(ctx, live)
	now := sp.now()
	away := sp.awayMachines(answered, now)
	sp.recoverDeliveries(ctx, away, live)
	sp.startReceiptReconcile(parent, now, sp.filteredLiveSnapshot(observed, live), maps.Clone(away))
	router := live[routerName]
	routerIdle := router.Status == "done" || router.Status == "idle"
	sp.mu.Lock()
	paused := sp.st.Settings.Paused
	sp.mu.Unlock()
	routerQuotaHandled := false
	if !paused {
		switch {
		case routerIdle:
			sp.routerSettled(ctx, router.Pane, router.Session)
		case router.Status == "blocked" && router.Pane != "":
			routerQuotaHandled = sp.checkRouterQuotaDialog(ctx, router)
		}
	}

	deliveries := map[string][]*Trigger{}
	// Extension settings can take the scheduler lock to resolve their machine.
	// Read the signed-in account before taking that lock.
	var docAccount string
	if sp.extHost() != nil {
		docAccount = sp.extHost().docAIAccount()
	}

	takeover := sp.s.ha.lastSwitch() // HA must be read outside the scheduler lock.
	sp.mu.Lock()
	sp.cleanupBlockedDialogsLocked(list, answered)
	if !sp.routerDebounceDueAt.IsZero() && !now.Before(sp.routerDebounceDueAt) {
		sp.routerDebounceDueAt = time.Time{}
	}
	paused = sp.st.Settings.Paused
	if paused {
		sp.expireAgentSwitchLocked(now)
	} else if !sp.routerLaunching && !sp.routerRestarting && sp.routerSwitch == nil {
		if err := sp.queueRouterHandoffLocked(router.Pane); err != nil {
			log.Printf("queue Router handoff: %v", err)
		}
	}
	turn := sp.routerTurn
	// 1. Timers → triggers.
	for _, t := range sp.st.Timers {
		if t.DecisionID != "" {
			if t.isActive() && !t.NextRun.After(now) {
				if err := sp.fireAutoPickTimerLocked(t, now); err != nil {
					log.Printf("auto-pick timer %s: %v", t.ID, err)
				}
			}
			continue
		}
		if t.isActive() && !t.NextRun.After(now) {
			if t.WakeOn != nil || t.LinkedWatchID != "" {
				sp.fireWatchTimerTimeoutLocked(t, now)
				continue
			}
			sp.fireTimerLocked(t, now)
		}
	}
	sp.housekeepWatchesLocked(now)
	sp.remindPendingLocked(now)
	// 2. Worker lifecycle → triggers for the router.
	live, unconfirmed = sp.filterTickLiveLocked(observed, settled, live, unconfirmed)
	fin, dead, resumes, noAgentChecks := sp.tickWorkersWithSamplesLocked(now, paused, settled, live, answered, unconfirmed, away, samples)
	sp.settleConvErrorsLocked(now)
	sp.tickTaskFollowupsLocked(now, answered)
	sp.refreshTaskIndexDueLocked(now)
	// Retry held self @-mention wakes whose finalization previously failed to
	// persist, so an I/O hiccup does not park an explicit wake until restart.
	sp.retryReadyHeldSelfMentionsLocked()
	// 3. Route queued triggers to sessions: subscribed workers first (fast path), router otherwise.
	privateDeliveryReady := sp.wbAskDeliveryReady(live[routerName].Pane)
	type docTurn struct {
		thread string
		owner  bool // the owner and everyone else have their own assistants
	}
	docTurns := map[docTurn]bool{}
	var pendingMediaIDs, expiredMediaIDs, canceledDraftIDs []string
	releaseStash := sp.notifyStashReleaseLocked()
	for _, t := range sp.st.Triggers {
		if !paused && t.Status == "failed" && t.ConvCapacityNotified {
			sp.notifyCapacityFailureLocked(t)
		}
		if t.Status != "queued" || (t.Receipt != nil && t.Receipt.State == "launching") {
			continue
		}
		if isRouterHandoff(t) && (turn == nil || t.ID != turn.Handoff) {
			if len(t.Deliveries) == 0 {
				t.Status = "ignored"
				sp.changed()
			}
			continue
		}
		if t.Source == wbAskSource && !privateDeliveryReady {
			continue // wait without delaying the Router's other events
		}
		if r := t.Receipt; r != nil && r.Target != routerName && !r.RoutedBack {
			if w := sp.st.Workers[r.Target]; w != nil && (w.CreatedAt.After(t.At) || w.Machine != r.Machine) && len(t.Deliveries) == 0 {
				sp.unavailableReceiptsLocked([]*Trigger{t}, "原会话已退出", "")
				if t.Status != "queued" || !t.Receipt.RoutedBack {
					continue
				}
			}
		}
		if t.WorkerDecision != "" && len(t.Deliveries) == 0 {
			if !sp.workerDecisionCurrentLocked(t) {
				t.Status, t.CancelReason = "ignored", workerDecisionClosed
				sp.changed()
				continue
			}
			if sp.workerDecisionPendingLocked(t) {
				continue
			}
		}
		if sp.taskTriggerDeferredLocked(t) {
			continue
		}
		if !sp.taskTriggerCurrentLocked(t) || !sp.autoPickTriggerCurrentLocked(t) {
			t.Status = "ignored"
			sp.changed()
			continue
		}
		if t.Source == larkBotSource && sp.extHost() != nil && sp.extHost().larkBindingForThread(t.Thread) != nil {
			sp.syncLarkBotRouteLocked(t)
		}
		policy, policyErr := sp.draftPolicyTriggerLocked(t)
		if policyErr != nil {
			// Storage trouble must not cancel the continuation: leave it
			// queued so a later tick re-reads the original request.
			log.Printf("read draft policy for trigger %s, skip this tick: %v", t.ID, policyErr)
			continue
		}
		if policy == nil {
			if id := sp.cancelLarkDeliveryLocked(t); id != "" {
				canceledDraftIDs = append(canceledDraftIDs, id)
			}
			continue
		}
		if req := policy.LarkRequest; req != nil && req.Doc != nil {
			if docAccount == "" {
				continue
			}
			if docAccount != req.Doc.Source.Account {
				if id := sp.cancelLarkDeliveryLocked(t); id != "" {
					canceledDraftIDs = append(canceledDraftIDs, id)
				}
				continue
			}
		}
		if _, ok := sp.larkDeliveryLockedWithSnapshot(policy, nil); !ok {
			if id := sp.cancelLarkDeliveryLocked(t); id != "" {
				canceledDraftIDs = append(canceledDraftIDs, id)
			}
			continue
		}
		if policy.effectiveExtSource() == larkBotSource && sp.extHost() != nil {
			botThread := policy.effectiveExtThread()
			if sp.extHost().larkBindingForThread(botThread) == nil {
				continue // reconnect first so queued requests can be rechecked against the owner
			}
		}
		if len(t.LarkMediaRefs) > 0 && len(t.Deliveries) == 0 {
			if !paused && t.larkMediaRetryExpired(now) {
				if sp.failPendingLarkMediaLocked("", t) {
					expiredMediaIDs = append(expiredMediaIDs, t.ID)
				}
				continue
			}
			if !paused {
				pendingMediaIDs = append(pendingMediaIDs, t.ID)
			}
			continue
		}
		if req := t.LarkRequest; t.WaitForConvWorker && t.Source == larkSource && req != nil && req.Doc != nil {
			key := docTurn{t.Thread, req.Actor == larkOwner}
			if docTurns[key] {
				continue // an alias change applies in request order
			}
			docTurns[key] = true
		}
		if !sp.routeExtensionLocked(t, live, away, paused, takeover) {
			continue
		}
		if len(t.Targets) == 0 {
			if t.Source != "worker" && t.Source != "chat" {
				if th := sp.st.Threads[t.Thread]; th != nil {
					if slices.ContainsFunc(th.Subscribers, func(sub string) bool {
						w := sp.st.Workers[sub]
						return sub != t.From && w != nil && !w.Ended && w.stopping
					}) {
						continue // wait before assigning any of this event's subscribers
					}
					for _, sub := range th.Subscribers {
						if w := sp.st.Workers[sub]; w != nil && !w.Ended && sub != t.From {
							t.Targets = append(t.Targets, sub)
						}
					}
				}
			}
			if len(t.Targets) == 0 {
				t.Targets = []string{routerName}
			}
		}
		for _, target := range t.Targets {
			if target == routerName && t.HoldForHuman && !releaseStash {
				continue
			}
			if target != routerName && sp.isPendingStartingRecoveryLocked(sp.st.Workers[target]) {
				continue
			}
			if _, pending := t.Deliveries[target]; !pending && !sp.deliveryBlockedLocked(target, "", t) {
				deliveries[target] = append(deliveries[target], t)
			}
		}
	}
	sp.pruneRejectedDeliveriesLocked()
	turn = sp.routerTurn
	// Persist the state that produced these triggers before sending them.
	// The delivery journal alone cannot preserve an advanced timer or the ID sequence.
	if !paused && len(deliveries) > 0 {
		if err := sp.flushLocked(); err != nil {
			log.Printf("save delivery queue: %v", err)
			clear(deliveries)
		}
	}
	routerAlive := router.Pane != ""
	if routerAlive && sp.listedRouterPaneLocked() == router.Pane {
		sp.routerMissingPaneWarnKey = ""
	}
	sp.mu.Unlock()

	if sp.s != nil && sp.extHost() != nil {
		for _, draftID := range canceledDraftIDs {
			sp.extHost().completeDraft(draftID, "", draftAuthCanceled)
		}
	}
	for _, trigID := range expiredMediaIDs {
		sp.clearMediaFetchBackoff(trigID)
	}
	if !paused {
		for _, trigID := range pendingMediaIDs {
			sp.maybeStartTriggerMediaFetch(trigID, now)
		}
	}

	// Worker completion summaries need file/screen IO: do it outside the lock.
	var dialogs sync.WaitGroup
	for _, f := range fin {
		switch {
		case len(f.evidence) > 0:
			for _, job := range f.evidence {
				dialogs.Go(func() { sp.captureWorkerDeliveryEvidence(ctx, job, now) })
			}
		case f.blocked:
			dialogs.Go(func() { sp.workerSettled(ctx, f.w, true) })
		case f.exited:
			sp.settleExitedConvTurn(ctx, f.w)
		case f.draft != "":
			sp.finishDraftTurn(ctx, f.w, f.draft, f.interrupted)
		default:
			sp.workerSettled(ctx, f.w, false)
			dialogs.Go(func() { sp.inspectWorkerTurnOutcome(ctx, f.w) })
		}
	}
	dialogs.Wait()
	for _, nc := range noAgentChecks {
		if sp.handleNoAgentTimeout(ctx, nc, now) {
			sp.workerDead(ctx, nc.w)
		}
	}
	for _, w := range dead {
		sp.workerDead(ctx, w)
	}
	sp.finishBotAgentRetirements(ctx, answered)
	sp.sendConvProgress()
	// Self-heal workers whose live process lost its permission bypass flags
	// in a herdr restart, before deliveries can hit their unapproved prompts.
	sp.reconcileWorkerBypassFlags(ctx, live)

	if paused {
		if sp.handingOver() {
			sp.checkHandover(ctx, live, answered, false)
		}
		return
	}
	sp.startAutoApproveOtherPanes(parent, list, router.Pane)
	var resuming sync.WaitGroup
	for _, w := range resumes {
		resuming.Go(func() { sp.resumeWorker(ctx, w) })
	}
	resuming.Wait()

	if !sp.routerFallbackBlocksDelivery() && !routerAlive && turn != nil && !turn.emptyTerminalRegion() && !away[machineOf(turn.Pane)] && !away[sp.targetMachine(routerName)] && !unconfirmed[routerName] && !sp.dreaming() {
		sp.ensureRouter(ctx) // the ledger itself is waiting work
	}

	// 4. Deliver batches to free sessions, side by side: each one is a send
	// and a read back across the internet, with its own time.
	var sending sync.WaitGroup
	var probing []workerCompactTickPending
	routerDialogChecked := false
	for target, list := range deliveries {
		if target != routerName && (sp.isPendingStartingRecovery(target) || sp.workerCompactInFlight(target) || sp.isBypassRelaunching(target)) {
			continue // hold the batch; the relaunch restores the pane shortly
		}
		if target == routerName && (sp.routerFallbackBlocksDelivery() || sp.handingOver() || sp.dreaming()) {
			continue // events wait for the fresh session
		}
		a, alive := live[target]
		if !alive {
			if unconfirmed[target] || away[sp.targetMachine(target)] {
				continue // delivered as soon as its computer answers again
			}
			if target == routerName {
				sp.warnMissingRouterPane(len(list))
				sp.ensureRouter(ctx)
			} else {
				sp.rerouteToRouter(target, list)
			}
			continue
		}
		if target == routerName && turn != nil && !turn.acceptsDelivery(a.Pane, routerIdle) {
			continue // settle or recover the current turn before starting another
		}
		if target == routerName && a.Status == "blocked" {
			sp.trustOwnDir(ctx, a.Pane)
			routerDialogChecked = true
		}
		if target != routerName && a.Status != compacting {
			sp.clearWorkerCompactBypass(target, a.Pane)
		}
		// Never type over a dialog or into an agent that's still starting.
		// Claude and Codex accept chat, worker questions and reply watches mid-turn. The agy
		// Router takes its next batch after the current turn.
		if a.stillStarting() || a.Kind == "" || (a.Status == compacting && (target == routerName || !sp.workerCompactBypassCompacting(target, a.Pane))) || a.Status == "blocked" || (!a.Ready && a.Status == "unknown") {
			continue
		}
		midTurn := false
		if a.Status == "working" {
			if w := settled[target]; w != nil && (strings.HasPrefix(w.Conv, convID(larkxID, "")) || strings.HasPrefix(w.Conv, convID(larkBotID, ""))) {
				continue // a dedicated Feishu agent finishes its turn before the next request
			}
			if target == routerName {
				if externalKinds[a.Kind] == "agy" {
					continue
				}
				sp.mu.Lock()
				if sp.privateAskPane == a.Pane {
					list = nil // finish the isolated Workbench turn first
				} else {
					list = sp.routerMidTurnLocked(list, releaseStash)
					midTurn = len(list) > 0 && routerPriorityEvent(list[0])
				}
				sp.mu.Unlock()
			} else {
				list = withoutLarkRequests(list)
			}
			if len(list) == 0 {
				continue
			}
		}
		if target == routerName {
			if !routerIdle && a.Status != "working" {
				list = slices.DeleteFunc(slices.Clone(list), (*Trigger).scopedDraft)
				if len(list) == 0 {
					continue
				}
			}
			if wait := sp.routerDebounceRemaining(list, now); wait > 0 {
				sp.mu.Lock()
				sp.scheduleRouterDebounceWakeLocked(wait, now)
				sp.mu.Unlock()
				continue
			}
		}
		if target != routerName {
			if job, handled := sp.startWorkerAutoCompactProbe(parent, target, a, list); handled {
				if job != nil {
					probing = append(probing, workerCompactTickPending{target: target, list: list, job: job})
				}
				continue
			}
		}
		sending.Add(1)
		go func() {
			defer sending.Done()
			wait := deliverWait
			if midTurn {
				wait = routerMidTurnWait
			}
			dctx, cancel := context.WithTimeout(parent, wait)
			defer cancel()
			sp.deliverBatch(dctx, target, list, deliveryOptions{midTurn: midTurn})
		}()
	}
	sp.joinFastWorkerCompactProbes(parent, probing, &sending)
	if r, alive := live[routerName]; !routerDialogChecked && !routerQuotaHandled && !sp.routerFallbackBlocksDelivery() && alive && r.Pane != "" && r.Status == "blocked" {
		sending.Go(func() { sp.autoSkipRouterUpdate(ctx, r.Pane) })
	}
	sending.Wait()

	sp.checkHandover(ctx, live, answered, len(deliveries[routerName]) > 0)
	sp.checkDream(ctx, live, answered, len(deliveries[routerName]) > 0)
	sp.tickManagedWorktrees(parent, answered, now)

	// 5. Watchdog, resource guard and idle worker GC.
	sp.watchdog(ctx, live, routerAlive)
	sp.maybeRunResourceGuard(parent, live, answered, now)
	sp.maybeRunWorkerGC(parent, live, answered, now)
}

const (
	tickListWait      = 3 * time.Second
	routerMidTurnWait = 5 * time.Second  // includes attachment transfer and synchronous read-back
	deliverWait       = 30 * time.Second // a send, read back, and its retries
	// awayGrace: how long a computer that doesn't answer (reconnecting,
	// hanging) pauses delivery rerouting, receipt timeouts, router failover,
	// and task offline notices. Workers themselves are only marked gone after
	// their own machine answers and confirms the pane is absent.
	awayGrace = 2 * time.Minute
)

// agentsListed is the agent list with the computers that answered.
func (sp *Super) agentsListed(ctx context.Context) ([]Agent, map[string]bool, bool) {
	if sp.s == nil || sp.s.herdr == nil {
		return nil, nil, false
	}
	list, answered, err := sp.s.herdr.AgentsListed(ctx)
	return list, answered, err == nil
}

// awayMachines is the computers that didn't answer this list (or aren't
// connected, as after a hub restart), for less than awayGrace so far.
func (sp *Super) awayMachines(answered map[string]bool, now time.Time) map[string]bool {
	ids := map[string]bool{}
	for _, m := range sp.s.herdr.Machines() {
		ids[m.ID] = true
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.st.Workers {
		if !w.Ended {
			ids[w.Machine] = true
		}
	}
	ids[sp.routerMachineLocked()] = true
	for _, t := range sp.st.Triggers {
		for _, attempt := range t.Deliveries {
			ids[machineOf(attempt.Pane)] = true
		}
	}
	away := map[string]bool{}
	for id := range sp.unanswered {
		if !ids[id] || answered[id] {
			delete(sp.unanswered, id)
		}
	}
	for id := range ids {
		if answered[id] {
			continue
		}
		since, ok := sp.unanswered[id]
		if !ok {
			sp.unanswered[id], since = now, now
		}
		away[id] = now.Sub(since) < awayGrace
	}
	return away
}

// fireTimerLocked queues a due ordinary timer's event and schedules its next run.
func (sp *Super) fireTimerLocked(t *Timer, now time.Time) {
	at := now
	t.LastRun = &at
	t.advance(now)
	// A firing main-thread timer is scheduled activity on its topic:
	// reopen a manually closed topic before the trigger is queued. The
	// marker is flushed with the state save; trigger delivery also writes
	// the removal inside its own transaction (commitTriggerProgressLocked).
	if isMainThread(t.Thread) {
		sp.reopenManualCloseLocked(cleanTopic(t.Topic))
	}
	tr, th := sp.prepareTriggerLocked("timer", t.Thread, t.ID, t.Text, "", t.Target, t.ID)
	tr.Title, tr.LarkRequestTrigger = t.displayTitle(), t.LarkRequestTrigger
	sp.publishTriggerLocked(tr, th)
	sp.recordTimerRunStartLocked(t, tr, now)
}
