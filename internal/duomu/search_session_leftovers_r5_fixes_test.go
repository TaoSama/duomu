package duomu

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestSearchLeftoversR5P1_1_UpgradeBackfillRespectsWorkerGeneration reproduces
// leftovers R5 P1-1:
//   - An older external delivery targeted at worker name "reused-wk" 2h before
//     a newer ordinary worker with the same name was created must NEVER mark
//     the newer ordinary worker as SearchExcluded or exclude its session.
//   - A same-generation external worker target (created before the delivery)
//     must still be marked SearchExcluded and have its session key persisted.
//   - When a historical session has a verified creation and stop window for the
//     older generation of "reused-wk", its
//     historical session key is written to search_session_excluded without
//     tainting the newer ordinary worker.
//   - Reloading and re-running the migration stay idempotent and clean.
func TestSearchLeftoversR5P1_1_UpgradeBackfillRespectsWorkerGeneration(t *testing.T) {
	hubSrv, _, _ := newR1TestHub(t)
	sp := hubSrv.currentSuper()
	now := time.Now().UTC().Truncate(time.Second)

	oldDeliveryAt := now.Add(-3 * time.Hour)
	oldStoppedAt := now.Add(-2*time.Hour - 30*time.Minute)
	newCreatedAt := now.Add(-1 * time.Hour)

	reusedOldUUID := "aaaa5555-1111-4111-8111-000000000001"
	reusedNewUUID := "aaaa5555-1111-4111-8111-000000000002"
	sameGenExtUUID := "aaaa5555-1111-4111-8111-000000000003"
	ordinaryCtrlUUID := "aaaa5555-1111-4111-8111-000000000004"
	ambigNewUUID := "aaaa5555-1111-4111-8111-000000000005"

	sp.mu.Lock()
	// Newer ordinary worker reusing the name "reused-wk" 2h AFTER oldDeliveryAt.
	sp.st.Workers["reused-wk"] = &Worker{
		Name:      "reused-wk",
		Kind:      "claude",
		Thread:    mainThread,
		Session:   reusedNewUUID,
		Status:    "gone",
		Ended:     true,
		Stopped:   true,
		CreatedAt: newCreatedAt,
		EndedAt:   newCreatedAt.Add(20 * time.Minute),
	}
	// Same-generation worker that actually existed when oldDeliveryAt arrived.
	sp.st.Workers["same-gen-ext"] = &Worker{
		Name:      "same-gen-ext",
		Kind:      "claude",
		Thread:    mainThread,
		Session:   sameGenExtUUID,
		Status:    "gone",
		Ended:     true,
		Stopped:   true,
		CreatedAt: oldDeliveryAt.Add(-30 * time.Minute),
		EndedAt:   oldStoppedAt,
	}
	// Untouched ordinary control worker.
	sp.st.Workers["ordinary-ctrl"] = &Worker{
		Name:      "ordinary-ctrl",
		Kind:      "claude",
		Thread:    mainThread,
		Session:   ordinaryCtrlUUID,
		Status:    "gone",
		Ended:     true,
		Stopped:   true,
		CreatedAt: oldDeliveryAt.Add(-30 * time.Minute),
		EndedAt:   oldStoppedAt,
	}
	// Newer ordinary worker whose name had 2 ambiguous historical generations.
	sp.st.Workers["ambig-reused-wk"] = &Worker{
		Name:      "ambig-reused-wk",
		Kind:      "claude",
		Thread:    mainThread,
		Session:   ambigNewUUID,
		Status:    "gone",
		Ended:     true,
		Stopped:   true,
		CreatedAt: newCreatedAt,
		EndedAt:   newCreatedAt.Add(15 * time.Minute),
	}

	sp.st.Triggers = append(sp.st.Triggers,
		&Trigger{
			ID:      "t-r5-old-ext-reused",
			Source:  extThreadPrefix + "chat",
			Thread:  extThreadPrefix + "chat:room-1",
			Status:  "delivered",
			Targets: []string{"reused-wk", "same-gen-ext", "ambig-reused-wk"},
			At:      oldDeliveryAt,
		},
		&Trigger{
			ID:                 "t-r5-old-worker-report",
			Source:             "worker",
			Thread:             mainThread,
			From:               "reused-wk",
			LarkRequestTrigger: "t-r5-old-ext-reused",
			Status:             "delivered",
			Targets:            []string{routerName},
			At:                 oldDeliveryAt.Add(2 * time.Minute),
		},
	)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Seed an unambiguous historical session_lifecycle row for the old
	// "reused-wk" generation that stopped between oldDeliveryAt and newCreatedAt,
	// plus two ambiguous rows for "ambig-reused-wk".
	oldReusedKey := sessionKey("", "claude", reusedOldUUID)
	ambigKey1 := sessionKey("", "claude", "aaaa5555-1111-4111-8111-000000000011")
	ambigKey2 := sessionKey("", "claude", "aaaa5555-1111-4111-8111-000000000012")
	var history []*Ended
	for _, row := range []struct {
		key, id, sess, name string
		stopped             int64
	}{
		{oldReusedKey, "s-old-reused", reusedOldUUID, "reused-wk", oldStoppedAt.UnixMilli()},
		{ambigKey1, "s-ambig-1", "aaaa5555-1111-4111-8111-000000000011", "ambig-reused-wk", oldStoppedAt.UnixMilli()},
		{ambigKey2, "s-ambig-2", "aaaa5555-1111-4111-8111-000000000012", "ambig-reused-wk", oldStoppedAt.Add(5 * time.Minute).UnixMilli()},
	} {
		if _, err := sp.db.Exec(`INSERT OR REPLACE INTO session_lifecycle(key,id,machine,kind,session,name,stopped,owned) VALUES(?,?,'','claude',?,?,?,1)`,
			row.key, row.id, row.sess, row.name, row.stopped); err != nil {
			t.Fatalf("seed session_lifecycle %s: %v", row.key, err)
		}
		history = append(history, &Ended{Name: row.name, Kind: "claude", Session: row.sess,
			WorkerCreatedAt: oldDeliveryAt.Add(-30 * time.Minute), Ended: time.UnixMilli(row.stopped)})
	}
	rawHistory, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES('ended_sessions',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(rawHistory)); err != nil {
		t.Fatal(err)
	}

	// Simulate first upgrade from a pre-backfill DB.
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k = ?`, searchExcludedBackfillKVKey); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`DELETE FROM search_session_excluded`); err != nil {
		t.Fatal(err)
	}

	reusedNewKey := sessionKey("", "claude", reusedNewUUID)
	sameGenExtKey := sessionKey("", "claude", sameGenExtUUID)
	ordinaryCtrlKey := sessionKey("", "claude", ordinaryCtrlUUID)
	ambigNewKey := sessionKey("", "claude", ambigNewUUID)

	checkState := func(phase string, st *State) {
		t.Helper()
		if w := st.Workers["reused-wk"]; w == nil || w.SearchExcluded {
			t.Fatalf("%s: R5 P1-1 regression: newer same-name ordinary worker must NOT be SearchExcluded (got %+v)", phase, w)
		}
		if st.ExcludedSessions[reusedNewKey] {
			t.Fatalf("%s: R5 P1-1 regression: newer same-name ordinary session %q must NOT be in ExcludedSessions", phase, reusedNewKey)
		}
		if w := st.Workers["ambig-reused-wk"]; w == nil || w.SearchExcluded {
			t.Fatalf("%s: newer ambiguous same-name ordinary worker must NOT be SearchExcluded (got %+v)", phase, w)
		}
		if st.ExcludedSessions[ambigKey1] || st.ExcludedSessions[ambigKey2] {
			t.Fatalf("%s: ambiguous historical generations must not be excluded", phase)
		}
		if st.ExcludedSessions[ambigNewKey] {
			t.Fatalf("%s: newer ambiguous same-name ordinary session %q must NOT be excluded", phase, ambigNewKey)
		}
		if w := st.Workers["same-gen-ext"]; w == nil || !w.SearchExcluded {
			t.Fatalf("%s: same-generation external worker must be SearchExcluded (got %+v)", phase, w)
		}
		if !st.ExcludedSessions[sameGenExtKey] {
			t.Fatalf("%s: same-generation external session %q must be in ExcludedSessions", phase, sameGenExtKey)
		}
		if !st.ExcludedSessions[oldReusedKey] {
			t.Fatalf("%s: unambiguous historical old session %q must be written to ExcludedSessions", phase, oldReusedKey)
		}
		if w := st.Workers["ordinary-ctrl"]; w == nil || w.SearchExcluded {
			t.Fatalf("%s: untouched ordinary control worker must NOT be SearchExcluded (got %+v)", phase, w)
		}
		if st.ExcludedSessions[ordinaryCtrlKey] {
			t.Fatalf("%s: untouched ordinary control session %q must NOT be excluded", phase, ordinaryCtrlKey)
		}
	}

	// Pass 1: First upgrade loadState.
	st1, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState pass 1: %v", err)
	}
	checkState("pass1", st1)

	// Verify SQLite search_session_excluded table matches exactly.
	var dbCount int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, reusedNewKey).Scan(&dbCount); err != nil {
		t.Fatal(err)
	}
	if dbCount != 0 {
		t.Fatalf("expected 0 DB rows for newer ordinary session %q, got %d", reusedNewKey, dbCount)
	}
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, oldReusedKey).Scan(&dbCount); err != nil {
		t.Fatal(err)
	}
	if dbCount != 1 {
		t.Fatalf("expected 1 DB row for historical old session %q, got %d", oldReusedKey, dbCount)
	}

	// Pass 2: Normal reload after upgrade.
	st2, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState pass 2: %v", err)
	}
	checkState("pass2_reload", st2)

	// Pass 3: Re-running the migration explicitly must stay idempotent.
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k = ?`, searchExcludedBackfillKVKey); err != nil {
		t.Fatal(err)
	}
	st3, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState pass 3 rerun: %v", err)
	}
	checkState("pass3_rerun", st3)
}

// TestSearchLeftoversR5P1_2_SessionRotationSyncsLiveFilterAndRollback reproduces
// leftovers R5 P1-2:
//   - A worker with initially empty Session subscribes to an external thread,
//     then rotates through 3 distinct session IDs (s1 -> s2 -> s3) across
//     setSession + flush calls.
//   - Without restarting or reloading the Hub, collectSearchBlockedKeys() and
//     workerBlockedForSessionIndex() MUST immediately include ALL THREE keys
//     (including intermediate s2), matching SQLite search_session_excluded.
//   - If a flush transaction fails and rolls back, neither SQLite nor
//     st.ExcludedSessions may report the uncommitted key; once the retry flush
//     succeeds, both DB and live memory reflect the key together.
func TestSearchLeftoversR5P1_2_SessionRotationSyncsLiveFilterAndRollback(t *testing.T) {
	hubSrv, _, _ := newR1TestHub(t)
	sp := hubSrv.currentSuper()
	now := time.Now()

	const workerName = "wk-rot-ext"
	const extThread = extThreadPrefix + "channel:rot-group"
	s1 := "bbbb5555-1111-4111-8111-000000000001"
	s2 := "bbbb5555-1111-4111-8111-000000000002"
	s3 := "bbbb5555-1111-4111-8111-000000000003"
	sRollback := "bbbb5555-1111-4111-8111-000000000004"

	sp.mu.Lock()
	w := &Worker{
		Name:      workerName,
		Kind:      "claude",
		Thread:    mainThread,
		Status:    "working",
		CreatedAt: now,
	}
	sp.st.Workers[workerName] = w
	th := sp.threadLocked(extThread)
	sp.subscribeWorkerLocked(th, workerName)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Rotate through 3 distinct sessions using the worker tick setSession + flush path.
	for _, sid := range []string{s1, s2, s3} {
		sp.mu.Lock()
		w.setSession(sid)
		sp.dirty = true
		sp.mu.Unlock()
		sp.flush()
	}

	k1 := sessionKey("", "claude", s1)
	k2 := sessionKey("", "claude", s2)
	k3 := sessionKey("", "claude", s3)

	// Verify DB has all 3 rows.
	for i, k := range []string{k1, k2, k3} {
		var n int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, k).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("expected s%d key %q in SQLite search_session_excluded, got count=%d", i+1, k, n)
		}
	}

	// Verify LIVE Hub (no reload!) blocks ALL 3 keys including intermediate s2.
	liveBlocked := hubSrv.collectSearchBlockedKeys()
	for i, k := range []string{k1, k2, k3} {
		if !liveBlocked[k] {
			t.Fatalf("R5 P1-2 regression: live collectSearchBlockedKeys() missing s%d key %q without Hub reload", i+1, k)
		}
	}
	for i, sid := range []string{s1, s2, s3} {
		if !hubSrv.workerBlockedForSessionIndex("", "", sid) {
			t.Fatalf("R5 P1-2 regression: live workerBlockedForSessionIndex missing s%d (%q) without Hub reload", i+1, sid)
		}
	}

	// Rollback consistency: force an insert failure on search_session_excluded,
	// rotate to sRollback, and attempt saveStateDeltaLocked. On rollback, neither
	// SQLite nor st.ExcludedSessions may contain kRollback.
	kRollback := sessionKey("", "claude", sRollback)
	if _, err := sp.db.Exec(fmt.Sprintf(`CREATE TEMP TRIGGER fail_r5_exc BEFORE INSERT ON search_session_excluded
		WHEN NEW.session_key = '%s'
		BEGIN SELECT RAISE(ABORT, 'simulated rollback'); END`, kRollback)); err != nil {
		t.Fatalf("create rollback trigger: %v", err)
	}

	sp.mu.Lock()
	w.setSession(sRollback)
	sp.dirty = true
	rollbackErr := sp.flushLocked()
	inMemAfterRollback := sp.st.ExcludedSessions[kRollback]
	sp.mu.Unlock()
	if rollbackErr == nil {
		t.Fatal("expected flushLocked to fail under simulated rollback trigger")
	}
	var dbAfterRollback int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, kRollback).Scan(&dbAfterRollback); err != nil {
		t.Fatal(err)
	}
	if dbAfterRollback != 0 || inMemAfterRollback {
		t.Fatalf("rollback mismatch: dbCount=%d inMemExcluded=%v (both must be false/0)", dbAfterRollback, inMemAfterRollback)
	}

	// Drop failure trigger and retry flush: both SQLite and live memory must now include kRollback.
	if _, err := sp.db.Exec(`DROP TRIGGER fail_r5_exc`); err != nil {
		t.Fatalf("drop rollback trigger: %v", err)
	}
	sp.mu.Lock()
	sp.dirty = true
	retryErr := sp.flushLocked()
	inMemAfterCommit := sp.st.ExcludedSessions[kRollback]
	sp.mu.Unlock()
	if retryErr != nil {
		t.Fatalf("retry flushLocked failed: %v", retryErr)
	}
	var dbAfterCommit int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, kRollback).Scan(&dbAfterCommit); err != nil {
		t.Fatal(err)
	}
	if dbAfterCommit != 1 || !inMemAfterCommit {
		t.Fatalf("post-commit mismatch: dbCount=%d inMemExcluded=%v (expected 1/true)", dbAfterCommit, inMemAfterCommit)
	}
	if !hubSrv.collectSearchBlockedKeys()[kRollback] {
		t.Fatalf("expected live collectSearchBlockedKeys() to contain %q after commit", kRollback)
	}

	// Also verify back-to-back rotations via setWorkerSessionLocked before a
	// single flush preserve intermediate sessions both live and after flush.
	s5 := "bbbb5555-1111-4111-8111-000000000005"
	s6 := "bbbb5555-1111-4111-8111-000000000006"
	k5 := sessionKey("", "claude", s5)
	k6 := sessionKey("", "claude", s6)
	sp.mu.Lock()
	sp.setWorkerSessionLocked(w, s5)
	sp.setWorkerSessionLocked(w, s6)
	sp.dirty = true
	sp.mu.Unlock()
	preFlush := hubSrv.collectSearchBlockedKeys()
	if !preFlush[k5] || !preFlush[k6] {
		t.Fatalf("expected live collectSearchBlockedKeys() to include both s5 and s6 before flush")
	}
	sp.flush()
	for _, k := range []string{k5, k6} {
		var n int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_excluded WHERE session_key = ?`, k).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("expected %q persisted in search_session_excluded after batched flush, got %d", k, n)
		}
		sp.mu.Lock()
		inMem := sp.st.ExcludedSessions[k]
		sp.mu.Unlock()
		if !inMem {
			t.Fatalf("expected %q in st.ExcludedSessions after batched flush", k)
		}
	}
}
