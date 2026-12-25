package duomu

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

// Bypass-flag self-heal. When herdr restarts and restores a bare resume
// command (such as `agy --conversation <id>`) without the permission-bypass
// or model flags the worker was launched with, every later command would sit
// waiting for an approval nobody sees. These routines detect the stripped
// argv through pane.process_info and losslessly relaunch idle workers with
// the full flag set; active panes are flagged and healed once their turn
// settles.

const (
	bypassRelaunchMinInterval = 45 * time.Second
	bypassProcessInfoTimeout  = 3 * time.Second
	bypassRelaunchTimeout     = 90 * time.Second
	bypassCloseTimeout        = 8 * time.Second
	// bypassVerifyTTL bounds how long a cached argv verification is trusted
	// without a fresh process_info probe. It is the backstop for restarts that
	// leave every connection-generation signal untouched (a node-local herdr
	// restart while its tunnel stays up).
	bypassVerifyTTL = 60 * time.Second
	// bypassRelaunchMaxAttempts stops an endless close/relaunch loop when the
	// live process keeps losing the bypass flag (e.g. a wrapper that never
	// preserves it in process_info). The counter resets once a probe confirms
	// the flags are intact or the worker generation changes.
	bypassRelaunchMaxAttempts = 2
	// bypassReconcileTimeout bounds the whole detached reconciliation pass so
	// it can never grow into an unbounded background loop.
	bypassReconcileTimeout = 2 * time.Minute
)

// bypassVerifyStamp records the connection generation and foreground agent
// process identity for which a pane's argv was confirmed to carry the bypass
// flags. A cache hit needs the same epoch, the same pid and a fresh probe.
type bypassVerifyStamp struct {
	epoch      uint64
	procPID    int
	verifiedAt time.Time
}

func nativeBypassKind(kind string) bool {
	switch canonicalKind(kind) {
	case "claude", "codex", "agy":
		return true
	}
	return false
}

// workerEligibleForBypassHeal mirrors the dialog bypass rules and adds the
// launch-shape constraint that alias-owned launches keep their own flags.
func (sp *Super) workerEligibleForBypassHealLocked(w *Worker) bool {
	if w == nil || !nativeBypassKind(w.Kind) {
		return false
	}
	if !sp.workerBypassesLocked(w) {
		return false
	}
	if w.Alias != nil && *w.Alias != "" {
		return false
	}
	return true
}

// liveArgvMissingBypass reports whether a running agent process lost the
// bypass flag it should carry. Empty argv (an older herdr that omits it) is
// inconclusive and never treated as drift.
func liveArgvMissingBypass(kind string, argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	for _, f := range bypassArgs(kind) {
		if slices.Contains(argv, f) {
			return false
		}
	}
	return true
}

type bypassCheckTarget struct {
	name      string
	pane      string
	kind      string
	machine   string
	epoch     uint64
	status    string
	session   string
	needsHeal bool
	idle      bool
}

// paneEpochs returns the current attachment epoch of every connected machine,
// keyed by machine id ("" for the local herdr). A reconnect bumps the epoch,
// invalidating any bypass verification recorded before it.
func (h *Herdr) paneEpochs() map[string]uint64 {
	out := map[string]uint64{}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.local != nil {
		out[""] = h.local.epoch
	}
	for id, m := range h.remote {
		if m != nil && m.Online {
			out[id] = m.epoch
		}
	}
	return out
}

// bypassVerificationCurrentLocked reports whether a pane's cached argv
// verification is still trustworthy: the key must explicitly exist, the
// machine epoch must be known and unchanged, the foreground agent process must
// be the same one that was verified, and the TTL must not have elapsed.
func (sp *Super) bypassVerificationCurrentLocked(pane string, epoch uint64, now time.Time) bool {
	if epoch == 0 {
		return false
	}
	stamp, ok := sp.bypassVerified[pane]
	if !ok {
		return false
	}
	return stamp.epoch == epoch && now.Sub(stamp.verifiedAt) < bypassVerifyTTL
}

// collectBypassChecks builds the worker pane list to verify this tick under
// the Super lock.
func (sp *Super) collectBypassChecksLocked(live map[string]liveAgent, epochs map[string]uint64) []bypassCheckTarget {
	now := sp.now()
	var out []bypassCheckTarget
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.stopping || w.PaneID == "" || sp.bypassRelaunching[w.Name] {
			continue
		}
		a, alive := live[w.Name]
		if !alive || a.Pane == "" || a.LaunchPending {
			continue
		}
		if !sp.workerEligibleForBypassHealLocked(w) {
			continue
		}
		canon := canonicalKind(firstNonEmpty(a.Kind, w.Kind))
		if !nativeBypassKind(canon) {
			continue
		}
		machine := firstNonEmpty(w.Machine, machineOf(a.Pane))
		epoch := epochs[machine]
		needs := sp.workerNeedsBypassRelaunch[w.Name]
		if !needs && sp.bypassVerificationCurrentLocked(a.Pane, epoch, now) {
			continue
		}
		sess := strings.TrimSpace(firstNonEmpty(a.Session, w.Session))
		idle := (a.Status == "idle" || a.Status == "done") &&
			(w.Status == "idle" || w.Status == "done") && sess != ""
		out = append(out, bypassCheckTarget{
			name:      w.Name,
			pane:      a.Pane,
			kind:      canon,
			machine:   machine,
			epoch:     epoch,
			status:    a.Status,
			session:   sess,
			needsHeal: needs,
			idle:      idle,
		})
	}
	return out
}

// reconcileWorkerBypassFlags detects stripped launch flags on live worker
// panes. The probe and any relaunch run on a detached pass: relaunching a
// worker takes up to bypassRelaunchTimeout, which must never be cut short by
// the tick's own deadline or block message delivery. A single-flight guard
// keeps two ticks from reconciling the same panes concurrently.
func (sp *Super) reconcileWorkerBypassFlags(parent context.Context, live map[string]liveAgent) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return
	}
	epochs := sp.s.herdr.paneEpochs()
	sp.mu.Lock()
	if sp.bypassReconcileRunning {
		sp.mu.Unlock()
		return
	}
	targets := sp.collectBypassChecksLocked(live, epochs)
	if len(targets) == 0 {
		sp.mu.Unlock()
		return
	}
	sp.bypassReconcileRunning = true
	sp.mu.Unlock()
	go sp.runBypassReconcile(targets)
}

func (sp *Super) runBypassReconcile(targets []bypassCheckTarget) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), bypassReconcileTimeout)
	defer cancel()
	defer func() {
		sp.mu.Lock()
		sp.bypassReconcileRunning = false
		sp.mu.Unlock()
	}()
	for _, c := range targets {
		if ctx.Err() != nil {
			return
		}
		sp.reconcileOneBypass(ctx, c)
	}
}

func (sp *Super) reconcileOneBypass(ctx context.Context, c bypassCheckTarget) {
	drifted := c.needsHeal
	var livePID int
	if !drifted {
		procs, err := sp.s.paneForegroundWithTimeout(ctx, c.pane, c.kind)
		if err != nil || len(procs) == 0 {
			return // transient: re-evaluate on a later tick
		}
		argv := procs[0].args
		livePID = procs[0].pid
		if len(argv) == 0 {
			return
		}
		drifted = liveArgvMissingBypass(c.kind, argv)
		if !drifted {
			now := sp.now()
			sp.mu.Lock()
			// Same process identity on a still-current generation: refresh the
			// stamp and clear any failure/relaunch counters for this worker.
			if sp.st.Workers[c.name] != nil && !sp.st.Workers[c.name].Ended {
				sp.bypassVerified[c.pane] = bypassVerifyStamp{epoch: c.epoch, procPID: livePID, verifiedAt: now}
				delete(sp.bypassRelaunchAttempts, c.name)
			}
			sp.mu.Unlock()
			return
		}
		log.Printf("bypass self-heal: stripped launch flags on worker %s (%s, pane=%s, status=%s, pid=%d)", c.name, c.kind, c.pane, c.status, livePID)
	}
	if c.idle && c.session != "" {
		sp.relaunchWorkerWithBypass(ctx, c.name, c.pane, c.kind, c.session)
		return
	}
	sp.mu.Lock()
	sp.workerNeedsBypassRelaunch[c.name] = true
	sp.mu.Unlock()
}

// isBypassRelaunching reports whether a worker is inside its lossless
// relaunch window. Delivery and gone-detection pause for it so closing the
// old workspace is never mistaken for the worker exiting.
func (sp *Super) isBypassRelaunching(name string) bool {
	if sp == nil || name == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.bypassRelaunching[name]
}

func (s *Server) paneForegroundWithTimeout(ctx context.Context, pane, kind string) ([]proc, error) {
	pctx, cancel := context.WithTimeout(ctx, bypassProcessInfoTimeout)
	defer cancel()
	return s.paneForeground(pctx, pane, kind)
}

// relaunchWorkerWithBypass losslessly relaunches an idle/done native worker
// whose live process lost its bypass flag. A known session id is mandatory so
// conversation history is never lost.
func (sp *Super) relaunchWorkerWithBypass(ctx context.Context, name, oldPane, canon, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sp == nil || sp.s == nil || sp.s.herdr == nil || name == "" || oldPane == "" || sessionID == "" || !nativeBypassKind(canon) {
		return false
	}
	now := sp.now()
	sp.mu.Lock()
	w := sp.st.Workers[name]
	if w == nil || w.Ended || w.Stopped || w.stopping || w.PaneID != oldPane || !sp.workerEligibleForBypassHealLocked(w) {
		sp.mu.Unlock()
		return false
	}
	if sp.bypassRelaunching[name] {
		sp.mu.Unlock()
		return false
	}
	if last := sp.bypassRelaunchAt[name]; !last.IsZero() && now.Sub(last) < bypassRelaunchMinInterval {
		sp.mu.Unlock()
		return false
	}
	if sp.bypassRelaunchAttempts[name] >= bypassRelaunchMaxAttempts {
		log.Printf("bypass self-heal: worker %s reached %d relaunch attempts; giving up until flags verify intact", name, bypassRelaunchMaxAttempts)
		sp.mu.Unlock()
		return false
	}
	sp.bypassRelaunching[name] = true
	sp.bypassRelaunchAttempts[name] = sp.bypassRelaunchAttempts[name] + 1
	sp.bypassRelaunchAt[name] = now
	delete(sp.workerNeedsBypassRelaunch, name)
	// The old workspace is about to be closed and the agent re-launched: drop
	// any absence debounce so the relaunch window cannot accumulate gone ticks.
	delete(sp.workerMissed, name)
	delete(sp.workerMissingSince, name)
	delete(sp.workerMissSample, name)
	wsID, cwd, machine := w.WorkspaceID, w.Cwd, w.Machine
	wKind, wModel, wEffort := w.Kind, w.Model, w.Effort
	if wModel == "" && wEffort == "" && w.Run != nil {
		wModel, wEffort = w.Run[0], w.Run[1]
	}
	sp.mu.Unlock()

	defer func() {
		sp.mu.Lock()
		delete(sp.bypassRelaunching, name)
		sp.mu.Unlock()
	}()

	if wsID != "" {
		closeCtx, closeCancel := context.WithTimeout(ctx, bypassCloseTimeout)
		if err := sp.s.herdr.Call(closeCtx, "workspace.close", map[string]any{"workspace_id": wsID}, nil); err != nil && !notFound(err) {
			log.Printf("bypass self-heal: close old workspace %s for %s: %v", wsID, name, err)
		}
		closeCancel()
	}

	wargs := withBypass(modelArgs(wKind, wModel, wEffort), canon, false)
	args := append(resumeArgs(canon, sessionID), wargs...)
	m, err := sp.s.herdr.machine(machine)
	if err == nil {
		args = appendClaudeAllowedTools(args, canon, sp.machineBin(m))
	}

	var relaunchEnv map[string]string
	sp.mu.Lock()
	if cur := sp.st.Workers[name]; cur != nil {
		wCopy := *cur
		sp.mu.Unlock()
		if env, envErr := sp.workerProcessEnv(&wCopy, machine == ""); envErr == nil {
			relaunchEnv = env
		}
	} else {
		sp.mu.Unlock()
	}

	// The detached reconciliation context owns the full launch budget: never
	// derive it from a tick deadline.
	lctx, lcancel := context.WithTimeout(ctx, bypassRelaunchTimeout)
	newPane, newWS, err := sp.s.startAgentWithEnv(lctx, machine, canon, name, cwd, name, nil, args, relaunchEnv)
	lcancel()

	var he *HerdrError
	if err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready") {
		log.Printf("bypass self-heal: relaunch worker %s failed (kind=%s session=%s): %v", name, canon, sessionID, err)
		// The old workspace is already gone: do not leak the replacement when
		// the agent start created one before failing.
		if newWS != "" && newWS != wsID {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), bypassCloseTimeout)
			if cerr := sp.s.herdr.Call(cleanupCtx, "workspace.close", map[string]any{"workspace_id": newWS}, nil); cerr != nil && !notFound(cerr) {
				log.Printf("bypass self-heal: close failed-launch workspace %s for %s: %v", newWS, name, cerr)
			}
			cleanupCancel()
		}
		sp.mu.Lock()
		sp.workerNeedsBypassRelaunch[name] = true
		sp.mu.Unlock()
		return false
	}

	sp.mu.Lock()
	cur := sp.st.Workers[name]
	workerGone := cur == nil || cur.Ended || cur.Stopped || cur.stopping
	// A same-name replacement or a pane rebound by another path owns the worker
	// now: never overwrite it, and the workspace this stale relaunch just
	// created is an orphan that must be closed below.
	generationChanged := cur != w || (cur != nil && cur.PaneID != oldPane)
	if !workerGone && !generationChanged {
		if newPane != "" {
			delete(sp.bypassVerified, oldPane)
			cur.PaneID = newPane
			// The replacement pane starts untrusted until its argv is probed.
			sp.s.herdr.RememberRun(newPane, wModel, wEffort)
			go sp.s.raiseWorkerPaneOOMScoreAdj(context.WithoutCancel(ctx), newPane, name)
		}
		if newWS != "" {
			cur.WorkspaceID = newWS
		}
		cur.Session = sessionID
		cur.Status = "idle"
		if he != nil && he.Code == "agent_not_ready" {
			cur.Status = "blocked"
		}
		sp.changed()
	}
	sp.mu.Unlock()
	if (workerGone || generationChanged) && newWS != "" && newWS != wsID {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), bypassCloseTimeout)
		if cerr := sp.s.herdr.Call(cleanupCtx, "workspace.close", map[string]any{"workspace_id": newWS}, nil); cerr != nil && !notFound(cerr) {
			log.Printf("bypass self-heal: close post-stop workspace %s for %s: %v", newWS, name, cerr)
		}
		cleanupCancel()
		return false
	}
	if workerGone || generationChanged {
		return false
	}
	log.Printf("bypass self-heal: relaunched worker %s with full launch flags (pane=%s session=%s)", name, newPane, sessionID)
	return true
}

func appendClaudeAllowedTools(args []string, canon, bin string) []string {
	if canon != "claude" {
		return args
	}
	return append(args, "--allowedTools", strings.Join(collieAllow(bin), ","))
}
