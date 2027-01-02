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

// overtakeConvErrors runs once an answer has reached its conversation: failures
// its sessions still carry from earlier requests are behind it. Those requests
// keep their retry cards.
func (sp *Super) overtakeConvErrors(o *OutboxItem) {
	if o.Kind != extproto.KindAnswer || o.answers() == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, err := sp.deliveryTriggerLocked(o.answers())
	if err != nil {
		log.Printf("overtake conv errors: read %s: %v", o.answers(), err)
		return
	}
	if t == nil {
		return
	}
	for _, w := range sp.st.Workers {
		if w.Conv == "" || w.Thread != t.Thread || !w.RuntimeError || w.Overtaken || w.LastFailedTrigger == t.ID {
			continue
		}
		failed, err := sp.deliveryTriggerLocked(w.LastFailedTrigger)
		if err != nil {
			log.Printf("overtake conv errors: read %s: %v", w.LastFailedTrigger, err)
			continue
		}
		if failed != nil && !t.At.After(failed.At) {
			continue // a late answer to an older request
		}
		if w.LastFailedTrigger == "" {
			w.clearResume() // no request hangs on it
		} else {
			w.Overtaken = true
		}
		sp.changed()
	}
}

// settleConvErrorsLocked clears failures of requests whose approved actions have
// since been canceled or expired, which never reaches the failed session. Ones
// carried out may still owe the chat a reply.
func (sp *Super) settleConvErrorsLocked(now time.Time) {
	if sp.s == nil || sp.extHost() == nil || sp.extHost().store == nil || now.Sub(sp.convErrorsSettledAt) < convErrorSettleEvery {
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
		if conv, ok := sp.extHost().store.conv(base); ok && sp.ownerConfirmRetryPlanLocked(conv, topic, t).calledOff() {
			sp.clearConvTriggerFailureLocked(w.Conv, t.ID)
		}
	}
}

// convAnsweredAfterFailure reports whether an answer to a later request reached
// w's conversation after w failed. It covers failures saved before Overtaken
// was recorded.
func (sp *Super) convAnsweredAfterFailure(ctx context.Context, w *Worker) (bool, error) {
	if sp.db == nil {
		return false, nil
	}
	failedAt, err := sp.convFailedAt(ctx, w.LastFailedTrigger)
	if err != nil || failedAt.IsZero() {
		return false, err
	}
	failed, err := sp.deliveryTriggerContextLocked(ctx, w.LastFailedTrigger)
	if err != nil {
		return false, err
	}
	var requestedAt time.Time
	if failed != nil {
		requestedAt = failed.At
	}
	base, _, _ := strings.Cut(w.Conv, "#")
	var hit int
	err = sp.db.QueryRowContext(ctx, `
		SELECT 1 FROM (
			SELECT `+outboxAnswersSQL+` AS answers FROM ext_outbox
			WHERE conv = ? AND state = ? AND json_extract(data, '$.kind') = ?
			  AND unixepoch(json_extract(data, '$.done_at')) > ?
		) o JOIN triggers t ON t.id = o.answers
		WHERE t.id != ? AND json_extract(t.data, '$.thread') = ?
		  AND julianday(json_extract(t.data, '$.at')) > julianday(?)
		LIMIT 1`,
		base, extproto.DeliverySent, extproto.KindAnswer, failedAt.Unix(), w.LastFailedTrigger, w.Thread, requestedAt.UTC().Format(time.RFC3339Nano),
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
