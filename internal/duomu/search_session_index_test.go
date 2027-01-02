package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// skipAliasShell keeps srv from asking the account's login shell for its aliases.
// It would do so in the background, and a shell that starts after the test may
// still write its files, such as .zcompdump, into a HOME that is being removed.
func skipAliasShell(srv *Server) {
	srv.aliases.put("", aliasReport{}, nil)
}

func newTestSessionSearchServer(t *testing.T) (*Server, *Super) {
	t.Helper()
	dir := t.TempDir()
	// Isolate host agent directories so local ~/.codex / ~/.claude logs never
	// pollute deterministic session coverage counts in unit tests.
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude-home"))
	srv := &Server{token: "secret-test-token", home: dir}
	skipAliasShell(srv)
	sp, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("newSuper: %v", err)
	}
	srv.setSuper(sp)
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

	metadata, err := srv.SearchSessions(context.Background(), sessionSearchRequest{})
	if err != nil || len(metadata.Sessions) != 2 || len(metadata.Results) != 0 {
		t.Fatalf("empty search without browse should return metadata only: %+v, %v", metadata, err)
	}
	filter := sessionSearchRequest{Browse: true, Since: "today", Limit: 2}
	first, err := srv.SearchSessions(context.Background(), filter)
	if err != nil || first.Total != 3 || len(first.Results) != 2 || !first.HasMore || first.NextCursor == "" {
		t.Fatalf("first browse page: %+v, %v", first, err)
	}
	filter.Cursor = first.NextCursor
	second, err := srv.SearchSessions(context.Background(), filter)
	if err != nil || second.Total != 3 || len(second.Results) != 1 || second.HasMore {
		t.Fatalf("second browse page: %+v, %v", second, err)
	}
	for _, hit := range first.Results {
		if hit.DocID == second.Results[0].DocID {
			t.Fatalf("browse pages repeated %s", hit.DocID)
		}
	}
	filter.Role, filter.Cursor = "tool", ""
	tools, err := srv.SearchSessions(context.Background(), filter)
	if err != nil || tools.Total != 1 || len(tools.Results) != 1 || tools.Results[0].Role != "tool" {
		t.Fatalf("role-filtered browse: %+v, %v", tools, err)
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
	for i := 0; i < 360; i++ {                                       // ~2.2 MiB total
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

func TestSessionSearchIndexYieldAndPartialTrailingLine(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	// Part 1: Incomplete trailing line must NOT advance IndexedOffset past the
	// last complete '\n'-terminated line.
	line1 := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"first complete record alpha_one"}}`, now)
	line2 := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"a1","content":[{"type":"text","text":"second complete record alpha_two"}]}}`, now)
	partialLine3 := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"third half-written record`, now)
	restLine3 := ` alpha_three_complete"}}` + "\n"

	p := filepath.Join(t.TempDir(), "partial.jsonl")
	initialContent := line1 + "\n" + line2 + "\n" + partialLine3
	if err := os.WriteFile(p, []byte(initialContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cand := sessionIndexCandidate{
		SessionKey: "|claude|partial-1",
		Kind:       "claude",
		SessionID:  "partial-1",
		SourceType: "pane",
		PaneID:     "p-partial",
		Title:      "partial line test",
		Cwd:        "/projects/partial",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("initial partial index: %v", err)
	}
	wantCompleteBoundary := int64(len(line1) + 1 + len(line2) + 1)
	st, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("load state: ok=%v err=%v", ok, err)
	}
	if st.IndexedOffset != wantCompleteBoundary {
		t.Fatalf("IndexedOffset jumped into incomplete trailing line: got %d want %d (file size %d)", st.IndexedOffset, wantCompleteBoundary, len(initialContent))
	}

	// Finish writing line 3 and verify it gets indexed without skipping.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(restLine3)
	f.Close()

	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("resume after completing trailing line: %v", err)
	}
	res3, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "alpha_three_complete"})
	if err != nil || len(res3.Results) != 1 {
		t.Fatalf("completed trailing line was skipped! err=%v res=%+v", err, res3)
	}

	// Part 2: Foreground yield mid-scan must save an uncommitted safe boundary
	// and never skip messages when resuming.
	var yieldLines []string
	for i := 1; i <= 12; i++ {
		yieldLines = append(yieldLines, fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"yield_item_%02d payload"}}`, now, i))
	}
	p2 := writeTempJSONL(t, "yield.jsonl", yieldLines)
	cand2 := sessionIndexCandidate{
		SessionKey: "|claude|yield-1",
		Kind:       "claude",
		SessionID:  "yield-1",
		SourceType: "pane",
		PaneID:     "p-yield",
		Title:      "yield test",
		Cwd:        "/projects/yield",
		Path:       p2,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	doneFG := idx.beginForeground()
	_, yieldErr := idx.indexSessionCandidate(context.Background(), sp.db, cand2, 0, true, srv)
	doneFG()
	if !errors.Is(yieldErr, errSessionIndexYielded) {
		t.Fatalf("want errSessionIndexYielded when fg busy, got %v", yieldErr)
	}
	stYield, ok, _ := loadSessionSearchState(sp.db, cand2.SessionKey)
	if ok && stYield.IndexedOffset != 0 {
		t.Fatalf("yielding on first message must not advance offset past 0, got %d", stYield.IndexedOffset)
	}
	// Resume without foreground contention: all 12 items must be indexed.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand2, 0, true, srv); err != nil {
		t.Fatalf("resume after yield: %v", err)
	}
	for _, needle := range []string{"yield_item_01", "yield_item_06", "yield_item_12"} {
		r, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: needle})
		if err != nil || len(r.Results) != 1 {
			t.Fatalf("missing %s after yield resume: err=%v res=%+v", needle, err, r)
		}
	}
}

func TestSessionSearchLifecycleFenceArchiveAndPermanentDelete(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	key := sessionKey("", "claude", "fence-sess-1")
	p := writeTempJSONL(t, "fence.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"secret_lifecycle_token_777"}}`, now),
	})
	cand := sessionIndexCandidate{
		SessionKey: key,
		Kind:       "claude",
		SessionID:  "fence-sess-1",
		SourceType: "external",
		ExtID:      "claude-fence-1",
		Title:      "fence session",
		Cwd:        "/projects/fence",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// 1. Index normally and verify searchable.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatal(err)
	}
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "secret_lifecycle_token_777"})
	if err != nil || len(res.Results) != 1 {
		t.Fatalf("expected 1 hit before archive, got err=%v res=%+v", err, res)
	}

	// 2. Archive in session_lifecycle: session must remain searchable with Archived=true.
	if err := writeLocalArchive(context.Background(), sp.db, key, &sessionArchive{Name: "fence session", Cwd: "/projects/fence"}, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	resArchived, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "secret_lifecycle_token_777"})
	if err != nil || len(resArchived.Results) != 1 || resArchived.Coverage.IndexedSessions != 1 || !resArchived.Results[0].Archived {
		t.Fatalf("archived session should stay searchable with archived=true: err=%v res=%+v", err, resArchived)
	}
	if len(resArchived.Sessions) != 1 || !resArchived.Sessions[0].Archived {
		t.Fatalf("archived session option should carry archived=true: %+v", resArchived.Sessions)
	}

	// 3. Re-indexing an archived candidate preserves its index state (never physically deletes on archive).
	candArchived := cand
	candArchived.Archived = true
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, candArchived, 0, false, srv); err != nil {
		t.Fatalf("re-indexing archived candidate failed: %v", err)
	}
	if st, exists, _ := loadSessionSearchState(sp.db, key); !exists || !st.Archived {
		t.Fatalf("archived candidate state should persist with Archived=true, got exists=%v st=%+v", exists, st)
	}

	// 4. Permanent delete via removeArchiveMetadata must atomically clear search tables.
	var entryID string
	if err := sp.db.QueryRow(`SELECT id FROM session_lifecycle WHERE key=?`, key).Scan(&entryID); err != nil {
		t.Fatal(err)
	}
	entry := sessionLifecycle{
		Ended: Ended{ID: entryID, Kind: "claude", Session: "fence-sess-1"},
	}
	if err := srv.removeArchiveMetadata(context.Background(), entry); err != nil {
		t.Fatalf("removeArchiveMetadata: %v", err)
	}
	if _, exists, _ := loadSessionSearchState(sp.db, key); exists {
		t.Fatalf("removeArchiveMetadata left search_session_state row behind")
	}
	srv.markSessionSearchDeleted(key)
	// Even if a stale candidate retries after delete, the fence blocks write-back.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("deleted candidate fence: %v", err)
	}
	if _, exists, _ := loadSessionSearchState(sp.db, key); exists {
		t.Fatalf("deleted session was re-indexed after removeArchiveMetadata")
	}
}

func TestSessionSearchRemoteCacheAndUnboundedAccurateCounts(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)

	// 1. Seed 2 local sessions with mixed-case tokens (data-stays-local: Hub
	// indexes its own local sessions, never persisting remote machine bodies).
	now := time.Now()
	p1 := writeTempJSONL(t, "local-s1.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"Debug local_Host_Token_99 on local box"}}`, now.UTC().Format(time.RFC3339)),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"a1","content":[{"type":"text","text":"Fixed local_host_token_99 in handler"}]}}`, now.Add(time.Second).UTC().Format(time.RFC3339)),
	})
	p2 := writeTempJSONL(t, "local-s2.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"Check local_Host_Token_99 uppercase match"}}`, now.Add(2*time.Second).UTC().Format(time.RFC3339)),
	})
	idx := srv.getSessionIndexer()
	if n, err := idx.indexSessionCandidate(context.Background(), sp.db, sessionIndexCandidate{
		SessionKey: sessionKey("", "claude", "local-s1"),
		Kind:       "claude",
		SessionID:  "local-s1",
		SourceType: "pane",
		PaneID:     "w9:p1",
		Title:      "Local API fix",
		Cwd:        "/projects/api",
		Path:       p1,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.UnixMilli(),
	}, 0, false); err != nil || n != 2 {
		t.Fatalf("want 2 local docs indexed, got n=%d err=%v", n, err)
	}
	if n, err := idx.indexSessionCandidate(context.Background(), sp.db, sessionIndexCandidate{
		SessionKey: sessionKey("", "claude", "local-s2"),
		Kind:       "claude",
		SessionID:  "local-s2",
		SourceType: "external",
		ExtID:      "claude-local-2",
		Title:      "Local UI fix",
		Cwd:        "/projects/web",
		Path:       p2,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.Add(2 * time.Second).UnixMilli(),
	}, 0, false); err != nil || n != 1 {
		t.Fatalf("want 1 local doc indexed, got n=%d err=%v", n, err)
	}

	// 2. Insert 205 additional indexed local session state rows to verify
	// Coverage.IndexedSessions is NOT capped at the 200-option dropdown limit.
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	nowMS := time.Now().UnixMilli()
	for i := 0; i < 205; i++ {
		sk := fmt.Sprintf("|claude|bulk-%03d", i)
		if err := upsertSessionSearchStateTx(tx, sessionSearchStateRow{
			SessionKey: sk,
			Kind:       "claude",
			SessionID:  fmt.Sprintf("bulk-%03d", i),
			SourceType: "history",
			HistoryID:  fmt.Sprintf("h-%03d", i),
			Title:      fmt.Sprintf("Bulk Session %03d", i),
			Cwd:        "/projects/bulk",
			PathHash:   "bulk",
			Format:     "claude",
			DocCount:   1,
			LastMsgAt:  nowMS - int64(i*1000),
			UpdatedAt:  nowMS,
		}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Case-insensitive paged query: 3 total hits across 2 sessions, limit=2.
	page1, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query: "local_host_token_99",
		Limit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Sessions) != 200 {
		t.Fatalf("dropdown Sessions should cap at 200, got %d", len(page1.Sessions))
	}
	if page1.Coverage.IndexedSessions != 207 {
		t.Fatalf("Coverage.IndexedSessions must be exact 207 (unbounded), got %d", page1.Coverage.IndexedSessions)
	}
	if page1.Total != 3 || !page1.HasMore || page1.Coverage.MatchedSessions != 2 {
		t.Fatalf("page1 counts wrong: total=%d hasMore=%v matchedSess=%d", page1.Total, page1.HasMore, page1.Coverage.MatchedSessions)
	}

	// Last page (hasMore=false) MUST still report full matched_sessions=2 (not 1!).
	page2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:  "local_host_token_99",
		Limit:  2,
		Cursor: page1.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Results) != 1 || page2.HasMore {
		t.Fatalf("page2 expected 1 trailing result and hasMore=false, got len=%d hasMore=%v", len(page2.Results), page2.HasMore)
	}
	if page2.Total != 3 || page2.Coverage.MatchedSessions != 2 {
		t.Fatalf("last page matched_sessions drifted: total=%d matchedSess=%d", page2.Total, page2.Coverage.MatchedSessions)
	}

	// Case-sensitive paged query: only 2 of the 3 docs match "local_Host_Token_99" across 2 sessions.
	cs1, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "local_Host_Token_99",
		CaseSensitive: true,
		Limit:         1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs1.Total != 2 || !cs1.HasMore || cs1.Coverage.MatchedSessions != 2 || len(cs1.Results) != 1 {
		t.Fatalf("case-sensitive page 1 counts wrong: total=%d hasMore=%v matchedSess=%d len=%d", cs1.Total, cs1.HasMore, cs1.Coverage.MatchedSessions, len(cs1.Results))
	}
	cs2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "local_Host_Token_99",
		CaseSensitive: true,
		Limit:         1,
		Cursor:        cs1.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs2.Total != 2 || cs2.HasMore || cs2.Coverage.MatchedSessions != 2 || len(cs2.Results) != 1 {
		t.Fatalf("case-sensitive page 2 counts wrong: total=%d hasMore=%v matchedSess=%d len=%d", cs2.Total, cs2.HasMore, cs2.Coverage.MatchedSessions, len(cs2.Results))
	}
}

func TestSessionSearchNoDeadlockWithMarksAndSuperMu(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	key := sessionKey("", "claude", "deadlock-stress-1")
	p := writeTempJSONL(t, "deadlock.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"deadlock stress token alpha"}}`, now),
		fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"a1","content":[{"type":"text","text":"deadlock stress reply beta"}]}}`, now),
	})
	cand := sessionIndexCandidate{
		SessionKey: key,
		Kind:       "claude",
		SessionID:  "deadlock-stress-1",
		SourceType: "pane",
		PaneID:     "p-dl",
		Title:      "deadlock test",
		Cwd:        "/projects/dl",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	const iters = 80
	var done1, done2, done3, done4 atomic.Int32
	var errCount atomic.Int32

	// Worker 1: repeatedly indexes (opens SQLite tx).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters && ctx.Err() == nil; i++ {
			if _, err := idx.indexSessionCandidate(ctx, sp.db, cand, 0, false, srv); err != nil && !errors.Is(err, errSessionIndexIneligible) {
				errCount.Add(1)
			}
			done1.Add(1)
		}
	}()

	// Worker 2: holds Super.mu while writing SQLite DB (Super.mu -> DB order).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters && ctx.Err() == nil; i++ {
			sp.mu.Lock()
			if _, err := sp.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES('dl_probe',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, fmt.Sprintf("%d", i)); err != nil {
				errCount.Add(1)
			}
			sp.mu.Unlock()
			done2.Add(1)
		}
	}()

	// Worker 3: holds marks.Lock while toggling archive in SQLite DB (marks.Lock -> DB order).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters && ctx.Err() == nil; i++ {
			srv.marks.Lock()
			tx, err := sp.db.BeginTx(ctx, nil)
			if err != nil {
				errCount.Add(1)
			} else {
				at := int64(0)
				if i%2 == 0 {
					at = time.Now().UnixMilli()
				}
				if err := writeLocalArchive(ctx, tx, key, &sessionArchive{Name: "dl"}, at); err != nil {
					errCount.Add(1)
				}
				if at > 0 {
					if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
						errCount.Add(1)
					}
				}
				if err := tx.Commit(); err != nil {
					errCount.Add(1)
				}
				srv.lifecycleVersion.Add(1)
			}
			srv.marks.Unlock()
			done3.Add(1)
		}
	}()

	// Worker 4: concurrent SearchSessions queries.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters && ctx.Err() == nil; i++ {
			if _, err := srv.SearchSessions(ctx, sessionSearchRequest{Query: "deadlock"}); err != nil {
				errCount.Add(1)
			}
			done4.Add(1)
		}
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("deadlock detected: concurrent indexing, Super.mu->DB, and marks.Lock->DB timed out")
	}
	if done1.Load() != iters || done2.Load() != iters || done3.Load() != iters || done4.Load() != iters {
		t.Fatalf("incomplete stress iterations: got (%d,%d,%d,%d) want %d each", done1.Load(), done2.Load(), done3.Load(), done4.Load(), iters)
	}
	if errCount.Load() != 0 {
		t.Fatalf("unexpected DB/index errors during deadlock stress test: %d", errCount.Load())
	}
}

func TestSessionSearchCrossBatchToolResultAndMidScanYield(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	// Part A: Pass 1 indexes tool_use before tool_result is written.
	// Pass 2 appends tool_result and must pair & index the tool output.
	toolCallLine, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now,
		"message": map[string]any{
			"id": "m-cb-1",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-cross-batch", "name": "Bash", "input": map[string]any{"command": "go test ./pkg"}},
			},
		},
	})
	toolResultLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": now,
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-cross-batch", "content": "CROSS_BATCH_RESULT_TOKEN_99 PASS"},
			},
		},
	})
	p := filepath.Join(t.TempDir(), "cross-batch.jsonl")
	if err := os.WriteFile(p, append(toolCallLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	cand := sessionIndexCandidate{
		SessionKey: "|claude|cross-batch-1",
		Kind:       "claude",
		SessionID:  "cross-batch-1",
		SourceType: "pane",
		PaneID:     "p-cb",
		Title:      "cross batch tool",
		Cwd:        "/projects/cb",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("pass 1 tool_use: %v", err)
	}
	// Append tool_result in batch 2.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(append(toolResultLine, '\n'))
	f.Close()

	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("pass 2 tool_result: %v", err)
	}
	singleRes, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: "CROSS_BATCH_RESULT_TOKEN_99"})
	if err != nil || len(singleRes.Hits) != 1 {
		t.Fatalf("single-session search missed cross-batch tool result: err=%v res=%+v", err, singleRes)
	}
	crossRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "CROSS_BATCH_RESULT_TOKEN_99"})
	if err != nil || len(crossRes.Results) != 1 {
		t.Fatalf("cross-session index missed cross-batch tool result: err=%v res=%+v", err, crossRes)
	}

	// Part A2: Unresolved tool_use followed by 65 distinct assistant records
	// (exceeding maxBufferedWalkMsgs=64), indexed in Pass 1, then tool_result
	// appended in Pass 2. Both single-session search/context and cross-session
	// search MUST find the delayed tool result.
	var delayedLines []string
	delayedCall, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now,
		"message": map[string]any{
			"id": "m-del-call",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-delayed-65", "name": "Bash", "input": map[string]any{"command": "long-job --async"}},
			},
		},
	})
	delayedLines = append(delayedLines, string(delayedCall))
	for i := 1; i <= 65; i++ {
		msgLine, _ := json.Marshal(map[string]any{
			"type":      "assistant",
			"timestamp": now,
			"message": map[string]any{
				"id": fmt.Sprintf("m-del-inter-%02d", i),
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("intervening progress message #%d", i)},
				},
			},
		})
		delayedLines = append(delayedLines, string(msgLine))
	}
	pDelay := filepath.Join(t.TempDir(), "delayed-65.jsonl")
	if err := os.WriteFile(pDelay, []byte(strings.Join(delayedLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	candDelay := sessionIndexCandidate{
		SessionKey: "|claude|delayed-65-1",
		Kind:       "claude",
		SessionID:  "delayed-65-1",
		SourceType: "pane",
		PaneID:     "p-d65",
		Title:      "delayed 65 tool",
		Cwd:        "/projects/d65",
		Path:       pDelay,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, candDelay, 0, false, srv); err != nil {
		t.Fatalf("pass 1 delayed-65: %v", err)
	}
	delayedResLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": now,
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-delayed-65", "content": "DELAYED_65_INTERVENING_RESULT_TOKEN OK"},
			},
		},
	})
	fd, err := os.OpenFile(pDelay, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fd.Write(append(delayedResLine, '\n'))
	fd.Close()

	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, candDelay, 0, false, srv); err != nil {
		t.Fatalf("pass 2 delayed-65: %v", err)
	}
	singleDelay, err := searchTranscriptFile(context.Background(), pDelay, "claude", true, transcriptSearchRequest{Query: "DELAYED_65_INTERVENING_RESULT_TOKEN"})
	if err != nil || len(singleDelay.Hits) != 1 {
		t.Fatalf("single-session search missed delayed tool result after 65 assistant records: err=%v res=%+v", err, singleDelay)
	}
	ctxDelay, err := readTranscriptContext(context.Background(), pDelay, "claude", true, transcriptSearchRequest{
		Around: &singleDelay.Hits[0].Loc,
		Query:  "DELAYED_65_INTERVENING_RESULT_TOKEN",
	})
	if err != nil || len(ctxDelay.Items) == 0 || !strings.Contains(ctxDelay.Items[0].ToolOut, "DELAYED_65_INTERVENING_RESULT_TOKEN") {
		t.Fatalf("context reader missed delayed tool output after 65 records: err=%v items=%+v", err, ctxDelay.Items)
	}
	crossDelay, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "DELAYED_65_INTERVENING_RESULT_TOKEN"})
	if err != nil || len(crossDelay.Results) != 1 {
		t.Fatalf("cross-session search missed delayed tool result after 65 assistant records: err=%v res=%+v", err, crossDelay)
	}

	// Part B: Mid-scan yield after committing some messages must resume without skipping any message.
	var midLines []string
	for i := 1; i <= 250; i++ {
		midLines = append(midLines, fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"mid_yield_token_%03d %s"}}`, now, i, strings.Repeat("pad ", 20)))
	}
	pMid := writeTempJSONL(t, "mid-yield.jsonl", midLines)
	candMid := sessionIndexCandidate{
		SessionKey: "|claude|mid-yield-1",
		Kind:       "claude",
		SessionID:  "mid-yield-1",
		SourceType: "pane",
		PaneID:     "p-my",
		Title:      "mid yield",
		Cwd:        "/projects/my",
		Path:       pMid,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	// Run with a tiny 1ms budget so it yields mid-scan after committing >0 docs, then resume to completion.
	for step := 0; step < 50; step++ {
		_, err := idx.indexSessionCandidate(context.Background(), sp.db, candMid, 1*time.Millisecond, false, srv)
		if err == nil {
			break
		}
		if !errors.Is(err, errSessionIndexYielded) {
			t.Fatalf("unexpected error during sliced mid-yield indexing: %v", err)
		}
	}
	// Finish with full budget in case 50x1ms wasn't enough on a slow runner.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, candMid, 0, false, srv); err != nil {
		t.Fatalf("final resume: %v", err)
	}
	for _, want := range []string{"mid_yield_token_001", "mid_yield_token_100", "mid_yield_token_101", "mid_yield_token_250"} {
		r, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: want})
		if err != nil || len(r.Results) != 1 {
			t.Fatalf("mid-scan yield dropped %s: err=%v res=%+v", want, err, r)
		}
	}
}

func TestSessionSearchRemotePatchStreamAndZeroOffset(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)

	// 1. Verify valid byte offset 0 is preserved on a local transcript (never rewritten to 1).
	now := time.Now()
	p0 := writeTempJSONL(t, "zero-off.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"ZERO_OFFSET_FIRST_RECORD_TOKEN"}}`, now.UTC().Format(time.RFC3339)),
	})
	if n, err := srv.getSessionIndexer().indexSessionCandidate(context.Background(), sp.db, sessionIndexCandidate{
		SessionKey: sessionKey("", "claude", "local-zero-off"),
		Kind:       "claude",
		SessionID:  "local-zero-off",
		SourceType: "external",
		ExtID:      "claude-zero",
		Title:      "Zero Offset Session",
		Cwd:        "/projects/zero",
		Path:       p0,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.UnixMilli(),
	}, 0, false); err != nil || n != 1 {
		t.Fatalf("index local zero-offset session: n=%d err=%v", n, err)
	}
	zRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "ZERO_OFFSET_FIRST_RECORD_TOKEN"})
	if err != nil || len(zRes.Results) != 1 {
		t.Fatalf("expected 1 hit for offset 0 local record, got err=%v res=%+v", err, zRes)
	}
	if zRes.Results[0].Loc.At != 0 {
		t.Fatalf("valid offset 0 was overwritten: got %d want 0", zRes.Results[0].Loc.At)
	}

	// 2. Under node-local FTS5 (data-stays-local), tapRemoteChatSearchIndex must
	// forward the SSE stream untouched without persisting remote transcript text into Hub DB.
	ssePayload := "event: patch\ndata: {\"generation\":\"gen-patch-1\",\"base\":0,\"from\":0,\"msgs\":[{\"kind\":\"assistant\",\"text\":\"REMOTE_SSE_MUST_STAY_LOCAL_TOKEN\"}]}\n\n"
	req := httptest.NewRequest(http.MethodGet, "/api/panes/w8:p1@devbox-remote/chat", nil)
	tap := srv.tapRemoteChatSearchIndex(context.Background(), io.NopCloser(strings.NewReader(ssePayload)), req, "devbox-remote")
	outBytes, err := io.ReadAll(tap)
	_ = tap.Close()
	if err != nil || string(outBytes) != ssePayload {
		t.Fatalf("tap mutated SSE stream: err=%v len=%d/%d", err, len(outBytes), len(ssePayload))
	}
	var leaked int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE body LIKE '%REMOTE_SSE_MUST_STAY_LOCAL_TOKEN%'`).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("remote SSE transcript leaked %d docs into Hub DB", leaked)
	}
}

func TestSessionSearchOversized8MiBSidechainHidden(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	pad8M := strings.Repeat("B", maxWalkLineBytes-32)
	sidechainLine := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-21T02:00:00Z","message":{"id":"sc-cross","content":[{"type":"text","text":"%s CROSS_8M_SIDECHAIN_SECRET"}]},"isSidechain":true}`, pad8M)
	visibleLine := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-21T02:00:01Z","message":{"id":"vis-cross","content":[{"type":"text","text":"%s CROSS_8M_VISIBLE_TAIL"}]}}`, pad8M)
	p := writeTempJSONL(t, "cross-8m.jsonl", []string{sidechainLine, visibleLine})
	cand := sessionIndexCandidate{
		SessionKey: "|claude|cross-8m-1",
		Kind:       "claude",
		SessionID:  "cross-8m-1",
		SourceType: "pane",
		PaneID:     "p-8m",
		Title:      "cross 8m",
		Cwd:        "/projects/8m",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("index cross-8m failed: %v", err)
	}
	secRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "CROSS_8M_SIDECHAIN_SECRET"})
	if err != nil || len(secRes.Results) != 0 {
		t.Fatalf("cross-session index leaked >8MiB sidechain secret: err=%v res=%+v", err, secRes)
	}
	visRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "CROSS_8M_VISIBLE_TAIL"})
	if err != nil || len(visRes.Results) != 1 {
		t.Fatalf("cross-session index missed >8MiB visible tail: err=%v res=%+v", err, visRes)
	}
}

func TestSessionSearchOversized10MiBMiddleSidechainHidden(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	pad7M := strings.Repeat("C", 7<<20)
	pad3M := strings.Repeat("D", 3<<20)

	midSidechain := fmt.Sprintf(
		`{"type":"assistant","timestamp":"2026-12-21T04:10:00Z","message":{"id":"sc-cross-10m","content":[{"type":"text","text":"CROSS_10M_MID_SIDECHAIN_SECRET %s"}]},"isSidechain":true,"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	visible10M := fmt.Sprintf(
		`{"type":"assistant","timestamp":"2026-12-21T04:10:01Z","message":{"id":"vis-cross-10m","content":[{"type":"text","text":"CROSS_10M_VISIBLE_HEAD %s CROSS_10M_VISIBLE_TAIL"}]},"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	p := writeTempJSONL(t, "cross-10m-mid.jsonl", []string{midSidechain, visible10M})
	cand := sessionIndexCandidate{
		SessionKey: "|claude|cross-10m-mid-1",
		Kind:       "claude",
		SessionID:  "cross-10m-mid-1",
		SourceType: "pane",
		PaneID:     "p-10m",
		Title:      "cross 10m mid",
		Cwd:        "/projects/10m",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("index cross-10m-mid failed: %v", err)
	}
	secRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "CROSS_10M_MID_SIDECHAIN_SECRET"})
	if err != nil || len(secRes.Results) != 0 {
		t.Fatalf("cross-session index leaked 10MiB mid-record sidechain: err=%v res=%+v", err, secRes)
	}
	for _, want := range []string{"CROSS_10M_VISIBLE_HEAD", "CROSS_10M_VISIBLE_TAIL"} {
		visRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: want})
		if err != nil || len(visRes.Results) != 1 {
			t.Fatalf("cross-session index missed 10MiB visible token %s: err=%v res=%+v", want, err, visRes)
		}
	}
}

func TestSessionSearchDelayedToolYieldAndResumeSQLite(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now().UTC().Format(time.RFC3339)

	// Build 1 unresolved tool_use + 65 distinct assistant records.
	var lines []string
	callLine, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": now,
		"message": map[string]any{
			"id": "m-yield-call",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-yield-delayed", "name": "Bash", "input": map[string]any{"command": "run-delayed-job"}},
			},
		},
	})
	lines = append(lines, string(callLine))
	for i := 1; i <= 65; i++ {
		msgLine, _ := json.Marshal(map[string]any{
			"type":      "assistant",
			"timestamp": now,
			"message": map[string]any{
				"id": fmt.Sprintf("m-yield-inter-%02d", i),
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("yield intervening message #%d", i)},
				},
			},
		})
		lines = append(lines, string(msgLine))
	}
	p := filepath.Join(t.TempDir(), "delayed-yield-resume.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cand := sessionIndexCandidate{
		SessionKey: "|claude|delayed-yield-1",
		Kind:       "claude",
		SessionID:  "delayed-yield-1",
		SourceType: "pane",
		PaneID:     "p-dy",
		Title:      "delayed yield resume",
		Cwd:        "/projects/dy",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     time.Now().UnixMilli(),
	}

	// Pass 1: full index of initial 66 lines must persist 1 pending tool in SQLite.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("pass 1 failed: %v", err)
	}
	st1, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("load state after pass 1: ok=%v err=%v", ok, err)
	}
	pending1 := decodePendingWalkTools(st1.PendingTools)
	if len(pending1) != 1 || pending1[0].CallID != "tu-yield-delayed" {
		t.Fatalf("expected 1 persisted pending tool after pass 1, got %+v", pending1)
	}

	// Append the delayed tool_result line.
	resLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": now,
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-yield-delayed", "content": "DELAYED_YIELD_REPLAY_TOKEN_777 PASS"},
			},
		},
	})
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(append(resLine, '\n'))
	f.Close()

	// Part A: Direct walkTranscriptWithState rejection on the delayed update must
	// preserve the pending tool stub at the exact resume boundary and replay cleanly.
	rejectState := &walkTranscriptState{PendingTools: pending1}
	resumeOff, err := walkTranscriptWithState(context.Background(), p, "claude", st1.IndexedOffset, 0, true, true, rejectState, func(wm walkedMessage) bool {
		if wm.Update {
			return false // reject/yield right on the delayed tool update
		}
		return true
	})
	if err != nil {
		t.Fatalf("direct reject walk failed: %v", err)
	}
	if resumeOff != st1.IndexedOffset {
		t.Fatalf("direct reject resume offset moved: got %d want %d", resumeOff, st1.IndexedOffset)
	}
	if len(rejectState.PendingTools) != 1 {
		t.Fatalf("direct reject lost pending tool: got %d want 1 (%+v)", len(rejectState.PendingTools), rejectState.PendingTools)
	}
	replayed := 0
	replayState := &walkTranscriptState{PendingTools: rejectState.PendingTools}
	if _, err := walkTranscriptWithState(context.Background(), p, "claude", resumeOff, 0, true, true, replayState, func(wm walkedMessage) bool {
		if wm.Update && strings.Contains(wm.ToolOutput, "DELAYED_YIELD_REPLAY_TOKEN_777") {
			replayed++
		}
		return true
	}); err != nil {
		t.Fatalf("direct replay walk failed: %v", err)
	}
	if replayed != 1 || len(replayState.PendingTools) != 0 {
		t.Fatalf("direct replay failed: replayed=%d remainingPending=%d", replayed, len(replayState.PendingTools))
	}

	// Part B: End-to-end SQLite indexSessionCandidate yield with 1ns budget right on
	// the delayed tool update MUST preserve pending_tools=1 in SQLite, and the next
	// unbounded resume pass MUST index the delayed tool result (single=1, cross=1).
	_, yieldErr := idx.indexSessionCandidate(context.Background(), sp.db, cand, 1*time.Nanosecond, false, srv)
	if !errors.Is(yieldErr, errSessionIndexYielded) {
		t.Fatalf("expected errSessionIndexYielded on 1ns budget, got %v", yieldErr)
	}
	st2, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok {
		t.Fatalf("load state after yield: ok=%v err=%v", ok, err)
	}
	pending2 := decodePendingWalkTools(st2.PendingTools)
	if st2.IndexedOffset != st1.IndexedOffset || len(pending2) != 1 {
		t.Fatalf("SQLite yield corrupted checkpoint: offset=%d (want %d) pending=%+v (want 1)", st2.IndexedOffset, st1.IndexedOffset, pending2)
	}

	// Pass 3: unbounded resume must replay and commit the delayed tool result.
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false, srv); err != nil {
		t.Fatalf("pass 3 resume failed: %v", err)
	}
	st3, ok, err := loadSessionSearchState(sp.db, cand.SessionKey)
	if err != nil || !ok || len(decodePendingWalkTools(st3.PendingTools)) != 0 {
		t.Fatalf("expected pending_tools cleared after pass 3, got ok=%v err=%v pending=%q", ok, err, st3.PendingTools)
	}
	singleRes, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: "DELAYED_YIELD_REPLAY_TOKEN_777"})
	if err != nil || len(singleRes.Hits) != 1 {
		t.Fatalf("single-session search missed delayed result: err=%v res=%+v", err, singleRes)
	}
	crossRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "DELAYED_YIELD_REPLAY_TOKEN_777"})
	if err != nil || len(crossRes.Results) != 1 {
		t.Fatalf("cross-session search missed delayed result after yield+resume: err=%v res=%+v", err, crossRes)
	}
}

func TestSessionSearchExternalCanonicalRefAndLegacyCompat(t *testing.T) {
	if got := canonicalSessionRef("external", "", "codex-ext-1", ""); got != "#/x/codex-ext-1" {
		t.Fatalf("canonicalSessionRef(external) = %q, want #/x/codex-ext-1", got)
	}
	if got := canonicalSessionRef("", "", "codex-ext-2", ""); got != "#/x/codex-ext-2" {
		t.Fatalf("canonicalSessionRef(fallback external) = %q, want #/x/codex-ext-2", got)
	}

	srv, sp := newTestSessionSearchServer(t)
	idx := srv.getSessionIndexer()
	now := time.Now()
	p := writeTempJSONL(t, "ext-route.jsonl", []string{
		fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"external_route_token_alpha"}}`, now.UTC().Format(time.RFC3339)),
	})
	cand := sessionIndexCandidate{
		SessionKey: "local:claude:ext-route-1",
		Kind:       "claude",
		SessionID:  "ext-route-1",
		SourceType: "external",
		ExtID:      "claude-ext-42",
		Title:      "external route test",
		Cwd:        "/projects/demo",
		Path:       p,
		Format:     "claude",
		Ordinary:   true,
		LastAt:     now.UnixMilli(),
	}
	if _, err := idx.indexSessionCandidate(context.Background(), sp.db, cand, 0, false); err != nil {
		t.Fatalf("index external candidate: %v", err)
	}

	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "external_route_token_alpha"})
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].SessionRef != "#/x/claude-ext-42" {
		t.Fatalf("fresh external hit session_ref = %+v, want #/x/claude-ext-42", res.Results)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionRef != "#/x/claude-ext-42" {
		t.Fatalf("fresh external session option session_ref = %+v, want #/x/claude-ext-42", res.Sessions)
	}

	// Simulate an already-indexed DB row carrying the legacy "#/e/" route prefix.
	legacyRoute, _ := json.Marshal(sessionSearchRoute{
		Scope:      searchScopeSession,
		SessionKey: cand.SessionKey,
		SessionRef: "#/e/claude-ext-42",
		SourceType: "external",
		ExtID:      "claude-ext-42",
		Kind:       "claude",
		Session:    "ext-route-1",
		Title:      "external route test",
		Role:       "user",
		Turn:       1,
		At:         now.UnixMilli(),
	})
	if _, err := sp.db.Exec(`UPDATE search_docs SET route_json = ? WHERE doc_id = ?`, string(legacyRoute), res.Results[0].DocID); err != nil {
		t.Fatalf("seed legacy route_json: %v", err)
	}
	legacyRes, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "external_route_token_alpha"})
	if err != nil {
		t.Fatalf("SearchSessions legacy: %v", err)
	}
	if len(legacyRes.Results) != 1 || legacyRes.Results[0].SessionRef != "#/x/claude-ext-42" {
		t.Fatalf("legacy external hit session_ref = %+v, want normalized #/x/claude-ext-42", legacyRes.Results)
	}
}

func TestSessionSearchCaseSensitiveCancelAndTotalCap(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	now := time.Now().UnixMilli()

	// Seed 1,050 indexed session_turn docs matching high-frequency token "Err"
	// so case-sensitive search exercises streaming scan, cancellation, and cap.
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const totalDocs = 1050
	for i := 0; i < totalDocs; i++ {
		sessKey := fmt.Sprintf("local:claude:bulk-%d", i%5)
		route, _ := json.Marshal(sessionSearchRoute{
			Scope:      searchScopeSession,
			SessionKey: sessKey,
			SessionRef: fmt.Sprintf("#/p/p-bulk-%d", i%5),
			SourceType: "pane",
			PaneID:     fmt.Sprintf("p-bulk-%d", i%5),
			Kind:       "claude",
			Title:      "bulk session",
			Role:       "assistant",
			Turn:       i + 1,
			At:         now - int64(i)*1000,
		})
		d := searchDoc{
			DocID:     fmt.Sprintf("st:%s:%d:0", sessKey, i),
			Kind:      searchKindSessionTurn,
			Title:     "bulk session",
			Meta:      "claude assistant",
			Body:      fmt.Sprintf("Handling Err timeout case #%d in worker loop", i),
			RouteJSON: string(route),
			TS:        now - int64(i)*1000,
			Boost:     1.0,
		}.withHash()
		if err := upsertSearchDoc(tx, d); err != nil {
			_ = tx.Rollback()
			t.Fatalf("upsertSearchDoc %d: %v", i, err)
		}
	}
	for s := 0; s < 5; s++ {
		sessKey := fmt.Sprintf("local:claude:bulk-%d", s)
		if _, err := tx.Exec(`INSERT INTO search_session_state(session_key,machine,kind,session_id,source_type,pane_id,title,cwd,path_hash,format,generation,indexed_offset,last_turn,doc_count,last_msg_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			sessKey, "", "claude", fmt.Sprintf("bulk-%d", s), "pane", fmt.Sprintf("p-bulk-%d", s),
			"bulk session", "/projects/bulk", fmt.Sprintf("h%d", s), "claude", "g1", 100, totalDocs/5, totalDocs/5, now, now); err != nil {
			_ = tx.Rollback()
			t.Fatalf("insert session state %d: %v", s, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 1. Cancelled context must abort immediately and not return a successful scan.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := srv.SearchSessions(canceledCtx, sessionSearchRequest{
		Query:         "Err",
		CaseSensitive: true,
		Limit:         40,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled SearchSessions err = %v, want context.Canceled", err)
	}

	// Single SQLite connection must be immediately usable right after cancellation.
	var one int
	if err := sp.db.QueryRowContext(context.Background(), `SELECT 1`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("SQLite connection unavailable after cancel: one=%d err=%v", one, err)
	}

	// 2. Large case-sensitive result set must cap exact total at 1000 with total_capped=true
	// while still returning a full page and valid pagination cursor.
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "Err",
		CaseSensitive: true,
		Limit:         40,
	})
	if err != nil {
		t.Fatalf("SearchSessions capped: %v", err)
	}
	if len(res.Results) != 40 || !res.HasMore || res.NextCursor == "" {
		t.Fatalf("unexpected first page: len=%d hasMore=%v cursor=%q", len(res.Results), res.HasMore, res.NextCursor)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Total       int  `json:"total"`
		TotalCapped bool `json:"total_capped"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Total != 1000 || !wire.TotalCapped {
		t.Fatalf("large case-sensitive total = %d total_capped = %v, want 1000 and true (json=%s)", wire.Total, wire.TotalCapped, string(raw))
	}

	// 3. Page 2 via NextCursor returns the next 40 distinct hits cleanly.
	page2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "Err",
		CaseSensitive: true,
		Limit:         40,
		Cursor:        res.NextCursor,
	})
	if err != nil {
		t.Fatalf("SearchSessions page 2: %v", err)
	}
	if len(page2.Results) != 40 || !page2.HasMore || !page2.TotalCapped || page2.Total != 1000 {
		t.Fatalf("unexpected page 2: len=%d hasMore=%v capped=%v total=%d", len(page2.Results), page2.HasMore, page2.TotalCapped, page2.Total)
	}
	if page2.Results[0].DocID == res.Results[0].DocID {
		t.Fatalf("page 2 repeated page 1 first doc %q", page2.Results[0].DocID)
	}

	// 4. Mid-stream cancellation immediately stops scanning and releases the sole SQLite connection.
	streamCtx, streamCancel := context.WithCancel(context.Background())
	scanned := 0
	scanErr := sp.scanSearchRowsContext(streamCtx,
		`SELECT doc_id,kind,title,body,meta,route_json,ts,boost,1.0 AS rank FROM search_docs WHERE kind = 'session_turn'`,
		nil,
		func(searchRawRow) (bool, error) {
			scanned++
			if scanned == 5 {
				streamCancel()
			}
			return true, nil
		})
	if !errors.Is(scanErr, context.Canceled) {
		t.Fatalf("mid-stream cancel err = %v, want context.Canceled", scanErr)
	}
	if scanned > 6 {
		t.Fatalf("mid-stream cancel scanned %d rows, want <= 6", scanned)
	}
	if err := sp.db.QueryRowContext(context.Background(), `SELECT 1`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("SQLite connection blocked after mid-stream cancel: one=%d err=%v", one, err)
	}
}

func TestSessionSearchSparseCaseSensitiveBeyondCandidateWindow(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	now := time.Now().UnixMilli()

	// Seed 4,005 newer docs containing lowercase "err" plus 1 older doc containing
	// exact "Err" ranked past the 4,000-row window, plus >400 archived/blocked sessions
	// with a single unblocked match.
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	const noiseDocs = 4005
	sessKey := "local:claude:sparse-1"
	for i := 0; i < noiseDocs; i++ {
		ts := now - int64(i)*1000
		route, _ := json.Marshal(sessionSearchRoute{
			Scope:      searchScopeSession,
			SessionKey: sessKey,
			SessionRef: "#/p/p-sparse-1",
			SourceType: "pane",
			PaneID:     "p-sparse-1",
			Kind:       "claude",
			Title:      "sparse session",
			Role:       "assistant",
			Turn:       i + 1,
			At:         ts,
		})
		d := searchDoc{
			DocID:     fmt.Sprintf("st:%s:%d:0", sessKey, i),
			Kind:      searchKindSessionTurn,
			Title:     "sparse session",
			Meta:      "claude assistant",
			Body:      fmt.Sprintf("handling err case %d", i),
			RouteJSON: string(route),
			TS:        ts,
			Boost:     1.0,
		}.withHash()
		if err := upsertSearchDoc(tx, d); err != nil {
			_ = tx.Rollback()
			t.Fatalf("upsert noise %d: %v", i, err)
		}
	}
	// Exact uppercase match placed older than all 4,005 lowercase rows.
	exactTS := now - int64(noiseDocs+100)*1000
	exactRoute, _ := json.Marshal(sessionSearchRoute{
		Scope:      searchScopeSession,
		SessionKey: sessKey,
		SessionRef: "#/p/p-sparse-1",
		SourceType: "pane",
		PaneID:     "p-sparse-1",
		Kind:       "claude",
		Title:      "sparse session",
		Role:       "assistant",
		Turn:       noiseDocs + 1,
		At:         exactTS,
	})
	exactDoc := searchDoc{
		DocID:     fmt.Sprintf("st:%s:exact:0", sessKey),
		Kind:      searchKindSessionTurn,
		Title:     "sparse session",
		Meta:      "claude assistant",
		Body:      "exact needle Err found past candidate cap",
		RouteJSON: string(exactRoute),
		TS:        exactTS,
		Boost:     1.0,
	}.withHash()
	if err := upsertSearchDoc(tx, exactDoc); err != nil {
		_ = tx.Rollback()
		t.Fatalf("upsert exact: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO search_session_state(session_key,machine,kind,session_id,source_type,pane_id,title,cwd,path_hash,format,generation,indexed_offset,last_turn,doc_count,last_msg_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sessKey, "", "claude", "sparse-1", "pane", "p-sparse-1",
		"sparse session", "/projects/sparse", "h-sparse", "claude", "g1", 100, noiseDocs+1, noiseDocs+1, now, now); err != nil {
		_ = tx.Rollback()
		t.Fatalf("insert session state: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "Err",
		CaseSensitive: true,
		Limit:         40,
	})
	if err != nil {
		t.Fatalf("SearchSessions sparse exact: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].DocID != exactDoc.DocID {
		t.Fatalf("sparse exact hit unreachable: len=%d total=%d total_capped=%v has_more=%v cursor=%q",
			len(res.Results), res.Total, res.TotalCapped, res.HasMore, res.NextCursor)
	}
	if res.Total != 1 || res.TotalCapped || res.HasMore {
		t.Fatalf("unexpected sparse exact metadata: total=%d capped=%v has_more=%v", res.Total, res.TotalCapped, res.HasMore)
	}

	// Also verify >400 runtime blocked sessions (json_each SQL path) do not hide
	// a single unblocked exact match.
	idx := srv.getSessionIndexer()
	idx.deletedMu.Lock()
	if idx.deleted == nil {
		idx.deleted = map[string]time.Time{}
	}
	until := time.Now().Add(time.Hour)
	for i := 0; i < 420; i++ {
		idx.deleted[fmt.Sprintf("local:claude:blocked-%d", i)] = until
	}
	idx.deletedMu.Unlock()

	resBlocked, err := srv.SearchSessions(context.Background(), sessionSearchRequest{
		Query:         "Err",
		CaseSensitive: true,
		Limit:         40,
	})
	if err != nil {
		t.Fatalf("SearchSessions with >400 blocked keys: %v", err)
	}
	if len(resBlocked.Results) != 1 || resBlocked.Results[0].DocID != exactDoc.DocID || resBlocked.Total != 1 {
		t.Fatalf("large blocklist hid sparse exact hit: len=%d total=%d", len(resBlocked.Results), resBlocked.Total)
	}

	// Cold-index helper respects cancelled context immediately.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := loadSessionSearchStateContext(canceledCtx, sp.db, sessKey); !errors.Is(err, context.Canceled) {
		t.Fatalf("loadSessionSearchStateContext cancelled err = %v, want context.Canceled", err)
	}
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncLogBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func TestSessionSearchBackfillCompletionLogScope(t *testing.T) {
	srv, _ := newTestSessionSearchServer(t)
	projDir := filepath.Join(srv.home, "claude-home", "projects", "backfill-log-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTurn := func(path string, ts time.Time, text string, appendFile bool) {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","cwd":"/projects/demo","timestamp":%q,"message":{"content":%q}}`+"\n",
			ts.UTC().Format(time.RFC3339), text)
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendFile {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().Add(-time.Minute)
	sess1 := filepath.Join(projDir, "11111111-1111-1111-1111-000000000001.jsonl")
	writeTurn(sess1, now, "initial_backfill_marker_one", false)

	var logs syncLogBuffer
	prevOut := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	// 1. Initial backfill pass logs completion once.
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("initial pass unexpectedly requested catch-up")
	}
	if !strings.Contains(logs.String(), "search: backfill pass complete discovered=1 updated=1 pending=0") {
		t.Fatalf("initial backfill completion log missing: %q", logs.String())
	}

	// 2. Routine incremental update after initial pass stays silent while still indexing.
	logs.Reset()
	writeTurn(sess1, now.Add(5*time.Second), "routine_incremental_marker_two", true)
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("routine incremental pass unexpectedly requested catch-up")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("routine incremental pass unexpectedly logged backfill completion: %q", logs.String())
	}
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "routine_incremental_marker_two"})
	if err != nil || len(res.Results) != 1 {
		t.Fatalf("incremental turn not indexed: len=%d err=%v", len(res.Results), err)
	}

	// The search above also started a background pass. Let it end, or it takes
	// one of the sessions written below before the pass under test does.
	idx := srv.getSessionIndexer()
	waitFor(t, "the background pass to end", func() bool {
		idx.runMu.Lock()
		defer idx.runMu.Unlock()
		return idx.run.active == 0
	})

	// 3. Draining a real pending backlog logs completion again once pending reaches 0.
	logs.Reset()
	writeTurn(sess1, now.Add(10*time.Second), "backlog_marker_three", true)
	sess2 := filepath.Join(projDir, "11111111-1111-1111-1111-000000000002.jsonl")
	writeTurn(sess2, now.Add(15*time.Second), "backlog_marker_four", false)
	idx.candCacheMu.Lock()
	idx.candCacheAt = time.Time{}
	idx.candCacheMu.Unlock()
	idx.diskCacheMu.Lock()
	idx.diskCacheAt = time.Time{}
	idx.diskCacheMu.Unlock()

	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, 1); !more {
		t.Fatalf("capped pass with 2 dirty sessions should leave pending backfill")
	}
	if idx.pendingBackfill.Load() == 0 {
		t.Fatalf("expected non-zero pendingBackfill after capped pass")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("incomplete capped pass unexpectedly logged completion: %q", logs.String())
	}

	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, 1); more {
		t.Fatalf("final catch-up pass should finish pending backfill")
	}
	if idx.pendingBackfill.Load() != 0 {
		t.Fatalf("expected pendingBackfill=0 after catch-up, got %d", idx.pendingBackfill.Load())
	}
	if !strings.Contains(logs.String(), "search: backfill pass complete discovered=2 updated=2 pending=0") {
		t.Fatalf("backlog drain completion log missing: %q", logs.String())
	}

	// 4. Subsequent incremental pass after backlog drain returns to silent.
	logs.Reset()
	writeTurn(sess2, now.Add(20*time.Second), "post_drain_incremental_marker_five", true)
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("post-drain incremental pass unexpectedly requested catch-up")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("post-drain incremental pass unexpectedly logged completion: %q", logs.String())
	}
	res2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "post_drain_incremental_marker_five"})
	if err != nil || len(res2.Results) != 1 {
		t.Fatalf("post-drain incremental turn not indexed: len=%d err=%v", len(res2.Results), err)
	}
}

func TestSessionSearchBackfillLogsAfterInitialSQLiteFailureRecovery(t *testing.T) {
	srv, sp := newTestSessionSearchServer(t)
	projDir := filepath.Join(srv.home, "claude-home", "projects", "backfill-recover-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTurn := func(path string, ts time.Time, text string, appendFile bool) {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","cwd":"/projects/demo","timestamp":%q,"message":{"content":%q}}`+"\n",
			ts.UTC().Format(time.RFC3339), text)
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendFile {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().Add(-time.Minute)
	sess1 := filepath.Join(projDir, "22222222-2222-2222-2222-000000000001.jsonl")
	writeTurn(sess1, now, "sqlite_failure_recovery_marker_one", false)

	var logs syncLogBuffer
	prevOut := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	// 1. First pass encounters a SQLite read failure on search_session_state.
	if _, err := sp.db.Exec(`ALTER TABLE search_session_state RENAME TO search_session_state_offline`); err != nil {
		t.Fatal(err)
	}
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("failed initial pass unexpectedly requested catch-up")
	}
	if !strings.Contains(logs.String(), "search: session index ") {
		t.Fatalf("expected SQLite read error log on failed pass, got: %q", logs.String())
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("failed initial pass unexpectedly logged backfill completion: %q", logs.String())
	}

	// 2. SQLite recovers; recovery pass indexes all sessions and logs completion.
	if _, err := sp.db.Exec(`ALTER TABLE search_session_state_offline RENAME TO search_session_state`); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("recovery pass unexpectedly requested catch-up")
	}
	if !strings.Contains(logs.String(), "search: backfill pass complete discovered=1 updated=1 pending=0") {
		t.Fatalf("recovery pass missing backfill completion log: %q", logs.String())
	}
	res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "sqlite_failure_recovery_marker_one"})
	if err != nil || len(res.Results) != 1 {
		t.Fatalf("recovered session not indexed: len=%d err=%v", len(res.Results), err)
	}

	// 3. Subsequent routine incremental update stays silent while still indexing.
	logs.Reset()
	writeTurn(sess1, now.Add(5*time.Second), "sqlite_failure_recovery_marker_two", true)
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("incremental pass after recovery unexpectedly requested catch-up")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("incremental pass after recovery unexpectedly logged completion: %q", logs.String())
	}
	res2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "sqlite_failure_recovery_marker_two"})
	if err != nil || len(res2.Results) != 1 {
		t.Fatalf("incremental turn after recovery not indexed: len=%d err=%v", len(res2.Results), err)
	}
}

func TestSessionSearchBackfillLogsOnCleanPassAfterPartialDiscovery(t *testing.T) {
	srv, _ := newTestSessionSearchServer(t)
	projDir := filepath.Join(srv.home, "claude-home", "projects", "partial-discovery-proj")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	codexRoot := filepath.Join(srv.home, "codex-home")
	if err := os.MkdirAll(codexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	// Placing a regular file at codex-home/sessions forces ENOTDIR so Codex
	// discovery marks incompleteKinds["codex"]=true on every OS/user.
	badCodexSessions := filepath.Join(codexRoot, "sessions")
	if err := os.WriteFile(badCodexSessions, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeTurn := func(path string, ts time.Time, text string, appendFile bool) {
		t.Helper()
		line := fmt.Sprintf(`{"type":"user","cwd":"/projects/demo","timestamp":%q,"message":{"content":%q}}`+"\n",
			ts.UTC().Format(time.RFC3339), text)
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendFile {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().Add(-time.Minute)
	sess1 := filepath.Join(projDir, "33333333-3333-3333-3333-000000000001.jsonl")
	writeTurn(sess1, now, "partial_discovery_marker_one", false)

	var logs syncLogBuffer
	prevOut := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	// 1. Pass 1 indexes source A (Claude) while source B (Codex) is incomplete.
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("partial discovery pass unexpectedly requested catch-up")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("incomplete cross-source pass unexpectedly logged backfill completion: %q", logs.String())
	}
	idx := srv.getSessionIndexer()
	if !idx.initialPassDone.Load() {
		t.Fatalf("expected initialPassDone=true after non-yielding pass")
	}
	res1, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "partial_discovery_marker_one"})
	if err != nil || len(res1.Results) != 1 {
		t.Fatalf("source A session not indexed on partial pass: len=%d err=%v", len(res1.Results), err)
	}

	// 2. Source B recovers with 0 new sessions (this pass has updated=0):
	// first clean pass must still log completion for the accumulated updates.
	if err := os.Remove(badCodexSessions); err != nil {
		t.Fatal(err)
	}
	idx.candCacheMu.Lock()
	idx.candCacheAt = time.Time{}
	idx.candCacheMu.Unlock()
	idx.diskCacheMu.Lock()
	idx.diskCacheAt = time.Time{}
	idx.diskCacheMu.Unlock()
	logs.Reset()

	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("first clean pass unexpectedly requested catch-up")
	}
	if !strings.Contains(logs.String(), "search: backfill pass complete discovered=1 updated=1 pending=0") {
		t.Fatalf("first clean pass with updated=0 missed accumulated backfill completion log: %q", logs.String())
	}

	// 3. Subsequent routine incremental update stays silent while still indexing.
	logs.Reset()
	writeTurn(sess1, now.Add(5*time.Second), "partial_discovery_marker_two", true)
	if more := srv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch); more {
		t.Fatalf("routine incremental pass unexpectedly requested catch-up")
	}
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("routine incremental pass unexpectedly logged completion: %q", logs.String())
	}
	res2, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "partial_discovery_marker_two"})
	if err != nil || len(res2.Results) != 1 {
		t.Fatalf("incremental turn not indexed: len=%d err=%v", len(res2.Results), err)
	}

	// 4. Empty instance with no sessions never logs completion, even after discovery recovers.
	emptySrv, _ := newTestSessionSearchServer(t)
	emptyCodexRoot := filepath.Join(emptySrv.home, "codex-home")
	if err := os.MkdirAll(emptyCodexRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	badEmptyCodex := filepath.Join(emptyCodexRoot, "sessions")
	if err := os.WriteFile(badEmptyCodex, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	emptySrv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch)
	if err := os.Remove(badEmptyCodex); err != nil {
		t.Fatal(err)
	}
	emptyIdx := emptySrv.getSessionIndexer()
	emptyIdx.candCacheMu.Lock()
	emptyIdx.candCacheAt = time.Time{}
	emptyIdx.candCacheMu.Unlock()
	emptyIdx.diskCacheMu.Lock()
	emptyIdx.diskCacheAt = time.Time{}
	emptyIdx.diskCacheMu.Unlock()
	emptySrv.runSessionSearchIndexPassBatch(2*time.Second, false, searchSessionBgCatchupBatch)
	if strings.Contains(logs.String(), "search: backfill pass complete") {
		t.Fatalf("empty instance unexpectedly logged backfill completion: %q", logs.String())
	}
}
