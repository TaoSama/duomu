package collie

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	inboxDraftResultSource = "inbox-draft-result"
	draftWaitEvent         = "event"
	draftWaitPoll          = "poll"
	draftExpired           = "AI 起草超时，请重试"
)

var (
	errDraftResultPending  = errors.New("draft result is pending persistence")
	errDraftResultConflict = errors.New("草稿已有待落库的结果")
)

type storedInboxDraft struct {
	inboxDraft
	CreatedAt    time.Time          `json:"created_at"`
	SettledAt    int64              `json:"settled_at,omitempty"`
	Trigger      string             `json:"trigger"`
	Continuation *draftContinuation `json:"continuation,omitempty"`
}

func (s *storedInboxDraft) restore() *inboxDraft {
	d := &s.inboxDraft
	d.CreatedAt, d.triggerID, d.continuation = s.CreatedAt, s.Trigger, s.Continuation
	d.persisted, d.done = true, make(chan struct{})
	if d.Status != "pending" {
		close(d.done)
	}
	return d
}

func (h *extHost) queueActionDraft(conv, via, target, prompt string, c *draftContinuation) (*inboxDraft, error) {
	id, err := newDraftID()
	if err != nil {
		return nil, err
	}
	d := &inboxDraft{ID: id, Conv: conv, Via: via, Status: "pending", WaitFor: draftWaitPoll,
		persisted: true, CreatedAt: h.sp.now(), continuation: c, done: make(chan struct{})}
	if c != nil {
		d.WaitFor = draftWaitEvent
	}
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, th := sp.prepareTriggerLocked(inboxDraftSource, draftThreadPrefix+d.ID, "you", prompt, "", target, d.ID)
	d.triggerID = t.ID
	if err := sp.commitActionDraftLocked(d, t, th, ""); err != nil {
		return nil, err
	}
	h.drafts[id] = d
	copy := *d
	return &copy, nil
}

func (sp *Super) commitActionDraftLocked(d *inboxDraft, t *Trigger, th *Thread, receipt string) error {
	var canceled *Trigger
	if d.Status == "error" && (d.Error == draftExpired || d.Error == draftThreadCanceled) {
		generation, err := sp.deliveryTriggerLocked(d.triggerID)
		if err != nil {
			return err
		}
		if generation != nil && generation.Status == "queued" && len(generation.Deliveries) == 0 {
			canceled = generation
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stored := storedInboxDraft{inboxDraft: *d, CreatedAt: d.CreatedAt,
		Trigger: d.triggerID, Continuation: d.continuation}
	if d.Status != "pending" {
		stored.SettledAt = sp.now().Unix()
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_drafts(id,created_at,status,receipt,data) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status,receipt=excluded.receipt,data=excluded.data`,
		d.ID, d.CreatedAt.Unix(), d.Status, receipt, string(data)); err != nil {
		return err
	}
	if t != nil {
		if err := sp.persistTriggerLocked(tx, t, th); err != nil {
			return err
		}
	}
	if canceled != nil {
		next := *canceled
		next.Status = "ignored"
		if err := writeTrigger(tx, &next); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if canceled != nil {
		canceled.Status = "ignored"
		sp.changed()
	}
	sp.publishTriggerLocked(t, th)
	return nil
}

func (h *extHost) loadDraftLocked(id string) (*inboxDraft, error) {
	if d := h.drafts[id]; d != nil {
		if d.Status == "pending" && d.continuation != nil {
			sp := h.sp
			sp.mu.Lock()
			gone := sp.st.Threads[d.continuation.Thread] == nil
			sp.mu.Unlock()
			if gone {
				// Thread deletion settled this draft in the database. Drop the
				// stale in-memory copy and restore the terminal row below.
				delete(h.drafts, id)
			}
		}
		if d := h.drafts[id]; d != nil {
			return d, nil
		}
	}
	var d *inboxDraft
	err := loadRows(h.store.db, `SELECT data FROM inbox_drafts WHERE id=?`, func(row *storedInboxDraft) {
		d = row.restore()
		if d.Status == "pending" {
			h.drafts[id] = d
		}
	}, id)
	return d, err
}

// The first accepted outcome owns settlement, even while the transaction
// must be retried. Lookups only expose committed state.
func (h *extHost) settleDraft(id, text, errMsg string) (bool, error) {
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	d, err := h.loadDraftLocked(id)
	if err != nil || d == nil || d.Status != "pending" {
		return false, err
	}
	if d.staged != nil {
		if d.staged.Error == errMsg && (errMsg != "" || d.staged.Draft == strings.TrimSpace(text)) {
			return true, errDraftResultPending
		}
		return false, errDraftResultConflict
	}
	now := h.sp.now()
	if !d.persisted {
		now = time.Now()
	}
	if !now.Before(d.CreatedAt.Add(draftTimeout)) {
		return false, nil
	}
	return true, h.stageDraftLocked(d, text, errMsg)
}

func (h *extHost) stageDraftLocked(d *inboxDraft, text, errMsg string) error {
	next := *d
	next.Status, next.Draft, next.Error, next.WaitFor = "done", strings.TrimSpace(text), errMsg, ""
	if errMsg != "" {
		next.Status, next.Draft = "error", ""
	}
	d.staged = &next
	return h.commitDraftResultLocked(d)
}

func (h *extHost) commitDraftResultLocked(d *inboxDraft) error {
	next := d.staged
	if d.persisted {
		sp := h.sp
		sp.mu.Lock()
		defer sp.mu.Unlock()
		var t *Trigger
		var th *Thread
		var receipt string
		if c := d.continuation; c != nil {
			if sp.st.Threads[c.Thread] == nil {
				// The destination thread was deleted while the draft was in
				// flight. Settle without a continuation trigger so settlement
				// cannot recreate the thread; the draft stays queryable by ID.
				next.Status, next.Draft, next.Error, next.WaitFor = "error", "", draftThreadCanceled, ""
			} else {
				t, th = sp.prepareTriggerLocked(inboxDraftResultSource, c.Thread, "collie",
					fmt.Sprintf("草稿 %s 已结算（%s）。", d.ID, next.Status), "", c.Target, d.ID)
				t.Immediate, t.DraftRequest = true, c.Request
				receipt = t.ID
			}
		}
		if err := sp.commitActionDraftLocked(next, t, th, receipt); err != nil {
			return err
		}
		delete(h.drafts, d.ID)
	}
	d.Status, d.Draft, d.Error, d.WaitFor = next.Status, next.Draft, next.Error, next.WaitFor
	d.staged = nil
	close(d.done)
	return nil
}

func (h *extHost) advanceActionDrafts(now time.Time) {
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	if !h.draftsRestored {
		err := loadRows(h.store.db, `SELECT data FROM inbox_drafts WHERE status='pending'`, func(row *storedInboxDraft) {
			if h.drafts[row.ID] == nil {
				h.drafts[row.ID] = row.restore()
			}
		})
		if err != nil {
			log.Printf("restore pending drafts: %v", err)
		} else {
			h.draftsRestored = true
		}
	}
	for id, d := range h.drafts {
		if !d.persisted {
			continue
		}
		var err error
		if d.staged != nil {
			err = h.commitDraftResultLocked(d)
		} else if !now.Before(d.CreatedAt.Add(draftTimeout)) {
			err = h.stageDraftLocked(d, "", draftExpired)
		}
		if err != nil {
			log.Printf("persist draft result %s: %v", id, err)
		}
	}
	if now.Sub(h.draftPrunedAt) >= draftKeep {
		// Older terminal rows use their original retention deadline.
		_, err := h.store.db.Exec(`DELETE FROM inbox_drafts WHERE status<>'pending'
			AND COALESCE(data->>'settled_at', created_at) < ?
			AND NOT EXISTS (SELECT 1 FROM triggers WHERE id=inbox_drafts.receipt)`, now.Add(-draftKeep).Unix())
		if err != nil {
			log.Printf("prune inbox drafts: %v", err)
		} else {
			h.draftPrunedAt = now
		}
	}
}
