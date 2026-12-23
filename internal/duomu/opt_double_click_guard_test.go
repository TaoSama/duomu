package duomu

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"
)

func countOptionReplies(sp *Super, targetID string) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, e := range sp.st.Entries {
		if e != nil && !e.Removed && e.Role == "user" && e.Re != nil && e.Re.Entry == targetID {
			n++
		}
	}
	return n
}

func countChatTriggers(sp *Super) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, tr := range sp.st.Triggers {
		if tr != nil && tr.Source == "chat" {
			n++
		}
	}
	return n
}

func TestSuperSayOptionDoubleClickConcurrentGuard(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	card, _ := sp.Reply(mainThread, "旧容器不清理问题怎么处理？", "", []string{
		"改脚本根治自动清理并配日志轮转（推荐）",
		"仅手工清理一次",
	})

	// Race two concurrent option clicks with distinct client_ids (double-tap / two tabs).
	const workers = 6
	start := make(chan struct{})
	codes := make([]int, workers)
	bodies := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			opt := "改脚本根治自动清理并配日志轮转（推荐）"
			if idx%2 == 1 {
				opt = "仅手工清理一次"
			}
			rec := call(http.MethodPost, "/api/super/say", map[string]any{
				"text":      opt,
				"re":        card.ID,
				"pick":      true,
				"client_id": "cid-race-" + string(rune('a'+idx)),
			})
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()

	okCount, conflictCount := 0, 0
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("worker %d status = %d, want 200 or 409: %s", i, code, bodies[i])
		}
	}
	if okCount != 1 || conflictCount != workers-1 {
		t.Fatalf("ok=%d conflict=%d (codes=%v), want 1 ok and %d conflicts", okCount, conflictCount, codes, workers-1)
	}
	if got := countOptionReplies(sp, card.ID); got != 1 {
		t.Fatalf("user replies to %s = %d, want 1", card.ID, got)
	}
	if got := countChatTriggers(sp); got != 1 {
		t.Fatalf("chat triggers = %d, want 1", got)
	}
}

func TestSuperSayOptionSettledGuardsAndIdempotency(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	card, _ := sp.Reply(mainThread, "旧容器怎么处理？", "", []string{"根治（推荐）", "暂不处理"})

	// First click settles the ordinary --opt card.
	first := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "根治（推荐）",
		"re":        card.ID,
		"pick":      true,
		"client_id": "cid-first",
	})
	if first.Code != http.StatusOK {
		t.Fatalf("first pick = %d: %s", first.Code, first.Body.String())
	}
	var firstAck struct {
		Entry   string `json:"entry"`
		Trigger string `json:"trigger"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstAck); err != nil {
		t.Fatal(err)
	}

	// Same client_id retry must stay idempotent (200 with identical entry & trigger).
	retry := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "根治（推荐）",
		"re":        card.ID,
		"pick":      true,
		"client_id": "cid-first",
	})
	if retry.Code != http.StatusOK {
		t.Fatalf("same client_id retry = %d: %s", retry.Code, retry.Body.String())
	}
	var retryAck struct {
		Entry   string `json:"entry"`
		Trigger string `json:"trigger"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &retryAck); err != nil {
		t.Fatal(err)
	}
	if retryAck.Entry != firstAck.Entry || retryAck.Trigger != firstAck.Trigger {
		t.Fatalf("retry ack = %+v, want %+v", retryAck, firstAck)
	}

	// Distinct client_id second option click must return 409 Conflict with decision payload.
	second := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "根治（推荐）",
		"re":        card.ID,
		"pick":      true,
		"client_id": "cid-second",
	})
	if second.Code != http.StatusConflict {
		t.Fatalf("second pick = %d, want 409: %s", second.Code, second.Body.String())
	}
	var conflict struct {
		Error    string    `json:"error"`
		Decision *Decision `json:"decision"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Decision == nil || conflict.Decision.ID != card.ID || conflict.Decision.Status != decisionDone {
		t.Fatalf("conflict decision = %+v, want done for %s", conflict.Decision, card.ID)
	}

	// Delegate / write-own (answer:true) against already-settled card must also return 409.
	delegate := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "交给 Duomu",
		"re":        card.ID,
		"answer":    true,
		"pick":      true,
		"client_id": "cid-delegate",
	})
	if delegate.Code != http.StatusConflict {
		t.Fatalf("delegate on settled card = %d, want 409: %s", delegate.Code, delegate.Body.String())
	}

	// Legacy exact-option quote without pick:true against settled card must also return 409.
	legacy := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "暂不处理",
		"re":        card.ID,
		"client_id": "cid-legacy",
	})
	if legacy.Code != http.StatusConflict {
		t.Fatalf("legacy exact-option pick on settled card = %d, want 409: %s", legacy.Code, legacy.Body.String())
	}

	if got := countOptionReplies(sp, card.ID); got != 1 {
		t.Fatalf("replies after blocked duplicates = %d, want 1", got)
	}
	if got := countChatTriggers(sp); got != 1 {
		t.Fatalf("triggers after blocked duplicates = %d, want 1", got)
	}

	// Ordinary non-option quoted follow-up on the settled card remains allowed.
	followUp := call(http.MethodPost, "/api/super/say", map[string]any{
		"text":      "顺便确认一下日志轮转保留几天？",
		"re":        card.ID,
		"client_id": "cid-followup",
	})
	if followUp.Code != http.StatusOK {
		t.Fatalf("ordinary quoted follow-up = %d, want 200: %s", followUp.Code, followUp.Body.String())
	}
}

func TestSuperSayOptionGuardAcrossDismissedExpiredDeferredAndDecideRace(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	// 1. Dismissed card rejects subsequent option pick.
	dismissed, _ := sp.Reply(mainThread, "忽略过的卡", "", []string{"继续", "算了"})
	if rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": dismissed.ID}); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d", rec.Code)
	}
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "继续", "re": dismissed.ID, "pick": true}); rec.Code != http.StatusConflict {
		t.Fatalf("pick on dismissed card = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// 2. Expired card rejects subsequent option pick.
	sp.mu.Lock()
	expired := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "过期卡", At: time.Now().Add(-8 * 24 * time.Hour),
		Options: []string{"执行", "跳过"},
	}
	sp.st.Entries = append(sp.st.Entries, expired)
	sp.changed()
	sp.mu.Unlock()
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "执行", "re": expired.ID, "pick": true}); rec.Code != http.StatusConflict {
		t.Fatalf("pick on expired card = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// 3. Deferred card allows first pick and rejects second pick.
	deferred, _ := sp.Reply(mainThread, "钉住免扰的卡", "", []string{"方案 A", "方案 B"})
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": deferred.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "方案 A", "re": deferred.ID, "pick": true, "client_id": "def-1"}); rec.Code != http.StatusOK {
		t.Fatalf("first pick on deferred card = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "方案 A", "re": deferred.ID, "pick": true, "client_id": "def-2"}); rec.Code != http.StatusConflict {
		t.Fatalf("second pick on deferred card = %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// 4. Race between POST /api/super/say and POST /api/super/decide: exactly one succeeds.
	raced, _ := sp.Reply(mainThread, "Web 和通知同时点", "", []string{"批准", "拒绝"})
	start := make(chan struct{})
	var wg sync.WaitGroup
	var sayCode, decideCode int
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		sayCode = call(http.MethodPost, "/api/super/say", map[string]any{
			"text": "批准", "re": raced.ID, "pick": true, "client_id": "race-web",
		}).Code
	}()
	go func() {
		defer wg.Done()
		<-start
		decideCode = call(http.MethodPost, "/api/super/decide", map[string]any{
			"id": raced.ID, "choice": "批准",
		}).Code
	}()
	close(start)
	wg.Wait()
	if !((sayCode == http.StatusOK && decideCode == http.StatusConflict) || (sayCode == http.StatusConflict && decideCode == http.StatusOK)) {
		t.Fatalf("say vs decide race = (%d, %d), want one 200 and one 409", sayCode, decideCode)
	}
	if got := countOptionReplies(sp, raced.ID); got != 1 {
		t.Fatalf("replies after say/decide race = %d, want 1", got)
	}
}
