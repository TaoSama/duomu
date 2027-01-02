package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

const threadDeletePath = "/api/super/threads/delete"

type threadDeleteRequest struct {
	IDs      []string              `json:"ids"`
	Pane     string                `json:"pane,omitempty"`
	Preview  bool                  `json:"preview,omitempty"`
	Snapshot *threadDeleteSnapshot `json:"snapshot,omitempty"`
}

type threadDeleteResult struct {
	Deleted []string `json:"deleted"`
	Missing []string `json:"missing"`
}

var errThreadInUse = errors.New("thread is in use")
var errThreadChanged = errors.New("线程记录已变化，请重新确认")

func (s *Server) superDeleteThreads(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body threadDeleteRequest
	if !decode(w, r, &body) {
		return
	}
	ids := make([]string, 0, len(body.IDs))
	seen := map[string]bool{}
	if len(body.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "at least one thread ID is required"})
		return
	}
	for _, id := range body.IDs {
		if id == "" || strings.TrimSpace(id) != id || id == mainThread {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("cannot delete thread %q", id)})
			return
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}

	_, external, worker := s.classifyPaneCaller(r, body.Pane, true)
	if worker || external {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only the Router or a person can delete event threads"})
		return
	}

	_, device := s.identity(r)
	if len(ids) != 1 && (body.Preview || body.Snapshot != nil) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a delete preview requires one thread ID"})
		return
	}
	var result any
	var err error
	switch {
	case body.Preview:
		result, err = curSup.previewThreadDelete(ids[0])
	case body.Snapshot == nil && device != nil && device.Kind == "browser":
		err = errThreadChanged
	default:
		result, err = curSup.deleteThreads(r.Context(), ids, body.Snapshot)
	}
	switch {
	case errors.Is(err, errThreadInUse), errors.Is(err, errThreadChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		log.Printf("delete event threads: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete event threads"})
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

func (sp *Super) previewThreadDelete(id string) (threadDeleteSnapshot, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if err := sp.checkThreadDeleteTimersLocked(map[string]bool{id: true}); err != nil {
		return threadDeleteSnapshot{}, err
	}
	if err := sp.flushLocked(); err != nil {
		return threadDeleteSnapshot{}, err
	}
	snapshot, err := readThreadDeleteSnapshot(sp.db, id)
	if err == nil && !snapshot.Exists {
		err = errThreadChanged
	}
	return snapshot, err
}

func (sp *Super) checkThreadDeleteTimersLocked(threads map[string]bool) error {
	for _, timer := range sp.st.Timers {
		if timer.Enabled && threads[timer.Thread] {
			return fmt.Errorf("%w: %s has enabled timer %s; disable or remove it first", errThreadInUse, timer.Thread, timer.ID)
		}
	}
	return nil
}

func (sp *Super) deleteThreads(ctx context.Context, ids []string, expected *threadDeleteSnapshot) (threadDeleteResult, error) {
	requested := make(map[string]bool, len(ids))
	for _, id := range ids {
		requested[id] = true
	}
	closed := sp.closedThreadPanes(ctx, requested)

	sp.mu.Lock()
	var canceledDraftIDs []string
	committed := false
	syncTaskIndex := false
	defer func() {
		sp.mu.Unlock()
		// Only a committed deletion settles the drafts. On rollback the database
		// keeps them pending, so dropping their in-memory copies would lose a
		// staged result waiting for its write retry.
		if committed && len(canceledDraftIDs) > 0 && sp.s != nil && sp.extHost() != nil {
			sp.extHost().invalidateDrafts(canceledDraftIDs)
		}
		if committed && syncTaskIndex {
			sp.triggerRouterSync()
		}
	}()
	result := threadDeleteResult{Deleted: []string{}, Missing: []string{}}
	if err := sp.checkThreadDeleteTimersLocked(requested); err != nil {
		return result, err
	}
	for _, p := range sp.retainedThreadPanesLocked(requested) {
		if !closed[p.pane] {
			return result, fmt.Errorf("%w: cannot confirm that external worker %s's pane is closed", errThreadInUse, p.worker)
		}
	}
	if err := sp.flushLocked(); err != nil {
		return result, err
	}
	var store *extStore
	if sp.s != nil && sp.extHost() != nil {
		store = sp.extHost().store
		store.mu.Lock()
		defer store.mu.Unlock()
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	if expected != nil {
		snapshot, err := readThreadDeleteSnapshot(tx, ids[0])
		if err != nil {
			return result, err
		}
		if !snapshot.Exists || snapshot != *expected {
			return result, errThreadChanged
		}
	}

	threads := map[string]bool{}
	for _, id := range ids {
		var found bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM threads WHERE id = ? UNION ALL
			SELECT 1 FROM triggers WHERE thread = ? UNION ALL SELECT 1 FROM entries WHERE thread = ?)`, id, id, id).Scan(&found)
		if err != nil {
			return result, err
		}
		if found {
			threads[id] = true
			result.Deleted = append(result.Deleted, id)
		} else {
			result.Missing = append(result.Missing, id)
		}
	}
	if len(threads) == 0 {
		return result, nil
	}

	workers, err := sp.threadDeleteWorkersLocked(tx, result.Deleted, threads)
	if err != nil {
		return result, err
	}
	for _, task := range sp.st.TaskFollowups {
		if task.ClosedAt.IsZero() && workers[task.Worker] {
			return result, fmt.Errorf("%w: worker %s belongs to open task %s", errThreadInUse, task.Worker, task.Path)
		}
	}
	for _, timer := range sp.st.Timers {
		if !threads[timer.Thread] && workers[timer.Target] {
			return result, fmt.Errorf("%w: worker %s is targeted by timer %s on another thread", errThreadInUse, timer.Target, timer.ID)
		}
	}
	for _, trigger := range sp.st.Triggers {
		if trigger.Status != "queued" {
			continue
		}
		if threads[trigger.Thread] {
			if len(trigger.Deliveries) > 0 {
				return result, fmt.Errorf("%w: %s has event %s being delivered", errThreadInUse, trigger.Thread, trigger.ID)
			}
			continue
		}
		if slices.ContainsFunc(trigger.Targets, func(name string) bool { return workers[name] }) {
			return result, fmt.Errorf("%w: event %s on another thread targets a worker being removed", errThreadInUse, trigger.ID)
		}
		thread, err := threadDeleteTriggerThread(tx, threads, trigger.LarkRequestTrigger, false)
		if err != nil {
			return result, err
		}
		if thread != "" {
			return result, fmt.Errorf("%w: %s has a request referenced by queued event %s", errThreadInUse, thread, trigger.ID)
		}
	}

	entryIDs := map[string]bool{}
	affectedTopics := map[string]bool{}
	affectedFiles := map[string]bool{}
	var removedOutbox []OutboxItem
	var canceledDraftTriggers []string
	for _, id := range result.Deleted {
		if store != nil {
			if _, conv, isExternal := channelOf(id); isExternal {
				if c := store.conversationLocked(conv); c != nil {
					if _, starting := sp.extHost().starting.Load(c.convKey(topicOf(id))); starting {
						return result, fmt.Errorf("%w: %s is starting an external worker", errThreadInUse, id)
					}
				}
			}
		}
		entries, outbox, err := deleteThreadRows(tx, id, affectedTopics, affectedFiles)
		if err != nil {
			return result, err
		}
		removedOutbox = append(removedOutbox, outbox...)
		for _, entryID := range entries {
			entryIDs[entryID] = true
		}
		draftIDs, triggerIDs, err := cancelThreadDraftsTx(tx, id, sp.now())
		if err != nil {
			return result, err
		}
		canceledDraftIDs = append(canceledDraftIDs, draftIDs...)
		canceledDraftTriggers = append(canceledDraftTriggers, triggerIDs...)
	}
	if err := removeDeletedWorkerLinks(tx, workers, affectedTopics); err != nil {
		return result, err
	}
	var projResolver *searchProjectResolver
	if len(affectedTopics) > 0 || len(affectedFiles) > 0 {
		r, err := loadSearchProjectResolverTopicsTx(tx, nil, affectedTopics)
		if err != nil {
			return result, err
		}
		projResolver = &r
	}
	reconciledSearch, err := reconcileDeletedSearchDocsTx(tx, affectedTopics, affectedFiles, nil, projResolver)
	if err != nil {
		return result, err
	}
	nextSearchDeleteGen, err := bumpSearchDeleteGenTx(tx)
	if err != nil {
		return result, err
	}
	if err := sp.deleteEntryMarkers(tx, entryIDs); err != nil {
		return result, err
	}
	conversations, err := removeThreadConversationLinks(tx, store, threads, workers)
	if err != nil {
		return result, err
	}
	preservedExcludedKeys := map[string]bool{}
	for name := range workers {
		if w := sp.st.Workers[name]; w != nil && sp.workerContentSearchExcludedLocked(w) {
			for _, k := range workerSearchSessionKeys(w) {
				preservedExcludedKeys[k] = true
			}
		}
	}
	for id := range threads {
		if !isExternalOrDraftThread(id) {
			continue
		}
		if th := sp.st.Threads[id]; th != nil {
			for _, sub := range th.Subscribers {
				if w := sp.st.Workers[sub]; w != nil {
					for _, k := range workerSearchSessionKeys(w) {
						preservedExcludedKeys[k] = true
					}
				}
			}
		}
	}
	if len(preservedExcludedKeys) > 0 {
		keys := make([]string, 0, len(preservedExcludedKeys))
		for k := range preservedExcludedKeys {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if err := writeSearchExcludedSessionKeysTx(tx, keys, sp.now().UnixMilli()); err != nil {
			return result, err
		}
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	committed = true
	sp.searchDeleteGen = nextSearchDeleteGen
	for k := range preservedExcludedKeys {
		ensureMap(&sp.st.ExcludedSessions)
		sp.st.ExcludedSessions[k] = true
	}
	for id := range threads {
		if !isExternalOrDraftThread(id) {
			continue
		}
		if th := sp.st.Threads[id]; th != nil {
			for _, sub := range th.Subscribers {
				if !workers[sub] {
					sp.markWorkerSearchExcludedLocked(sp.st.Workers[sub])
				}
			}
		}
	}

	for _, conv := range conversations {
		store.convs[conv.ID] = conv
	}
	maps.DeleteFunc(sp.st.Threads, func(id string, th *Thread) bool {
		th.Subscribers = slices.DeleteFunc(th.Subscribers, func(name string) bool { return workers[name] })
		return threads[id]
	})
	sp.st.Triggers = slices.DeleteFunc(sp.st.Triggers, func(t *Trigger) bool {
		if !threads[t.Thread] {
			return false
		}
		// A scheduler batch may already hold this pointer before it claims delivery.
		if t.Status == "queued" {
			t.Status = "ignored"
		}
		return true
	})
	for _, id := range canceledDraftTriggers {
		for _, t := range sp.st.Triggers {
			if t.ID == id && t.Status == "queued" {
				t.Status = "ignored"
			}
		}
	}
	sp.lateReceipts = slices.DeleteFunc(sp.lateReceipts, func(t *Trigger) bool { return threads[t.Thread] })
	sp.st.Entries = slices.DeleteFunc(sp.st.Entries, func(e *Entry) bool { return threads[e.Thread] })
	sp.st.Timers = slices.DeleteFunc(sp.st.Timers, func(timer *Timer) bool { return threads[timer.Thread] })
	for name := range workers {
		// Drop the bypass stamp while the worker (and its pane id) is still in
		// the map, before the delete below makes it unresolvable.
		if old := sp.st.Workers[name]; old != nil {
			sp.invalidateBypassVerificationLocked(old.PaneID)
		}
		delete(sp.st.Workers, name)
		delete(sp.noAgent, name)
		delete(sp.searchHashes, "worker:"+name)
		delete(sp.workerReportState, name)
		sp.clearWorkerHardeningStateLocked(name)
	}
	for id := range threads {
		delete(sp.searchHashes, "topic:thread:"+id)
	}
	for _, task := range sp.st.TaskFollowups {
		if workers[task.Worker] {
			task.Worker, task.WorkerCreated = "", time.Time{}
		}
	}
	for id := range entryIDs {
		delete(sp.st.Dismissed, id)
		delete(sp.heldCache, id)
		delete(sp.pinnedCache, id)
		delete(sp.searchHashes, "entry:"+id)
	}
	for docID, h := range reconciledSearch {
		if h == "" {
			delete(sp.searchHashes, docID)
		} else {
			sp.searchHashes[docID] = h
		}
	}
	isRemoved := func(id string) bool { return entryIDs[id] }
	var removedDeferred []string
	for _, id := range sp.st.Deferred {
		if isRemoved(id) {
			removedDeferred = append(removedDeferred, id)
		}
	}
	sp.st.Held = slices.DeleteFunc(sp.st.Held, isRemoved)
	sp.st.Pinned = slices.DeleteFunc(sp.st.Pinned, isRemoved)
	sp.st.Deferred = slices.DeleteFunc(sp.st.Deferred, isRemoved)
	for _, id := range removedDeferred {
		if sp.refreshTaskIndexForDecisionLocked(id, sp.now()) {
			break
		}
	}
	syncTaskIndex = sp.takeTaskIndexSyncNeededLocked()
	sp.notifySubscribersLocked()
	for _, out := range removedOutbox {
		dropOutboxFiles(out.Files)
	}
	return result, nil
}
