package duomu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestExtWatchV7R2DeterministicWakeNewAndExistingThread(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")

	// 1. Target thread does not exist yet in memory: must not panic and must persist trigger ID.
	const newThread = "chat:v7-r2-new"
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindWatch,
		Name:         "Wake New Thread",
		Filter:       WatchFilter{Channel: larkxID, Chats: []string{"oc_p0_new"}, Keywords: []string{"deploy"}},
		Action:       watchActionWake,
		TargetThread: newThread,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_p0_new", ChatName: "Ops", ChatKind: chatGroup,
		ID: "m_p0_1", Sender: "ou_a", SenderName: "Alice", Text: "deploy now", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	thNew := sp.st.Threads[newThread]
	if thNew == nil || len(thNew.Triggers) != 1 {
		sp.mu.Unlock()
		t.Fatalf("new thread missing trigger in memory: %+v", thNew)
	}
	wantNewID := thNew.Triggers[0]
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Threads[newThread] == nil || !slices.Contains(reloaded.Threads[newThread].Triggers, wantNewID) {
		t.Fatalf("new thread trigger lost after saveState: %+v", reloaded.Threads[newThread])
	}

	// 2. Existing target thread: must preserve existing + newly committed trigger IDs across saveState.
	const existThread = "chat:v7-r2-existing"
	sp.mu.Lock()
	sp.st.Threads[existThread] = &Thread{ID: existThread, Triggers: []string{"t_old"}}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindWatch,
		Name:         "Wake Existing Thread",
		Filter:       WatchFilter{Channel: larkxID, Chats: []string{"oc_p0_exist"}, Keywords: []string{"alert"}},
		Action:       watchActionWake,
		TargetThread: existThread,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_p0_exist", ChatName: "Ops2", ChatKind: chatGroup,
		ID: "m_p0_2", Sender: "ou_b", SenderName: "Bob", Text: "alert cpu", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	thExist := sp.st.Threads[existThread]
	if thExist == nil || len(thExist.Triggers) != 2 || !slices.Contains(thExist.Triggers, "t_old") {
		sp.mu.Unlock()
		t.Fatalf("existing thread triggers corrupted in memory: %+v", thExist)
	}
	addedID := thExist.Triggers[1]
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	reloaded2, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded2.Threads[existThread] == nil || !slices.Contains(reloaded2.Threads[existThread].Triggers, addedID) {
		t.Fatalf("existing thread trigger overwritten by saveState: %+v", reloaded2.Threads[existThread])
	}
}

func TestExtWatchV7R2SemanticRulesBypassConvSwitchWithRestrictedGuard(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")

	var calls atomic.Int32
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 20}, nil
	})

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Auth Guard Rule",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_closed"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match", "llm_prompt": "handle", "reply_mode": watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. A conversation whose /ai switch is off still evaluates the rule.
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_closed", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "m_closed_1", Sender: "ou_ext", SenderName: "Eve", Text: "please read secret", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("closed conversation skipped rule evaluation: calls=%d", calls.Load())
	}

	sp.mu.Lock()
	var trig *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == rule.ID {
			trig = tr
			break
		}
	}
	if trig == nil {
		sp.mu.Unlock()
		t.Fatal("expected watch trigger for a rule hit in a closed conversation")
	}
	if trig.WatchOriginSource != larkSource || trig.WatchOriginThread != "ext:larkx:oc_closed" || trig.LarkRequest == nil || trig.LarkRequest.Actor != larkMember {
		sp.mu.Unlock()
		t.Fatalf("missing lark guard metadata on watch trigger: %+v", trig)
	}
	deliv, ok := sp.larkDeliveryLocked(trig)
	if !ok || deliv.mode != larkRestricted || deliv.actor != larkMember {
		sp.mu.Unlock()
		t.Fatalf("want restricted member delivery, got ok=%v deliv=%+v", ok, deliv)
	}
	var prompt strings.Builder
	deliv.writePrompt(&prompt, trig, routerName, "collie")
	if !strings.Contains(prompt.String(), "Duomu 飞书投递标记") || !strings.Contains(prompt.String(), "This request is restricted") {
		sp.mu.Unlock()
		t.Fatalf("missing restricted prompt markers: %s", prompt.String())
	}
	sp.routerTurn = &routerTurn{Pane: "%1", StartedAt: time.Now(), Triggers: []string{trig.ID}}
	if !sp.routerOnExternalLocked(true) {
		sp.mu.Unlock()
		t.Fatal("routerOnExternalLocked must return true for non-owner semantic watch trigger")
	}
	sp.mu.Unlock()

	if replyOK, err := h.larkxReplyAllowed(&OutboxItem{Trigger: trig.ID}); err != nil || !replyOK {
		t.Fatalf("queued rule reply in closed conversation = %t, %v; want true, nil", replyOK, err)
	}

	// 2. Opening the conversation keeps delivery, and re-closing it never revokes rule triggers.
	authorizeLarkGroupForTest(t, h, "oc_closed", "Closed Group")
	sp.mu.Lock()
	_, okOpen := sp.larkDeliveryLocked(trig)
	sp.mu.Unlock()
	if !okOpen {
		t.Fatal("public conversation must keep rule trigger deliverable")
	}
	if _, _, err := h.store.changeConv(convID(larkxID, "oc_closed"), func(c *InboxConv) error {
		c.On = false
		c.Anyone = false
		c.AllowDangerous = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	_, okAfter := sp.larkDeliveryLocked(trig)
	sp.mu.Unlock()
	if !okAfter {
		t.Fatal("turning the /ai switch off must not revoke a queued rule trigger")
	}
	if replyOK, err := h.larkxReplyAllowed(&OutboxItem{Trigger: trig.ID}); err != nil || !replyOK {
		t.Fatalf("larkxReplyAllowed after switch off = %t, %v; want true, nil", replyOK, err)
	}
}

func TestExtWatchV7R2RejectsDocScopeAndEmptyGroup(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	baseSem := map[string]any{
		"provider_id": "sm_1", "model": "m1",
		"filter_prompt": "check", "llm_prompt": "handle", "reply_mode": watchReplyModeApproval,
	}

	for _, tc := range []struct {
		name   string
		filter WatchFilter
	}{
		{"doc_in_scopes", WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDoc}}},
		{"doc_in_single_scope", WatchFilter{Channel: larkxID, Scope: watchScopeDoc}},
		{"empty_group_scopes", WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: nil}},
		{"empty_group_single_scope", WatchFilter{Channel: larkxID, Scope: watchScopeGroup, Chats: nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := sp.addWatch(watchCreateSpec{
				Kind:     watchKindRule,
				Name:     tc.name,
				Enabled:  boolPtr(true),
				Action:   watchActionSemantic,
				Filter:   tc.filter,
				Semantic: baseSem,
			}); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}

	validRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Valid Group",
		Enabled:  boolPtr(true),
		Action:   watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_g1"}},
		Semantic: baseSem,
	})
	if err != nil {
		t.Fatalf("valid group rule rejected: %v", err)
	}
	emptyChats := []string{}
	emptyScope := []string{watchScopeGroup}
	if _, _, err := sp.updateWatch(validRule.ID, watchUpdateSpec{
		Filter: &WatchFilter{Channel: larkxID, Scopes: emptyScope, Chats: emptyChats},
	}); err == nil {
		t.Fatal("expected updateWatch with empty group chats to be rejected")
	}
}

func TestExtWatchV7R2LarkBotCoexistenceFunnel(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	h.mu.Lock()
	h.cat[larkBotID] = fakeManifest(larkBotID, "archive")
	h.sets[larkBotID] = ExtSetting{ID: larkBotID, Enabled: true}
	h.mu.Unlock()
	authorizeLarkGroupForTest(t, h, "oc_coexist", "Coexist Group")

	var calls atomic.Int32
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "coexist hit", LatencyMs: 15}, nil
	})

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Coexist Rule",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_coexist"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match", "llm_prompt": "handle", "reply_mode": watchReplyModeApproval,
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_coexist", ChatName: "Coexist Group", ChatKind: chatGroup,
		ID: "m_co_1", Sender: "ou_member", SenderName: "Dan", Text: "status update", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("lark-bot coexistence bypassed semantic funnel: calls=%d, want 1", calls.Load())
	}
}

func TestExtWatchV7R2StatsWindowConcurrencyRace(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	sp.s.auths = newAuth(sp.db, "race-token")
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Race Stats Rule",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": "sm_1", "model": "m1",
			"filter_prompt": "match", "llm_prompt": "handle", "reply_mode": watchReplyModeAuto,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				key := "larkx:dm:w" + string(rune('0'+worker)) + "_" + string(rune('a'+j))
				verdict := watchVerdictSkip
				if j%2 == 0 {
					verdict = watchVerdictHit
				}
				sp.recordWatchSemanticOutcome(rule.ID, key, verdict, "ok", 25, IngressEvent{
					Channel: larkxID, ChatKind: "dm", Chat: "dm", SenderName: "U", Text: "msg",
				}, time.Now())
				if verdict == watchVerdictHit {
					_, _ = sp.recordWatchReplySent(rule.ID, key, watchReplyKindAuto)
				}
			}
		}(i)
	}
	for _, win := range []string{"today", "7d", "all"} {
		wg.Add(1)
		go func(w string) {
			defer wg.Done()
			for j := 0; j < 12; j++ {
				req := httptest.NewRequest(http.MethodGet, "/api/super/watches?all=1&kind=rule&channel=larkx&window="+w, nil)
				req.Header.Set("Authorization", "Bearer race-token")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("GET watches window=%s status=%d", w, rec.Code)
				}
			}
		}(win)
	}
	wg.Wait()

	perRule, total, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if perRule[rule.ID].Consumed != 60 || perRule[rule.ID].Matched != 30 || total.AutoReplied != 30 {
		t.Fatalf("unexpected concurrent stats: rule=%+v total=%+v", perRule[rule.ID], total)
	}
}

func TestSmallModelRandReadErrorHandled(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	orig := smallModelRandRead
	smallModelRandRead = func([]byte) (int, error) { return 0, errors.New("entropy unavailable") }
	t.Cleanup(func() { smallModelRandRead = orig })

	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "Failing Rand",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      "https://api.example.invalid/v1",
		Models:       []string{"m1"},
		DefaultModel: "m1",
		APIKey:       "sk-1",
	}); err == nil || !strings.Contains(err.Error(), "entropy unavailable") {
		t.Fatalf("expected crypto/rand error to propagate, got %v", err)
	}
}
