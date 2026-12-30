package duomu

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestHAStandbyPullPlan(t *testing.T) {
	const interval = haStandbySyncInterval
	now := time.Now()
	var p standbyPullPlan
	if !p.due(now, 1) {
		t.Fatal("no pull at the start")
	}
	p.done(now, 1, true, interval)
	if p.due(now.Add(interval-time.Second), 1) || !p.due(now.Add(interval), 1) {
		t.Error("not once in an interval")
	}
	if !p.due(now.Add(time.Second), 2) {
		t.Error("waits after a switch")
	}
	for i, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, interval, interval} {
		p.done(now, 1, false, interval)
		if got := p.next.Sub(now); got != want {
			t.Errorf("failure %d: again after %s, want %s", i+1, got, want)
		}
	}
	p.done(now, 1, true, interval)
	p.done(now, 1, false, interval)
	if got := p.next.Sub(now); got != haStandbyRetryInterval {
		t.Errorf("after a success the first failure waits %s", got)
	}
	for range 6 {
		p.done(now, 1, false, interval)
	}
	p.done(now, 2, false, interval)
	if got := p.next.Sub(now); got != haStandbyRetryInterval {
		t.Errorf("after a switch the first failure waits %s", got)
	}
}

// A sync whose result cannot be saved is lost with a restart, so it is tried
// again soon, both with a new snapshot and with an unchanged one.
func TestHAStandbyRetriesASyncThatIsNotSaved(t *testing.T) {
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
	standby := newTestHAHub(t, "standby", "s-tok", HAOptions{Standby: true, PrimaryURL: primary.ts.URL, PeerToken: "peer"})
	var plan standbyPullPlan
	now := time.Now()
	lag := 0
	pull := func(what string, want time.Duration) {
		t.Helper()
		standby.nowVal = standby.nowVal.Add(100 * time.Second)
		if lag += 100; want == haStandbySyncInterval {
			lag = 0
		}
		plan.next = now
		standby.ha.standbyPullWhenDue(t.Context(), primary.ts.URL, &plan, func() time.Time { return now })
		if got := plan.next.Sub(now); got != want {
			t.Errorf("%s: again after %s, want %s", what, got, want)
		}
		health, _, err := primary.ha.queryConfirmedPeerHealth(t.Context(), WarmStandby{URL: standby.ts.URL, PeerToken: "peer"})
		if err != nil {
			t.Fatal(err)
		}
		if health.SyncLagSec != lag {
			t.Errorf("%s: reports a lag of %d s, want %d", what, health.SyncLagSec, lag)
		}
	}
	pull("saved", haStandbySyncInterval)

	state := standby.ha.localStatePath()
	saved := state + ".saved"
	must(t, os.Rename(state, saved))
	must(t, os.Mkdir(state, 0o700)) // nothing can be saved there
	pull("unchanged but not saved", haStandbyRetryInterval)
	must(t, testKVSet(primary.ha.db, "key", "new"))
	pull("new but not saved", 2*haStandbyRetryInterval)
	must(t, os.Remove(state))
	must(t, os.Rename(saved, state))
	pull("saved again", haStandbySyncInterval)
}

// A switch that is planned loses nothing, however old the standby's last
// snapshot is: what was written since goes over before the other side takes over.
func TestHAPlannedSwitchTakesWhatWasWrittenSinceTheLastSync(t *testing.T) {
	for _, action := range []string{"drill", "promote"} {
		t.Run(action, func(t *testing.T) {
			primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
			standby := newTestHAHub(t, "standby", "s-tok", HAOptions{Standby: true, PrimaryURL: primary.ts.URL, PeerToken: "peer"})
			write := func(h *testHAHub, key string) {
				t.Helper()
				if code, body := h.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": key, "val": "kept"}); code != http.StatusOK {
					t.Fatalf("write %s: %d %v", key, code, body)
				}
			}
			has := func(h *testHAHub, key string) {
				t.Helper()
				h.ha.mu.RLock()
				defer h.ha.mu.RUnlock()
				if testKVGet(h.ha.db, key) != "kept" {
					t.Errorf("after %s: %s is lost", action, key)
				}
			}
			later := func(d time.Duration) {
				primary.nowVal, standby.nowVal = primary.nowVal.Add(d), standby.nowVal.Add(d)
				primary.ha.pollActiveStandbyOnce(context.Background())
			}
			if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "standby", "url": standby.ts.URL, "enable": true}); code != http.StatusOK {
				t.Fatalf("add standby: %d %v", code, body)
			}

			// Just before the next pull, which is every five minutes.
			later(299 * time.Second)
			if st := primary.ha.Status(); st.Sys != "healthy" {
				t.Errorf("%s between two pulls", st.Sys)
			}
			write(primary, "since_last_sync")
			if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action}); code != http.StatusOK {
				t.Fatalf("%s: %d %v", action, code, body)
			}
			has(standby, "since_last_sync")

			write(standby, "while_switched")
			if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"}); code != http.StatusOK {
				t.Fatalf("failback: %d %v", code, body)
			}
			has(primary, "since_last_sync")
			has(primary, "while_switched")
		})
	}
}
