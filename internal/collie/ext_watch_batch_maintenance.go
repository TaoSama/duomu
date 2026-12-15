package collie

import (
	"database/sql"
	"errors"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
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
	has, err := tableHasColumn(db, "ext_watch_batch_items", "fixed_reply_json")
	if err != nil || has {
		return err
	}
	_, err = db.Exec(`ALTER TABLE ext_watch_batch_items ADD COLUMN fixed_reply_json TEXT NOT NULL DEFAULT ''`)
	return err
}

var (
	errWatchBatchReplied  = errors.New("这批消息已经回复过一次：一批只回复一条，请把所有问题合在同一条回复里")
	errWatchReplyApproved = errors.New("这条消息的审批回复已经发出，不再重复发送")
)

type watchQuotaError string

func (e watchQuotaError) Error() string { return string(e) }

// watchReplyRefused reports a reply refused by the one-reply-per-batch rule
// or the rule's reply quota.
func watchReplyRefused(err error) bool {
	var quota watchQuotaError
	return errors.Is(err, errWatchBatchReplied) || errors.Is(err, errWatchReplyApproved) || errors.As(err, &quota)
}

type singleRowQuerier interface {
	QueryRow(string, ...any) *sql.Row
}

// watchBatchRepliedLocked refuses a second reply to one merged batch. The
// reply already given is either a draft entry or an outbox send that has not
// failed; both are checked under sp.mu in the step that records the new
// reply, so no separate claim can outlive a crash.
func (sp *Super) watchBatchRepliedLocked(q singleRowQuerier, batchID string) error {
	for _, e := range sp.st.Entries {
		if e.InboxReminder != nil && e.InboxReminder.WatchBatchID == batchID {
			return errWatchBatchReplied
		}
	}
	var sent int
	if err := q.QueryRow(`SELECT COUNT(*) FROM ext_outbox o JOIN ext_watch_batches b ON b.trigger_id = o.data->>'trigger'
		WHERE b.id = ? AND b.trigger_id <> '' AND o.state NOT IN (?, ?)`,
		batchID, extproto.DeliveryFailed, extproto.DeliveryExpired).Scan(&sent); err != nil {
		return err
	}
	if sent > 0 {
		return errWatchBatchReplied
	}
	return nil
}

// watchReplyBatchLocked returns the merged batch a send answers, if any. It
// may read SQLite, so call it before opening the send's transaction.
func (sp *Super) watchReplyBatchLocked(o *OutboxItem) (*Trigger, error) {
	if o.Trigger == "" {
		return nil, nil
	}
	t, err := sp.deliveryTriggerLocked(o.Trigger)
	if err != nil || t == nil || t.WatchBatchID == "" {
		return nil, err
	}
	return t, nil
}

// checkWatchReplyTx enforces the batch, approval and quota limits in the
// transaction that persists the send, so concurrent replies cannot both pass.
// A quota refusal is written to the hit ledger in the same transaction; the
// caller commits it without the send.
func (sp *Super) checkWatchReplyTx(tx *sql.Tx, o *OutboxItem, batch *Trigger) error {
	if batch != nil {
		if err := sp.watchBatchRepliedLocked(tx, batch.WatchBatchID); err != nil {
			return err
		}
	}
	if o.WatchRuleID == "" {
		return nil
	}
	if o.WatchReplyKind == watchReplyKindApproved {
		// An approved draft answers one source message; approving it again,
		// or a second draft for the same batch, must not send twice.
		var sent int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM ext_outbox
			WHERE json_extract(data, '$.watch_rule_id') = ? AND data->>'watch_msg_key' = ?
			AND data->>'watch_reply_kind' = ? AND state NOT IN (?, ?)`,
			o.WatchRuleID, o.WatchMsgKey, watchReplyKindApproved, extproto.DeliveryFailed, extproto.DeliveryExpired).Scan(&sent); err != nil {
			return err
		}
		if sent > 0 {
			return errWatchReplyApproved
		}
	}
	_, rule := sp.watchByIDLocked(o.WatchRuleID)
	if rule == nil {
		return nil
	}
	note, err := watchQuotaExceededTx(tx, rule, sp.now())
	if err != nil {
		return err
	}
	if note != "" {
		if err := markWatchQuotaExceededTx(tx, o.WatchRuleID, "", o.WatchMsgKey); err != nil {
			return err
		}
		return watchQuotaError(note)
	}
	return nil
}

// commitWatchReplyRefusal keeps the ledger note of a quota refusal.
func commitWatchReplyRefusal(tx *sql.Tx, err error) error {
	var quota watchQuotaError
	if errors.As(err, &quota) {
		if cerr := tx.Commit(); cerr != nil {
			return cerr
		}
	}
	return err
}

// putWatchReplyOutLocked persists a send after the batch and quota checks.
// Requires sp.mu.
func (sp *Super) putWatchReplyOutLocked(o *OutboxItem) error {
	_, err := sp.putWatchReplyOutWithMsgLocked(o, nil, nil, "")
	return err
}

// putWatchReplyOutWithMsgLocked commits the outbox row, optional local message
// row, and conversation preview in one SQLite transaction. It returns whether
// pending-summary listeners should be notified AFTER the caller releases sp.mu.
func (sp *Super) putWatchReplyOutWithMsgLocked(o *OutboxItem, store *extStore, msg *InboxMsg, preview string) (bool, error) {
	batch, err := sp.watchReplyBatchLocked(o)
	if err != nil {
		return false, err
	}
	if batch == nil && o.WatchRuleID == "" {
		if store != nil && (msg != nil || preview != "") {
			return store.putOutWithMsgAndPreviewNoNotify(o, msg, preview)
		}
		return false, putOut(sp.db, o)
	}
	if store != nil {
		store.mu.Lock()
		defer store.mu.Unlock()
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := sp.checkWatchReplyTx(tx, o, batch); err != nil {
		return false, commitWatchReplyRefusal(tx, err)
	}
	if err := putOut(tx, o); err != nil {
		return false, err
	}
	if msg != nil {
		added, err := putInboxMsg(tx, *msg)
		if err != nil {
			return false, err
		}
		if added {
			if err := trimInboxMsgs(tx, msg.Conv); err != nil {
				return false, err
			}
		}
	}
	var updatedConv, beforeConv *InboxConv
	if store != nil && preview != "" {
		updatedConv, beforeConv, err = store.noteLatestTxLocked(tx, o.Conv, o.At, preview, "out:"+o.Ref)
		if err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if store != nil && updatedConv != nil {
		if c := store.convs[o.Conv]; c != nil {
			c.LastAt, c.Preview, c.LastMsgID = updatedConv.LastAt, updatedConv.Preview, updatedConv.LastMsgID
			return larkPendingMaybeDiffers(beforeConv, c), nil
		}
	}
	return false, nil
}
