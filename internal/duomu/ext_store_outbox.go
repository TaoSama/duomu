package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// OutboxItem is one send to a conversation.
type OutboxItem struct {
	Ref               string                `json:"ref"`
	Conv              string                `json:"conv"`
	Kind              string                `json:"kind"`
	Text              string                `json:"text"`
	RenderedText      string                `json:"rendered_text,omitempty"`
	Footer            string                `json:"footer,omitempty"` // the end of Text
	ReplyTo           string                `json:"reply_to,omitempty"`
	ReplyMode         string                `json:"reply_mode,omitempty"`
	Trigger           string                `json:"trigger,omitempty"`
	Report            string                `json:"report,omitempty"` // the worker report or timer it passes on, answered apart from Trigger
	State             string                `json:"state"` // pending | sent | deferred | uncertain | failed | expired
	MessageID         string                `json:"message_id,omitempty"`
	Reason            string                `json:"reason,omitempty"`
	Tries             int                   `json:"tries,omitempty"`
	At                time.Time             `json:"at"`
	DoneAt            time.Time             `json:"done_at,omitempty"`
	Files             []OutFile             `json:"files,omitempty"`
	Decision          *larkBotDecision      `json:"decision,omitempty"`
	DocReply          *larkDocReplyRoute    `json:"doc_reply,omitempty"`
	Personal           *larkBotPersonalRoute `json:"personal,omitempty"`
	ManualHuman        bool                  `json:"manual_human,omitempty"`
	NoAnswer           bool                  `json:"no_answer,omitempty"`
	QuotaAttempt       *uint64               `json:"quota_attempt,omitempty"`
	CapacityRequest    bool                  `json:"capacity_request,omitempty"`
	AutoProgress       bool                  `json:"auto_progress,omitempty"`
	ProgressRecalled   bool                  `json:"progress_recalled,omitempty"`
	LegacyDupProgress  bool                  `json:"legacy_dup_progress,omitempty"`
	WatchRuleID        string                `json:"watch_rule_id,omitempty"`
	WatchMsgKey        string                `json:"watch_msg_key,omitempty"`
	WatchReplyKind     string                `json:"watch_reply_kind,omitempty"`
	WatchOriginRootID  string                `json:"watch_origin_root_id,omitempty"`
	WatchOriginTopic   string                `json:"watch_origin_topic,omitempty"`
	WatchOriginAt      time.Time             `json:"watch_origin_at,omitzero"`
	WatchDeliveryGroup string                `json:"watch_delivery_group,omitempty"`
	WatchLarkRequest   *larkRequest          `json:"watch_lark_request,omitempty"`
	// ReminderEntry is the chat message whose draft this sends (draft_send.go).
	ReminderEntry     string                `json:"reminder_entry,omitempty"`
	WatchBotDedicated bool                  `json:"watch_bot_dedicated,omitempty"`
	// Feedback stripped from a lark-bot reply, kept with the send so it is
	// forwarded to chat:main only after the group reply is actually delivered.
	Feedback          []duomuFeedback `json:"feedback,omitempty"`
	MalformedFeedback []string        `json:"malformed_feedback,omitempty"`
	AttemptAt time.Time `json:"attempt_at,omitzero"`
	// Seen: you sent it yourself, with its recipient and all of it in view.
	Seen    bool   `json:"seen,omitempty"`
	NoBadge string `json:"no_badge,omitempty"` // why it went out without the badge while 角标发送 was on
}

func (o *OutboxItem) isWatchAutoReply() bool {
	return o != nil && o.WatchRuleID != "" && o.WatchReplyKind == watchReplyKindAuto
}

// OutFile is a picture or file a send carries, kept on the hub's disk.
type OutFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	// Link: too big to go through the extension, it goes as this download
	// link (ext_links.go) instead.
	Link string `json:"link,omitempty"`
}

const outPending = "pending"

// putOutIf saves o only while the stored send is still in one of the
// states given: an answer that came late never undoes a newer one.
func (st *extStore) putOutIf(o *OutboxItem, from ...string) error {
	_, err := st.putOutIfChanged(o, from...)
	return err
}

func (st *extStore) putOutIfChanged(o *OutboxItem, from ...string) (bool, error) {
	tx, err := st.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := putOutIfChangedExec(tx, o, from...)
	if err != nil || !changed {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func putOutIfChangedExec(w inboxWriter, o *OutboxItem, from ...string) (bool, error) {
	b, err := json.Marshal(o)
	if err != nil {
		log.Printf("ext: save send: %v", err)
		return false, err
	}
	res, err := w.Exec(`UPDATE ext_outbox SET state = ?, data = ? WHERE ref = ? AND state IN (?`+strings.Repeat(",?", len(from)-1)+`)`,
		append([]any{o.State, string(b), o.Ref}, toAny(from)...)...)
	if err != nil {
		log.Printf("ext: save send: %v", err)
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		log.Printf("ext: save send rows: %v", err)
		return false, err
	}
	if n > 0 {
		if err := recordTriggerAnswerExec(w, o); err != nil {
			log.Printf("ext: record trigger answer: %v", err)
			return false, err
		}
		if err := enqueueProgressRecallsExec(w, o); err != nil {
			log.Printf("ext: enqueue progress recalls: %v", err)
			return false, err
		}
	}
	return n > 0, nil
}

func putOutIfChangedTx(tx *sql.Tx, o *OutboxItem, from ...string) (bool, error) {
	return putOutIfChangedExec(tx, o, from...)
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func (st *extStore) putOut(o *OutboxItem) error { return putOut(st.db, o) }

type progressRecallTodo struct {
	Conv      string
	MsgID     string
	Ref       string
	TriggerID string
	State     string // recall | verify | exhausted
	Checks    int
}

type progressReceiptTodo struct {
	Ref       string
	Conv      string
	TriggerID string
}

const (
	progressRecallStateRecall    = "recall"
	progressRecallStateVerify    = "verify"
	progressRecallStateExhausted = "exhausted"
	progressRecallVerifyMax      = 5

	autoProgressPartialIndexWhere = `json_extract(data, '$.auto_progress') = 1 AND json_extract(data, '$.kind') = 'progress' AND COALESCE(json_extract(data, '$.trigger'), '') != ''`
	autoProgressLookupWhere       = `conv = ? AND json_extract(data, '$.trigger') = ? AND ` + autoProgressPartialIndexWhere
	sentAutoProgressLookupWhere   = autoProgressLookupWhere + ` AND state = ? AND COALESCE(json_extract(data, '$.message_id'), '') != '' AND COALESCE(json_extract(data, '$.progress_recalled'), 0) = 0`
)

func isOutboxTerminalState(state string) bool {
	switch state {
	case extproto.DeliverySent, extproto.DeliveryFailed, extproto.DeliveryExpired, extproto.DeliveryUncertain:
		return true
	default:
		return false
	}
}

func enqueueProgressRecallsExec(w inboxWriter, o *OutboxItem) error {
	if o == nil || !strings.HasPrefix(o.Conv, larkxID+":") {
		return nil
	}
	nowUnix := time.Now().Unix()
	if (o.AutoProgress || o.LegacyDupProgress) && o.Kind == extproto.KindProgress && o.State == extproto.DeliveryExpired && o.MessageID == "" && o.Ref != "" {
		if err := enqueueProgressReceiptExec(w, o, nowUnix); err != nil {
			return err
		}
	}
	if o.Trigger == "" {
		return nil
	}
	if (o.Kind == extproto.KindAnswer || o.Kind == extproto.KindResult) && isOutboxTerminalState(o.State) {
		_, err := w.Exec(`
			INSERT OR IGNORE INTO ext_progress_recalls(conv, msg_id, ref, trigger_id, created_at, state, checks)
			SELECT conv, json_extract(data, '$.message_id'), ref, json_extract(data, '$.trigger'), ?, ?, 0
			FROM ext_outbox
			WHERE `+sentAutoProgressLookupWhere,
			nowUnix, progressRecallStateRecall, o.Conv, o.Trigger, extproto.DeliverySent,
		)
		return err
	}
	if o.AutoProgress && o.Kind == extproto.KindProgress && o.State == extproto.DeliverySent && o.MessageID != "" {
		_, err := w.Exec(`
			INSERT OR IGNORE INTO ext_progress_recalls(conv, msg_id, ref, trigger_id, created_at, state, checks)
			SELECT ?, ?, ?, ?, ?, ?, 0
			WHERE EXISTS (
				SELECT 1 FROM ext_trigger_answers
				WHERE conv = ? AND trigger_id = ?
				UNION ALL
				SELECT 1 FROM ext_outbox
				WHERE conv = ?
				  AND state IN (?, ?, ?, ?)
				  AND json_extract(data, '$.trigger') = ?
				  AND json_extract(data, '$.kind') IN (?, ?)
			)`,
			o.Conv, o.MessageID, o.Ref, o.Trigger, nowUnix, progressRecallStateRecall,
			o.Conv, o.Trigger,
			o.Conv, extproto.DeliverySent, extproto.DeliveryFailed, extproto.DeliveryExpired, extproto.DeliveryUncertain,
			o.Trigger, extproto.KindAnswer, extproto.KindResult,
		)
		return err
	}
	return nil
}

func (st *extStore) enqueueProgressRecall(conv, msgID, ref, triggerID string, at time.Time) {
	if st == nil || conv == "" || msgID == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := st.db.Exec(
		`INSERT OR IGNORE INTO ext_progress_recalls(conv, msg_id, ref, trigger_id, created_at, state, checks) VALUES(?,?,?,?,?,?,0)`,
		conv, msgID, ref, triggerID, at.Unix(), progressRecallStateRecall,
	); err != nil {
		log.Printf("ext: enqueue progress recall %s/%s: %v", conv, msgID, err)
	}
}

func (st *extStore) progressRecallTodo(conv, msgID string) (*progressRecallTodo, error) {
	var t progressRecallTodo
	err := st.db.QueryRow(
		`SELECT conv, msg_id, ref, trigger_id, state, checks FROM ext_progress_recalls WHERE conv = ? AND msg_id = ?`,
		conv, msgID,
	).Scan(&t.Conv, &t.MsgID, &t.Ref, &t.TriggerID, &t.State, &t.Checks)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}

// beginProgressRecall records the verify-only state before the write RPC can leave the hub.
func (st *extStore) beginProgressRecall(conv, msgID string) (bool, error) {
	res, err := st.db.Exec(`UPDATE ext_progress_recalls SET state = ? WHERE conv = ? AND msg_id = ? AND state = ?`,
		progressRecallStateVerify, conv, msgID, progressRecallStateRecall)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// requeueUnstartedProgressRecall is safe only after a definite pre-write refusal.
func (st *extStore) requeueUnstartedProgressRecall(conv, msgID string) error {
	_, err := st.db.Exec(`UPDATE ext_progress_recalls SET state = ? WHERE conv = ? AND msg_id = ? AND state = ? AND checks = 0`,
		progressRecallStateRecall, conv, msgID, progressRecallStateVerify)
	return err
}

// beginProgressRecallCheck charges each read-only RPC, even if it fails or the hub exits.
// The exhausted row keeps later enqueue attempts from starting another write.
func (st *extStore) beginProgressRecallCheck(conv, msgID string) (bool, error) {
	res, err := st.db.Exec(`UPDATE ext_progress_recalls SET checks = checks + 1,
		state = CASE WHEN checks + 1 >= ? THEN ? ELSE state END
		WHERE conv = ? AND msg_id = ? AND state = ? AND checks < ?`,
		progressRecallVerifyMax, progressRecallStateExhausted, conv, msgID, progressRecallStateVerify, progressRecallVerifyMax)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (st *extStore) hasProgressRecall(conv, msgID string) bool {
	if st == nil || conv == "" || msgID == "" {
		return false
	}
	var hit int
	err := st.db.QueryRow(`SELECT 1 FROM ext_progress_recalls WHERE conv = ? AND msg_id = ? LIMIT 1`, conv, msgID).Scan(&hit)
	return err == nil
}

func (st *extStore) hasTerminalFinalReply(conv, trigger string) bool {
	if st == nil || conv == "" || trigger == "" {
		return false
	}
	var hit int
	err := st.db.QueryRow(`
		SELECT 1 FROM ext_trigger_answers
		WHERE conv = ? AND trigger_id = ?
		UNION ALL
		SELECT 1 FROM ext_outbox
		WHERE conv = ?
		  AND state IN (?, ?, ?, ?)
		  AND json_extract(data, '$.trigger') = ?
		  AND json_extract(data, '$.kind') IN (?, ?)
		LIMIT 1`,
		conv, trigger,
		conv, extproto.DeliverySent, extproto.DeliveryFailed, extproto.DeliveryExpired, extproto.DeliveryUncertain,
		trigger, extproto.KindAnswer, extproto.KindResult,
	).Scan(&hit)
	return err == nil
}

func (st *extStore) pendingProgressRecalls() []progressRecallTodo {
	if st == nil {
		return nil
	}
	rows, err := st.db.Query(`SELECT conv, msg_id, ref, trigger_id, state, checks FROM ext_progress_recalls WHERE state != ? ORDER BY created_at, conv, msg_id`, progressRecallStateExhausted)
	if err != nil {
		log.Printf("ext: list progress recalls: %v", err)
		return nil
	}
	defer rows.Close()
	var out []progressRecallTodo
	for rows.Next() {
		var t progressRecallTodo
		if rows.Scan(&t.Conv, &t.MsgID, &t.Ref, &t.TriggerID, &t.State, &t.Checks) == nil {
			out = append(out, t)
		}
	}
	return out
}

func (st *extStore) pendingProgressRecallsForTrigger(conv, trigger string) []progressRecallTodo {
	if st == nil || conv == "" || trigger == "" {
		return nil
	}
	rows, err := st.db.Query(`SELECT conv, msg_id, ref, trigger_id, state, checks FROM ext_progress_recalls WHERE conv = ? AND trigger_id = ? AND state != ? ORDER BY created_at, msg_id`, conv, trigger, progressRecallStateExhausted)
	if err != nil {
		log.Printf("ext: list progress recalls for trigger: %v", err)
		return nil
	}
	defer rows.Close()
	var out []progressRecallTodo
	for rows.Next() {
		var t progressRecallTodo
		if rows.Scan(&t.Conv, &t.MsgID, &t.Ref, &t.TriggerID, &t.State, &t.Checks) == nil {
			out = append(out, t)
		}
	}
	return out
}

func (st *extStore) completeProgressRecall(conv, msgID, ref string) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE ext_outbox SET data = json_set(data, '$.progress_recalled', json('true')) WHERE ref = ?`, ref)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		if _, err := tx.Exec(`DELETE FROM ext_progress_recalls WHERE conv = ? AND msg_id = ?`, conv, msgID); err != nil {
			return err
		}
	} else if _, err := tx.Exec(`UPDATE ext_progress_recalls SET state = ? WHERE conv = ? AND msg_id = ?`,
		progressRecallStateExhausted, conv, msgID); err != nil {
		return err
	}
	return tx.Commit()
}

func (st *extStore) trimProgressRecalls(before time.Time) {
	if st == nil {
		return
	}
	// Keep attempted recalls until their outbox history has been trimmed.
	if _, err := st.db.Exec(`DELETE FROM ext_progress_recalls WHERE created_at < ?
		AND (state = ? OR (created_at < ? AND NOT EXISTS (
			SELECT 1 FROM ext_outbox WHERE ref = ext_progress_recalls.ref
		)))`, before.Unix(), progressRecallStateRecall,
		before.Add(outboxGiveUp-outboxKeep).Unix()); err != nil {
		log.Printf("ext: trim progress recalls: %v", err)
	}
}

func enqueueProgressReceiptExec(w inboxWriter, o *OutboxItem, at int64) error {
	_, err := w.Exec(`INSERT OR IGNORE INTO ext_progress_receipts(ref, conv, trigger_id, created_at) VALUES(?,?,?,?)`,
		o.Ref, o.Conv, o.Trigger, at)
	return err
}

func (st *extStore) pendingProgressReceipts() []progressReceiptTodo {
	if st == nil {
		return nil
	}
	rows, err := st.db.Query(`SELECT ref, conv, trigger_id FROM ext_progress_receipts ORDER BY created_at, ref`)
	if err != nil {
		log.Printf("ext: list progress receipts: %v", err)
		return nil
	}
	defer rows.Close()
	var out []progressReceiptTodo
	for rows.Next() {
		var t progressReceiptTodo
		if rows.Scan(&t.Ref, &t.Conv, &t.TriggerID) == nil {
			out = append(out, t)
		}
	}
	return out
}

func (st *extStore) deleteProgressReceipt(ref string) {
	if st == nil || ref == "" {
		return
	}
	if _, err := st.db.Exec(`DELETE FROM ext_progress_receipts WHERE ref = ?`, ref); err != nil {
		log.Printf("ext: delete progress receipt %s: %v", ref, err)
	}
}

func (st *extStore) trimProgressReceipts(before time.Time) {
	if st == nil {
		return
	}
	if _, err := st.db.Exec(`DELETE FROM ext_progress_receipts WHERE created_at < ?`, before.Unix()); err != nil {
		log.Printf("ext: trim progress receipts: %v", err)
	}
}

// resolveProgressReceiptSent records a recovered message ID for a previously
// migrated or expired progress ref, atomically enqueuing a durable recall todo
// and removing the receipt check row.
func (st *extStore) resolveProgressReceiptSent(ref, msgID string, at time.Time) (*OutboxItem, bool, error) {
	if st == nil || ref == "" || msgID == "" {
		return nil, false, nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	tx, err := st.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRow(`SELECT data FROM ext_outbox WHERE ref = ?`, ref).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if _, derr := tx.Exec(`DELETE FROM ext_progress_receipts WHERE ref = ?`, ref); derr != nil {
			return nil, false, derr
		}
		return nil, false, tx.Commit()
	}
	if err != nil {
		return nil, false, err
	}
	var o OutboxItem
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return nil, false, err
	}
	o.State = extproto.DeliverySent
	o.MessageID = msgID
	o.Reason = ""
	if o.DoneAt.IsZero() {
		o.DoneAt = at
	}
	b, err := json.Marshal(&o)
	if err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(`UPDATE ext_outbox SET state = ?, data = ? WHERE ref = ?`, o.State, string(b), o.Ref); err != nil {
		return nil, false, err
	}
	queued := false
	if strings.HasPrefix(o.Conv, larkxID+":") && !o.ProgressRecalled {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO ext_progress_recalls(conv, msg_id, ref, trigger_id, created_at, state, checks) VALUES(?,?,?,?,?,?,0)`,
			o.Conv, msgID, o.Ref, o.Trigger, at.Unix(), progressRecallStateRecall,
		); err != nil {
			return nil, false, err
		}
		queued = true
	}
	if _, err := tx.Exec(`DELETE FROM ext_progress_receipts WHERE ref = ?`, ref); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &o, queued, nil
}

func (st *extStore) resolveProgressReceiptUncertain(ref, reason string, at time.Time) error {
	if st == nil || ref == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	err = tx.QueryRow(`SELECT data FROM ext_outbox WHERE ref = ?`, ref).Scan(&raw)
	if err == nil {
		var o OutboxItem
		if json.Unmarshal([]byte(raw), &o) == nil && o.State != extproto.DeliverySent {
			o.State = extproto.DeliveryUncertain
			if reason != "" {
				o.Reason = reason
			}
			if o.DoneAt.IsZero() {
				o.DoneAt = at
			}
			if b, merr := json.Marshal(&o); merr == nil {
				if _, uerr := tx.Exec(`UPDATE ext_outbox SET state = ?, data = ? WHERE ref = ?`, o.State, string(b), o.Ref); uerr != nil {
					return uerr
				}
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM ext_progress_receipts WHERE ref = ?`, ref); err != nil {
		return err
	}
	return tx.Commit()
}

// stopPendingProgress atomically stops replay and hands the ref to receipt recovery.
func (st *extStore) stopPendingProgress(o *OutboxItem) error {
	tx, err := st.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	changed, err := putOutIfChangedTx(tx, o, outPending)
	if err != nil || !changed {
		return err
	}
	if err := enqueueProgressReceiptExec(tx, o, o.DoneAt.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateExtOutboxAutoProgress upgrades ext_progress_recalls columns and
// deduplicates any legacy (conv, trigger) automatic progress rows inside a
// transaction before creating the partial unique index. Demoted pending or
// deferred duplicates are stopped from re-sending while preserving history and
// queued into ext_progress_receipts for read-only receipt verification; extra
// delivered duplicates are queued directly into ext_progress_recalls.
func migrateExtOutboxAutoProgress(db *sql.DB) error {
	if err := migrateExtProgressRecallColumns(db); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type dupKey struct{ conv, trigger string }
	rows, err := tx.Query(`
		SELECT conv, json_extract(data, '$.trigger')
		FROM ext_outbox
		WHERE ` + autoProgressPartialIndexWhere + `
		GROUP BY conv, json_extract(data, '$.trigger')
		HAVING COUNT(*) > 1`)
	if err != nil {
		return err
	}
	var keys []dupKey
	for rows.Next() {
		var k dupKey
		if err := rows.Scan(&k.conv, &k.trigger); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	now := time.Now()
	nowUnix := now.Unix()
	for _, k := range keys {
		r, err := tx.Query(`
			SELECT ref, data FROM ext_outbox
			WHERE `+autoProgressLookupWhere+`
			ORDER BY
				CASE
					WHEN state = ? AND COALESCE(json_extract(data, '$.message_id'), '') != '' AND COALESCE(json_extract(data, '$.progress_recalled'), 0) = 0 THEN 0
					WHEN state = ? AND COALESCE(json_extract(data, '$.message_id'), '') != '' THEN 1
					WHEN state IN (?, ?) THEN 2
					ELSE 3
				END,
				at ASC,
				ref ASC`,
			k.conv, k.trigger,
			extproto.DeliverySent, extproto.DeliverySent, outPending, extproto.DeliveryDeferred,
		)
		if err != nil {
			return err
		}
		type dupRow struct {
			ref  string
			item OutboxItem
		}
		var group []dupRow
		for r.Next() {
			var ref, raw string
			if err := r.Scan(&ref, &raw); err != nil {
				r.Close()
				return err
			}
			var o OutboxItem
			if err := json.Unmarshal([]byte(raw), &o); err != nil {
				r.Close()
				return err
			}
			group = append(group, dupRow{ref: ref, item: o})
		}
		if err := r.Err(); err != nil {
			r.Close()
			return err
		}
		r.Close()

		// Keep index 0 as the sole auto_progress key; demote duplicates while
		// preserving history, preventing pending/deferred rows from ever being
		// resent, and queueing possible on-wire refs for read-only receipt check.
		for i := 1; i < len(group); i++ {
			dup := group[i].item
			origState := dup.State
			dup.AutoProgress = false
			dup.LegacyDupProgress = true
			if origState == outPending || origState == extproto.DeliveryDeferred {
				dup.State = extproto.DeliveryFailed
				dup.Reason = "旧版本重复进度占位，已停发"
				if dup.DoneAt.IsZero() {
					dup.DoneAt = now
				}
			}
			b, err := json.Marshal(&dup)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE ext_outbox SET state = ?, data = ? WHERE ref = ?`, dup.State, string(b), group[i].ref); err != nil {
				return err
			}
			if strings.HasPrefix(dup.Conv, larkxID+":") && dup.State == extproto.DeliverySent && dup.MessageID != "" && !dup.ProgressRecalled {
				if _, err := tx.Exec(
					`INSERT OR IGNORE INTO ext_progress_recalls(conv, msg_id, ref, trigger_id, created_at, state, checks) VALUES(?,?,?,?,?,?,0)`,
					dup.Conv, dup.MessageID, dup.Ref, dup.Trigger, nowUnix, progressRecallStateRecall,
				); err != nil {
					return err
				}
			} else if strings.HasPrefix(dup.Conv, larkxID+":") && dup.MessageID == "" && (origState == outPending || origState == extproto.DeliveryDeferred || origState == extproto.DeliveryUncertain) {
				if _, err := tx.Exec(
					`INSERT OR IGNORE INTO ext_progress_receipts(ref, conv, trigger_id, created_at) VALUES(?,?,?,?)`,
					dup.Ref, dup.Conv, dup.Trigger, nowUnix,
				); err != nil {
					return err
				}
			}
		}
	}

	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ext_outbox_auto_progress ON ext_outbox(conv, json_extract(data, '$.trigger')) WHERE ` + autoProgressPartialIndexWhere); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateExtProgressRecallColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(ext_progress_recalls)`)
	if err != nil {
		return err
	}
	hasState, hasChecks := false, false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		switch name {
		case "state":
			hasState = true
		case "checks":
			hasChecks = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !hasState {
		if _, err := db.Exec(`ALTER TABLE ext_progress_recalls ADD COLUMN state TEXT NOT NULL DEFAULT 'recall'`); err != nil {
			return err
		}
	}
	if !hasChecks {
		if _, err := db.Exec(`ALTER TABLE ext_progress_recalls ADD COLUMN checks INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func (st *extStore) autoProgressOut(conv, trigger string) *OutboxItem {
	if st == nil || conv == "" || trigger == "" {
		return nil
	}
	o, err := progressOutExec(st.db, conv, trigger, autoProgressLookupWhere)
	if err != nil {
		log.Printf("ext: read auto progress outbox: %v", err)
		return nil
	}
	return o
}

func progressOutExec(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, conv, trigger, where string) (*OutboxItem, error) {
	if conv == "" || trigger == "" {
		return nil, nil
	}
	var raw string
	err := q.QueryRow(`
		SELECT data FROM ext_outbox
		WHERE `+where+`
		LIMIT 1`,
		conv, trigger,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var o OutboxItem
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return nil, err
	}
	return &o, nil
}

func (st *extStore) sentAutoProgressOuts(conv, trigger string) []*OutboxItem {
	if st == nil || conv == "" || trigger == "" {
		return nil
	}
	return st.outs(sentAutoProgressLookupWhere, conv, trigger, extproto.DeliverySent)
}

func (st *extStore) markAutoProgressRecalled(ref string) {
	if st == nil || ref == "" {
		return
	}
	o := st.out(ref)
	if o == nil || o.ProgressRecalled {
		return
	}
	o.ProgressRecalled = true
	b, err := json.Marshal(o)
	if err != nil {
		log.Printf("ext: marshal recalled progress %s: %v", ref, err)
		return
	}
	if _, err := st.db.Exec(`UPDATE ext_outbox SET data = ? WHERE ref = ?`, string(b), ref); err != nil {
		log.Printf("ext: mark recalled progress %s: %v", ref, err)
	}
}

type outboxCommitError struct{ err error }

func (e outboxCommitError) Error() string { return e.err.Error() }
func (e outboxCommitError) Unwrap() error { return e.err }

var errDuplicateTriggerReply = errors.New("该请求已发出或正在发送答复，无法重复发送")

// answers is the event this send answers; each gets one answer.
func (o *OutboxItem) answers() string { return orStr(o.Report, o.Trigger) }

const outboxAnswersSQL = `COALESCE(json_extract(data, '$.report'), json_extract(data, '$.trigger'))`

func recordTriggerAnswerExec(w inboxWriter, o *OutboxItem) error {
	if o == nil || o.Kind != extproto.KindAnswer || o.Conv == "" || o.Trigger == "" {
		return nil
	}
	if o.State != extproto.DeliverySent && o.State != extproto.DeliveryUncertain {
		return nil
	}
	at := o.DoneAt
	if at.IsZero() {
		at = o.At
	}
	if at.IsZero() {
		at = time.Now()
	}
	_, err := w.Exec(`INSERT INTO ext_trigger_answers(conv, trigger_id, ref, state, at)
		VALUES(?,?,?,?,?)
		ON CONFLICT(conv, trigger_id) DO UPDATE SET ref=excluded.ref, state=excluded.state, at=excluded.at`,
		o.Conv, o.answers(), o.Ref, o.State, at.Unix())
	return err
}

func hasActiveTriggerAnswerExec(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, conv, triggerID string) (bool, error) {
	if conv == "" || triggerID == "" {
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

func (sp *Super) needsTriggerAnswerDedupLocked(o *OutboxItem) bool {
	if sp == nil || o == nil || o.Trigger == "" || o.Kind != extproto.KindAnswer || o.WatchRuleID != "" {
		return false
	}
	t, err := sp.deliveryTriggerLocked(o.Trigger)
	if err != nil || t == nil {
		return false
	}
	if !t.ConvCapacitySince.IsZero() || t.ConvFallbackTried || len(t.ConvTriedChannels) > 0 || t.ConvRetried || t.ConvManualChannel || t.ConvSameChannelRetries > 0 || t.ConvChannel != nil {
		return true
	}
	if t.WatchRuleID != "" || t.WatchOriginSource != "" {
		return false
	}
	if t.WaitForConvWorker && sp.s != nil && sp.s.ext != nil {
		if c, ok := sp.s.ext.store.conv(o.Conv); ok && c.Handler == handlerAgent {
			return true
		}
	}
	return false
}

func (sp *Super) putProgressOnceLocked(o *OutboxItem) (*OutboxItem, bool, error) {
	tx, err := sp.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	where := autoProgressLookupWhere
	if o.NoAnswer || o.CapacityRequest {
		// An ordinary progress update can precede a missing answer. Only a
		// final reply or a previous failure notice suppresses this send.
		answered, err := hasActiveTriggerAnswerExec(tx, o.Conv, o.Trigger)
		if err != nil {
			return nil, false, err
		}
		if answered {
			return nil, true, nil
		}
		where = `conv = ? AND json_extract(data, '$.trigger') = ? AND json_extract(data, '$.no_answer') = 1`
		if !o.NoAnswer {
			// Never publish a waiting notice after a terminal notice.
			where = `conv = ? AND json_extract(data, '$.trigger') = ? AND (json_extract(data, '$.capacity_request') = 1 OR json_extract(data, '$.no_answer') = 1)`
		}
	}
	existing, err := progressOutExec(tx, o.Conv, o.Trigger, where)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		// A later attempt also failed while offline. Keep the original ref
		// and delivery history, but revalidate it against the latest attempt.
		if existing.State == outPending && existing.QuotaAttempt != nil && o.QuotaAttempt != nil && *existing.QuotaAttempt < *o.QuotaAttempt {
			existing.QuotaAttempt = o.QuotaAttempt
			if err := putOut(tx, existing); err != nil {
				return nil, false, err
			}
			if err := tx.Commit(); err != nil {
				return nil, false, err
			}
		}
		return existing, true, nil
	}
	if err := putOut(tx, o); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return o, false, nil
}

// Recheck the anchor under the scheduler lock before publishing a send.
func (h *extHost) saveThreadReply(o *OutboxItem, thread string, anchored bool) error {
	_, _, err := h.saveThreadReplyOrReuse(o, thread, anchored)
	return err
}

func (h *extHost) saveThreadReplyOrReuse(o *OutboxItem, thread string, anchored bool) (*OutboxItem, bool, error) {
	needProgressDedup := (o.AutoProgress || o.NoAnswer || o.CapacityRequest) && o.Kind == extproto.KindProgress && o.Trigger != ""
	needTriggerDedup := o.WatchRuleID == "" && o.Trigger != "" && o.Kind == extproto.KindAnswer
	if !anchored && o.WatchRuleID == "" && !needTriggerDedup && !needProgressDedup {
		return o, false, h.store.putOut(o)
	}
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	if anchored {
		t, err := h.sp.deliveryTriggerLocked(o.Trigger)
		if err != nil {
			return nil, false, err
		}
		if t == nil || t.effectiveExtThread() != thread {
			return nil, false, fmt.Errorf("request %s is outside this conversation", o.Trigger)
		}
		if ok, err := h.checkCapacitySendLocked(o, t); err != nil || !ok {
			return nil, true, err
		}
	}
	if needProgressDedup {
		return h.sp.putProgressOnceLocked(o)
	}
	if err := h.sp.putWatchReplyOutLocked(o); err != nil {
		return nil, false, err
	}
	return o, false, nil
}

// saveThreadReplyWithWake commits the outbox row and optional wake-on timer in
// a single SQLite transaction before publishing the timer or starting async send.
func (h *extHost) saveThreadReplyWithWake(o *OutboxItem, thread string, anchored bool, wakePlan *replyWakePlan, wakeOwner string) (*OutboxItem, bool, *Timer, error) {
	if wakePlan == nil {
		saved, reused, err := h.saveThreadReplyOrReuse(o, thread, anchored)
		return saved, reused, nil, err
	}
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if anchored {
		t, err := sp.deliveryTriggerLocked(o.Trigger)
		if err != nil {
			return nil, false, nil, err
		}
		if t == nil || t.effectiveExtThread() != thread {
			return nil, false, nil, fmt.Errorf("request %s is outside this conversation", o.Trigger)
		}
		if _, err := h.checkCapacitySendLocked(o, t); err != nil {
			return nil, false, nil, err
		}
	}
	batch, err := sp.watchReplyBatchLocked(o)
	if err != nil {
		return nil, false, nil, err
	}
	now := sp.now()
	prevSeq := sp.st.Seq
	wo := wakePlan.wakeOn.clone()
	owner := wakeOwner
	if owner == "" {
		owner = "reply"
	}
	tm := &Timer{
		ID:        sp.st.nextID("m"),
		Spec:      wakePlan.spec,
		Thread:    wakePlan.thread,
		Target:    wakePlan.target,
		Text:      wakePlan.text,
		NextRun:   wakePlan.next,
		Enabled:   true,
		Owner:     owner,
		Timezone:  wakePlan.zoneID,
		CreatedAt: now,
		WakeOn:    &wo,
		wakeOnRe:  wakePlan.wakeOnRe,

		LarkRequestTrigger: wakePlan.larkRequest,
	}
	tx, err := sp.db.Begin()
	if err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, outboxCommitError{err}
	}
	defer tx.Rollback()
	if err := sp.checkWatchReplyTx(tx, o, batch); err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, commitWatchReplyRefusal(tx, err)
	}
	if sp.needsTriggerAnswerDedupLocked(o) {
		if dup, err := hasActiveTriggerAnswerExec(tx, o.Conv, o.answers()); err != nil {
			sp.st.Seq = prevSeq
			return nil, false, nil, outboxCommitError{err}
		} else if dup {
			sp.st.Seq = prevSeq
			return nil, false, nil, errDuplicateTriggerReply
		}
	}
	if err := putOut(tx, o); err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, outboxCommitError{err}
	}
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, outboxCommitError{err}
	}
	if err := writeTimerRow(tx, tm); err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, outboxCommitError{err}
	}
	if err := tx.Commit(); err != nil {
		sp.st.Seq = prevSeq
		return nil, false, nil, outboxCommitError{err}
	}
	sp.st.Timers = append(sp.st.Timers, tm)
	sp.changed()
	out := *tm
	outWO := tm.WakeOn.clone()
	out.WakeOn = &outWO
	return o, false, &out, nil
}

func putOut(w inboxWriter, o *OutboxItem) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if _, err := w.Exec(`INSERT INTO ext_outbox(ref,conv,at,state,data) VALUES(?,?,?,?,?)
		ON CONFLICT(ref) DO UPDATE SET state=excluded.state, data=excluded.data`, o.Ref, o.Conv, o.At.Unix(), o.State, string(b)); err != nil {
		return err
	}
	return recordTriggerAnswerExec(w, o)
}

func (st *extStore) out(ref string) *OutboxItem {
	o, err := st.readOut(ref)
	if err != nil {
		log.Printf("ext: read send: %v", err)
	}
	return o
}

func (st *extStore) readOut(ref string) (*OutboxItem, error) {
	var o *OutboxItem
	err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE ref = ?`, func(x *OutboxItem) { o = x }, ref)
	return o, err
}

// outs lists matching sends, oldest first. Callers supply a fixed SQL condition.
func (st *extStore) outs(condition string, args ...any) []*OutboxItem {
	var out []*OutboxItem
	if err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE `+condition+` ORDER BY at`,
		func(o *OutboxItem) { out = append(out, o) }, args...); err != nil {
		log.Printf("ext: read sends: %v", err)
	}
	return out
}

// pendingOutsFor selects one extension's pending sends by its literal prefix.
func (st *extStore) pendingOutsFor(ext string) []*OutboxItem {
	if ext == larkxID {
		return st.outs(`state = ? AND (instr(conv, ?) = 1 OR json_type(data, '$.personal') = 'object')`, outPending, ext+":")
	}
	if ext == larkBotID {
		return st.outs(`state = ? AND instr(conv, ?) = 1 AND json_type(data, '$.personal') IS NULL`, outPending, ext+":")
	}
	return st.outs(`state = ? AND instr(conv, ?) = 1`, outPending, ext+":")
}

// recentOuts is conv's sends since a time.
func (st *extStore) recentOuts(conv string, since time.Time) ([]*OutboxItem, error) {
	var out []*OutboxItem
	err := loadRows(st.db, `SELECT data FROM ext_outbox WHERE conv = ? AND at >= ? ORDER BY at`, func(o *OutboxItem) { out = append(out, o) }, conv, since.Unix())
	return out, err
}

// inboxLastOuts uses one indexed lookup per open conversation inside one
// statement. json_each keeps a large inbox within SQLite's parameter limit.
func (st *extStore) inboxLastOuts(ctx context.Context, ids []string) (map[string]*OutboxItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := st.db.QueryContext(ctx, `
		SELECT id.value, o.data
		FROM json_each(?) AS id
		CROSS JOIN ext_outbox o ON o.rowid = (
			SELECT rowid FROM ext_outbox
			WHERE conv = id.value ORDER BY at DESC LIMIT 1
		)`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*OutboxItem)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var item OutboxItem
		if err := json.Unmarshal(raw, &item); err != nil {
			log.Printf("ext: decode latest send for inbox: %v", err)
			continue
		}
		out[id] = &item
	}
	return out, rows.Err()
}

// waitingConvs are the conversations with a send not yet out.
func (st *extStore) waitingConvs(states ...string) []string {
	rows, err := st.db.Query(`SELECT DISTINCT conv FROM ext_outbox WHERE state IN (?`+strings.Repeat(",?", len(states)-1)+`)`, toAny(states)...)
	if err != nil {
		log.Printf("ext: read sends: %v", err)
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if rows.Scan(&c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// expireStale ends sends pending for too long (the extension stayed off).
func (st *extStore) expireStale(before time.Time) []*OutboxItem {
	// The indexed time is in seconds. Check the full timestamp at the cutoff.
	var expired []*OutboxItem
	for _, o := range st.outs(`state = ? AND at <= ?`, outPending, before.Unix()) {
		if o.At.Before(before) {
			o.State, o.Reason, o.DoneAt = extproto.DeliveryExpired, "扩展一直没有运行，没有发出", time.Now()
			if changed, err := st.putOutIfChanged(o, outPending); err == nil && changed {
				expired = append(expired, o)
			}
		}
	}
	return expired
}

// expireWatchDeferred ends watch rule replies an extension deferred and has
// not settled, so they stop holding the rule's reply quota. The extension may
// still deliver one later; delivered then counts it as sent, so the hit
// ledger is left as is here.
func (st *extStore) expireWatchDeferred(before time.Time) {
	for _, o := range st.outs(`state = ? AND at <= ? AND json_extract(data, '$.watch_rule_id') IS NOT NULL`,
		extproto.DeliveryDeferred, before.Unix()) {
		if o.At.Before(before) {
			o.State, o.Reason, o.DoneAt = extproto.DeliveryExpired, "扩展迟迟没有发出，已放弃等待", time.Now()
			st.putOutIf(o, extproto.DeliveryDeferred)
		}
	}
}

// trimOutbox drops sends kept past outboxKeep. Watch rule replies are the
// reply quota's ledger, so they age from when they finished and stay while
// still pending or deferred: dropping one early would let a late delivery
// exceed the quota. Keep deferred turn answers so their receipts can settle
// the original ref and record the result in the trigger-answer ledger.
func (st *extStore) trimOutbox(now time.Time) {
	before := now.Add(-outboxKeep)
	const old = `state != ? AND at %[1]s ? AND (json_extract(data, '$.watch_rule_id') IS NULL
		OR (state != ? AND COALESCE(unixepoch(data->>'done_at'), at) %[1]s ?))
		AND NOT (state = ? AND COALESCE(json_extract(data, '$.kind'), '') = ?
			AND COALESCE(json_extract(data, '$.trigger'), '') != '')`
	args := []any{outPending, before.Unix(), extproto.DeliveryDeferred, before.Unix(), extproto.DeliveryDeferred, extproto.KindAnswer}
	// Attachment cleanup uses the full time, while row deletion uses seconds.
	for _, o := range st.outs(fmt.Sprintf(old, "<="), args...) {
		if o.At.Before(before) && (o.WatchRuleID == "" || o.DoneAt.Before(before)) {
			dropOutboxFiles(o.Files)
		}
	}
	// Preserve permanent trigger-answer dedup records before trimming aged
	// outbox rows so old triggers can never be replayed after 7 days.
	tx, err := st.db.Begin()
	if err != nil {
		log.Printf("ext: begin outbox trim: %v", err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO ext_trigger_answers(conv, trigger_id, ref, state, at)
		SELECT conv, `+outboxAnswersSQL+`, ref, state, at
		FROM ext_outbox
		WHERE `+fmt.Sprintf(old, "<")+`
		  AND state IN (?, ?)
		  AND json_extract(data, '$.kind') = ?
		  AND COALESCE(json_extract(data, '$.trigger'), '') != ''`,
		append(append([]any{}, args...), extproto.DeliverySent, extproto.DeliveryUncertain, extproto.KindAnswer)...); err != nil {
		log.Printf("ext: archive trigger answers before trim: %v", err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM ext_outbox WHERE `+fmt.Sprintf(old, "<"), args...); err != nil {
		log.Printf("ext: trim outbox: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("ext: commit outbox trim: %v", err)
	}
}

func dropOutboxFiles(files []OutFile) {
	for _, file := range files {
		if err := os.Remove(file.Path); err != nil && !os.IsNotExist(err) {
			log.Printf("ext: drop a sent file: %v", err)
		}
	}
}
