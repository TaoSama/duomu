package duomu

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
)

const convRetryAlreadyExecutedMsg = "这个确认动作已经办过了，无需再重试"

func appendBoundedConfirmID(list []string, id string) []string {
	if id == "" || slices.Contains(list, id) {
		return list
	}
	out := append(slices.Clone(list), id)
	if len(out) > ownerConfirmHistoryMost {
		out = out[len(out)-ownerConfirmHistoryMost:]
	}
	return out
}

// ownerConfirmExecutionStateLocked inspects whether the owner-approved calls on
// trig have already been consumed. It recognizes both explicitly recorded
// executions and pre-upgrade legacy triggers whose approved calls were already
// deleted from ConvAsk.Confirms before expiry without an owner cancel.
func (sp *Super) ownerConfirmExecutionStateLocked(conv InboxConv, topic string, trig *Trigger) (allExecuted, anyExecuted bool, remaining []ownerConfirm) {
	if sp == nil || trig == nil || len(trig.OwnerApproved) == 0 {
		return false, false, nil
	}
	ask := conv.askOf(topic)
	now := sp.now()
	executedCount := 0
	var checkedHold, hasHold bool
	for _, c := range trig.OwnerApproved {
		if slices.ContainsFunc(ask.Confirms, func(p ownerConfirm) bool {
			return p.ID == c.ID && p.Approved && !p.expired(now)
		}) {
			remaining = append(remaining, c)
			continue
		}
		if slices.Contains(ask.ExecutedConfirms, c.ID) {
			executedCount++
			continue
		}
		if slices.Contains(ask.CanceledConfirms, c.ID) || c.expired(now) {
			continue
		}
		if !checkedHold {
			checkedHold = true
			hasHold = sp.hasNewerOwnerHoldLocked(trig)
		}
		if !hasHold {
			executedCount++
		}
	}
	anyExecuted = executedCount > 0
	allExecuted = executedCount > 0 && executedCount == len(trig.OwnerApproved)
	return allExecuted, anyExecuted, remaining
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

// clearConvRetryEntriesLocked strips retry_trigger metadata from matching main
// chat error cards in memory and any older persisted rows outside sp.st.Entries.
func (sp *Super) clearConvRetryEntriesLocked(triggerIDs []string) bool {
	if sp == nil || len(triggerIDs) == 0 {
		return false
	}
	want := make(map[string]bool, len(triggerIDs))
	for _, id := range triggerIDs {
		if id != "" {
			want[id] = true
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
	if sp.db != nil {
		for id := range want {
			if sp.clearConvRetryEntriesInDBLocked(id, inMem) {
				changed = true
			}
		}
	}
	if changed {
		sp.changed()
	}
	return changed
}

func (sp *Super) clearConvRetryEntriesInDBLocked(triggerID string, skipIDs map[string]bool) bool {
	if sp == nil || sp.db == nil || triggerID == "" {
		return false
	}
	rows, err := sp.db.Query(`SELECT id FROM entries WHERE COALESCE(json_extract(data, '$.retry_trigger'), '') = ?`, triggerID)
	if err != nil {
		log.Printf("clear conv retry entries in db (%s): %v", triggerID, err)
		return false
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" && !skipIDs[id] {
			ids = append(ids, id)
		}
	}
	rows.Close()
	updated := false
	for _, id := range ids {
		if _, err := sp.db.Exec(`UPDATE entries SET data = json_remove(data, '$.retry_trigger', '$.retry_ext', '$.retry_conv') WHERE id = ?`, id); err != nil {
			log.Printf("clear conv retry entry %s in db: %v", id, err)
			continue
		}
		updated = true
	}
	return updated
}

// clearConvTriggerFailureLocked clears worker error state and main-chat card
// retry buttons tied to a specific trigger on convKey.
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

func (sp *Super) triggerMatchesOwnerScopeLocked(conv InboxConv, triggerID string, ownerSession bool) (known, match bool) {
	if sp == nil || triggerID == "" {
		return false, false
	}
	t, err := sp.deliveryTriggerLocked(triggerID)
	if err != nil || t == nil {
		return false, false
	}
	return true, servesOwner(conv, t) == ownerSession
}

// clearConvScopeErrorsUpToLocked clears stale worker errors and retry buttons
// for the same conversation + owner-session scope up to upToTriggerID.
func (sp *Super) clearConvScopeErrorsUpToLocked(w *Worker, upToTriggerID string, extraTriggerIDs ...string) {
	if sp == nil || w == nil {
		return
	}
	prevFailed := w.LastFailedTrigger
	hadErr := w.RuntimeError || prevFailed != "" || w.LastError != "" || !w.ResumeAt.IsZero() || w.Resumed != 0
	w.clearResume()
	changed := hadErr

	if w.Conv == "" {
		if changed {
			sp.changed()
		}
		return
	}

	maxNum := idNum(upToTriggerID)
	trigSet := map[string]bool{}
	addTrig := func(id string) {
		if id != "" {
			trigSet[id] = true
			if n := idNum(id); n > maxNum {
				maxNum = n
			}
		}
	}
	addTrig(prevFailed)
	addTrig(upToTriggerID)
	for _, id := range extraTriggerIDs {
		addTrig(id)
	}

	for _, cand := range sp.st.Workers {
		if cand == nil || cand == w || cand.Conv != w.Conv || cand.OwnerSession != w.OwnerSession {
			continue
		}
		if !cand.RuntimeError && cand.LastFailedTrigger == "" && cand.LastError == "" {
			continue
		}
		if cand.LastFailedTrigger == "" || trigSet[cand.LastFailedTrigger] || (maxNum > 0 && idNum(cand.LastFailedTrigger) <= maxNum) {
			if cand.LastFailedTrigger != "" {
				trigSet[cand.LastFailedTrigger] = true
			}
			cand.clearResume()
			changed = true
		}
	}

	baseConv, _, _ := strings.Cut(w.Conv, "#")
	var conv InboxConv
	hasConv := false
	if sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil {
		conv, hasConv = sp.s.ext.store.conv(baseConv)
	}

	// Collect any in-memory cards belonging to the same worker/scope up to maxNum.
	for _, e := range sp.st.Entries {
		if e == nil || e.RetryTrigger == "" || trigSet[e.RetryTrigger] {
			continue
		}
		if !convMatchesEntry(w.Conv, e.RetryConv) {
			continue
		}
		if e.Role == "collie" && e.Ref == w.Name {
			if maxNum == 0 || idNum(e.RetryTrigger) <= maxNum {
				trigSet[e.RetryTrigger] = true
			}
			continue
		}
		if maxNum > 0 && idNum(e.RetryTrigger) <= maxNum && hasConv {
			if known, same := sp.triggerMatchesOwnerScopeLocked(conv, e.RetryTrigger, w.OwnerSession); known && same {
				trigSet[e.RetryTrigger] = true
			}
		}
	}

	if len(trigSet) > 0 {
		ids := make([]string, 0, len(trigSet))
		for id := range trigSet {
			ids = append(ids, id)
		}
		if sp.clearConvRetryEntriesLocked(ids) {
			changed = true
		}
	}
	if changed {
		sp.changed()
	}
}

func (sp *Super) clearWorkerConvSuccess(w *Worker, triggerID string) {
	if sp == nil || w == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Workers[w.Name] == w {
		sp.clearConvScopeErrorsUpToLocked(w, triggerID)
	}
}

func (sp *Super) clearConvDeliveryErrorsLocked(w *Worker, list []*Trigger) {
	if sp == nil || w == nil {
		return
	}
	if w.Conv == "" {
		w.clearResume()
		return
	}
	var ids []string
	var maxID string
	var maxNum int64
	for _, t := range list {
		if t == nil || t.ID == "" {
			continue
		}
		ids = append(ids, t.ID)
		if n := idNum(t.ID); n > maxNum {
			maxNum, maxID = n, t.ID
		}
	}
	sp.clearConvScopeErrorsUpToLocked(w, maxID, ids...)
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

func (sp *Super) hasNewerSettledTriggerLocked(conv InboxConv, thread string, trigID string, ownerSession bool) bool {
	if sp == nil || thread == "" || trigID == "" {
		return false
	}
	origNum := idNum(trigID)
	for _, other := range sp.st.Triggers {
		if other == nil || other.Thread != thread || idNum(other.ID) <= origNum {
			continue
		}
		if servesOwner(conv, other) != ownerSession {
			continue
		}
		if other.Status == "delivered" {
			return true
		}
		if dup, err := hasActiveTriggerAnswerExec(sp.db, conv.ID, other.ID); err == nil && dup {
			return true
		}
	}
	return false
}

// reconcileStaleConvErrors cleans up pre-upgrade or leftover stale dedicated
// conversation error states and card retry buttons once on startup while
// preserving every genuine unhandled failure.
func (sp *Super) reconcileStaleConvErrors() {
	if sp == nil || sp.s == nil || sp.s.ext == nil || sp.s.ext.store == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()

	extStore := sp.s.ext.store
	changed := false
	resolvedTriggers := map[string]bool{}

	isTriggerResolved := func(convKey, trigID string, ownerSession *bool) bool {
		if trigID == "" {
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
			if allExec, _, _ := sp.ownerConfirmExecutionStateLocked(conv, topic, trig); allExec {
				resolvedTriggers[trigID] = true
				return true
			}
			owner := servesOwner(conv, trig)
			if ownerSession != nil {
				owner = *ownerSession
			}
			if sp.hasNewerSettledTriggerLocked(conv, trig.Thread, trigID, owner) {
				resolvedTriggers[trigID] = true
				return true
			}
		}
		return false
	}

	// Pass 1: reconcile workers with stale error state.
	for _, w := range sp.st.Workers {
		if w == nil || w.Conv == "" {
			continue
		}
		if !w.RuntimeError && w.LastFailedTrigger == "" && w.LastError == "" {
			continue
		}
		if w.LastFailedTrigger == "" {
			// Orphaned RuntimeError/LastError (e.g. legacy partial clear on switch/end).
			hasNewerHealthy := false
			for _, other := range sp.st.Workers {
				if other != nil && other != w && other.Conv == w.Conv && other.OwnerSession == w.OwnerSession &&
					other.CreatedAt.After(w.CreatedAt) && !other.RuntimeError && other.LastFailedTrigger == "" {
					hasNewerHealthy = true
					break
				}
			}
			if w.Ended || w.Stopped || hasNewerHealthy {
				w.clearResume()
				changed = true
			}
			continue
		}
		owner := w.OwnerSession
		if isTriggerResolved(w.Conv, w.LastFailedTrigger, &owner) {
			w.clearResume()
			changed = true
			continue
		}
		// If a newer worker on the same (conv, owner) is healthy or already owns the
		// retry for the same trigger, this older worker's error is stale.
		for _, other := range sp.st.Workers {
			if other == nil || other == w || other.Conv != w.Conv || other.OwnerSession != w.OwnerSession || !other.CreatedAt.After(w.CreatedAt) {
				continue
			}
			if (!other.Ended && !other.RuntimeError && other.LastFailedTrigger == "") || other.LastFailedTrigger == w.LastFailedTrigger {
				w.clearResume()
				changed = true
				break
			}
		}
	}

	// Helper: check if any worker still actively owns a failed trigger.
	workerStillOwns := func(trigID string) bool {
		for _, w := range sp.st.Workers {
			if w != nil && w.RuntimeError && w.LastFailedTrigger == trigID {
				return true
			}
		}
		return false
	}

	isEntryStale := func(e *Entry) bool {
		if e == nil || e.RetryTrigger == "" {
			return false
		}
		trigID := e.RetryTrigger
		if isTriggerResolved(e.RetryConv, trigID, nil) {
			return true
		}
		if workerStillOwns(trigID) {
			return false
		}
		if e.Role == "collie" && e.Ref != "" {
			if w := sp.st.Workers[e.Ref]; w != nil && !w.RuntimeError && w.LastFailedTrigger != trigID {
				if !w.Ended || w.EndedAt.IsZero() || e.At.Before(w.EndedAt) {
					return true
				}
			}
		}
		if e.Role == "event" && e.Ref == trigID {
			t, _ := sp.deliveryTriggerLocked(trigID)
			if t != nil && t.Status != "failed" {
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
	if sp.db != nil {
		rows, err := sp.db.Query(`SELECT id, data FROM entries WHERE COALESCE(json_extract(data, '$.retry_trigger'), '') != ''`)
		if err != nil {
			log.Printf("reconcile stale conv retry entries: %v", err)
		} else {
			type rowEntry struct {
				id string
				e  Entry
			}
			var staleIDs []string
			for rows.Next() {
				var id, raw string
				if err := rows.Scan(&id, &raw); err != nil || id == "" || inMem[id] {
					continue
				}
				var re rowEntry
				re.id = id
				if err := json.Unmarshal([]byte(raw), &re.e); err != nil {
					continue
				}
				if isEntryStale(&re.e) {
					staleIDs = append(staleIDs, id)
				}
			}
			rows.Close()
			for _, id := range staleIDs {
				if _, err := sp.db.Exec(`UPDATE entries SET data = json_remove(data, '$.retry_trigger', '$.retry_ext', '$.retry_conv') WHERE id = ?`, id); err != nil {
					log.Printf("reconcile stale conv retry entry %s: %v", id, err)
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
