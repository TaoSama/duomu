package duomu

import (
	"strings"
	"sync"
	"time"
)

const (
	routerLaunchAlertKind  = "router_launch_fail"
	routerProblemAlertKind = "router_problem"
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

func (sp *Super) runtimeAlertViews(now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	if now.IsZero() {
		now = sp.now()
	}

	var (
		routerProblem         string
		routerProblemID       string
		routerProblemSince    time.Time
		routerProblemFromTurn bool
		routerMachine         string
		failoverActive        bool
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
	}
	routerProblem = strings.TrimSpace(sp.routerProblem)
	routerProblemID, routerProblemSince, routerProblemFromTurn = routerTurnAlertIdentity(sp.routerTurn, routerProblem)
	sp.mu.Unlock()

	sp.runtimeAlerts.mu.Lock()
	defer sp.runtimeAlerts.mu.Unlock()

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

	return items
}
