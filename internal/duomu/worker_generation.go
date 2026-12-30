package duomu

import (
	"context"
	"maps"
	"slices"
	"time"
)

type workerSpawnHandle struct {
	w                *Worker
	cancel           context.CancelFunc
	panePublished    bool
	paneClosedByStop bool
}

func (sp *Super) registerWorkerSpawnLocked(w *Worker, cancel context.CancelFunc) {
	if sp == nil || w == nil || w.Name == "" || cancel == nil {
		return
	}
	ensureMap(&sp.workerSpawnCancels)
	sp.workerSpawnCancels[w.Name] = workerSpawnHandle{w: w, cancel: cancel}
}

func (sp *Super) clearWorkerSpawnLocked(w *Worker) {
	if sp == nil || w == nil || w.Name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[w.Name]; ok && cur.w == w {
		delete(sp.workerSpawnCancels, w.Name)
	}
}

func (sp *Super) cancelWorkerSpawnLocked(w *Worker) {
	if sp == nil || w == nil || w.Name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[w.Name]; ok && cur.w == w {
		cancel := cur.cancel
		cur.cancel = nil
		sp.workerSpawnCancels[w.Name] = cur
		if cancel != nil {
			cancel()
		}
	}
}

func (sp *Super) markWorkerPanePublishedLocked(w *Worker) {
	if sp == nil || w == nil || w.Name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[w.Name]; ok && cur.w == w {
		cur.panePublished = true
		sp.workerSpawnCancels[w.Name] = cur
	}
}

func (sp *Super) workerPanePublishedLocked(w *Worker) bool {
	if sp == nil || w == nil || w.Name == "" {
		return false
	}
	cur, ok := sp.workerSpawnCancels[w.Name]
	return ok && cur.w == w && cur.panePublished
}

func (sp *Super) markWorkerPaneClosedByStopLocked(w *Worker) {
	if sp == nil || w == nil || w.Name == "" {
		return
	}
	if cur, ok := sp.workerSpawnCancels[w.Name]; ok && cur.w == w {
		cur.paneClosedByStop = true
		cancel := cur.cancel
		cur.cancel = nil
		sp.workerSpawnCancels[w.Name] = cur
		if cancel != nil {
			cancel()
		}
	}
}

func (sp *Super) workerPaneClosedByStopLocked(w *Worker) bool {
	if sp == nil || w == nil || w.Name == "" {
		return false
	}
	cur, ok := sp.workerSpawnCancels[w.Name]
	return ok && cur.w == w && cur.paneClosedByStop
}

// workerMatchesGenerationLocked checks whether name still maps to the exact
// Worker pointer and CreatedAt generation, preventing stale async cleanup or
// lifecycle callbacks from interfering with a respawned same-name worker.
func (sp *Super) workerMatchesGenerationLocked(name string, old *Worker, createdAt time.Time) (*Worker, bool) {
	if sp == nil || sp.st == nil || name == "" || old == nil {
		return nil, false
	}
	cur := sp.st.Workers[name]
	if cur == nil || cur != old || !cur.CreatedAt.Equal(createdAt) {
		return nil, false
	}
	return cur, true
}

func (sp *Super) workerMatchesGeneration(name string, old *Worker, createdAt time.Time) bool {
	if sp == nil || name == "" || old == nil {
		return false
	}
	sp.mu.Lock()
	_, ok := sp.workerMatchesGenerationLocked(name, old, createdAt)
	sp.mu.Unlock()
	return ok
}

// filterTickLiveLocked returns a filtered live view (without mutating live in
// place) and updated unconfirmed map, stripping entries from a previous
// generation of a same-name worker or workers whose startup recovery is pending.
func (sp *Super) filterTickLiveLocked(observed, settled map[string]*Worker, live map[string]liveAgent, unconfirmed map[string]bool) (map[string]liveAgent, map[string]bool) {
	filtered := live
	cloned := false
	for name, a := range live {
		if name == routerName {
			continue
		}
		cur := sp.st.Workers[name]
		if cur == nil {
			continue
		}
		obs, existed := observed[name]
		staleEnded := cur.Ended && (cur.Status == "failed" || cur.Stopped || cur.PaneID == "" || a.Pane != cur.PaneID)
		if sp.isPendingStartingRecoveryLocked(cur) ||
			(existed && obs != cur) ||
			(!existed && cur.PaneID != "" && a.Pane != cur.PaneID) ||
			staleEnded {
			if !cloned {
				filtered = maps.Clone(live)
				cloned = true
			}
			delete(filtered, name)
			if !staleEnded {
				ensureMap(&unconfirmed)
				unconfirmed[name] = true
			}
		}
	}
	for name, cur := range sp.st.Workers {
		if sp.isPendingStartingRecoveryLocked(cur) ||
			(settled != nil && !cur.Ended && !cur.Stopped && cur.Status != "failed" && settled[name] != cur && filtered[name].Pane == "") {
			ensureMap(&unconfirmed)
			unconfirmed[name] = true
		}
	}
	return filtered, unconfirmed
}

// filteredLiveSnapshot returns an independent read-only copy of live with
// pending-recovery and superseded same-name workers removed, safe to hand to
// background reconciliation goroutines while tick continues.
func (sp *Super) filteredLiveSnapshot(observed map[string]*Worker, live map[string]liveAgent) map[string]liveAgent {
	snap := maps.Clone(live)
	sp.mu.Lock()
	filtered, _ := sp.filterTickLiveLocked(observed, nil, snap, nil)
	sp.mu.Unlock()
	return filtered
}

func (sp *Super) isPendingStartingRecovery(name string) bool {
	if sp == nil || name == "" || name == routerName {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.isPendingStartingRecoveryLocked(sp.st.Workers[name])
}

const maxLiveTakenNameProbes = 2

func (sp *Super) acquireLiveNameProbe(machine string) chan struct{} {
	sp.mu.Lock()
	if sp.liveNameProbes == nil {
		sp.liveNameProbes = map[string]chan struct{}{}
	}
	slot := sp.liveNameProbes[machine]
	if slot == nil {
		slot = make(chan struct{}, maxLiveTakenNameProbes)
		sp.liveNameProbes[machine] = slot
	}
	sp.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return slot
	default:
		return nil
	}
}

// liveTakenNames queries live raw herdr agent names on machine under a single
// cancellable timeout outside sp.mu covering stream open, header write, RPC,
// and teardown while capping unexited probes per machine.
func (sp *Super) liveTakenNames(machine string) map[string]bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return nil
	}
	slot := sp.acquireLiveNameProbe(machine)
	if slot == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(withRawAgentNames(context.Background()), tickListWait)
	defer cancel()
	done := make(chan map[string]bool, 1)
	go func() {
		defer func() { <-slot }()
		agents, _, err := sp.s.herdr.AgentsListed(ctx, machine)
		if err != nil {
			done <- nil
			return
		}
		taken := make(map[string]bool, len(agents))
		for _, a := range agents {
			if name := deref(a.Name); name != "" {
				taken[name] = true
			}
		}
		done <- taken
	}()
	select {
	case taken := <-done:
		return taken
	case <-ctx.Done():
		select {
		case taken := <-done:
			return taken
		default:
			return nil
		}
	}
}

func (sp *Super) settings() Settings {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.st.Settings
}

// spawnLiveTakenNames queries live raw herdr agent names for remote machines
// outside sp.mu, independent of whether the remote watch cache is currently warm.
func (sp *Super) spawnLiveTakenNames(m *Machine) map[string]bool {
	if m == nil || m.Local {
		return nil
	}
	return sp.liveTakenNames(m.ID)
}

func (sp *Super) suggestTakenName(machine, name string, takenLocked func(string) bool) string {
	freshNames := sp.liveTakenNames(machine)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return spareName(name, func(n string) bool { return freshNames[n] || takenLocked(n) })
}

func (sp *Super) nameTakenLocked(n string, liveNames map[string]bool) bool {
	w := sp.st.Workers[n]
	return (w != nil && (!w.Ended || w.stopping || w.launching || w.launchCleanupPending() || w.BotAgentRetiring)) ||
		liveNames[n] || sp.s.herdr.hasName(n) || n == routerName || n == sp.routerAgentLocked()
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func cloneDeliveryReceipt(r *deliveryReceipt) *deliveryReceipt {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Received = cloneTimePtr(r.Received)
	cp.Started = cloneTimePtr(r.Started)
	cp.Submitted = cloneTimePtr(r.Submitted)
	cp.Confirmed = cloneTimePtr(r.Confirmed)
	cp.Finished = cloneTimePtr(r.Finished)
	if r.Baseline != nil {
		b := *r.Baseline
		cp.Baseline = &b
	}
	return &cp
}

func cloneDeliveryFailures(src map[string]deliveryFailure) map[string]deliveryFailure {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]deliveryFailure, len(src))
	for k, v := range src {
		v.Confirmed = cloneTimePtr(v.Confirmed)
		out[k] = v
	}
	return out
}

func cloneEntry(e *Entry) *Entry {
	if e == nil {
		return nil
	}
	ec := *e
	if e.Failure != nil {
		f := *e.Failure
		ec.Failure = &f
	}
	if e.Re != nil {
		re := *e.Re
		ec.Re = &re
	}
	if e.ReportSource != nil {
		source := *e.ReportSource
		ec.ReportSource = &source
	}
	ec.Options = slices.Clone(e.Options)
	if e.InboxReminder != nil {
		rem := *e.InboxReminder
		ec.InboxReminder = &rem
	}
	ec.Files = slices.Clone(e.Files)
	if e.Ask != nil {
		ask := *e.Ask
		ask.Choices = slices.Clone(e.Ask.Choices)
		if e.Ask.Done != nil {
			done := *e.Ask.Done
			ask.Done = &done
		}
		ec.Ask = &ask
	}
	ec.Receipt = cloneDeliveryReceipt(e.Receipt)
	if len(e.FailedItems) > 0 {
		ec.FailedItems = make([]failedDeliveryItem, len(e.FailedItems))
		for i, item := range e.FailedItems {
			item.Receipt = cloneDeliveryReceipt(item.Receipt)
			ec.FailedItems[i] = item
		}
	}
	return &ec
}

func cloneWorker(w *Worker) *Worker {
	if w == nil {
		return nil
	}
	wc := *w
	if w.Project != nil {
		p := *w.Project
		wc.Project = &p
	}
	if w.Alias != nil {
		a := *w.Alias
		wc.Alias = &a
	}
	if w.Run != nil {
		r := *w.Run
		wc.Run = &r
	}
	if w.Background != nil {
		bg := *w.Background
		wc.Background = &bg
	}
	return &wc
}

func cloneTrigger(t *Trigger) *Trigger {
	if t == nil {
		return nil
	}
	tc := *t
	tc.Targets = slices.Clone(t.Targets)
	tc.LarkImages = slices.Clone(t.LarkImages)
	tc.LarkFiles = slices.Clone(t.LarkFiles)
	tc.LarkMediaRefs = slices.Clone(t.LarkMediaRefs)
	tc.ConvTriedChannels = slices.Clone(t.ConvTriedChannels)
	tc.ConvTriedLabels = slices.Clone(t.ConvTriedLabels)
	tc.ConvChannel = cloneConvChannelTarget(t.ConvChannel)
	if t.Deliveries != nil {
		tc.Deliveries = make(map[string]deliveryAttempt, len(t.Deliveries))
		for k, v := range t.Deliveries {
			if v.ReadBack != nil {
				rb := *v.ReadBack
				rb.Submitted = cloneTimePtr(v.ReadBack.Submitted)
				v.ReadBack = &rb
			}
			if v.Baseline != nil {
				b := *v.Baseline
				v.Baseline = &b
			}
			tc.Deliveries[k] = v
		}
	}
	tc.Receipt = cloneDeliveryReceipt(t.Receipt)
	tc.DeliveryFailures = cloneDeliveryFailures(t.DeliveryFailures)
	if t.LarkRequest != nil {
		lr := *t.LarkRequest
		if t.LarkRequest.Doc != nil {
			doc := *t.LarkRequest.Doc
			lr.Doc = &doc
		}
		tc.LarkRequest = &lr
	}
	if t.LarkReplyRun != nil {
		run := *t.LarkReplyRun
		tc.LarkReplyRun = &run
	}
	return &tc
}

func cloneSettings(st Settings) Settings {
	st.RouterArgs = slices.Clone(st.RouterArgs)
	st.RouterFailover = st.RouterFailover.clone()
	st.DispatchFailover = st.DispatchFailover.clone()
	st.CommandFamilies = slices.Clone(st.CommandFamilies)
	st.MachineMaxWorkers = maps.Clone(st.MachineMaxWorkers)
	return st
}

func clonePolicies(ps []Policy) []Policy {
	if ps == nil {
		return nil
	}
	out := make([]Policy, len(ps))
	for i, p := range ps {
		p.Allow = slices.Clone(p.Allow)
		out[i] = p
	}
	return out
}
