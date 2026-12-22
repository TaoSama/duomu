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
	"sync/atomic"
	"testing"
	"time"
)

// TestSearchLeftoversP1_1_PerTurnCompatPreservesUpgradedDivergenceAndFlagsAmbiguity
// reproduces and verifies fixes for leftovers R1 P1-1:
//   (a) One legacy v1 prefix turn must NOT downgrade the entire session to compat
//       keys; two upgraded v2 long-message divergences on the same session must
//       remain distinct (total=3, len=3, count_uncertain=false).
//   (b) When a legacy v1 turn lacks msg_ts/turn_fp and matches 2+ distinct v2
//       turns in the same compat bucket, all candidates are preserved and
//       coverage.count_uncertain is set to true.
//   (c) When a legacy R2 turn carries msg_ts that uniquely matches 1 of 2 v2
//       turns, timestamp disambiguation deduplicates 1-to-1 with exact counts.
func TestSearchLeftoversP1_1_PerTurnCompatPreservesUpgradedDivergenceAndFlagsAmbiguity(t *testing.T) {
	head := "leftovers_p11_common_tok HEAD " + strings.Repeat("H", 6200)
	tail := strings.Repeat("T", 2500) + " TAIL leftovers_p11_common_tok"
	midA := strings.Repeat("A", 1800) + "_BRANCH_ALPHA_MID_" + strings.Repeat("A", 500)
	midB := strings.Repeat("B", 1800) + "_BRANCH_BETA__MID_" + strings.Repeat("B", 500)
	fullA := head + midA + tail
	fullB := head + midB + tail

	makeJSONL := func(ts2, longBody string) string {
		l1 := `{"type":"user","timestamp":"2026-06-12T08:00:00Z","message":{"role":"user","content":"leftovers_p11_common_tok shared prefix turn"}}`
		l2Obj := map[string]any{
			"type":      "user",
			"timestamp": ts2,
			"message": map[string]any{
				"role":    "user",
				"content": longBody,
			},
		}
		b2, _ := json.Marshal(l2Obj)
		return l1 + "\n" + string(b2) + "\n"
	}

	writeClaude := func(home, uuid, content string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-leftovers-p11")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	downgradeDocToLegacy := func(t *testing.T, ns *Server, turn int) {
		t.Helper()
		rows, err := ns.sessionSearchDB.Query(`SELECT doc_id, route_json FROM search_docs WHERE kind='session_turn'`)
		if err != nil {
			t.Fatal(err)
		}
		var targetDocID, targetRoute string
		for rows.Next() {
			var docID, rawRoute string
			if err := rows.Scan(&docID, &rawRoute); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			var rt sessionSearchRoute
			if json.Unmarshal([]byte(rawRoute), &rt) == nil && rt.Turn == turn {
				targetDocID = docID
				targetRoute = rawRoute
				break
			}
		}
		rows.Close()
		if targetDocID == "" {
			t.Fatalf("turn %d doc not found", turn)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(targetRoute), &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "msg_ts")
		delete(m, "turn_fp")
		b, _ := json.Marshal(m)
		if _, err := ns.sessionSearchDB.Exec(`UPDATE search_docs SET route_json=?, hash='legacy-pre-v2-hash' WHERE doc_id=?`, string(b), targetDocID); err != nil {
			t.Fatal(err)
		}
		if _, err := ns.sessionSearchDB.Exec(`UPDATE search_session_state SET turn_id_ver=0`); err != nil {
			t.Fatal(err)
		}
		idx := ns.getSessionIndexer()
		// Hold background quick-refresh cooldown during pre-upgrade assertion so
		// async refresh doesn't silently upgrade the fixture mid-query.
		idx.refreshMu.Lock()
		idx.refreshLastAt = time.Now().Add(time.Minute)
		idx.refreshMu.Unlock()
		idx.invalidateStatsCache()
	}

	t.Run("legacy_prefix_preserves_v2_divergences", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p11-a", "node-p11-a", "tok-p11-a")
		tokB := addR1TestMachine(hubSrv, "m-p11-b", "node-p11-b", "tok-p11-b")
		uuid := "dddd1111-1111-4111-8111-000000000101"

		homeA := t.TempDir()
		homeB := t.TempDir()
		writeClaude(homeA, uuid, makeJSONL("2026-06-12T08:01:00Z", fullA))
		writeClaude(homeB, uuid, makeJSONL("2026-06-12T08:01:00Z", fullB))

		nodeA, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p11-a", "node-p11-a", tokA, homeA, nil)
		defer stopA()
		_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-p11-b", "node-p11-b", tokB, homeB, nil)
		defer stopB()
		waitMachineSearchReady(t, hubSrv, "m-p11-a")
		waitMachineSearchReady(t, hubSrv, "m-p11-b")

		// Baseline all-v2: 1 shared prefix + 2 diverged v2 turns = 3.
		baseRes, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_p11_common_tok", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if baseRes.Total != 3 || len(baseRes.Results) != 3 {
			t.Fatalf("baseline all-v2 unexpected: total=%d len=%d", baseRes.Total, len(baseRes.Results))
		}

		// Downgrade ONLY Node A's shared prefix turn (turn 1) to legacy v1 format.
		downgradeDocToLegacy(t, nodeA, 1)

		mixedRes, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_p11_common_tok", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if mixedRes.Total != 3 || len(mixedRes.Results) != 3 || mixedRes.Coverage.CountUncertain {
			t.Fatalf("legacy prefix must NOT merge distinct v2 divergences: total=%d len=%d uncertain=%v cov=%+v",
				mixedRes.Total, len(mixedRes.Results), mixedRes.Coverage.CountUncertain, mixedRes.Coverage)
		}
		if mixedRes.Coverage.TimedOutMachines != 0 || mixedRes.Coverage.FailedMachines != 0 {
			t.Fatalf("unexpected node failures: %+v", mixedRes.Coverage)
		}
	})

	t.Run("ambiguous_legacy_turn_preserves_candidates_and_flags_uncertain", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p11-amb-a", "node-p11-amb-a", "tok-p11-amb-a")
		tokB := addR1TestMachine(hubSrv, "m-p11-amb-b", "node-p11-amb-b", "tok-p11-amb-b")
		tokC := addR1TestMachine(hubSrv, "m-p11-amb-c", "node-p11-amb-c", "tok-p11-amb-c")
		uuid := "dddd1111-1111-4111-8111-000000000102"

		homeA, homeB, homeC := t.TempDir(), t.TempDir(), t.TempDir()
		writeClaude(homeA, uuid, makeJSONL("2026-06-12T08:01:00Z", fullA))
		writeClaude(homeB, uuid, makeJSONL("2026-06-12T08:01:00Z", fullB))
		writeClaude(homeC, uuid, makeJSONL("2026-06-12T08:01:00Z", fullA))

		_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p11-amb-a", "node-p11-amb-a", tokA, homeA, nil)
		defer stopA()
		_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-p11-amb-b", "node-p11-amb-b", tokB, homeB, nil)
		defer stopB()
		nodeC, stopC := startRealSearchNode(t, hubHTTP.URL, "m-p11-amb-c", "node-p11-amb-c", tokC, homeC, nil)
		defer stopC()
		waitMachineSearchReady(t, hubSrv, "m-p11-amb-a")
		waitMachineSearchReady(t, hubSrv, "m-p11-amb-b")
		waitMachineSearchReady(t, hubSrv, "m-p11-amb-c")

		// Turn 2 on Node C loses msg_ts and turn_fp -> matches BOTH A's v2(fullA) and B's v2(fullB).
		downgradeDocToLegacy(t, nodeC, 2)

		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_p11_common_tok", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		// 1 shared prefix + 2 distinct v2 divergences (A, B) + 1 ambiguous legacy candidate (C) = 4.
		if res.Total != 4 || len(res.Results) != 4 || !res.Coverage.CountUncertain {
			t.Fatalf("ambiguous legacy turn must keep all candidates and flag count_uncertain=true: total=%d len=%d uncertain=%v",
				res.Total, len(res.Results), res.Coverage.CountUncertain)
		}
	})

	t.Run("legacy_r2_timestamp_disambiguates_one_to_one", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p11-ts-a", "node-p11-ts-a", "tok-p11-ts-a")
		tokB := addR1TestMachine(hubSrv, "m-p11-ts-b", "node-p11-ts-b", "tok-p11-ts-b")
		tokC := addR1TestMachine(hubSrv, "m-p11-ts-c", "node-p11-ts-c", "tok-p11-ts-c")
		uuid := "dddd1111-1111-4111-8111-000000000103"

		homeA, homeB, homeC := t.TempDir(), t.TempDir(), t.TempDir()
		writeClaude(homeA, uuid, makeJSONL("2026-06-12T08:01:00Z", fullA))
		writeClaude(homeB, uuid, makeJSONL("2026-06-12T08:02:00Z", fullB))
		writeClaude(homeC, uuid, makeJSONL("2026-06-12T08:01:00Z", fullA))

		_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p11-ts-a", "node-p11-ts-a", tokA, homeA, nil)
		defer stopA()
		_, stopB := startRealSearchNode(t, hubHTTP.URL, "m-p11-ts-b", "node-p11-ts-b", tokB, homeB, nil)
		defer stopB()
		// Node C simulates a legacy R2 node binary (has msg_ts, lacks turn_fp).
		_, stopC := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p11-ts-c", "node-p11-ts-c", tokC, homeC, nil, func(next http.Handler) http.Handler {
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
							rest := tk[idx+4:]
							msgTS, _, _ := strings.Cut(rest, "|")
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
		defer stopC()
		waitMachineSearchReady(t, hubSrv, "m-p11-ts-a")
		waitMachineSearchReady(t, hubSrv, "m-p11-ts-b")
		waitMachineSearchReady(t, hubSrv, "m-p11-ts-c")

		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: "leftovers_p11_common_tok", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		// Node C's R2 turn 2 has ts=08:01:00Z -> matches ONLY Node A (not Node B's 08:02:00Z).
		// Total = 1 shared prefix + 1 turn2(A/C) + 1 turn2(B) = 3, count_uncertain=false!
		if res.Total != 3 || len(res.Results) != 3 || res.Coverage.CountUncertain {
			t.Fatalf("legacy R2 timestamp must disambiguate 1-to-1: total=%d len=%d uncertain=%v",
				res.Total, len(res.Results), res.Coverage.CountUncertain)
		}
	})
}

// TestSearchLeftoversP1_2_RecoveryCursorWhenHealthyExhaustedAndPreferredReplicaRecovers
// reproduces and verifies fixes for leftovers R1 P1-2:
//   (a) Repro A: Healthy Node A exhausts all results on Page 1 (limit=2, 1 hit)
//       while Node B times out in Phase 1 -> Hub MUST still emit a resumable
//       recovery cursor so recovering B fetches ONLY B's hit without duplicating A.
//   (b) Repro B: Secondary Node A emits logical turns 1 & 2 while preferred
//       replica Node B times out in Phase 1 -> when B recovers on Page 2, B must
//       NOT re-emit turns 1 & 2, and all remaining/unique turns are returned once.
//   (c) Combined: Healthy Node A exhausts turns 1 & 2 on Page 1 while preferred
//       Node B (turns 1, 2, 3) times out -> recovering B returns ONLY turn 3.
func TestSearchLeftoversP1_2_RecoveryCursorWhenHealthyExhaustedAndPreferredReplicaRecovers(t *testing.T) {
	origTimeout := nodeSessionSearchTimeout
	nodeSessionSearchTimeout = 300 * time.Millisecond
	t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

	t.Run("repro_a_healthy_exhausted_still_emits_recovery_cursor", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p12a-a", "node-p12a-a", "tok-p12a-a")
		tokB := addR1TestMachine(hubSrv, "m-p12a-b", "node-p12a-b", "tok-p12a-b")

		writeHit := func(home, uuid, text string) {
			projDir := filepath.Join(home, ".claude", "projects", "-proj-p12a")
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			line := fmt.Sprintf(`{"type":"user","timestamp":"2026-06-12T09:00:00Z","message":{"role":"user","content":%q}}`+"\n", text)
			if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		homeA, homeB := t.TempDir(), t.TempDir()
		writeHit(homeA, "eeee1111-1111-4111-8111-000000000201", "leftovers_p12a_tok only on node A")
		writeHit(homeB, "eeee1111-1111-4111-8111-000000000202", "leftovers_p12a_tok only on node B")

		var slowB atomic.Bool
		_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p12a-a", "node-p12a-a", tokA, homeA, nil)
		defer stopA()
		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p12a-b", "node-p12a-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if slowB.Load() && r.URL.Path == nodeSessionSearchPath {
					select {
					case <-time.After(1 * time.Second):
					case <-r.Context().Done():
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitMachineSearchReady(t, hubSrv, "m-p12a-a")
		waitMachineSearchReady(t, hubSrv, "m-p12a-b")

		slowB.Store(true)
		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "leftovers_p12a_tok",
			Limit: 2,
		})
		slowB.Store(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(p1.Results) != 1 || p1.Results[0].Machine != "m-p12a-a" {
			t.Fatalf("page1 expected 1 hit from A, got %+v", p1.Results)
		}
		if p1.Coverage.TimedOutMachines != 1 {
			t.Fatalf("page1 expected TimedOutMachines=1, got %+v", p1.Coverage)
		}
		if p1.NextCursor == "" {
			t.Fatalf("page1 must emit recovery NextCursor when Node B timed out even though healthy Node A exhausted (hasMore=%v)", p1.HasMore)
		}

		// Node B recovered: continue using Page 1's recovery cursor.
		p2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_p12a_tok",
			Limit:  2,
			Cursor: p1.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if p2.Coverage.TimedOutMachines != 0 || p2.Coverage.FailedMachines != 0 {
			t.Fatalf("page2 unexpected degradation after recovery: %+v", p2.Coverage)
		}
		if len(p2.Results) != 1 || p2.Results[0].Machine != "m-p12a-b" {
			t.Fatalf("page2 expected only Node B's unconsumed hit, got %+v", p2.Results)
		}
		if p2.HasMore || p2.NextCursor != "" {
			t.Fatalf("page2 expected clean end after recovery, got hasMore=%v cursor=%q", p2.HasMore, p2.NextCursor)
		}

		// Also verify 0-hit healthy response + timed-out Node B emits recovery cursor
		// that recovers Node B's unique hit cleanly.
		slowB.Store(true)
		p0, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "only on node B",
			Limit: 2,
		})
		slowB.Store(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(p0.Results) != 0 || p0.Coverage.TimedOutMachines != 1 || p0.NextCursor == "" {
			t.Fatalf("0-hit degraded page must still emit recovery cursor: len=%d cov=%+v cursor=%q", len(p0.Results), p0.Coverage, p0.NextCursor)
		}
		p0Rec, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "only on node B",
			Limit:  2,
			Cursor: p0.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if p0Rec.Coverage.TimedOutMachines != 0 || len(p0Rec.Results) != 1 || p0Rec.Results[0].Machine != "m-p12a-b" || p0Rec.HasMore || p0Rec.NextCursor != "" {
			t.Fatalf("0-hit recovery unexpected: len=%d res=%+v hasMore=%v cursor=%q cov=%+v",
				len(p0Rec.Results), p0Rec.Results, p0Rec.HasMore, p0Rec.NextCursor, p0Rec.Coverage)
		}
	})

	t.Run("repro_b_preferred_replica_recovery_does_not_duplicate_emitted_turns", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p12b-a", "node-p12b-a", "tok-p12b-a")
		tokB := addR1TestMachine(hubSrv, "m-p12b-b", "node-p12b-b", "tok-p12b-b")

		sharedUUID := "eeee2222-2222-4222-8222-000000000203"
		sk := sessionKey("", "claude", sharedUUID)
		baseTS := time.Now().Add(-1 * time.Hour).UnixMilli()

		seed := func(ns *Server, sourceType, paneID string, turns []int) {
			tx, err := ns.sessionSearchDB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range turns {
				ts := baseTS + int64(100-id)*1000
				body := fmt.Sprintf("leftovers_p12b_tok logical_turn_%d", id)
				fp := turnContentFingerprint("user", "", "", body)
				rt, _ := json.Marshal(sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: sk, SessionRef: canonicalSessionRef(sourceType, paneID, "", lifecycleID(sk)),
					SourceType: sourceType, PaneID: paneID, HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
					Title: "Preferred Recovery", Cwd: "/proj/p12b", At: int64(id * 100), Role: "user", Turn: id,
					MsgTS: ts, TurnFP: fp,
				})
				if err := upsertSearchDoc(tx, searchDoc{
					DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, id*100),
					Kind:      searchKindSessionTurn,
					Title:     "Preferred Recovery",
					Body:      body,
					RouteJSON: string(rt),
					TS:        ts,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: sourceType,
				PaneID: paneID, HistoryID: lifecycleID(sk), Title: "Preferred Recovery", Cwd: "/proj/p12b",
				DocCount: len(turns), LastMsgAt: baseTS + 99*1000, UpdatedAt: baseTS + 99*1000,
				TurnIDVer: searchSessionTurnIDVersion,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}

		var slowB atomic.Bool
		// Node A is secondary ("history"), holds turns 1..4.
		_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p12b-a", "node-p12b-a", tokA, t.TempDir(), func(ns *Server) {
			seed(ns, "history", "", []int{1, 2, 3, 4})
		})
		defer stopA()
		// Node B is preferred ("pane"), holds turns 1..4 PLUS unique turn 5.
		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p12b-b", "node-p12b-b", tokB, t.TempDir(), func(ns *Server) {
			seed(ns, "pane", "p-pref-b", []int{1, 2, 3, 4, 5})
		}, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if slowB.Load() && r.URL.Path == nodeSessionSearchPath {
					bodyBytes, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
					var nr nodeSessionSearchRequest
					if json.Unmarshal(bodyBytes, &nr) == nil && !nr.KeysOnly && nr.After == nil {
						select {
						case <-time.After(1 * time.Second):
						case <-r.Context().Done():
							return
						}
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitMachineSearchReady(t, hubSrv, "m-p12b-a")
		waitMachineSearchReady(t, hubSrv, "m-p12b-b")

		slowB.Store(true)
		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "leftovers_p12b_tok",
			Limit: 2,
		})
		slowB.Store(false)
		if err != nil {
			t.Fatal(err)
		}
		if p1.Coverage.TimedOutMachines != 1 || len(p1.Results) != 2 || p1.NextCursor == "" {
			t.Fatalf("page1 unexpected: len=%d cov=%+v cursor=%q", len(p1.Results), p1.Coverage, p1.NextCursor)
		}
		seen := map[int]int{}
		for _, h := range p1.Results {
			seen[h.Turn]++
		}

		// B recovers: continue paging with NextCursor. Turns 1 & 2 must NEVER be re-emitted!
		cursor := p1.NextCursor
		for page := 2; page <= 10 && cursor != ""; page++ {
			res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Query:  "leftovers_p12b_tok",
				Limit:  2,
				Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			if res.Coverage.TimedOutMachines != 0 || res.Coverage.FailedMachines != 0 {
				t.Fatalf("page %d unexpected degradation: %+v", page, res.Coverage)
			}
			for _, h := range res.Results {
				seen[h.Turn]++
				if seen[h.Turn] > 1 {
					t.Fatalf("page %d duplicated logical turn #%d after preferred replica recovery (seen=%v)", page, h.Turn, seen)
				}
			}
			if !res.HasMore && res.NextCursor == "" {
				break
			}
			if res.NextCursor == cursor {
				t.Fatalf("page %d cursor stuck", page)
			}
			cursor = res.NextCursor
		}

		for _, want := range []int{1, 2, 3, 4, 5} {
			if seen[want] != 1 {
				t.Fatalf("missing or duplicated turn #%d across recovery: seen=%v", want, seen)
			}
		}
	})

	t.Run("combined_healthy_exhausted_and_preferred_replica_recovers", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-p12c-a", "node-p12c-a", "tok-p12c-a")
		tokB := addR1TestMachine(hubSrv, "m-p12c-b", "node-p12c-b", "tok-p12c-b")

		sharedUUID := "eeee3333-3333-4333-8333-000000000204"
		sk := sessionKey("", "claude", sharedUUID)
		baseTS := time.Now().Add(-1 * time.Hour).UnixMilli()

		seed := func(ns *Server, sourceType, paneID string, turns []int) {
			tx, err := ns.sessionSearchDB.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range turns {
				ts := baseTS + int64(100-id)*1000
				body := fmt.Sprintf("leftovers_p12c_tok turn_%d", id)
				fp := turnContentFingerprint("user", "", "", body)
				rt, _ := json.Marshal(sessionSearchRoute{
					Scope: searchScopeSession, SessionKey: sk, SessionRef: canonicalSessionRef(sourceType, paneID, "", lifecycleID(sk)),
					SourceType: sourceType, PaneID: paneID, HistoryID: lifecycleID(sk), Kind: "claude", Session: sharedUUID,
					Title: "Exhausted Preferred", Cwd: "/proj/p12c", At: int64(id * 100), Role: "user", Turn: id,
					MsgTS: ts, TurnFP: fp,
				})
				if err := upsertSearchDoc(tx, searchDoc{
					DocID:     fmt.Sprintf("%s%s:%d:0", searchSessionDocPrefix, sk, id*100),
					Kind:      searchKindSessionTurn,
					Title:     "Exhausted Preferred",
					Body:      body,
					RouteJSON: string(rt),
					TS:        ts,
				}.withHash()); err != nil {
					tx.Rollback()
					t.Fatal(err)
				}
			}
			if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
				SessionKey: sk, Kind: "claude", SessionID: sharedUUID, SourceType: sourceType,
				PaneID: paneID, HistoryID: lifecycleID(sk), Title: "Exhausted Preferred", Cwd: "/proj/p12c",
				DocCount: len(turns), LastMsgAt: baseTS + 99*1000, UpdatedAt: baseTS + 99*1000,
				TurnIDVer: searchSessionTurnIDVersion,
			}); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}

		var slowB atomic.Bool
		// Node A (history) has ONLY turns 1, 2 (exhausted on Page 1 with limit=2).
		_, stopA := startRealSearchNode(t, hubHTTP.URL, "m-p12c-a", "node-p12c-a", tokA, t.TempDir(), func(ns *Server) {
			seed(ns, "history", "", []int{1, 2})
		})
		defer stopA()
		// Node B (pane, preferred) has turns 1, 2, 3.
		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-p12c-b", "node-p12c-b", tokB, t.TempDir(), func(ns *Server) {
			seed(ns, "pane", "p-pref-c", []int{1, 2, 3})
		}, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if slowB.Load() && r.URL.Path == nodeSessionSearchPath {
					select {
					case <-time.After(1 * time.Second):
					case <-r.Context().Done():
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitMachineSearchReady(t, hubSrv, "m-p12c-a")
		waitMachineSearchReady(t, hubSrv, "m-p12c-b")

		slowB.Store(true)
		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "leftovers_p12c_tok",
			Limit: 2,
		})
		slowB.Store(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(p1.Results) != 2 || p1.Coverage.TimedOutMachines != 1 || p1.NextCursor == "" {
			t.Fatalf("page1 unexpected: len=%d cov=%+v cursor=%q", len(p1.Results), p1.Coverage, p1.NextCursor)
		}

		// B recovers: must return ONLY turn 3 (not 1 or 2).
		p2, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  "leftovers_p12c_tok",
			Limit:  2,
			Cursor: p1.NextCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if p2.Coverage.TimedOutMachines != 0 || len(p2.Results) != 1 || p2.Results[0].Turn != 3 || p2.HasMore || p2.NextCursor != "" {
			t.Fatalf("page2 expected only turn 3 cleanly, got len=%d results=%+v hasMore=%v cursor=%q cov=%+v",
				len(p2.Results), p2.Results, p2.HasMore, p2.NextCursor, p2.Coverage)
		}
	})
}

// TestSearchLeftoversP1_3_UpgradeBatchFailureRetryPreservesExactTurnIdentities
// reproduces leftovers R1 P1-3:
//   260-line unchanged Claude file upgraded in-place from legacy v1 to v2.
//   Batch 2 (at item 150) fails via SQLite RAISE(ABORT) trigger after Batch 1
//   commits 100 items. After clearing the fault and retrying, ALL 260 docs must
//   produce 100% identical turn numbers and canonicalTurnKeys as an
//   uninterrupted fresh v2 index (260/260, NOT 99/260).
func TestSearchLeftoversP1_3_UpgradeBatchFailureRetryPreservesExactTurnIdentities(t *testing.T) {
	dir := t.TempDir()
	uuid := "ffff4444-4444-4444-8444-000000000301"
	jsonlPath := filepath.Join(dir, uuid+".jsonl")
	var sb strings.Builder
	baseTime := time.Date(2026, 6, 12, 10, 0, 0, 0, time.UTC)
	for i := 1; i <= 260; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		fmt.Fprintf(&sb, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"leftovers_p13_upgrade_tok line_%03d"}}`+"\n", ts, i)
	}
	if err := os.WriteFile(jsonlPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	sk := sessionKey("", "claude", uuid)
	cand := sessionIndexCandidate{
		SessionKey: sk,
		Kind:       "claude",
		SessionID:  uuid,
		SourceType: "history",
		HistoryID:  lifecycleID(sk),
		Title:      "Upgrade Batch 260",
		Cwd:        "/proj/p13",
		Path:       jsonlPath,
		Format:     "claude",
		Ordinary:   true,
	}

	collectTurnKeys := func(t *testing.T, dbPath string) map[string]string {
		t.Helper()
		db, err := openNodeSearchDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.Query(`SELECT doc_id, route_json, body FROM search_docs WHERE kind='session_turn'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var docID, rawRoute, body string
			if err := rows.Scan(&docID, &rawRoute, &body); err != nil {
				t.Fatal(err)
			}
			var rt sessionSearchRoute
			if err := json.Unmarshal([]byte(rawRoute), &rt); err != nil {
				t.Fatal(err)
			}
			tk := canonicalTurnKey(rt.Kind, rt.Session, rt.SessionKey, TranscriptLoc{At: rt.At, Part: rt.Part, Slot: rt.Slot}, rt.MsgTS, rt.Turn, rt.Role, rt.ToolName, body, rt.TurnFP)
			out[docID] = fmt.Sprintf("turn=%d|%s", rt.Turn, tk)
		}
		return out
	}

	// 1. Reference DB: uninterrupted clean v2 index.
	refPath := filepath.Join(t.TempDir(), "ref.db")
	refDB, err := openNodeSearchDB(refPath)
	if err != nil {
		t.Fatal(err)
	}
	refIdx := &sessionSearchIndexer{}
	if _, err := refIdx.indexSessionCandidate(context.Background(), refDB, cand, 0, false); err != nil {
		t.Fatalf("reference index failed: %v", err)
	}
	_ = refDB.Close()
	refKeys := collectTurnKeys(t, refPath)
	if len(refKeys) != 260 {
		t.Fatalf("expected 260 reference docs, got %d", len(refKeys))
	}

	// 2. Test DB: index, downgrade to legacy v1, inject batch-2 failure on item 150, then retry.
	testPath := filepath.Join(t.TempDir(), "test.db")
	testDB, err := openNodeSearchDB(testPath)
	if err != nil {
		t.Fatal(err)
	}
	defer testDB.Close()
	testIdx := &sessionSearchIndexer{}
	if _, err := testIdx.indexSessionCandidate(context.Background(), testDB, cand, 0, false); err != nil {
		t.Fatalf("initial index failed: %v", err)
	}

	// Find doc_id of line 150 and downgrade all 260 rows to legacy v1.
	var doc150 string
	rows, err := testDB.Query(`SELECT doc_id, route_json FROM search_docs WHERE kind='session_turn'`)
	if err != nil {
		t.Fatal(err)
	}
	type docUpdate struct {
		id    string
		route string
	}
	var updates []docUpdate
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		var rt sessionSearchRoute
		_ = json.Unmarshal([]byte(raw), &rt)
		if rt.Turn == 150 {
			doc150 = id
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(raw), &m)
		delete(m, "msg_ts")
		delete(m, "turn_fp")
		b, _ := json.Marshal(m)
		updates = append(updates, docUpdate{id: id, route: string(b)})
	}
	rows.Close()
	if doc150 == "" {
		t.Fatal("failed to locate doc for turn 150")
	}
	tx, err := testDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=?, hash='legacy-pre-v2-hash' WHERE doc_id=?`, u.route, u.id); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`UPDATE search_session_state SET turn_id_ver=0 WHERE session_key=?`, sk); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Inject SQLite ABORT on updating doc150 (in batch 2).
	trigSQL := fmt.Sprintf(`CREATE TRIGGER fail_doc150 BEFORE UPDATE ON search_docs WHEN NEW.doc_id = %q BEGIN SELECT RAISE(ABORT, 'injected_batch2_abort'); END;`, doc150)
	if _, err := testDB.Exec(trigSQL); err != nil {
		t.Fatal(err)
	}

	_, err = testIdx.indexSessionCandidate(context.Background(), testDB, cand, 0, false)
	if err == nil || !strings.Contains(err.Error(), "injected_batch2_abort") {
		t.Fatalf("expected injected batch-2 abort error, got %v", err)
	}

	// Verify mid-upgrade state: turn_id_ver=1 and all 260 docs still searchable via FTS.
	stMid, ok, err := loadSessionSearchState(testDB, sk)
	if err != nil || !ok {
		t.Fatalf("load mid state: ok=%v err=%v", ok, err)
	}
	if stMid.TurnIDVer != searchSessionTurnIDInProgress {
		t.Fatalf("expected turn_id_ver=1 after batch-2 abort, got %d", stMid.TurnIDVer)
	}
	var ftsCnt int
	if err := testDB.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'leftovers_p13_upgrade_tok'`).Scan(&ftsCnt); err != nil {
		t.Fatal(err)
	}
	if ftsCnt != 260 {
		t.Fatalf("expected all 260 FTS docs searchable after rollback, got %d", ftsCnt)
	}

	// Remove fault and retry upgrade.
	if _, err := testDB.Exec(`DROP TRIGGER fail_doc150`); err != nil {
		t.Fatal(err)
	}
	if _, err := testIdx.indexSessionCandidate(context.Background(), testDB, cand, 0, false); err != nil {
		t.Fatalf("retry upgrade failed: %v", err)
	}

	stDone, ok, err := loadSessionSearchState(testDB, sk)
	if err != nil || !ok {
		t.Fatalf("load final state: ok=%v err=%v", ok, err)
	}
	if stDone.TurnIDVer != searchSessionTurnIDVersion || stDone.DocCount != 260 || stDone.LastTurn != 260 {
		t.Fatalf("unexpected final state: ver=%d docs=%d lastTurn=%d", stDone.TurnIDVer, stDone.DocCount, stDone.LastTurn)
	}

	gotKeys := collectTurnKeys(t, testPath)
	if len(gotKeys) != len(refKeys) {
		t.Fatalf("doc count mismatch: got=%d ref=%d", len(gotKeys), len(refKeys))
	}
	mismatches := 0
	for docID, want := range refKeys {
		if gotKeys[docID] != want {
			mismatches++
			if mismatches <= 5 {
				t.Errorf("doc %s identity mismatch after retry:\n  got:  %s\n  want: %s", docID, gotKeys[docID], want)
			}
		}
	}
	if mismatches > 0 {
		t.Fatalf("%d / %d turn identities drifted after batch-2 failure retry", mismatches, len(refKeys))
	}
}

// TestSearchLeftoversP2_1_MetadataOnlyUpgradeSkipsFTSRewrites verifies P2-1:
// In-place v1->v2 upgrade where indexed text (kind/title/meta/body) is unchanged
// must update search_docs metadata/hash without deleting/reinserting search_fts.
func TestSearchLeftoversP2_1_MetadataOnlyUpgradeSkipsFTSRewrites(t *testing.T) {
	dir := t.TempDir()
	uuid := "ffff5555-5555-4555-8555-000000000401"
	jsonlPath := filepath.Join(dir, uuid+".jsonl")
	var sb strings.Builder
	baseTime := time.Date(2026, 6, 12, 11, 0, 0, 0, time.UTC)
	for i := 1; i <= 220; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		fmt.Fprintf(&sb, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"leftovers_p21_no_fts_rewrite line_%03d"}}`+"\n", ts, i)
	}
	if err := os.WriteFile(jsonlPath, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	sk := sessionKey("", "claude", uuid)
	cand := sessionIndexCandidate{
		SessionKey: sk, Kind: "claude", SessionID: uuid, SourceType: "history",
		HistoryID: lifecycleID(sk), Title: "P21 Upgrade", Cwd: "/proj/p21",
		Path: jsonlPath, Format: "claude", Ordinary: true,
	}

	db, err := openNodeSearchDB(filepath.Join(t.TempDir(), "p21.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	idx := &sessionSearchIndexer{}
	if _, err := idx.indexSessionCandidate(context.Background(), db, cand, 0, false); err != nil {
		t.Fatal(err)
	}

	// Downgrade metadata only (route_json + hash + turn_id_ver=0); leave title/meta/body identical.
	rows, err := db.Query(`SELECT doc_id, route_json FROM search_docs WHERE kind='session_turn'`)
	if err != nil {
		t.Fatal(err)
	}
	type pair struct{ id, route string }
	var ups []pair
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(raw), &m)
		delete(m, "msg_ts")
		delete(m, "turn_fp")
		b, _ := json.Marshal(m)
		ups = append(ups, pair{id: id, route: string(b)})
	}
	rows.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range ups {
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=?, hash='legacy-pre-v2-hash' WHERE doc_id=?`, u.route, u.id); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`UPDATE search_session_state SET turn_id_ver=0 WHERE session_key=?`, sk); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Assert zero FTS rewrites occur during metadata-only upgrade.
	var ftsRewrites atomic.Int64
	origHook := testOnSearchFTSRewrite
	testOnSearchFTSRewrite = func(docID string) {
		ftsRewrites.Add(1)
	}
	t.Cleanup(func() { testOnSearchFTSRewrite = origHook })

	if _, err := idx.indexSessionCandidate(context.Background(), db, cand, 0, false); err != nil {
		t.Fatalf("metadata-only upgrade failed: %v", err)
	}
	if got := ftsRewrites.Load(); got != 0 {
		t.Fatalf("metadata-only upgrade must perform 0 FTS rewrites, got %d", got)
	}

	st, ok, err := loadSessionSearchState(db, sk)
	if err != nil || !ok || st.TurnIDVer != searchSessionTurnIDVersion || st.DocCount != 220 {
		t.Fatalf("unexpected post-upgrade state: ok=%v err=%v st=%+v", ok, err, st)
	}
	var ftsCnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'leftovers_p21_no_fts_rewrite'`).Scan(&ftsCnt); err != nil {
		t.Fatal(err)
	}
	if ftsCnt != 220 {
		t.Fatalf("expected 220 FTS matches, got %d", ftsCnt)
	}
}
