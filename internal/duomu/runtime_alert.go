package duomu

import (
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	routerLaunchAlertKind  = "router_launch_fail"
	routerProblemAlertKind = "router_problem"
	deliveryAlertKind      = "delivery_fail"
)

type runtimeAlertRecord struct {
	id         string
	machineID  string
	machine    string
	kind       string
	summary    string
	reason     string
	since      time.Time
	entryID    string
	triggerIDs []string
}

type runtimeAlertTracker struct {
	mu                 sync.Mutex
	routerLaunch       *runtimeAlertRecord
	delivery           map[string][]*runtimeAlertRecord
	routerProblemText  string
	routerProblemSince time.Time
}

func splitRuntimeAlertText(text string) (summary, reason string) {
	line := strings.TrimSpace(firstLine(text))
	if line == "" {
		return "", ""
	}
	if head, tail, ok := strings.Cut(line, "："); ok && strings.TrimSpace(head) != "" {
		return clip(strings.TrimSpace(head), 140), clip(strings.TrimSpace(tail), 200)
	}
	if head, tail, ok := strings.Cut(line, ": "); ok && strings.TrimSpace(head) != "" {
		return clip(strings.TrimSpace(head), 140), clip(strings.TrimSpace(tail), 200)
	}
	return clip(line, 140), ""
}

func runtimeAlertMachine(sp *Super, machine string) (machineID, label string) {
	m := strings.TrimSpace(machine)
	if m == "" || m == "hub" {
		return "hub", "hub"
	}
	return m, orStr(sp.smallModelMachineLabel(m), m)
}

func normalizeAlertTriggerIDs(ids []string) []string {
	var out []string
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func routerTurnAlertIdentity(turn *routerTurn, problem string) (id string, since time.Time, ok bool) {
	if turn == nil {
		return "", time.Time{}, false
	}
	turnProblem := strings.TrimSpace(turn.problem())
	if turnProblem == "" || turnProblem != strings.TrimSpace(problem) {
		return "", time.Time{}, false
	}
	since = turn.StartedAt
	if since.IsZero() {
		since = turn.LastAt
	}
	if since.IsZero() {
		return "", time.Time{}, false
	}
	since = since.UTC()
	variant := strings.TrimSpace(turn.FailClass)
	if turn.HandoffUnconfirmed {
		variant = "handoff_unconfirmed"
	} else if variant == "" {
		class, kind := classifyRouterFailure(turn.FailReason)
		switch {
		case kind == stopPayload:
			variant = "payload"
		case class == routerErrRegion:
			variant = "region"
		default:
			variant = "error"
		}
	}
	anchor := ""
	if len(turn.Triggers) > 0 {
		anchor = strings.TrimSpace(turn.Triggers[0])
	} else if turn.Handoff != "" {
		anchor = strings.TrimSpace(turn.Handoff)
	}
	parts := []string{"router:problem", strings.TrimSpace(turn.Pane), variant}
	if anchor != "" {
		parts = append(parts, anchor)
	}
	return strings.Join(parts, ":"), since, true
}

func (sp *Super) setRouterLaunchAlert(machine, text, entryID string, now time.Time) {
	if sp == nil {
		return
	}
	summary, reason := splitRuntimeAlertText(text)
	if summary == "" {
		summary = "Duomu 启动失败"
	}
	if now.IsZero() {
		now = sp.now()
	}
	machineID, label := runtimeAlertMachine(sp, machine)
	sp.runtimeAlerts.mu.Lock()
	since := now
	if cur := sp.runtimeAlerts.routerLaunch; cur != nil && !cur.since.IsZero() && cur.summary == summary {
		since = cur.since
	}
	sp.runtimeAlerts.routerLaunch = &runtimeAlertRecord{
		id:        "router:launch",
		machineID: machineID,
		machine:   label,
		kind:      routerLaunchAlertKind,
		summary:   summary,
		reason:    reason,
		since:     since,
		entryID:   entryID,
	}
	sp.runtimeAlerts.mu.Unlock()
}

func (sp *Super) clearRouterLaunchAlert() {
	if sp == nil {
		return
	}
	sp.runtimeAlerts.mu.Lock()
	sp.runtimeAlerts.routerLaunch = nil
	sp.runtimeAlerts.mu.Unlock()
}

func (sp *Super) setDeliveryAlert(target, machine, text, entryID string, now time.Time, triggerIDs ...string) {
	if sp == nil || strings.TrimSpace(target) == "" {
		return
	}
	summary, reason := splitRuntimeAlertText(text)
	if summary == "" {
		return
	}
	if now.IsZero() {
		now = sp.now()
	}
	machineID, label := runtimeAlertMachine(sp, machine)
	ids := normalizeAlertTriggerIDs(triggerIDs)
	rec := &runtimeAlertRecord{
		id:         "delivery:" + target,
		machineID:  machineID,
		machine:    label,
		kind:       deliveryAlertKind,
		summary:    summary,
		reason:     reason,
		since:      now,
		entryID:    entryID,
		triggerIDs: ids,
	}
	sp.runtimeAlerts.mu.Lock()
	ensureMap(&sp.runtimeAlerts.delivery)
	existing := sp.runtimeAlerts.delivery[target]
	kept := make([]*runtimeAlertRecord, 0, len(existing)+1)
	for _, cur := range existing {
		if cur == nil {
			continue
		}
		if len(ids) == 0 {
			if len(cur.triggerIDs) == 0 {
				continue
			}
			kept = append(kept, cur)
			continue
		}
		if entryID != "" && cur.entryID == entryID {
			continue
		}
		if len(cur.triggerIDs) > 0 {
			remaining := make([]string, 0, len(cur.triggerIDs))
			for _, id := range cur.triggerIDs {
				if !slices.Contains(ids, id) {
					remaining = append(remaining, id)
				}
			}
			if len(remaining) == 0 {
				continue
			}
			cur.triggerIDs = remaining
		}
		kept = append(kept, cur)
	}
	sp.runtimeAlerts.delivery[target] = append(kept, rec)
	sp.runtimeAlerts.mu.Unlock()
}

func (sp *Super) clearDeliveryAlert(target string) bool {
	if sp == nil || strings.TrimSpace(target) == "" {
		return false
	}
	sp.runtimeAlerts.mu.Lock()
	recs := sp.runtimeAlerts.delivery[target]
	existed := len(recs) > 0
	if existed {
		delete(sp.runtimeAlerts.delivery, target)
	}
	sp.runtimeAlerts.mu.Unlock()
	return existed
}

func (sp *Super) clearDeliveryAlertForTrigger(target, triggerID string) bool {
	triggerID = strings.TrimSpace(triggerID)
	if sp == nil || strings.TrimSpace(target) == "" || triggerID == "" {
		return false
	}
	sp.runtimeAlerts.mu.Lock()
	defer sp.runtimeAlerts.mu.Unlock()
	recs := sp.runtimeAlerts.delivery[target]
	if len(recs) == 0 {
		return false
	}
	changed := false
	kept := make([]*runtimeAlertRecord, 0, len(recs))
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		if len(rec.triggerIDs) == 0 {
			kept = append(kept, rec)
			continue
		}
		idx := slices.Index(rec.triggerIDs, triggerID)
		if idx < 0 {
			kept = append(kept, rec)
			continue
		}
		changed = true
		rec.triggerIDs = slices.Delete(rec.triggerIDs, idx, idx+1)
		if len(rec.triggerIDs) > 0 {
			kept = append(kept, rec)
		}
	}
	if !changed {
		return false
	}
	if len(kept) == 0 {
		delete(sp.runtimeAlerts.delivery, target)
	} else {
		sp.runtimeAlerts.delivery[target] = kept
	}
	return true
}

func (sp *Super) runtimeAlertViews(now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	var (
		routerProblem         string
		routerProblemID       string
		routerProblemSince    time.Time
		routerProblemFromTurn bool
		routerMachine         string
		failoverActive        bool
		endedWorkers          map[string]bool
	)
	sp.mu.Lock()
	if sp.st != nil {
		if _, alive := sp.cachedRouterLiveLocked(now); alive {
			sp.clearRouterLaunchFailureLocked()
		}
		routerMachine = sp.routerMachineLocked()
		failoverActive = sp.routerFallback.Active ||
			sp.routerFallback.Phase == "switching" ||
			sp.routerFallback.Phase == "rotating_same_alias" ||
			sp.routerFallback.Phase == "exhausted"
		for name, w := range sp.st.Workers {
			if w == nil || w.Ended || w.Stopped {
				ensureMap(&endedWorkers)
				endedWorkers[name] = true
			}
		}
	}
	routerProblem = strings.TrimSpace(sp.routerProblem)
	routerProblemID, routerProblemSince, routerProblemFromTurn = routerTurnAlertIdentity(sp.routerTurn, routerProblem)
	sp.mu.Unlock()

	sp.runtimeAlerts.mu.Lock()
	defer sp.runtimeAlerts.mu.Unlock()

	for target := range endedWorkers {
		delete(sp.runtimeAlerts.delivery, target)
	}

	var items []resourceAlertView
	launchRec := sp.runtimeAlerts.routerLaunch
	if launchRec != nil {
		items = append(items, resourceAlertView{
			ID:        launchRec.id,
			MachineID: launchRec.machineID,
			Machine:   launchRec.machine,
			Kind:      launchRec.kind,
			Severity:  "danger",
			Summary:   launchRec.summary,
			Reason:    launchRec.reason,
			Since:     launchRec.since,
			EntryID:   launchRec.entryID,
		})
	}
	if routerProblem != "" && !failoverActive && (launchRec == nil || routerProblem != routerLaunchProblem) {
		alertID := "router:problem"
		var since time.Time
		if routerProblemFromTurn {
			alertID = routerProblemID
			since = routerProblemSince
			sp.runtimeAlerts.routerProblemText = routerProblem
			sp.runtimeAlerts.routerProblemSince = since
		} else {
			if sp.runtimeAlerts.routerProblemText != routerProblem || sp.runtimeAlerts.routerProblemSince.IsZero() {
				sp.runtimeAlerts.routerProblemText = routerProblem
				sp.runtimeAlerts.routerProblemSince = now
			}
			since = sp.runtimeAlerts.routerProblemSince
		}
		machineID, label := runtimeAlertMachine(sp, routerMachine)
		summary, reason := splitRuntimeAlertText(routerProblem)
		items = append(items, resourceAlertView{
			ID:        alertID,
			MachineID: machineID,
			Machine:   label,
			Kind:      routerProblemAlertKind,
			Severity:  "danger",
			Summary:   summary,
			Reason:    reason,
			Since:     since,
		})
	} else if routerProblem == "" || failoverActive {
		sp.runtimeAlerts.routerProblemText = ""
		sp.runtimeAlerts.routerProblemSince = time.Time{}
	}

	for _, recs := range sp.runtimeAlerts.delivery {
		if len(recs) == 0 {
			continue
		}
		rec := recs[len(recs)-1]
		if rec == nil {
			continue
		}
		items = append(items, resourceAlertView{
			ID:        rec.id,
			MachineID: rec.machineID,
			Machine:   rec.machine,
			Kind:      rec.kind,
			Severity:  "danger",
			Summary:   rec.summary,
			Reason:    rec.reason,
			Since:     rec.since,
			EntryID:   rec.entryID,
		})
	}
	return items
}
