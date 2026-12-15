package duomu

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const routerSendFailSummaryWindow = 30 * time.Minute

type routerSendFailBook struct {
	byTarget map[string]*routerSendFailSummary
	updated  []lateSummaryRef
}

type lateSummaryRef struct {
	entryID string
	at      time.Time
}

type routerSendFailSummary struct {
	entryID string
	thread  string
	items   []failedDeliveryItem
	at      time.Time
}

func formatRouterSendFailSummary(target string, items []failedDeliveryItem) string {
	if len(items) == 0 {
		return fmt.Sprintf("没能把消息送进 %s 的终端", target)
	}
	latest := items[len(items)-1]
	retries := 0
	for _, it := range items {
		retries = max(retries, it.Retries)
	}
	if len(items) == 1 {
		preview := ""
		if latest.Preview != "" {
			preview = "「" + latest.Preview + "」"
		}
		if retries > 0 {
			return fmt.Sprintf("没能把消息送进 %s 的终端（已自动重试 %d 次，#%s）%s：%s", target, retries, latest.TriggerID, preview, latest.Reason)
		}
		return fmt.Sprintf("没能把消息送进 %s 的终端（#%s）%s：%s", target, latest.TriggerID, preview, latest.Reason)
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, "#"+it.TriggerID)
	}
	var b strings.Builder
	if retries > 0 {
		fmt.Fprintf(&b, "没能把消息送进 %s 的终端（共 %d 条，已自动重试，涵盖 %s）：%s",
			target, len(items), strings.Join(ids, "、"), latest.Reason)
	} else {
		fmt.Fprintf(&b, "没能把消息送进 %s 的终端（共 %d 条，涵盖 %s）：%s",
			target, len(items), strings.Join(ids, "、"), latest.Reason)
	}
	for _, it := range items {
		if it.Preview != "" {
			fmt.Fprintf(&b, "\n- #%s「%s」：%s", it.TriggerID, it.Preview, it.Reason)
		} else {
			fmt.Fprintf(&b, "\n- #%s：%s", it.TriggerID, it.Reason)
		}
	}
	return b.String()
}

func routerSendFailItems(list []*Trigger, failure string) []failedDeliveryItem {
	reason := clip(strings.TrimSpace(failure), 160)
	out := make([]failedDeliveryItem, 0, len(list))
	for _, t := range list {
		entryID := ""
		if t.Receipt != nil {
			entryID = t.Receipt.EntryID
		}
		out = append(out, failedDeliveryItem{
			EntryID:   entryID,
			TriggerID: t.ID,
			Preview:   clip(firstLine(t.Text), 48),
			Reason:    reason,
			Retries:   t.RetryCount,
		})
	}
	return out
}

func (sp *Super) routerSendFailSummaryLocked(target string, list []*Trigger, failure string) (summaryID string, newNotice, updateRow *Entry, commit func()) {
	now := sp.now()
	thread := list[0].Thread
	added := routerSendFailItems(list, failure)
	var latestTracked *Trigger
	for i := len(list) - 1; i >= 0; i-- {
		if tracksDelivery(list[i], target) {
			latestTracked = list[i]
			break
		}
	}
	pane := ""
	if w := sp.st.Workers[target]; w != nil && !w.Ended {
		pane = w.PaneID
	}
	if pane == "" {
		if a := list[len(list)-1].Deliveries[target]; a.Pane != "" {
			pane = a.Pane
		}
	}

	windowStart := max(0, len(sp.st.Entries)-superSnapshotEntries)
	if sp.routerSendFails.byTarget != nil {
		if cur := sp.routerSendFails.byTarget[target]; cur != nil && cur.thread == thread && now.Sub(cur.at) <= routerSendFailSummaryWindow {
			if existing, idx := sp.entryLocked(cur.entryID); existing != nil && !existing.Removed && idx >= windowStart {
				nextItems := append(slices.Clone(cur.items), added...)
				row := *existing
				row.Text = formatRouterSendFailSummary(target, nextItems)
				row.FailedItems = slices.Clone(nextItems)
				if latestTracked != nil {
					row.TriggerID = latestTracked.ID
				}
				if pane != "" {
					row.PaneID = pane
				}
				return row.ID, nil, &row, func() {
					cur.items = nextItems
					cur.at = now
					sp.st.Entries[idx] = &row
				}
			}
		}
	}
	notice := &Entry{
		ID:          sp.st.nextID("e"),
		Role:        "event",
		Thread:      thread,
		At:          now,
		Ref:         target,
		Tone:        "error",
		PaneID:      pane,
		Text:        formatRouterSendFailSummary(target, added),
		FailedItems: slices.Clone(added),
	}
	if latestTracked != nil {
		notice.TriggerID = latestTracked.ID
	}
	return notice.ID, notice, nil, func() {
		if sp.routerSendFails.byTarget == nil {
			sp.routerSendFails.byTarget = map[string]*routerSendFailSummary{}
		}
		sp.routerSendFails.byTarget[target] = &routerSendFailSummary{
			entryID: notice.ID,
			thread:  thread,
			items:   added,
			at:      now,
		}
	}
}

func (sp *Super) clearRouterSendFailSummaryLocked(target string) {
	if sp.routerSendFails.byTarget != nil {
		delete(sp.routerSendFails.byTarget, target)
	}
}

func (sp *Super) clearRouterSendFailSummaryForLocked(target, summaryID string) {
	if sp.routerSendFails.byTarget != nil {
		if cur := sp.routerSendFails.byTarget[target]; cur != nil && cur.entryID == summaryID {
			delete(sp.routerSendFails.byTarget, target)
		}
	}
}

func (sp *Super) rememberLateSummaryLocked(summaryID string, now time.Time) {
	if summaryID == "" {
		return
	}
	sp.routerSendFails.updated = slices.DeleteFunc(sp.routerSendFails.updated, func(ref lateSummaryRef) bool {
		return ref.entryID == summaryID
	})
	sp.routerSendFails.updated = append(sp.routerSendFails.updated, lateSummaryRef{entryID: summaryID, at: now})
	if len(sp.routerSendFails.updated) > superSnapshotEntries {
		sp.routerSendFails.updated = sp.routerSendFails.updated[1:]
	}
}

func (sp *Super) hydrateSummaryEntryLocked(e *Entry, machines map[string]receiptMachine) *Entry {
	row := cloneEntry(e)
	if row.Removed {
		return row
	}
	ids := make(map[string]*Trigger, len(row.FailedItems)+1)
	if row.TriggerID != "" {
		if t, err := sp.deliveryTriggerLocked(row.TriggerID); err == nil && t != nil {
			ids[t.ID] = t
			if t.Receipt != nil {
				row.Receipt = sp.receiptViewLocked(t, machines)
			}
		}
	}
	for _, it := range row.FailedItems {
		if it.TriggerID != "" && ids[it.TriggerID] == nil {
			if t, err := sp.deliveryTriggerLocked(it.TriggerID); err == nil && t != nil {
				ids[t.ID] = t
			}
		}
	}
	sp.hydrateFailedItemsLocked(row, ids, nil, machines)
	return row
}

// lateSummaryViewsLocked returns recently modified summary rows so browsers
// viewing scrolled-out history update cached text, trigger_id, and failed_items.
func (sp *Super) lateSummaryViewsLocked(now time.Time, machines map[string]receiptMachine) map[string]*Entry {
	sp.routerSendFails.updated = slices.DeleteFunc(sp.routerSendFails.updated, func(ref lateSummaryRef) bool {
		return now.Sub(ref.at) > receiptReconcileFor
	})
	if len(sp.routerSendFails.updated) == 0 {
		return nil
	}
	views := make(map[string]*Entry, len(sp.routerSendFails.updated))
	for _, ref := range sp.routerSendFails.updated {
		if e, _ := sp.entryLocked(ref.entryID); e != nil {
			views[ref.entryID] = sp.hydrateSummaryEntryLocked(e, machines)
		}
	}
	if len(views) == 0 {
		return nil
	}
	return views
}

// hydrateFailedItemsLocked populates live receipt views on every covered failed
// send attached to a summary entry so callers can inspect and resend any item.
func (sp *Super) hydrateFailedItemsLocked(row *Entry, ids, stored map[string]*Trigger, machines map[string]receiptMachine) {
	if row == nil || len(row.FailedItems) == 0 {
		return
	}
	var latestActionable *failedDeliveryItem
	for i := range row.FailedItems {
		tid := row.FailedItems[i].TriggerID
		t := ids[tid]
		if t == nil && stored != nil {
			t = stored[tid]
		}
		if t != nil && t.Receipt != nil {
			r := sp.receiptViewLocked(t, machines)
			row.FailedItems[i].Receipt = r
			if r.State == "failed" || r.State == "unknown" {
				latestActionable = &row.FailedItems[i]
			}
		}
	}
	if row.Role == "event" && row.Tone == "error" && latestActionable != nil &&
		(row.Receipt == nil || (row.Receipt.State != "failed" && row.Receipt.State != "unknown")) {
		row.TriggerID = latestActionable.TriggerID
		row.Receipt = cloneDeliveryReceipt(latestActionable.Receipt)
	}
}

// hideFailedRouterSendEntry hides an individual failed router→worker send row
// only when it was explicitly linked to a failure summary that is visible in
// the current entries window.
func hideFailedRouterSendEntry(e *Entry, r *deliveryReceipt, visibleSummaries map[string]bool) bool {
	return e != nil && e.Role == "event" && e.Tone == "send" &&
		r != nil && !r.RoutedBack && (r.State == "failed" || r.State == "unknown") &&
		r.SummaryEntryID != "" && visibleSummaries[r.SummaryEntryID]
}

// suppressFailedRouterSendLateReceipt marks a failed router→worker send row
// removed for cached browser views only when its linked failure summary is
// visible in the live snapshot window.
func (sp *Super) suppressFailedRouterSendLateReceipt(t *Trigger, r *deliveryReceipt) {
	if t == nil || t.Receipt == nil || r == nil || t.Source != "router" || t.Receipt.SummaryEntryID == "" {
		return
	}
	summary, idx := sp.entryLocked(t.Receipt.SummaryEntryID)
	windowStart := max(0, len(sp.st.Entries)-superSnapshotEntries)
	if summary == nil || summary.Removed || idx < windowStart {
		return
	}
	e, _ := sp.entryLocked(t.Receipt.EntryID)
	if hideFailedRouterSendEntry(e, r, map[string]bool{summary.ID: true}) {
		r.State = "removed"
	}
}

func canReceiptAction(action string, r *deliveryReceipt) bool {
	return r != nil && r.Retry && (action == "retry" && r.State == "failed" ||
		action == "resend" && r.State == "unknown")
}

// retrySummaryItemLocked resends either a requested covered trigger or the next
// remaining failed item in a coalesced summary entry, keeping any earlier still-
// failed items retryable on the summary until every covered failure is handled.
func (sp *Super) retrySummaryItemLocked(summary *Entry, requestedTriggerID, action string, machines map[string]receiptMachine) (*deliveryReceipt, bool, error) {
	if summary == nil || summary.Role != "event" || summary.Tone != "error" || len(summary.FailedItems) == 0 {
		return nil, false, nil
	}
	var item failedDeliveryItem
	var t *Trigger
	var r *deliveryReceipt
	if requestedTriggerID != "" {
		pickIdx := slices.IndexFunc(summary.FailedItems, func(it failedDeliveryItem) bool {
			return it.TriggerID == requestedTriggerID
		})
		if pickIdx < 0 {
			return nil, true, fmt.Errorf("未找到可重发的事件 #%s", requestedTriggerID)
		}
		item = summary.FailedItems[pickIdx]
		var err error
		t, err = sp.deliveryTriggerLocked(item.TriggerID)
		if err != nil {
			return nil, true, err
		}
		if t == nil || t.Receipt == nil {
			return nil, true, fmt.Errorf("投递状态已变化，请刷新后再试")
		}
		r = sp.receiptViewLocked(t, machines)
		if !canReceiptAction(action, r) {
			return nil, true, fmt.Errorf("投递状态已变化，请刷新后再试")
		}
	} else {
		// Prefer the summary's current TriggerID if still actionable; otherwise
		// pick the latest remaining actionable item in FailedItems.
		order := make([]int, 0, len(summary.FailedItems))
		if curIdx := slices.IndexFunc(summary.FailedItems, func(it failedDeliveryItem) bool {
			return it.TriggerID == summary.TriggerID
		}); curIdx >= 0 {
			order = append(order, curIdx)
		}
		for i := len(summary.FailedItems) - 1; i >= 0; i-- {
			if len(order) == 0 || order[0] != i {
				order = append(order, i)
			}
		}
		for _, idx := range order {
			cand := summary.FailedItems[idx]
			ct, err := sp.deliveryTriggerLocked(cand.TriggerID)
			if err != nil {
				return nil, true, err
			}
			if ct == nil || ct.Receipt == nil {
				continue
			}
			cr := sp.receiptViewLocked(ct, machines)
			if canReceiptAction(action, cr) {
				item, t, r = cand, ct, cr
				break
			}
		}
		if t == nil {
			return nil, true, fmt.Errorf("投递状态已变化，请刷新后再试")
		}
	}

	targetEntry := summary
	if item.EntryID != "" {
		if orig, _ := sp.entryLocked(item.EntryID); orig != nil && orig.TriggerID == t.ID {
			targetEntry = orig
		}
	}
	if err := sp.retryReceiptLocked(targetEntry, t, r); err != nil {
		return nil, true, err
	}
	latestTarget, _ := sp.entryLocked(targetEntry.ID)
	current, err := sp.deliveryTriggerLocked(latestTarget.TriggerID)
	if err != nil {
		return nil, true, err
	}
	if targetEntry.ID != summary.ID {
		sp.updateSummaryAfterItemRetryLocked(summary.ID, item.TriggerID, current.ID, r.Target)
	}
	return sp.receiptViewLocked(current, machines), true, nil
}

func (sp *Super) pickRemainingSummaryTriggerLocked(items []failedDeliveryItem) string {
	for i := len(items) - 1; i >= 0; i-- {
		t, err := sp.deliveryTriggerLocked(items[i].TriggerID)
		if err == nil && t != nil && t.Receipt != nil && (t.Receipt.State == "failed" || t.Receipt.State == "unknown") {
			return t.ID
		}
	}
	return items[len(items)-1].TriggerID
}

// prepareSummaryRemoveItemLocked builds an updated summary entry after one
// covered trigger is resent or late-confirmed, advancing TriggerID to the next
// remaining failed item (or retiring the failure summary when late confirmation
// clears the last remaining item).
func (sp *Super) prepareSummaryRemoveItemLocked(summaryID, removedTriggerID, fallbackTriggerID, target string, lateConfirm bool) (*Entry, func()) {
	if summaryID == "" {
		return nil, nil
	}
	summary, idx := sp.entryLocked(summaryID)
	if summary == nil || len(summary.FailedItems) == 0 {
		return nil, nil
	}
	remaining := make([]failedDeliveryItem, 0, len(summary.FailedItems))
	for _, it := range summary.FailedItems {
		if it.TriggerID != removedTriggerID {
			remaining = append(remaining, it)
		}
	}
	if len(remaining) == len(summary.FailedItems) && summary.TriggerID != removedTriggerID {
		return nil, nil
	}
	row := *summary
	row.FailedItems = remaining
	if len(remaining) > 0 {
		row.TriggerID = sp.pickRemainingSummaryTriggerLocked(remaining)
		row.Text = formatRouterSendFailSummary(target, remaining)
	} else {
		row.TriggerID = fallbackTriggerID
		if lateConfirm {
			row.Removed = true
			row.Tone = "info"
			row.Text = fmt.Sprintf("发往 %s 的消息已确认送进会话", target)
		}
	}
	commit := func() {
		if idx >= 0 {
			sp.st.Entries[idx] = &row
		}
		if sp.routerSendFails.byTarget != nil {
			if cur := sp.routerSendFails.byTarget[target]; cur != nil && cur.entryID == summaryID {
				if len(remaining) == 0 {
					delete(sp.routerSendFails.byTarget, target)
				} else {
					cur.items = slices.Clone(remaining)
				}
			}
		}
		sp.rememberLateSummaryLocked(summaryID, time.Now())
	}
	return &row, commit
}

func (sp *Super) summaryRowsForLateConfirmLocked(t *Trigger, late bool) ([]*Entry, func()) {
	if !late || t == nil || t.Receipt == nil || t.Receipt.SummaryEntryID == "" {
		return nil, nil
	}
	row, commit := sp.prepareSummaryRemoveItemLocked(t.Receipt.SummaryEntryID, t.ID, t.ID, t.Receipt.Target, true)
	if row == nil {
		return nil, nil
	}
	return []*Entry{row}, commit
}

// updateSummaryAfterItemRetryLocked removes a retried trigger from its linked
// summary and advances TriggerID to the next remaining failed item (or points
// to the retried trigger once every covered item has been resent).
func (sp *Super) updateSummaryAfterItemRetryLocked(summaryID, retriedTriggerID, nextTriggerID, target string) {
	row, commit := sp.prepareSummaryRemoveItemLocked(summaryID, retriedTriggerID, nextTriggerID, target, false)
	if row == nil {
		return
	}
	if err := sp.saveDeliveryStateLocked(nil, nil, nil, row); err != nil {
		return
	}
	commit()
	sp.changed()
}
