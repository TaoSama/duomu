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
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestSessionSearchServer(t *testing.T) (*Server, *Super) {
	t.Helper()
	dir := t.TempDir()
	srv := &Server{token: "secret-test-token", home: dir}
	sp, err := newSuper(srv, dir)
	if err != nil {
		t.Fatalf("newSuper: %v", err)
	}
	srv.sup = sp
	t.Cleanup(func() {
		sp.stopSearchBackfill()
		if sp.db != nil {
			_ = sp.db.Close()
		}
	})
	return srv, sp
}

func TestSessionSearchIndexBuildIncrementalAndFilters(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now()
	todayISO := now.UTC().Format(time.RFC3339)
	oldISO := now.Add(-15 * 24 * time.Hour).UTC().Format(time.RFC3339)

	claudePath := writeTempJSONL(t, "s-claude.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"请排查支付网关的 webhook 幂等重试逻辑"}}`, todayISO),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"c1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./internal/webhook/..."}}]}}`, todayISO),
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"HTTP 429 Retry-After=3s idempotency_key=ord_991"}]}}`, todayISO),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"c2","content":[{"type":"text","text":"遇到 HTTP 429 时优先按 Retry-After 头部退避。"}]}}`, todayISO),
	})
	agyPath := writeTempJSONL(t, "s-agy.jsonl", []string{
		fmt.Sprintf(`{"type":"USER_INPUT","created_at":%q,"content":"<USER_REQUEST>\n修复库存扣减并发死锁 40P01\n</USER_REQUEST>"}`, oldISO),
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":%q,"content":"已按 sku_id ASC 稳定排序加锁，并将 Retry-After 退避接入限流路径。"}`, oldISO),
	})

	c1 := sessionIndexCandidate{
		SessionKey: "local:claude:sess-pay",
		Kind:       "claude",
		SessionID:  "sess-pay",
		SourceType: "pane",
		PaneID:     "p-pay",
		Title:      "排查 webhook 幂等重试超时",
		Cwd:        "/projects/payment-gateway",
		Path:       claudePath,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.UnixMilli(),
	}
	c2 := sessionIndexCandidate{
		SessionKey: "local:agy:sess-order",
		Kind:       "agy",
		SessionID:  "sess-order",
		SourceType: "history",
		HistoryID:  "h-order",
		Title:      "修复库存扣减并发死锁",
		Cwd:        "/projects/order-service",
		Path:       agyPath,
		Format:     "agy",
		Ordinary:   true,
		LastAt:     now.Add(-15 * 24 * time.Hour).UnixMilli(),
	}

	n1, err := idx.indexSessionCandidate(context.Background(), sp.db, c1, 0, false)
	if err != nil || n1 != 3 {
		t.Fatalf("index c1: want 3 docs (user+tool+assistant), got n=%d err=%v", n1, err)
	}
	n2, err := idx.indexSessionCandidate(context.Background(), sp.db, c2, 0, false)
	if err != nil || n2 != 2 {
		t.Fatalf("index c2: want 2 docs, got n=%d err=%v", n2, err)
	}

	// Re-indexing unchanged file is a fast no-op.
	again, err := idx.indexSessionCandidate(context.Background(), sp.db, c1, 0, false)
	if err != nil || again != 0 {
		t.Fatalf("re-index unchanged c1: want 0 docs, got n=%d err=%v", again, err)
	}

	// 1. Cross-session search matches both Claude and Agy.
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "Retry-After",
	})
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if res.Total != 3 || len(res.Results) != 3 {
		t.Fatalf("want 3 Retry-After hits across 2 sessions, got total=%d results=%+v", res.Total, res.Results)
	}
	if res.Coverage.IndexedSessions != 2 || res.Coverage.MatchedSessions != 2 {
		t.Fatalf("unexpected coverage: %+v", res.Coverage)
	}

	// 2. Engine filter (agy only).
	agyRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:  "Retry-After",
		Engine: "agy",
	})
	if err != nil || len(agyRes.Results) != 1 || agyRes.Results[0].Kind != "agy" {
		t.Fatalf("engine filter failed: err=%v res=%+v", err, agyRes)
	}

	// 3. Role filter (tool only).
	toolRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "Retry-After",
		Role:  "tool",
	})
	if err != nil || len(toolRes.Results) != 1 || toolRes.Results[0].Role != "tool" || toolRes.Results[0].ToolName != "Bash" {
		t.Fatalf("role filter failed: err=%v res=%+v", err, toolRes)
	}

	// 4. Time filter (today excludes 15-day-old agy session).
	todayRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "Retry-After",
		Since: "today",
	})
	if err != nil || len(todayRes.Results) != 2 {
		t.Fatalf("since=today filter failed: want 2, got err=%v len=%d", err, len(todayRes.Results))
	}

	// 5. Session filter + CJK bigram search.
	cjkRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:   "幂等重试",
		Session: c1.SessionKey,
	})
	if err != nil || len(cjkRes.Results) < 1 {
		t.Fatalf("CJK + session filter failed: err=%v res=%+v", err, cjkRes)
	}

	// 6. Case-sensitive search.
	csMiss, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "retry-after",
		CaseSensitive: true,
	})
	if err != nil || len(csMiss.Results) != 0 {
		t.Fatalf("case-sensitive search should miss wrong case, got err=%v len=%d", err, len(csMiss.Results))
	}

	// 7. Incremental append adds new turn and becomes searchable immediately.
	f, err := os.OpenFile(claudePath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"补充验证 unique_incremental_marker_99"}}`+"\n", todayISO))
	f.Close()

	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, c1, 0, false); err != nil {
		t.Fatalf("incremental reindex: %v", err)
	}
	incRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "unique_incremental_marker_99",
	})
	if err != nil || len(incRes.Results) != 1 {
		t.Fatalf("incremental turn not found: err=%v res=%+v", err, incRes)
	}

	// 8. Deletion fence removes all indexed docs + state for archived/deleted session.
	if err := deleteSessionSearchDocs(sp.db, c2.SessionKey); err != nil {
		t.Fatalf("deleteSessionSearchDocs: %v", err)
	}
	afterDel, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "40P01",
	})
	if err != nil || len(afterDel.Results) != 0 {
		t.Fatalf("deleted session still searchable: err=%v res=%+v", err, afterDel)
	}
}

func TestSessionSearchLargeFileIncrementalAppendAndOversizedToolOutput(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	// Create a >2 MiB log so incremental indexing takes the offset-append path,
	// plus an oversized 100 KiB tool output to confirm head+tail preservation.
	p := filepath.Join(t.TempDir(), "large.jsonl")
	var buf bytes.Buffer
	filler := strings.Repeat("alpha beta gamma delta epsilon ", 200) // ~6 KiB per line
	for i := 0; i < 360; i++ {                                        // ~2.2 MiB total
		line, _ := json.Marshal(map[string]any{
			"type":      "assistant",
			"timestamp": now,
			"message": map[string]any{
				"id": fmt.Sprintf("m%d", i),
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("turn-%d %s", i, filler)},
				},
			},
		})
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	cand := sessionIndexCandidate{
		SessionKey: "local:claude:large",
		Kind:       "claude",
		SessionID:  "large",
		SourceType: "pane",
		PaneID:     "p-large",
		Title:      "large log",
		Cwd:        "/projects/large",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatalf("initial large index: %v", err)
	}
	stBefore, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok || stBefore.IndexedOffset <= searchSessionSmallRescanBytes {
		t.Fatalf("expected offset > 2MiB, got ok=%v st=%+v err=%v", ok, stBefore, err)
	}

	// Append a tool call with a 100 KiB output containing a tail error token.
	bigToolOut := "HEAD_OK_LINE\n" + strings.Repeat("stdout padding line 0123456789\n", 3300) + "TAIL_FATAL_TOKEN_8899\n"
	toolCallLine, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now,
		"message": map[string]any{
			"id": "m-tool",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-big", "name": "Bash", "input": map[string]any{"command": "run-big-test"}},
			},
		},
	})
	toolResLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": now,
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-big", "content": bigToolOut},
			},
		},
	})
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(append(toolCallLine, '\n'))
	_, _ = f.Write(append(toolResLine, '\n'))
	f.Close()

	added, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false)
	if err != nil {
		t.Fatalf("incremental append on large file: %v", err)
	}
	if added != 1 {
		t.Fatalf("expected only 1 newly appended tool doc indexed, got %d", added)
	}

	tailRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "TAIL_FATAL_TOKEN_8899",
	})
	if err != nil || len(tailRes.Results) != 1 || tailRes.Results[0].Role != "tool" {
		t.Fatalf("tail token of oversized tool output not indexed: err=%v res=%+v", err, tailRes)
	}
}

func TestSessionSearchConcurrentReadWriteAndHTTPAuth(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	p := writeTempJSONL(t, "conc.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"并发读写测试 concurrent_alpha"}}`, now),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"a1","content":[{"type":"text","text":"完成并发测试 concurrent_alpha"}]}}`, now),
	})
	cand := sessionIndexCandidate{
		SessionKey: "local:claude:conc",
		Kind:       "claude",
		SessionID:  "conc",
		SourceType: "pane",
		PaneID:     "p-conc",
		Title:      "并发测试",
		Cwd:        "/projects/conc",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatal(err)
	}

	// Concurrent reads and writes under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "concurrent_alpha"})
				if err != nil {
					t.Errorf("concurrent SearchSessions error: %v", err)
					return
				}
				if len(res.Results) < 1 {
					t.Errorf("expected >= 1 hit, got 0")
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 5; j++ {
			_, _ = idx.indexSessionCandidate(context.Background(), sp.db, cand, 20*time.Millisecond, true)
		}
	}()
	wg.Wait()

	// HTTP endpoint auth & Cache-Control checks.
	reqBody, _ := json.Marshal(sessionSearchRequest{Query: "concurrent_alpha"})
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/search/sessions", bytes.NewReader(reqBody))
	unauthRec := httptest.NewRecorder()
	srv.searchSessionsAuth(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d", unauthRec.Code)
	}

	authReq := httptest.NewRequest(http.MethodPost, "/api/search/sessions", bytes.NewReader(reqBody))
	authReq.Header.Set("Authorization", "Bearer "+srv.token)
	authRec := httptest.NewRecorder()
	srv.searchSessionsAuth(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("want 200 with master token, got %d body=%s", authRec.Code, authRec.Body.String())
	}
	if got := authRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("want Cache-Control: no-store, got %q", got)
	}
	var parsed sessionSearchResponse
	if err := json.Unmarshal(authRec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if parsed.Total != 2 || len(parsed.Results) != 2 {
		t.Fatalf("want 2 hits via HTTP, got %+v", parsed)
	}
}
