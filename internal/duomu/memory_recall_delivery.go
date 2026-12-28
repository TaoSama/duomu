package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"strings"
	"time"
)

const (
	routerRecallKey          = "router_recall_v1"
	maxTrackedRecallTriggers = 128
	replyRecallLifetime      = 10 * time.Minute
)

// A nil Meta represents a sent turn without recall. It still advances the
// reply cursor once confirmed. The enclosing attempt or receipt binds the
// journal to its pane and start time.
type routerRecallAttempt struct {
	Order     uint64          `json:"order"`
	Meta      *AutoRecallMeta `json:"meta,omitempty"`
	Confirmed bool            `json:"confirmed,omitempty"`
}

type routerRecallState struct {
	Sequence  uint64                          `json:"sequence"`
	Current   uint64                          `json:"current"`
	Last      *routerRecallAttempt            `json:"last,omitempty"`
	ByTrigger map[string]*routerRecallAttempt `json:"by_trigger,omitempty"`
}

func (sp *Super) loadRouterRecall() error {
	var raw string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerRecallKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), &sp.routerRecall)
}

func (r *routerRecallState) write(ex sqlExecer) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = ex.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, routerRecallKey, string(raw))
	return err
}

func (sp *Super) stageRouterRecallLocked(list []*Trigger, pane string, at time.Time, meta *AutoRecallMeta) bool {
	if at.IsZero() {
		return false
	}
	for _, t := range list {
		attempt := t.Deliveries[routerName]
		if attempt.Pane != pane || !attempt.At.Equal(at) || attempt.Recall != nil {
			return false
		}
	}
	recall := &routerRecallAttempt{Order: sp.routerRecall.Sequence + 1, Meta: cloneAutoRecallMeta(meta)}
	return sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
		attempt := t.Deliveries[routerName]
		attempt.Recall = recall
		t.Deliveries[routerName] = attempt
	})
}

func confirmedRouterRecall(r *routerRecallAttempt) *routerRecallAttempt {
	if r == nil || r.Confirmed {
		return r
	}
	next := *r
	next.Confirmed = true
	return &next
}

func confirmedTriggerRecall(t *Trigger) *routerRecallAttempt {
	if r := t.Deliveries[routerName].Recall; r != nil && r.Confirmed {
		return r
	}
	if r := t.RouterRecall; r != nil && r.Confirmed {
		return r
	}
	return nil
}

// Update the reply cursor in the same commit as the delivery journal. A late
// receipt can add its explicit reference without moving the cursor backwards.
func (sp *Super) nextRouterRecallState(prev []*Trigger, updated []Trigger) *routerRecallState {
	var next *routerRecallState
	for i := range updated {
		t := &updated[i]
		staged := t.Deliveries[routerName].Recall
		confirmed := confirmedTriggerRecall(t)
		if (staged == nil || staged.Order <= sp.routerRecall.Sequence) &&
			(confirmed == nil || confirmed == confirmedTriggerRecall(prev[i])) {
			continue
		}
		if next == nil {
			cp := sp.routerRecall
			cp.ByTrigger = maps.Clone(cp.ByTrigger)
			next = &cp
		}
		if staged != nil {
			next.Sequence = max(next.Sequence, staged.Order)
		}
		if confirmed != nil && confirmed != confirmedTriggerRecall(prev[i]) {
			next.record(t.ID, confirmed, sp.now())
		}
	}
	return next
}

func (r *routerRecallState) record(id string, turn *routerRecallAttempt, now time.Time) {
	r.Current = max(r.Current, turn.Order)
	if prior := r.ByTrigger[id]; prior != nil && prior.Order >= turn.Order {
		return
	}
	delete(r.ByTrigger, id)
	if turn.Meta == nil {
		return
	}
	if r.Last == nil || turn.Order > r.Last.Order {
		r.Last = turn
	}
	ensureMap(&r.ByTrigger)
	maps.DeleteFunc(r.ByTrigger, func(_ string, prior *routerRecallAttempt) bool {
		return now.Sub(prior.Meta.At) > replyRecallLifetime
	})
	if len(r.ByTrigger) >= maxTrackedRecallTriggers {
		var oldest string
		for ref, prior := range r.ByTrigger {
			if oldest == "" || prior.Order < r.ByTrigger[oldest].Order {
				oldest = ref
			}
		}
		delete(r.ByTrigger, oldest)
	}
	r.ByTrigger[id] = turn
}

func deliveryReferenceID(ref string) string {
	return strings.TrimPrefix(strings.TrimSpace(ref), "#")
}

func (r *routerRecallState) forReply(ref, topic, project string, now time.Time) *routerRecallAttempt {
	var turn *routerRecallAttempt
	if ref != "" {
		turn = r.ByTrigger[ref]
	} else {
		for _, candidate := range r.ByTrigger {
			if candidate.Order == r.Current {
				turn = candidate
				break
			}
		}
	}
	if turn == nil || now.Sub(turn.Meta.At) > replyRecallLifetime ||
		!recallMetaCompatibleWithReply(turn.Meta, topic, project, ref == "") {
		return nil
	}
	return turn
}

// Persist the citation and its consumption together, so a restart cannot
// attach the same citation to a second unreferenced reply.
func (sp *Super) attachAutoRecallToReplyLocked(e *Entry, ref, project string) {
	id := deliveryReferenceID(ref)
	if ref != "" && id == "" {
		return
	}
	turn := sp.routerRecall.forReply(id, e.Topic, project, sp.now())
	if turn == nil {
		return
	}
	next := sp.routerRecall
	next.ByTrigger = maps.Clone(next.ByTrigger)
	if id == "" {
		maps.DeleteFunc(next.ByTrigger, func(_ string, candidate *routerRecallAttempt) bool {
			return candidate.Order == turn.Order
		})
	} else {
		delete(next.ByTrigger, id)
	}
	row := *e
	row.AutoRecall = cloneAutoRecallMeta(turn.Meta)
	if err := sp.saveReplyRecallLocked(&row, &next); err != nil {
		log.Printf("save recall for reply %s: %v", e.ID, err)
		return
	}
	e.AutoRecall = row.AutoRecall
	sp.routerRecall = next
	sp.changed()
}

func (sp *Super) saveReplyRecallLocked(e *Entry, recall *routerRecallState) error {
	if sp.db == nil {
		return nil
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		return err
	}
	if err := writeEntry(tx, e); err != nil {
		return err
	}
	if err := recall.write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// LastAutoRecallMeta is for status display. Replies use the current cursor
// or an explicit event reference.
func (sp *Super) LastAutoRecallMeta() *AutoRecallMeta {
	if sp == nil {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routerRecall.Last == nil {
		return nil
	}
	return cloneAutoRecallMeta(sp.routerRecall.Last.Meta)
}
