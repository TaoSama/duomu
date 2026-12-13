package collie

import (
	"database/sql"
	"time"
)

func (sp *Super) dueWatchBatchConvs(now time.Time) ([]string, bool, error) {
	if sp.db == nil {
		return nil, false, nil
	}
	rows, err := sp.db.Query(`SELECT conv_id FROM ext_watch_batches
		WHERE status=? AND due_at<=? GROUP BY conv_id`, watchBatchStatusCollecting, now.UnixMilli())
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []string
	due := false
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, err
		}
		due = true
		if id != "" {
			out = append(out, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return out, due, nil
}

func cancelPendingWatchBatches(db *sql.DB, ruleID string, now time.Time) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`UPDATE ext_watch_batches SET status=?,updated_at=? WHERE rule_id=? AND status=?`,
		watchBatchStatusCancelled, now.UnixMilli(), ruleID, watchBatchStatusCollecting)
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE ext_watch_batch_items SET event_json='',summary='' WHERE batch_id IN
		(SELECT id FROM ext_watch_batches WHERE rule_id=? AND status=?)
		AND (event_json<>'' OR summary<>'')`, ruleID, watchBatchStatusCancelled)
	return err
}

func deleteWatchBatchesForRuleTx(tx *sql.Tx, ruleID string) error {
	if _, err := tx.Exec(`DELETE FROM ext_watch_batch_items WHERE rule_id=?`, ruleID); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM ext_watch_batches WHERE rule_id=?`, ruleID)
	return err
}

func pruneTerminalWatchBatches(db *sql.DB, cutoffMs int64) error {
	if _, err := db.Exec(`DELETE FROM ext_watch_batch_items WHERE batch_id IN
		(SELECT id FROM ext_watch_batches WHERE status<>? AND updated_at<?)`,
		watchBatchStatusCollecting, cutoffMs); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM ext_watch_batches WHERE status<>? AND updated_at<?`,
		watchBatchStatusCollecting, cutoffMs)
	return err
}
