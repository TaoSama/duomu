package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type dueWatchBatchRow struct {
	id       string
	convID   string
	ruleJSON string
}

type watchBatchPrefetchTarget struct {
	batchID    string
	convID     string
	latest     IngressEvent
	excludeIDs []string
}

func (sp *Super) dueWatchBatchConvs(now time.Time) ([]string, bool, error) {
	dueRows, _, convs, err := sp.dueWatchBatchSnapshot(context.Background(), now)
	return convs, len(dueRows) > 0, err
}

func (sp *Super) dueWatchBatchSnapshot(ctx context.Context, now time.Time) ([]dueWatchBatchRow, []string, []string, error) {
	if sp.db == nil {
		return nil, nil, nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := sp.db.QueryContext(ctx, `SELECT id, conv_id, rule_json FROM ext_watch_batches
		WHERE status=? AND due_at<=? ORDER BY due_at, opened_at, rowid LIMIT ?`,
		watchBatchStatusCollecting, now.UnixMilli(), watchBatchDueLimit)
	if err != nil {
		return nil, nil, nil, err
	}
	var dueRows []dueWatchBatchRow
	var batchIDs []string
	seenConv := map[string]bool{}
	var convs []string
	for rows.Next() {
		var r dueWatchBatchRow
		if err := rows.Scan(&r.id, &r.convID, &r.ruleJSON); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		dueRows = append(dueRows, r)
		batchIDs = append(batchIDs, r.id)
		if r.convID != "" && !seenConv[r.convID] {
			seenConv[r.convID] = true
			convs = append(convs, r.convID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, nil, nil, err
	}
	return dueRows, batchIDs, convs, nil
}

func (sp *Super) overdueWatchBatchPrefetchTargetContext(ctx context.Context, ruleID, scopeKey string, now time.Time) (*watchBatchPrefetchTarget, error) {
	if sp == nil || sp.db == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var id, convID, ruleJSON string
	err := sp.db.QueryRowContext(ctx, `SELECT id, conv_id, rule_json FROM ext_watch_batches
		WHERE rule_id=? AND scope_key=? AND status=? AND due_at<=?`,
		ruleID, scopeKey, watchBatchStatusCollecting, now.UnixMilli()).Scan(&id, &convID, &ruleJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return sp.buildWatchBatchPrefetchTargetContext(ctx, id, convID, ruleJSON, now)
}

func (sp *Super) buildWatchBatchPrefetchTargetContext(ctx context.Context, batchID, convID, ruleJSON string, now time.Time) (*watchBatchPrefetchTarget, error) {
	var rule ExtWatchRule
	if err := json.Unmarshal([]byte(ruleJSON), &rule); err != nil {
		return nil, err
	}
	if watchRuleExpiryPassed(&rule, now) {
		return nil, nil
	}
	cfg := parseWatchSemanticConfig(rule.Semantic)
	if cfg.isFixedReply() || cfg.isReaction() {
		return nil, nil
	}
	items, err := loadWatchBatchItemsContext(ctx, sp.db, batchID)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	latest := items[len(items)-1].Event
	if latest.ConvID == "" {
		latest.ConvID = convID
	}
	excludeIDs := make([]string, 0, len(items)*2)
	for _, item := range items {
		if item.Event.MsgID != "" {
			excludeIDs = append(excludeIDs, item.Event.MsgID)
		}
		if qid := ingressEventQuoteMsgID(item.Event); qid != "" {
			excludeIDs = append(excludeIDs, qid)
		}
	}
	return &watchBatchPrefetchTarget{
		batchID:    batchID,
		convID:     latest.ConvID,
		latest:     latest,
		excludeIDs: excludeIDs,
	}, nil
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
	if _, err := db.Exec(`DELETE FROM ext_watch_batches WHERE status<>? AND updated_at<?`,
		watchBatchStatusCollecting, cutoffMs); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM ext_self_replies WHERE at<?`, cutoffMs)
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

// watchReplyRefused reports a reply refused by the one-reply-per-batch rule,
// a stale draft after the human already replied, or the rule's reply quota.
func watchReplyRefused(err error) bool {
	var quota watchQuotaError
	return errors.Is(err, errWatchBatchReplied) || errors.Is(err, errWatchReplyApproved) ||
		errors.Is(err, errWatchSelfReplied) || errors.As(err, &quota)
}

// SQLite requires the original partial-index predicate alongside comparisons
// on the CASE expression. Keep these fragments shared with the schema.
const (
	watchTriggerGroupValue = `json_extract(data, '$.watch_delivery_group')`
	watchEntryBatchValue   = `json_extract(data, '$.inbox_reminder.watch_batch_id')`
	watchEntryGroupValue   = `json_extract(data, '$.inbox_reminder.watch_delivery_group')`
	watchTriggerGroupExpr  = `CASE WHEN json_valid(data) THEN ` + watchTriggerGroupValue + ` END`
	watchEntryBatchExpr    = `CASE WHEN json_valid(data) THEN ` + watchEntryBatchValue + ` END`
	watchEntryGroupExpr    = `CASE WHEN json_valid(data) THEN ` + watchEntryGroupValue + ` END`
	watchEntryNotRemoved   = ` AND COALESCE(json_extract(data, '$.removed'), 0) = 0`
	watchTriggerGroupWhere = `json_valid(data) AND ` + watchTriggerGroupValue + ` IS NOT NULL`
	watchEntryBatchWhere   = `json_valid(data) AND ` + watchEntryBatchValue + ` IS NOT NULL` + watchEntryNotRemoved
	watchEntryGroupWhere   = `json_valid(data) AND ` + watchEntryGroupValue + ` IS NOT NULL` + watchEntryNotRemoved
)

type singleRowQuerier interface {
	QueryRow(string, ...any) *sql.Row
}

type sqlQuerier interface {
	singleRowQuerier
	Query(string, ...any) (*sql.Rows, error)
}

func (sp *Super) watchDeliveryGroupTriggersLocked(q sqlQuerier, groupID string) ([]*Trigger, error) {
	if q == nil || groupID == "" {
		return nil, nil
	}
	rows, err := q.Query(`SELECT data FROM triggers
		WHERE `+watchTriggerGroupWhere+` AND `+watchTriggerGroupExpr+` = ?`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Trigger
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var t Trigger
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			continue
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// watchBatchRepliedLocked refuses a second reply to one merged batch. Both
// in-memory entries and persisted SQLite entries/outbox rows are checked under
// sp.mu (and inside the write transaction) so the one-reply boundary holds even
// after older drafts age out of the in-memory entry window.
func (sp *Super) watchBatchRepliedLocked(q sqlQuerier, batchID string) error {
	if batchID == "" {
		return nil
	}
	for _, e := range sp.st.Entries {
		if e != nil && !e.Removed && e.InboxReminder != nil && e.InboxReminder.WatchBatchID == batchID {
			return errWatchBatchReplied
		}
	}
	if q == nil {
		return nil
	}
	var drafted int
	if err := q.QueryRow(`SELECT COUNT(*) FROM entries
		WHERE `+watchEntryBatchWhere+` AND `+watchEntryBatchExpr+` = ?`, batchID).Scan(&drafted); err != nil {
		return err
	}
	if drafted > 0 {
		return errWatchBatchReplied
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

// watchDeliveryGroupRepliedLocked enforces one reply (draft or direct send)
// across all member triggers of a coalesced Router watch delivery turn,
// checking both in-memory state and persisted SQLite entries/triggers/outbox so
// historical drafts past the 600-entry memory window still block duplicates.
func (sp *Super) watchDeliveryGroupRepliedLocked(q sqlQuerier, groupID string) error {
	if groupID == "" {
		return nil
	}
	memberIDs := map[string]bool{}
	memberBatches := map[string]bool{}
	for _, t := range sp.st.Triggers {
		if t != nil && t.WatchDeliveryGroup == groupID {
			memberIDs[t.ID] = true
			if t.WatchBatchID != "" {
				memberBatches[t.WatchBatchID] = true
			}
		}
	}
	if q != nil {
		rows, err := q.Query(`SELECT id, COALESCE(json_extract(data, '$.watch_batch_id'), '') FROM triggers
			WHERE `+watchTriggerGroupWhere+` AND `+watchTriggerGroupExpr+` = ?`, groupID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, bid string
			if err := rows.Scan(&id, &bid); err != nil {
				rows.Close()
				return err
			}
			if id != "" {
				memberIDs[id] = true
			}
			if bid != "" {
				memberBatches[bid] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	for _, e := range sp.st.Entries {
		if e == nil || e.Removed || e.InboxReminder == nil {
			continue
		}
		if e.InboxReminder.WatchDeliveryGroup == groupID ||
			(e.InboxReminder.WatchBatchID != "" && memberBatches[e.InboxReminder.WatchBatchID]) {
			return errWatchBatchReplied
		}
	}
	if q == nil {
		return nil
	}
	var drafted int
	if err := q.QueryRow(`SELECT COUNT(*) FROM entries
		WHERE `+watchEntryGroupWhere+` AND `+watchEntryGroupExpr+` = ?`, groupID).Scan(&drafted); err != nil {
		return err
	}
	if drafted > 0 {
		return errWatchBatchReplied
	}
	if len(memberBatches) > 0 {
		bids := make([]any, 0, len(memberBatches))
		for bid := range memberBatches {
			bids = append(bids, bid)
		}
		if err := q.QueryRow(`SELECT COUNT(*) FROM entries
			WHERE `+watchEntryBatchWhere+` AND `+watchEntryBatchExpr+` IN (?`+strings.Repeat(",?", len(bids)-1)+`)`, bids...).Scan(&drafted); err != nil {
			return err
		}
		if drafted > 0 {
			return errWatchBatchReplied
		}
	}
	var sent int
	if err := q.QueryRow(`SELECT COUNT(*) FROM ext_outbox
		WHERE COALESCE(json_extract(data, '$.watch_delivery_group'), '') = ?
		  AND state NOT IN (?, ?)`,
		groupID, extproto.DeliveryFailed, extproto.DeliveryExpired).Scan(&sent); err != nil {
		return err
	}
	if sent > 0 {
		return errWatchBatchReplied
	}
	if len(memberIDs) > 0 {
		ids := make([]any, 0, len(memberIDs)+2)
		for id := range memberIDs {
			ids = append(ids, id)
		}
		ids = append(ids, extproto.DeliveryFailed, extproto.DeliveryExpired)
		if err := q.QueryRow(`SELECT COUNT(*) FROM ext_outbox
			WHERE data->>'trigger' IN (?`+strings.Repeat(",?", len(memberIDs)-1)+`)
			  AND state NOT IN (?, ?)`, ids...).Scan(&sent); err != nil {
			return err
		}
		if sent > 0 {
			return errWatchBatchReplied
		}
	}
	return nil
}

// watchReplyBatchLocked returns the watch trigger a send answers, if any.
// It may read SQLite, so call it before opening the send's transaction.
func (sp *Super) watchReplyBatchLocked(o *OutboxItem) (*Trigger, error) {
	if o.Trigger == "" {
		return nil, nil
	}
	t, err := sp.deliveryTriggerLocked(o.Trigger)
	if err != nil || t == nil {
		return nil, err
	}
	if t.WatchBatchID == "" && t.WatchDeliveryGroup == "" && o.WatchRuleID == "" {
		return nil, nil
	}
	return t, nil
}

// watchTriggerAutoSelfRepliedLocked reports whether the source message(s) of
// an automatic watch reply have already been manually answered by the user,
// returning the hit ledger keys to mark as cancelled_self_replied. Database read
// failures are surfaced so callers fail closed instead of sending blindly.
func (sp *Super) watchTriggerAutoSelfRepliedLocked(q singleRowQuerier, o *OutboxItem, trig *Trigger) (bool, []string, error) {
	if sp == nil || o == nil || trig == nil {
		return false, nil, nil
	}
	conv := o.Conv
	if trig.WatchOriginThread != "" {
		if _, c, ok := channelOf(trig.WatchOriginThread); ok {
			conv = c
		}
	}
	chatKind := watchTriggerChatKind(trig)
	if len(trig.WatchBatchMsgs) > 0 {
		var keys []string
		for _, m := range trig.WatchBatchMsgs {
			at := m.At
			if at.IsZero() {
				at = trig.watchLatestMsgAt()
			}
			mConv := conv
			if m.Thread != "" {
				if _, c, ok := channelOf(m.Thread); ok {
					mConv = c
				}
			}
			mChatKind := firstNonEmpty(m.ChatKind, chatKind)
			mTopic := firstNonEmpty(m.Topic, topicOf(m.Thread))
			replied, err := sp.isWatchMsgSelfRepliedErrLocked(q, mConv, mChatKind, m.MsgID, m.RootID, mTopic, at)
			if err != nil {
				return false, nil, err
			}
			if !replied {
				return false, nil, nil
			}
			if m.MsgKey != "" && !slices.Contains(keys, m.MsgKey) {
				keys = append(keys, m.MsgKey)
			}
		}
		if o.WatchMsgKey != "" && !slices.Contains(keys, o.WatchMsgKey) {
			keys = append(keys, o.WatchMsgKey)
		}
		if trig.WatchMsgKey != "" && !slices.Contains(keys, trig.WatchMsgKey) {
			keys = append(keys, trig.WatchMsgKey)
		}
		return true, keys, nil
	}
	msgID := trig.WatchOriginMsgID
	if msgID == "" && o.WatchMsgKey != "" {
		if idx := strings.LastIndex(o.WatchMsgKey, ":"); idx >= 0 && idx+1 < len(o.WatchMsgKey) {
			msgID = o.WatchMsgKey[idx+1:]
		}
	}
	topic := firstNonEmpty(trig.WatchOriginTopic, topicOf(trig.WatchOriginThread))
	msgAt := trig.watchLatestMsgAt()
	replied, err := sp.isWatchMsgSelfRepliedErrLocked(q, conv, chatKind, msgID, trig.WatchOriginRootID, topic, msgAt)
	if err != nil {
		return false, nil, err
	}
	if !replied {
		return false, nil, nil
	}
	keys := watchTriggerHitKeys(trig)
	if o.WatchMsgKey != "" && !slices.Contains(keys, o.WatchMsgKey) {
		keys = append(keys, o.WatchMsgKey)
	}
	return true, keys, nil
}

// checkWatchReplyTx enforces the batch, coalesced delivery group, approval,
// self-reply guard, and quota limits in the transaction that persists the send,
// so concurrent replies cannot both pass. Quota and self-reply refusals are
// written to the hit ledger in the same transaction; the caller commits them
// without the send.
func (sp *Super) checkWatchReplyTx(tx *sql.Tx, o *OutboxItem, batch *Trigger) error {
	if batch != nil && batch.WatchBatchID != "" {
		if err := sp.watchBatchRepliedLocked(tx, batch.WatchBatchID); err != nil {
			return err
		}
	}
	groupID := o.WatchDeliveryGroup
	if groupID == "" && batch != nil {
		groupID = batch.WatchDeliveryGroup
	}
	if groupID != "" && o.WatchReplyKind != watchReplyKindApproved {
		if err := sp.watchDeliveryGroupRepliedLocked(tx, groupID); err != nil {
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
	if o.WatchReplyKind == watchReplyKindAuto && (rule == nil || !rule.IncludeSelf) {
		replied, keys, err := sp.watchTriggerAutoSelfRepliedLocked(tx, o, batch)
		if err != nil {
			return outboxCommitError{err}
		}
		if replied {
			if err := markWatchHitsSelfRepliedTx(tx, o.WatchRuleID, keys...); err != nil {
				return err
			}
			return errWatchSelfReplied
		}
	}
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

// commitWatchReplyRefusal keeps the ledger note of a quota or self-reply refusal.
func commitWatchReplyRefusal(tx *sql.Tx, err error) error {
	var quota watchQuotaError
	if errors.As(err, &quota) || errors.Is(err, errWatchSelfReplied) {
		if cerr := tx.Commit(); cerr != nil {
			return cerr
		}
	}
	return err
}

// putWatchReplyOutLocked persists a send after the batch, quota, and
// per-trigger answer deduplication checks. Requires sp.mu.
func (sp *Super) putWatchReplyOutLocked(o *OutboxItem) error {
	batch, err := sp.watchReplyBatchLocked(o)
	if err != nil {
		return err
	}
	needTriggerDedup := sp.needsTriggerAnswerDedupLocked(o)
	if batch == nil && o.WatchRuleID == "" && !needTriggerDedup {
		return putOut(sp.db, o)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sp.checkWatchReplyTx(tx, o, batch); err != nil {
		return commitWatchReplyRefusal(tx, err)
	}
	if needTriggerDedup {
		if dup, err := hasActiveTriggerAnswerExec(tx, o.Conv, o.Trigger); err != nil {
			return err
		} else if dup {
			return errDuplicateTriggerReply
		}
	}
	if err := putOut(tx, o); err != nil {
		return err
	}
	return tx.Commit()
}
