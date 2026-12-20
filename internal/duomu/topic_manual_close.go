package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

// Manual topic close (手动完结话题): a persistent human decision that keeps a
// topic in the done group even while its workers, one-shot timers and pending
// messages are still live. New activity on the topic (a worker report, a timer
// firing, a fresh decision, or the human posting into it) clears the marker,
// after which the ordinary derived state takes over again.

const topicManualCloseKVKey = "topic_manual_close"

// manualCloseRecord stores one manually closed topic. PendingIDs are the
// decision entries dismissed together with the close, so an undo can bring
// them back instead of only flipping a UI flag.
type manualCloseRecord struct {
	ClosedAt   time.Time `json:"closed_at"`
	PendingIDs []string  `json:"pending_ids,omitempty"`
}

func loadTopicManualCloseLocked(db *sql.DB) map[string]manualCloseRecord {
	out := map[string]manualCloseRecord{}
	if db == nil {
		return out
	}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicManualCloseKVKey).Scan(&raw); err != nil {
		return out
	}
	var loaded map[string]manualCloseRecord
	if err := json.Unmarshal([]byte(raw), &loaded); err != nil {
		log.Printf("load manual topic closes: %v", err)
		return out
	}
	for name, rec := range loaded {
		name = cleanTopic(name)
		if name == "" || rec.ClosedAt.IsZero() {
			continue
		}
		rec.PendingIDs = slices.DeleteFunc(slices.Clone(rec.PendingIDs), func(id string) bool { return id == "" })
		out[name] = rec
	}
	return out
}

func pruneManualCloseMap(src map[string]manualCloseRecord, limit int) map[string]manualCloseRecord {
	if len(src) <= limit {
		return src
	}
	type pair struct {
		name string
		rec  manualCloseRecord
	}
	items := make([]pair, 0, len(src))
	for name, rec := range src {
		if name != "" && !rec.ClosedAt.IsZero() {
			items = append(items, pair{name, rec})
		}
	}
	slices.SortFunc(items, func(a, b pair) int {
		if c := b.rec.ClosedAt.Compare(a.rec.ClosedAt); c != 0 {
			return c
		}
		return strings.Compare(a.name, b.name)
	})
	kept := make(map[string]manualCloseRecord, limit)
	for _, item := range items[:min(len(items), limit)] {
		kept[item.name] = item.rec
	}
	return kept
}

func (sp *Super) manualCloseKVLocked() (string, bool, error) {
	if !sp.topicManualDirty {
		return "", false, nil
	}
	pruned := pruneManualCloseMap(sp.topicManualClosed, keepTopicChatAt)
	b, err := json.Marshal(pruned)
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

func (sp *Super) markManualCloseSavedLocked(written map[string]string) {
	if _, ok := written[topicManualCloseKVKey]; ok {
		sp.topicManualClosed = pruneManualCloseMap(sp.topicManualClosed, keepTopicChatAt)
		sp.topicManualDirty = false
	}
}

// manualReopenKVLocked prepares the KV payload after dropping the given topics'
// markers, for callers that must persist the reopen inside their own transaction
// (a trigger or ingress commit whose entries only reach appendEntryLocked
// post-commit). A single-topic call is the common case; ingress passes every
// timer hit on one event so multiple markers are removed in one payload.
func (sp *Super) manualReopenKVLocked(topics ...string) (string, bool, error) {
	next := cloneManualCloseMap(sp.topicManualClosed)
	changed := false
	for _, topic := range topics {
		if topic == "" {
			continue
		}
		if _, ok := next[topic]; ok {
			delete(next, topic)
			changed = true
		}
	}
	if !changed {
		return "", false, nil
	}
	b, err := json.Marshal(pruneManualCloseMap(next, keepTopicChatAt))
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

// applyCommittedManualReopenLocked mirrors a reopen already written to SQLite.
func (sp *Super) applyCommittedManualReopenLocked(topic string) {
	if topic == "" {
		return
	}
	if _, ok := sp.topicManualClosed[topic]; ok {
		delete(sp.topicManualClosed, topic)
		sp.topicManualClosed = pruneManualCloseMap(sp.topicManualClosed, keepTopicChatAt)
		sp.topicManualDirty = false
	}
}

// applyManualCloseLocked forces a manually closed topic into the done view.
func (sp *Super) applyManualCloseLocked(out []topicView) {
	if len(sp.topicManualClosed) == 0 {
		return
	}
	for i := range out {
		rec, ok := sp.topicManualClosed[out[i].Name]
		if !ok {
			continue
		}
		out[i].State = topicDone
		out[i].ManualClosed = true
		if rec.ClosedAt.After(out[i].DoneAt) {
			out[i].DoneAt = rec.ClosedAt
		}
	}
}

// entryReopensManualClose is the single predicate for which entries clear a
// manual-close marker: fresh main-thread activity, excluding removed entries
// and purely informational events such as a worker stopping. Every reopen
// path (appendEntryLocked and the trigger transaction) must use it.
func entryReopensManualClose(e *Entry) bool {
	return e != nil && !e.Removed && isMainThread(e.Thread) && e.Topic != "" &&
		!(e.Role == "event" && e.Tone == "info")
}

// reopenManualCloseLocked clears the manual marker when the topic gets fresh
// main-thread activity. Callers hold sp.mu.
func (sp *Super) reopenManualCloseLocked(topic string) {
	if topic == "" || len(sp.topicManualClosed) == 0 {
		return
	}
	if _, ok := sp.topicManualClosed[topic]; ok {
		delete(sp.topicManualClosed, topic)
		sp.topicManualDirty = true
	}
}

// topicPendingIDsLocked lists the live decision entries of one topic, in
// entry order.
func (sp *Super) topicPendingIDsLocked(topic string, now time.Time) []string {
	var ids []string
	for i, e := range sp.st.Entries {
		if e.Topic != topic || e.Removed || !isMainThread(e.Thread) || sp.st.isDeferred(e.ID) || !sp.waitsLocked(i, now) {
			continue
		}
		ids = append(ids, e.ID)
	}
	if len(sp.st.Held) > 0 {
		quoted := sp.quotesLocked()
		for _, id := range sp.st.Held {
			if sp.st.isDeferred(id) || slices.Contains(ids, id) {
				continue
			}
			e := sp.peekHeldEntryLocked(id)
			if e == nil || e.Topic != topic || e.Removed || !isMainThread(e.Thread) {
				continue
			}
			if sp.heldWaitsLocked(e, now, quoted) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (sp *Super) topicExistsLocked(topic string) bool {
	if topic == "" {
		return false
	}
	for _, e := range sp.st.Entries {
		if e.Topic == topic && !e.Removed && isMainThread(e.Thread) {
			return true
		}
	}
	for _, w := range sp.st.Workers {
		if w.Topic == topic {
			return true
		}
	}
	for _, t := range sp.st.Timers {
		if cleanTopic(t.Topic) == topic && isWaitingTopicTimer(t) {
			return true
		}
	}
	// A topic visible only through a held decision (its entries left the memory
	// window) must still be closeable: topicViewsLocked surfaces it the same way.
	for _, id := range sp.st.Deferred {
		if e := sp.heldEntryLocked(id); e != nil && isMainThread(e.Thread) && e.Topic == topic {
			return true
		}
	}
	return len(sp.topicPendingIDsLocked(topic, sp.now())) > 0
}

// closeTopicLocked manually closes a topic and dismisses its live decisions in
// one transaction. It is idempotent: closing an already-closed topic keeps the
// original record (so its undo stays valid) and reports changed=false.
func (sp *Super) closeTopicLocked(name string) (bool, error) {
	name = cleanTopic(name)
	if name == "" {
		return false, errors.Join(errManualCloseValidation, errors.New("话题名称不能为空"))
	}
	if _, already := sp.topicManualClosed[name]; already {
		return false, nil
	}
	if !sp.topicExistsLocked(name) {
		return false, errors.Join(errManualCloseValidation, errors.New("话题不存在"))
	}
	now := sp.now()
	pendingIDs := sp.topicPendingIDsLocked(name, now)
	if sp.db == nil {
		if sp.st.Dismissed == nil {
			sp.st.Dismissed = map[string]bool{}
		}
		for _, id := range pendingIDs {
			sp.st.Dismissed[id] = true
		}
		sp.setManualCloseLocked(name, manualCloseRecord{ClosedAt: now, PendingIDs: pendingIDs})
		sp.changed()
		return true, nil
	}

	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return false, err
	}
	nextClosed := cloneManualCloseMap(sp.topicManualClosed)
	nextClosed[name] = manualCloseRecord{ClosedAt: now, PendingIDs: slices.Clone(pendingIDs)}
	manualJSON, err := json.Marshal(pruneManualCloseMap(nextClosed, keepTopicChatAt))
	if err != nil {
		return false, err
	}
	if extraKV == nil {
		extraKV = map[string]string{}
	}
	extraKV[topicManualCloseKVKey] = string(manualJSON)

	nextDismissed := make(map[string]bool, len(sp.st.Dismissed)+len(pendingIDs))
	for k, on := range sp.st.Dismissed {
		if on {
			nextDismissed[k] = true
		}
	}
	for _, id := range pendingIDs {
		nextDismissed[id] = true
	}
	nextHeld, dropHeld := sp.nextHeldLocked(now, nextDismissed, sp.peekHeldEntryLocked)
	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return false, err
	}
	sp.st.Dismissed = nextDismissed
	sp.st.Held = nextHeld
	for _, dropID := range dropHeld {
		delete(sp.heldCache, dropID)
	}
	sp.applyCommittedTopicChatLocked(stagedChat)
	sp.topicManualClosed = pruneManualCloseMap(nextClosed, keepTopicChatAt)
	sp.topicManualDirty = false
	sp.markTopicMetaSavedLocked(extraKV)
	sp.st.trim()
	sp.pruneSearchHashesLocked()
	sp.dirty, sp.deletedTimers = false, nil
	return true, nil
}

// reopenTopicLocked drops the manual marker without restoring decisions: the
// topic is re-derived from whatever signals are live now.
func (sp *Super) reopenTopicLocked(name string) (bool, error) {
	name = cleanTopic(name)
	if name == "" {
		return false, errors.Join(errManualCloseValidation, errors.New("话题名称不能为空"))
	}
	if _, ok := sp.topicManualClosed[name]; !ok {
		return false, nil
	}
	if sp.db == nil {
		delete(sp.topicManualClosed, name)
		sp.topicManualDirty = true
		sp.changed()
		return true, nil
	}
	return sp.commitManualCloseMapLocked(func(next map[string]manualCloseRecord) {
		delete(next, name)
	})
}

// undoCloseTopicLocked drops the marker and restores the decisions that were
// dismissed together with the close, so a five-second undo is a real rollback —
// including held decisions whose entries have left the in-memory window.
func (sp *Super) undoCloseTopicLocked(name string) (bool, error) {
	name = cleanTopic(name)
	if name == "" {
		return false, errors.Join(errManualCloseValidation, errors.New("话题名称不能为空"))
	}
	rec, ok := sp.topicManualClosed[name]
	if !ok {
		return false, nil
	}
	now := sp.now()
	if sp.db == nil {
		delete(sp.topicManualClosed, name)
		sp.topicManualDirty = true
		quoted := sp.quotesLocked()
		for _, id := range rec.PendingIDs {
			delete(sp.st.Dismissed, id)
			if e, idx := sp.entryLocked(id); idx < 0 && askEntry(e) &&
				sp.heldWaitsWithDismissedLocked(e, now, quoted, sp.st.Dismissed) && !slices.Contains(sp.st.Held, id) {
				sp.st.Held = append(sp.st.Held, id)
				sp.cacheHeldEntryLocked(id, e)
			}
		}
		sp.changed()
		return true, nil
	}

	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return false, err
	}
	nextClosed := cloneManualCloseMap(sp.topicManualClosed)
	delete(nextClosed, name)
	manualJSON, err := json.Marshal(pruneManualCloseMap(nextClosed, keepTopicChatAt))
	if err != nil {
		return false, err
	}
	if extraKV == nil {
		extraKV = map[string]string{}
	}
	extraKV[topicManualCloseKVKey] = string(manualJSON)

	nextDismissed := make(map[string]bool, len(sp.st.Dismissed))
	for k, on := range sp.st.Dismissed {
		if on {
			nextDismissed[k] = true
		}
	}
	restore := map[string]bool{}
	for _, id := range rec.PendingIDs {
		if _, stillDismissed := nextDismissed[id]; stillDismissed {
			delete(nextDismissed, id)
			restore[id] = true
		}
	}
	quoted := sp.quotesLocked()
	nextHeld, dropHeld := sp.nextHeldLocked(now, nextDismissed, sp.peekHeldEntryLocked)
	// nextHeldLocked only rescans the current Held slice and live entries; bring
	// back held-only decisions (outside the memory window) explicitly, mirroring
	// restore-pending, and respect the maxHeld ceiling.
	restoreHeld := []string{}
	for _, id := range rec.PendingIDs {
		e, idx := sp.entryLocked(id)
		if idx < 0 && askEntry(e) && sp.heldWaitsWithDismissedLocked(e, now, quoted, nextDismissed) &&
			!slices.Contains(nextHeld, id) {
			restoreHeld = append(restoreHeld, id)
		}
	}
	nextHeld = append(nextHeld, restoreHeld...)
	var extraDropped []string
	if n := len(nextHeld); n > maxHeld {
		extraDropped = append(extraDropped, nextHeld[:n-maxHeld]...)
		nextHeld = nextHeld[n-maxHeld:]
	}
	dropHeld = append(dropHeld, extraDropped...)
	nextState := *sp.st
	nextState.Dismissed = nextDismissed
	nextState.Held = nextHeld
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return false, err
	}
	sp.st.Dismissed = nextDismissed
	sp.st.Held = nextHeld
	dropSet := map[string]bool{}
	for _, dropID := range dropHeld {
		dropSet[dropID] = true
	}
	for _, dropID := range dropHeld {
		if !restore[dropID] {
			delete(sp.heldCache, dropID)
		}
	}
	for _, id := range restoreHeld {
		if !dropSet[id] {
			if e, idx := sp.entryLocked(id); idx < 0 && e != nil {
				// Cold-start state may never have allocated heldCache.
				if sp.heldCache == nil {
					sp.heldCache = map[string]*Entry{}
				}
				sp.heldCache[id] = e
			}
		}
	}
	sp.applyCommittedTopicChatLocked(stagedChat)
	sp.topicManualClosed = pruneManualCloseMap(nextClosed, keepTopicChatAt)
	sp.topicManualDirty = false
	sp.markTopicMetaSavedLocked(extraKV)
	sp.st.trim()
	sp.pruneSearchHashesLocked()
	sp.dirty, sp.deletedTimers = false, nil
	return true, nil
}

func (sp *Super) setManualCloseLocked(name string, rec manualCloseRecord) {
	if sp.topicManualClosed == nil {
		sp.topicManualClosed = map[string]manualCloseRecord{}
	}
	sp.topicManualClosed[name] = rec
	sp.topicManualDirty = true
}

func cloneManualCloseMap(src map[string]manualCloseRecord) map[string]manualCloseRecord {
	next := make(map[string]manualCloseRecord, len(src))
	for name, rec := range src {
		rec.PendingIDs = slices.Clone(rec.PendingIDs)
		next[name] = rec
	}
	return next
}

// commitManualCloseMapLocked persists a mutation of the manual-close map
// without touching decisions.
func (sp *Super) commitManualCloseMapLocked(mutate func(next map[string]manualCloseRecord)) (bool, error) {
	stagedChat, extraKV, err := sp.stageTopicChatForCommitLocked()
	if err != nil {
		return false, err
	}
	nextClosed := cloneManualCloseMap(sp.topicManualClosed)
	mutate(nextClosed)
	manualJSON, err := json.Marshal(pruneManualCloseMap(nextClosed, keepTopicChatAt))
	if err != nil {
		return false, err
	}
	if extraKV == nil {
		extraKV = map[string]string{}
	}
	extraKV[topicManualCloseKVKey] = string(manualJSON)
	nextState := *sp.st
	if err := saveStateWithKVAndSearchCache(sp.db, &nextState, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return false, err
	}
	sp.applyCommittedTopicChatLocked(stagedChat)
	sp.topicManualClosed = pruneManualCloseMap(nextClosed, keepTopicChatAt)
	sp.topicManualDirty = false
	sp.markTopicMetaSavedLocked(extraKV)
	sp.dirty, sp.deletedTimers = false, nil
	return true, nil
}
