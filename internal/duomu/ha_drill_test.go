package duomu

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newDrillRig(t *testing.T) *keysRig {
	t.Helper()
	r := newKeysRig(t)
	r.primary.ha.drillStay, r.primary.ha.drillNodesWait = 300*time.Millisecond, 300*time.Millisecond
	r.ready(t)
	return r
}

// ready is for a drill to start.
func (r *keysRig) ready(t *testing.T) {
	t.Helper()
	r.sync(t)
	r.primary.ha.pollActiveStandbyOnce(t.Context())
}

func (r *keysRig) drill(t *testing.T) (code int, reason any) {
	t.Helper()
	code, body := r.primary.doJSON(t, http.MethodPost, haDrillPath, nil)
	return code, body["reason"]
}

func (r *keysRig) drillEnds(t *testing.T, stage, reason string) HADrill {
	t.Helper()
	var d HADrill
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if len(r.writers(t)) > 1 {
			t.Fatal("both take writes")
		}
		if d = *r.primary.ha.Status().Drill; !d.running() {
			if d.Stage != stage || d.Reason != reason {
				t.Fatalf("%+v, want %s %q", d, stage, reason)
			}
			return d
		}
	}
	t.Fatalf("it does not end: %+v", d)
	return d
}

func TestHADrillGoesThereAndBack(t *testing.T) {
	r := newDrillRig(t)
	must(t, testKVSet(r.primary.ha.db, "live", "before"))
	started := time.Now()
	if code, reason := r.drill(t); code != http.StatusOK {
		t.Fatal(code, reason)
	}
	if code, _ := r.drill(t); code != http.StatusConflict {
		t.Fatal("a second one started", code)
	}
	for !r.standby.ha.AcceptsBusinessWrites() {
		time.Sleep(5 * time.Millisecond)
	}
	must(t, testKVSet(r.standby.ha.db, "live-there", "kept"))
	d := r.drillEnds(t, haDrillDone, "")
	if !d.Went || d.GoMS <= 0 || d.BackMS <= 0 || time.Since(started) < r.primary.ha.drillStay {
		t.Fatalf("%+v after %s", d, time.Since(started))
	}
	r.wantWritable(t, r.primary)
	if a, b := testKVGet(r.primary.ha.db, "live"), testKVGet(r.primary.ha.db, "live-there"); a != "before" || b != "kept" {
		t.Fatalf("%q, %q", a, b)
	}
	restartTestHub(r.primary)
	r.primary.ha.drillStay, r.primary.ha.drillNodesWait = 300*time.Millisecond, 300*time.Millisecond
	must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
	if got := r.primary.ha.Status().Drill; got == nil || got.Stage != haDrillDone {
		t.Fatalf("after a restart: %+v", got)
	}
	r.ready(t)
	if code, reason := r.drill(t); code != http.StatusOK {
		t.Fatal("no second drill:", code, reason)
	}
	r.drillEnds(t, haDrillDone, "")

	r.failover(t, "drill") // by hand, so the page no longer shows how a drill ended
	if got := r.primary.ha.Status().Drill; got != nil {
		t.Fatalf("after another switch: %+v", got)
	}
}

func TestHADrillDoesNotStart(t *testing.T) {
	r := newDrillRig(t)
	p := r.primary
	warm := func(change func(*WarmStandby)) func() {
		return func() {
			p.ha.mu.Lock()
			defer p.ha.mu.Unlock()
			change(p.ha.activeWarmLocked())
		}
	}
	for _, c := range []struct {
		reason    string
		set, undo func()
	}{
		{haDrillBehind, warm(func(w *WarmStandby) { w.Synced = false }), warm(func(w *WarmStandby) { w.Synced = true })},
		{haDrillUnreachable, warm(func(w *WarmStandby) { w.Reachable = false }), warm(func(w *WarmStandby) { w.Reachable = true })},
		{haDrillUpgrade, func() { must(t, p.srv.claimUpgradeRun("run", "v1", 0)) }, func() { p.srv.upgradeRun.cur.Until = time.Time{} }},
	} {
		c.set()
		if code, reason := r.drill(t); code != http.StatusConflict || reason != c.reason || p.ha.drill != nil {
			t.Errorf("%s: %d %v", c.reason, code, reason)
		}
		c.undo()
	}
	r.wantWritable(t, p)
}

func TestHAWorkThatADrillWouldCut(t *testing.T) {
	sp, err := openTestSuper(t, &Server{home: t.TempDir()}, t.TempDir())
	must(t, err)
	busy := func(want bool, why string) {
		t.Helper()
		if got, err := sp.aiWorkRunning(t.Context()); err != nil || got != want {
			t.Errorf("%s: %v %v", why, got, err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := sp.db.Exec(query, args...)
		must(t, err)
	}
	busy(false, "nothing")
	addWorker(sp, &Worker{Name: "other", Thread: mainThread, Status: "working"})
	busy(false, "a worker of the main chat")
	w := &Worker{Name: "ai", Thread: extThreadPrefix + "larkx:c1", Status: "working"}
	addWorker(sp, w)
	busy(true, "an /ai assistant works")
	sp.mu.Lock()
	w.Status = "idle"
	sp.mu.Unlock()
	busy(false, "it is idle")
	for _, c := range []struct{ data, why string }{
		{`{"id":"c1","confirms":[{"approved":true}]}`, "an approved action"},
		{`{"id":"c1","topics":{"t":{"confirm_states":[{"state":"claimed"}]}}}`, "an action in a topic runs"},
	} {
		exec("INSERT OR REPLACE INTO ext_convs(id,ext,last_at,data) VALUES('c1','larkx',1,?)", c.data)
		busy(true, c.why)
	}
	exec(`UPDATE ext_convs SET data='{"id":"c1","confirms":[{}]}'`)
	busy(false, "one that waits for an answer")
	exec("INSERT INTO ext_outbox(ref,conv,at,state,data) VALUES('r','c1',1,'pending','{}')")
	busy(true, "a message on its way")
}

// Whatever fails, the primary comes back on its own if it can, and is never
// forced to.
func TestHADrillFails(t *testing.T) {
	t.Run("on the way there", func(t *testing.T) {
		r := newDrillRig(t)
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if !sendsLastData(req) {
				return false
			}
			http.Error(w, "no", http.StatusBadGateway)
			return true
		}
		if code, reason := r.drill(t); code != http.StatusOK {
			t.Fatal(code, reason)
		}
		if d := r.drillEnds(t, haDrillDone, haDrillSwitch); d.Went {
			t.Fatalf("%+v", d)
		}
		r.wantWritable(t, r.primary)
	})
	t.Run("computers do not come", func(t *testing.T) {
		r := newDrillRig(t)
		must(t, r.primary.ha.startDrill(t.Context()))
		r.primary.ha.setDrill(func(d *HADrill) { d.Nodes = 2 })
		if d := r.drillEnds(t, haDrillDone, haDrillNodes); d.Missing != 2 {
			t.Fatalf("%+v", d)
		}
		r.wantWritable(t, r.primary)
	})
	t.Run("the standby is away for a while", func(t *testing.T) {
		r := newDrillRig(t)
		var away atomic.Bool
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if away.Load() {
				http.Error(w, "", http.StatusBadGateway)
			}
			return away.Load()
		}
		r.primary.ha.drillStay = time.Second
		must(t, r.primary.ha.startDrill(t.Context()))
		for !r.standby.ha.AcceptsBusinessWrites() || r.primary.ha.Status().Drill.Stage == haDrillGo {
			time.Sleep(5 * time.Millisecond)
		}
		away.Store(true)
		for r.primary.ha.Status().Drill.RetryFrom.IsZero() {
			time.Sleep(20 * time.Millisecond)
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatal("the primary writes without an answer")
			}
		}
		if !r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("the standby does not go on")
		}
		retryFrom := r.primary.ha.Status().Drill.RetryFrom
		if _, err := r.primary.ha.TriggerFailover(t.Context(), "failback"); err != errHASwitchBusy {
			t.Fatalf("manual switch during drill retry: %v", err)
		}
		away.Store(false)
		r.drillEnds(t, haDrillDone, r.primary.ha.Status().Drill.Reason)
		if elapsed := time.Since(retryFrom); elapsed < haDrillRetry {
			t.Fatalf("retried after %v, want at least %v", elapsed, haDrillRetry)
		}
		r.wantWritable(t, r.primary)
	})
}

// A primary that was restarted anywhere in a drill goes on with it.
func TestHADrillAfterARestart(t *testing.T) {
	for _, stage := range []string{haDrillGo, haDrillCheck, haDrillStaying, haDrillBack, haDrillCheckBack} {
		for _, there := range []bool{false, true} {
			if there == (stage == haDrillCheckBack) && stage != haDrillGo {
				continue
			}
			name := stage
			if there {
				name += " there"
			}
			t.Run(name, func(t *testing.T) {
				r := newDrillRig(t)
				if there {
					r.failover(t, "drill")
				}
				p := r.primary
				p.ha.mu.Lock()
				p.ha.drill = &HADrill{Stage: stage, Went: there, StayUntil: p.ha.now()}
				err := p.ha.saveLocalStateLocked()
				p.ha.mu.Unlock()
				must(t, err)
				restartTestHub(p)
				p.ha.drillStay, p.ha.drillNodesWait = 0, 0
				must(t, p.ha.ArbitrateLeaseOnce(t.Context()))
				p.ha.resumeDrill(t.Context())
				reason := ""
				if stage == haDrillGo {
					reason = haDrillSwitch
				}
				r.drillEnds(t, haDrillDone, reason)
				if w := strings.Join(r.writers(t), " "); w != "hub-primary" {
					t.Fatalf("%q write", w)
				}
			})
		}
	}
}
