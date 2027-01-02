package duomu

import (
	"bytes"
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

// TestSearchLeftoversR3P1_LongDegradedRecovery257And1000Turns reproduces
// leftovers R3 P1:
//   - boundary_257_exact_repro: Node A has turns 1..257, Node B has turns 1..258
//     (same 257 turns + unique turn 258), full v2 keys. Node B times out for
//     pages 1..3 (100, 100, 57). Then Node B recovers while Node A returns fast
//     503. Page 4 MUST return ONLY turn 258 (no re-emission of turn 1), and
//     replaying Page 3's cursor must remain deterministic and idempotent.
//   - deep_1000_turns_no_duplication_and_compact_cursor: Same scenario with
//     1,000 shared turns (10 pages x 100) + unique turn 1001 on Node B. Cursor
//     size must remain bounded/compact, and Page 11 must return ONLY turn 1001.
//   - expired_recovery_state_fails_closed_with_409: If the Hub's server-side
//     recovery state is cleared/expired before Page 4, POST /api/search/sessions
//     MUST fail closed with HTTP 409 instead of silently re-emitting turn 1.
func TestSearchLeftoversR3P1_LongDegradedRecovery257And1000Turns(t *testing.T) {
	writeTurns := func(home, uuid string, count int, token string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r3p1")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
		var buf bytes.Buffer
		for i := 1; i <= count; i++ {
			// Turn 1 has the newest timestamp so it is emitted FIRST on Page 1;
			// turn count has the oldest timestamp so turn N+1 on Node B is last.
			ts := base.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
			obj := map[string]any{
				"type":      "user",
				"timestamp": ts,
				"message": map[string]any{
					"role":    "user",
					"content": fmt.Sprintf("%s_TURN_%04d payload", token, i),
				},
			}
			b, _ := json.Marshal(obj)
			buf.Write(b)
			buf.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	extractTurnNum := func(t *testing.T, snippet, token string) int {
		t.Helper()
		prefix := token + "_TURN_"
		idx := strings.Index(snippet, prefix)
		if idx < 0 {
			t.Fatalf("missing prefix %q in snippet %q", prefix, snippet)
		}
		rest := snippet[idx+len(prefix):]
		var n int
		if _, err := fmt.Sscanf(rest, "%d", &n); err != nil {
			t.Fatalf("parse turn number from %q: %v", rest, err)
		}
		return n
	}

	waitNodeOnline := func(t *testing.T, hubSrv *Server, machineID string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			hubSrv.herdr.mu.RLock()
			m := hubSrv.herdr.remote[machineID]
			ready := m != nil && m.Online && m.sessionSearch && m.client != nil
			hubSrv.herdr.mu.RUnlock()
			if ready {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("machine %s did not become online+sessionSearch on hub in time", machineID)
	}

	t.Run("boundary_257_exact_repro", func(t *testing.T) {
		origTimeout := nodeSessionSearchTimeout
		nodeSessionSearchTimeout = 800 * time.Millisecond
		t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-r3p1-257-a", "node-r3p1-257-a", "tok-r3p1-257-a")
		tokB := addR1TestMachine(hubSrv, "m-r3p1-257-b", "node-r3p1-257-b", "tok-r3p1-257-b")

		uuid := "bbbb3333-1111-4111-8111-000000000257"
		token := "leftovers_r3p1_b257"
		homeA, homeB := t.TempDir(), t.TempDir()
		writeTurns(homeA, uuid, 257, token)
		writeTurns(homeB, uuid, 258, token)

		var failA atomic.Bool
		var stallB atomic.Bool
		stallB.Store(true)

		_, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-257-a", "node-r3p1-257-a", tokA, homeA, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath && failA.Load() {
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node A down"})
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopA()

		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-257-b", "node-r3p1-257-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath && stallB.Load() {
					<-r.Context().Done()
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitNodeOnline(t, hubSrv, "m-r3p1-257-a")
		waitNodeOnline(t, hubSrv, "m-r3p1-257-b")

		seen := map[int]bool{}
		var cursor string
		pageLimits := []int{100, 100, 57}
		for i, lim := range pageLimits {
			resp, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Query:  token,
				Limit:  lim,
				Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("page %d: %v", i+1, err)
			}
			if len(resp.Results) != lim {
				t.Fatalf("page %d: expected %d results, got %d", i+1, lim, len(resp.Results))
			}
			for _, h := range resp.Results {
				n := extractTurnNum(t, h.Snippet, token)
				if seen[n] {
					t.Fatalf("page %d: duplicate turn %d", i+1, n)
				}
				seen[n] = true
			}
			if resp.NextCursor == "" {
				t.Fatalf("page %d: expected recovery NextCursor while B timed out", i+1)
			}
			cursor = resp.NextCursor
		}
		if len(seen) != 257 {
			t.Fatalf("expected 257 distinct turns before handoff, got %d", len(seen))
		}

		// Now Node B recovers (give generous timeout for -race refill) and Node A fails fast with 503.
		nodeSessionSearchTimeout = 4 * time.Second
		stallB.Store(false)
		failA.Store(true)

		p4, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  token,
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("page 4: %v", err)
		}
		if p4.Coverage.TimedOutMachines != 0 || p4.Coverage.FailedMachines != 1 {
			t.Fatalf("page 4 coverage mismatch: %+v", p4.Coverage)
		}
		var got4 []int
		for _, h := range p4.Results {
			got4 = append(got4, extractTurnNum(t, h.Snippet, token))
		}
		if len(got4) != 1 || got4[0] != 258 {
			t.Fatalf("page 4: expected ONLY [258] after B recovery, got %v (turn 1 must NOT be re-emitted)", got4)
		}

		// Fixed-cursor replay of Page 3's cursor must be deterministic & idempotent.
		p4Replay, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  token,
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("page 4 replay: %v", err)
		}
		var got4Replay []int
		for _, h := range p4Replay.Results {
			got4Replay = append(got4Replay, extractTurnNum(t, h.Snippet, token))
		}
		if len(got4Replay) != 1 || got4Replay[0] != 258 {
			t.Fatalf("page 4 replay: expected [258], got %v", got4Replay)
		}
		if p4Replay.NextCursor != p4.NextCursor {
			t.Fatalf("page 4 replay cursor mismatch: first=%q replay=%q", p4.NextCursor, p4Replay.NextCursor)
		}
	})

	t.Run("deep_1000_turns_no_duplication_and_compact_cursor", func(t *testing.T) {
		origTimeout := nodeSessionSearchTimeout
		nodeSessionSearchTimeout = 15 * time.Second
		t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-r3p1-1k-a", "node-r3p1-1k-a", "tok-r3p1-1k-a")
		tokB := addR1TestMachine(hubSrv, "m-r3p1-1k-b", "node-r3p1-1k-b", "tok-r3p1-1k-b")

		uuid := "bbbb3333-1111-4111-8111-000000001000"
		token := "leftovers_r3p1_b1000"
		homeA, homeB := t.TempDir(), t.TempDir()
		writeTurns(homeA, uuid, 1000, token)
		writeTurns(homeB, uuid, 1001, token)

		var failA atomic.Bool
		// modeB: 2 = fast 503 (keeps B degraded & unconsumed across all 10 pages without -race timeout flakes), 0 = healthy.
		var modeB atomic.Int32
		modeB.Store(2)

		nodeA, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-1k-a", "node-r3p1-1k-a", tokA, homeA, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath && failA.Load() {
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node A down"})
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopA()

		nodeB, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-1k-b", "node-r3p1-1k-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath {
					switch modeB.Load() {
					case 1:
						<-r.Context().Done()
						return
					case 2:
						writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node B unavailable"})
						return
					}
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitNodeOnline(t, hubSrv, "m-r3p1-1k-a")
		waitNodeOnline(t, hubSrv, "m-r3p1-1k-b")

		waitIndexed := func(name string, nodeSrv *Server, want int) {
			deadline := time.Now().Add(15 * time.Second)
			for time.Now().Before(deadline) {
				nodeSrv.syncSessionSearchQuick(context.Background(), 2*time.Second)
				res, err := nodeSrv.searchLocalSessionIndex(context.Background(), sessionSearchRequest{Query: token, Limit: 1}, localSearchOptions{})
				if err == nil && res.Total == want {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			t.Fatalf("%s did not finish indexing %d turns in time", name, want)
		}
		waitIndexed("nodeA", nodeA, 1000)
		waitIndexed("nodeB", nodeB, 1001)

		seen := map[int]bool{}
		var cursor string
		for page := 1; page <= 10; page++ {
			if page == 2 {
				// Use generous timeout + fast 503 on B for pages 2..10 so -race
				// never spuriously times out healthy nodes under heavy suite load
				// while still keeping node B unconsumed from start across all 10 pages.
				nodeSessionSearchTimeout = 15 * time.Second
				modeB.Store(2)
			}
			resp, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
				Query:  token,
				Limit:  100,
				Cursor: cursor,
			})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			if len(resp.Results) != 100 {
				t.Fatalf("page %d: expected 100 results, got %d (cov=%+v)", page, len(resp.Results), resp.Coverage)
			}
			for _, h := range resp.Results {
				n := extractTurnNum(t, h.Snippet, token)
				if seen[n] {
					t.Fatalf("page %d: duplicate turn %d", page, n)
				}
				seen[n] = true
			}
			if resp.NextCursor == "" {
				t.Fatalf("page %d: expected non-empty recovery cursor", page)
			}
			if len(resp.NextCursor) > 2048 {
				t.Fatalf("page %d: cursor bloated to %d bytes; expected compact cursor", page, len(resp.NextCursor))
			}
			cursor = resp.NextCursor
		}
		if len(seen) != 1000 {
			t.Fatalf("expected 1000 distinct turns before handoff, got %d", len(seen))
		}

		// Now Node B recovers and Node A fails fast with 503.
		modeB.Store(0)
		failA.Store(true)

		p11, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query:  token,
			Limit:  100,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("page 11: %v", err)
		}
		if p11.Coverage.TimedOutMachines != 0 || p11.Coverage.FailedMachines != 1 {
			t.Fatalf("page 11 coverage mismatch: %+v", p11.Coverage)
		}
		var got11 []int
		for _, h := range p11.Results {
			got11 = append(got11, extractTurnNum(t, h.Snippet, token))
		}
		if len(got11) != 1 || got11[0] != 1001 {
			t.Fatalf("page 11: expected ONLY [1001] after 1,000 emitted turns, got %v", got11)
		}
	})

	t.Run("expired_recovery_state_fails_closed_with_409", func(t *testing.T) {
		origTimeout := nodeSessionSearchTimeout
		nodeSessionSearchTimeout = 600 * time.Millisecond
		t.Cleanup(func() { nodeSessionSearchTimeout = origTimeout })

		hubSrv, _, hubHTTP := newR1TestHub(t)
		tokA := addR1TestMachine(hubSrv, "m-r3p1-exp-a", "node-r3p1-exp-a", "tok-r3p1-exp-a")
		tokB := addR1TestMachine(hubSrv, "m-r3p1-exp-b", "node-r3p1-exp-b", "tok-r3p1-exp-b")

		uuid := "bbbb3333-1111-4111-8111-000000000999"
		token := "leftovers_r3p1_exp"
		homeA, homeB := t.TempDir(), t.TempDir()
		writeTurns(homeA, uuid, 5, token)
		writeTurns(homeB, uuid, 6, token)

		var failA atomic.Bool
		var stallB atomic.Bool
		stallB.Store(true)

		_, stopA := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-exp-a", "node-r3p1-exp-a", tokA, homeA, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath && failA.Load() {
					writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "node A down"})
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopA()

		_, stopB := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, "m-r3p1-exp-b", "node-r3p1-exp-b", tokB, homeB, nil, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == nodeSessionSearchPath && stallB.Load() {
					<-r.Context().Done()
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		defer stopB()
		waitNodeOnline(t, hubSrv, "m-r3p1-exp-a")
		waitNodeOnline(t, hubSrv, "m-r3p1-exp-b")

		p1, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: token,
			Limit: 5,
		})
		if err != nil {
			t.Fatalf("page 1: %v", err)
		}
		if len(p1.Results) != 5 || p1.NextCursor == "" {
			t.Fatalf("page 1: expected 5 results + recovery cursor, got len=%d cursor=%q", len(p1.Results), p1.NextCursor)
		}

		// Simulate Hub restart / TTL expiry wiping server-side recovery state.
		hubSrv.getSessionIndexer().clearRecoveryStatesForTest()
		stallB.Store(false)
		failA.Store(true)

		body, _ := json.Marshal(sessionSearchRequest{
			Query:  token,
			Limit:  5,
			Cursor: p1.NextCursor,
		})
		httpReq, _ := http.NewRequest(http.MethodPost, hubHTTP.URL+"/api/search/sessions", bytes.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+hubSrv.token)
		httpResp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatalf("HTTP POST /api/search/sessions: %v", err)
		}
		defer httpResp.Body.Close()
		if httpResp.StatusCode != http.StatusConflict {
			t.Fatalf("expected HTTP 409 Conflict when recovery state expired, got %d", httpResp.StatusCode)
		}
	})
}

// TestSearchLeftoversR3_EndedWorkersNotExcludedAndLargeExcludeKeysAccepted
// verifies two fan-out exclusion invariants:
//  1. collectSearchBlockedKeys() must only exclude restricted/external/draft
//     workers (not ordinary w.Ended==true workers), so ended historical worker
//     sessions remain searchable and do not bloat nodeReq.ExcludeKeys.
//  2. Even when a node legitimately has >256 KiB of restricted/external/deleted
//     ExcludeKeys, nodeSearchSessions must accept the authenticated Hub tunnel
//     request instead of returning 400 Bad Request.
func TestSearchLeftoversR3_EndedWorkersNotExcludedAndLargeExcludeKeysAccepted(t *testing.T) {
	writeSingle := func(home, uuid, body string) {
		projDir := filepath.Join(home, ".claude", "projects", "-proj-r3-ended400")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		obj := map[string]any{
			"type":      "user",
			"timestamp": "2026-07-02T10:00:00Z",
			"message":   map[string]any{"role": "user", "content": body},
		}
		b, _ := json.Marshal(obj)
		if err := os.WriteFile(filepath.Join(projDir, uuid+".jsonl"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("ended_ordinary_workers_remain_searchable_and_do_not_bloat_exclude_keys", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tok := addR1TestMachine(hubSrv, "m-ended-400", "node-ended-400", "tok-ended-400")

		ordUUID := "cccc4444-1111-4111-8111-000000000001"
		resUUID := "cccc4444-1111-4111-8111-000000000002"
		extUUID := "cccc4444-1111-4111-8111-000000000003"
		home := t.TempDir()
		writeSingle(home, ordUUID, "ended400_shared_tok ordinary ended worker payload")
		writeSingle(home, resUUID, "ended400_shared_tok restricted ended worker secret")
		writeSingle(home, extUUID, "ended400_shared_tok external ended worker secret")

		hubSrv.currentSuper().mu.Lock()
		if hubSrv.currentSuper().st.Workers == nil {
			hubSrv.currentSuper().st.Workers = map[string]*Worker{}
		}
		for i := 0; i < 6000; i++ {
			sess := fmt.Sprintf("dddd4444-1111-4111-8111-%012d", i)
			if i == 0 {
				sess = ordUUID
			}
			wName := fmt.Sprintf("ended-worker-%04d", i)
			hubSrv.currentSuper().st.Workers[wName] = &Worker{
				Name:    wName,
				Machine: "m-ended-400",
				PaneID:  fmt.Sprintf("w%d:p1@m-ended-400", i),
				Session: sess,
				Kind:    "claude",
				Thread:  mainThread,
				Ended:   true,
			}
		}
		hubSrv.currentSuper().st.Workers["ended-restricted"] = &Worker{
			Name:       "ended-restricted",
			Machine:    "m-ended-400",
			PaneID:     "wR:p1@m-ended-400",
			Session:    resUUID,
			Kind:       "claude",
			Thread:     mainThread,
			Restricted: true,
			Ended:      true,
		}
		hubSrv.currentSuper().st.Workers["ended-external"] = &Worker{
			Name:    "ended-external",
			Machine: "m-ended-400",
			PaneID:  "wE:p1@m-ended-400",
			Session: extUUID,
			Kind:    "claude",
			Thread:  extThreadPrefix + "group-secret",
			Ended:   true,
		}
		// Caller auth must still block ended workers from invoking search APIs.
		if !hubSrv.currentSuper().workerSearchBlockedLocked(hubSrv.currentSuper().st.Workers["ended-worker-0000"]) {
			hubSrv.currentSuper().mu.Unlock()
			t.Fatal("workerSearchBlockedLocked must still deny ended workers as API callers")
		}
		hubSrv.currentSuper().mu.Unlock()

		blocked := hubSrv.collectSearchBlockedKeys()
		exc := machineExcludeKeysForNode(blocked, "m-ended-400")
		if len(exc) > 20 {
			t.Fatalf("ordinary ended workers bloated ExcludeKeys to %d entries", len(exc))
		}

		_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-ended-400", "node-ended-400", tok, home, nil)
		defer stopNode()
		waitHubNodeReady := func(machineID string) {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				hubSrv.herdr.mu.RLock()
				m := hubSrv.herdr.remote[machineID]
				ok := m != nil && m.Online && m.sessionSearch && m.client != nil
				hubSrv.herdr.mu.RUnlock()
				if ok {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatalf("machine %s not ready", machineID)
		}
		waitHubNodeReady("m-ended-400")

		resp, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "ended400_shared_tok",
			Limit: 20,
		})
		if err != nil {
			t.Fatalf("SearchSessions: %v", err)
		}
		if resp.Coverage.FailedMachines != 0 {
			t.Fatalf("expected 0 failed machines, got %+v", resp.Coverage)
		}
		if len(resp.Results) != 1 || resp.Results[0].Session != ordUUID {
			t.Fatalf("expected ONLY ordinary ended worker %s searchable (restricted/external excluded), got %+v", ordUUID, resp.Results)
		}
	})

	t.Run("large_exclude_keys_over_256kib_accepted_by_node", func(t *testing.T) {
		hubSrv, _, hubHTTP := newR1TestHub(t)
		tok := addR1TestMachine(hubSrv, "m-large-exc", "node-large-exc", "tok-large-exc")

		pubUUID := "eeee5555-1111-4111-8111-000000000001"
		home := t.TempDir()
		writeSingle(home, pubUUID, "large_exc_public_tok searchable session")

		// Seed 5,000 genuinely restricted workers so ExcludeKeys exceeds 256 KiB.
		hubSrv.currentSuper().mu.Lock()
		if hubSrv.currentSuper().st.Workers == nil {
			hubSrv.currentSuper().st.Workers = map[string]*Worker{}
		}
		for i := 0; i < 5000; i++ {
			wName := fmt.Sprintf("restricted-worker-%05d", i)
			hubSrv.currentSuper().st.Workers[wName] = &Worker{
				Name:       wName,
				Machine:    "m-large-exc",
				PaneID:     fmt.Sprintf("wL%d:p1@m-large-exc", i),
				Session:    fmt.Sprintf("ffff5555-1111-4111-8111-%012d", i),
				Kind:       "claude",
				Thread:     mainThread,
				Restricted: true,
			}
		}
		hubSrv.currentSuper().mu.Unlock()

		blocked := hubSrv.collectSearchBlockedKeys()
		exc := machineExcludeKeysForNode(blocked, "m-large-exc")
		rawExc, _ := json.Marshal(exc)
		if len(rawExc) <= 256<<10 {
			t.Fatalf("fixture sanity: expected ExcludeKeys JSON > 256 KiB, got %d bytes", len(rawExc))
		}

		_, stopNode := startRealSearchNode(t, hubHTTP.URL, "m-large-exc", "node-large-exc", tok, home, nil)
		defer stopNode()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			hubSrv.herdr.mu.RLock()
			m := hubSrv.herdr.remote["m-large-exc"]
			ok := m != nil && m.Online && m.sessionSearch && m.client != nil
			hubSrv.herdr.mu.RUnlock()
			if ok {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		resp, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{
			Query: "large_exc_public_tok",
			Limit: 10,
		})
		if err != nil {
			t.Fatalf("SearchSessions: %v", err)
		}
		if resp.Coverage.FailedMachines != 0 {
			t.Fatalf("expected node to accept >256KiB ExcludeKeys without 400, got %+v", resp.Coverage)
		}
		if len(resp.Results) != 1 || resp.Results[0].Session != pubUUID {
			t.Fatalf("expected public session hit %s, got %+v", pubUUID, resp.Results)
		}
	})
}
