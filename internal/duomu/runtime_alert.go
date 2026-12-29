package duomu

import (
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
	id        string
	machineID string
	machine   string
	kind      string
	summary   string
	reason    string
	since     time.Time
	entryID   string
}

type runtimeAlertTracker struct {
	mu                 sync.Mutex
	routerLaunch       *runtimeAlertRecord
	delivery           map[string]*runtimeAlertRecord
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

func (sp *Super) setDeliveryAlert(target, machine, text, entryID string, now time.Time) {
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
	sp.runtimeAlerts.mu.Lock()
	ensureMap(&sp.runtimeAlerts.delivery)
	sp.runtimeAlerts.delivery[target] = &runtimeAlertRecord{
		id:        "delivery:" + target,
		machineID: machineID,
		machine:   label,
		kind:      deliveryAlertKind,
		summary:   summary,
		reason:    reason,
		since:     now,
		entryID:   entryID,
	}
	sp.runtimeAlerts.mu.Unlock()
}

func (sp *Super) clearDeliveryAlert(target string) bool {
	if sp == nil || strings.TrimSpace(target) == "" {
		return false
	}
	sp.runtimeAlerts.mu.Lock()
	_, existed := sp.runtimeAlerts.delivery[target]
	if existed {
		delete(sp.runtimeAlerts.delivery, target)
	}
	sp.runtimeAlerts.mu.Unlock()
	return existed
}

func (sp *Super) runtimeAlertViews(now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	var (
		routerAlive    bool
		routerProblem  string
		routerMachine  string
		failoverActive bool
		endedWorkers   map[string]bool
	)
	sp.mu.Lock()
	if sp.st != nil {
		_, routerAlive = sp.cachedRouterLiveLocked(now)
		routerProblem = strings.TrimSpace(sp.routerProblem)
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
	sp.mu.Unlock()

	sp.runtimeAlerts.mu.Lock()
	defer sp.runtimeAlerts.mu.Unlock()

	if routerAlive && sp.runtimeAlerts.routerLaunch != nil {
		sp.runtimeAlerts.routerLaunch = nil
	}
	for target := range endedWorkers {
		delete(sp.runtimeAlerts.delivery, target)
	}

	var items []resourceAlertView
	if rec := sp.runtimeAlerts.routerLaunch; rec != nil {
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
	} else if routerProblem != "" && !failoverActive {
		if sp.runtimeAlerts.routerProblemText != routerProblem || sp.runtimeAlerts.routerProblemSince.IsZero() {
			sp.runtimeAlerts.routerProblemText = routerProblem
			sp.runtimeAlerts.routerProblemSince = now
		}
		machineID, label := runtimeAlertMachine(sp, routerMachine)
		summary, reason := splitRuntimeAlertText(routerProblem)
		items = append(items, resourceAlertView{
			ID:        "router:problem",
			MachineID: machineID,
			Machine:   label,
			Kind:      routerProblemAlertKind,
			Severity:  "danger",
			Summary:   summary,
			Reason:    reason,
			Since:     sp.runtimeAlerts.routerProblemSince,
		})
	} else {
		sp.runtimeAlerts.routerProblemText = ""
		sp.runtimeAlerts.routerProblemSince = time.Time{}
	}

	for _, rec := range sp.runtimeAlerts.delivery {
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
