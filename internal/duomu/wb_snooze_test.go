package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type snoozeHub struct {
	*Super
	t   *testing.T
	at  time.Time
	mux *http.ServeMux
}

func newSnoozeHub(t *testing.T) *snoozeHub {
	t.Helper()
	sp, _, _ := newExtTestHub(t)
	sp.s.ext = &extHost{sets: map[string]ExtSetting{featureWorkbench: {ID: featureWorkbench, Enabled: true}}}
	d := &snoozeHub{Super: sp, t: t, at: time.Now().Truncate(time.Millisecond), mux: http.NewServeMux()}
	sp.nowFn = func() time.Time { return d.at }
	if err := sp.loadWbSnoozes(); err != nil {
		t.Fatal(err)
	}
	sp.s.token = "test-tok"
	sp.s.wbRoutes(d.mux)
	return d
}

func (d *snoozeHub) ask() string {
	d.t.Helper()
	e, _, err := d.reply(mainThread, "选部署方式", "", []string{"灰度", "全量"}, false, nil, nil, "", "", "")
	if err != nil {
		d.t.Fatal(err)
	}
	return e.ID
}

func (d *snoozeHub) send(token string, body any, want int) wbSnoozeView {
	d.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		d.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/wb/snooze", strings.NewReader(string(raw)))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, r)
	if w.Code != want {
		d.t.Fatalf("%s = %d, want %d: %s", raw, w.Code, want, w.Body)
	}
	var v wbSnoozeView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		d.t.Fatal(err)
	}
	return v
}

func (d *snoozeHub) post(body map[string]any, want int) wbSnoozeView {
	d.t.Helper()
	return d.send("test-tok", body, want)
}

// seen is what a device gets, from the full and the compact snapshot alike.
func (d *snoozeHub) seen(id string) (wbSnoozeItem, bool) {
	d.t.Helper()
	full, compact := d.s.superStateSnapshot(false, false, &routerListResult{}).WbSnoozes, d.s.superCompactState(false).WbSnoozes
	if full.Rev != compact.Rev || full.Items[id] != compact.Items[id] {
		d.t.Fatalf("snapshots differ: %+v, %+v", full, compact)
	}
	item, ok := full.Items[id]
	return item, ok
}

func (d *snoozeHub) stored() int {
	d.t.Helper()
	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM wb_snoozes`).Scan(&n); err != nil {
		d.t.Fatal(err)
	}
	return n
}

func TestWbSnoozeComesDueByTheHubsClock(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	ch, stop := d.subscribe()
	defer stop()
	v := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK)
	until := d.at.Add(time.Hour).UnixMilli()
	if v.Items[id] != (wbSnoozeItem{Until: until}) {
		t.Fatalf("saved %+v, want until %d", v, until)
	}
	select {
	case <-ch:
	default:
		t.Fatal("other devices were not told")
	}
	d.sweepWbSnoozes()
	select {
	case <-ch:
		t.Fatal("told before it is due")
	default:
	}
	// Asleep past the time, then the next tick.
	d.at = d.at.Add(5 * time.Hour)
	d.sweepWbSnoozes()
	select {
	case <-ch:
	default:
		t.Fatal("coming due was not announced")
	}
	if item, ok := d.seen(id); !ok || !item.Due || item.Until != until {
		t.Fatalf("due item = %+v, %v", item, ok)
	}
	rev := d.wbSnoozes.rev
	d.sweepWbSnoozes()
	if d.wbSnoozes.rev != rev {
		t.Fatal("announced twice")
	}
	// Long unused, the record goes even if nobody ever answers.
	d.at = d.at.Add(wbSnoozeKeep)
	d.sweepWbSnoozes()
	if d.stored() != 0 {
		t.Fatal("an old record was kept")
	}
}

func TestWbSnoozeLastRequestStands(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	first := d.post(map[string]any{"id": id, "for_sec": 7200}, http.StatusOK)
	second := d.post(map[string]any{"id": id, "until": d.at.Add(time.Hour).UnixMilli()}, http.StatusOK)
	if second.Rev <= first.Rev {
		t.Fatalf("rev %d after %d", second.Rev, first.Rev)
	}
	if item, _ := d.seen(id); item.Until != d.at.Add(time.Hour).UnixMilli() {
		t.Fatalf("kept %+v", item)
	}
	d.post(map[string]any{"id": id, "cancel": true}, http.StatusOK)
	if _, ok := d.seen(id); ok {
		t.Fatal("still put off after cancelling")
	}
	// An old browser's copy replaces neither a cancellation nor a newer time.
	old := map[string]any{"id": id, "until": d.at.Add(2 * time.Hour).UnixMilli(), "migrate": true}
	d.post(old, http.StatusOK)
	if _, ok := d.seen(id); ok {
		t.Fatal("migration undid a cancellation")
	}
	d.post(map[string]any{"id": id, "for_sec": 60}, http.StatusOK)
	d.post(old, http.StatusOK)
	if item, _ := d.seen(id); item.Until != d.at.Add(time.Minute).UnixMilli() {
		t.Fatalf("migration replaced a newer time: %+v", item)
	}
	fresh := d.ask()
	old["id"] = fresh
	d.post(old, http.StatusOK)
	if _, ok := d.seen(fresh); !ok {
		t.Fatal("migration was not saved")
	}
}

func TestWbSnoozeEndsWithItsDecision(t *testing.T) {
	d := newSnoozeHub(t)
	id, idle := d.ask(), d.ask()
	for _, k := range []string{id, idle} {
		d.post(map[string]any{"id": k, "for_sec": 3600}, http.StatusOK)
	}
	d.mu.Lock()
	d.st.Dismissed = map[string]bool{id: true, idle: true}
	d.mu.Unlock()
	d.unanswered = map[string]time.Time{}
	ext := d.s.ext
	d.s.ext = nil // no extension takes part in this tick
	d.tick(t.Context())
	d.s.ext = ext
	if _, ok := d.seen(id); ok || d.stored() != 0 {
		t.Fatalf("a settled decision kept its record (%d stored)", d.stored())
	}
	d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusConflict)
	d.post(map[string]any{"id": "e999", "for_sec": 3600}, http.StatusConflict)
	if d.stored() != 0 {
		t.Fatal("saved for a decision that is not open")
	}
}

func TestWbSnoozeSurvivesRestart(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	rev := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK).Rev
	d.flush()
	st, err := loadState(d.db)
	if err != nil {
		t.Fatal(err)
	}
	d.at = d.at.Add(time.Second)
	next := &Super{s: d.s, db: d.db, dir: d.dir, st: st, subs: map[chan struct{}]bool{}, nowFn: d.nowFn}
	if err := next.loadWbSnoozes(); err != nil {
		t.Fatal(err)
	}
	next.sweepWbSnoozes()
	if v := next.wbSnoozeViewLocked(); v.Items[id].Until == 0 || v.Items[id].Due || v.Rev <= rev {
		t.Fatalf("after a restart: %+v (rev before %d)", v, rev)
	}
}

func TestWbSnoozeRefusals(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	good := map[string]any{"id": id, "for_sec": 3600}
	d.send("", good, http.StatusUnauthorized)
	d.send("wrong", good, http.StatusUnauthorized)
	now := d.at.UnixMilli()
	for _, body := range []map[string]any{
		{"id": id},
		{"id": id, "for_sec": -1},
		{"id": id, "for_sec": int64(1) << 62},
		{"id": id, "until": now},
		{"id": id, "until": now - 1000},
		{"id": id, "until": d.at.Add(wbSnoozeMax + time.Second).UnixMilli()},
		{"id": id, "for_sec": 60, "until": now + 1000},
		{"id": id, "for_sec": 60, "cancel": true},
		{"id": id, "for_sec": 60, "migrate": true},
	} {
		d.post(body, http.StatusBadRequest)
	}
	if d.stored() != 0 {
		t.Fatal("a refused request was saved")
	}

	// What could not be written is not shown either.
	d.post(good, http.StatusOK)
	if _, err := d.db.Exec(`CREATE TRIGGER fail_snooze BEFORE UPDATE ON wb_snoozes BEGIN SELECT RAISE(ABORT, 'forced'); END`); err != nil {
		t.Fatal(err)
	}
	d.post(map[string]any{"id": id, "for_sec": 60}, http.StatusServiceUnavailable)
	if item, _ := d.seen(id); item.Until != d.at.Add(time.Hour).UnixMilli() {
		t.Fatalf("a failed save changed the snapshot: %+v", item)
	}
}

func TestWbSnoozeReadOnlyHub(t *testing.T) {
	h := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true})
	db := h.ha.db
	sp := &Super{s: h.srv, db: db, dir: h.dir, st: &State{Workers: map[string]*Worker{}}, subs: map[chan struct{}]bool{}}
	h.srv.setSuper(sp)
	if _, err := sp.setWbSnooze(wbSnoozeRequest{ID: "e1", ForSec: 60}); err == nil || err == errWbSnoozeSettled {
		t.Fatalf("a standby accepted a write: %v", err)
	}
}

func TestWbSnoozeReachesTheStandby(t *testing.T) {
	h := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true})
	old := &Super{s: h.srv, dir: h.dir, db: h.ha.db}
	if err := old.acquireHubLiveLock(); err != nil {
		t.Fatal(err)
	}
	defer old.releaseHubLiveLock()
	h.srv.setSuper(old)
	until := time.Now().Add(time.Hour).UnixMilli()
	if _, err := h.ha.db.Exec(`INSERT INTO wb_snoozes(id, until, updated_at) VALUES('e1', ?, ?)`, until, until); err != nil {
		t.Fatal(err)
	}
	path, _, sha, cleanup, err := h.ha.buildConsistentDBSnapshotFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := h.srv.reloadFromHASnapshotWithSHA(path, sha); err != nil {
		t.Fatal(err)
	}
	next := h.srv.sup
	defer next.releaseHubLiveLock()
	next.stopSearchBackfill()
	<-next.searchBackfillDone
	if got := next.wbSnoozeViewLocked().Items["e1"].Until; got != until {
		t.Fatalf("standby has until %d, want %d", got, until)
	}
}
