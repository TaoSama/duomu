package duomu

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCacheGuardBrokenSequenceAlertsRouter(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.cacheGuard.owner = func(_ context.Context, _, session string) (cacheOwner, bool) {
		if session == "sess-unmanaged" {
			return cacheOwner{}, false
		}
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}

	seq := int64(0)
	observe := func(session string, input, read int64) {
		seq++
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: seq, Session: session, Input: input, CacheRead: read,
		}})
	}

	for i := 0; i < cacheGuardWindow-1; i++ {
		observe("sess-broken", 90, 10)
	}
	if views := sp.resourceAlertViews(now); len(views) != 0 {
		t.Fatalf("alert after %d calls = %+v, want none", cacheGuardWindow-1, views)
	}

	observe("sess-broken", 90, 10) // 20th consecutive low call
	views := sp.resourceAlertViews(now)
	if len(views) != 1 || views[0].Kind != "cache_low" || views[0].MachineID != "hub" {
		t.Fatalf("resource alerts = %+v, want one hub cache_low", views)
	}
	tag := cacheAlertTag(cacheSessionKey{Session: "sess-broken"})
	if !sp.alertTagStillLive(tag, now) {
		t.Fatal("cache alert tag should be live before recovery")
	}
	if !sp.muteCacheAlerts("", now) || sp.alertTagStillLive(tag, now) {
		t.Fatal("muted cache alert tag must stop a queued notification")
	}
	sp.cacheGuard.mu.Lock()
	sp.cacheGuard.sessions[cacheSessionKey{Session: "sess-broken"}].mutedUntil = time.Time{}
	sp.cacheGuard.mu.Unlock()

	observe("sess-broken", 2, 198)
	if sp.alertTagStillLive(tag, now) {
		t.Fatal("recovered cache alert tag must stop a queued notification")
	}
	if views := sp.resourceAlertViews(now); len(views) != 0 {
		t.Fatalf("alerts after recovery = %+v, want none", views)
	}

	for i := 0; i < cacheGuardWindow+5; i++ {
		observe("sess-healthy", 2, 198)
	}
	if views := sp.resourceAlertViews(now); len(views) != 0 {
		t.Fatalf("healthy sequence created an alert: %+v", views)
	}

	for i := 0; i < cacheGuardWindow; i++ {
		observe("sess-unmanaged", 90, 10)
	}
	if views := sp.resourceAlertViews(now); len(views) != 0 {
		t.Fatalf("unmanaged session created an alert: %+v", views)
	}
}

func TestCacheGuardWorkerAlertNamesSessionAndAdvice(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.st.Workers["worker-1"] = &Worker{
		Name: "worker-1", Kind: "claude", Machine: "", Session: "sess-worker",
	}

	for i := 0; i < cacheGuardWindow; i++ {
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: int64(i + 1), Session: "sess-worker", Input: 90, CacheRead: 10,
		}})
	}

	views := sp.resourceAlertViews(now)
	if len(views) != 1 {
		t.Fatalf("resource alerts = %+v, want one worker alert", views)
	}
	if !strings.Contains(views[0].Summary, "worker-1") ||
		!strings.Contains(views[0].Summary, "sess-wor") ||
		!strings.Contains(views[0].Summary, "10%") {
		t.Fatalf("worker alert does not identify session and advice: %+v", views[0])
	}
	for _, want := range []string{"hub", cacheGuardAdvice} {
		if !strings.Contains(views[0].Reason, want) {
			t.Errorf("resource reason %q does not include %q", views[0].Reason, want)
		}
	}
}

func TestCacheGuardIdleDoesNotExpireStreakOrAlert(t *testing.T) {
	start := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, start)
	current := start
	sp.nowFn = func() time.Time { return current }
	sp.cacheGuard.owner = func(_ context.Context, _, session string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}
	seq := int64(0)
	observe := func(session string) {
		seq++
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: seq, Session: session, Input: 90, CacheRead: 10,
		}})
	}

	for i := 0; i < cacheGuardWindow-1; i++ {
		observe("sess-streak")
	}
	for i := 0; i < cacheGuardWindow; i++ {
		observe("sess-alert")
	}
	if got := len(sp.cacheAlertViews(current)); got != 1 {
		t.Fatalf("alerts before idle = %d, want 1", got)
	}

	current = current.Add(31 * time.Minute)
	sp.finishCacheGuardPass()
	if !sp.alertTagStillLive(cacheAlertTag(cacheSessionKey{Session: "sess-alert"}), current) {
		t.Fatal("idle period must not invalidate an active alert without a healthy call or session removal")
	}
	observe("sess-streak")

	views := sp.cacheAlertViews(current)
	if len(views) != 2 {
		t.Fatalf("alerts after idle and next low call = %+v, want preserved streak alert plus existing alert", views)
	}
}

func TestCacheGuardFinishedWorkerIsRemovedOnPass(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.st.Workers["worker-1"] = &Worker{
		Name: "worker-1", Kind: "claude", Machine: "", Session: "sess-worker",
	}
	for i := 0; i < cacheGuardWindow; i++ {
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: int64(i + 1), Session: "sess-worker", Input: 90, CacheRead: 10,
		}})
	}
	if views := sp.cacheAlertViews(now); len(views) != 1 {
		t.Fatalf("alerts before worker end = %+v, want one", views)
	}

	sp.st.Workers["worker-1"].Ended = true
	sp.finishCacheGuardPass()
	if views := sp.cacheAlertViews(now); len(views) != 0 {
		t.Fatalf("alerts after worker end = %+v, want none", views)
	}
}

func TestCacheGuardHealthyThenLowInOneBatchStartsNewStreak(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}
	call := func(seq int64, input, read int64) cacheCallEvent {
		return cacheCallEvent{Seq: seq, Session: "sess-router", Input: input, CacheRead: read}
	}
	sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{call(1, 90, 10)})
	sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{
		call(2, 2, 198),
		call(3, 90, 10),
	})

	sp.cacheGuard.mu.Lock()
	defer sp.cacheGuard.mu.Unlock()
	st := sp.cacheGuard.sessions[cacheSessionKey{Session: "sess-router"}]
	if st == nil || st.lowStreak != 1 {
		t.Fatalf("state after healthy-then-low batch = %+v, want one new low call", st)
	}
}

func TestCacheGuardEndedWorkerDoesNotResumeWithOldStreak(t *testing.T) {
	for _, mode := range []string{"ended", "removed", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
			sp := newActivityTestSuper(t, now)
			first := &Worker{Name: "worker-1", Kind: "claude", Machine: "", Session: "sess-resume"}
			sp.st.Workers[first.Name] = first
			for i := 0; i < cacheGuardWindow-1; i++ {
				sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
					Seq: int64(i + 1), Session: first.Session, Input: 90, CacheRead: 10,
				}})
			}

			switch mode {
			case "ended":
				first.Ended = true
			case "removed":
				delete(sp.st.Workers, first.Name)
			case "replaced":
				delete(sp.st.Workers, first.Name)
				sp.st.Workers[first.Name] = &Worker{
					Name: first.Name, Kind: "claude", Machine: "", Session: first.Session,
				}
			}
			sp.finishCacheGuardPass()
			if mode != "replaced" {
				sp.st.Workers["worker-2"] = &Worker{
					Name: "worker-2", Kind: "claude", Machine: "", Session: first.Session,
				}
			}

			sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
				Seq: cacheGuardWindow, Session: first.Session, Input: 90, CacheRead: 10,
			}})
			if views := sp.cacheAlertViews(now); len(views) != 0 {
				t.Fatalf("resumed worker alerted from its old streak: %+v", views)
			}
		})
	}
}

func TestCacheGuardWorkerReplacedBeforeAlertCommitDoesNotAlert(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.st.Workers["worker-1"] = &Worker{
		Name: "worker-1", Kind: "claude", Machine: "", Session: "sess-resume",
	}
	resolutions := 0
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		resolutions++
		if resolutions == 1 {
			sp.mu.Lock()
			delete(sp.st.Workers, "worker-1")
			sp.st.Workers["worker-2"] = &Worker{
				Name: "worker-2", Kind: "claude", Machine: "", Session: "sess-resume",
			}
			sp.mu.Unlock()
		}
		return cacheOwner{Role: cacheRoleWorker, Name: "worker-1"}, true
	}
	for i := 0; i < cacheGuardWindow; i++ {
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: int64(i + 1), Session: "sess-resume", Input: 90, CacheRead: 10,
		}})
	}
	if views := sp.cacheAlertViews(now); len(views) != 0 {
		t.Fatalf("worker replacement during resolution committed an old-streak alert: %+v", views)
	}
}

func TestCacheGuardUnresolvedAttributionReplaysNextCollection(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	available := false
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, available
	}
	observe := func(calls []cacheCallEvent) {
		sp.observeCacheCalls(t.Context(), "", "inst-1", calls)
	}
	observe([]cacheCallEvent{{Seq: 1, Session: "sess-router", Input: 90, CacheRead: 10}})
	available = true
	observe(nil) // retry during the next collection even without new samples

	calls := make([]cacheCallEvent, cacheGuardWindow-1)
	for i := range calls {
		calls[i] = cacheCallEvent{
			Seq: int64(i + 2), Session: "sess-router", Input: 90, CacheRead: 10,
		}
	}
	observe(calls)
	if views := sp.cacheAlertViews(now); len(views) != 1 {
		t.Fatalf("alerts after replayed first call and %d more = %+v, want one", len(calls), views)
	}
}

func TestCacheGuardPendingLowCallsResetOnHealthyCall(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	available := false
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, available
	}
	calls := make([]cacheCallEvent, 0, cacheGuardWindow)
	for i := 0; i < cacheGuardWindow-1; i++ {
		calls = append(calls, cacheCallEvent{Seq: int64(i + 1), Session: "sess-router", Input: 90, CacheRead: 10})
	}
	calls = append(calls, cacheCallEvent{Seq: cacheGuardWindow, Session: "sess-router", Input: 20, CacheRead: 80})
	sp.observeCacheCalls(t.Context(), "", "inst-1", calls)

	available = true
	sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
		Seq: cacheGuardWindow + 1, Session: "sess-router", Input: 90, CacheRead: 10,
	}})
	if views := sp.cacheAlertViews(now); len(views) != 0 {
		t.Fatalf("healthy call did not cut pending streak: %+v", views)
	}
	sp.cacheGuard.mu.Lock()
	defer sp.cacheGuard.mu.Unlock()
	st := sp.cacheGuard.sessions[cacheSessionKey{Session: "sess-router"}]
	if st == nil || st.lowStreak != 1 {
		t.Fatalf("streak after healthy reset and one low call = %+v, want 1", st)
	}
}

func TestCacheGuardPendingLowCallsResetOnCollectorInstance(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	available := false
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, available
	}
	calls := make([]cacheCallEvent, cacheGuardWindow-1)
	for i := range calls {
		calls[i] = cacheCallEvent{Seq: int64(i + 1), Session: "sess-router", Input: 90, CacheRead: 10}
	}
	sp.observeCacheCalls(t.Context(), "", "old-instance", calls)

	available = true
	sp.observeCacheCalls(t.Context(), "", "new-instance", []cacheCallEvent{{
		Seq: 1, Session: "sess-router", Input: 90, CacheRead: 10,
	}})
	if views := sp.cacheAlertViews(now); len(views) != 0 {
		t.Fatalf("old collector pending calls crossed instance boundary: %+v", views)
	}
	sp.cacheGuard.mu.Lock()
	defer sp.cacheGuard.mu.Unlock()
	st := sp.cacheGuard.sessions[cacheSessionKey{Session: "sess-router"}]
	if st == nil || st.lowStreak != 1 {
		t.Fatalf("streak after new instance and one low call = %+v, want 1", st)
	}
}

func TestCacheGuardHealthyUnmanagedSessionsAreNotRetained(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{}, false
	}
	seq := int64(0)
	for round := 0; round < 5; round++ {
		calls := make([]cacheCallEvent, 1000)
		for i := range calls {
			seq++
			calls[i] = cacheCallEvent{
				Seq: seq, Session: fmt.Sprintf("healthy-%d-%d", round, i),
				Input: 2, CacheRead: 198,
			}
		}
		sp.observeCacheCalls(t.Context(), "", "inst-1", calls)
		sp.finishCacheGuardPass()
	}
	lowCalls := make([]cacheCallEvent, 1000)
	for i := range lowCalls {
		seq++
		lowCalls[i] = cacheCallEvent{Seq: seq, Session: fmt.Sprintf("low-%d", i), Input: 90, CacheRead: 10}
	}
	sp.observeCacheCalls(t.Context(), "", "inst-1", lowCalls)
	sp.finishCacheGuardPass()
	sp.observeCacheCalls(t.Context(), "", "inst-1", nil) // failed retry drops the old generation

	sp.cacheGuard.mu.Lock()
	defer sp.cacheGuard.mu.Unlock()
	if got := len(sp.cacheGuard.sessions); got != 0 {
		t.Fatalf("retained %d unmanaged sessions after collection and low-call floods, want 0", got)
	}
	if got := len(sp.cacheGuard.pending[""]); got != 0 {
		t.Fatalf("retained %d unresolved calls after their one retry, want 0", got)
	}
}

func TestCacheGuardSingleAlertSummaryAppearsOnce(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.st.Workers["worker-1"] = &Worker{
		Name: "worker-1", Kind: "claude", Machine: "", Session: "sess-worker",
	}
	for i := 0; i < cacheGuardWindow; i++ {
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: int64(i + 1), Session: "sess-worker", Input: 90, CacheRead: 10,
		}})
	}

	views := sp.resourceAlertViews(now)
	if len(views) != 1 {
		t.Fatalf("resource alerts = %+v, want one", views)
	}
	if got := strings.Count(views[0].Summary+views[0].Reason, views[0].Summary); got != 1 {
		t.Fatalf("summary appears %d times in title and reason: summary=%q reason=%q", got, views[0].Summary, views[0].Reason)
	}
}

func TestCacheGuardRouterEndForgetsAlert(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.Local)
	sp := newActivityTestSuper(t, now)
	sp.s = withTestSuper(&Server{}, sp)
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}
	for i := 0; i < cacheGuardWindow; i++ {
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: int64(i + 1), Session: "sess-router", Input: 90, CacheRead: 10,
		}})
	}
	if views := sp.cacheAlertViews(now); len(views) != 1 {
		t.Fatalf("alerts before router end = %+v, want one", views)
	}

	sp.s.recordStopped(&Ended{
		Kind: "claude", Name: routerName, Session: "sess-router", Ended: now,
	})
	if views := sp.cacheAlertViews(now); len(views) != 0 {
		t.Fatalf("alerts after router end = %+v, want none", views)
	}
}

func TestCacheGuardCacheWriteCountsAgainstHitRate(t *testing.T) {
	m := newTokenMeter(t.TempDir())
	m.cacheStart = time.Time{}
	sp := newActivityTestSuper(t, time.Now())
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}
	at := time.Now()
	add := func(key string, input, read, write int64) {
		m.addEvent(key, "claude", "claude", "claude-opus-5", "/work", "sess-write",
			at, input, 1, read, write, input+read+write, at.Add(-time.Minute))
	}
	for i := 0; i < cacheGuardWindow; i++ {
		add(fmt.Sprintf("c:write-%d", i), 10, 90, 100)
	}
	resp := m.bucketsSinceCursor(0, 0, "", at)
	sp.observeCacheCalls(t.Context(), "", resp.InstanceID, resp.CacheCalls)
	if views := sp.cacheAlertViews(at); len(views) != 1 {
		t.Errorf("20 calls at 45%% read/write hit rate produced %+v, want one alert", views)
	}

	add("c:write-healthy", 2, 198, 0)
	resp = m.bucketsSinceCursor(0, 0, resp.InstanceID, at)
	sp.observeCacheCalls(t.Context(), "", resp.InstanceID, resp.CacheCalls)
	if views := sp.cacheAlertViews(at); len(views) != 0 {
		t.Fatalf("healthy call without cache writes did not clear alert: %+v", views)
	}
}

func TestClaudeLineRecordsOneCacheCallPerMessage(t *testing.T) {
	m := newTokenMeter(t.TempDir())
	m.cacheStart = time.Time{}
	f := &meterFile{session: "sess-claude"}
	at := time.Now().Format(time.RFC3339Nano)
	line := func(output int) []byte {
		return []byte(fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"msg-1","model":"claude-opus-5-5","usage":{"input_tokens":90,"cache_creation_input_tokens":0,"cache_read_input_tokens":10,"output_tokens":%d}}}`, at, output))
	}
	from := time.Now().Add(-time.Hour)
	claudeLine(m, line(50), f, from)
	claudeLine(m, line(90), f, from) // another content-block line for the same message

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.cacheEvents) != 1 {
		t.Fatalf("cache events = %+v, want one", m.cacheEvents)
	}
	got := m.cacheEvents[0]
	if got.Session != "sess-claude" || got.Input != 90 || got.CacheRead != 10 {
		t.Fatalf("cache event = %+v", got)
	}
}

func TestCacheEventsFollowCursorAndCollectorInstance(t *testing.T) {
	m := newTokenMeter(t.TempDir())
	m.cacheStart = time.Time{}
	m.mu.Lock()
	m.recordCacheCallLocked("sess-a", time.Now(), 90, 10, 0)
	m.recordCacheCallLocked("sess-a", time.Now(), 2, 198, 0)
	instance := m.instanceID
	m.mu.Unlock()
	now := time.Now()

	if got := m.bucketsSinceCursor(0, 0, "", now); len(got.CacheCalls) != 2 || got.CacheSeq != 2 {
		t.Fatalf("initial cache response = %+v", got.CacheCalls)
	}
	if got := m.bucketsSinceCursor(0, 1, instance, now); len(got.CacheCalls) != 1 || got.CacheCalls[0].Seq != 2 {
		t.Fatalf("cache response after cursor = %+v", got.CacheCalls)
	}
	if got := m.bucketsSinceCursor(0, 1, "previous-instance", now); len(got.CacheCalls) != 2 {
		t.Fatalf("instance change must resend cache events, got %+v", got.CacheCalls)
	}
}

func TestCacheCallHitRateMatchesUsageAndHandlesEmptyInput(t *testing.T) {
	if got := cacheCallHitRate(2, 198, 0); got < 0.99 {
		t.Fatalf("healthy hit rate = %v", got)
	}
	if got := cacheCallHitRate(90, 10, 0); got != 0.1 {
		t.Fatalf("broken hit rate = %v", got)
	}
	if got := cacheCallHitRate(10, 90, 100); got != 0.45 {
		t.Fatalf("hit rate including cache writes = %v, want 0.45", got)
	}
	if got := cacheCallHitRate(0, 0, 0); got != 0 {
		t.Fatalf("empty usage hit rate = %v, want 0", got)
	}
	if got := cacheCallHitRate(0, 0, 100); got != 0 {
		t.Fatalf("write-only reply hit rate = %v, want 0", got)
	}
}

func TestCacheGuardHitRateFluctuationKeepsIncidentIdentityStable(t *testing.T) {
	start := time.Date(2026, 12, 26, 10, 0, 0, 0, time.Local)
	current := start
	sp := newActivityTestSuper(t, start)
	sp.nowFn = func() time.Time { return current }
	sp.cacheGuard.owner = func(_ context.Context, _, _ string) (cacheOwner, bool) {
		return cacheOwner{Role: cacheRoleRouter, Name: routerName}, true
	}

	seq := int64(0)
	observe := func(input, read int64) {
		seq++
		sp.observeCacheCalls(t.Context(), "", "inst-1", []cacheCallEvent{{
			Seq: seq, Session: "sess-fluctuate", Input: input, CacheRead: read,
		}})
	}

	for i := 0; i < cacheGuardWindow; i++ {
		observe(90, 10) // 10%
	}
	first := sp.resourceAlertViews(current)
	if len(first) != 1 {
		t.Fatalf("initial alerts = %+v, want 1", first)
	}
	if !strings.Contains(first[0].Summary, "10%") {
		t.Fatalf("initial summary = %q, want 10%%", first[0].Summary)
	}

	// Subsequent low calls with +/-1% or larger live hit-rate fluctuations within
	// the same ongoing incident must keep ID/MachineID/Kind/Severity/Since/DismissID
	// stable while updating only the displayed Summary percentage.
	for _, sample := range [][3]int64{{89, 11, 11}, {91, 9, 9}, {58, 42, 42}} {
		current = current.Add(15 * time.Second)
		observe(sample[0], sample[1])
		got := sp.resourceAlertViews(current)
		if len(got) != 1 {
			t.Fatalf("alerts after %d%% sample = %+v, want 1", sample[2], got)
		}
		if got[0].ID != first[0].ID ||
			got[0].MachineID != first[0].MachineID ||
			got[0].Kind != first[0].Kind ||
			got[0].Severity != first[0].Severity ||
			!got[0].Since.Equal(first[0].Since) ||
			got[0].DismissID != first[0].DismissID {
			t.Fatalf("incident identity drifted on %d%% fluctuation: first=%+v got=%+v", sample[2], first[0], got[0])
		}
		wantPct := fmt.Sprintf("%d%%", sample[2])
		if !strings.Contains(got[0].Summary, wantPct) {
			t.Fatalf("summary = %q, want live percentage %s", got[0].Summary, wantPct)
		}
	}

	// Recovery clears the incident; a later low streak starts a new generation
	// with a distinct Since and DismissID so old snoozes/dismissals never mask it.
	current = current.Add(30 * time.Second)
	observe(2, 198) // 99% healthy
	if views := sp.resourceAlertViews(current); len(views) != 0 {
		t.Fatalf("alerts after recovery = %+v, want none", views)
	}

	current = current.Add(2 * time.Minute)
	for i := 0; i < cacheGuardWindow; i++ {
		observe(89, 11)
	}
	retriggered := sp.resourceAlertViews(current)
	if len(retriggered) != 1 {
		t.Fatalf("alerts after re-trigger = %+v, want 1", retriggered)
	}
	if retriggered[0].Since.Equal(first[0].Since) || retriggered[0].DismissID == first[0].DismissID {
		t.Fatalf("re-triggered incident reused old generation: first=%+v retriggered=%+v", first[0], retriggered[0])
	}
}
