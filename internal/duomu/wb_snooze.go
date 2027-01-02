package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"
)

const (
	// wbSnoozeMax is the longest a decision may be put off.
	wbSnoozeMax = 30 * 24 * time.Hour
	// wbSnoozeKeep is how long a record outlives its last use while its decision
	// stays open. It keeps an old browser's copy from putting the item off
	// again, so it outlasts any copy still in force.
	wbSnoozeKeep = wbSnoozeMax + 24*time.Hour
)

const wbSnoozeSchema = `
CREATE TABLE IF NOT EXISTS wb_snoozes (
	id         TEXT PRIMARY KEY, -- the entry that asks
	until      INTEGER NOT NULL, -- unix ms; 0 once cancelled
	updated_at INTEGER NOT NULL, -- unix ms
	rev        INTEGER NOT NULL  -- the write that made it, never reused
);
`

// migrateWbSnoozes adds rev to a table made before undo named its write.
func migrateWbSnoozes(db *sql.DB) error {
	has, err := tableHasColumn(db, "wb_snoozes", "rev")
	if err != nil || has {
		return err
	}
	_, err = db.Exec(`ALTER TABLE wb_snoozes ADD COLUMN rev INTEGER NOT NULL DEFAULT 0`)
	return err
}

type wbSnooze struct{ until, updatedAt, rev int64 }

// wbSnoozes is the workbench's "later" for open decisions, guarded by Super.mu.
// Dialogs and required choices, which an agent waits on, are never in it.
type wbSnoozes struct {
	items map[string]wbSnooze
	// rev orders a save's own answer against the snapshots around it.
	rev int64
	// swept is the time of the last sweep, in unix ms: one that came due since
	// then has yet to be announced.
	swept int64
}

type wbSnoozeItem struct {
	Until int64 `json:"until"` // 0 once cancelled
	Rev   int64 `json:"rev"`   // what an undo names to touch only its own write
	// Due is decided by the hub's clock, so every device shows the item again
	// together even when its own clock is slow.
	Due bool `json:"due,omitempty"`
}

type wbSnoozeView struct {
	Rev   int64                   `json:"rev"`
	Items map[string]wbSnoozeItem `json:"items"`
	// Replaced, in the answer to a save, is the time it took the place of: what
	// an undo goes back to, whatever the page had heard of.
	Replaced int64 `json:"replaced,omitempty"`
}

func (sp *Super) loadWbSnoozes() error {
	rows, err := sp.db.Query(`SELECT id, until, updated_at, rev FROM wb_snoozes`)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := sp.now().UnixMilli()
	z := wbSnoozes{items: map[string]wbSnooze{}, rev: now, swept: now}
	for rows.Next() {
		var id string
		var s wbSnooze
		if err := rows.Scan(&id, &s.until, &s.updatedAt, &s.rev); err != nil {
			return err
		}
		z.items[id] = s
		z.rev = max(z.rev, s.rev)
	}
	sp.wbSnoozes = z
	return rows.Err()
}

func (sp *Super) wbSnoozeViewLocked() wbSnoozeView {
	now := sp.now().UnixMilli()
	v := wbSnoozeView{Rev: sp.wbSnoozes.rev, Items: map[string]wbSnoozeItem{}}
	for id, s := range sp.wbSnoozes.items {
		v.Items[id] = wbSnoozeItem{Until: s.until, Rev: s.rev, Due: s.until > 0 && s.until <= now}
	}
	return v
}

// wbSnoozableLocked returns the open decision id asks for, else why the hub
// keeps no "later" for it; any other error is a database that could not say.
func (sp *Super) wbSnoozableLocked(id string) (*Entry, error) {
	e, _, err := sp.lookupEntryLocked(id)
	if err != nil {
		return nil, err
	}
	if e == nil || e.Removed {
		return nil, errWbSnoozeSettled
	}
	d, err := sp.decisionResultLocked(id)
	switch {
	case err != nil:
		return nil, err
	case d == nil || d.Status != decisionOpen:
		return nil, errWbSnoozeSettled
	case d.Kind == kindDialog || d.RequireChoice:
		return nil, errWbSnoozeLocal
	}
	return e, nil
}

// wbSnoozeTooLateLocked: past its own end the item would never come back.
func (sp *Super) wbSnoozeTooLateLocked(e *Entry, until int64) bool {
	end := sp.askExpiresAtLocked(e)
	return end != nil && until >= end.UnixMilli()
}

func wbSnoozeUnfit(err error) bool {
	return errors.Is(err, errWbSnoozeSettled) || errors.Is(err, errWbSnoozeLocal)
}

var (
	errWbSnoozeSettled = errors.New("已经处理过了")
	errWbSnoozeLocal   = errors.New("这件事只能在当前设备上稍后")
	errWbSnoozeChanged = errors.New("稍后的时间已在别处改过，没有撤销")
	errWbSnoozeExpires = errors.New("到那时这件事已经过期，请选早一点的时间")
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
	// Undoes, if set, is the write this takes back: nothing changes when
	// another one has replaced it.
	Undoes int64 `json:"undoes"`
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
	if q.Undoes != 0 && until <= from {
		return 0, nil // the time it goes back to has come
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
	e, err := sp.wbSnoozableLocked(q.ID)
	if wbSnoozeUnfit(err) {
		if err := sp.dropWbSnoozeLocked(q.ID); err != nil {
			return wbSnoozeView{}, err
		}
		if q.Cancel && errors.Is(err, errWbSnoozeLocal) {
			return sp.wbSnoozeViewLocked(), nil
		}
	}
	if err != nil {
		return wbSnoozeView{}, err
	}
	old, kept := sp.wbSnoozes.items[q.ID]
	if kept && q.Migrate {
		return sp.wbSnoozeViewLocked(), nil
	}
	if q.Undoes != 0 && old.rev != q.Undoes {
		return sp.wbSnoozeViewLocked(), errWbSnoozeChanged
	}
	if sp.wbSnoozeTooLateLocked(e, until) {
		return wbSnoozeView{}, errWbSnoozeExpires
	}
	s := wbSnooze{until: until, updatedAt: now.UnixMilli(), rev: sp.wbSnoozes.rev + 1}
	if _, err := sp.db.Exec(`INSERT INTO wb_snoozes(id, until, updated_at, rev) VALUES(?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET until = excluded.until, updated_at = excluded.updated_at, rev = excluded.rev`,
		q.ID, s.until, s.updatedAt, s.rev); err != nil {
		return wbSnoozeView{}, err
	}
	ensureMap(&sp.wbSnoozes.items)
	sp.wbSnoozes.items[q.ID] = s
	sp.wbSnoozesChangedLocked()
	v := sp.wbSnoozeViewLocked()
	v.Replaced = old.until
	return v, nil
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
// the ones whose decision is settled, cannot be put off on every device, or
// would end first, and those nobody has used for a while. It goes by the clock
// each time, so a restart or a sleep misses nothing.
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
		e, err := sp.wbSnoozableLocked(id)
		unfit := wbSnoozeUnfit(err)
		if err != nil && !unfit {
			log.Printf("workbench snooze %s: %v", id, err)
			continue
		}
		// One no longer deferred has an end again, maybe before its time is up.
		if unfit || sp.wbSnoozeTooLateLocked(e, s.until) || max(s.until, s.updatedAt)+wbSnoozeKeep.Milliseconds() < now {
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
	v, err := s.currentSuper().setWbSnooze(q)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, v)
	case errors.Is(err, errWbSnoozeTime):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "snooze_time"})
	case errors.Is(err, errWbSnoozeExpires):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "snooze_expires"})
	case errors.Is(err, errWbSnoozeLocal):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "snooze_local"})
	case errors.Is(err, errWbSnoozeChanged):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "snooze_changed", "wb_snoozes": v})
	case errors.Is(err, errWbSnoozeSettled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "snooze_settled"})
	default:
		log.Printf("save workbench snooze: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "没有保存成功，请稍后重试", "code": "snooze_save"})
	}
}
