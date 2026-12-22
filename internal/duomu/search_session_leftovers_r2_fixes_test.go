package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchLeftoversR2P1_1_MixedV2AndTimestampedLegacyCandidatesFlagUncertain
// reproduces leftovers R2 P1-1:
//   Node A holds a complete v2 key at t1.
//   Node B holds a timestamped legacy R2 key at t2 (t2 != t1).
//   Node C holds a timestamp-less, fingerprint-less legacy v1 key in the same
//   compat bucket.
//   Because C could correspond to A (v2@t1) or B (legacy@t2) or a third branch,
//   the Hub MUST count candidate groups across BOTH v2 and unmatched timestamped
//   legacy groups, keep all 3 candidates (total=3, len=3), and flag
//   coverage.count_uncertain=true.
func TestSearchLeftoversR2P1_1_MixedV2AndTimestampedLegacyCandidatesFlagUncertain(t *testing.T) {
	hubSrv, _, hubHTTP := newR1TestHub(t)
	tokA := addR1TestMachine(hubSrv, "m-r2p11-a", "node-r2p11-a", "tok-r2p11-a")
	tokB := addR1TestMachine(hubSrv, "m-r2p11-b", "node-r2p11-b", "tok-r2p11-b")
	tokC := addR1TestMachine(hubSrv, "m-r2p11-c", "node-r2p11-c", "tok-r2p11-c")

	uuid := "aaaa7777-1111-4111-8111-000000000101"
	head := "leftovers_r2p11_tok HEAD " + strings.Repeat("H", 6200)
	tail := strings.Repeat("T", 2500) + " TAIL leftovers_r2p11_tok"
	fullA := head + strings.Repeat("A", 1800) + "_MID_A_" + strings.Repeat("A", 500) + tail
	fullB := head + strings.Repeat("B", 1800) + "_MID_B_" + strings.Repeat("B", 500) + tail
	fullC := head + strings.Repeat("C", 1800) + "_MID_C_" + strings.Repeat("C", 500) + tail

	writeSingleTurn := func(home, ts, body string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r2p11")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		obj := map[string]any{
			"type":      "user",
			"timestamp": ts,
			"message": map[string]any{
				"role":    "user",
				"content": body,
			},
		}
		b, _ := json.Marshal(obj)
		if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	homeA, homeB, homeC := t.TempDir(), t.TempDir(), t.TempDir()
	writeSingleTurn(homeA, "2026-06-15T10:00:00Z", fullA)
	writeSingleTurn(homeB, "2026-06-15T10:05:00Z", fullB)
	writeSingleTurn(homeC, "2026-06-15T10:00:00Z", fullC)

	_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-r2p11-a", "node-r2p11-a", tokA, homeA, nil)
	defer stopA()
	// Node B emits legacy R2 turn keys (has msg_ts=t2, lacks turn_fp).
	_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p11-b", "node-r2p11-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != nodeSessionSearchPath {
				next.ServeHTTP(w, r)
				return
			}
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
						base := tk[:idx]
						msgTS, _, _ := strings.Cut(tk[idx+4:], "|")
						parts := strings.Split(base, "|")
						if len(parts) == 6 && msgTS != "" && msgTS != "0" {
							return parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + parts[3] + "|" + parts[4] + "|" + msgTS + "|" + parts[5]
						}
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
	nodeC, stopC := startRealSearchNode(t, hubHTTP.URL, "m-r2p11-c", "node-r2p11-c", tokC, homeC, nil)
	defer stopC()
	waitMachineSearchReady(t, hubSrv, "m-r2p11-a")
	waitMachineSearchReady(t, hubSrv, "m-r2p11-b")
	waitMachineSearchReady(t, hubSrv, "m-r2p11-c")

	// Downgrade Node C's doc to timestamp-less, fingerprint-less legacy v1.
	var docID, rawRoute string
	if err := nodeC.sessionSearchDB.QueryRow(`SELECT doc_id, route_json FROM search_docs WHERE kind='session_turn' LIMIT 1`).Scan(&docID, &rawRoute); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(rawRoute), &m)
	delete(m, "msg_ts")
	delete(m, "turn_fp")
	b, _ := json.Marshal(m)
	if _, err := nodeC.sessionSearchDB.Exec(`UPDATE search_docs SET route_json=?, hash='legacy-v1-r2p11' WHERE doc_id=?`, string(b), docID); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeC.sessionSearchDB.Exec(`UPDATE search_session_state SET turn_id_ver=0`); err != nil {
		t.Fatal(err)
	}
	idxC := nodeC.getSessionIndexer()
	idxC.refreshMu.Lock()
	idxC.refreshLastAt = time.Now().Add(time.Minute)
	idxC.refreshMu.Unlock()
	idxC.invalidateStatsCache()

	res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "leftovers_r2p11_tok",
		Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
		t.Fatalf("unexpected node failures: %+v", res.Coverage)
	}
	if res.Total != 3 || len(res.Results) != 3 || !res.Coverage.CountUncertain {
		t.Fatalf("mixed v2(t1) + legacyTS(t2) + legacyNoTS must preserve all 3 and flag count_uncertain=true: total=%d len=%d uncertain=%v",
			res.Total, len(res.Results), res.Coverage.CountUncertain)
	}
}

// TestSearchLeftoversR2P1_2_AlternatingTimeoutsLegacyAndV2NeverDuplicates
// reproduces leftovers R2 P1-2:
//   Node A holds ONLY legacy v1 turn 1.
//   Node B holds v2 turn 1 + unique v2 turn 2.
//   Node C holds v2 turn 1 + unique v2 turn 3.
//   Page 1: B & C time out -> returns [1] + recovery cursor.
//   Page 2: B recovers, A & C time out -> MUST return ONLY [2] (never [1, 2]!).
//   Replay Page 2 with same cursor -> deterministic [2] + identical cursor.
//   Page 3: A, B, C all healthy -> returns ONLY [3] and terminates cleanly.
func TestSearchLeftoversR2P1_2_AlternatingTimeoutsLegacyAndV2NeverDuplicates(t *testing.T) {
	origTimeout := nodeSessionSearchTimeout
	nodeSessionSearchTimeout = 300 * time.Millisecond
	t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

	t.Run("legacy_first_then_v2_alternating_timeouts", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-r2p12-a", "node-r2p12-a", "tok-r2p12-a")
		tokB := addR1TestMachine(hubSrv, "m-r2p12-b", "node-r2p12-b", "tok-r2p12-b")
		tokC := addR1TestMachine(hubSrv, "m-r2p12-c", "node-r2p12-c", "tok-r2p12-c")

		sharedUUID := "bbbb7777-2222-4222-8222-000000000201"
		sk := sessionKey("", "claude", sharedUUID)
		baseTS := time.Now().Add(-1 * time.Hour).UnixMilli()

		seed := func(ns *Server, turns []int, legacy bool) {
			tx, err := ns.sessionSearchDB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range turns {
				ts := baseTS + int64(100-id)*1000
				body := fmt.Sprintf("leftovers_r2p12_tok shared_or_unique_turn_%d", id)
				rtObj := sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
					SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
					Title: "Alternating Session", Cwd: "/proj/r2p12", At: int64(id * 100), Role: "user", Turn: id,
				}
				if !legacy {
					rtObj.MsgTS = ts
					rtObj.TurnFP = turnContentFingerprint("user", "", "", body)
				}
				rt, _ := json.Marshal(rtObj)
				if err := upsertSearchDoc(tx, searchDoc{
					DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, id*100),
					Kind:      searchKindSessionTurn,
					Title:     "Alternating Session",
					Body:      body,
					RouteJSON: string(rt),
					TS:        ts,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			ver := searchSessionTurnIDVersion
			if legacy {
				ver = searchSessionTurnIDLegacy
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
				HistoryID: lifecycleID(sk), Title: "Alternating Session", Cwd: "/proj/r2p12",
				DocCount: len(turns), LastMsgAt: baseTS + 99*1000, UpdatedAt: baseTS + 99*1000,
				TurnIDVer: ver,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}

		var slowA, slowB, slowC atomic.Bool
		delayMW := func(flag *atomic.Bool) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if flag.Load() && r.URL.Path == nodeSessionSearchPath {
						select {
						case <-time.After(1 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					next.ServeHTTP(w, r)
				})
			}
		}

		_, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12-a", "node-r2p12-a", tokA, t.TempDir(), func(ns *Server) {
			seed(ns, []int{1}, true)
		}, delayMW(&slowA))
		defer stopA()
		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12-b", "node-r2p12-b", tokB, t.TempDir(), func(ns *Server) {
			seed(ns, []int{1, 2}, false)
		}, delayMW(&slowB))
		defer stopB()
		_, stopC := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12-c", "node-r2p12-c", tokC, t.TempDir(), func(ns *Server) {
			seed(ns, []int{1, 3}, false)
		}, delayMW(&slowC))
		defer stopC()
		waitMachineSearchReady(t, hubSrv, "m-r2p12-a")
		waitMachineSearchReady(t, hubSrv, "m-r2p12-b")
		waitMachineSearchReady(t, hubSrv, "m-r2p12-c")

		// Page 1: B & C time out -> A returns legacy [1] + recovery cursor.
		slowA.Store(false)
		slowB.Store(true)
		slowC.Store(true)
		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_r2p12_tok", Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(p1.Results) != 1 || p1.Results[0].Turn != 1 || p1.Coverage.TimedOutMachines != 2 || p1.NextCursor == "" {
			t.Fatalf("page1 unexpected: results=%+v cov=%+v cursor=%q", p1.Results, p1.Coverage, p1.NextCursor)
		}

		// Page 2: B recovers while A & C time out -> MUST return ONLY [2], NEVER [1, 2]!
		slowA.Store(true)
		slowB.Store(false)
		slowC.Store(true)
		p2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_r2p12_tok",
			Limit:  2,
			Cursor: p1.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(p2.Results) != 1 || p2.Results[0].Turn != 2 || p2.NextCursor == "" {
			t.Fatalf("page2 must suppress cross-version duplicate turn 1 and return only [2]: results=%+v cov=%+v cursor=%q",
				p2.Results, p2.Coverage, p2.NextCursor)
		}

		// Replay Page 2 with the exact same cursor under the same node state: idempotent!
		p2Replay, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_r2p12_tok",
			Limit:  2,
			Cursor: p1.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(p2Replay.Results) != 1 || p2Replay.Results[0].Turn != 2 || p2Replay.NextCursor != p2.NextCursor {
			t.Fatalf("page2 replay not idempotent: got len=%d cursor=%q want cursor=%q", len(p2Replay.Results), p2Replay.NextCursor, p2.NextCursor)
		}

		// Page 3: All 3 recover -> returns ONLY [3] and terminates cleanly!
		slowA.Store(false)
		slowB.Store(false)
		slowC.Store(false)
		p3, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_r2p12_tok",
			Limit:  2,
			Cursor: p2.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(p3.Results) != 1 || p3.Results[0].Turn != 3 || p3.HasMore || p3.NextCursor != "" || p3.Coverage.TimedOutMachines != 0 {
			t.Fatalf("page3 unexpected: results=%+v hasMore=%v cursor=%q cov=%+v",
				p3.Results, p3.HasMore, p3.NextCursor, p3.Coverage)
		}
	})

	t.Run("legacy_emitted_then_two_diverged_v2_recover_keeps_both_and_flags_uncertain", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-r2p12amb-a", "node-r2p12amb-a", "tok-r2p12amb-a")
		tokB := addR1TestMachine(hubSrv, "m-r2p12amb-b", "node-r2p12amb-b", "tok-r2p12amb-b")
		tokC := addR1TestMachine(hubSrv, "m-r2p12amb-c", "node-r2p12amb-c", "tok-r2p12amb-c")

		sharedUUID := "bbbb7777-2222-4222-8222-000000000202"
		sk := sessionKey("", "claude", sharedUUID)
		baseTS := time.Now().Add(-1 * time.Hour).UnixMilli()
		clippedBody := "leftovers_r2p12amb_tok identical clipped body"

		seedOne := func(ns *Server, turnFP string, msgTS int64) {
			tx, err := ns.sessionSearchDB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			rtObj := sessionSearchRoute{
				Scope: searchScopeSession, SessionKey: sk, SessionRef: "#/h/" + lifecycleID(sk),
				SourceType: "history", HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
				Title: "Ambiguous Recovery", Cwd: "/proj/r2p12amb", At: 100, Role: "user", Turn: 1,
				MsgTS: msgTS, TurnFP: turnFP,
			}
			rt, _ := json.Marshal(rtObj)
			if err := upsertSearchDoc(tx, searchDoc{
				DocID:     fmt.Sprintf("%s%s:100:0", searchSessionDocPrefix, sk),
				Kind:      searchKindSessionTurn,
				Title:     "Ambiguous Recovery",
				Body:      clippedBody,
				RouteJSON: string(rt),
				TS:        baseTS,
			}.withHash()); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: "history",
				HistoryID: lifecycleID(sk), Title: "Ambiguous Recovery", Cwd: "/proj/r2p12amb",
				DocCount: 1, LastMsgAt: baseTS, UpdatedAt: baseTS,
				TurnIDVer: searchSessionTurnIDVersion,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}

		var failFastA, slowB, slowC atomic.Bool
		delayMW := func(flag *atomic.Bool) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if flag.Load() && r.URL.Path == nodeSessionSearchPath {
						select {
						case <-time.After(1 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
					next.ServeHTTP(w, r)
				})
			}
		}

		_, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12amb-a", "node-r2p12amb-a", tokA, t.TempDir(), func(ns *Server) {
			seedOne(ns, "", 0) // legacy v1
		}, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if failFastA.Load() && r.URL.Path == nodeSessionSearchPath {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"node A temporarily unavailable"}`))
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopA()
		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12amb-b", "node-r2p12amb-b", tokB, t.TempDir(), func(ns *Server) {
			seedOne(ns, "11111111111111111111111111111111", baseTS) // v2 branch B
		}, delayMW(&slowB))
		defer stopB()
		_, stopC := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r2p12amb-c", "node-r2p12amb-c", tokC, t.TempDir(), func(ns *Server) {
			seedOne(ns, "22222222222222222222222222222222", baseTS) // v2 branch C
		}, delayMW(&slowC))
		defer stopC()
		waitMachineSearchReady(t, hubSrv, "m-r2p12amb-a")
		waitMachineSearchReady(t, hubSrv, "m-r2p12amb-b")
		waitMachineSearchReady(t, hubSrv, "m-r2p12amb-c")

		// Page 1: B & C time out -> A emits legacy v1.
		failFastA.Store(false)
		slowB.Store(true)
		slowC.Store(true)
		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_r2p12amb_tok", Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(p1.Results) != 1 || p1.NextCursor == "" {
			t.Fatalf("page1 unexpected: len=%d cursor=%q", len(p1.Results), p1.NextCursor)
		}

		// Page 2: A fails fast (HTTP 503) while B and C BOTH recover cleanly with 2 distinct v2 branches.
		// Because Page 1's legacy v1 could belong to either B or C, Hub MUST NOT suppress
		// both v2 branches; it keeps both candidates and flags count_uncertain=true while
		// B and C have zero timeouts/failures!
		failFastA.Store(true)
		slowB.Store(false)
		slowC.Store(false)
		p2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_r2p12amb_tok",
			Limit:  5,
			Cursor: p1.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(p2.Results) != 2 || !p2.Coverage.CountUncertain || p2.Coverage.TimedOutMachines != 0 {
			t.Fatalf("ambiguous cross-page legacy->2x v2 must preserve both v2 candidates and flag count_uncertain=true (with healthy B/C): len=%d uncertain=%v cov=%+v",
				len(p2.Results), p2.Coverage.CountUncertain, p2.Coverage)
		}
	})
}

// TestSearchLeftoversR2P2_1_ZeroBaselineDocCountRecoversWithNewInsert reproduces
// leftovers R2 P2-1:
//   Existing index holds 239 docs with state doc_count=0 (missing baseline) and
//   turn_id_ver=0. Appending the 240th line and running an in-place upgrade must
//   recover the true doc_count=240 (NOT 1!) before switching to incremental updates.
func TestSearchLeftoversR2P2_1_ZeroBaselineDocCountRecoversWithNewInsert(t *testing.T) {
	dir := t.TempDir()
	uuid := "cccc7777-3333-4333-8333-000000000301"
	jsonlPath := filepath.Join(dir, uuid+".jsonl")
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	writeLines := func(n int) {
		var sb strings.Builder
		for i := 1; i <= n; i++ {
			ts := baseTime.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
			fmt.Fprintf(&sb, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"leftovers_r2p21_tok line_%03d"}}`+"\n", ts, i)
		}
		if err := os.WriteFile(jsonlPath, []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeLines(239)
	sk := sessionKey("", "claude", uuid)
	cand := sessionIndexCandidate{
		SessionKey: sk, Kind: "claude", SessionID: uuid, SourceType: "history",
		HistoryID: lifecycleID(sk), Title: "Zero Baseline 240", Cwd: "/proj/r2p21",
		Path: jsonlPath, Format: "claude", Ordinary: true,
	}

	db, err := openNodeSearchDB(filepath.Join(t.TempDir(), "r2p21.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	idx := &sessionSearchIndexer{}
	if _, err := idx.indexSessionCandidate(context.Background(), db, cand, 0, false); err != nil {
		t.Fatal(err)
	}

	// Simulate missing baseline (doc_count=0) + in-progress upgrade at line 239
	// (or single-batch <100 lines) where the very first flushed batch inserts a
	// new row, so checking nextCount==0 AFTER adding insertedInBatch would skip
	// the baseline recount and record doc_count=1 instead of 240!
	if _, err := db.Exec(`UPDATE search_session_state SET doc_count=0, turn_id_ver=? WHERE session_key=?`, searchSessionTurnIDInProgress, sk); err != nil {
		t.Fatal(err)
	}
	// Append line 240 so the resumed upgrade batch has 1 new insert while 239 existing rows remain preserved.
	writeLines(240)

	if _, err := idx.indexSessionCandidate(context.Background(), db, cand, 0, false); err != nil {
		t.Fatalf("upgrade with zero baseline failed: %v", err)
	}

	st, ok, err := loadSessionSearchState(db, sk)
	if err != nil || !ok {
		t.Fatalf("load state: ok=%v err=%v", ok, err)
	}
	if st.TurnIDVer != searchSessionTurnIDVersion || st.DocCount != 240 {
		t.Fatalf("expected turn_id_ver=%d doc_count=240, got ver=%d doc_count=%d",
			searchSessionTurnIDVersion, st.TurnIDVer, st.DocCount)
	}
	var ftsCnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'leftovers_r2p21_tok'`).Scan(&ftsCnt); err != nil {
		t.Fatal(err)
	}
	if ftsCnt != 240 {
		t.Fatalf("expected 240 FTS matches, got %d", ftsCnt)
	}
}
