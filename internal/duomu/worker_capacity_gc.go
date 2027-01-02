package duomu

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// hibernateForCapacity coalesces simultaneous requests on the same machine.
// The queued trigger remains the retry mechanism if another probe is running.
func (sp *Super) hibernateForCapacity(ctx context.Context, machine string) bool {
	if ctx.Err() != nil || sp.s == nil || sp.s.herdr == nil {
		return false
	}
	sp.mu.Lock()
	if sp.gc.capacityRunning[machine] || !sp.workerSlotsFullLocked(machine) {
		sp.mu.Unlock()
		return false
	}
	ensureMap(&sp.gc.capacityRunning)
	sp.gc.capacityRunning[machine] = true
	sp.mu.Unlock()
	defer func() {
		sp.mu.Lock()
		delete(sp.gc.capacityRunning, machine)
		sp.mu.Unlock()
	}()
	return sp.runWorkerGC(ctx, nil, nil, sp.now(), workerGCOpts{
		capacity: true, emergency: true, filterMachine: true, machine: machine,
		idleLimit: guardWarnIdleLimit, reason: "worker-limit",
	}) > 0
}

func (sp *Super) workerSlotsFullLocked(machine string) bool {
	for _, m := range sp.s.herdr.Machines() {
		if m.ID == machine && (m.Local || m.Online) {
			limit, _ := sp.machineWorkerLimitLocked(m, sp.cachedMachineCores(machine))
			running, _ := sp.activeWorkersOnMachineLocked(machine)
			return limit > 0 && running >= limit
		}
	}
	return false
}

// Routine GC excludes conversation workers. Under slot pressure only include
// those the extension can locate and resume with their original session.
func (sp *Super) capacityIdleSinceLocked(w *Worker) (time.Time, bool) {
	if w.Status != "idle" && w.Status != "done" || w.Ended || w.Stopped || w.launching ||
		w.BotAgentRetiring || w.compacting || w.Background != nil || w.ConvTrigger != "" ||
		w.DraftTrigger != "" || w.RetryBrief != "" || w.LastFailedTrigger != "" ||
		w.RuntimeError || !w.ResumeAt.IsZero() || w.resumeSending || w.ResumeProbe != "" ||
		w.needsSessionConfirmation() || sp.delivering[w.Name] != 0 || sp.answering[w.PaneID] ||
		sp.bypassRelaunching[w.Name] || len(resumeArgs(kinds[w.Kind], w.Session)) == 0 {
		return time.Time{}, false
	}
	if ask := sp.lastAskLocked(w.PaneID); ask != nil && ask.Ask.Done == nil {
		return time.Time{}, false
	}
	for i, e := range sp.st.Entries {
		if (e.Ref == w.Name || e.Re != nil && e.Re.Worker == w.Name) && askEntry(e) && sp.waitsLocked(i, sp.now()) {
			return time.Time{}, false
		}
	}
	last := maxTime(sp.workerLastActiveLocked(w), maxTime(w.TurnAt, w.workingSeenAt))
	if !isManagedWorker(w) {
		ext, id, ok := channelOf(w.Thread)
		if !ok || !isLarkExtension(ext) || !isRouterCreatedBy(w.CreatedBy) || w.Name == routerName ||
			w.Conv == "" || w.Restricted || w.FollowedFallback || isDocWorker(w) || sp.extHost() == nil || sp.extHost().store == nil {
			return time.Time{}, false
		}
		conv, found := sp.extHost().store.conv(id)
		topic := topicOf(w.Thread)
		if !found || conv.convKey(topic) != w.Conv {
			return time.Time{}, false
		}
		ask := conv.askOf(topic)
		if len(ask.Confirms) != 0 || w.OwnerSession && ask.OwnerWorker != w.Name || !w.OwnerSession && ask.Worker != w.Name {
			return time.Time{}, false
		}
		last = maxTime(last, ask.AskAt)
		if topic == "" || conv.LatestTopic != nil && (conv.LatestTopic.ThreadID == topic || conv.LatestTopic.RootID == topic) {
			last = maxTime(last, conv.LastAt)
		}
	}
	for _, t := range sp.st.Triggers {
		// A fresh conversation trigger has no target until its worker is live.
		if _, sending := t.Deliveries[w.Name]; sending {
			return time.Time{}, false
		}
		if !slices.Contains(t.Targets, w.Name) && (w.Conv == "" || t.Thread != w.Thread) {
			continue
		}
		if t.Status == "queued" || t.Status == triggerStatusHeld || len(t.Deliveries) > 0 {
			return time.Time{}, false
		}
		last = maxTime(last, t.At)
	}
	return last, true
}

func (sp *Super) capacityCandidateCurrentLocked(w *Worker, c workerGCCandidate) bool {
	if _, matched := sp.workerMatchesGenerationLocked(c.name, w, c.createdAt); !matched || w.Machine != c.machine ||
		w.PaneID != c.paneID || w.WorkspaceID != c.wsID || !sp.resourceGuardWindowReadyLocked() {
		return false
	}
	last, ok := sp.capacityIdleSinceLocked(w)
	return ok && !last.After(c.lastAct) && sp.workerSlotsFullLocked(c.machine) &&
		(w.Conv == "" || sp.extHost().capacityRepliesSettled(w.Thread))
}

// A user can type directly into the pane while the tail is being saved.
// Require the same session and an unchanged, idle terminal before closing.
func (sp *Super) capacityPaneUnchanged(ctx context.Context, w Worker, before Agent, screen string) bool {
	after, current, err := sp.s.workerStopView(ctx, w, w.PaneID)
	return err == nil && after.PaneID != "" && !after.LaunchPending && after.Ready &&
		after.AgentStatus == before.AgentStatus && after.StateSeq == before.StateSeq &&
		after.CompletionSeq == before.CompletionSeq && workerAgentSession(after) == w.Session && current == screen
}

func (sp *Super) capacityPaneIdle(ctx context.Context, w *Worker, agent Agent) bool {
	if agent.PaneID == "" || agent.LaunchPending || !agent.Ready || workerAgentSession(agent) != w.Session {
		return false
	}
	// Codex can render an idle prompt before the current turn finishes.
	if kinds[w.Kind] == "codex" {
		d := sp.lastReplyDetails(ctx, w, 1, false, "", time.Time{})
		return d.readErr == "" && d.turn != turnOpen && (d.hasTranscript || d.text != "")
	}
	return true
}

// Capacity checks hold Super.mu. Draft creation acquires draftMu first, so
// contention must veto a close instead of waiting in the reverse order.
func (h *extHost) capacityRepliesSettled(thread string) bool {
	_, id, ok := channelOf(thread)
	if !ok || h.store.db == nil || !h.draftMu.TryLock() {
		return false
	}
	defer h.draftMu.Unlock()
	for _, d := range h.drafts {
		if d.Conv == id && d.Status == "pending" {
			return false
		}
	}
	var pending bool
	err := h.store.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM ext_outbox WHERE conv = ? AND state IN (?, ?, ?)
		UNION ALL
		SELECT 1 FROM inbox_drafts WHERE status = 'pending' AND json_extract(data, '$.conv') = ?
	)`, id, outPending, extproto.DeliveryDeferred, extproto.DeliveryUncertain, id).Scan(&pending)
	if err != nil {
		log.Printf("worker gc: check pending replies: %v", err)
		return false
	}
	return !pending
}
