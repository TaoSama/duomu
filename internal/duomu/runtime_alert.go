package duomu

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

const (
	routerLaunchAlertKind  = "router_launch_fail"
	routerProblemAlertKind = "router_problem"
	deliveryAlertKind      = "delivery_fail"

	// deliveryAlertMaxAge bounds unconfirmed delivery alerts to the 24-hour
	// operational horizon (matching Workbench Today, TimelineMaxAge, and
	// defaultAutoArchiveHours). Unconfirmed receipts remain visible across
	// restarts during the day, while historical unknown receipts older than
	// 24h in herd.db expire automatically and never flood after an upgrade.
	deliveryAlertMaxAge = 24 * time.Hour

	deliveryAlertMaxShownIDs = 3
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

func deliveryTriggerDismissKey(target, triggerID string) string {
	target = strings.TrimSpace(target)
	triggerID = strings.TrimSpace(triggerID)
	if target == "" || triggerID == "" {
		return ""
	}
	return "delivery_trigger:" + target + ":" + triggerID
}

func deliveryAlertTime(t *Trigger, r *deliveryReceipt) time.Time {
	if r != nil {
		if r.Finished != nil && !r.Finished.IsZero() {
			return r.Finished.UTC()
		}
		if r.Started != nil && !r.Started.IsZero() {
			return r.Started.UTC()
		}
	}
	if t != nil && !t.At.IsZero() {
		return t.At.UTC()
	}
	return time.Time{}
}

func formatDeliveryAlertSummary(target string, ids []string) string {
	who := target
	if target == routerName {
		who = "Duomu"
	}
	if len(ids) == 0 {
		return fmt.Sprintf("没能把消息送进 %s 的终端", who)
	}
	if len(ids) == 1 {
		return fmt.Sprintf("没能把消息送进 %s 的终端（#%s）", who, ids[0])
	}
	shown := ids
	if len(shown) > deliveryAlertMaxShownIDs {
		shown = shown[len(shown)-deliveryAlertMaxShownIDs:]
	}
	tags := make([]string, len(shown))
	for i, id := range shown {
		tags[i] = "#" + id
	}
	return fmt.Sprintf("没能把消息送进 %s 的终端（共 %d 条，涵盖 %s）", who, len(ids), strings.Join(tags, "、"))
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

// deriveDeliveryAlertViewsLocked derives one unified delivery_fail alert per
// target directly from persisted Trigger receipt state in sp.st.Triggers
// (bounded in-memory working set, no SQLite scan). Confirmed, deleted,
// retried, ended-worker, expired (>24h), and already-dismissed triggers are
// excluded automatically.
func (sp *Super) deriveDeliveryAlertViewsLocked(now time.Time, dismissed map[string]bool) []resourceAlertView {
	if sp.st == nil || len(sp.st.Triggers) == 0 {
		return nil
	}
	type deliveryGroup struct {
		target   string
		ids      []string
		latest   *Trigger
		latestAt time.Time
	}
	var order []string
	groups := map[string]*deliveryGroup{}
	for _, t := range sp.st.Triggers {
		if t == nil || t.Status != "failed" || t.Receipt == nil {
			continue
		}
		r := t.Receipt
		target := strings.TrimSpace(r.Target)
		if target == "" || r.State != "unknown" || r.Confirmed != nil || r.RoutedBack {
			continue
		}
		if r.EntryID != "" && !sp.currentReceiptLocked(t) {
			continue
		}
		if target != routerName {
			w := sp.st.Workers[target]
			if w == nil || w.Ended || w.Stopped || !sp.canRetryReceiptLocked(t, *r) {
				continue
			}
		}
		at := deliveryAlertTime(t, r)
		if at.IsZero() || now.Sub(at) > deliveryAlertMaxAge {
			continue
		}
		if dismissed[deliveryTriggerDismissKey(target, t.ID)] {
			continue
		}
		g := groups[target]
		if g == nil {
			g = &deliveryGroup{target: target}
			groups[target] = g
			order = append(order, target)
		}
		g.ids = append(g.ids, t.ID)
		if g.latest == nil || !at.Before(g.latestAt) {
			g.latest = t
			g.latestAt = at
		}
	}
	if len(order) == 0 {
		return nil
	}
	items := make([]resourceAlertView, 0, len(order))
	for _, target := range order {
		g := groups[target]
		r := g.latest.Receipt
		machine := strings.TrimSpace(r.Machine)
		if machine == "" && r.PaneID != "" {
			machine = machineOf(r.PaneID)
		}
		if machine == "" {
			if target == routerName {
				machine = sp.routerMachineLocked()
			} else if w := sp.st.Workers[target]; w != nil {
				machine = w.Machine
			}
		}
		machineID, label := runtimeAlertMachine(sp, machine)
		reason := clip(strings.TrimSpace(r.Reason), 200)
		if reason == "" {
			reason = promptUnknown.why()
		}
		entryID := r.EntryID
		if r.SummaryEntryID != "" {
			if sum, _ := sp.entryLocked(r.SummaryEntryID); sum != nil && !sum.Removed {
				entryID = sum.ID
			}
		}
		items = append(items, resourceAlertView{
			ID:              "delivery:" + target,
			MachineID:       machineID,
			Machine:         label,
			Kind:            deliveryAlertKind,
			Severity:        "danger",
			Summary:         formatDeliveryAlertSummary(target, g.ids),
			Reason:          reason,
			Since:           g.latestAt,
			EntryID:         entryID,
			deliveryTarget:  target,
			coveredTriggers: g.ids,
		})
	}
	return items
}

func (sp *Super) runtimeAlertViews(now time.Time) []resourceAlertView {
	return sp.runtimeAlertViewsCtx(context.Background(), now)
}

func (sp *Super) runtimeAlertViewsCtx(ctx context.Context, now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	if now.IsZero() {
		now = sp.now()
	}
	var dismissed map[string]bool
	if sp.db != nil {
		var err error
		dismissed, err = sp.loadResourceAlertDismissals(ctx)
		if err != nil {
			markSnapshotDegraded(ctx)
			log.Printf("read delivery alert dismissals: %v", err)
		}
	}

	var (
		routerProblem         string
		routerProblemID       string
		routerProblemSince    time.Time
		routerProblemFromTurn bool
		routerMachine         string
		failoverActive        bool
		deliveryItems         []resourceAlertView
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
		deliveryItems = sp.deriveDeliveryAlertViewsLocked(now, dismissed)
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

	items = append(items, deliveryItems...)
	return items
}
