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
	"testing"
	"unicode/utf8"
)

func writeTempJSONL(t *testing.T, name string, lines []string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

func TestSearchTranscriptClaudeMultiPartAndTools(t *testing.T) {
	lines := []string{
		`{"type":"user","timestamp":"2026-12-20T10:00:00Z","message":{"content":"请排查 webhook 幂等重试逻辑里的 idempotency_key 问题"}}`,
		`{"type":"assistant","timestamp":"2026-12-20T10:00:05Z","message":{"id":"m1","content":[{"type":"text","text":"先检查 dispatcher 实现。"},{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"go test ./internal/webhook/... -v"}},{"type":"text","text":"等待测试结果。"}]}}`,
		`{"type":"user","timestamp":"2026-12-20T10:00:08Z","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"=== RUN TestRetry\nline2: HTTP 429 Retry-After=3s idempotency_key=abc\nPASS"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-20T10:00:12Z","message":{"id":"m2","content":[{"type":"text","text":"已完成修复：遇到 429 优先按 Retry-After 头部退避，并修复 idempotency_key 并发校验。"}]}}`,
	}
	p := writeTempJSONL(t, "claude.jsonl", lines)

	// 1. Search across all roles: user + tool_out + assistant should all match.
	resp, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "idempotency_key",
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if resp.Total != 3 || len(resp.Hits) != 3 {
		t.Fatalf("want 3 hits (assistant, tool_out, user), got total=%d hits=%+v", resp.Total, resp.Hits)
	}
	// Newest first: assistant -> tool -> user.
	if resp.Hits[0].Role != "assistant" || resp.Hits[1].Role != "tool" || resp.Hits[1].Loc.Slot != "tool_out" || resp.Hits[2].Role != "user" {
		t.Fatalf("unexpected hit ordering/roles: %+v", resp.Hits)
	}
	if resp.Hits[1].ToolName != "Bash" {
		t.Fatalf("want tool_name=Bash, got %q", resp.Hits[1].ToolName)
	}
	// Verify distinct Part on the multi-block assistant line (text part 0, tool part 1, text part 2).
	if resp.Hits[1].Loc.Part != 1 {
		t.Fatalf("want tool_use at part 1, got loc=%+v", resp.Hits[1].Loc)
	}

	// 2. Role filter: tool only.
	toolOnly, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "Retry-After",
		Roles: []string{"tool"},
	})
	if err != nil {
		t.Fatalf("tool-only search failed: %v", err)
	}
	if len(toolOnly.Hits) != 1 || toolOnly.Hits[0].Role != "tool" || toolOnly.Hits[0].Loc.Slot != "tool_out" {
		t.Fatalf("want 1 tool_out hit, got %+v", toolOnly.Hits)
	}

	browsed, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Browse: true,
		Roles:  []string{"tool"},
	})
	if err != nil || browsed.Total != 1 || len(browsed.Hits) != 1 || browsed.Hits[0].Loc != toolOnly.Hits[0].Loc {
		t.Fatalf("empty tool browse should select tool output: %+v, %v", browsed, err)
	}

	// 3. Case-sensitive search.
	csMiss, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query:         "retry-after",
		CaseSensitive: true,
	})
	if err != nil {
		t.Fatalf("case-sensitive search failed: %v", err)
	}
	if len(csMiss.Hits) != 0 {
		t.Fatalf("want 0 hits for wrong case, got %d", len(csMiss.Hits))
	}

	// 4. Pagination with before cursor stays stable even after log appends.
	page1, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "idempotency_key",
		Limit: 2,
	})
	if err != nil || len(page1.Hits) != 2 || !page1.HasMore {
		t.Fatalf("page1 unexpected: err=%v resp=%+v", err, page1)
	}
	// Append a brand new matching line to the log before requesting page 2.
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"user","timestamp":"2026-12-20T10:01:00Z","message":{"content":"再来一条 idempotency_key 追加测试"}}` + "\n")
	f.Close()

	oldestPage1 := page1.Hits[len(page1.Hits)-1].Loc
	page2, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query:  "idempotency_key",
		Before: &oldestPage1,
		Limit:  2,
	})
	if err != nil || len(page2.Hits) != 1 || page2.HasMore {
		t.Fatalf("page2 unexpected: err=%v resp=%+v", err, page2)
	}
	if page2.Hits[0].Role != "user" {
		t.Fatalf("want oldest user hit on page2, got %+v", page2.Hits[0])
	}

	// 5. Context window around the tool hit returns match_line + neighbors.
	ctxResp, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &resp.Hits[1].Loc,
		Query:  "Retry-After",
	})
	if err != nil {
		t.Fatalf("context failed: %v", err)
	}
	var targetItem *transcriptContextItem
	for i := range ctxResp.Items {
		if ctxResp.Items[i].Target {
			targetItem = &ctxResp.Items[i]
		}
	}
	if targetItem == nil {
		t.Fatalf("no target item in context: %+v", ctxResp.Items)
	}
	if targetItem.MatchLine != 2 {
		t.Fatalf("want match_line=2 in tool output, got %d (out=%q)", targetItem.MatchLine, targetItem.ToolOut)
	}
	if len(ctxResp.Items) < 4 {
		t.Fatalf("expected surrounding messages around tool hit, got %d", len(ctxResp.Items))
	}
}

func TestSearchTranscriptCodexAndAgy(t *testing.T) {
	codexLines := []string{
		`{"type":"response_item","timestamp":"2026-12-20T11:00:00Z","payload":{"type":"message","role":"user","content":[{"text":"检查 SQL 索引慢查询优化"}]}}`,
		`{"type":"response_item","timestamp":"2026-12-20T11:00:02Z","payload":{"type":"function_call","name":"exec_command","call_id":"c1","arguments":"{\"cmd\":\"psql -c 'EXPLAIN ANALYZE SELECT 1'\"}"}}`,
		`{"type":"response_item","timestamp":"2026-12-20T11:00:04Z","payload":{"type":"function_call_output","call_id":"c1","output":"Seq Scan on orders (cost=0.00..42.00)"}}`,
		`{"type":"response_item","timestamp":"2026-12-20T11:00:06Z","payload":{"type":"message","role":"assistant","content":[{"text":"建议添加复合索引消除 Seq Scan。"}]}}`,
	}
	codexPath := writeTempJSONL(t, "codex.jsonl", codexLines)
	resp, err := searchTranscriptFile(context.Background(), codexPath, "codex", true, transcriptSearchRequest{
		Query: "Seq Scan",
	})
	if err != nil || len(resp.Hits) != 2 {
		t.Fatalf("codex search want 2 hits, got err=%v resp=%+v", err, resp)
	}

	agyLines := []string{
		`{"type":"USER_INPUT","created_at":"2026-12-20T12:00:00Z","content":"<USER_REQUEST>\n排查 PostgreSQL 40P01 deadlock\n</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-20T12:00:02Z","content":"先检索压力测试日志。","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"grep DEADLOCK stress.log\""}}]}`,
		`{"type":"GENERIC","created_at":"2026-12-20T12:00:03Z","content":"Created At: 2026-12-20T12:00:02Z\nERROR reserve_stock sqlstate=40P01 DEADLOCK detected\nCompleted At: 2026-12-20T12:00:03Z"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-20T12:00:05Z","content":"按 sku_id ASC 稳定排序加锁后死锁清零。"}`,
	}
	agyPath := writeTempJSONL(t, "agy.jsonl", agyLines)
	agyResp, err := searchTranscriptFile(context.Background(), agyPath, "agy", true, transcriptSearchRequest{
		Query: "DEADLOCK",
	})
	if err != nil || len(agyResp.Hits) != 2 {
		t.Fatalf("agy search want 2 hits (tool_out + user), got err=%v resp=%+v", err, agyResp)
	}
	if agyResp.Hits[0].Role != "tool" || agyResp.Hits[0].Loc.Slot != "tool_out" {
		t.Fatalf("want newest agy hit in tool_out, got %+v", agyResp.Hits[0])
	}
}

func TestSearchTranscriptPrivacyIsolation(t *testing.T) {
	// Workbench private prompt must stay hidden when ordinary == false.
	wbPrompt := singleEventMark + "t1 · " + wbAskSource + " · web\n" +
		wbAskPromptIntro + wbAskReplyPrefix + "ABCDEFGHIJKLMNOPQRSTUVWXYZ` and its text on stdin.\n  私密问答 secret_wb_token"
	wbLine, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": "2026-12-20T10:01:00Z",
		"message":   map[string]any{"content": wbPrompt},
	})
	lines := []string{
		`{"type":"user","timestamp":"2026-12-20T10:00:00Z","message":{"content":"普通对话里的 public_marker 关键词"}}`,
		`{"type":"assistant","timestamp":"2026-12-20T10:00:02Z","message":{"id":"a1","content":[{"type":"text","text":"收到 public_marker。"}]}}`,
		string(wbLine),
		`{"type":"assistant","timestamp":"2026-12-20T10:01:02Z","message":{"id":"a2","content":[{"type":"text","text":"回复 secret_wb_token。"}]}}`,
	}
	p := writeTempJSONL(t, "wb.jsonl", lines)

	hiddenResp, err := searchTranscriptFile(context.Background(), p, "claude", false, transcriptSearchRequest{
		Query: "secret_wb_token",
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if len(hiddenResp.Hits) != 0 {
		t.Fatalf("wbHidden turn leaked into search: %+v", hiddenResp.Hits)
	}
	// Public message before the private turn must still be searchable.
	pubResp, err := searchTranscriptFile(context.Background(), p, "claude", false, transcriptSearchRequest{
		Query: "public_marker",
	})
	if err != nil || len(pubResp.Hits) != 2 {
		t.Fatalf("expected 2 public hits, got err=%v resp=%+v", err, pubResp)
	}
}

func TestReadTranscriptContextOversizedChunking(t *testing.T) {
	// Build an assistant message > 128 KiB containing multi-byte UTF-8 and a target keyword deep inside.
	pad := strings.Repeat("日志片段校验数据abcde\n", 4500) // ~135 KiB
	fullText := pad + "TARGET_NEEDLE_HERE_42\n" + strings.Repeat("尾部信息12345\n", 1000)
	rawLine, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": "2026-12-20T13:00:00Z",
		"message": map[string]any{
			"id": "big1",
			"content": []map[string]any{
				{"type": "text", "text": fullText},
			},
		},
	})
	p := writeTempJSONL(t, "big.jsonl", []string{string(rawLine)})

	searchResp, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "TARGET_NEEDLE_HERE_42",
	})
	if err != nil || len(searchResp.Hits) != 1 {
		t.Fatalf("want 1 hit in big message, got err=%v resp=%+v", err, searchResp)
	}

	ctxResp, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &searchResp.Hits[0].Loc,
		Query:  "TARGET_NEEDLE_HERE_42",
	})
	if err != nil || len(ctxResp.Items) != 1 {
		t.Fatalf("context failed: err=%v resp=%+v", err, ctxResp)
	}
	item := ctxResp.Items[0]
	if item.Chunk == nil {
		t.Fatalf("expected chunk metadata for >128KiB message")
	}
	if !utf8.ValidString(item.Text) {
		t.Fatalf("chunked text split a UTF-8 rune")
	}
	if !strings.Contains(item.Text, "TARGET_NEEDLE_HERE_42") {
		t.Fatalf("auto-centered chunk did not include target needle (chunk=%+v)", item.Chunk)
	}
	if !item.Chunk.HasPrev || !item.Chunk.HasNext {
		t.Fatalf("expected both prev and next chunks, got %+v", item.Chunk)
	}

	// Verify explicit chunk navigation to next_start.
	nextStart := item.Chunk.NextStart
	nextResp, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &searchResp.Hits[0].Loc,
		Start:  &nextStart,
	})
	if err != nil || len(nextResp.Items) != 1 || nextResp.Items[0].Chunk == nil {
		t.Fatalf("next chunk failed: err=%v resp=%+v", err, nextResp)
	}
	if nextResp.Items[0].Chunk.Start < item.Chunk.End-4 {
		t.Fatalf("next chunk did not advance: prev=%+v next=%+v", item.Chunk, nextResp.Items[0].Chunk)
	}
}

func TestServeTranscriptSearchHTTPGuards(t *testing.T) {
	lines := []string{
		`{"type":"user","timestamp":"2026-12-20T14:00:00Z","message":{"content":"hello world needle"}}`,
	}
	p := writeTempJSONL(t, "http.jsonl", lines)

	srv := &Server{token: "test-token"}

	// 1. Stale generation returns 409 Conflict with Cache-Control: no-store.
	body, _ := json.Marshal(transcriptSearchRequest{
		Generation: "stale-gen",
		Query:      "needle",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/transcript/search", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.serveTranscriptSearch(rec, req, p, "claude", true)
	if rec.Code != http.StatusConflict {
		t.Fatalf("want 409 on stale generation, got %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("want Cache-Control: no-store, got %q", got)
	}

	// 2. Bounded concurrency slot saturation returns 429 Too Many Requests.
	r1, ok1 := srv.acquireTranscriptSearchSlot(context.Background())
	r2, ok2 := srv.acquireTranscriptSearchSlot(context.Background())
	if !ok1 || !ok2 {
		t.Fatal("failed to acquire initial 2 search slots")
	}
	defer r1()
	defer r2()

	body2, _ := json.Marshal(transcriptSearchRequest{Query: "needle"})
	req2 := httptest.NewRequest(http.MethodPost, "/api/transcript/search", bytes.NewReader(body2))
	rec2 := httptest.NewRecorder()
	srv.serveTranscriptSearch(rec2, req2, p, "claude", true)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("want 429 when search slots full, got %d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestSearchTranscriptLargeToolOutputMiddleHitsAndRealLineNumbers(t *testing.T) {
	// Build a >150 KiB tool output (3000 lines) with distinct markers in head,
	// middle (~line 1500), and tail (~line 2950).
	var outBuf strings.Builder
	for i := 1; i <= 3000; i++ {
		switch i {
		case 5:
			outBuf.WriteString("HEAD_MARKER_LINE_0005 padding padding padding padding\n")
		case 1500:
			outBuf.WriteString("MIDDLE_MARKER_LINE_1500 sqlstate=40P01 deadlock\n")
		case 2950:
			outBuf.WriteString("TAIL_MARKER_LINE_2950 fatal panic stacktrace\n")
		default:
			fmt.Fprintf(&outBuf, "log line %04d stdout output payload 0123456789abcdef0123456789abcdef\n", i)
		}
	}
	bigOut := outBuf.String()
	if len(bigOut) <= 150<<10 {
		t.Fatalf("expected >150KiB tool output, got %d bytes", len(bigOut))
	}

	toolCall, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": "2026-12-20T15:00:00Z",
		"message": map[string]any{
			"id": "msg-big-tool",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-mid", "name": "Bash", "input": map[string]any{"command": "run-suite"}},
			},
		},
	})
	toolResult, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": "2026-12-20T15:00:05Z",
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-mid", "content": bigOut},
			},
		},
	})
	p := writeTempJSONL(t, "big-tool.jsonl", []string{string(toolCall), string(toolResult)})

	// Middle hit must NOT be dropped by premature 64 KiB truncation.
	midSearch, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "MIDDLE_MARKER_LINE_1500",
	})
	if err != nil || len(midSearch.Hits) != 1 || midSearch.Hits[0].Loc.Slot != "tool_out" {
		t.Fatalf("expected middle tool output hit, got err=%v resp=%+v", err, midSearch)
	}

	// Context for middle hit must compute real 1-based MatchLine == 1500 and valid Chunk.StartLine.
	midCtx, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &midSearch.Hits[0].Loc,
		Query:  "MIDDLE_MARKER_LINE_1500",
	})
	if err != nil || len(midCtx.Items) != 1 {
		t.Fatalf("middle context failed: err=%v resp=%+v", err, midCtx)
	}
	midItem := midCtx.Items[0]
	if midItem.Chunk == nil || midItem.Chunk.StartLine <= 1 {
		t.Fatalf("expected chunk with StartLine > 1 for middle hit, got %+v", midItem.Chunk)
	}
	if midItem.MatchLine != 1500 {
		t.Fatalf("want exact original MatchLine=1500, got %d (chunk=%+v)", midItem.MatchLine, midItem.Chunk)
	}

	// Context for tail hit must compute real 1-based MatchLine == 2950.
	tailCtx, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &midSearch.Hits[0].Loc,
		Query:  "TAIL_MARKER_LINE_2950",
	})
	if err != nil || len(tailCtx.Items) != 1 {
		t.Fatalf("tail context failed: err=%v resp=%+v", err, tailCtx)
	}
	if tailCtx.Items[0].MatchLine != 2950 {
		t.Fatalf("want exact original MatchLine=2950, got %d (chunk=%+v)", tailCtx.Items[0].MatchLine, tailCtx.Items[0].Chunk)
	}
}

func TestWalkTranscriptBoundedLineSkipsOversizedWithoutCorruptingOffsets(t *testing.T) {
	origMax := maxWalkLineBytes
	maxWalkLineBytes = 4 << 10
	defer func() { maxWalkLineBytes = origMax }()

	line1 := `{"type":"user","timestamp":"2026-12-20T16:00:00Z","message":{"content":"BEFORE_OVERSIZED_NEEDLE"}}`
	giantPayload := "OVERSIZED_HEAD_TOKEN " + strings.Repeat("X", 20<<10) + " OVERSIZED_TAIL_TOKEN"
	line2 := fmt.Sprintf(`{"type":"user","timestamp":"2026-12-20T16:00:01Z","message":{"content":%q}}`, giantPayload)
	line3 := `{"type":"user","timestamp":"2026-12-20T16:00:02Z","message":{"content":"AFTER_OVERSIZED_NEEDLE"}}`
	p := writeTempJSONL(t, "oversized.jsonl", []string{line1, line2, line3})

	// Both head and tail of the >maxWalkLineBytes valid record must remain searchable.
	for _, needle := range []string{"OVERSIZED_HEAD_TOKEN", "OVERSIZED_TAIL_TOKEN"} {
		hitRes, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: needle})
		if err != nil || len(hitRes.Hits) != 1 {
			t.Fatalf("oversized record token %s must remain searchable, got err=%v resp=%+v", needle, err, hitRes)
		}
		if hitRes.Hits[0].Loc.At != int64(len(line1)+1) {
			t.Fatalf("oversized record Loc.At wrong: got %d want %d", hitRes.Hits[0].Loc.At, len(line1)+1)
		}
	}

	// Following record's byte offset must remain exact.
	res, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{
		Query: "AFTER_OVERSIZED_NEEDLE",
	})
	if err != nil || len(res.Hits) != 1 {
		t.Fatalf("expected 1 hit after oversized line, got err=%v resp=%+v", err, res)
	}
	wantAt := int64(len(line1) + 1 + len(line2) + 1)
	if res.Hits[0].Loc.At != wantAt {
		t.Fatalf("offset after oversized line drifted: got %d want %d", res.Hits[0].Loc.At, wantAt)
	}
}

func TestReadTranscriptContextPreservesLeadingBlankLinesForMatchLine(t *testing.T) {
	toolCall, _ := json.Marshal(map[string]any{
		"type":      "assistant",
		"timestamp": "2026-12-20T17:00:00Z",
		"message": map[string]any{
			"id": "msg-blank-lines",
			"content": []map[string]any{
				{"type": "tool_use", "id": "tu-blanks", "name": "Bash", "input": map[string]any{"command": "echo test"}},
			},
		},
	})
	toolResult, _ := json.Marshal(map[string]any{
		"type":      "user",
		"timestamp": "2026-12-20T17:00:01Z",
		"message": map[string]any{
			"content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-blanks", "content": "\n\nLINE3_AFTER_LEADING_BLANKS\nline4\n"},
			},
		},
	})
	p := writeTempJSONL(t, "leading-blanks.jsonl", []string{string(toolCall), string(toolResult)})

	sr, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: "LINE3_AFTER_LEADING_BLANKS"})
	if err != nil || len(sr.Hits) != 1 {
		t.Fatalf("search failed: err=%v sr=%+v", err, sr)
	}
	cr, err := readTranscriptContext(context.Background(), p, "claude", true, transcriptSearchRequest{
		Around: &sr.Hits[0].Loc,
		Query:  "LINE3_AFTER_LEADING_BLANKS",
	})
	if err != nil || len(cr.Items) != 1 {
		t.Fatalf("context failed: err=%v cr=%+v", err, cr)
	}
	if cr.Items[0].MatchLine != 3 {
		t.Fatalf("leading blank lines stripped! want MatchLine=3, got %d (out=%q)", cr.Items[0].MatchLine, cr.Items[0].ToolOut)
	}
}

func TestOversized8MiBVisibilityFilteringAndCrossingChunkTail(t *testing.T) {
	// Use the real 8 MiB threshold (maxWalkLineBytes) to test both:
	// 1. P0: >8 MiB Claude isSidechain:true / isMeta:true / thinking / Codex developer records MUST stay hidden.
	// 2. P1: >8 MiB valid record crossing the 8 MiB boundary inside the final ReadSlice chunk MUST preserve its tail marker and subsequent line byte offsets.
	pad8M := strings.Repeat("A", maxWalkLineBytes-32)

	// Claude hidden oversized records:
	// a) isSidechain:true BEFORE text
	claudeSidechainHead := fmt.Sprintf(`{"isSidechain":true,"type":"assistant","timestamp":"2026-12-21T01:00:00Z","message":{"id":"sc1","content":[{"type":"text","text":"%s SIDECHAIN_HEAD_SECRET_TOKEN"}]}}`, pad8M)
	// b) isSidechain:true AFTER 8 MiB text (in tail)
	claudeSidechainTail := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-21T01:00:01Z","message":{"id":"sc2","content":[{"type":"text","text":"%s SIDECHAIN_TAIL_SECRET_TOKEN"}]},"isSidechain":true}`, pad8M)
	// c) isMeta:true
	claudeMeta := fmt.Sprintf(`{"isMeta":true,"type":"user","timestamp":"2026-12-21T01:00:02Z","message":{"content":"%s META_HIDDEN_SECRET_TOKEN"}}`, pad8M)
	// d) thinking block (not visible text)
	claudeThinking := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-21T01:00:03Z","message":{"id":"th1","content":[{"type":"thinking","thinking":"%s THINKING_HIDDEN_SECRET_TOKEN"}]}}`, pad8M)
	// e) valid visible Claude assistant message just past 8 MiB
	claudeVisible := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-21T01:00:04Z","message":{"id":"vis1","content":[{"type":"text","text":"%s CLAUDE_8M_VISIBLE_TAIL_TOKEN"}]}}`, pad8M)
	claudeAfter := `{"type":"user","timestamp":"2026-12-21T01:00:05Z","message":{"content":"CLAUDE_POST_8M_OFFSET_CHECK"}}`

	claudePath := writeTempJSONL(t, "oversized-claude-8m.jsonl", []string{
		claudeSidechainHead,
		claudeSidechainTail,
		claudeMeta,
		claudeThinking,
		claudeVisible,
		claudeAfter,
	})

	for _, secret := range []string{
		"SIDECHAIN_HEAD_SECRET_TOKEN",
		"SIDECHAIN_TAIL_SECRET_TOKEN",
		"META_HIDDEN_SECRET_TOKEN",
		"THINKING_HIDDEN_SECRET_TOKEN",
	} {
		res, err := searchTranscriptFile(context.Background(), claudePath, "claude", true, transcriptSearchRequest{Query: secret})
		if err != nil {
			t.Fatalf("search %s failed: %v", secret, err)
		}
		if len(res.Hits) != 0 {
			t.Fatalf("hidden oversized Claude record %s leaked into search: %+v", secret, res.Hits)
		}
	}

	visRes, err := searchTranscriptFile(context.Background(), claudePath, "claude", true, transcriptSearchRequest{Query: "CLAUDE_8M_VISIBLE_TAIL_TOKEN"})
	if err != nil || len(visRes.Hits) != 1 {
		t.Fatalf("visible >8MiB Claude crossing-chunk tail missed: err=%v res=%+v", err, visRes)
	}
	afterRes, err := searchTranscriptFile(context.Background(), claudePath, "claude", true, transcriptSearchRequest{Query: "CLAUDE_POST_8M_OFFSET_CHECK"})
	if err != nil || len(afterRes.Hits) != 1 {
		t.Fatalf("record after >8MiB Claude lines missed: err=%v res=%+v", err, afterRes)
	}
	wantClaudeAfterAt := int64(len(claudeSidechainHead) + 1 + len(claudeSidechainTail) + 1 + len(claudeMeta) + 1 + len(claudeThinking) + 1 + len(claudeVisible) + 1)
	if afterRes.Hits[0].Loc.At != wantClaudeAfterAt {
		t.Fatalf("Claude offset after >8MiB lines drifted: got %d want %d", afterRes.Hits[0].Loc.At, wantClaudeAfterAt)
	}

	// Codex: hidden developer >8 MiB record + valid assistant >8 MiB record crossing boundary in final chunk.
	codexDev := fmt.Sprintf(`{"type":"response_item","timestamp":"2026-12-21T01:01:00Z","payload":{"type":"message","role":"developer","content":[{"text":"%s CODEX_DEV_HIDDEN_TOKEN"}]}}`, pad8M)
	codexVis := fmt.Sprintf(`{"type":"response_item","timestamp":"2026-12-21T01:01:01Z","payload":{"type":"message","role":"assistant","content":[{"text":"%s CODEX_8M_CROSSING_TAIL_TOKEN"}]}}`, pad8M)
	codexAfter := `{"type":"response_item","timestamp":"2026-12-21T01:01:02Z","payload":{"type":"message","role":"user","content":[{"text":"CODEX_POST_8M_OFFSET_CHECK"}]}}`
	codexPath := writeTempJSONL(t, "oversized-codex-8m.jsonl", []string{codexDev, codexVis, codexAfter})

	devRes, err := searchTranscriptFile(context.Background(), codexPath, "codex", true, transcriptSearchRequest{Query: "CODEX_DEV_HIDDEN_TOKEN"})
	if err != nil || len(devRes.Hits) != 0 {
		t.Fatalf("hidden >8MiB Codex developer record leaked: err=%v res=%+v", err, devRes)
	}
	codexHit, err := searchTranscriptFile(context.Background(), codexPath, "codex", true, transcriptSearchRequest{Query: "CODEX_8M_CROSSING_TAIL_TOKEN"})
	if err != nil || len(codexHit.Hits) != 1 {
		t.Fatalf("valid >8MiB Codex crossing-chunk tail missed: err=%v res=%+v", err, codexHit)
	}
	codexAfterRes, err := searchTranscriptFile(context.Background(), codexPath, "codex", true, transcriptSearchRequest{Query: "CODEX_POST_8M_OFFSET_CHECK"})
	if err != nil || len(codexAfterRes.Hits) != 1 {
		t.Fatalf("Codex record after >8MiB lines missed: err=%v res=%+v", err, codexAfterRes)
	}
	wantCodexAfterAt := int64(len(codexDev) + 1 + len(codexVis) + 1)
	if codexAfterRes.Hits[0].Loc.At != wantCodexAfterAt {
		t.Fatalf("Codex offset after >8MiB lines drifted: got %d want %d", codexAfterRes.Hits[0].Loc.At, wantCodexAfterAt)
	}
}

func TestOversized10MiBMiddleFieldVisibilityAndStreaming(t *testing.T) {
	// Reproduce R4 P0: a >10 MiB Claude record whose isSidechain/isMeta/isCompactSummary
	// field sits in the middle (~7.34 MiB), outside any fixed 6 MiB head or 2 MiB tail window.
	pad7M := strings.Repeat("A", 7<<20)
	pad3M := strings.Repeat("B", 3<<20)

	midSidechain := fmt.Sprintf(
		`{"type":"assistant","timestamp":"2026-12-21T04:00:00Z","message":{"id":"sc-mid-10m","content":[{"type":"text","text":"MID_10M_SIDECHAIN_HEAD %s MID_10M_SIDECHAIN_TAIL"}]},"isSidechain":true,"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	if len(midSidechain) <= 10<<20 {
		t.Fatalf("expected >10MiB line, got %d bytes", len(midSidechain))
	}
	midMeta := fmt.Sprintf(
		`{"type":"user","timestamp":"2026-12-21T04:00:01Z","message":{"content":"MID_10M_META_HEAD %s MID_10M_META_TAIL"},"isMeta":true,"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	midCompact := fmt.Sprintf(
		`{"type":"user","timestamp":"2026-12-21T04:00:02Z","message":{"content":"MID_10M_COMPACT_HEAD %s MID_10M_COMPACT_TAIL"},"isCompactSummary":true,"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	// Control: normal-sized sidechain with identical structure must also be 0 hits.
	smallSidechain := `{"type":"assistant","timestamp":"2026-12-21T04:00:03Z","message":{"id":"sc-small","content":[{"type":"text","text":"SMALL_CONTROL_SIDECHAIN"}]},"isSidechain":true}`
	// Visible 10 MiB record (no sidechain/meta/compact) must remain searchable at head & tail.
	visible10M := fmt.Sprintf(
		`{"type":"assistant","timestamp":"2026-12-21T04:00:04Z","message":{"id":"vis-10m","content":[{"type":"text","text":"VISIBLE_10M_HEAD %s VISIBLE_10M_TAIL"}]},"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	afterLine := `{"type":"user","timestamp":"2026-12-21T04:00:05Z","message":{"content":"AFTER_10M_OFFSET_TOKEN"}}`

	p := writeTempJSONL(t, "oversized-10m-mid.jsonl", []string{
		midSidechain,
		midMeta,
		midCompact,
		smallSidechain,
		visible10M,
		afterLine,
	})

	for _, hidden := range []string{
		"MID_10M_SIDECHAIN_HEAD",
		"MID_10M_SIDECHAIN_TAIL",
		"MID_10M_META_HEAD",
		"MID_10M_COMPACT_HEAD",
		"SMALL_CONTROL_SIDECHAIN",
	} {
		res, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: hidden})
		if err != nil {
			t.Fatalf("search %s failed: %v", hidden, err)
		}
		if len(res.Hits) != 0 {
			t.Fatalf("hidden mid-record %s leaked into single-session search: %+v", hidden, res.Hits)
		}
	}

	for _, vis := range []string{"VISIBLE_10M_HEAD", "VISIBLE_10M_TAIL"} {
		res, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: vis})
		if err != nil || len(res.Hits) != 1 {
			t.Fatalf("visible 10MiB record token %s missed: err=%v res=%+v", vis, err, res)
		}
	}

	afterRes, err := searchTranscriptFile(context.Background(), p, "claude", true, transcriptSearchRequest{Query: "AFTER_10M_OFFSET_TOKEN"})
	if err != nil || len(afterRes.Hits) != 1 {
		t.Fatalf("record after 10MiB lines missed: err=%v res=%+v", err, afterRes)
	}
	wantAt := int64(len(midSidechain) + 1 + len(midMeta) + 1 + len(midCompact) + 1 + len(smallSidechain) + 1 + len(visible10M) + 1)
	if afterRes.Hits[0].Loc.At != wantAt {
		t.Fatalf("offset after 10MiB lines drifted: got %d want %d", afterRes.Hits[0].Loc.At, wantAt)
	}

	// Codex >10 MiB record with metadata.compaction_output:true in the middle must stay hidden.
	codexMidCompact := fmt.Sprintf(
		`{"type":"response_item","timestamp":"2026-12-21T04:01:00Z","payload":{"type":"message","role":"assistant","content":[{"text":"CODEX_10M_COMPACT_SECRET %s"}]},"metadata":{"compaction_output":true},"trailing_pad":"%s"}`,
		pad7M, pad3M,
	)
	cp := writeTempJSONL(t, "codex-10m-mid.jsonl", []string{codexMidCompact})
	cRes, err := searchTranscriptFile(context.Background(), cp, "codex", true, transcriptSearchRequest{Query: "CODEX_10M_COMPACT_SECRET"})
	if err != nil || len(cRes.Hits) != 0 {
		t.Fatalf("Codex 10MiB mid-record compaction_output leaked: err=%v res=%+v", err, cRes)
	}
}
