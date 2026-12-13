package collie

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

func (sp *Super) dueWatchBatchConvs(now time.Time) ([]string, bool, error) {
	if sp.db == nil {
		return nil, false, nil
	}
	rows, err := sp.db.Query(`SELECT conv_id FROM ext_watch_batches
		WHERE status=? AND due_at<=? GROUP BY conv_id`,
		watchBatchStatusCollecting, now.UnixMilli())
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

const (
	watchBatchCancelDisabled         = "disabled"
	watchBatchCancelExpired          = "expired"
	watchBatchCancelExecutionChanged = "execution_changed"

	watchReplyCancelledDisabled = "cancelled_disabled"
	watchReplyCancelledExpired  = "cancelled_expired"
	watchReplyCancelledChanged  = "cancelled_execution_changed"
	watchReplyQuotaExceeded     = "quota_exceeded"
)

// cancelPendingWatchBatchesTx keeps the original item payload until ordinary
// retention pruning and marks its hit rows as not executed. The caller commits
// the rule update and cancellation together.
func cancelPendingWatchBatchesTx(tx *sql.Tx, ruleID, reason, replyKind string, now time.Time) error {
	res, err := tx.Exec(`UPDATE ext_watch_batches
		SET status=?,flush_reason=?,updated_at=? WHERE rule_id=? AND status=?`,
		watchBatchStatusCancelled, reason, now.UnixMilli(), ruleID, watchBatchStatusCollecting)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.Exec(`UPDATE ext_watch_hits SET reply_kind=?
		WHERE rule_id=? AND verdict='hit' AND reply_kind='' AND trigger_id=''
		AND EXISTS (
			SELECT 1 FROM ext_watch_batch_items i
			JOIN ext_watch_batches b ON b.id=i.batch_id
			WHERE i.rule_id=ext_watch_hits.rule_id AND i.msg_key=ext_watch_hits.msg_key
			  AND b.rule_id=? AND b.status=? AND b.flush_reason=?
		)`, replyKind, ruleID, ruleID, watchBatchStatusCancelled, reason)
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

func migrateExtWatchBatches(db *sql.DB) error {
	for _, col := range []struct{ name, ddl string }{
		{"fixed_reply_json", `ALTER TABLE ext_watch_batches ADD COLUMN fixed_reply_json TEXT NOT NULL DEFAULT ''`},
		{"replied", `ALTER TABLE ext_watch_batches ADD COLUMN replied INTEGER NOT NULL DEFAULT 0`},
	} {
		has, err := tableHasColumn(db, "ext_watch_batches", col.name)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		if _, err := db.Exec(col.ddl); err != nil {
			return fmt.Errorf("migrate ext_watch_batches.%s: %w", col.name, err)
		}
	}
	return nil
}

var errWatchBatchReplied = errors.New("这批消息已经回复过一次：一批只回复一条，请把所有问题合在同一条回复里")

// claimWatchBatchReply lets a merged model wake produce exactly one reply or
// draft. The returned release undoes the claim when the reply then fails, so
// the model can retry (for example by falling back to a draft).
func (sp *Super) claimWatchBatchReply(ref string) (func(), error) {
	noop := func() {}
	if ref == "" {
		return noop, nil
	}
	sp.mu.Lock()
	t, err := sp.deliveryTriggerLocked(ref)
	batchID := ""
	if err == nil && t != nil && t.Source == watchSource {
		batchID = t.WatchBatchID
	}
	sp.mu.Unlock()
	if err != nil || batchID == "" {
		return noop, err
	}
	res, err := sp.db.Exec(`UPDATE ext_watch_batches SET replied=1 WHERE id=? AND replied=0`, batchID)
	if err != nil {
		return noop, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return noop, err
	} else if n == 0 {
		// Terminal batches are pruned with the hit ledger; a missing row has no
		// recorded reply to protect.
		var exists int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_batches WHERE id=?`, batchID).Scan(&exists); err != nil {
			return noop, err
		}
		if exists > 0 {
			return noop, errWatchBatchReplied
		}
		return noop, nil
	}
	return func() {
		if _, err := sp.db.Exec(`UPDATE ext_watch_batches SET replied=0 WHERE id=?`, batchID); err != nil {
			log.Printf("watch batch %s: release reply claim: %v", batchID, err)
		}
	}, nil
}
