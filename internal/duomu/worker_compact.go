package duomu

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	defaultWorkerCompactPct = 80
	workerCompactCommand    = "/compact"
)

// Tunable durations for pre-send worker auto-compaction (overridden in tests).
var (
	workerCompactCooldown       = 5 * time.Minute
	workerCompactPassTTL        = 5 * time.Second
	workerCompactTimeout        = 45 * time.Second
	workerCompactProbeWait      = 2 * time.Second
	workerCompactTickProbeGrace = 40 * time.Millisecond
	workerCompactSubmitWait     = 10 * time.Second
	workerCompactPoll           = 500 * time.Millisecond
)

var (
	claudeCompactDoneRe = regexp.MustCompile(`(?im)(?:conversation compacted|compacted\s*\()`)
	codexCompactDoneRe  = regexp.MustCompile(`(?im)context compacted`)
	agyCompactDoneRe    = regexp.MustCompile(`(?im)conversation compacted`)
	compactFailedRe     = regexp.MustCompile(`(?im)(?:error compacting|compaction failed|nothing to compact|auto-?compact(?:ing)? (?:is )?disabled)`)
)

type workerCompactOutcome int

const (
	compactOutcomeCompleted workerCompactOutcome = iota
	compactOutcomeTimedOut
	compactOutcomeFailed
	compactOutcomeSubmitFailed
	compactOutcomePreflightFailed
	compactOutcomeBusy
	compactOutcomeDialog
	compactOutcomeIdentityChanged
	compactOutcomeStopped
)

type workerCompactState struct {
	pane             string
	createdAt        time.Time
	active           bool // single-flight owner (probe + compact + handoff)
	compacting       bool // actively executing `/compact` (suppresses tick turn-settle)
	bypassCompacting bool // allow fallback delivery even if stale compacting footer persists after timeout
	done             chan struct{}
	cancel           context.CancelFunc
	startedAt        time.Time
	lastAt           time.Time // cooldown anchor after a compact attempt or preflight failure
	passUntil        time.Time // short skip window after probing below threshold or identity change
	doneAt           time.Time // timestamp when `/compact` finished, guards stale tick snapshots
}

func (st *workerCompactState) matches(createdAt time.Time, pane string) bool {
	return st != nil && st.createdAt.Equal(createdAt) && st.pane == pane
}

type workerCompactJob struct {
	target     string
	pane       string
	workerKind string
	liveKind   string
	liveStatus string
	session    string
	cwd        string
	thread     string
	topic      string
	createdAt  time.Time
	threshold  int
	worker     *Worker
	state      *workerCompactState
	flowCtx    context.Context
	flowCancel context.CancelFunc
	timeout    time.Duration
	probeWait  time.Duration
	submitWait time.Duration
	poll       time.Duration
	probeReady chan bool // buffered(1): true if fast below-threshold probe handed back to tick(); false if async
	detached   bool      // protected by sp.mu: tick() moved on after workerCompactTickProbeGrace
	syncHanded bool      // protected by sp.mu: goroutine handed delivery back to tick()
}

type workerPaneSnapshot struct {
	kind    string
	status  string
	session string
	seq     uint64
	compSeq uint64
	screen  string
}

// workerSupportsAutoCompact reports whether kind is a confirmed agent engine
// with native `/compact` support (commands_builtin.go). Unknown or unsupported
// kinds must return false so `/compact` is never sent as a regular prompt.
func workerSupportsAutoCompact(kind string) bool {
	switch externalKinds[kind] {
	case "claude", "codex", "agy":
		return true
	default:
		return false
	}
}

// resolveCompactKind validates the live pane kind when known and otherwise
// falls back to the worker's configured kind. A known unsupported live kind
// always rejects compaction even if the worker record says otherwise.
func resolveCompactKind(liveKind, workerKind string) string {
	if liveKind != "" {
		k := externalKinds[liveKind]
		if !workerSupportsAutoCompact(k) {
			return ""
		}
		return k
	}
	k := externalKinds[workerKind]
	if !workerSupportsAutoCompact(k) {
		return ""
	}
	return k
}

// workerCompactAtLocked returns the context usage percentage that triggers
// pre-send `/compact` for workers; 0 means disabled.
func (sp *Super) workerCompactAtLocked() int {
	switch p := sp.st.Settings.WorkerCompactPct; {
	case p < 0:
		return 0
	case p == 0:
		return defaultWorkerCompactPct
	default:
		return p
	}
}

func (sp *Super) workerCompactInFlight(name string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	st := sp.workerCompacts[name]
	return st != nil && st.active
}

// workerCompactBypassCompacting reports whether a timed-out pre-send compact
// on target's pane authorized bypassing a lingering compacting footer so
// queued messages can still enter the read-back delivery channel.
func (sp *Super) workerCompactBypassCompacting(name, pane string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.st.Workers[name]
	if w == nil {
		return false
	}
	st := sp.workerCompacts[name]
	return st.matches(w.CreatedAt, pane) && st.bypassCompacting
}

func (sp *Super) clearWorkerCompactBypass(name, pane string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.st.Workers[name]
	if w == nil {
		return
	}
	if st := sp.workerCompacts[name]; st.matches(w.CreatedAt, pane) && st.bypassCompacting {
		st.bypassCompacting = false
	}
}

func (sp *Super) clearWorkerCompactBypassLocked(name string) {
	if st := sp.workerCompacts[name]; st != nil && st.bypassCompacting {
		st.bypassCompacting = false
	}
}

// workerCompactBlocksTickLocked reports whether tickWorkersLocked should skip
// settling w because a pre-send compaction is active or finished after the
// current tick's agent list snapshot began.
func (sp *Super) workerCompactBlocksTickLocked(w *Worker, pane string, now time.Time) bool {
	if w == nil {
		return false
	}
	st := sp.workerCompacts[w.Name]
	if !st.matches(w.CreatedAt, pane) {
		return false
	}
	listAt := sp.tickListStartedAt
	if listAt.IsZero() {
		listAt = now
	}
	return st.compacting || (!st.doneAt.IsZero() && listAt.Before(st.doneAt))
}

func (sp *Super) clearWorkerCompactLocked(name string) {
	st := sp.workerCompacts[name]
	if st == nil {
		return
	}
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	delete(sp.workerCompacts, name)
}

type workerCompactTickPending struct {
	target string
	list   []*Trigger
	job    *workerCompactJob
}

// startWorkerAutoCompactProbe performs only fast in-memory checks under sp.mu
// during Super.tick(). When target is eligible for a context usage probe, it
// claims the per-worker single-flight slot and starts the probe/compact
// goroutine. Fast below-threshold probes can be joined briefly via
// joinFastWorkerCompactProbes; slow probes and triggered compactions detach so
// tick() never stalls Router delivery, handover, dream, or the watchdog.
func (sp *Super) startWorkerAutoCompactProbe(parent context.Context, target string, live liveAgent, list []*Trigger) (*workerCompactJob, bool) {
	if target == routerName || len(list) == 0 || sp.s == nil || sp.s.herdr == nil {
		return nil, false
	}
	ordered := append([]*Trigger(nil), list...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].At.Before(ordered[j].At) })

	job, waitCh := sp.claimWorkerCompactFlow(parent, target, live.Pane, live, ordered, true)
	if waitCh != nil {
		return nil, true // another probe/compact flow is already active for this worker
	}
	if job == nil {
		return nil, false
	}
	job.probeReady = make(chan bool, 1)
	go sp.runWorkerAutoCompactFlow(job, true)
	return job, true
}

// joinFastWorkerCompactProbes waits up to one shared tick-wide grace window
// (workerCompactTickProbeGrace) for freshly launched probes to settle. Fast
// below-threshold probes hand back synchronously into sending so ordinary
// deliveries still complete within the current tick; slow probes or triggered
// compactions detach cleanly and deliver asynchronously once ready.
func (sp *Super) joinFastWorkerCompactProbes(parent context.Context, pending []workerCompactTickPending, sending *sync.WaitGroup) {
	if len(pending) == 0 {
		return
	}
	startSync := func(p workerCompactTickPending) {
		sending.Add(1)
		go func() {
			defer sending.Done()
			dctx, cancel := context.WithTimeout(parent, deliverWait)
			defer cancel()
			sp.deliverWithoutCompact(dctx, p.target, p.list)
		}()
	}

	timer := time.NewTimer(workerCompactTickProbeGrace)
	defer timer.Stop()

	detachFrom := len(pending)
	for i, p := range pending {
		select {
		case syncOK := <-p.job.probeReady:
			if syncOK {
				startSync(p)
			}
		case <-timer.C:
			detachFrom = i
		case <-parent.Done():
			detachFrom = i
		}
		if detachFrom < len(pending) {
			break
		}
	}
	for i := detachFrom; i < len(pending); i++ {
		p := pending[i]
		sp.mu.Lock()
		handed := p.job.syncHanded
		if !handed {
			p.job.detached = true
		}
		sp.mu.Unlock()
		if handed {
			startSync(p)
		}
	}
}

// ensureWorkerCompacted runs pre-send auto-compaction synchronously for direct
// deliver() callers, deduplicating concurrent deliveries to the same worker.
func (sp *Super) ensureWorkerCompacted(ctx context.Context, target, pane string, list []*Trigger) {
	if target == routerName || len(list) == 0 || sp.s == nil || sp.s.herdr == nil {
		return
	}
	job, waitCh := sp.claimWorkerCompactFlow(ctx, target, pane, liveAgent{}, list, false)
	if waitCh != nil {
		select {
		case <-waitCh:
		case <-ctx.Done():
		}
		return
	}
	if job == nil {
		return
	}
	sp.runWorkerAutoCompactFlow(job, false)
}

// claimWorkerCompactFlow performs pure in-memory eligibility checks and
// atomically claims the per-worker single-flight slot under sp.mu.
func (sp *Super) claimWorkerCompactFlow(parent context.Context, target, pane string, live liveAgent, list []*Trigger, checkBatch bool) (*workerCompactJob, <-chan struct{}) {
	if target == routerName || len(list) == 0 {
		return nil, nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()

	if sp.deliveryAwaitingReadBackLocked(target, "") {
		return nil, nil
	}
	batch := list
	if checkBatch {
		var retrying bool
		batch, retrying = sp.pendingRejectedDeliveryLocked(target, list)
		batch, _ = deliveryBatch(batch, target)
		if retrying || len(batch) == 0 {
			return nil, nil
		}
	}
	if batch[0].Source == wbAskSource {
		return nil, nil
	}
	threshold := sp.workerCompactAtLocked()
	w := sp.st.Workers[target]
	if threshold <= 0 || w == nil || w.Ended || w.Stopped || w.stopping {
		return nil, nil
	}
	pane = cmp.Or(pane, live.Pane, w.PaneID)
	if pane == "" {
		return nil, nil
	}
	if live.Status != "" && live.Status != "idle" && live.Status != "done" {
		return nil, nil
	}
	workerKind := w.Kind
	resolved := ""
	if live.Kind != "" {
		resolved = resolveCompactKind(live.Kind, workerKind)
		if resolved == "" {
			return nil, nil
		}
	} else if workerKind != "" && !workerSupportsAutoCompact(workerKind) {
		return nil, nil
	}
	createdAt := w.CreatedAt
	session := cmp.Or(live.Session, w.Session)

	if st := sp.workerCompacts[target]; st.matches(createdAt, pane) {
		if st.active {
			return nil, st.done
		}
		now := sp.now()
		if !st.lastAt.IsZero() && now.Sub(st.lastAt) < workerCompactCooldown {
			return nil, nil
		}
		if !st.passUntil.IsZero() && now.Before(st.passUntil) {
			return nil, nil
		}
	}

	// Fast-path: a brand-new non-resumed worker receiving its initial system
	// brief has no prior conversation to compact (`spawn --resume` always carries
	// a session ID). Likewise a local Claude worker with no session ID has no
	// transcript to probe.
	if session == "" && len(batch) == 1 && batch[0].Source == "system" {
		return nil, nil
	}
	if sp.workerUsageFn == nil && machineOf(pane) == "" && resolved == "claude" && session == "" {
		return nil, nil
	}

	if sp.workerCompacts == nil {
		sp.workerCompacts = map[string]*workerCompactState{}
	}
	flowCtx, flowCancel := context.WithCancel(parent)
	st := &workerCompactState{
		pane:      pane,
		createdAt: createdAt,
		active:    true,
		done:      make(chan struct{}),
		cancel:    flowCancel,
		startedAt: sp.now(),
	}
	sp.workerCompacts[target] = st
	return &workerCompactJob{
		target:     target,
		pane:       pane,
		workerKind: workerKind,
		liveKind:   live.Kind,
		liveStatus: live.Status,
		session:    session,
		cwd:        w.Cwd,
		thread:     w.Thread,
		topic:      w.Topic,
		createdAt:  createdAt,
		threshold:  threshold,
		worker:     w,
		state:      st,
		flowCtx:    flowCtx,
		flowCancel: flowCancel,
		timeout:    workerCompactTimeout,
		probeWait:  workerCompactProbeWait,
		submitWait: workerCompactSubmitWait,
		poll:       workerCompactPoll,
	}, nil
}

// tryHandBackSync hands a no-compact probe back to tick() for synchronous
// delivery when tick() is still inside its brief probe grace window. It
// returns false if tick() already detached, so the caller delivers async.
func (sp *Super) tryHandBackSync(job *workerCompactJob) bool {
	if job.probeReady == nil {
		return false
	}
	sp.mu.Lock()
	if job.detached {
		sp.mu.Unlock()
		return false
	}
	job.syncHanded = true
	if sp.workerCompacts[job.target] == job.state {
		job.state.active = false
		job.state.compacting = false
		job.state.cancel = nil
	}
	close(job.state.done)
	sp.mu.Unlock()
	job.probeReady <- true
	return true
}

// runWorkerAutoCompactFlow probes context usage, runs `/compact` when above
// threshold, and (when asyncHandoff is true) either hands fast no-compact
// probes back to tick() or immediately hands queued triggers to the normal
// read-back delivery channel on completion, skip, or fallback.
func (sp *Super) runWorkerAutoCompactFlow(job *workerCompactJob, asyncHandoff bool) {
	released := false
	notifiedProbe := false
	notifyProbeAsync := func() {
		if job.probeReady != nil && !notifiedProbe {
			notifiedProbe = true
			job.probeReady <- false
		}
	}
	handOffNoCompact := func() {
		if asyncHandoff && job.flowCtx.Err() == nil {
			if sp.tryHandBackSync(job) {
				released = true
				notifiedProbe = true
				return
			}
			notifyProbeAsync()
			sp.deliverQueuedWorkerNow(job.flowCtx, job)
		}
	}
	defer func() {
		job.flowCancel()
		notifyProbeAsync()
		if !released {
			sp.mu.Lock()
			if sp.workerCompacts[job.target] == job.state {
				job.state.active = false
				job.state.compacting = false
				job.state.cancel = nil
			}
			close(job.state.done)
			sp.mu.Unlock()
			if asyncHandoff {
				sp.wakeRouterLoop()
			}
		}
	}()

	// Step 1: resolve live engine/status/session (if unknown) and probe usage.
	probeCtx, cancelProbe := context.WithTimeout(job.flowCtx, job.probeWait)
	liveKind, liveStatus, session := job.liveKind, job.liveStatus, job.session
	if liveKind == "" || liveStatus == "" {
		var info struct {
			Agent Agent `json:"agent"`
		}
		if err := sp.s.herdr.Call(probeCtx, "agent.get", map[string]any{"target": job.pane}, &info); err != nil {
			cancelProbe()
			sp.finishCompactPhase(job, compactOutcomePreflightFailed, "", 0)
			handOffNoCompact()
			return
		}
		liveKind = deref(info.Agent.Agent)
		liveStatus = info.Agent.AgentStatus
		if session == "" && info.Agent.Session != nil {
			session = sessionID(info.Agent.Session.Kind, info.Agent.Session.Value)
		}
	}
	probedKind := resolveCompactKind(liveKind, job.workerKind)
	if probedKind == "" || (liveStatus != "idle" && liveStatus != "done") {
		cancelProbe()
		sp.markCompactPass(job)
		handOffNoCompact()
		return
	}

	usage := sp.readWorkerContextUsage(probeCtx, probedKind, job.pane, session, job.cwd)
	cancelProbe()
	if job.flowCtx.Err() != nil {
		return
	}
	pct := usage.Pct()
	if usage.Window <= 0 || usage.Used <= 0 || pct < job.threshold {
		sp.markCompactPass(job)
		handOffNoCompact()
		return
	}

	// Re-check live settings and worker generation before entering `/compact`.
	sp.mu.Lock()
	cur, sameGen := sp.workerMatchesGenerationLocked(job.target, job.worker, job.createdAt)
	threshold := sp.workerCompactAtLocked()
	if !sameGen || cur.Ended || cur.Stopped || cur.stopping || (cur.PaneID != "" && cur.PaneID != job.pane) {
		sp.mu.Unlock()
		return
	}
	if threshold <= 0 || pct < threshold {
		sp.mu.Unlock()
		sp.markCompactPass(job)
		handOffNoCompact()
		return
	}
	if sp.workerCompacts[job.target] == job.state {
		job.state.compacting = true
	}
	sp.mu.Unlock()
	notifyProbeAsync()

	// Step 2: execute `/compact` with bounded timeout and strict identity & completion checks.
	outcome, finalStatus, finalCompSeq := sp.executeWorkerAutoCompact(job, probedKind, session, pct, threshold)
	sp.finishCompactPhase(job, outcome, finalStatus, finalCompSeq)

	// Step 3: hand queued triggers directly to the read-back delivery channel
	// unless the worker stopped or surfaced an interactive dialog.
	if asyncHandoff && job.flowCtx.Err() == nil && outcome != compactOutcomeStopped && outcome != compactOutcomeDialog {
		sp.deliverQueuedWorkerNow(job.flowCtx, job)
	}
}

func (sp *Super) markCompactPass(job *workerCompactJob) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.workerCompacts[job.target] == job.state {
		job.state.compacting = false
		job.state.passUntil = sp.now().Add(workerCompactPassTTL)
	}
}

func (sp *Super) finishCompactPhase(job *workerCompactJob, outcome workerCompactOutcome, finalStatus string, finalCompSeq uint64) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	if sp.workerCompacts[job.target] == job.state {
		job.state.compacting = false
		job.state.doneAt = now
		switch outcome {
		case compactOutcomeCompleted, compactOutcomeFailed, compactOutcomeSubmitFailed, compactOutcomePreflightFailed, compactOutcomeBusy:
			job.state.lastAt = now
		case compactOutcomeTimedOut:
			job.state.lastAt = now
			job.state.bypassCompacting = true
		case compactOutcomeIdentityChanged, compactOutcomeDialog:
			job.state.passUntil = now.Add(workerCompactPassTTL)
		}
	}
	if outcome == compactOutcomeCompleted {
		if w, ok := sp.workerMatchesGenerationLocked(job.target, job.worker, job.createdAt); ok && !w.Ended && !w.Stopped {
			if finalStatus == "idle" || finalStatus == "done" {
				w.Status = finalStatus
			}
			if finalCompSeq > w.CompletionSeq {
				w.CompletionSeq = finalCompSeq
				sp.dirty = true
			}
		}
	}
}

func (sp *Super) deliverQueuedWorkerNow(flowCtx context.Context, job *workerCompactJob) {
	sp.mu.Lock()
	if sp.st.Settings.Paused || sp.deliveryAwaitingReadBackLocked(job.target, "") {
		sp.mu.Unlock()
		return
	}
	w, sameGen := sp.workerMatchesGenerationLocked(job.target, job.worker, job.createdAt)
	if !sameGen || w.Ended || w.Stopped || w.stopping {
		sp.mu.Unlock()
		return
	}
	var queued []*Trigger
	for _, t := range sp.st.Triggers {
		if t.Status == "queued" && (t.Receipt == nil || t.Receipt.State != "launching") &&
			slices.Contains(t.Targets, job.target) && t.Deliveries[job.target].Pane == "" {
			queued = append(queued, t)
		}
	}
	sp.mu.Unlock()
	if len(queued) == 0 {
		return
	}
	dctx, cancel := context.WithTimeout(flowCtx, deliverWait)
	defer cancel()
	sp.deliverWithoutCompact(dctx, job.target, queued)
}

func (sp *Super) executeWorkerAutoCompact(job *workerCompactJob, probedKind, probedSession string, pct, threshold int) (workerCompactOutcome, string, uint64) {
	compactCtx, cancelCompact := context.WithTimeout(job.flowCtx, job.timeout)
	defer cancelCompact()
	started := time.Now()

	// Pre-submit verification: re-read fresh live pane state and confirm the
	// engine, session identity, and idle status still match the usage baseline.
	preCtx, cancelPre := context.WithTimeout(compactCtx, job.probeWait)
	before, ok := sp.readWorkerPaneSnapshot(preCtx, job.pane)
	cancelPre()
	if !ok {
		if job.flowCtx.Err() != nil {
			return compactOutcomeStopped, "", 0
		}
		log.Printf("worker %s: pre-send auto-compact skipped (pane unreadable); falling back to delivery", job.target)
		return compactOutcomePreflightFailed, "", 0
	}

	liveKind := resolveCompactKind(before.kind, "")
	if liveKind == "" || liveKind != probedKind {
		log.Printf("worker %s: pre-send auto-compact aborted (engine changed %s -> %q); falling back to delivery",
			job.target, probedKind, before.kind)
		return compactOutcomeIdentityChanged, "", 0
	}
	if probedSession != "" && before.session != "" && before.session != probedSession {
		log.Printf("worker %s: pre-send auto-compact aborted (session changed %s -> %s); falling back to delivery",
			job.target, probedSession, before.session)
		return compactOutcomeIdentityChanged, "", 0
	}
	if before.status == "blocked" || screenAsks(before.screen) {
		log.Printf("worker %s: pre-send auto-compact skipped (dialog active); awaiting dialog", job.target)
		return compactOutcomeDialog, "", 0
	}

	alreadyCompacting := screenCompacting(liveKind, before.screen)
	if !alreadyCompacting && ((before.status != "idle" && before.status != "done") || screenWorking(liveKind, before.screen)) {
		log.Printf("worker %s: pre-send auto-compact skipped (agent busy: kind=%s status=%s); falling back to delivery",
			job.target, liveKind, before.status)
		return compactOutcomeBusy, "", 0
	}

	beforeDone := compactDoneCount(liveKind, before.screen)
	beforeFailed := compactFailedCount(before.screen)
	finalStatus, finalCompSeq := before.status, before.compSeq

	if !alreadyCompacting {
		log.Printf("worker %s: pre-send auto-compact triggered (kind=%s usage=%d%% threshold=%d%% pane=%s)",
			job.target, liveKind, pct, threshold, job.pane)
		sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 上下文已达 %d%%，发前自动执行 /compact 压缩上下文", job.target, pct))

		submitCtx, cancelSubmit := context.WithTimeout(compactCtx, job.submitWait)
		err := sp.s.herdr.Prompt(submitCtx, job.pane, workerCompactCommand)
		cancelSubmit()
		if err != nil {
			if job.flowCtx.Err() != nil {
				return compactOutcomeStopped, "", 0
			}
			checkCtx, cancelCheck := context.WithTimeout(compactCtx, job.probeWait)
			afterErr, readOK := sp.readWorkerPaneSnapshot(checkCtx, job.pane)
			cancelCheck()
			if !readOK || resolveCompactKind(afterErr.kind, "") != liveKind || !screenCompacting(liveKind, afterErr.screen) {
				log.Printf("worker %s: pre-send /compact submit failed (%v); falling back to delivery", job.target, err)
				sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 自动压缩未生效，转入原消息投递回退", job.target))
				return compactOutcomeSubmitFailed, "", 0
			}
			alreadyCompacting = true
			finalStatus, finalCompSeq = afterErr.status, afterErr.compSeq
		}
	} else {
		log.Printf("worker %s: pre-send auto-compact joining in-progress compaction (kind=%s usage=%d%% pane=%s)",
			job.target, liveKind, pct, job.pane)
	}

	sawCompacting := alreadyCompacting

	for {
		if job.flowCtx.Err() != nil || !sp.workerMatchesGeneration(job.target, job.worker, job.createdAt) {
			return compactOutcomeStopped, "", 0
		}
		if compactCtx.Err() != nil {
			break
		}
		pollCtx, cancelPoll := context.WithTimeout(compactCtx, job.probeWait)
		snap, snapOK := sp.readWorkerPaneSnapshot(pollCtx, job.pane)
		cancelPoll()
		if snapOK {
			if resolveCompactKind(snap.kind, "") != liveKind ||
				(probedSession != "" && snap.session != "" && snap.session != probedSession) {
				log.Printf("worker %s: pre-send auto-compact aborted mid-wait (identity changed %s/%s -> %q/%s); falling back to delivery",
					job.target, liveKind, probedSession, snap.kind, snap.session)
				return compactOutcomeIdentityChanged, "", 0
			}
			finalStatus, finalCompSeq = snap.status, snap.compSeq
			if snap.status == "blocked" || screenAsks(snap.screen) {
				log.Printf("worker %s: pre-send auto-compact aborted (dialog appeared); awaiting dialog", job.target)
				return compactOutcomeDialog, "", 0
			}
			if compactFailedCount(snap.screen) > beforeFailed {
				elapsed := time.Since(started).Round(time.Millisecond)
				log.Printf("worker %s: pre-send auto-compact reported failure/no-op in %s (kind=%s); falling back to delivery",
					job.target, elapsed, liveKind)
				sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 自动压缩未生效，转入原消息投递回退", job.target))
				return compactOutcomeFailed, "", 0
			}
			compactingNow := screenCompacting(liveKind, snap.screen)
			workingNow := snap.status == "working" || screenWorking(liveKind, snap.screen)
			if compactingNow {
				sawCompacting = true
			} else if !workingNow && (snap.status == "idle" || snap.status == "done") {
				// Require verifiable completion evidence from this same session's
				// baseline: advanced CompletionSeq, attributable engine completion
				// notice, or an observed compacting footer settling back to idle.
				if snap.compSeq > before.compSeq || compactDoneCount(liveKind, snap.screen) > beforeDone || sawCompacting {
					elapsed := time.Since(started).Round(time.Millisecond)
					afterCtx, cancelAfter := context.WithTimeout(job.flowCtx, time.Second)
					after := sp.readWorkerContextUsage(afterCtx, liveKind, job.pane, probedSession, job.cwd)
					cancelAfter()
					if after.Window > 0 && after.Used > 0 {
						log.Printf("worker %s: pre-send auto-compact completed in %s (kind=%s usage=%d%%->%d%%)",
							job.target, elapsed, liveKind, pct, after.Pct())
						sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 上下文自动压缩完成（%d%% → %d%%）", job.target, pct, after.Pct()))
					} else {
						log.Printf("worker %s: pre-send auto-compact completed in %s (kind=%s usage=%d%%)",
							job.target, elapsed, liveKind, pct)
						sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 上下文自动压缩完成", job.target))
					}
					return compactOutcomeCompleted, finalStatus, finalCompSeq
				}
			}
		}
		if sleepCtx(compactCtx, job.poll) != nil {
			break
		}
	}

	if job.flowCtx.Err() != nil || !sp.workerMatchesGeneration(job.target, job.worker, job.createdAt) {
		return compactOutcomeStopped, "", 0
	}
	elapsed := time.Since(started).Round(time.Millisecond)
	log.Printf("worker %s: pre-send auto-compact timed out after %s (kind=%s usage=%d%%); falling back to delivery",
		job.target, elapsed, liveKind, pct)
	sp.recordWorkerCompactEvent(job, fmt.Sprintf("%s 自动压缩超时，转入原消息投递回退", job.target))
	return compactOutcomeTimedOut, "", 0
}

func (sp *Super) recordWorkerCompactEvent(job *workerCompactJob, text string) {
	in, ok := sp.workerCompactActivityInput(job, text)
	if !ok {
		return
	}
	if err := sp.recordActivityLog(in); err != nil {
		log.Printf("record worker compact: %v", err)
	}
}

// workerCompactActivityInput gathers the log row under Super.mu; the SQLite
// write itself must not run with the global lock held.
func (sp *Super) workerCompactActivityInput(job *workerCompactJob, text string) (ActivityLogInput, bool) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w, ok := sp.workerMatchesGenerationLocked(job.target, job.worker, job.createdAt)
	if !ok || w.Ended || w.Stopped {
		return ActivityLogInput{}, false
	}
	started := job.createdAt
	if job.state != nil && !job.state.startedAt.IsZero() {
		started = job.state.startedAt
	}
	return ActivityLogInput{
		Category: "auto", Kind: "worker_compact", Severity: "info", Machine: orStr(w.Machine, "hub"),
		Session: job.target, Summary: text, Surfaced: "仅留痕（无需 Collie 处理）",
		RefID: fmt.Sprintf("worker-compact:%s:%d", job.target, started.UnixNano()),
		Detail: map[string]string{
			"source": "上下文自动压缩", "action": "自动执行 /compact 并记录处理结果",
			"basis": "发生时记录的阈值与处理结果", "raw": text, "topic": job.topic,
		},
	}, true
}

func (sp *Super) readWorkerPaneSnapshot(ctx context.Context, pane string) (workerPaneSnapshot, bool) {
	if pane == "" || sp.s == nil || sp.s.herdr == nil {
		return workerPaneSnapshot{}, false
	}
	var info struct {
		Agent Agent `json:"agent"`
	}
	if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err != nil {
		return workerPaneSnapshot{}, false
	}
	res, err := sp.s.herdr.Read(ctx, pane, "recent", "text", promptReadLines)
	if err != nil {
		return workerPaneSnapshot{}, false
	}
	snap := workerPaneSnapshot{
		kind:    deref(info.Agent.Agent),
		status:  info.Agent.AgentStatus,
		seq:     info.Agent.StateSeq,
		compSeq: info.Agent.CompletionSeq,
		screen:  res.Text,
	}
	if info.Agent.Session != nil {
		snap.session = sessionID(info.Agent.Session.Kind, info.Agent.Session.Value)
	}
	return snap, true
}

func (sp *Super) readWorkerContextUsage(ctx context.Context, kind, pane, session, cwd string) ctxUsage {
	if sp.workerUsageFn != nil {
		return sp.workerUsageFn(ctx, kind, pane, session, cwd)
	}
	return sp.workerContextUsage(ctx, kind, pane, session, cwd)
}

func (sp *Super) workerContextUsage(ctx context.Context, kind, pane, session, cwd string) ctxUsage {
	if pane == "" || sp.s == nil || sp.s.herdr == nil {
		return ctxUsage{}
	}
	kind = externalKinds[kind]
	if kind == "" {
		return ctxUsage{}
	}
	local, machine := split(pane)
	if session == "" && (kind == "claude" || (kind == "codex" && machine != "")) {
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err == nil && info.Agent.Session != nil {
			session = sessionID(info.Agent.Session.Kind, info.Agent.Session.Value)
		}
	}
	if kind == "claude" && session == "" {
		return ctxUsage{}
	}
	if machine == "" {
		return sp.s.contextFor(ctx, kind, session, local, cwd, 0)
	}
	client, err := sp.s.herdr.Client(machine)
	if err != nil {
		return ctxUsage{}
	}
	q := url.Values{"kind": {kind}, "session": {session}, "pane": {local}, "cwd": {cwd}}
	var u ctxUsage
	if err := nodeJSON(ctx, client, http.MethodGet, "/api/context?"+q.Encode(), nil, &u); err != nil {
		log.Printf("worker context (%s): %v", pane, err)
		return ctxUsage{}
	}
	return u
}

func compactDoneCount(kind, screen string) int {
	if screen == "" {
		return 0
	}
	switch externalKinds[kind] {
	case "claude":
		return len(claudeCompactDoneRe.FindAllStringIndex(screen, -1))
	case "codex":
		return len(codexCompactDoneRe.FindAllStringIndex(screen, -1))
	case "agy":
		return len(agyCompactDoneRe.FindAllStringIndex(screen, -1))
	default:
		return 0
	}
}

func compactFailedCount(screen string) int {
	if screen == "" {
		return 0
	}
	return len(compactFailedRe.FindAllStringIndex(screen, -1))
}
