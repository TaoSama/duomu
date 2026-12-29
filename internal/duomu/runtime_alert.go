package duomu

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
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
	return fmt.Sprintf("%d 条消息未送进 %s 的终端（%s）", len(ids), who, strings.Join(tags, "、"))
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

type deliveryAlertCandidate struct {
	target                string
	triggerID             string
	machineID             string
	machine               string
	reason                string
	at                    time.Time
	entryID               string
	summaryEntryID        string
	requireCurrentReceipt bool
	entryResolved         bool
	summaryResolved       bool
	summaryVisible        bool
}

func (sp *Super) deliveryAlertMachineLocked(target, machine, paneID string) (string, string) {
	m := strings.TrimSpace(machine)
	if m == "" && paneID != "" {
		m = machineOf(paneID)
	}
	if m == "" {
		if target == routerName {
			m = sp.routerMachineLocked()
		} else if w := sp.st.Workers[target]; w != nil {
			m = w.Machine
		}
	}
	return runtimeAlertMachine(sp, m)
}

// collectDeliveryAlertCandidatesLocked gathers undismissed, unexpired
// unconfirmed delivery candidates directly from persisted Trigger records in
// sp.st.Triggers (both tracked deliveryReceipt and untracked deliveryFailure)
// without performing SQLite I/O under sp.mu. Any entry IDs absent from the
// in-memory working set are returned for a single batched query after unlock.
func (sp *Super) collectDeliveryAlertCandidatesLocked(now time.Time, dismissed map[string]bool) ([]deliveryAlertCandidate, []string) {
	if sp.st == nil || len(sp.st.Triggers) == 0 {
		return nil, nil
	}
	var (
		candidates      []deliveryAlertCandidate
		memEntries      map[string]*Entry
		missingEntryIDs []string
		missingSeen     map[string]bool
	)
	lookupMem := func(id string) (*Entry, bool) {
		if id == "" {
			return nil, false
		}
		if memEntries == nil {
			memEntries = make(map[string]*Entry, len(sp.st.Entries))
			for _, e := range sp.st.Entries {
				if e != nil && e.ID != "" {
					memEntries[e.ID] = e
				}
			}
		}
		e, ok := memEntries[id]
		return e, ok
	}
	wantDBEntry := func(id string) {
		if id == "" {
			return
		}
		if missingSeen == nil {
			missingSeen = map[string]bool{}
		}
		if !missingSeen[id] {
			missingSeen[id] = true
			missingEntryIDs = append(missingEntryIDs, id)
		}
	}

	for _, t := range sp.st.Triggers {
		if t == nil {
			continue
		}
		receiptTarget := ""
		if t.Status == "failed" && t.Receipt != nil {
			r := t.Receipt
			target := strings.TrimSpace(r.Target)
			receiptTarget = target
			if target != "" && r.State == "unknown" && r.Confirmed == nil && !r.RoutedBack {
				workerOK := true
				if target != routerName {
					w := sp.st.Workers[target]
					workerOK = w != nil && !w.Ended && !w.Stopped && sp.canRetryReceiptLocked(t, *r)
				}
				at := deliveryAlertTime(t, r)
				if workerOK && !at.IsZero() && now.Sub(at) <= deliveryAlertMaxAge && !dismissed[deliveryTriggerDismissKey(target, t.ID)] {
					c := deliveryAlertCandidate{
						target:                target,
						triggerID:             t.ID,
						reason:                clip(strings.TrimSpace(r.Reason), 200),
						at:                    at,
						entryID:               r.EntryID,
						summaryEntryID:        r.SummaryEntryID,
						requireCurrentReceipt: r.EntryID != "",
					}
					keep := true
					if c.requireCurrentReceipt {
						if e, ok := lookupMem(c.entryID); ok {
							if e.Removed || e.TriggerID != t.ID {
								keep = false
							} else {
								c.entryResolved = true
							}
						} else {
							wantDBEntry(c.entryID)
						}
					}
					if keep {
						if c.summaryEntryID != "" {
							if e, ok := lookupMem(c.summaryEntryID); ok {
								c.summaryResolved = true
								c.summaryVisible = !e.Removed
							} else {
								wantDBEntry(c.summaryEntryID)
							}
						}
						c.machineID, c.machine = sp.deliveryAlertMachineLocked(target, r.Machine, r.PaneID)
						if c.reason == "" {
							c.reason = promptUnknown.why()
						}
						candidates = append(candidates, c)
					}
				}
			}
		}
		if len(t.DeliveryFailures) == 0 {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(t.DeliveryFailures)) {
			df := t.DeliveryFailures[key]
			target := strings.TrimSpace(orStr(df.Target, key))
			if target == "" || target == receiptTarget || df.Confirmed != nil {
				continue
			}
			tid := orStr(strings.TrimSpace(df.TriggerID), t.ID)
			if tid == "" {
				continue
			}
			if target != routerName {
				w := sp.st.Workers[target]
				if w == nil || w.Ended || w.Stopped || (df.PaneID != "" && df.PaneID != w.PaneID) || w.CreatedAt.After(t.At) {
					continue
				}
			}
			at := df.FailedAt.UTC()
			if at.IsZero() && !t.At.IsZero() {
				at = t.At.UTC()
			}
			if at.IsZero() || now.Sub(at) > deliveryAlertMaxAge {
				continue
			}
			if dismissed[deliveryTriggerDismissKey(target, tid)] {
				continue
			}
			entryID := strings.TrimSpace(df.EntryID)
			if entryID != "" {
				if e, ok := lookupMem(entryID); ok && e.Removed {
					entryID = ""
				}
			}
			c := deliveryAlertCandidate{
				target:    target,
				triggerID: tid,
				reason:    clip(strings.TrimSpace(df.Reason), 200),
				at:        at,
				entryID:   entryID,
			}
			c.machineID, c.machine = sp.deliveryAlertMachineLocked(target, df.Machine, df.PaneID)
			if c.reason == "" {
				c.reason = promptUnknown.why()
			}
			candidates = append(candidates, c)
		}
	}
	return candidates, missingEntryIDs
}

func (sp *Super) loadEntriesByIDCtx(ctx context.Context, ids []string) (map[string]*Entry, error) {
	if sp == nil || sp.db == nil || len(ids) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := make(map[string]*Entry, len(ids))
	const chunkSize = 200
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		batch := ids[start:end]
		query := "SELECT data FROM entries WHERE id IN (?" + strings.Repeat(",?", len(batch)-1) + ")"
		if err := loadRowsContext(ctx, sp.db, query, func(e *Entry) {
			if e != nil && e.ID != "" {
				out[e.ID] = e
			}
		}, toAny(batch)...); err != nil {
			return out, err
		}
	}
	return out, nil
}

func buildDeliveryAlertViews(candidates []deliveryAlertCandidate, dbEntries map[string]*Entry) []resourceAlertView {
	if len(candidates) == 0 {
		return nil
	}
	type deliveryGroup struct {
		target   string
		ids      []string
		latest   deliveryAlertCandidate
		hasValid bool
	}
	var order []string
	groups := map[string]*deliveryGroup{}
	for _, c := range candidates {
		if c.requireCurrentReceipt && !c.entryResolved {
			e := dbEntries[c.entryID]
			if e == nil || e.Removed || e.TriggerID != c.triggerID {
				continue
			}
		}
		if c.summaryEntryID != "" {
			if c.summaryResolved {
				if c.summaryVisible {
					c.entryID = c.summaryEntryID
				}
			} else if e := dbEntries[c.summaryEntryID]; e != nil && !e.Removed {
				c.entryID = c.summaryEntryID
			}
		}
		g := groups[c.target]
		if g == nil {
			g = &deliveryGroup{target: c.target}
			groups[c.target] = g
			order = append(order, c.target)
		}
		g.ids = append(g.ids, c.triggerID)
		if !g.hasValid || !c.at.Before(g.latest.at) {
			g.latest = c
			g.hasValid = true
		}
	}
	if len(order) == 0 {
		return nil
	}
	items := make([]resourceAlertView, 0, len(order))
	for _, target := range order {
		g := groups[target]
		items = append(items, resourceAlertView{
			ID:              "delivery:" + target,
			MachineID:       g.latest.machineID,
			Machine:         g.latest.machine,
			Kind:            deliveryAlertKind,
			Severity:        "danger",
			Summary:         formatDeliveryAlertSummary(target, g.ids),
			Reason:          g.latest.reason,
			Since:           g.latest.at,
			EntryID:         g.latest.entryID,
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
		deliveryCandidates    []deliveryAlertCandidate
		missingEntryIDs       []string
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
		deliveryCandidates, missingEntryIDs = sp.collectDeliveryAlertCandidatesLocked(now, dismissed)
	}
	routerProblem = strings.TrimSpace(sp.routerProblem)
	routerProblemID, routerProblemSince, routerProblemFromTurn = routerTurnAlertIdentity(sp.routerTurn, routerProblem)
	sp.mu.Unlock()

	var dbEntries map[string]*Entry
	if len(missingEntryIDs) > 0 && sp.db != nil {
		var err error
		dbEntries, err = sp.loadEntriesByIDCtx(ctx, missingEntryIDs)
		if err != nil {
			markSnapshotDegraded(ctx)
			log.Printf("read delivery alert entries: %v", err)
		}
	}
	deliveryItems := buildDeliveryAlertViews(deliveryCandidates, dbEntries)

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
