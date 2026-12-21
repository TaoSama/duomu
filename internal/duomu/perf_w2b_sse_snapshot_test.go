package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResourceAlertDismissalsDoNotRequerySQLiteOnWarmReads(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	populateC1005AlertState(sp, "worker-node-a", now)

	// Cold read initializes dismissal cache from SQLite.
	first := sp.resourceAlertViews(now)
	if len(first) == 0 {
		t.Fatal("expected active resource alerts")
	}

	// Occupy the sole SQLite connection so any further DB query would block.
	conn, err := sp.db.Conn(t.Context())
	if err != nil {
		t.Fatalf("acquire sole db conn: %v", err)
	}
	defer conn.Close()

	done := make(chan []resourceAlertView, 1)
	go func() {
		done <- sp.resourceAlertViews(now)
	}()

	select {
	case got := <-done:
		if len(got) != len(first) {
			t.Fatalf("warm alert views len = %d, want %d", len(got), len(first))
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("warm resourceAlertViews blocked trying to re-query SQLite dismissals")
	}
}

func TestLeaderViewsCachedWhenHistoryUnchanged(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	sp.mu.Lock()
	if sp.leaders.runs == nil {
		sp.leaders.runs = map[string]leaderRun{}
	}
	for i := 0; i < 400; i++ {
		id := fmt.Sprintf("run-%04d", i)
		sp.leaders.runs[id] = leaderRun{
			ID:         id,
			RootID:     id,
			Title:      "completed task",
			State:      "completed",
			Created:    now.Add(-time.Duration(i+1) * time.Minute),
			FinishedAt: now.Add(-time.Duration(i) * time.Minute),
		}
	}
	// Warm once.
	warm := sp.leaderViewsLocked()
	if len(warm) != leaderRecentTerminalLimit {
		sp.mu.Unlock()
		t.Fatalf("expected %d terminal views, got %d", leaderRecentTerminalLimit, len(warm))
	}
	sp.mu.Unlock()

	allocs := testing.AllocsPerRun(50, func() {
		sp.mu.Lock()
		_ = sp.leaderViewsLocked()
		sp.mu.Unlock()
	})
	if allocs > 1 {
		t.Fatalf("unchanged leaderViewsLocked allocated %.1f allocs/op (re-sorting 400 runs every call)", allocs)
	}
}

func TestTimersDigestCachedAcrossRepeatedCalls(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	sp.mu.Lock()
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("tm-%03d", i)
		sp.st.Timers = append(sp.st.Timers, &Timer{
			ID:      id,
			Spec:    "*/5 * * * *",
			Title:   "periodic check",
			Text:    "run periodic maintenance check and verify status",
			Thread:  mainThread,
			Enabled: true,
			NextRun: now.Add(time.Duration(i+1) * time.Minute),
		})
	}
	sp.mu.Unlock()

	// Warm once.
	d1 := sp.s.timersDigest()
	if d1 == "" || d1 == "0" {
		t.Fatalf("unexpected timersDigest: %q", d1)
	}

	allocs := testing.AllocsPerRun(50, func() {
		_ = sp.s.timersDigest()
	})
	if allocs > 1 {
		t.Fatalf("unchanged timersDigest allocated %.1f allocs/op (re-sorting & hashing 100 timers every call)", allocs)
	}
}

func TestSSESharedSnapshotCoalescesConcurrentClients(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true

	srv := httptest.NewServer(http.HandlerFunc(sp.s.streamState))
	defer srv.Close()

	const clients = 8
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	gotInitial := make(chan struct{}, clients)
	gotUpdate := make(chan struct{}, clients)
	errCh := make(chan error, clients)
	var wg sync.WaitGroup

	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?workers=summary", nil)
			if err != nil {
				errCh <- err
				return
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
			seenInit, seenUpd := false, false
			for sc.Scan() {
				line := sc.Text()
				if !seenInit && strings.Contains(line, "event: super") {
					seenInit = true
					gotInitial <- struct{}{}
				}
				if !seenUpd && strings.Contains(line, "shared_sse_broadcast_marker_42") {
					seenUpd = true
					gotUpdate <- struct{}{}
					return
				}
			}
		}()
	}

	for i := 0; i < clients; i++ {
		select {
		case <-gotInitial:
		case err := <-errCh:
			t.Fatalf("client error before initial frame: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/%d clients received initial super frame", i, clients)
		}
	}

	beforeBuilds := sp.s.superFrameBuilt.Load()
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "shared_sse_broadcast_marker_42", "", "")
	sp.changed()
	sp.mu.Unlock()

	for i := 0; i < clients; i++ {
		select {
		case <-gotUpdate:
		case err := <-errCh:
			t.Fatalf("client error before update frame: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/%d clients received broadcast update", i, clients)
		}
	}
	updateBuilds := sp.s.superFrameBuilt.Load() - beforeBuilds
	cancel()
	wg.Wait()

	if updateBuilds > 2 {
		t.Fatalf("8 concurrent SSE clients triggered %d super snapshot builds for 1 update (want <= 2)", updateBuilds)
	}
}

// P1-4: A canceled SSE leader must not populate the shared snapshot cache with
// degraded fallback alert dismissal state (dismissed=false for a persisted dismissal).
func TestCanceledSSELeaderDoesNotPolluteDismissedAlertsCache(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	populateC1005AlertState(sp, "worker-node-a", now)

	// Persist dismissal directly in SQLite while keeping in-memory dismissal cache cold.
	initial := sp.resourceAlertViews(now)
	if len(initial) == 0 {
		t.Fatal("expected active resource alert")
	}
	targetID := initial[0].DismissID
	if _, err := sp.db.Exec(`INSERT INTO resource_alert_dismissals(id) VALUES (?) ON CONFLICT(id) DO NOTHING`, targetID); err != nil {
		t.Fatalf("seed dismissal: %v", err)
	}
	sp.resourceDismissMu.Lock()
	sp.resourceDismissLoaded = false
	sp.resourceDismissSet = nil
	sp.resourceDismissMu.Unlock()

	key := superFrameKey{omitEntries: true, wantSummary: true, allWorkers: false}

	// First caller arrives with an already-canceled context.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = sp.s.sharedSuperJSON(canceledCtx, key)

	// Live caller requests the same key and generation immediately after.
	raw, err := sp.s.sharedSuperJSON(t.Context(), key)
	if err != nil {
		t.Fatalf("live sharedSuperJSON: %v", err)
	}
	var payload struct {
		ResourceAlerts []resourceAlertView `json:"resource_alerts"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal compact snapshot: %v", err)
	}
	found := false
	for _, a := range payload.ResourceAlerts {
		if a.DismissID == targetID {
			found = true
			if !a.Dismissed {
				t.Fatalf("live SSE got dismissed=false for persisted dismissal %s after canceled leader", targetID)
			}
		}
	}
	if !found {
		t.Fatalf("target alert %s missing from compact snapshot (%d alerts)", targetID, len(payload.ResourceAlerts))
	}
}
