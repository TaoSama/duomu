package duomu

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

func writeStateSeq(tx *sql.Tx, seq int) error {
	_, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('seq',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v WHERE kv.v IS NOT excluded.v`, strconv.Itoa(seq))
	return err
}

func writeTrigger(tx *sql.Tx, t *Trigger) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, data=excluded.data
		WHERE triggers.status IS NOT excluded.status OR triggers.data IS NOT excluded.data`,
		t.ID, idNum(t.ID), t.At.Unix(), t.Status, t.Source, t.Thread, string(data))
	return err
}

func writeThread(tx *sql.Tx, th *Thread) error {
	data, err := json.Marshal(th)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO threads(id,last_at,data) VALUES(?,?,?)
		ON CONFLICT(id) DO UPDATE SET last_at=excluded.last_at, data=excluded.data
		WHERE threads.last_at IS NOT excluded.last_at OR threads.data IS NOT excluded.data`, th.ID, th.LastAt.Unix(), string(data))
	return err
}

func writeEntry(tx *sql.Tx, e *Entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	tk := topicKey(e.Topic)
	_, err = tx.Exec(`INSERT INTO entries(id,n,at,thread,data,topic_key) VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET data=excluded.data, topic_key=excluded.topic_key
		WHERE entries.data IS NOT excluded.data OR entries.topic_key IS NOT excluded.topic_key`,
		e.ID, idNum(e.ID), e.At.Unix(), e.Thread, string(data), tk)
	return err
}

func writeWorker(tx *sql.Tx, w *Worker) error {
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	tk := topicKey(w.Topic)
	_, err = tx.Exec(`INSERT INTO workers(name,created_at,data,topic_key) VALUES(?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET data=excluded.data, topic_key=excluded.topic_key
		WHERE workers.data IS NOT excluded.data OR workers.topic_key IS NOT excluded.topic_key`,
		w.Name, w.CreatedAt.Unix(), string(data), tk)
	if err != nil {
		return err
	}
	if err := writeWorkerInstance(tx, w); err != nil {
		return err
	}
	if workerInherentlySearchExcluded(w) {
		if err := writeSearchExcludedSessionKeysTx(tx, workerSearchSessionKeys(w), time.Now().UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

func (sp *Super) persistTriggerLocked(tx *sql.Tx, t *Trigger, th *Thread) error {
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	if err := writeTrigger(tx, t); err != nil {
		return err
	}
	return writeThread(tx, th)
}

func (sp *Super) ingestDurable(source, thread, from, text, key, target, ref string) (*Trigger, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.ingestDurableLocked(source, thread, from, text, key, target, ref)
}

func (sp *Super) ingestDurableLocked(source, thread, from, text, key, target, ref string) (*Trigger, error) {
	t, th := sp.prepareTriggerLocked(source, thread, from, text, key, target, ref)
	if t != nil {
		if err := sp.commitTriggerLocked(t, th, nil, nil); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// commitTriggerLocked publishes the new event only after its related records
// have been committed in the same transaction.
func (sp *Super) commitTriggerLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, replacements ...*Entry) error {
	return sp.commitTriggerProgressAutoPickLocked(t, th, entry, worker, nil, nil, replacements...)
}

func (sp *Super) commitTriggerWithAutoPickLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, changes *autoPickChanges) error {
	return sp.commitTriggerProgressAutoPickLocked(t, th, entry, worker, nil, changes)
}

func (sp *Super) commitTriggerProgressLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, progress *routerProgress, replacements ...*Entry) error {
	return sp.commitTriggerProgressAutoPickLocked(t, th, entry, worker, progress, nil, replacements...)
}

func (sp *Super) commitTriggerProgressAutoPickLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, progress *routerProgress, changes *autoPickChanges, replacements ...*Entry) error {
	return sp.commitTriggerReportReceiptLocked(t, th, entry, worker, progress, changes, nil, nil, nil, replacements...)
}

func (sp *Super) commitWorkerReportLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, receipt *reportReceipt) error {
	return sp.commitTriggerReportReceiptLocked(t, th, entry, worker, nil, nil, receipt, nil, nil)
}

func (sp *Super) commitTriggerReportReceiptLocked(t *Trigger, th *Thread, entry *Entry, worker *Worker, progress *routerProgress, changes *autoPickChanges, receipt *reportReceipt, skillChoice *dreamSkillChoice, checks *topicCheckAcks, replacements ...*Entry) error {
	var nextDeferred []string
	var clearedDeferredID string
	if id := deferredAnswerID(entry); sp.st.isDeferred(id) {
		prompt := sp.heldEntryLocked(id)
		if prompt != nil && decisionReply(prompt, []*Entry{entry}) != nil {
			nextDeferred = sp.st.withoutDeferred(func(key string) bool { return key == id })
			clearedDeferredID = id
		}
	}
	sp.tagEntryLocked(entry) // saved with its topic
	doneTopic, doneAt, closesTopic, reopenTopic := sp.topicDoneTransitionLocked(entry, worker)
	if checks != nil && checks.closesTopic {
		doneTopic, doneAt, closesTopic = entry.Topic, entry.At, true
	}
	topicDoneJSON, hasTopicDoneKV, err := sp.prepareTopicDoneKVLocked(doneTopic, doneAt, closesTopic, reopenTopic)
	if err != nil {
		return err
	}
	// If this entry reopens a manually closed topic, write the marker removal in
	// the same transaction: appendEntryLocked only runs after commit. The
	// predicate matches appendEntryLocked so removed/informational entries never
	// reopen a topic through this path either.
	manualReopenTopic := ""
	manualReopenJSON := ""
	if entryReopensManualClose(entry) {
		if json, ok, err := sp.manualReopenKVLocked(entry.Topic); err != nil {
			return err
		} else if ok {
			manualReopenTopic, manualReopenJSON = entry.Topic, json
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sp.persistTriggerLocked(tx, t, th); err != nil {
		return err
	}
	if entry != nil {
		if rem := entry.InboxReminder; rem != nil {
			if rem.WatchBatchID != "" {
				if err := sp.watchBatchRepliedLocked(tx, rem.WatchBatchID); err != nil {
					return err
				}
			}
			if rem.WatchDeliveryGroup != "" {
				if err := sp.watchDeliveryGroupRepliedLocked(tx, rem.WatchDeliveryGroup); err != nil {
					return err
				}
			}
		}
		if err := writeEntry(tx, entry); err != nil {
			return err
		}
	}
	for _, replacement := range replacements {
		if err := writeEntry(tx, replacement); err != nil {
			return err
		}
	}
	if worker != nil {
		if err := writeWorker(tx, worker); err != nil {
			return err
		}
	}
	if err := writeReportReceipt(tx, receipt); err != nil {
		return err
	}
	if progress != nil {
		if err := progress.write(tx); err != nil {
			return err
		}
	}
	if hasTopicDoneKV {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicDoneAtKVKey, topicDoneJSON); err != nil {
			return err
		}
	}
	if manualReopenJSON != "" {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicManualCloseKVKey, manualReopenJSON); err != nil {
			return err
		}
	}
	if err := skillChoice.writeTx(tx); err != nil {
		return err
	}
	if err := changes.writeTx(tx); err != nil {
		return err
	}
	if err := writeDeferredTx(tx, nextDeferred); err != nil {
		return err
	}
	if err := checks.writeTx(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if worker != nil && workerInherentlySearchExcluded(worker) {
		sp.publishExcludedSessionKeysLocked(workerSearchSessionKeys(worker))
	}
	if hasTopicDoneKV {
		sp.applyCommittedTopicDoneLocked(doneTopic, doneAt, closesTopic, reopenTopic)
	}
	sp.applyDeferredLocked(nextDeferred)
	sp.applyTopicCheckAcksLocked(checks)
	sp.applyAutoPickChangesLocked(changes)
	if progress != nil {
		progress.publish(sp)
	}
	sp.publishTriggerLocked(t, th)
	if entry != nil {
		// Apply the persisted reopen before appending: otherwise appendEntryLocked
		// deletes the marker and sets manualDirty, leaving the committed apply with
		// nothing to clear and one pointless KV flush behind it.
		sp.applyCommittedManualReopenLocked(manualReopenTopic)
		sp.appendEntryLocked(entry)
	}
	if clearedDeferredID != "" {
		sp.refreshTaskIndexForDecisionLocked(clearedDeferredID, sp.now())
	}
	return nil
}

// triggerByID reads one trigger from the DB, for ids past the in-memory window.
func triggerByID(db *sql.DB, id string) (t *Trigger, err error) {
	err = loadRows(db, `SELECT data FROM triggers WHERE id = ?`, func(v *Trigger) { t = v }, id)
	return t, err
}

// threadTriggerCounts counts the stored triggers of each thread in one query;
// memory only keeps the latest ids of a thread.
func threadTriggerCounts(db *sql.DB, threads []string) (map[string]int, error) {
	out := make(map[string]int, len(threads))
	if len(threads) == 0 {
		return out, nil
	}
	rows, err := db.Query(`SELECT thread, COUNT(*) FROM triggers WHERE thread IN (?`+strings.Repeat(",?", len(threads)-1)+`) GROUP BY thread`, toAny(threads)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}
