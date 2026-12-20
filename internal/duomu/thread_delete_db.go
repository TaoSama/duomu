package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// A recreated thread has new event sequences, even if its visible count is unchanged.
type threadDeleteSnapshot struct {
	Exists  bool  `json:"exists"`
	Count   int   `json:"count"`
	Trigger int64 `json:"trigger"`
	Entry   int64 `json:"entry"`
}

func readThreadDeleteSnapshot(db interface {
	QueryRow(string, ...any) *sql.Row
}, id string) (snap threadDeleteSnapshot, err error) {
	var thread bool
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM threads WHERE id = :id),
		COUNT(*), COALESCE(MAX(n), 0), (SELECT COALESCE(MAX(n), 0) FROM entries WHERE thread = :id)
		FROM triggers WHERE thread = :id`, sql.Named("id", id)).
		Scan(&thread, &snap.Count, &snap.Trigger, &snap.Entry)
	snap.Exists = thread || snap.Trigger != 0 || snap.Entry != 0
	return snap, err
}

// cancelThreadDraftsTx settles pending continuation drafts whose destination
// thread is being deleted and ignores their queued draft trigger when it has
// not been delivered yet. Terminal drafts stay readable by their draft ID.
// It returns the canceled draft IDs and ignored trigger IDs for in-memory
// reconciliation after the transaction commits.
func cancelThreadDraftsTx(tx *sql.Tx, thread string, now time.Time) (draftIDs, triggerIDs []string, err error) {
	rows, err := tx.Query(`SELECT id, data FROM inbox_drafts
		WHERE status='pending' AND json_extract(data, '$.continuation.thread')=?`, thread)
	if err != nil {
		return nil, nil, err
	}
	type pendingDraft struct {
		id     string
		stored storedInboxDraft
	}
	var drafts []pendingDraft
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			rows.Close()
			return nil, nil, err
		}
		var stored storedInboxDraft
		if err := json.Unmarshal([]byte(data), &stored); err != nil {
			rows.Close()
			return nil, nil, err
		}
		drafts = append(drafts, pendingDraft{id, stored})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	for _, draft := range drafts {
		stored := draft.stored
		stored.inboxDraft.Status = "error"
		stored.inboxDraft.Draft = ""
		stored.inboxDraft.Error = draftThreadCanceled
		stored.inboxDraft.WaitFor = ""
		stored.SettledAt = now.Unix()
		encoded, err := json.Marshal(stored)
		if err != nil {
			return nil, nil, err
		}
		if _, err := tx.Exec(`UPDATE inbox_drafts SET status='error', data=? WHERE id=?`, string(encoded), draft.id); err != nil {
			return nil, nil, err
		}
		draftIDs = append(draftIDs, draft.id)
		if stored.Trigger == "" {
			continue
		}
		var trigger Trigger
		found := false
		if err := loadRows(tx, `SELECT data FROM triggers WHERE id=? AND status='queued'`, func(t *Trigger) {
			trigger, found = *t, true
		}, stored.Trigger); err != nil {
			return nil, nil, err
		}
		if !found || len(trigger.Deliveries) > 0 {
			continue
		}
		triggerIDs = append(triggerIDs, stored.Trigger)
		trigger.Status = "ignored"
		if err := writeTrigger(tx, &trigger); err != nil {
			return nil, nil, err
		}
	}
	return draftIDs, triggerIDs, nil
}

func deleteThreadRows(tx *sql.Tx, id string, affectedTopics, affectedFiles map[string]bool) ([]string, []OutboxItem, error) {
	const threadTriggers = "(SELECT id FROM triggers WHERE thread = :thread)"
	var sending bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM ext_outbox
		WHERE state IN ('pending', 'deferred') AND data->>'trigger' IN `+threadTriggers+`)`, sql.Named("thread", id)).Scan(&sending); err != nil {
		return nil, nil, err
	}
	if sending {
		return nil, nil, fmt.Errorf("%w: %s has a pending external reply", errThreadInUse, id)
	}
	const threadOutbox = "(SELECT ref FROM ext_outbox WHERE data->>'trigger' IN " + threadTriggers + ")"
	var outbox []OutboxItem
	if err := loadRows(tx, `SELECT data FROM ext_outbox WHERE ref IN `+threadOutbox,
		func(out *OutboxItem) { outbox = append(outbox, *out) }, sql.Named("thread", id)); err != nil {
		return nil, nil, err
	}
	statements := []string{
		`DELETE FROM ext_msgs WHERE id IN (SELECT 'out:' || ref FROM ext_outbox WHERE ref IN ` + threadOutbox + `)`,
		`DELETE FROM wb_ask_replies WHERE ask_id IN (SELECT id FROM wb_asks WHERE trigger_id IN ` + threadTriggers + `)`,
		`DELETE FROM wb_asks WHERE trigger_id IN ` + threadTriggers,
		`DELETE FROM lark_doc_floors WHERE trigger IN ` + threadTriggers +
			` OR outref IN ` + threadOutbox,
		`DELETE FROM ext_outbox WHERE data->>'trigger' IN ` + threadTriggers,
		`DELETE FROM timers WHERE data->>'thread' = :thread`,
		`DELETE FROM triggers WHERE thread = :thread`,
		`DELETE FROM threads WHERE id = :thread`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement, sql.Named("thread", id)); err != nil {
			return nil, nil, err
		}
	}

	rows, err := tx.Query("DELETE FROM entries WHERE thread = :thread RETURNING id, data", sql.Named("thread", id))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var entries []string
	for rows.Next() {
		var entryID, data string
		if err := rows.Scan(&entryID, &data); err != nil {
			return nil, nil, err
		}
		entries = append(entries, entryID)
		var e Entry
		if json.Unmarshal([]byte(data), &e) == nil {
			if key := strings.ToLower(cleanTopic(e.Topic)); key != "" && affectedTopics != nil {
				affectedTopics[key] = true
			}
			if affectedFiles != nil {
				for _, p := range entryFilePaths(&e) {
					affectedFiles[p] = true
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if err := deleteSearchDocsByThread(tx, id, entries, affectedTopics, affectedFiles); err != nil {
		return nil, nil, err
	}
	return entries, outbox, nil
}

func removeDeletedWorkerLinks(tx *sql.Tx, workers map[string]bool, affectedTopics map[string]bool) error {
	if len(workers) == 0 {
		return nil
	}
	names, err := json.Marshal(slices.Collect(maps.Keys(workers)))
	if err != nil {
		return err
	}
	const removed = "(SELECT value FROM json_each(:names))"
	wrows, err := tx.Query(`DELETE FROM workers WHERE name IN `+removed+` RETURNING data`, sql.Named("names", string(names)))
	if err != nil {
		return err
	}
	for wrows.Next() {
		var data string
		if err := wrows.Scan(&data); err != nil {
			wrows.Close()
			return err
		}
		var w Worker
		if json.Unmarshal([]byte(data), &w) == nil {
			if key := strings.ToLower(cleanTopic(w.Topic)); key != "" && affectedTopics != nil {
				affectedTopics[key] = true
			}
		}
	}
	if err := wrows.Err(); err != nil {
		wrows.Close()
		return err
	}
	wrows.Close()
	for _, statement := range []string{
		`UPDATE task_followups SET data = json_remove(data, '$.worker', '$.worker_created')
			WHERE data->>'worker' IN ` + removed,
		`UPDATE threads SET data = json_set(data, '$.subscribers', (
			SELECT json_group_array(value) FROM json_each(threads.data, '$.subscribers')
			WHERE value NOT IN ` + removed + `))
			WHERE EXISTS (SELECT 1 FROM json_each(threads.data, '$.subscribers') WHERE value IN ` + removed + `)`,
	} {
		if _, err := tx.Exec(statement, sql.Named("names", string(names))); err != nil {
			return err
		}
	}
	for name := range workers {
		if _, err := deleteSearchDoc(tx, "worker:"+name); err != nil {
			return err
		}
	}
	return nil
}

func (sp *Super) deleteEntryMarkers(tx *sql.Tx, entries map[string]bool) error {
	if len(entries) == 0 {
		return nil
	}
	dismissed := make([]string, 0, len(sp.st.Dismissed))
	for id, on := range sp.st.Dismissed {
		if on && !entries[id] {
			dismissed = append(dismissed, id)
		}
	}
	slices.Sort(dismissed)
	for key, ids := range map[string][]string{"dismissed": dismissed, "held": sp.st.Held, "pinned": sp.st.Pinned} {
		kept := make([]string, 0, len(ids))
		for _, id := range ids {
			if !entries[id] {
				kept = append(kept, id)
			}
		}
		data, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE kv SET v = ? WHERE k = ?`, string(data), key); err != nil {
			return err
		}
	}
	for key, flags := range map[string]map[string]bool{"pin_auto": sp.st.PinAuto, "deferred_pending": sp.st.Deferred} {
		kept := map[string]bool{}
		for id, on := range flags {
			if on && !entries[id] {
				kept[id] = true
			}
		}
		data, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE kv SET v = ? WHERE k = ?`, string(data), key); err != nil {
			return err
		}
	}
	if len(sp.st.PendingResumed) > 0 {
		kept := map[string]time.Time{}
		for id, at := range sp.st.PendingResumed {
			if !at.IsZero() && !entries[id] {
				kept[id] = at
			}
		}
		data, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE kv SET v = ? WHERE k = ?`, string(data), "pending_resumed"); err != nil {
			return err
		}
	}
	return nil
}

// The inbox keeps its external messages and settings when its event thread is
// deleted. Clear the associated request/worker so the next trigger starts fresh.
func removeThreadConversationLinks(tx *sql.Tx, store *extStore, threads, workers map[string]bool) ([]*InboxConv, error) {
	if store == nil {
		return nil, nil
	}
	var changed []*InboxConv
	for _, current := range store.convs {
		conv := *current
		updated := false
		if threads[conv.thread()] {
			conv.setAsk("", func(a *ConvAsk) { *a = ConvAsk{} })
			updated = true
		} else if workers[conv.Worker] {
			conv.Worker = ""
			updated = true
		}
		for topic, ask := range current.Topics {
			switch {
			case threads[conv.threadOf(topic)]:
				conv.Topics = maps.Clone(conv.Topics)
				delete(conv.Topics, topic)
				updated = true
			case ask != nil && workers[ask.Worker]:
				conv.setAsk(topic, func(a *ConvAsk) { a.Worker = "" })
				updated = true
			}
		}
		if updated {
			if err := putInboxConv(tx, &conv); err != nil {
				return nil, err
			}
			changed = append(changed, &conv)
		}
	}
	return changed, nil
}
