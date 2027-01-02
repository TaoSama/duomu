package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	sp.s.setExt(&extHost{sets: map[string]ExtSetting{featureWorkbench: {ID: featureWorkbench, Enabled: true}}})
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

// check asks for an acknowledgement, which never expires.
func (d *snoozeHub) check() string {
	d.t.Helper()
	e, _, err := d.reply(mainThread, "看一下部署结果", "", nil, true, nil, nil, "", "", "")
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
	return item, ok && item.Until > 0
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
	id := d.check()
	ch, stop := d.subscribe()
	defer stop()
	v := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK)
	until := d.at.Add(time.Hour).UnixMilli()
	if item := v.Items[id]; item.Until != until || item.Due {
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
	ext := d.s.currentExt()
	d.s.setExt(nil) // no extension takes part in this tick
	d.tick(t.Context())
	d.s.setExt(ext)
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
	if _, err := h.ha.db.Exec(`INSERT INTO wb_snoozes(id, until, updated_at, rev) VALUES('e1', ?, ?, 1)`, until, until); err != nil {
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
	next := h.srv.currentSuper()
	defer next.releaseHubLiveLock()
	next.stopSearchBackfill()
	<-next.searchBackfillDone
	if got := next.wbSnoozeViewLocked().Items["e1"].Until; got != until {
		t.Fatalf("standby has until %d, want %d", got, until)
	}
}

// An agent waits on a dialog or a required choice, so neither is put off on
// every device; a mark left from before one became that is let go.
func TestWbSnoozeNeverHidesWhatAnAgentWaitsOn(t *testing.T) {
	for name, wait := range map[string]func(*Super, *Entry){
		"dialog": func(sp *Super, e *Entry) {
			sp.st.Workers["w1"] = &Worker{Name: "w1", PaneID: "p1", Status: "blocked"}
			e.Ref, e.Ask = "w1", &DialogAsk{Pane: "p1", Choices: []string{"Yes", "No"}}
		},
		"required choice": func(sp *Super, e *Entry) {
			e.Ref, e.Tone = "run", "leader-decision"
			sp.leaders.runs = map[string]leaderRun{"run": {State: "waiting_human", Decision: e.ID}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newSnoozeHub(t)
			id := d.ask()
			d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK)
			d.mu.Lock()
			ensureMap(&d.st.Workers)
			for _, e := range d.st.Entries {
				if e.ID == id {
					wait(d.Super, e)
				}
			}
			if got := d.decisionLocked(id); got == nil || got.Status != decisionOpen || got.Kind != kindDialog && !got.RequireChoice {
				t.Fatalf("fixture is %+v", got)
			}
			d.mu.Unlock()
			d.sweepWbSnoozes()
			if _, ok := d.seen(id); ok || d.stored() != 0 {
				t.Fatal("still put off on every device")
			}
			until := d.at.Add(time.Hour).UnixMilli()
			d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusConflict)
			d.post(map[string]any{"id": id, "until": until, "migrate": true}, http.StatusConflict)
			if d.stored() != 0 {
				t.Fatal("a refused request was saved")
			}
			d.post(map[string]any{"id": id, "cancel": true}, http.StatusOK)
		})
	}
}

func TestWbSnoozeUndoTakesBackOnlyItsOwnWrite(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	until := d.at.Add(time.Hour).UnixMilli()
	save := func() int64 {
		return d.post(map[string]any{"id": id, "until": until}, http.StatusOK).Items[id].Rev
	}
	first, second := save(), save() // two devices picking the same time
	if first == 0 || second <= first {
		t.Fatalf("revs %d, %d", first, second)
	}
	d.post(map[string]any{"id": id, "cancel": true, "undoes": first}, http.StatusConflict)
	if item, _ := d.seen(id); item.Until != until || item.Rev != second {
		t.Fatalf("an older undo changed it: %+v", item)
	}
	d.at = d.at.Add(-time.Hour) // a clock set back must not reuse a rev
	if err := d.loadWbSnoozes(); err != nil {
		t.Fatal(err)
	}
	if third := save(); third <= second {
		t.Fatalf("rev %d after %d", third, second)
	} else {
		d.post(map[string]any{"id": id, "cancel": true, "undoes": third}, http.StatusOK)
	}
	if _, ok := d.seen(id); ok {
		t.Fatal("not undone")
	}
}

func TestWbSnoozeCancelOutlastsAnOldBrowsersCopy(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.check()
	old := map[string]any{"id": id, "until": d.at.Add(8 * 24 * time.Hour).UnixMilli(), "migrate": true}
	v := d.post(map[string]any{"id": id, "cancel": true}, http.StatusOK)
	if item, ok := v.Items[id]; !ok || item.Until != 0 || item.Due {
		t.Fatalf("devices are not told it was cancelled: %+v", v)
	}
	d.at = d.at.Add(7*24*time.Hour + time.Minute)
	d.sweepWbSnoozes()
	d.post(old, http.StatusOK)
	if _, ok := d.seen(id); ok {
		t.Fatal("an old copy put a cancelled item off again")
	}
	if wbSnoozeKeep <= wbSnoozeMax {
		t.Fatal("a copy may outlive the record of its cancellation")
	}
}

func TestWbSnoozeEndsBeforeTheQuestionDoes(t *testing.T) {
	d := newSnoozeHub(t)
	id, check := d.ask(), d.check()
	d.mu.Lock()
	var end *time.Time
	for _, p := range d.pendingForScopeLocked(d.at, true) {
		if p.ID == id {
			end = p.ExpiresAt
		} else if p.ExpiresAt != nil {
			t.Errorf("%s is said to expire", p.ID)
		}
	}
	d.mu.Unlock()
	if end == nil {
		t.Fatal("the page is not told when it expires")
	}
	for _, body := range []map[string]any{
		{"id": id, "until": end.UnixMilli()},
		{"id": id, "until": end.UnixMilli() + 1, "migrate": true},
		{"id": id, "for_sec": int64(wbSnoozeMax / time.Second)},
	} {
		d.post(body, http.StatusBadRequest)
	}
	d.post(map[string]any{"id": id, "until": end.UnixMilli() - 1}, http.StatusOK)
	d.post(map[string]any{"id": check, "for_sec": int64(wbSnoozeMax / time.Second)}, http.StatusOK)
}

// A deferred question does not expire, so any time up to the limit will do;
// once it is back on the clock, a time past its end no longer hides it.
func TestWbSnoozeFollowsADeferredQuestionsEnd(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	month := map[string]any{"id": id, "for_sec": int64(wbSnoozeMax / time.Second)}
	d.post(month, http.StatusBadRequest)
	if status, _, err := d.setDeferredPending(id, true); err != nil || status != http.StatusOK {
		t.Fatalf("defer: %v, %v", status, err)
	}
	d.post(month, http.StatusOK)
	d.sweepWbSnoozes()
	if _, ok := d.seen(id); !ok {
		t.Fatal("not put off")
	}
	if status, _, err := d.setDeferredPending(id, false); err != nil || status != http.StatusOK {
		t.Fatalf("resume: %v, %v", status, err)
	}
	d.sweepWbSnoozes()
	if _, ok := d.seen(id); ok {
		t.Fatal("hidden until after it expires")
	}
}

// A page that missed another device's cancel must not undo back to the time
// that was cancelled, so the hub says what a save replaced.
func TestWbSnoozeSaysWhatItReplaced(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	if v := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK); v.Replaced != 0 {
		t.Fatalf("replaced %d", v.Replaced)
	}
	if v := d.post(map[string]any{"id": id, "for_sec": 7200}, http.StatusOK); v.Replaced != d.at.Add(time.Hour).UnixMilli() {
		t.Fatalf("replaced %d", v.Replaced)
	}
	d.post(map[string]any{"id": id, "cancel": true}, http.StatusOK)
	if v := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK); v.Replaced != 0 {
		t.Fatalf("a cancelled time came back: %d", v.Replaced)
	}
}

func TestWbSnoozeUndoGoesByTheHubsClock(t *testing.T) {
	d := newSnoozeHub(t)
	id := d.ask()
	d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK)
	d.at = d.at.Add(2 * time.Hour)
	v := d.post(map[string]any{"id": id, "for_sec": 3600}, http.StatusOK)
	d.post(map[string]any{"id": id, "until": v.Replaced, "undoes": v.Items[id].Rev}, http.StatusOK)
	if _, ok := d.seen(id); ok {
		t.Fatal("still put off")
	}
}

func TestWbSnoozeOpensAnEarlierTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE wb_snoozes;
		CREATE TABLE wb_snoozes (id TEXT PRIMARY KEY, until INTEGER NOT NULL, updated_at INTEGER NOT NULL);
		INSERT INTO wb_snoozes VALUES('e1', 5, 5)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 {
		if db, err = openDB(path); err != nil {
			t.Fatal(err)
		}
		sp := &Super{db: db, nowFn: time.Now}
		err = sp.loadWbSnoozes()
		db.Close()
		if err != nil || sp.wbSnoozes.items["e1"] != (wbSnooze{until: 5, updatedAt: 5}) {
			t.Fatalf("loaded %+v, %v", sp.wbSnoozes.items, err)
		}
	}
}
