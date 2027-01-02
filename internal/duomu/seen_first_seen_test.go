package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func queryPaneSeenRow(t *testing.T, db *sql.DB, pane string) (compSeq uint64, done, seen int, doneSince, firstSeen int64) {
	t.Helper()
	if err := db.QueryRow(
		`SELECT completion_seq, done, seen, done_since, first_seen_at FROM pane_seen WHERE pane = ?`, pane,
	).Scan(&compSeq, &done, &seen, &doneSince, &firstSeen); err != nil {
		t.Fatalf("query pane_seen %s: %v", pane, err)
	}
	return
}

func TestSeenPanesBaselineEpochAndFirstSeenMatrix(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	// 1. Local machine "" (non-zero Epoch=1) cold start: old working & old done stay FirstSeenAt=0, DoneSince=0.
	vLocal1 := listVersion{Epoch: 1, Seq: 1}
	sp.observeAt("w1:p1", "working", seenRound{Session: "s1", HasAgent: true}, vLocal1)
	st, ds := sp.observeAt("w2:p1", "done", seenRound{Session: "s2", CompletionSeq: 1, HasAgent: true}, vLocal1)
	if st != "done" || !ds.IsZero() {
		t.Fatalf("local cold-start done = (%q, %v), want (done, zero)", st, ds)
	}
	if got := sp.firstSeen("w1:p1"); !got.IsZero() {
		t.Fatalf("local cold-start working firstSeen = %v, want zero", got)
	}
	if got := sp.firstSeen("w2:p1"); !got.IsZero() {
		t.Fatalf("local cold-start done firstSeen = %v, want zero", got)
	}
	sp.finishSyncAt(
		map[string]bool{"w1:p1": true, "w2:p1": true},
		map[string]bool{"": true},
		map[string]listVersion{"": vLocal1},
		1,
		map[string]bool{"": true},
	)

	// Same Epoch=1 incremental new pane immediately persists FirstSeenAt = now.
	now = now.Add(time.Minute)
	tInc := now
	vLocal2 := listVersion{Epoch: 1, Seq: 2}
	sp.observeAt("w3:p1", "working", seenRound{Session: "s3", HasAgent: true}, vLocal2)
	if got := sp.firstSeen("w3:p1"); !got.Equal(tInc) {
		t.Fatalf("incremental pane firstSeen = %v, want %v", got, tInc)
	}
	_, _, _, _, fsNano := queryPaneSeenRow(t, db, "w3:p1")
	if fsNano != tInc.UnixNano() {
		t.Fatalf("db first_seen_at = %d, want %d", fsNano, tInc.UnixNano())
	}

	// 4. Baseline old working pane w1:p1 (FirstSeenAt==0) completes in same epoch -> DoneSince=tDone, FirstSeenAt still 0.
	now = now.Add(time.Minute)
	tDone := now
	vLocal3 := listVersion{Epoch: 1, Seq: 3}
	st, ds = sp.observeAt("w1:p1", "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true}, vLocal3)
	if st != "done" || !ds.Equal(tDone) {
		t.Fatalf("baseline pane real done = (%q, %v), want (done, %v)", st, ds, tDone)
	}
	if got := sp.firstSeen("w1:p1"); !got.IsZero() {
		t.Fatalf("baseline pane firstSeen after done = %v, want zero", got)
	}
	// Returns to working -> FirstSeenAt still 0.
	now = now.Add(time.Minute)
	sp.observeAt("w1:p1", "working", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true}, listVersion{Epoch: 1, Seq: 4})
	if got := sp.firstSeen("w1:p1"); !got.IsZero() {
		t.Fatalf("baseline pane firstSeen back to working = %v, want zero", got)
	}

	// 6. Incremental pane w3:p1 cycles working -> done -> working: FirstSeenAt preserved & SQL ON CONFLICT never overwrites.
	now = now.Add(time.Minute)
	tW3Done := now
	st, ds = sp.observeAt("w3:p1", "done", seenRound{Session: "s3", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 1, Seq: 5})
	if st != "done" || !ds.Equal(tW3Done) || !sp.firstSeen("w3:p1").Equal(tInc) {
		t.Fatalf("w3:p1 done = (%q, %v, fs=%v), want (done, %v, fs=%v)", st, ds, sp.firstSeen("w3:p1"), tW3Done, tInc)
	}
	now = now.Add(time.Minute)
	sp.observeAt("w3:p1", "working", seenRound{Session: "s3", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 1, Seq: 6})
	_, _, _, _, fsNano = queryPaneSeenRow(t, db, "w3:p1")
	if fsNano != tInc.UnixNano() {
		t.Fatalf("w3:p1 first_seen_at after cycle = %d, want %d", fsNano, tInc.UnixNano())
	}

	// 2 & 3. Remote node fast reconnect between two polls (Epoch 1 -> Epoch 2, online && answered stay true).
	vNodeE1 := listVersion{Epoch: 1, Seq: 1}
	sp.observeAt("w1:p1@node-a", "working", seenRound{Session: "rn1", HasAgent: true}, vNodeE1)
	sp.finishSyncAt(
		map[string]bool{"w1:p1": true, "w2:p1": true, "w3:p1": true, "w1:p1@node-a": true},
		map[string]bool{"": true, "node-a": true},
		map[string]listVersion{"": {Epoch: 1, Seq: 6}, "node-a": vNodeE1},
		1,
		map[string]bool{"": true, "node-a": true},
	)
	now = now.Add(time.Minute)
	tNodeNew := now
	sp.observeAt("w2:p1@node-a", "working", seenRound{Session: "rn2", HasAgent: true}, listVersion{Epoch: 1, Seq: 2})
	now = now.Add(time.Minute)
	tNodeR7Done := now
	sp.observeAt("w2:p1@node-a", "done", seenRound{Session: "rn2", CompletionSeq: 7, HasAgent: true}, listVersion{Epoch: 1, Seq: 3})
	if err := sp.mark("w2:p1@node-a"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	tNodeSameDone := now
	sp.observeAt("w5:p1@node-a", "working", seenRound{Session: "rn5", HasAgent: true}, listVersion{Epoch: 1, Seq: 4})
	sp.observeAt("w5:p1@node-a", "done", seenRound{Session: "rn5", CompletionSeq: 3, HasAgent: true}, listVersion{Epoch: 1, Seq: 5})

	// Fast reconnect: Epoch jumps 1 -> 2 without ever marking node-a offline.
	now = now.Add(5 * time.Minute)
	vNodeE2 := listVersion{Epoch: 2, Seq: 1}
	sp.observeAt("w3:p1@node-a", "working", seenRound{Session: "rn3", HasAgent: true}, vNodeE2)
	st4, ds4 := sp.observeAt("w4:p1@node-a", "done", seenRound{Session: "rn4", CompletionSeq: 2, HasAgent: true}, vNodeE2)
	st5, ds5 := sp.observeAt("w5:p1@node-a", "done", seenRound{Session: "rn5", CompletionSeq: 3, HasAgent: true}, vNodeE2)
	st2, ds2 := sp.observeAt("w2:p1@node-a", "done", seenRound{Session: "rn2", CompletionSeq: 8, HasAgent: true}, vNodeE2)

	if !sp.firstSeen("w3:p1@node-a").IsZero() {
		t.Fatalf("reconnect old working firstSeen = %v, want zero", sp.firstSeen("w3:p1@node-a"))
	}
	if st4 != "done" || !ds4.IsZero() || !sp.firstSeen("w4:p1@node-a").IsZero() {
		t.Fatalf("reconnect old done = (%q, %v, fs=%v), want (done, zero, zero)", st4, ds4, sp.firstSeen("w4:p1@node-a"))
	}
	if st5 != "done" || !ds5.Equal(tNodeSameDone) || !sp.firstSeen("w5:p1@node-a").Equal(tNodeSameDone) {
		t.Fatalf("reconnect persisted same-round done = (%q, %v, fs=%v), want preserved %v", st5, ds5, sp.firstSeen("w5:p1@node-a"), tNodeSameDone)
	}
	// Scenario 3: persisted round 7 seen -> reconnect baseline round 8 done: Seen=false, DoneSince=0, FirstSeenAt=tNodeNew.
	if st2 != "done" || !ds2.IsZero() || !sp.firstSeen("w2:p1@node-a").Equal(tNodeNew) {
		t.Fatalf("reconnect round 8 = (%q, %v, fs=%v), want (done, zero, fs=%v)", st2, ds2, sp.firstSeen("w2:p1@node-a"), tNodeNew)
	}
	seq2, d2, s2, ds2Nano, fs2Nano := queryPaneSeenRow(t, db, "w2:p1@node-a")
	if seq2 != 8 || d2 != 1 || s2 != 0 || ds2Nano != 0 || fs2Nano != tNodeNew.UnixNano() {
		t.Fatalf("db w2:p1@node-a = (seq=%d done=%d seen=%d ds=%d fs=%d), want (8,1,0,0,%d)", seq2, d2, s2, ds2Nano, fs2Nano, tNodeNew.UnixNano())
	}
	_ = tNodeR7Done

	sp.finishSyncAt(
		map[string]bool{"w1:p1": true, "w2:p1": true, "w3:p1": true, "w1:p1@node-a": true, "w2:p1@node-a": true, "w3:p1@node-a": true, "w4:p1@node-a": true, "w5:p1@node-a": true},
		map[string]bool{"node-a": true},
		map[string]listVersion{"node-a": vNodeE2},
		2,
		map[string]bool{"": true, "node-a": true},
	)
	if sp.baselineEpoch["node-a"] != 2 {
		t.Fatalf("baselineEpoch[node-a] = %d, want 2", sp.baselineEpoch["node-a"])
	}

	// 7. Stale paneVer snapshot (Epoch 1 < Epoch 2) stays strictly read-only.
	now = now.Add(time.Minute)
	sp.observeAt("w99:p1@node-a", "working", seenRound{Session: "stale", HasAgent: true}, listVersion{Epoch: 1, Seq: 99})
	if !sp.firstSeen("w99:p1@node-a").IsZero() {
		t.Fatalf("stale paneVer wrote firstSeen = %v", sp.firstSeen("w99:p1@node-a"))
	}
	if sp.baselineEpoch["node-a"] != 2 {
		t.Fatalf("stale paneVer modified baselineEpoch = %d", sp.baselineEpoch["node-a"])
	}
}

func TestSeenPanesStaleAgentVerNeverWritesFirstSeenOrDoneSince(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	// Finish Epoch 1 baseline on node-a so incremental writes are enabled.
	sp.finishSyncAt(map[string]bool{}, map[string]bool{"node-a": true}, map[string]listVersion{"node-a": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"node-a": true})

	// Commit round 7 with paneVer=(1,3), agentVer=(1,2) and mark seen.
	tR7 := now.Add(time.Minute)
	now = tR7
	pane := "w2:p1@node-a"
	st, ds := sp.observeAt(pane, "done", seenRound{CompletionSeq: 7, HasAgent: true, AgentVer: listVersion{Epoch: 1, Seq: 2}}, listVersion{Epoch: 1, Seq: 3})
	if st != "done" || !ds.Equal(tR7) {
		t.Fatalf("round 7 = (%q, %v), want (done, %v)", st, ds, tR7)
	}
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// 8. Same paneVer=(1,3) AND higher paneVer=(1,4) with stale AgentVer=(1,1) MUST reject both done & unrecorded working.
	now = now.Add(5 * time.Minute)
	for _, pv := range []listVersion{{Epoch: 1, Seq: 3}, {Epoch: 1, Seq: 4}} {
		if got, _ := sp.observeAt(pane, "done", seenRound{CompletionSeq: 6, HasAgent: true, AgentVer: listVersion{Epoch: 1, Seq: 1}}, pv); got != "idle" {
			t.Fatalf("stale agentVer paneVer=%+v got %q, want idle", pv, got)
		}
		sp.observeAt("w9:p1@node-a", "working", seenRound{Session: "new", HasAgent: true, AgentVer: listVersion{Epoch: 1, Seq: 1}}, pv)
		if !sp.firstSeen("w9:p1@node-a").IsZero() {
			t.Fatalf("stale agentVer wrote firstSeen for unrecorded pane with paneVer=%+v", pv)
		}
	}

	seq, d, s, dsNano, fsNano := queryPaneSeenRow(t, db, pane)
	if seq != 7 || d != 1 || s != 1 || dsNano != tR7.UnixNano() || fsNano != tR7.UnixNano() {
		t.Fatalf("pane_seen corrupted = (seq=%d done=%d seen=%d ds=%d fs=%d)", seq, d, s, dsNano, fsNano)
	}
	if sp.lastVer["node-a"] != (listVersion{Epoch: 1, Seq: 3}) || sp.lastAgentVer["node-a"] != (listVersion{Epoch: 1, Seq: 2}) {
		t.Fatalf("watermarks advanced on stale agentVer: lastVer=%+v lastAgentVer=%+v", sp.lastVer["node-a"], sp.lastAgentVer["node-a"])
	}
}

func TestSeenPanesRecordStartAndStateStartedAtPriority(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tLaunch := time.Date(2026, 12, 8, 14, 0, 0, 123456789, time.UTC)
	tWorker := time.Date(2026, 12, 8, 13, 55, 0, 0, time.UTC)
	codex := "codex"
	h := newHerdr("", "hub", dir)
	h.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w1", Number: 1, Label: "ui"}, {ID: "w2", Number: 2, Label: "wrk"}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{
				{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"},
				{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"},
			}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
		default:
			return nil, &HerdrError{Code: "unknown", Message: method}
		}
	})

	s := withTestSuper(&Server{herdr: h}, &Super{db: db, st: &State{Workers: map[string]*Worker{
		"w-active": {Name: "w-active", PaneID: "w2:p1", CreatedAt: tWorker, Status: "working"},
	}}})
	s.seen.now = func() time.Time { return tLaunch }
	s.seen.attachDB(db)
	// Scenario 5: UI launch records immutable start for w1:p1 (and even if recorded for w2:p1, worker CreatedAt wins).
	s.seen.RecordStart("w1:p1", tLaunch)
	s.seen.RecordStart("w2:p1", tLaunch)

	st := s.state(context.Background())
	if !st.OK || len(st.Agents) != 2 {
		t.Fatalf("state = %+v", st)
	}
	byPane := map[string]AgentView{}
	for _, a := range st.Agents {
		byPane[a.PaneID] = a
	}
	if !byPane["w1:p1"].StartedAt.Equal(tLaunch) {
		t.Fatalf("non-worker UI pane StartedAt = %v, want %v", byPane["w1:p1"].StartedAt, tLaunch)
	}
	if !byPane["w2:p1"].StartedAt.Equal(tWorker) {
		t.Fatalf("worker pane StartedAt = %v, want worker CreatedAt %v", byPane["w2:p1"].StartedAt, tWorker)
	}

	// Simulate hub restart: fresh seenPanes restores RecordStart from DB.
	s2 := withTestSuper(&Server{herdr: h}, &Super{db: db, st: &State{Workers: map[string]*Worker{}}})
	st2 := s2.state(context.Background())
	for _, a := range st2.Agents {
		if a.PaneID == "w1:p1" && !a.StartedAt.Equal(tLaunch) {
			t.Fatalf("after restart w1:p1 StartedAt = %v, want %v", a.StartedAt, tLaunch)
		}
	}
}

func TestLaunchAgentRecordsStart(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tLaunch := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	h := newHerdr("", "hub", dir)
	h.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.create":
			return map[string]any{
				"workspace": map[string]any{"workspace_id": "w8"},
				"root_pane": map[string]any{"pane_id": "w8:p1"},
			}, nil
		case "agent.start":
			return map[string]any{"ok": true}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	h.local.Agents = []string{"codex"}
	s := withTestSuper(&Server{herdr: h, home: dir}, &Super{db: db, st: &State{}})
	s.seen.now = func() time.Time { return tLaunch }

	req := httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(`{"kind":"codex","name":"ui-test","cwd":"~"}`))
	rec := httptest.NewRecorder()
	s.launchAgent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("launchAgent = %d: %s", rec.Code, rec.Body.String())
	}
	if got := s.seen.firstSeen("w8:p1"); !got.Equal(tLaunch) {
		t.Fatalf("launchAgent firstSeen = %v, want %v", got, tLaunch)
	}
	_, _, _, _, fsNano := queryPaneSeenRow(t, db, "w8:p1")
	if fsNano != tLaunch.UnixNano() {
		t.Fatalf("db first_seen_at = %d, want %d", fsNano, tLaunch.UnixNano())
	}
}

func TestSnapshotWorkersLockedNameTieBreaker(t *testing.T) {
	same := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	sp := &Super{st: &State{Workers: map[string]*Worker{
		"worker-z": {Name: "worker-z", CreatedAt: same, Status: "working"},
		"worker-a": {Name: "worker-a", CreatedAt: same, Status: "working"},
		"worker-m": {Name: "worker-m", CreatedAt: same, Status: "working"},
		"worker-n": {Name: "worker-n", CreatedAt: same.Add(time.Second), Status: "working"},
	}}}
	got := sp.snapshotWorkersLocked(same.Add(time.Minute), false)
	want := []string{"worker-n", "worker-a", "worker-m", "worker-z"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Name != want[i] {
			t.Fatalf("workers[%d] = %q, want %q (all=%v)", i, got[i].Name, want[i], got)
		}
	}
}

func TestMigratePaneSeenAddsFirstSeenAtColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE pane_seen (
		pane TEXT PRIMARY KEY,
		session TEXT NOT NULL DEFAULT '',
		completion_seq INTEGER NOT NULL DEFAULT 0,
		done INTEGER NOT NULL DEFAULT 0,
		done_since INTEGER NOT NULL DEFAULT 0,
		seen INTEGER NOT NULL DEFAULT 0,
		seen_at INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0
	); INSERT INTO pane_seen(pane, session, completion_seq, done, done_since, seen) VALUES('w1:p1', 's1', 3, 1, 1000, 0);`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}

	db, err := openDB(path)
	if err != nil {
		t.Fatalf("openDB legacy migration failed: %v", err)
	}
	defer db.Close()

	seq, d, s, dsNano, fsNano := queryPaneSeenRow(t, db, "w1:p1")
	if seq != 3 || d != 1 || s != 0 || dsNano != 1000 || fsNano != 0 {
		t.Fatalf("migrated row = (%d,%d,%d,%d,%d), want (3,1,0,1000,0)", seq, d, s, dsNano, fsNano)
	}
}

func TestSeenRecordStartSurvivesSameVersionCachedReplayAndPrunesOnNewerSnapshot(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	now := t0
	var sp seenPanes
	sp.now = func() time.Time { return now }
	sp.attachDB(db)

	v1 := listVersion{Epoch: 1, Seq: 1}
	v2 := listVersion{Epoch: 1, Seq: 2}
	v3 := listVersion{Epoch: 1, Seq: 3}

	// 1. Commit baseline snapshot (1,1) with existing pane w1:p1.
	sp.observeAt("w1:p1", "working", seenRound{Session: "s1", HasAgent: true}, v1)
	sp.finishSyncAt(map[string]bool{"w1:p1": true}, map[string]bool{"": true}, map[string]listVersion{"": v1}, 1, map[string]bool{"": true})

	// 2. UI launches new pane w2:p1 at 11:00:00Z -> RecordStart persists FirstSeenAt.
	sp.RecordStart("w2:p1", t0)

	// 3. Cached replay of the same version (1,1) missing w2:p1 must NOT prune RecordStart.
	sp.finishSyncAt(map[string]bool{"w1:p1": true}, map[string]bool{"": true}, map[string]listVersion{"": v1}, 1, map[string]bool{"": true})
	if got := sp.firstSeen("w2:p1"); !got.Equal(t0) {
		t.Fatalf("after same-version cached replay, firstSeen = %v, want %v", got, t0)
	}

	// 4. Unversioned finishSync also must not prune an unobserved RecordStart.
	sp.finishSync(map[string]bool{"w1:p1": true}, map[string]bool{"": true}, map[string]bool{"": true})
	if got := sp.firstSeen("w2:p1"); !got.Equal(t0) {
		t.Fatalf("after unversioned finishSync, firstSeen = %v, want %v", got, t0)
	}

	// 5. Later snapshot (1,2) observes w2:p1 at 11:00:04Z -> must keep 11:00:00Z, not drift to 11:00:04Z.
	now = t0.Add(4 * time.Second)
	sp.observeAt("w1:p1", "working", seenRound{Session: "s1", HasAgent: true}, v2)
	sp.observeAt("w2:p1", "working", seenRound{Session: "s2", HasAgent: true}, v2)
	sp.finishSyncAt(map[string]bool{"w1:p1": true, "w2:p1": true}, map[string]bool{"": true}, map[string]listVersion{"": v2}, 1, map[string]bool{"": true})

	// 6. Reopen DB and verify persisted first_seen_at is still 11:00:00Z.
	db.Close()
	db2, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var sp2 seenPanes
	sp2.now = func() time.Time { return now }
	sp2.attachDB(db2)
	if got := sp2.firstSeen("w2:p1"); !got.Equal(t0) {
		t.Fatalf("after DB reopen, firstSeen = %v, want %v (must not drift by 4s)", got, t0)
	}

	// 7. A genuinely newer snapshot (1,3) confirming an unobserved RecordStart pane is absent MUST prune it.
	sp2.observeAt("w1:p1", "working", seenRound{Session: "s1", HasAgent: true}, v2)
	sp2.finishSyncAt(map[string]bool{"w1:p1": true, "w2:p1": true}, map[string]bool{"": true}, map[string]listVersion{"": v2}, 1, map[string]bool{"": true})
	sp2.RecordStart("w3:p1", now)
	sp2.finishSyncAt(map[string]bool{"w1:p1": true, "w2:p1": true}, map[string]bool{"": true}, map[string]listVersion{"": v3}, 1, map[string]bool{"": true})
	if got := sp2.firstSeen("w3:p1"); !got.IsZero() {
		t.Fatalf("strictly newer snapshot missing w3:p1 did not prune it: firstSeen = %v", got)
	}
	var count int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM pane_seen WHERE pane = 'w3:p1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("pane_seen rows for pruned w3:p1 = %d, want 0", count)
	}
}

func TestServerStateSampledBeforeLaunchDoesNotPruneRecordStart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Pin local title cache so Server.state does not spend time scanning disk.
	titles.Lock()
	prevTitle := titles.by[""]
	titles.by[""] = &titleCache{at: time.Now(), m: map[string]paneSession{}}
	titles.Unlock()
	t.Cleanup(func() {
		titles.Lock()
		if prevTitle == nil {
			delete(titles.by, "")
		} else {
			titles.by[""] = prevTitle
		}
		titles.Unlock()
	})

	t0 := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	codex := "codex"
	var (
		mu             sync.Mutex
		now            = t0
		panes          = []Pane{}
		agents         = []Agent{}
		pauseNextAgent bool
		createdCount   int
	)
	agentPaused := make(chan struct{})
	releaseAgent := make(chan struct{})

	h := newHerdr("", "hub", dir)
	h.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "demo", Number: 2}}}, nil
		case "pane.list":
			mu.Lock()
			out := append([]Pane(nil), panes...)
			mu.Unlock()
			return map[string]any{"type": "pane_list", "panes": out}, nil
		case "agent.list":
			mu.Lock()
			pause := pauseNextAgent
			pauseNextAgent = false
			out := append([]Agent(nil), agents...)
			mu.Unlock()
			if pause {
				close(agentPaused)
				<-releaseAgent
			}
			return map[string]any{"type": "agent_list", "agents": out}, nil
		case "workspace.create":
			mu.Lock()
			createdCount++
			n := createdCount
			mu.Unlock()
			if n == 1 {
				return map[string]any{
					"workspace": map[string]any{"workspace_id": "w2"},
					"root_pane": map[string]any{"pane_id": "w2:p1"},
				}, nil
			}
			return map[string]any{
				"workspace": map[string]any{"workspace_id": "w3"},
				"root_pane": map[string]any{"pane_id": "w3:p1"},
			}, nil
		case "agent.start":
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	h.local.Agents = []string{"codex"}
	s := withTestSuper(&Server{herdr: h, home: dir}, &Super{db: db, st: &State{}})
	s.seen.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	// 1. Commit baseline empty snapshot (1,1).
	if st := s.state(context.Background()); !st.OK {
		t.Fatalf("baseline state failed: %+v", st)
	}

	// 2. Start pass 2: pane.list returns empty (sampled BEFORE launch), then pauses in agent.list.
	mu.Lock()
	pauseNextAgent = true
	mu.Unlock()
	pass2Done := make(chan PaneState, 1)
	go func() {
		pass2Done <- s.state(context.Background())
	}()
	select {
	case <-agentPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("pass 2 did not reach agent.list pause")
	}

	// 3. While pass 2 holds its pre-launch pane.list sample, launchAgent creates w2:p1 at 11:00:00Z.
	req := httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(`{"kind":"codex","name":"ui-race","cwd":"~"}`))
	rec := httptest.NewRecorder()
	s.launchAgent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("launchAgent w2:p1 = %d: %s", rec.Code, rec.Body.String())
	}
	if got := s.seen.firstSeen("w2:p1"); !got.Equal(t0) {
		t.Fatalf("right after launchAgent, firstSeen = %v, want %v", got, t0)
	}

	// Release pass 2 and wait for it to commit its pre-launch empty pane.list.
	close(releaseAgent)
	select {
	case st := <-pass2Done:
		if !st.OK {
			t.Fatalf("pass 2 state failed: %+v", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pass 2 state did not finish")
	}

	// Pre-launch pane.list MUST NOT have deleted w2:p1's RecordStart row.
	if got := s.seen.firstSeen("w2:p1"); !got.Equal(t0) {
		t.Fatalf("after pre-launch state applied, firstSeen = %v, want %v", got, t0)
	}
	_, _, _, _, fsNano := queryPaneSeenRow(t, db, "w2:p1")
	if fsNano != t0.UnixNano() {
		t.Fatalf("after pre-launch state applied, db first_seen_at = %d, want %d", fsNano, t0.UnixNano())
	}

	// 4. Pass 3 at 11:00:04Z observes w2:p1 for the first time -> StartedAt must stay 11:00:00Z.
	mu.Lock()
	now = t0.Add(4 * time.Second)
	panes = []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}}
	agents = []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}}
	mu.Unlock()

	st := s.state(context.Background())
	if !st.OK || len(st.Agents) != 1 {
		t.Fatalf("pass 3 state = %+v, want 1 agent", st)
	}
	if !st.Agents[0].StartedAt.Equal(t0) {
		t.Fatalf("pass 3 StartedAt = %v, want %v (must not drift by 4s)", st.Agents[0].StartedAt, t0)
	}

	// Reopen DB to verify persistence.
	db2, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	_, _, _, _, fsNano = queryPaneSeenRow(t, db2, "w2:p1")
	if fsNano != t0.UnixNano() {
		t.Fatalf("reopened db first_seen_at = %d, want %d", fsNano, t0.UnixNano())
	}

	// 5. Launch w3:p1 that never appears; a subsequent state sampled AFTER launch MUST prune it.
	req2 := httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(`{"kind":"codex","name":"ui-vanish","cwd":"~"}`))
	rec2 := httptest.NewRecorder()
	s.launchAgent(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("launchAgent w3:p1 = %d: %s", rec2.Code, rec2.Body.String())
	}
	if s.seen.firstSeen("w3:p1").IsZero() {
		t.Fatal("expected w3:p1 RecordStart to be stored before post-launch state")
	}
	// Ensure post-launch sample has strictly later monotonic timestamp than RecordStart.
	time.Sleep(time.Millisecond)
	if st := s.state(context.Background()); !st.OK {
		t.Fatalf("post-launch prune state failed: %+v", st)
	}
	if got := s.seen.firstSeen("w3:p1"); !got.IsZero() {
		t.Fatalf("post-launch snapshot missing w3:p1 did not prune it: firstSeen = %v", got)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pane_seen WHERE pane = 'w3:p1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("pane_seen rows for genuinely absent w3:p1 = %d, want 0", count)
	}
}
