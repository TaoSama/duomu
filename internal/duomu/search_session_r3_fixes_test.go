package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchR3P1_1_LegacyAndV2IndexDedupUpgradeAndMixedTunnel verifies:
// (a) A pre-upgrade DB row lacking msg_ts / turn_fp deduplicates cleanly against
//     a newly indexed v2 row on another node (total=1, len=1, zero double count).
// (b) Running a normal index pass on an unchanged file upgrades legacy rows
//     in-place to v2 (populating msg_ts and turn_fp).
// (c) Mixed-version tunnel responses (simulated older R2 node binary) also
//     deduplicate cleanly against a v2 node without double counting.
func TestSearchR3P1_1_LegacyAndV2IndexDedupUpgradeAndMixedTunnel(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-r3-mig-a", "node-r3-mig-a", "tok-r3-mig-a")
	tokB := addR1TestMachine(hubSrv, "m-r3-mig-b", "node-r3-mig-b", "tok-r3-mig-b")

	sharedUUID := "aaaaaaaa-1111-4111-8111-000000000301"
	line := `{"type":"user","timestamp":"2026-06-05T12:00:00Z","message":{"role":"user","content":"r3_legacy_upgrade_dedup_tok identical turn"}}` + "\n"

	writeClaude := func(home string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r3mig")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, sharedUUID+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	homeA := t.TempDir()
	homeB := t.TempDir()
	writeClaude(homeA)
	writeClaude(homeB)

	var rewriteNodeBToR2 atomic.Bool
	nodeA, stopA := startRealSearchNode(t, hubHTTP.URL, "m-r3-mig-a", "node-r3-mig-a", tokA, homeA, nil)
	defer stopA()
	_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3-mig-b", "node-r3-mig-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !rewriteNodeBToR2.Load() || r.URL.Path != nodeSessionSearchPath {
				next.ServeHTTP(w, r)
				return
			}
			// Capture normal response and rewrite TurnKeys/HitTurnKeys to legacy R2 format
			// (kind|session|t:1|0||<msgTS>|<bodyFP> without "|v2|").
			rec := &bufferResponseWriter{header: http.Header{}}
			next.ServeHTTP(rec, r)
			for k, vals := range rec.header {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			var nr nodeSessionSearchResponse
			if rec.code == http.StatusOK && json.Unmarshal(rec.buf.Bytes(), &nr) == nil {
				toR2 := func(tk string) string {
					if idx := strings.Index(tk, "|v2|"); idx >= 0 {
						base := tk[:idx] // kind|session|pos|part|slot|bodyFP
						rest := tk[idx+4:]
						msgTS, _, _ := strings.Cut(rest, "|")
						parts := strings.Split(base, "|")
						if len(parts) == 6 && msgTS != "" && msgTS != "0" {
							return parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + parts[3] + "|" + parts[4] + "|" + msgTS + "|" + parts[5]
						}
						return base
					}
					return tk
				}
				for i, tk := range nr.TurnKeys {
					nr.TurnKeys[i] = toR2(tk)
				}
				for i, tk := range nr.HitTurnKeys {
					nr.HitTurnKeys[i] = toR2(tk)
				}
				b, _ := json.Marshal(nr)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(b)
				return
			}
			w.WriteHeader(rec.code)
			_, _ = w.Write(rec.buf.Bytes())
		})
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-r3-mig-a")
	waitMachineSearchReady(t, hubSrv, "m-r3-mig-b")

	// Searching a node also starts its background index pass, which rewrites the
	// legacy row under test. Every pass takes this lock, so Node A stays in the
	// pre-upgrade state until it is released below.
	indexerA := nodeA.getSessionIndexer()
	indexerA.mu.Lock()
	unlockIndexerA := sync.OnceFunc(indexerA.mu.Unlock)
	defer unlockIndexerA()

	// (a) Simulate pre-upgrade persisted DB row on Node A: strip msg_ts & turn_fp
	// from route_json and reset turn_id_ver = 0 (if column exists).
	var rawRoute string
	var docID string
	if err := nodeA.sessionSearchDB.QueryRow(`SELECT doc_id, route_json FROM search_docs WHERE kind='session_turn' LIMIT 1`).Scan(&docID, &rawRoute); err != nil {
		t.Fatalf("read nodeA doc: %v", err)
	}
	var rtMap map[string]any
	if err := json.Unmarshal([]byte(rawRoute), &rtMap); err != nil {
		t.Fatal(err)
	}
	delete(rtMap, "msg_ts")
	delete(rtMap, "turn_fp")
	legacyRoute, _ := json.Marshal(rtMap)
	if _, err := nodeA.sessionSearchDB.Exec(`UPDATE search_docs SET route_json = ?, hash = 'legacy-pre-v2-hash' WHERE doc_id = ?`, string(legacyRoute), docID); err != nil {
		t.Fatal(err)
	}
	// Reset turn_id_ver to 0 (legacy pre-upgrade state).
	if _, err := nodeA.sessionSearchDB.Exec(`UPDATE search_session_state SET turn_id_ver = 0`); err != nil {
		t.Fatal(err)
	}
	indexerA.invalidateStatsCache()

	// Search BEFORE Node A runs its upgrade pass: Hub must still deduplicate cleanly!
	resPre, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r3_legacy_upgrade_dedup_tok", Limit: 10})
	if err != nil {
		t.Fatalf("pre-upgrade SearchSessions: %v", err)
	}
	if resPre.Total != 1 || len(resPre.Results) != 1 || resPre.Coverage.MatchedSessions != 1 {
		t.Fatalf("legacy vs v2 must deduplicate to 1 hit: total=%d len=%d matched=%d results=%+v",
			resPre.Total, len(resPre.Results), resPre.Coverage.MatchedSessions, resPre.Results)
	}

	// (b) Running normal index pass on unchanged file must upgrade Node A's legacy row in-place.
	unlockIndexerA()
	nodeA.runSessionSearchIndexPass(2*time.Second, false)
	var upgradedRoute string
	if err := nodeA.sessionSearchDB.QueryRow(`SELECT route_json FROM search_docs WHERE doc_id = ?`, docID).Scan(&upgradedRoute); err != nil {
		t.Fatal(err)
	}
	var upMap map[string]any
	if err := json.Unmarshal([]byte(upgradedRoute), &upMap); err != nil {
		t.Fatal(err)
	}
	if upMap["msg_ts"] == nil || upMap["turn_fp"] == nil || fmt.Sprint(upMap["turn_fp"]) == "" {
		t.Fatalf("expected unchanged file index pass to upgrade legacy row with msg_ts and turn_fp, got route=%s", upgradedRoute)
	}

	resPost, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r3_legacy_upgrade_dedup_tok", Limit: 10})
	if err != nil {
		t.Fatalf("post-upgrade SearchSessions: %v", err)
	}
	if resPost.Total != 1 || len(resPost.Results) != 1 {
		t.Fatalf("post-upgrade search unexpected: total=%d len=%d", resPost.Total, len(resPost.Results))
	}

	// (c) Mixed-version tunnel: Node B responds in legacy R2 key format while Node A is v2.
	rewriteNodeBToR2.Store(true)
	defer rewriteNodeBToR2.Store(false)
	resMixed, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "r3_legacy_upgrade_dedup_tok", Limit: 10})
	if err != nil {
		t.Fatalf("mixed-version tunnel SearchSessions: %v", err)
	}
	if resMixed.Total != 1 || len(resMixed.Results) != 1 {
		t.Fatalf("mixed R2/v2 tunnel must deduplicate to 1 hit: total=%d len=%d", resMixed.Total, len(resMixed.Results))
	}
}

type bufferResponseWriter struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (w *bufferResponseWriter) Header() http.Header { return w.header }
func (w *bufferResponseWriter) WriteHeader(c int)   { w.code = c }
func (w *bufferResponseWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.buf.Write(p)
}

// TestSearchR3P1_2_Phase3TimeoutRecoveryCursorNeverSkipsHits reproduces R3 P1-2:
// Node A has 5 turns (#1..#5, lower local IDF). Node B has 3 higher-IDF
// duplicate turns (#1..#3) plus 2 unique higher-IDF turns (#6, #7) ONLY on B.
// On Page 1 (limit=2), Node B times out in Phase 3 refill (and also tested for
// Phase 1 timeout in a subtest), then recovers before Page 2. Continuing with
// Page 1's NextCursor MUST return every unique turn (#1..#7) exactly once,
// never skipping #6/#7 and never duplicating #1/#2.
func TestSearchR3P1_2_Phase3TimeoutRecoveryCursorNeverSkipsHits(t *testing.T) {
	origTimeout := nodeSessionSearchTimeout
	nodeSessionSearchTimeout = 350 * time.Millisecond
	t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-r3-rec-a", "node-r3-rec-a", "tok-r3-rec-a")
	tokB := addR1TestMachine(hubSrv, "m-r3-rec-b", "node-r3-rec-b", "tok-r3-rec-b")

	sharedUUID := "bbbbbbbb-2222-4222-8222-000000000302"
	sk := sessionKey("", "claude", sharedUUID)
	noiseUUID := "bbbbbbbb-2222-4222-8222-000000000399"
	noiseSK := sessionKey("", "claude", noiseUUID)
	baseTS := time.Now().Add(-2 * time.Hour).UnixMilli()

	seed := func(ns *Server, sourceType, paneID string, turns []int, noiseDocs int) {
		tx, err := ns.sessionSearchDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range turns {
			// Descending timestamps: #1 is newest among #1..#5; #6/#7 are slightly older than #3 on B
			// so they sit right behind the 3 suppressed duplicates in B's Phase 1 page of size 3!
			var ts int64
			switch id {
			case 1, 2, 3, 4, 5:
				ts = baseTS + int64(100-id)*1000
			case 6:
				ts = baseTS + 96*1000
			case 7:
				ts = baseTS + 95*1000
			}
			body := fmt.Sprintf("r3_recovery_tok item_num_%d", id)
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: canonicalSessionRef(sourceType, paneID, "", lifecycleID(sk)),
				SourceType: sourceType, PaneID: paneID, HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Recovery Session", Cwd: "/proj/rec", At: int64(id * 100), Role: "user", Turn: id,
				MsgTS: ts,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, id*100),
				Kind:  searchKindSessionTurn, Title: "Recovery Session",
				Body:      body,
				RouteJSON: string(rt), TS: ts,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: sourceType,
			PaneID: paneID, HistoryID: lifecycleID(sk), Title: "Recovery Session", Cwd: "/proj/rec",
			DocCount: len(turns), LastMsgAt: baseTS + 99*1000, UpdatedAt: baseTS + 99*1000,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		for i := 0; i < noiseDocs; i++ {
			rt, _ := json.Marshal(sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: noiseSK, SessionRef: "#/h/" + lifecycleID(noiseSK),
				SourceType: "history", HistoryID: lifecycleID(noiseSK), Kind: "claude", Session: noiseUUID,
				Title: "Noise", Cwd: "/proj/noise", At: int64(i * 100), Role: "user", Turn: i + 1,
			})
			if err := upsertSearchDoc(tx, searchDoc{
				DocID: fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, noiseSK, i*100),
				Kind:  searchKindSessionTurn, Title: "Noise",
				Body:      fmt.Sprintf("unrelated_bg_doc_%04d", i),
				RouteJSON: string(rt), TS: baseTS,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if noiseDocs > 0 {
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: noiseSK, Kind: "claude", SessionID: noiseUUID, SourceType: "history",
				HistoryID: lifecycleID(noiseSK), Title: "Noise", Cwd: "/proj/noise",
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

	var slowPhase3B atomic.Bool
	var slowPhase1B atomic.Bool
	var phase3Intercepted atomic.Int32

	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-r3-rec-a", "node-r3-rec-a", tokA, t.TempDir(), func(ns *Server) {
		seed(ns, "pane", "p-rec-a", []int{1, 2, 3, 4, 5}, 0)
	})
	defer stopA()
	_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3-rec-b", "node-r3-rec-b", tokB, t.TempDir(), func(ns *Server) {
		// Node B has 200 noise docs -> strictly higher BM25 IDF than Node A!
		// Its Phase 1 (limit=3) returns suppressed duplicates #1, #2, #3;
		// unique turns #6 and #7 sit right after #3 at higher score than A's hits.
		seed(ns, "history", "", []int{1, 2, 3, 6, 7}, 200)
	}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeSessionSearchPath && r.Body != nil {
				bodyBytes, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				var nr nodeSessionSearchRequest
				if json.Unmarshal(bodyBytes, &nr) == nil {
					if slowPhase1B.Load() && !nr.KeysOnly && nr.After == nil {
						select {
						case <-time.After(1 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					if slowPhase3B.Load() && !nr.KeysOnly && nr.After != nil {
						phase3Intercepted.Add(1)
						select {
						case <-time.After(1 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-r3-rec-a")
	waitMachineSearchReady(t, hubSrv, "m-r3-rec-b")

	runRecoveryWalk := func(t *testing.T, mode string) {
		t.Helper()
		seen := map[int]int{}
		if mode == "phase3" {
			slowPhase3B.Store(true)
		} else {
			slowPhase1B.Store(true)
		}
		page1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "r3_recovery_tok",
			Limit: 2,
		})
		slowPhase3B.Store(false)
		slowPhase1B.Store(false)
		if err != nil {
			t.Fatalf("%s page1: %v", mode, err)
		}
		if mode == "phase3" && phase3Intercepted.Load() == 0 {
			t.Fatalf("expected Phase 3 refill on Node B to be triggered")
		}
		if page1.Coverage.TimedOutMachines != 1 {
			t.Fatalf("%s page1 expected TimedOutMachines=1, got %+v", mode, page1.Coverage)
		}
		if !page1.HasMore || page1.NextCursor == "" {
			t.Fatalf("%s page1 expected HasMore=true and cursor, got hasMore=%v cursor=%q", mode, page1.HasMore, page1.NextCursor)
		}
		for _, h := range page1.Results {
			seen[h.Turn]++
		}

		// Node B is now healthy. Continue paging using Page 1's NextCursor!
		cursor := page1.NextCursor
		for page := 2; page <= 10; page++ {
			res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Query:  "r3_recovery_tok",
				Limit:  2,
				Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("%s page %d: %v", mode, page, err)
			}
			if res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
				t.Fatalf("%s page %d unexpected degradation after recovery: %+v", mode, page, res.Coverage)
			}
			for _, h := range res.Results {
				seen[h.Turn]++
				if seen[h.Turn] > 1 {
					t.Fatalf("%s page %d duplicated turn #%d (seen=%v)", mode, page, h.Turn, seen)
				}
			}
			if !res.HasMore {
				break
			}
			if res.NextCursor == "" || res.NextCursor == cursor {
				t.Fatalf("%s page %d stuck cursor=%q", mode, page, res.NextCursor)
			}
			cursor = res.NextCursor
		}

		for _, want := range []int{1, 2, 3, 4, 5, 6, 7} {
			if seen[want] != 1 {
				t.Fatalf("%s recovery walk missed or duplicated turn #%d: seen=%v", mode, want, seen)
			}
		}
	}

	t.Run("phase3_timeout_then_recover", func(t *testing.T) {
		runRecoveryWalk(t, "phase3")
	})
	t.Run("phase1_timeout_then_recover", func(t *testing.T) {
		runRecoveryWalk(t, "phase1")
	})
}

// TestSearchR3P1_3_LongMessageAndToolOutputMiddleDivergencePreserved verifies
// that two long messages / tool outputs (>8 KiB) sharing identical head and
// tail but differing ONLY in the middle (which clipSearchToolOutput elides
// from search_docs.body) keep distinct persistent full-content fingerprints
// and are NOT collapsed during cross-node deduplication.
func TestSearchR3P1_3_LongMessageAndToolOutputMiddleDivergencePreserved(t *testing.T) {
	head := "r3_long_div_common_tok HEAD " + strings.Repeat("H", 6200)
	tail := strings.Repeat("T", 2500) + " TAIL r3_long_div_common_tok"
	midA := strings.Repeat("A", 1800) + "_BRANCH_ALPHA_MID_" + strings.Repeat("A", 500)
	midB := strings.Repeat("B", 1800) + "_BRANCH_BETA__MID_" + strings.Repeat("B", 500)
	fullA := head + midA + tail
	fullB := head + midB + tail

	// (a) Direct buildSessionTurnDoc verification for both long user text and long tool_out.
	ts := time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC).UnixMilli()
	cand := sessionIndexCandidate{
		SessionKey: sessionKey("", "claude", "cccccccc-3333-4333-8333-000000000303"),
		Kind:       "claude",
		SessionID:  "cccccccc-3333-4333-8333-000000000303",
		SourceType: "history",
		HistoryID:  "h-long",
		Title:      "Long Msg",
		Cwd:        "/proj/long",
	}
	docToolA, _ := buildSessionTurnDoc(cand, "g1", walkedMessage{
		Msg:        &Message{Kind: "tool", Name: "Bash", Input: "run-check", ToolAt: ts},
		Loc:        TranscriptLoc{At: 200, Part: 0},
		Turn:       2,
		ToolOutput: fullA,
	}, 2, ts)
	docToolB, _ := buildSessionTurnDoc(cand, "g1", walkedMessage{
		Msg:        &Message{Kind: "tool", Name: "Bash", Input: "run-check", ToolAt: ts},
		Loc:        TranscriptLoc{At: 200, Part: 0},
		Turn:       2,
		ToolOutput: fullB,
	}, 2, ts)
	if docToolA.Body != docToolB.Body {
		t.Fatalf("expected clipped FTS bodies to be identical (reproducing truncation), got lenA=%d lenB=%d", len(docToolA.Body), len(docToolB.Body))
	}
	if len(docToolA.Body) > searchSessionTurnMaxBodyBytes+16 {
		t.Fatalf("FTS body exceeded size cap: len=%d", len(docToolA.Body))
	}
	var rtA, rtB map[string]any
	if err := json.Unmarshal([]byte(docToolA.RouteJSON), &rtA); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(docToolB.RouteJSON), &rtB); err != nil {
		t.Fatal(err)
	}
	fpA, _ := rtA["turn_fp"].(string)
	fpB, _ := rtB["turn_fp"].(string)
	if fpA == "" || fpB == "" || fpA == fpB {
		t.Fatalf("expected distinct non-empty turn_fp for middle-diverged long tool outputs, got A=%q B=%q", fpA, fpB)
	}

	// (b) End-to-end dual real yamux nodes with real Claude JSONL containing long tool outputs
	// sharing identical prefix/suffix and timestamp, differing only in the elided middle.
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-r3-long-a", "node-r3-long-a", "tok-r3-long-a")
	tokB := addR1TestMachine(hubSrv, "m-r3-long-b", "node-r3-long-b", "tok-r3-long-b")

	sharedUUID := "cccccccc-3333-4333-8333-000000000303"
	makeJSONL := func(out string) string {
		// Line 1: shared user turn; Line 2: tool_use; Line 3: tool_result with >10 KiB output.
		l1 := `{"type":"user","timestamp":"2026-06-10T08:00:00Z","message":{"role":"user","content":"run tool check"}}`
		l2 := `{"type":"assistant","timestamp":"2026-06-10T08:00:01Z","message":{"id":"msg_1","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"check"}}]}}`
		resObj := map[string]any{
			"type":      "user",
			"timestamp": "2026-06-10T08:00:02Z",
			"message": map[string]any{
				"role": "user",
				"content": []map[string]any{{
					"type":        "tool_result",
					"tool_use_id": "toolu_1",
					"content":     out,
				}},
			},
		}
		b3, _ := json.Marshal(resObj)
		return l1 + "\n" + l2 + "\n" + string(b3) + "\n"
	}

	writeFile := func(home, content string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r3long")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, sharedUUID+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	homeA := t.TempDir()
	homeB := t.TempDir()
	writeFile(homeA, makeJSONL(fullA))
	writeFile(homeB, makeJSONL(fullB))

	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-r3-long-a", "node-r3-long-a", tokA, homeA, nil)
	defer stopA()
	_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-r3-long-b", "node-r3-long-b", tokB, homeB, nil)
	defer stopB()
	waitMachineSearchReady(t, hubSrv, "m-r3-long-a")
	waitMachineSearchReady(t, hubSrv, "m-r3-long-b")

	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "r3_long_div_common_tok",
		Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchSessions long diverged tool output: %v", err)
	}
	if res.Total != 2 || len(res.Results) != 2 || res.Coverage.MatchedSessions != 1 {
		t.Fatalf("middle-diverged long tool outputs must both be preserved: total=%d len=%d matched=%d results=%+v",
			res.Total, len(res.Results), res.Coverage.MatchedSessions, res.Results)
	}
	machines := map[string]bool{}
	for _, h := range res.Results {
		machines[h.Machine] = true
	}
	if !machines["m-r3-long-a"] || !machines["m-r3-long-b"] {
		t.Fatalf("expected hits from both nodes, got machines=%v", machines)
	}
}
