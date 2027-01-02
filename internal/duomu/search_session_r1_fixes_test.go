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
	"testing"
	"time"
)

func newR1TestHub(t *testing.T) (*Server, *Super, *httptest.Server) {
	t.Helper()
	hubSrv, sp := newTestSessionSearchServer(t)
	// Clear after newTestSessionSearchServer (which sets CLAUDE_CONFIG_DIR) so
	// remote nodes discover transcripts under their own isolated nodeHome.
	t.Setenv("CODEX_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	hubSrv.herdr = newHerdr("", "hub-local", hubSrv.home)
	hubSrv.herdr.local.conn.dial = (&fakeHerdr{ws: map[string]string{}, panes: map[string]*fakePane{}}).dial
	hubSrv.auths = newAuth(sp.db, hubSrv.token)
	hubHTTP := httptest.NewServer(hubSrv.Routes())
	t.Cleanup(hubHTTP.Close)
	return hubSrv, sp, hubHTTP
}

func addR1TestMachine(hubSrv *Server, id, name, tok string) string {
	hubSrv.auths.devices[hashToken(tok)] = &Device{ID: id, Name: name, Kind: "machine"}
	return tok
}

// TestSearchR1P1_1_TieBreakNoDuplicatesAndDeepPaginationOver1000 verifies:
// (a) identical score/timestamp hits paginate with zero duplicates regardless of insertion order,
// (b) single-node queries paginate cleanly past 1,000 hits (1,100 -> all 1,100),
// (c) substring title/meta weighting is preserved in returned Score and cross-node merge order.
func TestSearchR1P1_1_TieBreakNoDuplicatesAndDeepPaginationOver1000(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	nodeTok := addR1TestMachine(hubSrv, "m-p11", "node-p11", "tok-p11")
	nodeHome := t.TempDir()
	baseTS := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).UnixMilli()

	_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-p11", "node-p11", nodeTok, nodeHome, func(ns *Server) {
		tx, err := ns.sessionSearchDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		// (a) Insert 3 tie-score, tie-timestamp docs at offsets 9, 2, 1 in that order.
		skTie := sessionKey("", "claude", "11111111-1111-1111-1111-000000000001")
		for _, off := range []int64{9, 2, 1} {
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope:      searchScopeSession,
				SessionKey: skTie,
				SessionRef: "#/h/" + lifecycleID(skTie),
				SourceType: "history",
				HistoryID:  lifecycleID(skTie),
				Kind:       "claude",
				Session:    "11111111-1111-1111-1111-000000000001",
				Title:      "Tie Session",
				Cwd:        "/proj/tie",
				At:         off,
				Role:       "user",
				Turn:       int(off),
			})
			doc := searchDoc{
				DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, skTie, off),
				Kind:      searchKindSessionTurn,
				Title:     "Tie Session",
				Body:      "exact_tie_pagination_token_r1",
				RouteJSON: string(rt),
				TS:        baseTS,
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: skTie, Kind: "claude", SessionID: "11111111-1111-1111-1111-000000000001",
			SourceType: "history", HistoryID: lifecycleID(skTie), Title: "Tie Session", Cwd: "/proj/tie",
			DocCount: 3, LastMsgAt: baseTS, UpdatedAt: baseTS,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}

		// (b) Insert 1,100 matching turns in one session.
		skDeep := sessionKey("", "claude", "11111111-1111-1111-1111-000000000002")
		for i := 1; i <= 1100; i++ {
			ts := baseTS + int64(i)*1000
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope:      searchScopeSession,
				SessionKey: skDeep,
				SessionRef: "#/h/" + lifecycleID(skDeep),
				SourceType: "history",
				HistoryID:  lifecycleID(skDeep),
				Kind:       "claude",
				Session:    "11111111-1111-1111-1111-000000000002",
				Title:      "Deep Session",
				Cwd:        "/proj/deep",
				At:         int64(i * 10),
				Role:       "user",
				Turn:       i,
			})
			doc := searchDoc{
				DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, skDeep, i*10),
				Kind:      searchKindSessionTurn,
				Title:     "Deep Session",
				Body:      fmt.Sprintf("deep_page_1100_marker turn_%04d", i),
				RouteJSON: string(rt),
				TS:        ts,
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: skDeep, Kind: "claude", SessionID: "11111111-1111-1111-1111-000000000002",
			SourceType: "history", HistoryID: lifecycleID(skDeep), Title: "Deep Session", Cwd: "/proj/deep",
			DocCount: 1100, LastMsgAt: baseTS + 1100*1000, UpdatedAt: baseTS + 1100*1000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}

		// (c) Substring ranking test: two docs matching an infix substring ("zxq99"),
		// one in title (higher weight) and one only in body (newer ts but lower weight).
		skSub := sessionKey("", "claude", "11111111-1111-1111-1111-000000000003")
		subDocs := []struct {
			off   int64
			title string
			body  string
			ts    int64
		}{
			{10, "prefixzxq99suffix", "body text alpha", baseTS},
			{20, "plain title", "body prefixzxq99suffix beta", baseTS + 5000},
		}
		for _, sd := range subDocs {
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope:      searchScopeSession,
				SessionKey: skSub,
				SessionRef: "#/h/" + lifecycleID(skSub),
				SourceType: "history",
				HistoryID:  lifecycleID(skSub),
				Kind:       "claude",
				Session:    "11111111-1111-1111-1111-000000000003",
				Title:      sd.title,
				Cwd:        "/proj/sub",
				At:         sd.off,
				Role:       "user",
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, skSub, sd.off),
				Kind:      searchKindSessionTurn,
				Title:     sd.title,
				Body:      sd.body,
				RouteJSON: string(rt),
				TS:        sd.ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: skSub, Kind: "claude", SessionID: "11111111-1111-1111-1111-000000000003",
			SourceType: "history", HistoryID: lifecycleID(skSub), Title: "Sub Session", Cwd: "/proj/sub",
			DocCount: 2, LastMsgAt: baseTS + 5000, UpdatedAt: baseTS + 5000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
	defer stopNode()
	waitMachineSearchReady(t, hubSrv, "m-p11")

	// (a) Paginate 3 tied hits with limit=1: must see 3 distinct offsets, 0 duplicates.
	seenTie := map[int64]bool{}
	cursor := ""
	for page := 0; page < 5; page++ {
		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "exact_tie_pagination_token_r1",
			Limit:  1,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("tie page %d: %v", page, err)
		}
		if res.Total != 3 || len(res.Results) != 1 {
			t.Fatalf("tie page %d unexpected: total=%d len=%d", page, res.Total, len(res.Results))
		}
		off := res.Results[0].Loc.At
		if seenTie[off] {
			t.Fatalf("tie page %d duplicated offset %d (seen=%v)", page, off, seenTie)
		}
		seenTie[off] = true
		if !res.HasMore {
			break
		}
		cursor = res.NextCursor
	}
	if len(seenTie) != 3 {
		t.Fatalf("expected 3 unique tied offsets, got %v", seenTie)
	}

	// (b) Paginate 1,100 hits with limit=100: must retrieve all 1,100 unique hits.
	seenDeep := map[string]bool{}
	cursor = ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("too many pages (%d), collected %d", pages, len(seenDeep))
		}
		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "deep_page_1100_marker",
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("deep page %d: %v", pages, err)
		}
		if res.Total != 1100 {
			t.Fatalf("deep page %d total=%d, want 1100", pages, res.Total)
		}
		for _, h := range res.Results {
			if seenDeep[h.DocID] {
				t.Fatalf("deep page %d duplicate doc %s", pages, h.DocID)
			}
			seenDeep[h.DocID] = true
		}
		if !res.HasMore {
			break
		}
		if res.NextCursor == "" {
			t.Fatalf("deep page %d has_more=true with empty next_cursor", pages)
		}
		cursor = res.NextCursor
	}
	if len(seenDeep) != 1100 {
		t.Fatalf("deep pagination returned %d unique hits, want 1100", len(seenDeep))
	}

	// (c) Substring title match must carry higher score than body-only match and paginate cleanly.
	subP1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zxq99", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if subP1.Total != 2 || len(subP1.Results) != 1 || subP1.Results[0].Loc.At != 10 {
		t.Fatalf("substring title match should rank first: total=%d res=%+v", subP1.Total, subP1.Results)
	}
	subP2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "zxq99", Limit: 1, Cursor: subP1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(subP2.Results) != 1 || subP2.Results[0].Loc.At != 20 || subP2.HasMore {
		t.Fatalf("substring page 2 unexpected: res=%+v hasMore=%v", subP2.Results, subP2.HasMore)
	}
	if subP1.Results[0].Score <= subP2.Results[0].Score {
		t.Fatalf("substring title score (%v) should exceed body-only score (%v)", subP1.Results[0].Score, subP2.Results[0].Score)
	}
}

// TestSearchR1P1_2_CrossNodeDuplicateSessionDedupAndCounts verifies that when
// two online nodes hold replicas of the same native session UUID (both full
// replicas and mutually diverging replicas), counts and paginated results are
// deduplicated while unique turns on either replica are preserved.
func TestSearchR1P1_2_CrossNodeDuplicateSessionDedupAndCounts(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-dup-a", "node-dup-a", "tok-dup-a")
	tokB := addR1TestMachine(hubSrv, "m-dup-b", "node-dup-b", "tok-dup-b")
	baseTS := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC).UnixMilli()
	sharedUUID := "22222222-2222-2222-2222-000000000099"
	sk := sessionKey("", "claude", sharedUUID)

	seedReplica := func(ns *Server, turns []int) {
		tx, err := ns.sessionSearchDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range turns {
			ts := baseTS + int64(i)*1000
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope:      searchScopeSession,
				SessionKey: sk,
				SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history",
				HistoryID:  lifecycleID(sk),
				Kind:       "claude",
				Session:    sharedUUID,
				Title:      "Replicated Claude Session",
				Cwd:        "/proj/shared",
				At:         int64(i * 100),
				Role:       "user",
				Turn:       i,
			})
			doc := searchDoc{
				DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, i*100),
				Kind:      searchKindSessionTurn,
				Title:     "Replicated Claude Session",
				Body:      fmt.Sprintf("replicadedup turn_%04d", i),
				RouteJSON: string(rt),
				TS:        ts,
			}.withHash()
			if err := upsertSearchDoc(tx, doc); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
			HistoryID: lifecycleID(sk), Title: "Replicated Claude Session", Cwd: "/proj/shared",
			DocCount: len(turns), LastMsgAt: baseTS + int64(turns[len(turns)-1])*1000, UpdatedAt: baseTS + int64(turns[len(turns)-1])*1000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// Node A has turns 1..1100; Node B has turns 1..1095 plus unique turns 1101..1105
	// (mutual divergence: A owns 1096..1100 uniquely, B owns 1101..1105 uniquely, 1..1095 shared).
	turnsA := make([]int, 1100)
	for i := range turnsA {
		turnsA[i] = i + 1
	}
	turnsB := make([]int, 0, 1100)
	for i := 1; i <= 1095; i++ {
		turnsB = append(turnsB, i)
	}
	for i := 1101; i <= 1105; i++ {
		turnsB = append(turnsB, i)
	}

	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-dup-a", "node-dup-a", tokA, t.TempDir(), func(ns *Server) {
		seedReplica(ns, turnsA)
	})
	defer stopA()
	_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-dup-b", "node-dup-b", tokB, t.TempDir(), func(ns *Server) {
		seedReplica(ns, turnsB)
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-dup-a")
	waitMachineSearchReady(t, hubSrv, "m-dup-b")

	seenLocs := map[int64]bool{}
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("too many pages (%d)", pages)
		}
		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "replicadedup",
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("page %d: %v", pages, err)
		}
		if c := res.Coverage; c.TimedOutMachines+c.FailedMachines+c.OfflineMachines != 0 {
			t.Fatalf("page %d: a node did not answer: %+v", pages, c)
		}
		if res.Total != 1105 {
			t.Fatalf("page %d total=%d, want 1105 (deduplicated union)", pages, res.Total)
		}
		if res.Coverage.MatchedSessions != 1 {
			t.Fatalf("page %d matched_sessions=%d, want 1", pages, res.Coverage.MatchedSessions)
		}
		if res.Coverage.IndexedSessions != 1 {
			t.Fatalf("page %d indexed_sessions=%d, want 1", pages, res.Coverage.IndexedSessions)
		}
		for _, h := range res.Results {
			if seenLocs[h.Loc.At] {
				t.Fatalf("page %d duplicated turn loc.at=%d across nodes", pages, h.Loc.At)
			}
			seenLocs[h.Loc.At] = true
		}
		if !res.HasMore {
			break
		}
		cursor = res.NextCursor
	}
	if len(seenLocs) != 1105 {
		t.Fatalf("collected %d unique turns, want 1105", len(seenLocs))
	}
	// Verify unique turns from both replicas were preserved.
	if !seenLocs[1098*100] || !seenLocs[1103*100] {
		t.Fatalf("missing unique turn from diverging replicas: has1098=%v has1103=%v", seenLocs[1098*100], seenLocs[1103*100])
	}
}

// TestSearchR1P1_3_ArchivedDiskBackfillResolvesLifecycleAndOpensTranscript verifies
// that a disk-backfilled archived Codex session on a remote node (never previously
// recorded in Hub's session_lifecycle) resolves cleanly via /api/session-lifecycle/{id}
// and opens its original transcript via /api/transcript without 404.
func TestSearchR1P1_3_ArchivedDiskBackfillResolvesLifecycleAndOpensTranscript(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	nodeTok := addR1TestMachine(hubSrv, "m-arch", "node-arch", "tok-arch")
	nodeHome := t.TempDir()
	codexID := "33333333-3333-4333-8333-000000000033"
	token := "archived_codex_jump_token_p13"

	_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-arch", "node-arch", nodeTok, nodeHome, func(ns *Server) {
		archDir := filepath.Join(nodeHome, ".codex", "archived_sessions")
		if err := os.MkdirAll(archDir, 0o700); err != nil {
			t.Fatal(err)
		}
		ts := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
		content := strings.Join([]string{
			fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":"/projects/codex-arch"}}`, ts, codexID),
			fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Open archived rollout %s"}]}}`, ts, token),
		}, "\n") + "\n"
		p := filepath.Join(archDir, "rollout-2026-08-15T09-00-00-"+codexID+".jsonl")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	defer stopNode()
	waitMachineSearchReady(t, hubSrv, "m-arch")

	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: token})
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("want 1 hit, got %d", len(res.Results))
	}
	hit := res.Results[0]
	if !hit.Archived || !strings.HasPrefix(hit.SessionRef, "#/h/s-") {
		t.Fatalf("expected archived=true and #/h/s-... ref, got %+v", hit)
	}
	hid := strings.TrimPrefix(hit.SessionRef, "#/h/")

	// 1. Browser resolves /api/session-lifecycle/{hid} -> must NOT 404.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/session-lifecycle/"+hid, nil)
	req.Header.Set("Authorization", "Bearer "+hubSrv.token)
	hubSrv.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/session-lifecycle/%s = %d body=%s, want 200", hid, w.Code, w.Body.String())
	}
	var lc sessionLifecycle
	if err := json.Unmarshal(w.Body.Bytes(), &lc); err != nil {
		t.Fatal(err)
	}
	if lc.Machine != "m-arch" || lc.Kind != "codex" || lc.Session != codexID || lc.NativeAt.IsZero() {
		t.Fatalf("unexpected lifecycle payload: %+v", lc)
	}

	// 2. Browser loads /api/transcript?kind=...&session=...&cwd=...&machine=... -> must return original turn!
	tw := httptest.NewRecorder()
	tq := fmt.Sprintf("/api/transcript?kind=%s&session=%s&cwd=%s&machine=%s", lc.Kind, lc.Session, lc.Cwd, lc.Machine)
	treq := httptest.NewRequest(http.MethodGet, tq, nil)
	treq.Header.Set("Authorization", "Bearer "+hubSrv.token)
	hubSrv.Routes().ServeHTTP(tw, treq)
	if tw.Code != http.StatusOK {
		t.Fatalf("GET %s = %d body=%s, want 200", tq, tw.Code, tw.Body.String())
	}
	if !strings.Contains(tw.Body.String(), token) {
		t.Fatalf("transcript body missing expected turn token %q: %s", token, tw.Body.String())
	}
}

// TestSearchR1P1_4_DeleteTombstoneSurvivesRestartAndSourceReconciliation verifies:
// (a) deleting a disk session persists a tombstone so restarting the node with the same
//     DB and raw disk file does NOT resurrect the deleted session,
// (b) deleting the raw file natively from disk and restarting with full backfill reconciles
//     and removes the stale index rows,
// (c) Hub deleteHistory persists an outbox entry when the node is offline and drains it on reconnect,
// (d) node delete endpoint returns 503 when local search DB is unavailable.
func TestSearchR1P1_4_DeleteTombstoneSurvivesRestartAndSourceReconciliation(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	nodeHome := t.TempDir()
	dbPath := filepath.Join(nodeHome, ".duomu", nodeSessionSearchDBFilename)
	projDir := filepath.Join(nodeHome, ".claude", "projects", "demo")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)

	sessDeleted := "44444444-4444-4444-8444-000000000001"
	sessVanished := "44444444-4444-4444-8444-000000000002"
	pDeleted := filepath.Join(projDir, sessDeleted+".jsonl")
	pVanished := filepath.Join(projDir, sessVanished+".jsonl")
	if err := os.WriteFile(pDeleted, []byte(fmt.Sprintf(`{"type":"user","cwd":"/proj/del","timestamp":%q,"message":{"content":"tombstone_delete_token_p14"}}`+"\n", ts)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pVanished, []byte(fmt.Sprintf(`{"type":"user","cwd":"/proj/van","timestamp":%q,"message":{"content":"native_vanished_file_token_p14"}}`+"\n", ts)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Instance 1: index both sessions, then delete sessDeleted via node handler.
	db1, err := openNodeSearchDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ns1 := &Server{node: true, home: nodeHome, sessionSearchDB: db1}
	ns1.runSessionSearchIndexPass(2*time.Second, false)

	for _, tok := range []string{"tombstone_delete_token_p14", "native_vanished_file_token_p14"} {
		r, err := ns1.SearchSessions(context.Background(), sessionSearchRequest{Query: tok})
		if err != nil || len(r.Results) != 1 {
			t.Fatalf("pre-delete search %q: err=%v len=%d", tok, err, len(r.Results))
		}
	}

	// Delete sessDeleted via node HTTP delete handler (raw file remains on disk!).
	delBody, _ := json.Marshal(nodeSessionSearchDeleteRequest{Kind: "claude", Session: sessDeleted})
	dw := httptest.NewRecorder()
	ns1.NodeRoutes().ServeHTTP(dw, httptest.NewRequest(http.MethodPost, nodeSessionSearchDeletePath, bytes.NewReader(delBody)))
	if dw.Code != http.StatusOK {
		t.Fatalf("node delete status=%d body=%s", dw.Code, dw.Body.String())
	}
	ns1.stopSessionSearchIndexer()
	_ = db1.Close()

	// Remove sessVanished raw file natively on disk.
	if err := os.Remove(pVanished); err != nil {
		t.Fatal(err)
	}

	// Instance 2 (restarted node reusing same DB): run full backfill.
	db2, err := openNodeSearchDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	ns2 := &Server{node: true, home: nodeHome, sessionSearchDB: db2}
	ns2.runSessionSearchIndexPass(2*time.Second, false)

	// (a) Deleted session MUST NOT resurrect even though pDeleted is still on disk.
	rDel, err := ns2.SearchSessions(context.Background(), sessionSearchRequest{Query: "tombstone_delete_token_p14"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rDel.Results) != 0 {
		t.Fatalf("deleted session resurrected after restart: %+v", rDel.Results)
	}

	// (b) Vanished file MUST be reconciled away from the index.
	rVan, err := ns2.SearchSessions(context.Background(), sessionSearchRequest{Query: "native_vanished_file_token_p14"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rVan.Results) != 0 {
		t.Fatalf("vanished file stayed in index after full backfill: %+v", rVan.Results)
	}

	// (c) Hub offline delete outbox: delete while node is offline -> queued in outbox -> drained on reconnect.
	hubSrv, sp, hubHTTP := newR1TestHub(t)
	tokOut := addR1TestMachine(hubSrv, "m-outbox", "node-outbox", "tok-outbox")
	outHome := t.TempDir()
	outSess := "44444444-4444-4444-8444-000000000009"
	outProj := filepath.Join(outHome, ".claude", "projects", "out")
	if err := os.MkdirAll(outProj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outProj, outSess+".jsonl"),
		[]byte(fmt.Sprintf(`{"type":"user","cwd":"/proj/out","timestamp":%q,"message":{"content":"offline_outbox_delete_token_p14"}}`+"\n", ts)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hub records deletion while node is offline.
	if err := hubSrv.recordAndDeleteSessionSearch(context.Background(), "m-outbox", "claude", outSess); err != nil {
		t.Fatal(err)
	}
	var outboxCnt int
	_ = sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_delete_outbox WHERE machine='m-outbox'`).Scan(&outboxCnt)
	if outboxCnt != 1 {
		t.Fatalf("expected 1 queued outbox deletion while node offline, got %d", outboxCnt)
	}

	// Now connect the node: Hub drains outbox automatically on reconnect!
	outNode, stopOut := startRealSearchNode(t, hubHTTP.URL, "m-outbox", "node-outbox", tokOut, outHome, nil)
	defer stopOut()
	waitMachineSearchReady(t, hubSrv, "m-outbox")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = sp.db.QueryRow(`SELECT COUNT(*) FROM search_session_delete_outbox WHERE machine='m-outbox'`).Scan(&outboxCnt)
		if outboxCnt == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if outboxCnt != 0 {
		t.Fatalf("outbox did not drain after node reconnected: remaining=%d", outboxCnt)
	}
	// Verify the node itself removed and tombstoned the session locally!
	nodeRes, err := outNode.SearchSessions(context.Background(), sessionSearchRequest{Query: "offline_outbox_delete_token_p14"})
	if err != nil || len(nodeRes.Results) != 0 {
		t.Fatalf("node still had deleted session after outbox drain: err=%v res=%+v", err, nodeRes.Results)
	}

	// (d) Broken node delete endpoint must return 503, not 200.
	brokenNode := &Server{node: true, home: t.TempDir(), sessionSearchInitErr: "disk full"}
	bw := httptest.NewRecorder()
	brokenNode.NodeRoutes().ServeHTTP(bw, httptest.NewRequest(http.MethodPost, nodeSessionSearchDeletePath, bytes.NewReader(delBody)))
	if bw.Code != http.StatusServiceUnavailable {
		t.Fatalf("broken node delete status=%d, want 503", bw.Code)
	}
}

// TestSearchR1P1_5_EmptyQueryBrowseOverFanout verifies that {"query":"","browse":true}
// returns paginated turns across online nodes while {"query":"","browse":false} stays metadata-only.
func TestSearchR1P1_5_EmptyQueryBrowseOverFanout(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	nodeTok := addR1TestMachine(hubSrv, "m-browse", "node-browse", "tok-browse")
	nodeHome := t.TempDir()
	_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-browse", "node-browse", nodeTok, nodeHome, func(ns *Server) {
		projDir := filepath.Join(nodeHome, ".claude", "projects", "browse")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
		t2 := time.Date(2026, 12, 12, 10, 5, 0, 0, time.UTC).Format(time.RFC3339)
		t3 := time.Date(2026, 12, 12, 10, 10, 0, 0, time.UTC).Format(time.RFC3339)
		lines := strings.Join([]string{
			fmt.Sprintf(`{"type":"user","cwd":"/proj/b","timestamp":%q,"message":{"content":"browse turn one"}}`, t1),
			fmt.Sprintf(`{"type":"user","cwd":"/proj/b","timestamp":%q,"message":{"content":"browse turn two"}}`, t2),
			fmt.Sprintf(`{"type":"user","cwd":"/proj/b","timestamp":%q,"message":{"content":"browse turn three"}}`, t3),
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(projDir, "55555555-5555-4555-8555-000000000001.jsonl"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	defer stopNode()
	waitMachineSearchReady(t, hubSrv, "m-browse")

	// 1. Metadata-only empty query (browse=false) returns sessions & coverage, 0 hits.
	metaRes, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "", Browse: false, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(metaRes.Results) != 0 || metaRes.Coverage.IndexedSessions != 1 {
		t.Fatalf("metadata-only empty query unexpected: len=%d indexed=%d", len(metaRes.Results), metaRes.Coverage.IndexedSessions)
	}

	// 2. Empty-query browse (browse=true) returns turns newest-first and paginates.
	p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "", Browse: true, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if p1.Total != 3 || len(p1.Results) != 2 || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("browse page 1 unexpected: total=%d len=%d hasMore=%v cursor=%q", p1.Total, len(p1.Results), p1.HasMore, p1.NextCursor)
	}
	if p1.Results[0].At < p1.Results[1].At {
		t.Fatalf("browse page 1 not newest-first: %d < %d", p1.Results[0].At, p1.Results[1].At)
	}
	p2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "", Browse: true, Limit: 2, Cursor: p1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Total != 3 || len(p2.Results) != 1 || p2.HasMore {
		t.Fatalf("browse page 2 unexpected: total=%d len=%d hasMore=%v", p2.Total, len(p2.Results), p2.HasMore)
	}
	if p2.Results[0].DocID == p1.Results[0].DocID || p2.Results[0].DocID == p1.Results[1].DocID {
		t.Fatalf("browse pagination duplicated doc: p1=%v p2=%v", p1.Results, p2.Results)
	}
}

// TestSearchR1P1_6_NodeIndexInitFailureReportsUnavailable verifies that a node
// with a missing/unopened search DB returns HTTP 503 (not HTTP 200 empty),
// does NOT advertise X-Duomu-Session-Search: 1 over tunnel, and Hub reports it
// in FailedMachines + MachineErrors instead of treating it as a healthy empty index.
func TestSearchR1P1_6_NodeIndexInitFailureReportsUnavailable(t *testing.T) {
	// (a) Direct node endpoint with nil DB must return 503, NOT 200.
	brokenHome := t.TempDir()
	brokenNode := &Server{
		node:                 true,
		home:                 brokenHome,
		herdr:                newHerdr(filepath.Join(brokenHome, "missing.sock"), "broken-mac", brokenHome),
		sessionSearchInitErr: "permission denied opening session_search.db",
	}
	body, _ := json.Marshal(nodeSessionSearchRequest{sessionSearchRequest: sessionSearchRequest{Query: "hello"}})
	w := httptest.NewRecorder()
	brokenNode.NodeRoutes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, nodeSessionSearchPath, bytes.NewReader(body)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("broken node search status=%d body=%s, want 503", w.Code, w.Body.String())
	}

	// (b) Real tunnel connect with nil sessionSearchDB + init error must NOT advertise
	// capability and must surface FailedMachines + MachineErrors on Hub.
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokBroken := addR1TestMachine(hubSrv, "m-broken", "broken-mac", "tok-broken")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	connected := make(chan struct{})
	done := make(chan error, 1)
	cfg := nodeConfig{Hub: hubHTTP.URL, ID: "m-broken", Name: "broken-mac", Token: tokBroken}
	go func() {
		done <- nodeSessionForServer(ctx, cfg, "broken-mac", brokenNode.home, os.Args[0], "", brokenNode, brokenNode.NodeRoutes(), func() {
			close(connected)
		})
	}()
	select {
	case <-connected:
	case err := <-done:
		t.Fatalf("broken node connect failed: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("broken node connect timeout")
	}
	defer func() {
		cancel()
		<-done
	}()
	// The node is told it is connected just before the hub lists it.
	waitFor(t, "the hub listing the node", func() bool {
		_, err := hubSrv.herdr.machine("m-broken")
		return err == nil
	})

	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "anything"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Coverage.FailedMachines != 1 || len(res.Coverage.FailedMachineNames) != 1 || res.Coverage.FailedMachineNames[0] != "broken-mac" {
		t.Fatalf("expected FailedMachines=1 for broken-mac, got coverage=%+v", res.Coverage)
	}
	if !strings.Contains(res.Coverage.MachineErrors["broken-mac"], "permission denied") {
		t.Fatalf("expected init error detail in MachineErrors, got %+v", res.Coverage.MachineErrors)
	}
}

// TestSearchR1P1_7_MixedVersionNoRemotePersistenceAndMigrationPurge verifies:
// (a) upgrading Hub purges pre-existing remote transcript bodies & FTS rows from herd.db,
// (b) legacy online nodes without local FTS5 are reported as unsupported and NEVER have
//     their transcript bodies tapped/written into Hub DB.
func TestSearchR1P1_7_MixedVersionNoRemotePersistenceAndMigrationPurge(t *testing.T) {
	// (a) Seed legacy remote transcript rows into a herd.db, then reopen via openDB.
	dbPath := filepath.Join(t.TempDir(), "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	nowMS := time.Now().UnixMilli()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	remoteKey := sessionKey("legacy-mac", "claude", "66666666-6666-4666-8666-000000000001")
	localKey := sessionKey("", "claude", "66666666-6666-4666-8666-000000000002")
	if err := upsertSearchDoc(tx, searchDoc{
		DocID:     searchSessionDocPrefix + remoteKey + ":10:0",
		Kind:      searchKindSessionTurn,
		Title:     "Legacy Remote",
		Body:      "legacy_remote_body_must_be_purged_p17",
		RouteJSON: fmt.Sprintf(`{"machine":"legacy-mac","session_key":%q,"kind":"claude","role":"user"}`, remoteKey),
		TS:        nowMS,
	}.withHash()); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: remoteKey, Machine: "legacy-mac", Kind: "claude", SessionID: "66666666-6666-4666-8666-000000000001",
		SourceType: "history", Title: "Legacy Remote", DocCount: 1, LastMsgAt: nowMS, UpdatedAt: nowMS,
	}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := upsertSearchDoc(tx, searchDoc{
		DocID:     searchSessionDocPrefix + localKey + ":10:0",
		Kind:      searchKindSessionTurn,
		Title:     "Hub Local",
		Body:      "hub_local_body_must_survive_p17",
		RouteJSON: fmt.Sprintf(`{"machine":"","session_key":%q,"kind":"claude","role":"user"}`, localKey),
		TS:        nowMS,
	}.withHash()); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
		SessionKey: localKey, Machine: "", Kind: "claude", SessionID: "66666666-6666-4666-8666-000000000002",
		SourceType: "history", Title: "Hub Local", DocCount: 1, LastMsgAt: nowMS, UpdatedAt: nowMS,
	}); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	// Reopen DB (simulating upgrade): remote rows must be purged, local rows preserved.
	dbReopen, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbReopen.Close()
	var remoteDocs, remoteStates, localDocs int
	_ = dbReopen.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') != ''`).Scan(&remoteDocs)
	_ = dbReopen.QueryRow(`SELECT COUNT(*) FROM search_session_state WHERE machine != ''`).Scan(&remoteStates)
	_ = dbReopen.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE kind='session_turn' AND COALESCE(json_extract(route_json,'$.machine'),'') = ''`).Scan(&localDocs)
	if remoteDocs != 0 || remoteStates != 0 {
		t.Fatalf("upgrade migration failed to purge remote copies: remoteDocs=%d remoteStates=%d", remoteDocs, remoteStates)
	}
	if localDocs != 1 {
		t.Fatalf("upgrade migration unexpectedly removed local docs: localDocs=%d", localDocs)
	}

	// (b) Legacy online node (sessionSearch=false) must be reported as unsupported
	// and proxied transcript/SSE must NEVER write remote bodies to Hub DB.
	hubSrv, sp := newTestSessionSearchServer(t)
	hubSrv.herdr = newHerdr("", "hub", hubSrv.home)
	hubSrv.herdr.attach(&Machine{
		ID:            "m-legacy",
		Name:          "legacy-box",
		Online:        true,
		sessionSearch: false,
	})
	pageJSON, _ := json.Marshal(transcriptPage{
		Generation: "g1",
		Messages:   []*Message{{Kind: "user", Text: "legacy_node_secret_body_p17", LoggedAt: nowMS, Location: &TranscriptLoc{At: 10}}},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/transcript?kind=claude&session=66666666-6666-4666-8666-000000000009", nil)
	hubSrv.indexRemoteTranscriptJSON(context.Background(), req, "m-legacy", pageJSON)
	sse := "event: patch\ndata: {\"generation\":\"g1\",\"base\":0,\"from\":0,\"msgs\":[{\"kind\":\"user\",\"text\":\"legacy_sse_secret_body_p17\"}]}\n\n"
	tap := hubSrv.tapRemoteChatSearchIndex(context.Background(), io.NopCloser(strings.NewReader(sse)), req, "m-legacy")
	_, _ = io.ReadAll(tap)
	_ = tap.Close()

	var leaked int
	_ = sp.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE body LIKE '%legacy_%_secret_body_p17%'`).Scan(&leaked)
	if leaked != 0 {
		t.Fatalf("legacy remote transcript leaked %d rows into Hub DB", leaked)
	}
	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "anything"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Coverage.UnsupportedMachines != 1 || len(res.Coverage.UnsupportedMachineNames) != 1 || res.Coverage.UnsupportedMachineNames[0] != "legacy-box" {
		t.Fatalf("expected UnsupportedMachines=1 for legacy-box, got coverage=%+v", res.Coverage)
	}
}

// TestDesktopCacheIsolatedAcrossHomesWithDirectTestSeeding reproduces the
// cross-test pollution flake seen in TestExternalSnapshotCachesResolvedProjectPath.
func TestDesktopCacheIsolatedAcrossHomesWithDirectTestSeeding(t *testing.T) {
	t.Cleanup(forgetDesktopRows)
	forgetDesktopRows()

	// Earlier test populates desktopCache via s1.desktopRows() with home=dir1.
	s1 := &Server{home: t.TempDir(), node: true}
	_, _ = s1.desktopRows()

	// Later test seeds desktopCache.at/rows directly without touching desktopCache.home.
	s2 := &Server{home: t.TempDir(), node: true}
	desktopCache.Lock()
	desktopCache.at, desktopCache.app = time.Now(), false
	desktopCache.rows = []desktopRow{{id: "seeded-row", kind: "claude", cwd: s2.home}}
	desktopCache.Unlock()

	rows, _ := s2.desktopRows()
	if len(rows) != 1 || rows[0].id != "seeded-row" {
		t.Fatalf("direct-seeded desktopCache was clobbered by prior home=%q: got %+v", s1.home, rows)
	}
}
