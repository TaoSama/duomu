package duomu

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestUsageRemoteCacheCursorSurvivesZeroUsageSeqAcrossRestart(t *testing.T) {
	ctx := context.Background()
	clock := newUsageSilentClock()
	now := clock.Now()

	oldMeter := newTokenMeter(t.TempDir())
	oldMeter.cacheStart = time.Time{}
	oldInstance := oldMeter.instanceID
	record := func(m *tokenMeter, session string, input, read int64) {
		m.mu.Lock()
		m.recordCacheCallLocked(session, now, input, read, 0)
		m.mu.Unlock()
	}
	for i := 0; i < cacheGuardWindow-1; i++ {
		record(oldMeter, "sess-remote", 90, 10)
	}

	curMeter := oldMeter
	var instances []string
	client := fakeUsageNodeClient(func(w http.ResponseWriter, r *http.Request) {
		instances = append(instances, r.URL.Query().Get("instance"))
		(&Server{sysmon: &sysMonitor{meter: curMeter}}).getTokenBuckets(w, r)
	})
	hub := usageHubWithNodeClient(t, client, clock)
	sp := &Super{st: defaultState(), nowFn: clock.Now}
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleWorker, Name: "worker-1"}, true
	}
	hub.s.setSuper(sp)

	hub.syncRemote(ctx, "node-b", now)
	cur := hub.cursor("node-b")
	if cur.seq != 0 || cur.cacheSeq != cacheGuardWindow-1 || cur.instanceID != oldInstance {
		t.Fatalf("cursor after old process = %+v, want seq 0, cacheSeq 19 and old instance", cur)
	}

	curMeter = newTokenMeter(t.TempDir())
	curMeter.cacheStart = time.Time{}
	for i := 0; i < cacheGuardWindow; i++ {
		record(curMeter, "sess-remote", 90, 10)
	}
	hub.syncRemote(ctx, "node-b", now)

	if len(instances) != 2 || instances[1] != oldInstance {
		t.Errorf("second request instance = %v, want old instance %q even when usage seq is zero", instances, oldInstance)
	}
	if views := sp.cacheAlertViews(now); len(views) != 1 {
		t.Fatalf("cache alerts after node restart = %+v, want one; first 19 calls were skipped", views)
	}
}
