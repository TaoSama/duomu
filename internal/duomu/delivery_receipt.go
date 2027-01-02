package duomu

import (
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A receipt records only observed milestones. In particular, accepting input
// and finding it in the terminal or transcript do not establish that it was read.
type deliveryReceipt struct {
	TriggerID      string            `json:"trigger_id,omitempty"`
	EntryID        string            `json:"entry_id,omitempty"`
	State          string            `json:"state"`
	Target         string            `json:"target,omitempty"`
	Machine        string            `json:"machine"`
	Name           string            `json:"machine_name,omitempty"`
	PaneID         string            `json:"pane_id,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	RejectClass    string            `json:"reject_class,omitempty"`
	SummaryEntryID string            `json:"summary_entry_id,omitempty"`
	Received       *time.Time        `json:"received,omitempty"`
	Started        *time.Time        `json:"started,omitempty"`
	Submitted      *time.Time        `json:"submitted,omitempty"`
	Confirmed      *time.Time        `json:"confirmed,omitempty"`
	Finished       *time.Time        `json:"finished,omitempty"`
	Retry          bool              `json:"retry,omitempty"`
	RoutedBack     bool              `json:"routed_back,omitempty"`
	Baseline       *deliveryBaseline `json:"baseline,omitempty"`
}

// Machine-readable reasons a delivery could not be confirmed. Reason is the
// human-readable sentence; RejectClass stays stable for filtering and tells
// which evidence gate refused the attempt. An empty class means the cause
// could not be determined from the available evidence.
const (
	// rejectClassNetwork: the node connection dropped, so screen/log evidence
	// could not be read back even though the pane itself still exists.
	rejectClassNetwork = "network"
	// rejectClassPane: the target pane died or was replaced, so the pane-id
	// equality gate refused a read from a stale generation.
	rejectClassPane = "pane"
	// rejectClassGeneration: a manual retry replaced the entry's current
	// trigger, so a late reply referencing the old attempt cannot confirm the
	// new one.
	rejectClassGeneration = "generation"
	// rejectClassScreen: the pane was readable but the probe never appeared on
	// screen (agent not ready, input stuck in the box, or already cleared).
	rejectClassScreen = "screen"
	// rejectClassLog: the transcript/log anchor was missing or broken.
	rejectClassLog = "log"
	// rejectClassBusy: the pane was occupied by background work and the
	// delivery queued until its read-back window expired.
	rejectClassBusy = "busy"
)

func receiptTime() *time.Time {
	now := time.Now()
	return &now
}

// rejectClassForPrompt maps an immediate prompt_unconfirmed verdict to the
// evidence gate that refused it. promptUnknown means the pane could not be
// read at all, whose network/pane cause is decided later from the actual read
// error, so it intentionally returns "" rather than guessing.
func rejectClassForPrompt(reason string, baseline *deliveryBaseline) string {
	if baseline != nil && !baseline.LogOK {
		return rejectClassLog
	}
	switch reason {
	case promptTyped.why(), promptMissing.why():
		return rejectClassScreen
	default:
		return ""
	}
}

func trackReceipt(e *Entry, t *Trigger, target, machine string) {
	e.TriggerID = t.ID
	t.Receipt = &deliveryReceipt{EntryID: e.ID, Target: target, Machine: machine}
}

type receiptMachine struct {
	name    string
	offline bool
}

func (s *Server) receiptMachines() map[string]receiptMachine {
	out := map[string]receiptMachine{"": {name: "hub"}}
	h := s.herdr
	if h == nil {
		return out
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for id, m := range h.remote {
		out[id] = receiptMachine{name: m.Name, offline: !m.Online}
	}
	return out
}

func (sp *Super) receiptViewLocked(t *Trigger, machines map[string]receiptMachine) *deliveryReceipt {
	r := deliveryReceipt{Target: routerName}
	if t.Receipt != nil {
		r = *cloneDeliveryReceipt(t.Receipt)
	}
	r.Baseline = nil
	received := t.At
	r.Received, r.TriggerID = &received, t.ID
	if r.Target == routerName && t.Status == "queued" && len(t.Deliveries) == 0 {
		r.Machine = sp.routerOnLocked()
	}
	if attempt, ok := t.Deliveries[r.Target]; ok {
		started := attempt.At
		r.Started, r.PaneID, r.Machine = &started, attempt.Pane, machineOf(attempt.Pane)
		if attempt.ReadBack != nil {
			r.Submitted = cloneTimePtr(attempt.ReadBack.Submitted)
		}
	}
	m, known := machines[r.Machine]
	r.Name = m.name
	if !known {
		r.Name = r.Machine
	}
	if r.Target == routerName && (r.State == "" || r.State == "delivered") && sp.triggerStatusLocked(t) == routerInterrupted {
		r.State = routerInterrupted
		return &r
	}
	if r.State == "launching" {
		r.State = "sending"
		return &r
	}
	if r.State != "" {
		r.Retry = !r.RoutedBack && (r.State == "failed" || r.State == "unknown") && sp.canRetryReceiptLocked(t, r)
		return &r
	}
	switch t.Status {
	case "delivered":
		r.State = "delivered"
	case "failed":
		r.State, r.Reason = "unknown", "未能确认消息已写入会话"
	case "ignored":
		r.State, r.Reason = "failed", "来源策略未投递这条消息"
	case "queued":
		switch {
		case r.Started != nil || t.RetryCount > 0:
			r.State = "sending"
		case !known || m.offline:
			r.State, r.Reason = "offline", r.Name+" 离线"
		default:
			r.State = "queued"
		}
	}
	return &r
}

func (sp *Super) canRetryReceiptLocked(t *Trigger, r deliveryReceipt) bool {
	if r.Target == routerName {
		return true
	}
	w := sp.st.Workers[r.Target]
	return w != nil && !w.Ended && (r.PaneID == "" || r.PaneID == w.PaneID) && !w.CreatedAt.After(t.At)
}

func receiptTriggerID(e *Entry) string {
	if e.TriggerID == "" && e.Role == "user" {
		// Older chat entries and their triggers were allocated consecutively.
		return fmt.Sprintf("t%d", idNum(e.ID)+1)
	}
	return e.TriggerID
}

func (sp *Super) historicalReceiptTriggers(entries []*Entry) map[string]*Trigger {
	ids := make(map[string]*Trigger)
	var wanted []string
	for _, e := range entries {
		if id := receiptTriggerID(e); id != "" {
			wanted = append(wanted, id)
		}
		for _, item := range e.FailedItems {
			if item.TriggerID != "" {
				wanted = append(wanted, item.TriggerID)
			}
		}
	}
	if len(wanted) > 0 {
		query := "SELECT data FROM triggers WHERE id IN (?" + strings.Repeat(",?", len(wanted)-1) + ")"
		if err := loadRows(sp.db, query, func(t *Trigger) { ids[t.ID] = t }, toAny(wanted)...); err != nil {
			log.Printf("load historical chat receipts: %v", err)
		}
	}
	return ids
}

func (sp *Super) receiptEntriesLocked(entries []*Entry, machines map[string]receiptMachine, stored map[string]*Trigger) []*Entry {
	ids := make(map[string]*Trigger, len(sp.st.Triggers))
	for _, t := range sp.st.Triggers {
		ids[t.ID] = t
	}
	visibleSummaries := make(map[string]bool)
	for _, e := range entries {
		if e != nil && !e.Removed && e.Role == "event" && e.Tone == "error" {
			visibleSummaries[e.ID] = true
		}
	}
	out := make([]*Entry, 0, len(entries))
	for _, e := range entries {
		if e.quietAsk() {
			continue
		}
		id := receiptTriggerID(e)
		t := ids[id]
		if t == nil {
			t = stored[id]
		}
		row := cloneEntry(e)
		if row.ReportSource != nil {
			row.ReportSource.Session = ""
		}
		if t != nil && (e.TriggerID != "" || t.Source == "chat" && t.Ref == e.ID) {
			// Local choices such as skipping a skill suggestion finish without
			// a delivery. A synthetic failure would offer an invalid delete.
			if t.Source == "chat" && t.Action == "ignore" && t.Status == "ignored" && t.Receipt == nil {
				row.Receipt = nil
			} else {
				row.Receipt = sp.receiptViewLocked(t, machines)
			}
		}
		sp.hydrateFailedItemsLocked(row, ids, stored, machines)
		if hideFailedRouterSendEntry(row, row.Receipt, visibleSummaries) {
			continue
		}
		out = append(out, row)
	}
	return out
}

func (sp *Super) offlineReceiptsLocked(machines map[string]receiptMachine) []deliveryReceipt {
	var out []deliveryReceipt
	for _, t := range sp.st.Triggers {
		if t.Source != wbAskSource && t.Receipt != nil && t.Receipt.EntryID != "" && t.Status == "queued" {
			if r := sp.receiptViewLocked(t, machines); r.State == "offline" {
				out = append(out, *r)
			}
		}
	}
	return out
}

func (sp *Super) failReceiptsLocked(triggers []*Trigger, reason, pane string) {
	if len(triggers) == 0 {
		return
	}
	if sp.updateDeliveryLocked(triggers, nil, func(t *Trigger) {
		r := *t.Receipt
		r.State, r.Reason, r.PaneID, r.Finished = "failed", reason, pane, receiptTime()
		t.Receipt, t.Status, t.Targets = &r, "failed", nil
	}) {
		for _, t := range triggers {
			if t.Receipt != nil {
				sp.clearLogBaselineBrokenLocked(t.ID, t.Receipt.Baseline)
			}
		}
	}
	sp.changed()
}

func (sp *Super) recoverReceiptLaunches() {
	for _, t := range sp.st.Triggers {
		if t.Receipt == nil || t.Receipt.State != "launching" {
			continue
		}
		if w := sp.st.Workers[t.Receipt.Target]; w != nil && !w.Ended && !w.Stopped && w.Status == "starting" {
			// Keep starting/launching intact until recoverStartingWorkers
			// confirms recovery or failure and settles the receipt.
			sp.startingRecoveryPending = true
			continue
		}
		t.Receipt.State = ""
		sp.dirty = true
	}
}

func (s *Server) superReceiptAction(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Action    string   `json:"action"`
		IDs       []string `json:"ids"`
		TriggerID string   `json:"trigger_id,omitempty"`
	}
	if !decode(w, req, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	machines := s.receiptMachines()
	var remove []*Trigger
	ids := slices.Compact(slices.Sorted(slices.Values(body.IDs)))
	for _, id := range ids {
		e, _ := sp.entryLocked(id)
		if e == nil || e.Thread != mainThread || e.TriggerID == "" {
			continue
		}
		if len(body.IDs) == 1 && (body.Action == "retry" || body.Action == "resend") && len(e.FailedItems) > 0 {
			view, handled, err := sp.retrySummaryItemLocked(e, strings.TrimPrefix(strings.TrimSpace(body.TriggerID), "#"), body.Action, machines)
			if handled {
				if err != nil {
					writeJSON(w, 409, map[string]string{"error": err.Error()})
					return
				}
				writeJSON(w, 200, map[string]any{"receipts": []*deliveryReceipt{view}})
				return
			}
		}
		t, err := sp.deliveryTriggerLocked(e.TriggerID)
		if err != nil {
			queuedWriteError(w, err)
			return
		}
		if t == nil || t.Receipt == nil {
			continue
		}
		r := sp.receiptViewLocked(t, machines)
		switch {
		case body.Action == "cancel" && r.State == "offline",
			body.Action == "delete" && r.State == "failed":
			remove = append(remove, t)
		case len(body.IDs) == 1 && canReceiptAction(body.Action, r):
			summaryID := t.Receipt.SummaryEntryID
			err := sp.retryReceiptLocked(e, t, r)
			if err != nil {
				writeJSON(w, 409, map[string]string{"error": err.Error()})
				return
			}
			latest, _ := sp.entryLocked(e.ID)
			current, err := sp.deliveryTriggerLocked(latest.TriggerID)
			if err != nil {
				queuedWriteError(w, err)
				return
			}
			if summaryID != "" {
				sp.updateSummaryAfterItemRetryLocked(summaryID, t.ID, current.ID, r.Target)
			}
			writeJSON(w, 200, map[string]any{"receipts": []*deliveryReceipt{sp.receiptViewLocked(current, machines)}})
			return
		}
	}
	if len(remove) > 0 {
		if err := sp.removeReceiptsLocked(remove); err != nil {
			queuedWriteError(w, err)
			return
		}
		receipts := make([]*deliveryReceipt, 0, len(remove))
		for _, t := range remove {
			receipts = append(receipts, sp.receiptViewLocked(t, machines))
		}
		writeJSON(w, 200, map[string]any{"receipts": receipts})
		return
	}
	writeJSON(w, 409, map[string]string{"error": "投递状态已变化，请刷新后再试"})
}

func (sp *Super) removeReceiptsLocked(triggers []*Trigger) error {
	if err := sp.flushLocked(); err != nil {
		return err
	}
	next := make([]Trigger, 0, len(triggers))
	rows := make([]*Entry, 0, len(triggers))
	indexes := make([]int, 0, len(triggers))
	for _, t := range triggers {
		e, index := sp.entryLocked(t.Receipt.EntryID)
		if e == nil {
			return fmt.Errorf("missing receipt entry %s", t.Receipt.EntryID)
		}
		row := *e
		row.Removed = true
		rows, indexes = append(rows, &row), append(indexes, index)
		r, tr := *t.Receipt, *t
		r.State = "removed"
		tr.Receipt = &r
		if !r.RoutedBack || tr.Status != "queued" {
			tr.Status, tr.Targets = "ignored", nil
		}
		next = append(next, tr)
	}
	if err := sp.saveDeliveryStateLocked(next, nil, nil, rows...); err != nil {
		return err
	}
	var recomputeTopics []string
	seenTopics := map[string]bool{}
	for i, t := range triggers {
		if t.Receipt != nil {
			sp.clearLogBaselineBrokenLocked(t.ID, t.Receipt.Baseline)
		}
		t.Receipt, t.Status, t.Targets = next[i].Receipt, next[i].Status, next[i].Targets
		if index := indexes[i]; index >= 0 {
			sp.st.Entries[index] = rows[i]
		}
		if rows[i].Topic != "" && isMainThread(rows[i].Thread) && isTopicChatEntry(rows[i]) && !seenTopics[rows[i].Topic] {
			seenTopics[rows[i].Topic] = true
			recomputeTopics = append(recomputeTopics, rows[i].Topic)
		}
		delete(sp.pinnedCache, rows[i].ID)
		sp.st.Pinned = slices.DeleteFunc(sp.st.Pinned, func(id string) bool { return id == rows[i].ID })
	}
	if err := sp.recomputeTopicChatAtBatchLocked(recomputeTopics); err != nil {
		log.Printf("recompute topic chat time after removing receipts: %v", err)
	}
	if view, err := readMainChat(sp.db, idNum(sp.mainRead.ID)); err != nil {
		log.Printf("refresh read position after removing receipts: %v", err)
	} else {
		sp.mainRead = view
	}
	sp.changed()
	return nil
}

func (sp *Super) retryReceiptLocked(e *Entry, t *Trigger, r *deliveryReceipt) error {
	row := *e
	next, th := sp.prepareTriggerLocked(t.Source, t.Thread, t.From, t.Text, "", r.Target, t.Ref)
	next.PromptNote = t.PromptNote
	next.Immediate = true
	trackReceipt(&row, next, r.Target, r.Machine)
	// A new ID keeps read-back from matching the earlier attempt.
	if err := sp.commitTriggerLocked(next, th, nil, nil, &row); err != nil {
		return err
	}
	if t.Receipt != nil {
		sp.clearLogBaselineBrokenLocked(t.ID, t.Receipt.Baseline)
	}
	_, index := sp.entryLocked(e.ID)
	if index >= 0 {
		sp.st.Entries[index] = &row
	}
	sp.rememberReceiptLocked(next)
	if r.Target == routerName {
		sp.wakeRouterLoop()
	} else if e.Role == "event" && e.Tone == "error" {
		sp.clearRouterSendFailSummaryForLocked(r.Target, e.ID)
	}
	return nil
}
