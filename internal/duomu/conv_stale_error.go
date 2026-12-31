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
	return len(p.Items) > 0 && p.Succeeded == len(p.Items)
}

// settled reports whether nothing is left to do or to check: every action ran,
// was called off, or ran out of time.
func (p ownerConfirmRetryPlan) settled() bool {
	return len(p.Items) > 0 && len(p.Pending) == 0 && p.Uncertain == 0
}

func (p ownerConfirmRetryPlan) noPending() bool {
	return len(p.Items) > 0 && len(p.Pending) == 0
}

func (p ownerConfirmRetryPlan) blockedByUncertain() bool {
	return p.noPending() && p.Uncertain > 0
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
	for _, c := range trig.OwnerApproved {
		item := ownerConfirmItemStatus{
			ID:     c.ID,
			Action: c.Action,
			Label:  host.shortConfirmLabel(c),
		}
		if idx := slices.IndexFunc(ask.Confirms, func(p ownerConfirm) bool { return p.ID == c.ID }); idx >= 0 {
			kept := ask.Confirms[idx]
			switch {
			case kept.Approved && !kept.expired(now):
				item.Status = "pending"
				plan.Pending = append(plan.Pending, c)
			case kept.expired(now):
				item.Status = "expired"
				plan.Expired++
			default:
				item.Status = "canceled"
				plan.Canceled++
			}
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
		// Record is absent from both Confirms (capped at 20) and ConfirmStates
		// (capped at 64), e.g. evicted or pre-upgrade. Never guess "succeeded":
		// treat as uncertain so the card is preserved and never silently
		// replayed or falsely cleared.
		item.Status = "uncertain"
		plan.Uncertain++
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

func formatOwnerConfirmNoPendingMsg(plan ownerConfirmRetryPlan) string {
	if plan.Uncertain > 0 {
		return formatOwnerConfirmBlockedMsg(plan)
	}
	var counts []string
	if plan.Succeeded > 0 {
		counts = append(counts, fmt.Sprintf("已办 %d 项", plan.Succeeded))
	}
	if plan.Canceled > 0 {
		counts = append(counts, fmt.Sprintf("已取消 %d 项", plan.Canceled))
	}
	if plan.Expired > 0 {
		counts = append(counts, fmt.Sprintf("已过期 %d 项", plan.Expired))
	}
	return fmt.Sprintf("没有可重试的待办确认动作（%s）：%s",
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
// system notice, draft session/request, watch approval, or already-answered
// request whose reply has entered the outbox).
func (sp *Super) isPendingExternalConvReplyLocked(wk *Worker, trigID string) bool {
	if sp == nil || wk == nil || wk.Conv == "" || trigID == "" {
		return false
	}
	if strings.HasPrefix(wk.Thread, draftThreadPrefix) || wk.DraftTrigger == trigID {
		return false
	}
	t, err := sp.deliveryTriggerLocked(trigID)
	if err != nil || t == nil {
		return false
	}
	if !strings.HasPrefix(t.Source, extThreadPrefix) || !strings.HasPrefix(t.Thread, extThreadPrefix) {
		return false
	}
	if t.DraftRequest != nil || t.DraftAuthScope != nil || t.scopedDraft() {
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
	if sp.overtakeConvErrorsLocked(w.Conv, triggerID) {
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

func hasActiveTriggerAnswerExecContext(ctx context.Context, db *sql.DB, conv, triggerID string) (bool, error) {
	if db == nil || conv == "" || triggerID == "" {
		return false, nil
	}
	var hit int
	err := db.QueryRowContext(ctx, `
		SELECT 1 FROM ext_trigger_answers
		WHERE conv = ? AND trigger_id = ?
		UNION ALL
		SELECT 1 FROM ext_outbox
		WHERE conv = ?
		  AND state IN (?, ?, ?, ?)
		  AND `+outboxAnswersSQL+` = ?
		  AND json_extract(data, '$.kind') = ?
		LIMIT 1`,
		conv, triggerID,
		conv, outPending, extproto.DeliverySent, extproto.DeliveryDeferred, extproto.DeliveryUncertain,
		triggerID, extproto.KindAnswer,
	).Scan(&hit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (sp *Super) deliveryTriggerContextLocked(ctx context.Context, id string) (*Trigger, error) {
	if t := sp.st.trigger(id); t != nil {
		return t, nil
	}
	if sp.db == nil || id == "" {
		return nil, nil
	}
	var raw string
	err := sp.db.QueryRowContext(ctx, `SELECT data FROM triggers WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Trigger
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// reconcileStaleConvErrors cleans up pre-upgrade or leftover stale dedicated
// conversation error states and card retry buttons once on startup while
// preserving every genuine unhandled failure (including uncertain confirms and
// unresolved earlier requests). All queries and the final DB transaction share
// one bounded timeout, and in-memory state is mutated only after DB commit.
func (sp *Super) reconcileStaleConvErrors() {
	if sp == nil || sp.s == nil || sp.s.ext == nil || sp.s.ext.store == nil {
		return
	}
	timeout := sp.reconcileTimeout
	if timeout <= 0 {
		timeout = reconcileStaleTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	sp.mu.Lock()
	defer sp.mu.Unlock()

	extStore := sp.s.ext.store
	resolvedTriggers := map[string]bool{}
	aborted := false

	isTriggerResolved := func(convKey, trigID string) bool {
		if trigID == "" || aborted || ctx.Err() != nil {
			aborted = aborted || ctx.Err() != nil
			return false
		}
		if resolvedTriggers[trigID] {
			return true
		}
		baseConv, topic, _ := strings.Cut(convKey, "#")
		if dup, err := hasActiveTriggerAnswerExecContext(ctx, sp.db, baseConv, trigID); err != nil {
			if ctx.Err() != nil {
				aborted = true
			}
			return false
		} else if dup {
			resolvedTriggers[trigID] = true
			return true
		}
		conv, hasConv, convErr := extStore.convContext(ctx, baseConv)
		if convErr != nil {
			if ctx.Err() != nil {
				aborted = true
			}
			return false
		}
		trig, err := sp.deliveryTriggerContextLocked(ctx, trigID)
		if err != nil {
			if ctx.Err() != nil {
				aborted = true
			}
			return false
		}
		if hasConv && trig != nil {
			if topic == "" {
				topic = topicOf(trig.Thread)
			}
			if plan := sp.ownerConfirmRetryPlanLocked(conv, topic, trig); plan.settled() {
				resolvedTriggers[trigID] = true
				return true
			}
		}
		return false
	}

	var overtakenWorkers []*Worker
	// Pass 1 (plan only): identify workers with provably resolved or explicitly stopped errors.
	var clearWorkers []*Worker
	plannedClearWorker := map[string]bool{}
	for _, w := range sp.st.Workers {
		if aborted || ctx.Err() != nil {
			log.Printf("reconcile stale conv errors: timed out during worker pass")
			return
		}
		if w == nil || w.Conv == "" {
			continue
		}
		if !w.RuntimeError && w.LastFailedTrigger == "" && w.LastError == "" {
			continue
		}
		if w.LastFailedTrigger == "" {
			if w.Ended || w.Stopped {
				clearWorkers = append(clearWorkers, w)
				plannedClearWorker[w.Name] = true
			}
			continue
		}
		if (w.Stopped && w.StopReason == workerStopReasonManual) || isTriggerResolved(w.Conv, w.LastFailedTrigger) {
			if aborted || ctx.Err() != nil {
				log.Printf("reconcile stale conv errors: timed out during worker pass")
				return
			}
			clearWorkers = append(clearWorkers, w)
			plannedClearWorker[w.Name] = true
			continue
		}
		if aborted || ctx.Err() != nil {
			log.Printf("reconcile stale conv errors: timed out during worker pass")
			return
		}
		for _, other := range sp.st.Workers {
			if other == nil || other == w || other.Conv != w.Conv || other.OwnerSession != w.OwnerSession || !other.CreatedAt.After(w.CreatedAt) {
				continue
			}
			if other.LastFailedTrigger == w.LastFailedTrigger {
				clearWorkers = append(clearWorkers, w)
				plannedClearWorker[w.Name] = true
				break
			}
		}
		if w.RuntimeError && !plannedClearWorker[w.Name] && !w.errorOvertaken() {
			answered, err := sp.convAnsweredAfterFailure(ctx, w)
			if err != nil {
				log.Printf("reconcile stale conv errors: later answers of %s: %v", w.Conv, err)
				return
			}
			if answered {
				overtakenWorkers = append(overtakenWorkers, w)
			}
		}
	}

	workerStillOwns := func(trigID string) bool {
		for _, w := range sp.st.Workers {
			if w != nil && !plannedClearWorker[w.Name] && w.RuntimeError && w.LastFailedTrigger == trigID {
				return true
			}
		}
		return false
	}

	isEntryStale := func(e *Entry) bool {
		if e == nil || e.RetryTrigger == "" || aborted || ctx.Err() != nil {
			aborted = aborted || ctx.Err() != nil
			return false
		}
		trigID := e.RetryTrigger
		if isTriggerResolved(e.RetryConv, trigID) {
			return true
		}
		if aborted || ctx.Err() != nil {
			return false
		}
		if workerStillOwns(trigID) {
			return false
		}
		if e.Role == "collie" && e.Ref != "" {
			if w := sp.st.Workers[e.Ref]; w != nil && w.Stopped && w.StopReason == workerStopReasonManual && !w.EndedAt.IsZero() && e.At.Before(w.EndedAt) {
				return true
			}
		}
		return false
	}

	// Pass 2 (plan only): identify stale in-memory entries.
	inMem := make(map[string]bool, len(sp.st.Entries))
	var clearMemEntries []*Entry
	for _, e := range sp.st.Entries {
		if aborted || ctx.Err() != nil {
			log.Printf("reconcile stale conv errors: timed out during in-memory entry pass")
			return
		}
		if e == nil {
			continue
		}
		inMem[e.ID] = true
		if e.RetryTrigger != "" && isEntryStale(e) {
			if aborted || ctx.Err() != nil {
				log.Printf("reconcile stale conv errors: timed out during in-memory entry pass")
				return
			}
			clearMemEntries = append(clearMemEntries, e)
		}
	}

	// Pass 3 (plan only): identify stale aged DB-only entries outside sp.st.Entries.
	// Collect and close the cursor BEFORE running any secondary DB query so
	// db.SetMaxOpenConns(1) can never deadlock.
	var clearDBEntryIDs []string
	if sp.db != nil {
		if aborted || ctx.Err() != nil {
			log.Printf("reconcile stale conv errors: timed out before DB entry pass")
			return
		}
		rows, err := sp.db.QueryContext(ctx, `SELECT id, data FROM entries WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != ''`)
		if err != nil {
			log.Printf("reconcile stale conv retry entries: %v", err)
			return
		}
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
			rows.Close()
			log.Printf("reconcile stale conv retry entries scan: %v", err)
			return
		}
		rows.Close()

		for _, cand := range candidates {
			if aborted || ctx.Err() != nil {
				log.Printf("reconcile stale conv errors: timed out during DB entry pass")
				return
			}
			if isEntryStale(&cand.e) {
				if aborted || ctx.Err() != nil {
					log.Printf("reconcile stale conv errors: timed out during DB entry pass")
					return
				}
				clearDBEntryIDs = append(clearDBEntryIDs, cand.id)
			}
		}
	}

	if aborted || ctx.Err() != nil {
		log.Printf("reconcile stale conv errors: timed out before commit")
		return
	}
	if len(clearWorkers) == 0 && len(overtakenWorkers) == 0 && len(clearMemEntries) == 0 && len(clearDBEntryIDs) == 0 {
		return
	}

	// Persist all planned updates atomically under the same bounded context
	// BEFORE mutating in-memory state so timeout/failure never leaves workers
	// and cards out of sync.
	if sp.db != nil {
		tx, err := sp.db.BeginTx(ctx, nil)
		if err != nil {
			log.Printf("reconcile stale conv errors begin tx: %v", err)
			return
		}
		defer tx.Rollback()

		save := func(w Worker) bool {
			raw, err := json.Marshal(&w)
			if err != nil {
				log.Printf("reconcile stale conv worker %s marshal: %v", w.Name, err)
				return false
			}
			if _, err := tx.ExecContext(ctx, `UPDATE workers SET data = ? WHERE name = ?`, string(raw), w.Name); err != nil {
				log.Printf("reconcile stale conv worker %s update: %v", w.Name, err)
				return false
			}
			return true
		}
		for _, w := range clearWorkers {
			cloned := *w
			cloned.clearResume()
			if !save(cloned) {
				return
			}
		}
		for _, w := range overtakenWorkers {
			cloned := *w
			cloned.OvertakenTrigger = w.LastFailedTrigger
			if !save(cloned) {
				return
			}
		}

		allEntryIDs := make([]string, 0, len(clearMemEntries)+len(clearDBEntryIDs))
		for _, e := range clearMemEntries {
			allEntryIDs = append(allEntryIDs, e.ID)
		}
		allEntryIDs = append(allEntryIDs, clearDBEntryIDs...)
		const chunkSize = 500
		for start := 0; start < len(allEntryIDs); start += chunkSize {
			chunk := allEntryIDs[start:min(start+chunkSize, len(allEntryIDs))]
			placeholders := strings.Repeat("?,", len(chunk))
			placeholders = placeholders[:len(placeholders)-1]
			args := make([]any, len(chunk))
			for i, id := range chunk {
				args[i] = id
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE entries SET data = json_remove(data, '$.retry_trigger', '$.retry_ext', '$.retry_conv') WHERE id IN (`+placeholders+`)`,
				args...,
			); err != nil {
				log.Printf("reconcile stale conv retry entries update: %v", err)
				return
			}
		}

		if err := tx.Commit(); err != nil {
			log.Printf("reconcile stale conv errors commit: %v", err)
			return
		}
	}

	// Commit succeeded: apply the exact same plan to in-memory state.
	for _, w := range clearWorkers {
		w.clearResume()
	}
	for _, w := range overtakenWorkers {
		w.OvertakenTrigger = w.LastFailedTrigger
	}
	for _, e := range clearMemEntries {
		clearEntryRetryFields(e)
	}
	sp.changed()
}
