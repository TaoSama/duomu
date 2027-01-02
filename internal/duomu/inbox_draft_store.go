package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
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
	Machine      string             `json:"machine,omitempty"`
	Continuation *draftContinuation `json:"continuation,omitempty"`
	AuthScope    *draftAuthScope    `json:"auth_scope,omitempty"`
}

func (s *storedInboxDraft) restore() *inboxDraft {
	d := &s.inboxDraft
	d.CreatedAt, d.triggerID, d.continuation, d.authScope, d.machine = s.CreatedAt, s.Trigger, s.Continuation, s.AuthScope, s.Machine
	d.persisted, d.done = true, make(chan struct{})
	if d.Status != "pending" {
		close(d.done)
	}
	return d
}

func (h *extHost) queueActionDraft(conv, via, target, prompt string, c *draftContinuation, authScope *draftAuthScope, machine string) (*inboxDraft, error) {
	id, err := newDraftID()
	if err != nil {
		return nil, err
	}
	d := &inboxDraft{ID: id, Conv: conv, Via: via, Status: "pending", WaitFor: draftWaitPoll,
		persisted: true, machine: machine, CreatedAt: h.sp.now(), continuation: c, authScope: authScope, done: make(chan struct{})}
	if c != nil {
		d.WaitFor = draftWaitEvent
	}
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, th := sp.prepareTriggerLocked(inboxDraftSource, draftThreadPrefix+d.ID, "you", prompt, "", target, d.ID)
	t.DraftAuthScope = authScope
	d.triggerID = t.ID
	if err := sp.commitActionDraftLocked(d, t, th, nil, ""); err != nil {
		return nil, err
	}
	h.drafts[id] = d
	copy := *d
	return &copy, nil
}

func (sp *Super) commitActionDraftLocked(d *inboxDraft, t *Trigger, th *Thread, card *Entry, receipt string) error {
	var canceled, asked *Trigger
	var askedNext Trigger
	var replaced []*Entry
	written := card != nil && card.InboxReminder.Draft != ""
	if d.Status == "pending" || written {
		var err error
		if asked, err = sp.ownerDraftRequestLocked(d.continuation); err != nil {
			return err
		}
	}
	if asked != nil {
		askedNext = *asked
		askedNext.DraftToMain = true
		if d.Status == "pending" {
			askedNext.DraftAttempt = asked.ConvAttempt
		}
		if written {
			var err error
			if replaced, err = sp.replaceDraftsLocked(asked, card); err != nil {
				return err
			}
			askedNext.DraftCards = append(slices.Clone(asked.DraftCards), card.ID)
		}
	}
	if d.Status == "error" && (d.Error == draftExpired || d.Error == draftThreadCanceled || d.Error == draftAuthCanceled) {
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
		Trigger: d.triggerID, Machine: d.machine, Continuation: d.continuation, AuthScope: d.authScope}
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
	if card != nil {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return err
		}
		if err := writeEntry(tx, card); err != nil {
			return err
		}
	}
	for _, e := range replaced {
		if err := writeEntry(tx, e); err != nil {
			return err
		}
	}
	if asked != nil {
		if err := writeTrigger(tx, &askedNext); err != nil {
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
	if asked != nil {
		*asked = askedNext
	}
	if canceled != nil {
		canceled.Status = "ignored"
		sp.changed()
	}
	sp.publishTriggerLocked(t, th)
	if card != nil {
		sp.appendEntryWithNotifyLocked(card, card.InboxReminder.Send.State != draftReplaced)
	}
	sp.applyAutoPickChangesLocked(&autoPickChanges{Entries: replaced})
	for _, e := range replaced {
		if err := sp.dismissDraftLocked(e.ID); err != nil {
			log.Printf("draft %s: take the replaced one off the waiting list: %v", e.ID, err)
		}
	}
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

// draftPersistedPending reports whether the database still holds the draft as
// pending. The persisted state is the source of truth: thread deletion may have
// settled a draft whose in-memory copy is still waiting in h.drafts.
func (h *extHost) draftPersistedPending(id string) (bool, error) {
	var status string
	err := h.store.db.QueryRow(`SELECT status FROM inbox_drafts WHERE id=?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return status == "pending", nil
}

func (h *extHost) draftTriggerRevoked(triggerID string) (bool, error) {
	if triggerID == "" || h.sp == nil {
		return false, nil
	}
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	t, err := h.sp.deliveryTriggerLocked(triggerID)
	if err != nil || t == nil {
		return false, err
	}
	return t.scopedDraft() && t.Status == "ignored" && t.CancelReason == larkCancelReasonAccessRevoked && len(t.Deliveries) == 0, nil
}

// invalidateDrafts drops in-memory drafts that a committed thread deletion
// already settled in the database. Called without sp.mu held.
func (h *extHost) invalidateDrafts(ids []string) {
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	for _, id := range ids {
		delete(h.drafts, id)
	}
}

// The first accepted outcome owns settlement, even while the transaction
// must be retried. Lookups only expose committed state.
func (h *extHost) settleDraft(id, text, errMsg string) (bool, error) {
	return h.settleDraftWithCode(id, text, errMsg, "")
}

func (h *extHost) settleDraftWithCode(id, text, errMsg, errCode string) (bool, error) {
	h.draftMu.Lock()
	defer h.draftMu.Unlock()
	d, err := h.loadDraftLocked(id)
	if err != nil || d == nil || d.Status != "pending" {
		return false, err
	}
	if d.persisted {
		pending, err := h.draftPersistedPending(id)
		if err != nil {
			return false, err
		}
		if !pending {
			// Thread deletion already settled this draft in the database; the
			// in-memory copy is stale and must not stage another outcome.
			delete(h.drafts, id)
			return false, nil
		}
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
	if errMsg != draftAuthCanceled && !now.Before(d.CreatedAt.Add(draftTimeout)) {
		return false, nil
	}
	return true, h.stageDraftLocked(d, text, errMsg, errCode)
}

func (h *extHost) stageDraftLocked(d *inboxDraft, text, errMsg, errCode string) error {
	next := *d
	next.Status, next.Draft, next.Error, next.ErrorCode, next.WaitFor = "done", strings.TrimSpace(text), errMsg, "", ""
	if errMsg != "" {
		next.Status, next.Draft, next.ErrorCode = "error", "", errCode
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
		// Transaction-level precondition: only a row still persisted as pending
		// may be settled here. Thread deletion can settle the same draft
		// concurrently; re-read under sp.mu so a recreated thread never lets a
		// stale in-memory copy emit a continuation receipt.
		pending, err := h.draftPersistedPending(d.ID)
		if err != nil {
			return err
		}
		if !pending {
			delete(h.drafts, d.ID)
			d.staged = nil
			return nil
		}
		var t *Trigger
		var th *Thread
		var card *Entry
		var receipt string
		if c := d.continuation; c != nil {
			if sp.st.Threads[c.Thread] == nil {
				// The destination thread was deleted while the draft was in
				// flight. Settle without a continuation trigger so settlement
				// cannot recreate the thread; the draft stays queryable by ID.
				next.Status, next.Draft, next.Error, next.WaitFor = "error", "", draftThreadCanceled, ""
			} else if card, err = sp.assistantDraftCardLocked(next); err != nil {
				return err
			} else if card != nil {
				receipt = card.ID
			} else {
				t, th = sp.prepareTriggerLocked(inboxDraftResultSource, c.Thread, "collie",
					fmt.Sprintf("草稿 %s 已结算（%s）。", d.ID, next.Status), "", c.Target, d.ID)
				t.Immediate, t.DraftRequest = true, c.Request
				receipt = t.ID
			}
		}
		if err := sp.commitActionDraftLocked(next, t, th, card, receipt); err != nil {
			return err
		}
		delete(h.drafts, d.ID)
	}
	d.Status, d.Draft, d.Error, d.ErrorCode, d.WaitFor = next.Status, next.Draft, next.Error, next.ErrorCode, next.WaitFor
	d.staged = nil
	close(d.done)
	return nil
}

func (h *extHost) advanceActionDrafts(now time.Time) {
	if h == nil || h.store == nil || h.store.db == nil {
		return
	}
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
		pending, err := h.draftPersistedPending(id)
		if err != nil {
			log.Printf("persist draft result %s: %v", id, err)
			continue
		}
		if !pending {
			// The database settled this draft (e.g. its thread was deleted);
			// drop the stale in-memory copy without creating a continuation.
			delete(h.drafts, id)
			continue
		}
		if d.staged != nil {
			err = h.commitDraftResultLocked(d)
		} else if revoked, rerr := h.draftTriggerRevoked(d.triggerID); rerr != nil {
			err = rerr
		} else if revoked {
			err = h.stageDraftLocked(d, "", draftAuthCanceled, "")
		} else if !now.Before(d.CreatedAt.Add(draftTimeout)) {
			err = h.stageDraftLocked(d, "", draftExpired, "")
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
