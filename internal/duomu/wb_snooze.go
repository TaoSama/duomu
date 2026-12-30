package duomu

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"
)

const (
	// wbSnoozeMax is the longest a decision may be put off.
	wbSnoozeMax = 30 * 24 * time.Hour
	// wbSnoozeKeep is how long a record outlives its last use. Until then a due
	// one still says when the item came back, and a cancelled one keeps an old
	// browser's copy from putting the item off again.
	wbSnoozeKeep = 7 * 24 * time.Hour
)

const wbSnoozeSchema = `
CREATE TABLE IF NOT EXISTS wb_snoozes (
	id         TEXT PRIMARY KEY, -- the entry that asks
	until      INTEGER NOT NULL, -- unix ms; 0 once cancelled
	updated_at INTEGER NOT NULL  -- unix ms
);
`

type wbSnooze struct{ until, updatedAt int64 }

// wbSnoozes is the workbench's "later" for open decisions, guarded by Super.mu.
type wbSnoozes struct {
	items map[string]wbSnooze
	// rev orders a save's own answer against the snapshots around it.
	rev int64
	// swept is the time of the last sweep, in unix ms: one that came due since
	// then has yet to be announced.
	swept int64
}

type wbSnoozeItem struct {
	Until int64 `json:"until"`
	// Due is decided by the hub's clock, so every device shows the item again
	// together even when its own clock is slow.
	Due bool `json:"due,omitempty"`
}

type wbSnoozeView struct {
	Rev   int64                   `json:"rev"`
	Items map[string]wbSnoozeItem `json:"items"`
}

func (sp *Super) loadWbSnoozes() error {
	rows, err := sp.db.Query(`SELECT id, until, updated_at FROM wb_snoozes`)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := sp.now().UnixMilli()
	z := wbSnoozes{items: map[string]wbSnooze{}, rev: now, swept: now}
	for rows.Next() {
		var id string
		var s wbSnooze
		if err := rows.Scan(&id, &s.until, &s.updatedAt); err != nil {
			return err
		}
		z.items[id] = s
	}
	sp.wbSnoozes = z
	return rows.Err()
}

func (sp *Super) wbSnoozeViewLocked() wbSnoozeView {
	now := sp.now().UnixMilli()
	v := wbSnoozeView{Rev: sp.wbSnoozes.rev, Items: map[string]wbSnoozeItem{}}
	for id, s := range sp.wbSnoozes.items {
		if s.until > 0 {
			v.Items[id] = wbSnoozeItem{Until: s.until, Due: s.until <= now}
		}
	}
	return v
}

// wbSnoozableLocked tells a decision that is settled or gone from a database
// that could not say.
func (sp *Super) wbSnoozableLocked(id string) (bool, error) {
	e, _, err := sp.lookupEntryLocked(id)
	if err != nil || e == nil || e.Removed {
		return false, err
	}
	d, err := sp.decisionResultLocked(id)
	return d != nil && d.Status == decisionOpen, err
}

var (
	errWbSnoozeSettled = errors.New("已经处理过了")
	errWbSnoozeTime    = fmt.Errorf("稍后的时间要在将来，最多 %d 天", int(wbSnoozeMax/(24*time.Hour)))
)

type wbSnoozeRequest struct {
	ID string `json:"id"`
	// Exactly one of these: how long from now, when, or not any more.
	ForSec int64 `json:"for_sec"`
	Until  int64 `json:"until"` // unix ms
	Cancel bool  `json:"cancel"`
	// Migrate brings over what a browser kept itself: it never replaces a
	// record the hub already has.
	Migrate bool `json:"migrate"`
}

func (q wbSnoozeRequest) time(now time.Time) (int64, error) {
	given := 0
	for _, set := range []bool{q.ForSec != 0, q.Until != 0, q.Cancel} {
		if set {
			given++
		}
	}
	if given != 1 || q.Migrate && q.Until == 0 {
		return 0, errWbSnoozeTime
	}
	if q.Cancel {
		return 0, nil
	}
	from, limit := now.UnixMilli(), now.Add(wbSnoozeMax).UnixMilli()
	until := q.Until
	if q.ForSec != 0 {
		if q.ForSec < 0 || q.ForSec > int64(wbSnoozeMax/time.Second) {
			return 0, errWbSnoozeTime
		}
		until = from + q.ForSec*1000
	}
	if until <= from || until > limit {
		return 0, errWbSnoozeTime
	}
	return until, nil
}

// setWbSnooze saves in the order requests get here, so the last one stands on
// every device.
func (sp *Super) setWbSnooze(q wbSnoozeRequest) (wbSnoozeView, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	until, err := q.time(now)
	if err != nil {
		return wbSnoozeView{}, err
	}
	if err := sp.checkRouterWritable(); err != nil {
		return wbSnoozeView{}, err
	}
	open, err := sp.wbSnoozableLocked(q.ID)
	if err != nil {
		return wbSnoozeView{}, err
	}
	if !open {
		if err := sp.dropWbSnoozeLocked(q.ID); err != nil {
			return wbSnoozeView{}, err
		}
		return wbSnoozeView{}, errWbSnoozeSettled
	}
	if _, ok := sp.wbSnoozes.items[q.ID]; ok && q.Migrate {
		return sp.wbSnoozeViewLocked(), nil
	}
	s := wbSnooze{until: until, updatedAt: now.UnixMilli()}
	if _, err := sp.db.Exec(`INSERT INTO wb_snoozes(id, until, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET until = excluded.until, updated_at = excluded.updated_at`,
		q.ID, s.until, s.updatedAt); err != nil {
		return wbSnoozeView{}, err
	}
	ensureMap(&sp.wbSnoozes.items)
	sp.wbSnoozes.items[q.ID] = s
	sp.wbSnoozesChangedLocked()
	return sp.wbSnoozeViewLocked(), nil
}

func (sp *Super) dropWbSnoozeLocked(id string) error {
	if _, ok := sp.wbSnoozes.items[id]; !ok {
		return nil
	}
	if _, err := sp.db.Exec(`DELETE FROM wb_snoozes WHERE id = ?`, id); err != nil {
		return err
	}
	delete(sp.wbSnoozes.items, id)
	sp.wbSnoozesChangedLocked()
	return nil
}

func (sp *Super) wbSnoozesChangedLocked() {
	sp.wbSnoozes.rev++
	sp.notifySubscribersLocked()
}

// sweepWbSnoozes runs every tick: it announces those that came due and drops
// the ones whose decision is settled or that nobody has used for a while. It
// goes by the clock each time, so a restart or a sleep misses nothing.
func (sp *Super) sweepWbSnoozes() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	z := &sp.wbSnoozes
	if len(z.items) == 0 || sp.checkRouterWritable() != nil {
		return
	}
	now := sp.now().UnixMilli()
	due := false
	for id, s := range z.items {
		open, err := sp.wbSnoozableLocked(id)
		if err != nil {
			log.Printf("workbench snooze %s: %v", id, err)
			continue
		}
		if !open || max(s.until, s.updatedAt)+wbSnoozeKeep.Milliseconds() < now {
			if err := sp.dropWbSnoozeLocked(id); err != nil {
				log.Printf("drop workbench snooze %s: %v", id, err)
			}
			continue
		}
		due = due || s.until > z.swept && s.until <= now
	}
	z.swept = now
	if due {
		sp.wbSnoozesChangedLocked()
	}
}

func (s *Server) wbSnooze(w http.ResponseWriter, r *http.Request) {
	var q wbSnoozeRequest
	if !decode(w, r, &q) {
		return
	}
	v, err := s.sup.setWbSnooze(q)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, v)
	case errors.Is(err, errWbSnoozeTime):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "snooze_time"})
	case errors.Is(err, errWbSnoozeSettled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "snooze_settled"})
	default:
		log.Printf("save workbench snooze: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "没有保存成功，请稍后重试", "code": "snooze_save"})
	}
}
