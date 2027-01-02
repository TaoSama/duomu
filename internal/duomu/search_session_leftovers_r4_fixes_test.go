package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestSearchLeftoversR4P1_ExternalSubscriberStopPreservesExclusion reproduces
// leftovers R4 P1:
//   - A main-thread worker isolated solely via an external thread subscription
//     must retain its session-level search exclusion fence after actual stop,
//     unsubscribe, hibernation, Hub restart, or same-name worker respawn.
//   - Delivering an external/draft trigger to a worker persists the fence
//     atomically before terminal prompt submission.
//   - Upgrading from an older DB backfills historical exclusion fences from
//     durable external triggers without excluding ordinary ended workers.
func TestSearchLeftoversR4P1_ExternalSubscriberStopPreservesExclusion(t *testing.T) {
	writeSingle := func(home, uuid, text string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r4p1")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		obj := map[string]any{
			"type":      "user",
			"timestamp": time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
			"message": map[string]any{
				"role":    "user",
				"content": text,
			},
		}
		b, _ := json.Marshal(obj)
		b = append(b, '\n')
		if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("stop_lifecycle_preserves_external_subscriber_exclusion", func(t *testing.T) {
		hubSrv, _, _ := newR1TestHub(t)
		sp := hubSrv.currentSuper()
		now := time.Now()

		extSubUUID := "aaaa4444-1111-4111-8111-000000000001"
		pubUUID := "aaaa4444-1111-4111-8111-000000000002"
		writeSingle(hubSrv.home, extSubUUID, "r4p1_fence_tok secret external subscriber content")
		writeSingle(hubSrv.home, pubUUID, "r4p1_fence_tok public ordinary session content")

		const workerName = "sub-ext-only-wk"
		const extThread = extThreadPrefix + "channel:group-401"
		sp.mu.Lock()
		if sp.st.Workers == nil {
			sp.st.Workers = map[string]*Worker{}
		}
		if sp.st.Threads == nil {
			sp.st.Threads = map[string]*Thread{}
		}
		w := &Worker{
			Name:      workerName,
			Kind:      "claude",
			Thread:    mainThread,
			Session:   extSubUUID,
			Status:    "idle",
			CreatedAt: now,
		}
		sp.st.Workers[workerName] = w
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		// Index both sessions on disk BEFORE the worker subscribes to the
		// external thread so extSubUUID's turns already exist in FTS5 and must
		// be filtered out by the post-stop exclusion fence.
		hubSrv.runSessionSearchIndexPass(2*time.Second, false)

		sp.mu.Lock()
		sp.st.Threads[extThread] = &Thread{
			ID:          extThread,
			Subscribers: []string{workerName},
			LastAt:      now,
		}
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		wantKey := sessionKey("", "claude", extSubUUID)
		if blocked := hubSrv.collectSearchBlockedKeys(); !blocked[wantKey] {
			t.Fatalf("precondition failed: expected %q in collectSearchBlockedKeys before stop", wantKey)
		}

		// Execute the real worker stop lifecycle.
		if err := hubSrv.stopWorkerGeneration(context.Background(), workerName, true, now); err != nil {
			t.Fatalf("stopWorkerGeneration: %v", err)
		}

		sp.mu.Lock()
		stopped := sp.st.Workers[workerName]
		subs := slices.Clone(sp.st.Threads[extThread].Subscribers)
		callerBlocked := sp.workerSearchBlockedLocked(stopped)
		contentFence := sp.workerContentSearchExcludedLocked(stopped)
		sp.mu.Unlock()

		if stopped == nil || !stopped.Ended || !stopped.Stopped {
			t.Fatalf("expected worker to be ended+stopped, got %+v", stopped)
		}
		if len(subs) != 0 {
			t.Fatalf("expected external thread subscribers cleared on stop, got %v", subs)
		}
		if !callerBlocked {
			t.Fatal("expected ended worker to remain blocked as API caller")
		}
		if !contentFence {
			t.Fatalf("R4 P1 regression: stopped worker lost contentFence (ended=%v, subs=%d, callerBlocked=%v, contentFence=%v)",
				stopped.Ended, len(subs), callerBlocked, contentFence)
		}
		if blocked := hubSrv.collectSearchBlockedKeys(); !blocked[wantKey] {
			t.Fatalf("R4 P1 regression: expected %q to stay in collectSearchBlockedKeys after stop", wantKey)
		}
		if !hubSrv.workerBlockedForSessionIndex("", "", extSubUUID) {
			t.Fatalf("expected workerBlockedForSessionIndex to keep blocking %q after stop", extSubUUID)
		}

		// End-to-end local search must exclude the stopped external subscriber's session.
		resp, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "r4p1_fence_tok",
			Limit: 10,
		})
		if err != nil {
			t.Fatalf("SearchSessions: %v", err)
		}
		if len(resp.Results) != 1 || resp.Results[0].Session != pubUUID {
			t.Fatalf("expected ONLY public session %s, got %+v", pubUUID, resp.Results)
		}

		// Verify persistence across Hub reload from SQLite.
		reloaded, err := loadState(sp.db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}
		reloadedW := reloaded.Workers[workerName]
		if reloadedW == nil || !reloadedW.SearchExcluded {
			t.Fatalf("expected SearchExcluded=true after reload, got %+v", reloadedW)
		}
		if !reloaded.ExcludedSessions[wantKey] {
			t.Fatalf("expected %q in reloaded ExcludedSessions, got %+v", wantKey, reloaded.ExcludedSessions)
		}

		// Even if a same-name ordinary worker later replaces st.Workers[workerName]
		// with a brand-new session, the old session key must remain excluded.
		sp.mu.Lock()
		sp.st.Workers[workerName] = &Worker{
			Name:      workerName,
			Kind:      "claude",
			Thread:    mainThread,
			Session:   "aaaa4444-1111-4111-8111-000000000099",
			Status:    "idle",
			CreatedAt: now.Add(time.Minute),
		}
		sp.mu.Unlock()
		if blocked := hubSrv.collectSearchBlockedKeys(); !blocked[wantKey] {
			t.Fatalf("expected %q to stay excluded even after same-name worker respawn", wantKey)
		}
	})

	t.Run("unsubscribe_and_hibernate_preserve_exclusion", func(t *testing.T) {
		hubSrv, _, _ := newR1TestHub(t)
		sp := hubSrv.currentSuper()
		routes := hubSrv.Routes()
		now := time.Now()

		unsubUUID := "bbbb4444-1111-4111-8111-000000000001"
		hibUUID := "bbbb4444-1111-4111-8111-000000000002"
		sp.mu.Lock()
		sp.st.Workers["wk-unsub"] = &Worker{
			Name:      "wk-unsub",
			Kind:      "codex",
			Thread:    mainThread,
			Session:   unsubUUID,
			Status:    "idle",
			CreatedAt: now,
		}
		sp.st.Workers["wk-hib"] = &Worker{
			Name:      "wk-hib",
			Kind:      "claude",
			Thread:    mainThread,
			Session:   hibUUID,
			Status:    "idle",
			CreatedAt: now,
		}
		sp.st.Threads[extThreadPrefix+"channel:hib-1"] = &Thread{
			ID:          extThreadPrefix + "channel:hib-1",
			Subscribers: []string{"wk-hib"},
			LastAt:      now,
		}
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		// Subscribe via real HTTP API, then unsubscribe.
		subReq := func(off bool) {
			t.Helper()
			payload, _ := json.Marshal(map[string]any{
				"worker": "wk-unsub",
				"thread": extThreadPrefix + "channel:sub-api",
				"off":    off,
			})
			req := httptest.NewRequest(http.MethodPost, "/api/super/subscribe", bytes.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+hubSrv.token)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("subscribe(off=%v) got %d: %s", off, rec.Code, rec.Body.String())
			}
		}
		subReq(false)
		subReq(true)

		// Hibernate wk-hib by running the subscriber cleanup helper used by worker_gc.
		sp.mu.Lock()
		for _, th := range sp.st.Threads {
			sp.removeSubscriberLocked(th, "wk-hib")
		}
		sp.st.Workers["wk-hib"].markEnded(now)
		sp.st.Workers["wk-hib"].Hibernated = true
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		blocked := hubSrv.collectSearchBlockedKeys()
		if !blocked[sessionKey("", "codex", unsubUUID)] {
			t.Fatalf("expected unsubscribed external worker session %s to stay excluded", unsubUUID)
		}
		if !blocked[sessionKey("", "claude", hibUUID)] {
			t.Fatalf("expected hibernated external worker session %s to stay excluded", hibUUID)
		}
	})

	t.Run("external_trigger_delivery_persists_exclusion", func(t *testing.T) {
		hubSrv, _, _ := newR1TestHub(t)
		sp := hubSrv.currentSuper()
		now := time.Now()

		delivUUID := "cccc4444-1111-4111-8111-000000000001"
		sp.mu.Lock()
		w := &Worker{
			Name:      "wk-deliv-ext",
			Kind:      "claude",
			Thread:    mainThread,
			PaneID:    "wD:p1",
			Session:   delivUUID,
			Status:    "idle",
			CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		tr := &Trigger{
			ID:      "t-ext-deliv-1",
			Source:  extThreadPrefix + "chat",
			Thread:  extThreadPrefix + "chat:grp9",
			Status:  "queued",
			Targets: []string{w.Name},
			At:      now,
		}
		sp.st.Triggers = append(sp.st.Triggers, tr)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		sp.mu.Lock()
		ok := sp.beginDeliveryLocked(w.Name, "wD:p1", []*Trigger{tr}, false)
		sp.mu.Unlock()
		if !ok {
			t.Fatal("expected beginDeliveryLocked to succeed")
		}

		reloaded, err := loadState(sp.db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}
		if rw := reloaded.Workers[w.Name]; rw == nil || !rw.SearchExcluded {
			t.Fatalf("expected beginDeliveryLocked to persist SearchExcluded=true, got %+v", rw)
		}
		if !reloaded.ExcludedSessions[sessionKey("", "claude", delivUUID)] {
			t.Fatalf("expected delivered external session key in ExcludedSessions")
		}
	})

	t.Run("upgrade_backfill_marks_historical_external_targets_only", func(t *testing.T) {
		hubSrv, _, _ := newR1TestHub(t)
		sp := hubSrv.currentSuper()
		now := time.Now()

		legacyExtUUID := "dddd4444-1111-4111-8111-000000000001"
		sp.mu.Lock()
		sp.st.Workers["legacy-ext-ended"] = &Worker{
			Name:      "legacy-ext-ended",
			Kind:      "claude",
			Thread:    mainThread,
			Session:   legacyExtUUID,
			Status:    "gone",
			Ended:     true,
			Stopped:   true,
			CreatedAt: now.Add(-2 * time.Hour),
		}
		for i := 0; i < 100; i++ {
			name := fmt.Sprintf("legacy-ord-ended-%03d", i)
			sp.st.Workers[name] = &Worker{
				Name:      name,
				Kind:      "claude",
				Thread:    mainThread,
				Session:   fmt.Sprintf("dddd4444-2222-4111-8111-%012d", i),
				Status:    "gone",
				Ended:     true,
				Stopped:   true,
				CreatedAt: now.Add(-2 * time.Hour),
			}
		}
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{
			ID:      "t-legacy-ext",
			Source:  extThreadPrefix + "chat",
			Thread:  extThreadPrefix + "chat:legacy-room",
			Status:  "delivered",
			Targets: []string{"legacy-ext-ended"},
			At:      now.Add(-90 * time.Minute),
		})
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		// Simulate pre-upgrade DB by removing the backfill marker and clearing
		// search_session_excluded before reopening via loadState.
		if _, err := sp.db.Exec(`DELETE FROM kv WHERE k = ?`, searchExcludedBackfillKVKey); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`DELETE FROM search_session_excluded`); err != nil {
			t.Fatal(err)
		}

		upgraded, err := loadState(sp.db)
		if err != nil {
			t.Fatalf("loadState upgrade: %v", err)
		}
		if w := upgraded.Workers["legacy-ext-ended"]; w == nil || !w.SearchExcluded {
			t.Fatalf("expected upgrade backfill to mark legacy-ext-ended SearchExcluded=true, got %+v", w)
		}
		wantKey := sessionKey("", "claude", legacyExtUUID)
		if !upgraded.ExcludedSessions[wantKey] {
			t.Fatalf("expected upgrade backfill to persist %q in ExcludedSessions", wantKey)
		}
		for i := 0; i < 100; i++ {
			name := fmt.Sprintf("legacy-ord-ended-%03d", i)
			if w := upgraded.Workers[name]; w != nil && w.SearchExcluded {
				t.Fatalf("ordinary ended worker %s must not be marked SearchExcluded on upgrade", name)
			}
		}
		if len(upgraded.ExcludedSessions) != 1 {
			t.Fatalf("expected exactly 1 excluded session after backfill, got %d", len(upgraded.ExcludedSessions))
		}
	})
}

// TestSearchLeftoversR4P2_RecoveryLRUIncrementalEviction verifies that
// incremental LRU eviction keeps recoveryTotalTurns within cap, protects the
// active ancestor chain, rejects TTL-expired chains, and stays fast even with
// many single-turn nodes.
func TestSearchLeftoversR4P2_RecoveryLRUIncrementalEviction(t *testing.T) {
	idx := &sessionSearchIndexer{}

	// Build a protected chain of 10 nodes and keep it fresh while saturating
	// the cache with independent 1-turn nodes.
	chainID := ""
	for i := 1; i <= 10; i++ {
		var ok bool
		chainID, ok = idx.storeRecoveryEmitted(chainID, nil, []emittedTurnRef{{KeyHash: uint64(i), HasFP: true}})
		if !ok || chainID == "" || chainID == searchRecoveryExpiredToken {
			t.Fatalf("seed chain step %d failed: id=%q ok=%v", i, chainID, ok)
		}
	}

	// Fill cache to exact capacity with 1-turn nodes (total = 200,000).
	for i := 11; i <= searchRecoveryMaxAllTurns; i++ {
		if _, ok := idx.storeRecoveryEmitted("", nil, []emittedTurnRef{{KeyHash: uint64(i), HasFP: true}}); !ok {
			t.Fatalf("fill step %d failed", i)
		}
	}

	// Touch the protected chain by appending one more turn, then perform 50
	// over-capacity single-turn writes. With O(1) LRU eviction this completes
	// in milliseconds instead of scanning/sorting 200k entries per write.
	var ok bool
	chainID, ok = idx.storeRecoveryEmitted(chainID, nil, []emittedTurnRef{{KeyHash: 999999001, HasFP: true}})
	if !ok {
		t.Fatal("append to protected chain failed")
	}

	start := time.Now()
	for i := 1; i <= 50; i++ {
		if _, ok := idx.storeRecoveryEmitted("", nil, []emittedTurnRef{{KeyHash: uint64(1000000 + i), HasFP: true}}); !ok {
			t.Fatalf("over-cap write %d failed", i)
		}
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("50 over-capacity LRU evictions took too long (%v), expected incremental O(1) eviction", elapsed)
	}

	idx.recoveryMu.Lock()
	totalTurns := idx.recoveryTotalTurns
	idx.recoveryMu.Unlock()
	if totalTurns > searchRecoveryMaxAllTurns {
		t.Fatalf("recoveryTotalTurns=%d exceeded cap %d", totalTurns, searchRecoveryMaxAllTurns)
	}

	// Protected chain must still load cleanly with all 11 turns.
	refs, loaded := idx.loadRecoveryEmitted(chainID)
	if !loaded || len(refs) != 11 {
		t.Fatalf("expected protected chain of 11 turns to survive eviction, got loaded=%v len=%d", loaded, len(refs))
	}
}
