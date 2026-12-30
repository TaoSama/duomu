package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	convRetryAlreadyExecutedMsg  = "这个确认动作已经办过了，无需再重试"
	convRetryUncertainBlockedMsg = "这个确认动作结果不明，暂不重放，请先到飞书核对是否已发出"
	reconcileStaleTimeout        = 5 * time.Second
)

// ownerConfirmItemStatus describes the per-action execution state for an
// owner-approved trigger when the user retries it.
type ownerConfirmItemStatus struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Label  string `json:"label"`
	Status string `json:"status"` // pending | succeeded | uncertain | canceled | expired
	Reason string `json:"reason,omitempty"`
}

type ownerConfirmRetryPlan struct {
	Items     []ownerConfirmItemStatus
	Pending   []ownerConfirm
	Succeeded int
	Uncertain int
	Canceled  int
	Expired   int
}

func (p ownerConfirmRetryPlan) allSucceeded() bool {
	return len(p.Items) > 0 && p.Succeeded > 0 && len(p.Pending) == 0 && p.Uncertain == 0
}

func (p ownerConfirmRetryPlan) blockedByUncertain() bool {
	return len(p.Items) > 0 && len(p.Pending) == 0 && p.Uncertain > 0
}

func (p ownerConfirmRetryPlan) hasPartialHistory() bool {
	return len(p.Pending) > 0 && (p.Succeeded > 0 || p.Uncertain > 0 || p.Canceled > 0 || p.Expired > 0)
}

func (sp *Super) ownerConfirmRetryPlanLocked(conv InboxConv, topic string, trig *Trigger) ownerConfirmRetryPlan {
	var plan ownerConfirmRetryPlan
	if sp == nil || trig == nil || len(trig.OwnerApproved) == 0 {
		return plan
	}
	ask := conv.askOf(topic)
	now := sp.now()
	var host *extHost
	if sp.s != nil {
		host = sp.s.ext
	}
	var checkedHold, hasHold bool
	for _, c := range trig.OwnerApproved {
		item := ownerConfirmItemStatus{
			ID:     c.ID,
			Action: c.Action,
			Label:  host.shortConfirmLabel(c),
		}
		if slices.ContainsFunc(ask.Confirms, func(p ownerConfirm) bool {
			return p.ID == c.ID && p.Approved && !p.expired(now)
		}) {
			item.Status = "pending"
			plan.Pending = append(plan.Pending, c)
			plan.Items = append(plan.Items, item)
			continue
		}
		if st, ok := findConfirmState(ask.ConfirmStates, c.ID); ok {
			item.Reason = st.Reason
			switch st.State {
			case ownerConfirmStateSucceeded:
				item.Status = "succeeded"
				plan.Succeeded++
			case ownerConfirmStateClaimed, ownerConfirmStateUncertain:
				item.Status = "uncertain"
				plan.Uncertain++
			case ownerConfirmStateCanceled:
				item.Status = "canceled"
				plan.Canceled++
			default:
				item.Status = "uncertain"
				plan.Uncertain++
			}
			plan.Items = append(plan.Items, item)
			continue
		}
		if c.expired(now) {
			item.Status = "expired"
			plan.Expired++
			plan.Items = append(plan.Items, item)
			continue
		}
		// Pre-upgrade legacy consumed confirm (absent from Confirms and no
		// ConfirmStates record, not expired, and no newer owner hold).
		if !checkedHold {
			checkedHold = true
			hasHold = sp.hasNewerOwnerHoldLocked(trig)
		}
		if !hasHold {
			item.Status = "succeeded"
			plan.Succeeded++
		} else {
			item.Status = "canceled"
			plan.Canceled++
		}
		plan.Items = append(plan.Items, item)
	}
	return plan
}

func confirmStatusTagZH(status string) string {
	switch status {
	case "succeeded":
		return "已办"
	case "pending":
		return "未办（将重试）"
	case "uncertain":
		return "不确定（不重放，请核对）"
	case "canceled":
		return "已取消"
	case "expired":
		return "已过期"
	default:
		return status
	}
}

func formatOwnerConfirmItemsDetail(items []ownerConfirmItemStatus) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for i, it := range items {
		parts = append(parts, fmt.Sprintf("%d. %s：%s", i+1, it.Label, confirmStatusTagZH(it.Status)))
	}
	return strings.Join(parts, "；")
}

func formatOwnerConfirmBlockedMsg(plan ownerConfirmRetryPlan) string {
	if len(plan.Items) == 1 && plan.Uncertain == 1 {
		return convRetryUncertainBlockedMsg
	}
	var counts []string
	if plan.Succeeded > 0 {
		counts = append(counts, fmt.Sprintf("已办 %d 项", plan.Succeeded))
	}
	if plan.Uncertain > 0 {
		counts = append(counts, fmt.Sprintf("不确定 %d 项", plan.Uncertain))
	}
	if plan.Canceled > 0 {
		counts = append(counts, fmt.Sprintf("已取消 %d 项", plan.Canceled))
	}
	if plan.Expired > 0 {
		counts = append(counts, fmt.Sprintf("已过期 %d 项", plan.Expired))
	}
	return fmt.Sprintf("确认动作结果不明，暂不重放，请先到飞书核对（%s）：%s",
		strings.Join(counts, "，"), formatOwnerConfirmItemsDetail(plan.Items))
}

func formatOwnerConfirmRetrySummary(plan ownerConfirmRetryPlan, channelLabel string) string {
	var counts []string
	if plan.Succeeded > 0 {
		counts = append(counts, fmt.Sprintf("已办 %d 项", plan.Succeeded))
	}
	if len(plan.Pending) > 0 {
		counts = append(counts, fmt.Sprintf("重试未办 %d 项", len(plan.Pending)))
	}
	if plan.Uncertain > 0 {
		counts = append(counts, fmt.Sprintf("不确定 %d 项未重放", plan.Uncertain))
	}
	if plan.Canceled > 0 {
		counts = append(counts, fmt.Sprintf("已取消 %d 项", plan.Canceled))
	}
	if plan.Expired > 0 {
		counts = append(counts, fmt.Sprintf("已过期 %d 项", plan.Expired))
	}
	return fmt.Sprintf("已切至 %s 只重试未办确认动作（%s）：%s",
		channelLabel, strings.Join(counts, "，"), formatOwnerConfirmItemsDetail(plan.Items))
}

func (sp *Super) trimTriggerOwnerApprovedLocked(trig *Trigger, remaining []ownerConfirm) {
	if sp == nil || trig == nil {
		return
	}
	if inMem := sp.st.trigger(trig.ID); inMem != nil {
		inMem.OwnerApproved = slices.Clone(remaining)
	}
	trig.OwnerApproved = slices.Clone(remaining)
}

func (sp *Super) hasNewerOwnerHoldLocked(trig *Trigger) bool {
	if sp == nil || trig == nil || trig.Thread == "" {
		return false
	}
	origNum := idNum(trig.ID)
	for _, other := range sp.st.Triggers {
		if other == nil || other.Thread != trig.Thread || idNum(other.ID) <= origNum {
			continue
		}
		if other.LarkRequest != nil && other.LarkRequest.Actor != larkOwner {
			continue
		}
		if ownerHoldsBack.MatchString(other.Text) {
			return true
		}
	}
	return false
}

func clearEntryRetryFields(e *Entry) bool {
	if e == nil || (e.RetryTrigger == "" && e.RetryExt == "" && e.RetryConv == "") {
		return false
	}
	e.RetryTrigger = ""
	e.RetryExt = ""
	e.RetryConv = ""
	return true
}

func convMatchesEntry(convKey, entryConv string) bool {
	if convKey == "" || entryConv == "" {
		return false
	}
	if convKey == entryConv {
		return true
	}
	base, _, _ := strings.Cut(convKey, "#")
	return base == entryConv
}

func deliveryListContainsTrigger(list []*Trigger, trigID string) bool {
	if trigID == "" {
		return false
	}
	for _, t := range list {
		if t != nil && t.ID == trigID && t.Source != "timer" {
			return true
		}
	}
	return false
}

// isPendingExternalConvReplyLocked reports whether trigID is a real external
// conversation request still awaiting a reply back to the chat (never a timer,
// system notice, watch approval/reaction, or already-answered request).
func (sp *Super) isPendingExternalConvReplyLocked(wk *Worker, trigID string) bool {
	if sp == nil || wk == nil || wk.Conv == "" || trigID == "" {
		return false
	}
	t, err := sp.deliveryTriggerLocked(trigID)
	if err != nil || t == nil {
		return false
	}
	if !strings.HasPrefix(t.Thread, extThreadPrefix) {
		return false
	}
	switch t.Source {
	case "timer", "system", "worker", "router", "chat":
		return false
	}
	if t.WatchReplyMode == watchReplyModeApproval {
		return false
	}
	_, convID, ok := channelOf(t.Thread)
	if !ok {
		return false
	}
	baseConv, _, _ := strings.Cut(wk.Conv, "#")
	if convID != baseConv {
		return false
	}
	if sp.hasConvReplyInOutboxLocked(baseConv, trigID) {
		return false
	}
	return true
}

func (sp *Super) hasConvReplyInOutboxLocked(conv, trigID string) bool {
	if sp == nil || conv == "" || trigID == "" {
		return false
	}
	var db *sql.DB
	if sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil && sp.s.ext.store.db != nil {
		db = sp.s.ext.store.db
	} else {
		db = sp.db
	}
	if db == nil {
		return false
	}
	hit, err := hasConvReplyInOutboxExec(db, conv, trigID)
	return err == nil && hit
}

// hasConvReplyInOutboxExec reports whether a final answer/result for triggerID
// has already entered the outbox (pending, deferred, sent, or uncertain) or
// been recorded in ext_trigger_answers. Progress placeholders do not count.
func hasConvReplyInOutboxExec(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, conv, triggerID string) (bool, error) {
	if q == nil || conv == "" || triggerID == "" {
		return false, nil
	}
	var hit int
	err := q.QueryRow(`
		SELECT 1 FROM ext_trigger_answers
		WHERE conv = ? AND trigger_id = ?
		UNION ALL
		SELECT 1 FROM ext_outbox
		WHERE conv = ?
		  AND state IN (?, ?, ?, ?)
		  AND (json_extract(data, '$.trigger') = ? OR COALESCE(json_extract(data, '$.report'), '') = ?)
		  AND json_extract(data, '$.kind') IN (?, ?)
		LIMIT 1`,
		conv, triggerID,
		conv, outPending, extproto.DeliverySent, extproto.DeliveryDeferred, extproto.DeliveryUncertain,
		triggerID, triggerID,
		extproto.KindAnswer, extproto.KindResult,
	).Scan(&hit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// convStoppedBeforeReplyMsgLocked builds a user-facing stop-before-reply card
// using only the conversation display name (never internal worker names or IDs).
func (sp *Super) convStoppedBeforeReplyMsgLocked(wk *Worker) string {
	displayName := ""
	if sp != nil && sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil && wk != nil && wk.Conv != "" {
		baseConv, _, _ := strings.Cut(wk.Conv, "#")
		if c, ok := sp.s.ext.store.conv(baseConv); ok {
			displayName = strings.TrimSpace(c.Name)
		}
	}
	if displayName == "" {
		return "该外部会话在回复前已停止，这条请求未发回外部会话。"
	}
	return fmt.Sprintf("「%s」在回复前已停止，这条请求未发回外部会话。", displayName)
}

// clearConvRetryEntriesLocked strips retry_trigger metadata from matching main
// chat error cards in memory and any older persisted rows outside sp.st.Entries.
func (sp *Super) clearConvRetryEntriesLocked(triggerIDs []string) bool {
	if sp == nil || len(triggerIDs) == 0 {
		return false
	}
	want := make(map[string]bool, len(triggerIDs))
	uniqueIDs := make([]string, 0, len(triggerIDs))
	for _, id := range triggerIDs {
		if id != "" && !want[id] {
			want[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(want) == 0 {
		return false
	}
	changed := false
	inMem := make(map[string]bool, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e == nil {
			continue
		}
		inMem[e.ID] = true
		if want[e.RetryTrigger] && clearEntryRetryFields(e) {
			changed = true
		}
	}
	if sp.db != nil && sp.clearConvRetryEntriesInDBLocked(uniqueIDs, inMem) {
		changed = true
	}
	if changed {
		sp.changed()
	}
	return changed
}

func (sp *Super) clearConvRetryEntriesInDBLocked(triggerIDs []string, skipIDs map[string]bool) bool {
	if sp == nil || sp.db == nil || len(triggerIDs) == 0 {
		return false
	}
	const chunkSize = 500
	var ids []string
	for start := 0; start < len(triggerIDs); start += chunkSize {
		chunk := triggerIDs[start:min(start+chunkSize, len(triggerIDs))]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := sp.db.Query(
			`SELECT id FROM entries WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != '' AND json_extract(data, '$.retry_trigger') IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			log.Printf("clear conv retry entries in db: %v", err)
			return false
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err == nil && id != "" && !skipIDs[id] {
				ids = append(ids, id)
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("clear conv retry entries scan: %v", err)
		}
		rows.Close()
	}
	if len(ids) == 0 {
		return false
	}
	updated := false
	for start := 0; start < len(ids); start += chunkSize {
		chunk := ids[start:min(start+chunkSize, len(ids))]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		res, err := sp.db.Exec(
			`UPDATE entries SET data = json_remove(data, '$.retry_trigger', '$.retry_ext', '$.retry_conv') WHERE id IN (`+placeholders+`)`,
			args...,
		)
		if err != nil {
			log.Printf("clear conv retry entries batch update: %v", err)
			continue
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			updated = true
		}
	}
	return updated
}

// clearConvTriggerFailureLocked clears worker error state and main-chat card
// retry buttons tied ONLY to triggerID on convKey.
func (sp *Super) clearConvTriggerFailureLocked(convKey, triggerID string) bool {
	if sp == nil || triggerID == "" {
		return false
	}
	changed := false
	for _, cand := range sp.st.Workers {
		if cand == nil || (convKey != "" && cand.Conv != convKey) {
			continue
		}
		if cand.LastFailedTrigger == triggerID {
			cand.clearResume()
			changed = true
		}
	}
	if sp.clearConvRetryEntriesLocked([]string{triggerID}) {
		changed = true
	}
	if changed {
		sp.changed()
	}
	return changed
}

// clearWorkerConvSuccess clears ONLY the error state and retry card belonging
// to triggerID itself after a confirmed reply for triggerID is queued/sent.
// Unrelated failures for other triggers are never touched.
func (sp *Super) clearWorkerConvSuccess(w *Worker, triggerID string) {
	if sp == nil || w == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Workers[w.Name] != w {
		return
	}
	changed := false
	if triggerID != "" && sp.clearConvTriggerFailureLocked(w.Conv, triggerID) {
		changed = true
	}
	if (w.LastFailedTrigger == "" || w.LastFailedTrigger == triggerID) &&
		(w.RuntimeError || w.LastFailedTrigger != "" || w.LastError != "" || !w.ResumeAt.IsZero() || w.Resumed != 0) {
		w.clearResume()
		changed = true
	}
	if changed {
		sp.changed()
	}
}

// clearConvDeliveryErrorsLocked clears ONLY error state and retry cards for
// the exact non-timer triggers being cleanly delivered in list.
func (sp *Super) clearConvDeliveryErrorsLocked(w *Worker, list []*Trigger) {
	if sp == nil || w == nil {
		return
	}
	if w.Conv == "" {
		w.clearResume()
		return
	}
	for _, t := range list {
		if t == nil || t.ID == "" || t.Source == "timer" {
			continue
		}
		sp.clearConvTriggerFailureLocked(w.Conv, t.ID)
	}
}

func (sp *Super) clearStoppedWorkerRetryEntriesLocked(wk *Worker, prevFailed string) {
	if sp == nil || wk == nil || wk.Conv == "" {
		return
	}
	ownedByOther := func(trigID string) bool {
		if trigID == "" {
			return false
		}
		for _, other := range sp.st.Workers {
			if other == nil || other == wk {
				continue
			}
			if other.RuntimeError && other.LastFailedTrigger == trigID {
				return true
			}
		}
		return false
	}
	trigSet := map[string]bool{}
	if prevFailed != "" && !ownedByOther(prevFailed) {
		trigSet[prevFailed] = true
	}
	for _, e := range sp.st.Entries {
		if e == nil || e.RetryTrigger == "" {
			continue
		}
		if e.Role == "collie" && e.Ref == wk.Name && convMatchesEntry(wk.Conv, e.RetryConv) && !ownedByOther(e.RetryTrigger) {
			trigSet[e.RetryTrigger] = true
		}
	}
	if len(trigSet) == 0 {
		return
	}
	ids := make([]string, 0, len(trigSet))
	for id := range trigSet {
		ids = append(ids, id)
	}
	sp.clearConvRetryEntriesLocked(ids)
}

// reconcileStaleConvErrors cleans up pre-upgrade or leftover stale dedicated
// conversation error states and card retry buttons once on startup while
// preserving every genuine unhandled failure (including uncertain confirms and
// unresolved earlier requests). All DB rows are collected and closed before any
// secondary query runs so single-connection SQLite pools can never deadlock,
// and a bounded timeout ensures errors or slow I/O never stall startup.
func (sp *Super) reconcileStaleConvErrors() {
	if sp == nil || sp.s == nil || sp.s.ext == nil || sp.s.ext.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), reconcileStaleTimeout)
	defer cancel()

	sp.mu.Lock()
	defer sp.mu.Unlock()

	extStore := sp.s.ext.store
	changed := false
	resolvedTriggers := map[string]bool{}

	isTriggerResolved := func(convKey, trigID string) bool {
		if trigID == "" || ctx.Err() != nil {
			return false
		}
		if resolvedTriggers[trigID] {
			return true
		}
		baseConv, topic, _ := strings.Cut(convKey, "#")
		if dup, err := hasActiveTriggerAnswerExec(sp.db, baseConv, trigID); err == nil && dup {
			resolvedTriggers[trigID] = true
			return true
		}
		conv, hasConv := extStore.conv(baseConv)
		trig, _ := sp.deliveryTriggerLocked(trigID)
		if hasConv && trig != nil {
			if topic == "" {
				topic = topicOf(trig.Thread)
			}
			if plan := sp.ownerConfirmRetryPlanLocked(conv, topic, trig); plan.allSucceeded() {
				resolvedTriggers[trigID] = true
				return true
			}
		}
		return false
	}

	// Pass 1: reconcile workers with provably resolved or explicitly stopped errors.
	for _, w := range sp.st.Workers {
		if ctx.Err() != nil {
			log.Printf("reconcile stale conv errors: timed out during worker pass")
			break
		}
		if w == nil || w.Conv == "" {
			continue
		}
		if !w.RuntimeError && w.LastFailedTrigger == "" && w.LastError == "" {
			continue
		}
		if w.LastFailedTrigger == "" {
			// Orphaned RuntimeError/LastError with no trigger reference.
			if w.Ended || w.Stopped {
				w.clearResume()
				changed = true
			}
			continue
		}
		if w.Stopped || isTriggerResolved(w.Conv, w.LastFailedTrigger) {
			w.clearResume()
			changed = true
			continue
		}
		// Only clear an older worker's error if a newer worker already owns the
		// retry for that exact same trigger.
		for _, other := range sp.st.Workers {
			if other == nil || other == w || other.Conv != w.Conv || other.OwnerSession != w.OwnerSession || !other.CreatedAt.After(w.CreatedAt) {
				continue
			}
			if other.LastFailedTrigger == w.LastFailedTrigger {
				w.clearResume()
				changed = true
				break
			}
		}
	}

	workerStillOwns := func(trigID string) bool {
		for _, w := range sp.st.Workers {
			if w != nil && w.RuntimeError && w.LastFailedTrigger == trigID {
				return true
			}
		}
		return false
	}

	isEntryStale := func(e *Entry) bool {
		if e == nil || e.RetryTrigger == "" || ctx.Err() != nil {
			return false
		}
		trigID := e.RetryTrigger
		if isTriggerResolved(e.RetryConv, trigID) {
			return true
		}
		if workerStillOwns(trigID) {
			return false
		}
		// Only clear a worker error card when that exact worker was explicitly
		// stopped after the card was emitted (never clearing stop-before-reply
		// cards emitted at/after w.EndedAt).
		if e.Role == "collie" && e.Ref != "" {
			if w := sp.st.Workers[e.Ref]; w != nil && w.Stopped && !w.EndedAt.IsZero() && e.At.Before(w.EndedAt) {
				return true
			}
		}
		return false
	}

	// Pass 2: reconcile in-memory entries.
	inMem := make(map[string]bool, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e == nil {
			continue
		}
		inMem[e.ID] = true
		if e.RetryTrigger != "" && isEntryStale(e) && clearEntryRetryFields(e) {
			changed = true
		}
	}

	// Pass 3: reconcile aged DB-only entries outside sp.st.Entries.
	// Collect and close the cursor BEFORE running any secondary DB query so
	// db.SetMaxOpenConns(1) can never deadlock.
	if sp.db != nil && ctx.Err() == nil {
		rows, err := sp.db.QueryContext(ctx, `SELECT id, data FROM entries WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != ''`)
		if err != nil {
			log.Printf("reconcile stale conv retry entries: %v", err)
		} else {
			type candidate struct {
				id string
				e  Entry
			}
			var candidates []candidate
			for rows.Next() {
				var id, raw string
				if err := rows.Scan(&id, &raw); err != nil || id == "" || inMem[id] {
					continue
				}
				var e Entry
				if err := json.Unmarshal([]byte(raw), &e); err != nil {
					continue
				}
				candidates = append(candidates, candidate{id: id, e: e})
			}
			if err := rows.Err(); err != nil {
				log.Printf("reconcile stale conv retry entries scan: %v", err)
			}
			rows.Close()

			for _, cand := range candidates {
				if ctx.Err() != nil {
					log.Printf("reconcile stale conv errors: timed out during DB entry pass")
					break
				}
				if !isEntryStale(&cand.e) {
					continue
				}
				if _, err := sp.db.ExecContext(ctx, `UPDATE entries SET data = json_remove(data, '$.retry_trigger', '$.retry_ext', '$.retry_conv') WHERE id = ?`, cand.id); err != nil {
					log.Printf("reconcile stale conv retry entry %s: %v", cand.id, err)
					continue
				}
				changed = true
			}
		}
	}

	if changed {
		sp.changed()
		if err := sp.flushLocked(); err != nil {
			log.Printf("reconcile stale conv errors flush: %v", err)
		}
	}
}
