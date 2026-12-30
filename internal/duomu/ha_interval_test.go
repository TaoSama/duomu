package duomu

import (
	"context"
	"net/http"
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

			// Just before the next pull.
			later(haStandbySyncInterval - time.Second)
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
