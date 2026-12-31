package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const convErrorSettleEvery = time.Minute

// overtakeConvErrorsLocked records that the conversation answered triggerID, so
// failures its sessions still carry from other requests are behind it. Those
// requests keep their retry cards.
func (sp *Super) overtakeConvErrorsLocked(convKey, triggerID string) bool {
	if convKey == "" || triggerID == "" {
		return false
	}
	changed := false
	for _, w := range sp.st.Workers {
		if w.Conv != convKey || !w.RuntimeError || w.LastFailedTrigger == triggerID || w.errorOvertaken() {
			continue
		}
		if w.LastFailedTrigger == "" {
			w.clearResume() // no request hangs on it
		} else {
			w.OvertakenTrigger = w.LastFailedTrigger
		}
		changed = true
	}
	return changed
}

// settleConvErrorsLocked clears failures whose approved actions have since been
// carried out, called off or expired, none of which reaches the failed session.
func (sp *Super) settleConvErrorsLocked(now time.Time) {
	if sp.s == nil || sp.s.ext == nil || sp.s.ext.store == nil || now.Sub(sp.convErrorsSettledAt) < convErrorSettleEvery {
		return
	}
	sp.convErrorsSettledAt = now
	for _, w := range sp.st.Workers {
		if w.Conv == "" || !w.RuntimeError || w.LastFailedTrigger == "" {
			continue
		}
		t, err := sp.deliveryTriggerLocked(w.LastFailedTrigger)
		if err != nil {
			log.Printf("settle conv errors: read %s: %v", w.LastFailedTrigger, err)
			continue
		}
		if t == nil {
			continue
		}
		base, topic, _ := strings.Cut(w.Conv, "#")
		if conv, ok := sp.s.ext.store.conv(base); ok && sp.ownerConfirmRetryPlanLocked(conv, topic, t).settled() {
			sp.clearConvTriggerFailureLocked(w.Conv, t.ID)
		}
	}
}

// convAnsweredAfterFailure reports whether w's conversation sent an answer to
// another request after w failed. It covers failures saved before
// OvertakenTrigger was recorded.
func (sp *Super) convAnsweredAfterFailure(ctx context.Context, w *Worker) (bool, error) {
	if sp.db == nil {
		return false, nil
	}
	failedAt, err := sp.convFailedAt(ctx, w.LastFailedTrigger)
	if err != nil || failedAt.IsZero() {
		return false, err
	}
	base, _, _ := strings.Cut(w.Conv, "#")
	var hit int
	err = sp.db.QueryRowContext(ctx, `
		SELECT 1 FROM (
			SELECT `+outboxAnswersSQL+` AS answers FROM ext_outbox
			WHERE conv = ? AND state = ? AND at > ? AND json_extract(data, '$.kind') = ?
		) o JOIN triggers t ON t.id = o.answers
		WHERE t.id != ? AND json_extract(t.data, '$.thread') = ?
		LIMIT 1`,
		base, extproto.DeliverySent, failedAt.Unix(), extproto.KindAnswer, w.LastFailedTrigger, w.Thread,
	).Scan(&hit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// convFailedAt is when a request's failure card went up, or when the request
// came in if it has none.
func (sp *Super) convFailedAt(ctx context.Context, triggerID string) (time.Time, error) {
	var raw string
	err := sp.db.QueryRowContext(ctx, `
		SELECT data FROM entries
		WHERE json_extract(data, '$.retry_trigger') IS NOT NULL AND json_extract(data, '$.retry_trigger') != ''
		  AND json_extract(data, '$.retry_trigger') = ?
		ORDER BY n DESC LIMIT 1`, triggerID).Scan(&raw)
	if err == nil {
		var e Entry
		err = json.Unmarshal([]byte(raw), &e)
		return e.At, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	t, err := sp.deliveryTriggerContextLocked(ctx, triggerID)
	if err != nil || t == nil {
		return time.Time{}, err
	}
	return t.At, nil
}
