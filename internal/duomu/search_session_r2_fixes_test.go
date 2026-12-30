package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchR2P0_1_RemotePurgeFailureDoesNotBlockStartupAndRetries verifies
// that a SQLite error during legacy remote-copy purge rolls back cleanly, does
// NOT prevent Hub startup (openDB / newSuper), keeps legacy remote rows hidden
// from local queries during outage, and retries to completion in background.
func TestSearchR2P0_1_RemotePurgeFailureDoesNotBlockStartupAndRetries(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")

	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("initial openDB: %v", err)
	}
	nowMS := time.Now().UnixMilli()
	localKey := sessionKey("", "claude", "r2-p0-local")
	remoteKey := sessionKey("m-old-node", "claude", "r2-p0-remote")

	localRoute, _ := json.Marshal(sessionSearchRoute{
		Scope: searchScopeSession, SessionKey: localKey, SessionRef: "#/h/" + lifecycleID(localKey),
		SourceType: "history", HistoryID: lifecycleID(localKey), Kind: "claude", Session: "r2-p0-local",
		Title: "Local Hub Session", Cwd: "/proj/local", At: 10, Role: "user", Turn: 1,
	})
	remoteRoute, _ := json.Marshal(sessionSearchRoute{
		Scope: searchScopeSession, SessionKey: remoteKey, SessionRef: "#/h/" + lifecycleID(remoteKey),
		SourceType: "history", HistoryID: lifecycleID(remoteKey), Machine: "m-old-node", Kind: "claude", Session: "r2-p0-remote",
		Title: "Legacy Remote Copy", Cwd: "/proj/remote", At: 20, Role: "user", Turn: 1,
	})
	if err := upsertSearchDoc(db, searchDoc{
		DocID: "st:" + localKey + ":10:0", Kind: searchKindSessionTurn,
		Title: "Local Hub Session", Body: "r2_p0_shared_token local_only_body",
		RouteJSON: string(localRoute), TS: nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	if err := upsertSearchDoc(db, searchDoc{
		DocID: "st:" + remoteKey + ":20:0", Kind: searchKindSessionTurn,
		Title: "Legacy Remote Copy", Body: "r2_p0_shared_token legacy_remote_body",
		RouteJSON: string(remoteRoute), TS: nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: localKey, Machine: "", Kind: "claude", SessionID: "r2-p0-local",
		SourceType: "history", HistoryID: lifecycleID(localKey), Title: "Local Hub Session",
		Cwd: "/proj/local", DocCount: 1, LastMsgAt: nowMS, UpdatedAt: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: remoteKey, Machine: "m-old-node", Kind: "claude", SessionID: "r2-p0-remote",
		SourceType: "history", HistoryID: lifecycleID(remoteKey), Title: "Legacy Remote Copy",
		Cwd: "/proj/remote", DocCount: 1, LastMsgAt: nowMS, UpdatedAt: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('r2_p0_unrelated','keep_me') ON CONFLICT(k) DO UPDATE SET v=excluded.v`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Inject a write failure on remote search_docs deletion to simulate a failing
	// migration mid-transaction (after search_fts delete, before commit).
	if _, err := db.Exec(`CREATE TRIGGER r2_abort_remote_purge
		BEFORE DELETE ON search_docs
		WHEN OLD.kind = 'session_turn' AND COALESCE(json_extract(OLD.route_json, '$.machine'), '') != ''
		BEGIN
			SELECT RAISE(ABORT, 'r2 forced purge failure');
		END`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	// Reopening via newSuper must NOT fail or block Hub startup.
	home := t.TempDir()
	srv := &Server{home: home, herdr: newHerdr("", "hub-test", home)}
	sup, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("newSuper must not fail when remote purge fails: %v", err)
	}
	srv.setSuper(sup)

	// During the outage, local Hub queries must still work and exclude remote rows.
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_p0_shared_token", Limit: 20})
	if err != nil {
		t.Fatalf("SearchSessions during purge failure: %v", err)
	}
	if res.Total != 1 || len(res.Results) != 1 || res.Results[0].Machine != "" {
		t.Fatalf("expected only local hit during deferred purge, got total=%d hits=%+v", res.Total, res.Results)
	}

	// Verify the failed transaction rolled back cleanly (both doc and FTS row intact until retry).
	var remoteDocs, remoteFTS int
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') != ''`).Scan(&remoteDocs)
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'legacy_remote_body'`).Scan(&remoteFTS)
	if remoteDocs != 1 || remoteFTS != 1 {
		t.Fatalf("expected clean rollback before retry, got remoteDocs=%d remoteFTS=%d", remoteDocs, remoteFTS)
	}

	// Remove the injected fault and run background pass -> cleanup must retry and finish.
	if _, err := sup.db.Exec(`DROP TRIGGER r2_abort_remote_purge`); err != nil {
		t.Fatal(err)
	}
	srv.runSessionSearchIndexPass(time.Second, false)

	var remoteStates, localDocs int
	var kvVal string
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') != ''`).Scan(&remoteDocs)
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_session_state WHERE machine != ''`).Scan(&remoteStates)
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'legacy_remote_body'`).Scan(&remoteFTS)
	_ = sup.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') = ''`).Scan(&localDocs)
	_ = sup.db.QueryRow(`SELECT v FROM kv WHERE k='r2_p0_unrelated'`).Scan(&kvVal)
	if remoteDocs != 0 || remoteStates != 0 || remoteFTS != 0 {
		t.Fatalf("retry purge left remote rows: docs=%d states=%d fts=%d", remoteDocs, remoteStates, remoteFTS)
	}
	if localDocs != 1 || kvVal != "keep_me" {
		t.Fatalf("retry purge harmed local data: localDocs=%d kv=%q", localDocs, kvVal)
	}
}

// TestSearchR2P1_1_DivergedSameByteOffsetPreservesBothTurns verifies that two
// nodes sharing the same Claude session UUID with a common prefix and diverged
// messages starting at the EXACT SAME byte offset preserve both diverged turns
// (including both different-text and same-text-different-timestamp cases) while
// still deduplicating the shared prefix turn.
func TestSearchR2P1_1_DivergedSameByteOffsetPreservesBothTurns(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-div-a", "node-div-a", "tok-div-a")
	tokB := addR1TestMachine(hubSrv, "m-div-b", "node-div-b", "tok-div-b")

	sharedUUID := "33333333-3333-3333-3333-000000000118"
	line1 := `{"type":"user","timestamp":"2026-06-01T10:00:00Z","message":{"role":"user","content":"r2_div_tok shared_prefix_line"}}` + "\n"
	line2A := `{"type":"user","timestamp":"2026-06-01T10:01:00Z","message":{"role":"user","content":"r2_div_tok branch_alpha_msg"}}` + "\n"
	line2B := `{"type":"user","timestamp":"2026-06-01T10:02:00Z","message":{"role":"user","content":"r2_div_tok branch_beta__msg"}}` + "\n"
	line3A := `{"type":"user","timestamp":"2026-06-01T10:03:00Z","message":{"role":"user","content":"r2_div_tok same_body_diverged"}}` + "\n"
	line3B := `{"type":"user","timestamp":"2026-06-01T10:04:00Z","message":{"role":"user","content":"r2_div_tok same_body_diverged"}}` + "\n"
	if len(line2A) != len(line2B) {
		t.Fatalf("test fixture setup: line2A len=%d != line2B len=%d", len(line2A), len(line2B))
	}

	writeClaude := func(home, content string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-div")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, sharedUUID+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	homeA := t.TempDir()
	homeB := t.TempDir()
	writeClaude(homeA, line1+line2A+line3A)
	writeClaude(homeB, line1+line2B+line3B)

	nodeA, stopA := startRealSearchNode(t, hubHTTP.URL, "m-div-a", "node-div-a", tokA, homeA, nil)
	defer stopA()
	nodeB, stopB := startRealSearchNode(t, hubHTTP.URL, "m-div-b", "node-div-b", tokB, homeB, nil)
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-div-a")
	waitMachineSearchReady(t, hubSrv, "m-div-b")

	// Confirm both nodes independently see 3 hits with identical byte offsets for line 2 and line 3.
	resA, err := nodeA.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "r2_div_tok", Limit: 10}, localSearchOptions{IncludeMeta: true})
	if err != nil || len(resA.Results) != 3 {
		t.Fatalf("nodeA local search: len=%d err=%v", len(resA.Results), err)
	}
	resB, err := nodeB.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: "r2_div_tok", Limit: 10}, localSearchOptions{IncludeMeta: true})
	if err != nil || len(resB.Results) != 3 {
		t.Fatalf("nodeB local search: len=%d err=%v", len(resB.Results), err)
	}
	// Verify byte offset collision actually occurs in the fixture.
	offsA := map[int64]bool{}
	for _, h := range resA.Results {
		offsA[h.Loc.At] = true
	}
	sameOffs := 0
	for _, h := range resB.Results {
		if offsA[h.Loc.At] {
			sameOffs++
		}
	}
	if sameOffs != 3 {
		t.Fatalf("expected all 3 byte offsets to match between fixtures, got %d", sameOffs)
	}

	// Hub cross-node search must return 1 shared + 2 diverged line2 + 2 diverged line3 = 5 hits.
	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_div_tok", Limit: 20})
	if err != nil {
		t.Fatalf("Hub SearchSessions: %v", err)
	}
	if res.Total != 5 || len(res.Results) != 5 {
		t.Fatalf("diverged same-offset search: total=%d len=%d (want 5); hits=%+v", res.Total, len(res.Results), res.Results)
	}
	if res.Coverage.MatchedSessions != 1 {
		t.Fatalf("matched_sessions=%d, want 1", res.Coverage.MatchedSessions)
	}
	hasAlpha, hasBeta := false, false
	sameBodyCount := 0
	for _, h := range res.Results {
		if strings.Contains(h.Snippet, "branch_alpha_msg") && h.Machine == "m-div-a" && h.Loc.At == int64(len(line1)) {
			hasAlpha = true
		}
		if strings.Contains(h.Snippet, "branch_beta__msg") && h.Machine == "m-div-b" && h.Loc.At == int64(len(line1)) {
			hasBeta = true
		}
		if strings.Contains(h.Snippet, "same_body_diverged") {
			sameBodyCount++
		}
	}
	if !hasAlpha || !hasBeta || sameBodyCount != 2 {
		t.Fatalf("missing diverged turns: hasAlpha=%v hasBeta=%v sameBodyCount=%d hits=%+v", hasAlpha, hasBeta, sameBodyCount, res.Results)
	}
}

// TestSearchR2P1_2_Phase2And3FailuresMarkCoverageAndConsistentTotals verifies:
// (a) When Phase 1 succeeds on both nodes for an overlapping session and Phase 2
//     (keys_only=true) returns 503 on Node B, Coverage reports FailedMachines=1
//     and Total is consistent with returned Results (no total=1 with 2 hits).
// (b) When a replica has >1000 suppressed duplicate turns followed by unique tail
//     turns, pagination reaches all unique tail turns without silent dropping.
// (c) When Phase 3 refill fails on Node B, Coverage reports FailedMachines=1.
// (d) Multi-phase slow nodes share one request deadline budget (not per-RPC N*2.5s).
func TestSearchR2P1_2_Phase2And3FailuresMarkCoverageAndConsistentTotals(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-p2-a", "node-p2-a", "tok-p2-a")
	tokB := addR1TestMachine(hubSrv, "m-p2-b", "node-p2-b", "tok-p2-b")

	sharedUUID := "44444444-4444-4444-4444-000000000201"
	sk := sessionKey("", "claude", sharedUUID)
	baseTS := time.Now().Add(-2 * time.Hour).UnixMilli()

	seedTurns := func(ns *Server, turns []int, prefix string) {
		tx, err := ns.sessionSearchDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range turns {
			ts := baseTS + int64(i)*1000
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Phase2 Test Session", Cwd: "/proj/p2", At: int64(i * 100), Role: "user", Turn: i,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, i*100),
				Kind:  searchKindSessionTurn, Title: "Phase2 Test Session",
				Body:      fmt.Sprintf("r2_phase2_tok %s_%04d", prefix, i),
				RouteJSON: string(rt), TS: ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Phase2 Test Session", Cwd: "/proj/p2",
			DocCount: len(turns), LastMsgAt: baseTS + int64(turns[len(turns)-1])*1000, UpdatedAt: baseTS + int64(turns[len(turns)-1])*1000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// Subtest (a): Phase 1 succeeds on both nodes (1 unique turn each in same session),
	// Phase 2 keys_only returns 503 on Node B.
	var keysOnlyCalls atomic.Int32
	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p2-a", "node-p2-a", tokA, t.TempDir(), func(ns *Server) {
		seedTurns(ns, []int{1}, "only_a")
	})
	defer stopA()
	_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p2-b", "node-p2-b", tokB, t.TempDir(), func(ns *Server) {
		seedTurns(ns, []int{2}, "only_b")
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeSessionSearchPath && r.Body != nil {
				bodyBytes, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				var nr nodeSessionSearchRequest
				if json.Unmarshal(bodyBytes, &nr) == nil && nr.KeysOnly {
					keysOnlyCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"injected keys_only 503"}`))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-p2-a")
	waitMachineSearchReady(t, hubSrv, "m-p2-b")

	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_phase2_tok", Limit: 20})
	if err != nil {
		t.Fatalf("SearchSessions with Phase 2 fault: %v", err)
	}
	if keysOnlyCalls.Load() == 0 {
		t.Fatalf("expected keys_only RPC to Node B to be intercepted")
	}
	if res.Coverage.FailedMachines != 1 || len(res.Coverage.FailedMachineNames) != 1 || res.Coverage.FailedMachineNames[0] != "node-p2-b" {
		t.Fatalf("Phase 2 503 must mark coverage failed: %+v", res.Coverage)
	}
	if res.Coverage.MachineErrors["node-p2-b"] == "" {
		t.Fatalf("expected MachineErrors[node-p2-b] to be populated: %+v", res.Coverage)
	}
	if res.Total < len(res.Results) || res.Total != 2 || len(res.Results) != 2 {
		t.Fatalf("inconsistent total/results under Phase 2 fault: total=%d len=%d", res.Total, len(res.Results))
	}
}

// TestSearchR2P1_2_UniqueTailAfterManyDuplicatesAndPhase3Fault verifies:
// - When Node B has 1,200 higher-ranked duplicate turns followed by 5 unique
//   older tail turns in the same session, deep pagination returns all 1,205
//   unique turns without silently truncating the tail.
// - When Phase 3 refill returns 503 or times out, Coverage reports the failure
//   and multi-phase latency stays bounded by one shared fan-out deadline.
func TestSearchR2P1_2_UniqueTailAfterManyDuplicatesAndPhase3Fault(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-tail-a", "node-tail-a", "tok-tail-a")
	tokB := addR1TestMachine(hubSrv, "m-tail-b", "node-tail-b", "tok-tail-b")

	sharedUUID := "55555555-5555-5555-5555-000000000301"
	sk := sessionKey("", "claude", sharedUUID)
	baseTS := time.Now().Add(-10 * time.Hour).UnixMilli()

	// Seed shared turns 10..1209 (newest) on both A and B; seed 5 unique OLDER
	// turns 1..5 on B so they sort AFTER all 1,200 duplicate turns!
	seedTail := func(ns *Server, includeUniqueTail bool) {
		tx, err := ns.sessionSearchDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		insert := func(i int, tag string) {
			ts := baseTS + int64(i)*1000
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Tail Replica Session", Cwd: "/proj/tail", At: int64(i * 100), Role: "user", Turn: i,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, i*100),
				Kind:  searchKindSessionTurn, Title: "Tail Replica Session",
				Body:      fmt.Sprintf("r2_tail_dup_tok %s_%04d", tag, i),
				RouteJSON: string(rt), TS: ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			count++
		}
		for i := 10; i < 1210; i++ {
			insert(i, "shared")
		}
		if includeUniqueTail {
			for i := 1; i <= 5; i++ {
				insert(i, "tail_unique_b")
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Tail Replica Session", Cwd: "/proj/tail",
			DocCount: count, LastMsgAt: baseTS + 1209*1000, UpdatedAt: baseTS + 1209*1000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-tail-a", "node-tail-a", tokA, t.TempDir(), func(ns *Server) {
		seedTail(ns, false)
	})
	defer stopA()
	_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-tail-b", "node-tail-b", tokB, t.TempDir(), func(ns *Server) {
		seedTail(ns, true)
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-tail-a")
	waitMachineSearchReady(t, hubSrv, "m-tail-b")

	// Browse (pure timestamp sort, identical across both nodes) so turns 1209..10
	// come first and Node B's 5 unique older turns 5..1 sit strictly at the tail.
	seenTurn := map[int]bool{}
	cursor := ""
	for page := 1; page <= 40; page++ {
		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Browse: true,
			Limit:  50,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("browse page %d: %v", page, err)
		}
		if res.Total != 1205 {
			t.Fatalf("browse page %d total=%d, want 1205", page, res.Total)
		}
		for _, h := range res.Results {
			if seenTurn[h.Turn] {
				t.Fatalf("browse page %d duplicate turn %d", page, h.Turn)
			}
			seenTurn[h.Turn] = true
		}
		if !res.HasMore {
			break
		}
		if res.NextCursor == "" || res.NextCursor == cursor {
			t.Fatalf("browse page %d invalid next_cursor=%q", page, res.NextCursor)
		}
		cursor = res.NextCursor
	}
	if len(seenTurn) != 1205 {
		t.Fatalf("collected %d unique turns, want 1205 (unique tail turns 1..5 dropped!)", len(seenTurn))
	}
	for i := 1; i <= 5; i++ {
		if !seenTurn[i] {
			t.Fatalf("missing unique tail turn %d", i)
		}
	}

	t.Run("phase3_refill_fault_and_shared_deadline", func(t *testing.T) {
		origTimeout := nodeSessionSearchTimeout
		nodeSessionSearchTimeout = 350 * time.Millisecond
		t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

		tokC := addR1TestMachine(hubSrv, "m-p3-a", "node-p3-a", "tok-p3-a")
		tokD := addR1TestMachine(hubSrv, "m-p3-b", "node-p3-b", "tok-p3-b")
		p3UUID := "66666666-6666-6666-6666-000000000401"
		p3SK := sessionKey("", "claude", p3UUID)
		noiseUUID := "66666666-6666-6666-6666-000000000402"
		noiseSK := sessionKey("", "claude", noiseUUID)
		seedP3 := func(ns *Server, sourceType, paneID string, extraUnique, noiseDocs int) {
			tx, err := ns.sessionSearchDB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			add := func(i int, tag string) {
				ts := baseTS + int64(i)*1000
				rt, _ := json.Marshal(sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: p3SK, SessionRef: canonicalSessionRef(sourceType, paneID, "", lifecycleID(p3SK)),
					SourceType: sourceType, PaneID: paneID, HistoryID: lifecycleID(p3SK), Kind: "claude", Session: p3UUID,
					Title: "P3 Refill Session", Cwd: "/proj/p3", At: int64(i * 100), Role: "user", Turn: i,
				})
				if err := upsertSearchDoc(tx, searchDoc{
					DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, p3SK, i*100),
					Kind:  searchKindSessionTurn, Title: "P3 Refill Session",
					Body:      fmt.Sprintf("r2_p3_refill_tok %s_%04d", tag, i),
					RouteJSON: string(rt), TS: ts,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
				n++
			}
			for i := 50; i < 75; i++ { // 25 shared turns (newest)
				add(i, "shared")
			}
			for i := 1; i <= extraUnique; i++ { // unique older turns on D
				add(i, "unique_d")
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: p3SK, Kind: "claude", SessionID: p3UUID, SourceType: sourceType,
				PaneID: paneID, HistoryID: lifecycleID(p3SK), Title: "P3 Refill Session", Cwd: "/proj/p3",
				DocCount: n, LastMsgAt: baseTS + 75*1000, UpdatedAt: baseTS + 75*1000,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			// Extra unrelated docs on D raise its local BM25 IDF so D's suppressed
			// duplicate turns score higher than C's hits, forcing Phase 3 refill on D.
			for i := 0; i < noiseDocs; i++ {
				rt, _ := json.Marshal(sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: noiseSK, SessionRef: "#/h/" + lifecycleID(noiseSK),
					SourceType: "history", HistoryID: lifecycleID(noiseSK), Kind: "claude", Session: noiseUUID,
					Title: "Noise Session", Cwd: "/proj/noise", At: int64(i * 100), Role: "user", Turn: i + 1,
				})
				if err := upsertSearchDoc(tx, searchDoc{
					DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, noiseSK, i*100),
					Kind:  searchKindSessionTurn, Title: "Noise Session",
					Body:      fmt.Sprintf("unrelated_background_corpus_doc_%04d", i),
					RouteJSON: string(rt), TS: baseTS,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			if noiseDocs > 0 {
				if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
					SessionKey: noiseSK, Kind: "claude", SessionID: noiseUUID, SourceType: "history",
					HistoryID: lifecycleID(noiseSK), Title: "Noise Session", Cwd: "/proj/noise",
					DocCount: noiseDocs, LastMsgAt: baseTS, UpdatedAt: baseTS,
				}); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}

		var failRefillD atomic.Bool
		var slowKeysOnly atomic.Bool
		var p3Calls atomic.Int32
		faultMW := func(isD bool) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == nodeSessionSearchPath && r.Body != nil {
						bodyBytes, _ := io.ReadAll(r.Body)
						r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
						var nr nodeSessionSearchRequest
						if json.Unmarshal(bodyBytes, &nr) == nil {
							if slowKeysOnly.Load() && nr.KeysOnly {
								select {
								case <-time.After(1 * time.Second):
								case <-r.Context().Done():
									return
								}
							}
							if isD && failRefillD.Load() && !nr.KeysOnly && nr.After != nil {
								p3Calls.Add(1)
								w.Header().Set("Content-Type", "application/json")
								w.WriteHeader(http.StatusServiceUnavailable)
								_, _ = w.Write([]byte(`{"error":"injected phase3 503"}`))
								return
							}
						}
					}
					next.ServeHTTP(w, r)
				})
			}
		}

		_, stopC := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p3-a", "node-p3-a", tokC, t.TempDir(), func(ns *Server) {
			seedP3(ns, "pane", "p-p3-c", 0, 0)
		}, faultMW(false))
		defer stopC()
		_, stopD := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p3-b", "node-p3-b", tokD, t.TempDir(), func(ns *Server) {
			seedP3(ns, "history", "", 10, 200)
		}, faultMW(true))
		defer stopD()
		waitMachineSearchReady(t, hubSrv, "m-p3-a")
		waitMachineSearchReady(t, hubSrv, "m-p3-b")

		// limit=20: Phase 1 fetches 21 rows from C (21 valid at lower IDF) and
		// 21 rows from D (all 21 suppressed at higher IDF, hasMore=true). Because
		// D's lastBound scores strictly above C's pageCutoff, Phase 3 MUST refill
		// D, hit the injected 503, and report FailedMachines=1.
		failRefillD.Store(true)
		p3Res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "r2_p3_refill_tok",
			Limit: 20,
		})
		failRefillD.Store(false)
		if err != nil {
			t.Fatalf("SearchSessions Phase 3 fault: %v", err)
		}
		if p3Calls.Load() == 0 {
			t.Fatalf("expected Phase 3 refill RPC on node-p3-b to be called")
		}
		if p3Res.Coverage.FailedMachines != 1 || len(p3Res.Coverage.FailedMachineNames) != 1 || p3Res.Coverage.FailedMachineNames[0] != "node-p3-b" {
			t.Fatalf("Phase 3 refill 503 must mark coverage failed: %+v", p3Res.Coverage)
		}

		// Now inject a slow sleep (1s) on Phase 2 KeysOnly for BOTH C and D while
		// nodeSessionSearchTimeout=350ms -> total wall time must be bounded near
		// 350ms (shared deadline, not stacked 2*350ms or sequential).
		slowKeysOnly.Store(true)
		start := time.Now()
		slowRes, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "r2_p3_refill_tok",
			Limit: 20,
		})
		elapsed := time.Since(start)
		slowKeysOnly.Store(false)
		if err != nil {
			t.Fatalf("SearchSessions shared deadline: %v", err)
		}
		if elapsed > 750*time.Millisecond {
			t.Fatalf("shared deadline exceeded: elapsed=%v (want < 750ms for 350ms budget)", elapsed)
		}
		if slowRes.Coverage.TimedOutMachines < 2 {
			t.Fatalf("expected both slow Phase 2 nodes timed out, got %+v", slowRes.Coverage)
		}
	})
}

// TestSearchR2P1_3_HubDeleteHistoryAtomicRollbackAndRetry verifies that if
// writing the search tombstone fails during POST /api/history/{id}/delete, the
// handler returns HTTP 500 and preserves the history row so a subsequent retry
// succeeds and removes both the history entry and its search index permanently.
func TestSearchR2P1_3_HubDeleteHistoryAtomicRollbackAndRetry(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	// Reset global history singleton cleanly for this test.
	history.Lock()
	origList, origLoaded := history.list, history.loaded
	history.list, history.loaded = nil, false
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = origList, origLoaded
		history.Unlock()
	})

	sessID := "r2-p13-hist-sess"
	sk := sessionKey("", "claude", sessID)
	histID := "hist-r2-p13"
	nowMS := time.Now().UnixMilli()

	// Seed history record in kv.ended_sessions and matching local FTS5 index.
	ended := []*Ended{{
		ID:      histID,
		Kind:    "claude",
		Machine: "",
		Cwd:     "/proj/hist",
		Session: sessID,
		Ended:   time.Now(),
	}}
	if err := srv.writeHistory(ended); err != nil {
		t.Fatal(err)
	}
	rt, _ := json.Marshal(sessionSearchRoute{
		Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + histID,
		SourceType: "history", HistoryID: histID, Kind: "claude", Session: sessID,
		Title: "Atomic Delete Test", Cwd: "/proj/hist", At: 10, Role: "user", Turn: 1,
	})
	if err := upsertSearchDoc(sp.db, searchDoc{
		DocID: "st:" + sk + ":10:0", Kind: searchKindSessionTurn,
		Title: "Atomic Delete Test", Body: "r2_p13_atomic_delete_tok",
		RouteJSON: string(rt), TS: nowMS,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: sk, Kind: "claude", SessionID: sessID, SourceType: "history",
		HistoryID: histID, Title: "Atomic Delete Test", Cwd: "/proj/hist",
		DocCount: 1, LastMsgAt: nowMS, UpdatedAt: nowMS,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Inject tombstone INSERT failure via SQLite trigger.
	if _, err := sp.db.Exec(`CREATE TRIGGER r2_abort_tombstone
		BEFORE INSERT ON search_session_deleted
		BEGIN
			SELECT RAISE(ABORT, 'r2 forced tombstone failure');
		END`); err != nil {
		t.Fatal(err)
	}

	callDelete := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/history/"+histID+"/delete", nil)
		req.SetPathValue("id", histID)
		rec := httptest.NewRecorder()
		srv.deleteHistory(rec, req)
		return rec
	}

	// First delete attempt MUST fail (non-200) and keep the history row intact.
	rec1 := callDelete()
	if rec1.Code == http.StatusOK {
		t.Fatalf("deleteHistory returned 200 despite tombstone failure: body=%s", rec1.Body.String())
	}
	var rawKV string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k='ended_sessions'`).Scan(&rawKV); err != nil {
		t.Fatalf("read ended_sessions after rollback: %v", err)
	}
	if !strings.Contains(rawKV, histID) {
		t.Fatalf("history row lost from kv.ended_sessions after tombstone failure: %s", rawKV)
	}

	// Remove fault trigger and retry the exact same delete request.
	if _, err := sp.db.Exec(`DROP TRIGGER r2_abort_tombstone`); err != nil {
		t.Fatal(err)
	}
	rec2 := callDelete()
	if rec2.Code != http.StatusOK {
		t.Fatalf("retry deleteHistory returned %d: %s", rec2.Code, rec2.Body.String())
	}

	// Verify history is gone, tombstone is persisted, and a fresh Server sees 0 hits.
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k='ended_sessions'`).Scan(&rawKV); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rawKV, histID) {
		t.Fatalf("history row still present after successful retry: %s", rawKV)
	}
	if !isSessionSearchTombstonedDB(context.Background(), sp.db, sk) {
		t.Fatalf("expected tombstone in search_session_deleted after retry")
	}

	freshSrv := &Server{home: srv.home, herdr: newHerdr("", "hub-test", srv.home)}
	freshSrv.setSuper(sp)
	t.Cleanup(freshSrv.stopSessionSearchIndexer) // its search starts a refresh of its own
	res, err := freshSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_p13_atomic_delete_tok", Limit: 10})
	if err != nil {
		t.Fatalf("fresh Server SearchSessions: %v", err)
	}
	if res.Total != 0 || len(res.Results) != 0 {
		t.Fatalf("deleted session still searchable on fresh Server: total=%d hits=%+v", res.Total, res.Results)
	}
}

// TestSearchR2P2_1_StateCacheHitSkipsTableScanAndRefreshesOnWrite verifies that
// repeated queries within the stats cache TTL reuse the cached immutable
// snapshot (with precomputed hashes/options) without re-scanning search_session_state,
// and that production writes invalidate the cache immediately.
func TestSearchR2P2_1_StateCacheHitSkipsTableScanAndRefreshesOnWrite(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	projDir := filepath.Join(srv.home, ".claude", "projects", "-proj-cache")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessID := "77777777-7777-7777-7777-000000000501"
	line := `{"type":"user","timestamp":"2026-06-01T10:00:00Z","message":{"role":"user","content":"r2_cache_hotpath_tok"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, sessID+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.runSessionSearchIndexPass(2*time.Second, false)

	// First load populates cache.
	res1, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_cache_hotpath_tok", Limit: 10})
	if err != nil || res1.Coverage.IndexedSessions != 1 {
		t.Fatalf("first query: indexed=%d err=%v", res1.Coverage.IndexedSessions, err)
	}

	// Second load must be a pure in-memory cache hit (even if a direct SQL insert
	// bypassed production invalidation, verifying no COUNT(*) scan runs on hot path).
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: sessionKey("", "claude", "direct-sql-bypass"), Kind: "claude", SessionID: "direct-sql-bypass",
		SourceType: "history", HistoryID: "h-direct", Title: "Direct SQL", Cwd: "/proj/direct",
		DocCount: 1, LastMsgAt: time.Now().UnixMilli(), UpdatedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_cache_hotpath_tok", Limit: 10})
	if err != nil {
		t.Fatalf("second query: %v", err)
	}
	if res2.Coverage.IndexedSessions != 1 {
		t.Fatalf("expected hot-path cache hit (indexed=1 without full-table COUNT(*)), got %d", res2.Coverage.IndexedSessions)
	}

	// Production write (deleteLocalSessionSearchIndex) must invalidate the cache immediately.
	if err := srv.deleteLocalSessionSearchIndex("claude", sessID); err != nil {
		t.Fatal(err)
	}
	res3, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r2_cache_hotpath_tok", Limit: 10})
	if err != nil {
		t.Fatalf("third query after invalidation: %v", err)
	}
	// Cache refreshed: sessID removed, direct-sql-bypass now visible -> 1 indexed, 0 hits.
	if res3.Total != 0 || res3.Coverage.IndexedSessions != 1 {
		t.Fatalf("expected immediate cache invalidation after write: total=%d indexed=%d", res3.Total, res3.Coverage.IndexedSessions)
	}
}
