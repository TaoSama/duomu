package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSuperSayTopicAndQuotePriority(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	// Seed an entry under topic B and an untagged entry.
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: "e1", Role: "collie", Thread: mainThread, Text: "来自话题B", Topic: "话题B", At: at},
		&Entry{ID: "e2", Role: "collie", Thread: mainThread, Text: "无话题消息", At: at.Add(time.Minute)},
	)
	sp.st.Seq = 2
	sp.mu.Unlock()

	postSay := func(body map[string]any) map[string]any {
		t.Helper()
		w := call(http.MethodPost, "/api/super/say", body)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/super/say = %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode ack: %v", err)
		}
		return out
	}

	// 1. Explicit topic is cleaned, persisted, returned in ACK, preserved on client_id retry,
	//    and attached to Router delivery as [topic: ...].
	ack1 := postSay(map[string]any{
		"text":      "帮我查下状态",
		"topic":     "  话题A\n附加  ",
		"client_id": "cid-explicit-1",
	})
	if ack1["topic"] != "话题A 附加" {
		t.Fatalf("ack1 topic = %v, want %q", ack1["topic"], "话题A 附加")
	}
	ack1Retry := postSay(map[string]any{
		"text":      "帮我查下状态",
		"topic":     "其他话题",
		"client_id": "cid-explicit-1",
	})
	if ack1Retry["entry"] != ack1["entry"] || ack1Retry["topic"] != "话题A 附加" {
		t.Fatalf("idempotent retry ack = %+v, want entry=%v topic=%q", ack1Retry, ack1["entry"], "话题A 附加")
	}
	sp.mu.Lock()
	eExplicit, _ := sp.entryLocked(ack1["entry"].(string))
	trExplicit := sp.st.trigger(ack1["trigger"].(string))
	sp.mu.Unlock()
	if eExplicit == nil || eExplicit.Topic != "话题A 附加" {
		t.Fatalf("stored entry = %+v", eExplicit)
	}
	if trExplicit == nil {
		t.Fatal("missing trigger for explicit topic say")
	}
	delivery := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{trExplicit}, larkDelivery{}, false, 120)
	if !strings.Contains(delivery, "· [topic: 话题A 附加] ·") {
		t.Fatalf("router delivery missing topic tag:\n%s", delivery)
	}

	// 2. Quote priority: quoting an entry in topic B overrides body.Topic = topic A.
	ackQuote := postSay(map[string]any{
		"text":      "追问话题B",
		"re":        "e1",
		"topic":     "话题A",
		"client_id": "cid-quote-b",
	})
	if ackQuote["topic"] != "话题B" {
		t.Fatalf("quote-priority ack topic = %v, want %q", ackQuote["topic"], "话题B")
	}
	sp.mu.Lock()
	eQuote, _ := sp.entryLocked(ackQuote["entry"].(string))
	sp.mu.Unlock()
	if eQuote == nil || eQuote.Topic != "话题B" {
		t.Fatalf("quote-priority stored entry = %+v", eQuote)
	}

	// 3. Quoting an untagged entry falls back to explicit body.Topic.
	ackUntaggedQuote := postSay(map[string]any{
		"text":      "追问无话题",
		"re":        "e2",
		"topic":     "话题A",
		"client_id": "cid-quote-untagged",
	})
	if ackUntaggedQuote["topic"] != "话题A" {
		t.Fatalf("untagged quote fallback topic = %v, want %q", ackUntaggedQuote["topic"], "话题A")
	}
}

func TestLeaderSayTopicAndIdempotentAck(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: "e1", Role: "collie", Thread: mainThread, Text: "来自话题B", Topic: "话题B", At: at},
	)
	sp.st.Seq = 1
	sp.mu.Unlock()

	postSay := func(body map[string]any) map[string]any {
		t.Helper()
		w := call(http.MethodPost, "/api/super/say", body)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/super/say = %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode ack: %v", err)
		}
		return out
	}

	// 1. Leader say with explicit topic tags both mine and result card, and returns topic in first + retry ACK.
	ack1 := postSay(map[string]any{
		"text":      "/goal check build",
		"topic":     "构建监控",
		"client_id": "cid-leader-1",
	})
	if ack1["topic"] != "构建监控" {
		t.Fatalf("leader first ack = %+v, want topic 构建监控", ack1)
	}
	ack1Retry := postSay(map[string]any{
		"text":      "/goal check build",
		"topic":     "别的话题",
		"client_id": "cid-leader-1",
	})
	if ack1Retry["entry"] != ack1["entry"] || ack1Retry["topic"] != "构建监控" {
		t.Fatalf("leader retry ack = %+v, want entry=%v topic=构建监控", ack1Retry, ack1["entry"])
	}
	sp.mu.Lock()
	if len(sp.st.Entries) != 3 {
		sp.mu.Unlock()
		t.Fatalf("entries len = %d, want 3", len(sp.st.Entries))
	}
	mine, card := sp.st.Entries[1], sp.st.Entries[2]
	sp.mu.Unlock()
	if mine.Topic != "构建监控" || card.Topic != "构建监控" || card.Tone != "leader-off" {
		t.Fatalf("leader mine=%+v card=%+v", mine, card)
	}

	// 2. Leader say with cross-topic quote respects quote priority on both mine and card.
	ack2 := postSay(map[string]any{
		"text":      "/loop 30m check",
		"re":        "e1",
		"topic":     "构建监控",
		"client_id": "cid-leader-quote",
	})
	if ack2["topic"] != "话题B" {
		t.Fatalf("leader quote ack = %+v, want topic 话题B", ack2)
	}
	sp.mu.Lock()
	mine2, card2 := sp.st.Entries[3], sp.st.Entries[4]
	sp.mu.Unlock()
	if mine2.Topic != "话题B" || card2.Topic != "话题B" {
		t.Fatalf("leader quote mine=%+v card=%+v", mine2, card2)
	}
}

func TestSuperSayChatFragmentQuotesInheritTopicAndReadBack(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	at := time.Date(2026, 12, 9, 17, 47, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: "e1", Role: "collie", Thread: mainThread, Text: "17:30 档六方分工表巡检提案", Topic: "六方分工表巡检", At: at},
		&Entry{ID: "e2", Role: "collie", Thread: mainThread, Text: "另一个话题的回复", Topic: "话题B", At: at.Add(time.Minute)},
		&Entry{ID: "e3", Role: "collie", Thread: mainThread, Text: "无话题回复", At: at.Add(2 * time.Minute)},
	)
	sp.st.Seq = 3
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	postSay := func(body map[string]any) map[string]any {
		t.Helper()
		w := call(http.MethodPost, "/api/super/say", body)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/super/say = %d: %s", w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode ack: %v", err)
		}
		return out
	}

	// 1. Multi-fragment chat quote matching real #t38002 shape (including blank "> " lines, no body.re, no body.topic).
	multiQuoteText := strings.Join([]string{
		"[引用 1] 聊天消息 e1 · Collie · 17:47",
		"> 合规策略（入网检测）｜状态、服务端技术评审",
		"",
		"[引用 2] 聊天消息 e1 · Collie · 17:47",
		"> 条件任务 / 自动任务",
		"> ",
		"",
		"就上面的这些加一下，其他的不动",
	}, "\n")
	ack1 := postSay(map[string]any{
		"text":      multiQuoteText,
		"client_id": "cid-chat-quote-1",
	})
	if ack1["topic"] != "六方分工表巡检" {
		t.Fatalf("multi-fragment quote ack topic = %v, want 六方分工表巡检", ack1["topic"])
	}
	sp.mu.Lock()
	eQuote, _ := sp.entryLocked(ack1["entry"].(string))
	trQuote := sp.st.trigger(ack1["trigger"].(string))
	sp.mu.Unlock()
	if eQuote == nil || eQuote.Topic != "六方分工表巡检" {
		t.Fatalf("stored chat-quote entry = %+v, want topic 六方分工表巡检", eQuote)
	}
	delivery := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{trQuote}, larkDelivery{}, false, 120)
	if !strings.Contains(delivery, "· [topic: 六方分工表巡检] ·") {
		t.Fatalf("router delivery missing topic tag for chat fragment quote:\n%s", delivery)
	}

	// 2. Chat fragment quote overrides explicit topic (quote priority), and mixed file + chat quotes still resolve.
	mixedFileAndChat := "[引用 1] devbox:~/proposal.md · 第 1–3 行 · 版本 3f9a1c2（17:47 读取）\n> 提案片段\n意见：保留\n\n[引用 2] 聊天消息 e1 · Collie · 17:47\n> 表格更新\n\n确认"
	ack2 := postSay(map[string]any{
		"text":      mixedFileAndChat,
		"topic":     "话题B",
		"client_id": "cid-chat-quote-priority",
	})
	if ack2["topic"] != "六方分工表巡检" {
		t.Fatalf("chat-quote priority ack topic = %v, want 六方分工表巡检", ack2["topic"])
	}

	// 3. Whole-message re still wins over chat fragment quotes.
	ack3 := postSay(map[string]any{
		"text":      "[引用 1] 聊天消息 e1 · Collie · 17:47\n> 片段\n\n回答话题B",
		"re":        "e2",
		"client_id": "cid-re-wins",
	})
	if ack3["topic"] != "话题B" {
		t.Fatalf("whole-message re priority ack topic = %v, want 话题B", ack3["topic"])
	}

	// 4. Conflicting chat fragment quotes (two distinct topics) fall back to explicit topic (or empty if none).
	conflictText := "[引用 1] 聊天消息 e1 · Collie · 17:47\n> 片段A\n\n[引用 2] 聊天消息 e2 · Collie · 17:48\n> 片段B\n\n对比一下"
	ackConflictNone := postSay(map[string]any{
		"text":      conflictText,
		"client_id": "cid-conflict-none",
	})
	if _, hasTopic := ackConflictNone["topic"]; hasTopic {
		t.Fatalf("conflicting chat quotes without explicit topic should stay untagged, got %v", ackConflictNone["topic"])
	}
	ackConflictExplicit := postSay(map[string]any{
		"text":      conflictText,
		"topic":     "对比汇总",
		"client_id": "cid-conflict-explicit",
	})
	if ackConflictExplicit["topic"] != "对比汇总" {
		t.Fatalf("conflicting chat quotes with explicit topic = %v, want 对比汇总", ackConflictExplicit["topic"])
	}

	// 5. Non-leading quote syntax inside normal body text must not trigger topic inheritance.
	ackInline := postSay(map[string]any{
		"text":      "这是一段示例：\n[引用 1] 聊天消息 e1 · Collie · 17:47\n> 伪引用",
		"client_id": "cid-non-leading",
	})
	if _, hasTopic := ackInline["topic"]; hasTopic {
		t.Fatalf("non-leading quote text should not inherit topic, got %v", ackInline["topic"])
	}

	// 6. Historical pre-fix untagged chat-quote entry already persisted in SQLite (Topic:"", Re:nil)
	//    is still recovered by GET /api/super/topic via expandTopicQuoteChain and indexed query plan,
	//    while a historical conflicting multi-topic chat quote stays excluded.
	sp.mu.Lock()
	legacyGood := &Entry{
		ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: at.Add(12 * time.Minute),
		Text: "[引用 1] 聊天消息 e1 · Collie · 17:47\n> 历史片段\n\n历史补录 query",
	}
	legacyConflict := &Entry{
		ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, At: at.Add(13 * time.Minute),
		Text: conflictText,
	}
	sp.st.Entries = append(sp.st.Entries, legacyGood, legacyConflict)
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	// Evict everything from memory to exercise SQLite-only recovery.
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.mu.Unlock()

	res := call(http.MethodGet, "/api/super/topic?name=六方分工表巡检", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET /api/super/topic = %d: %s", res.Code, res.Body.String())
	}
	var topicResp struct{ Entries []Entry }
	if err := json.Unmarshal(res.Body.Bytes(), &topicResp); err != nil {
		t.Fatalf("decode topic response: %v", err)
	}
	gotIDs := make(map[string]bool, len(topicResp.Entries))
	for _, e := range topicResp.Entries {
		gotIDs[e.ID] = true
	}
	for _, wantID := range []string{"e1", ack1["entry"].(string), ack2["entry"].(string), legacyGood.ID} {
		if !gotIDs[wantID] {
			t.Fatalf("topic response missing %s; got entries = %+v", wantID, topicResp.Entries)
		}
	}
	if gotIDs[legacyConflict.ID] {
		t.Fatalf("conflicting historical chat quote %s must not be adopted into 六方分工表巡检", legacyConflict.ID)
	}

	// Verify SQLite uses the partial index entries_untagged_quote for historical recovery.
	rows, err := sp.db.Query(`EXPLAIN QUERY PLAN SELECT data FROM entries
		WHERE json_valid(data)
		  AND data->>'role' = 'user'
		  AND COALESCE(data->>'topic', '') = ''
		  AND COALESCE(json_extract(data, '$.removed'), 0) = 0
		  AND thread != 'workbench:asks'
		  AND substr(COALESCE(data->>'text', ''), 1, 4) = '[引用 '
		ORDER BY n DESC LIMIT 10`)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	if !strings.Contains(plan.String(), "USING INDEX entries_untagged_quote") {
		t.Fatalf("expected query plan to use partial index entries_untagged_quote, got:\n%s", plan.String())
	}
}
