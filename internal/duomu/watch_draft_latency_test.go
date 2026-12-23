package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestWatchSelfReplyCancelsCollectingBatchAndQueuedTriggers(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	// Create a closed DM conversation (On=false) like a normal watch-only DM.
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_carpool_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "你好", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "周末拼车咨询",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":       watchFilterModeExact,
			"filter_exact":      "上车点\n行李箱\n酒店",
			"exec_mode":         watchExecModeLLM,
			"llm_prompt":        "根据拼车 FAQ 起草回复",
			"reply_mode":        watchReplyModeApproval,
			"include_ai_footer": true,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatalf("add watch: %v", err)
	}

	conv := convID(larkxID, "oc_carpool_dm")
	dmEv := func(id, text string, at time.Time) IngressEvent {
		return IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_carpool_dm", ChatName: "Alice", ChatKind: watchScopeDM,
			Thread: extThreadPrefix + conv, MsgID: id, MsgKey: conv + ":" + id,
			Sender: "ou_alice", SenderName: "Alice", Text: text, Live: true, At: at,
			InboxHref: "#/inbox/larkx/oc_carpool_dm", LarkReq: &larkRequest{Actor: larkMember},
		}
	}

	// First message flushes into a queued trigger before the user replies.
	finishWatchBatchTestEvent(t, sp, rule.ID, dmEv("m1", "上车点", now))
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush m1: n=%d err=%v", n, err)
	}
	queued := watchRuleTriggers(sp, rule.ID)
	if len(queued) != 1 || queued[0].Status != "queued" {
		t.Fatalf("expected 1 queued trigger before self reply, got %+v", queued)
	}

	// Second message enters a collecting batch; user manually replies 2s later in Feishu.
	now = base.Add(6 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, dmEv("m2", "行李箱", now))

	// A Collie-sent echo must NOT invalidate pending batches or triggers.
	now = base.Add(7 * time.Second)
	if err := h.store.putOut(&OutboxItem{Ref: "o_echo", Conv: conv, MessageID: "m_echo", Text: "自动确认", At: now}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_carpool_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_echo", Sender: "ou_me", SenderName: "我", Owner: true, Text: "自动确认", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if queued[0].Status != "queued" {
		t.Fatalf("echo cancelled queued trigger: status=%q", queued[0].Status)
	}

	// Human manually replies in Feishu (Owner=true, not our outbox echo).
	now = base.Add(8 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_carpool_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_self", Sender: "ou_me", SenderName: "我", Owner: true, Text: "没问题", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Collecting batch must be cancelled with reason self_replied.
	if status, reason := watchBatchRuleStatus(t, sp, rule.ID); status != watchBatchStatusCancelled || reason != watchBatchCancelSelfReplied {
		t.Fatalf("collecting batch after self reply: status=%q reason=%q, want %q/%q",
			status, reason, watchBatchStatusCancelled, watchBatchCancelSelfReplied)
	}
	// Queued trigger must be marked ignored with self-replied reason.
	sp.mu.Lock()
	trigStatus := queued[0].Status
	trigNote := queued[0].PromptNote
	sp.mu.Unlock()
	if trigStatus != "ignored" || !strings.Contains(trigNote, watchSelfRepliedReason) {
		t.Fatalf("queued trigger after self reply: status=%q note=%q", trigStatus, trigNote)
	}
	// Advancing past quiet window must not flush the cancelled collecting batch.
	now = base.Add(15 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("cancelled batch flushed: n=%d err=%v", n, err)
	}
	// Hit ledger should record the self-reply cancellation reason.
	hits := watchBatchHitsByKey(t, sp, rule.ID)
	for _, key := range []string{conv + ":m1", conv + ":m2"} {
		hit, ok := hits[key]
		if !ok || hit.ReplyKind != watchReplyCancelledSelfReplied || !strings.Contains(hit.Summary, watchSelfRepliedReason) {
			t.Fatalf("hit %s = %+v, want reply_kind=%q and summary containing %q",
				key, hit, watchReplyCancelledSelfReplied, watchSelfRepliedReason)
		}
	}

	// A new incoming message AFTER the human's manual reply must still trigger normally.
	now = base.Add(20 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, dmEv("m3", "酒店", now))
	now = base.Add(24 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("new message after self reply failed to flush: n=%d err=%v", n, err)
	}
}

func TestWatchDraftReplyRejectedAfterSelfReply(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_draft_guard", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "你好", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "周末拼车咨询",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":       watchFilterModeExact,
			"filter_exact":      "上车点",
			"exec_mode":         watchExecModeLLM,
			"llm_prompt":        "起草回复",
			"reply_mode":        watchReplyModeApproval,
			"include_ai_footer": true,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	conv := convID(larkxID, "oc_draft_guard")
	ev := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: "oc_draft_guard", ChatName: "Alice", ChatKind: watchScopeDM,
		Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
		Sender: "ou_alice", SenderName: "Alice", Text: "上车点", Live: true, At: now,
		InboxHref: "#/inbox/larkx/oc_draft_guard", LarkReq: &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, ev)
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]

	// Simulate trigger already delivered to Router before the human manually replies.
	sp.mu.Lock()
	trig.Status = "delivered"
	sp.mu.Unlock()

	// Human manually replies in Feishu while Router is still drafting.
	now = base.Add(10 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_draft_guard", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_self", Sender: "ou_me", SenderName: "我", Owner: true, Text: "都能上车", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Router now tries to submit --draft; must be rejected with self-replied error.
	rem := &inboxReminder{
		Href:            "#/inbox/larkx/oc_draft_guard",
		Draft:           "都可以上车",
		WatchRuleID:     trig.WatchRuleID,
		WatchMsgKey:     trig.WatchMsgKey,
		WatchNoAIFooter: trig.WatchNoAIFooter,
		WatchBatchID:    trig.WatchBatchID,
	}
	_, _, err = sp.replyWithAutoPick(mainThread, "已起草拼车回复", trig.ID, nil, false, rem, nil, "", "", "", nil)
	if err == nil || !watchReplyRefused(err) || !strings.Contains(err.Error(), watchSelfRepliedReason) {
		t.Fatalf("expected refused self-replied draft error, got err=%v", err)
	}
}

func TestWatchReplyCrossRuleDedupSpecificBeatsGeneric(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	now := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// Generic catch-all rule added FIRST (earlier CreatedAt, broader scope) to ensure
	// specificity beats insertion order.
	genericRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "找我要东西或问我问题（通用兜底）",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM, watchScopeAllGroups}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"provider_id":   pid,
			"model":         "gpt-luna-mini",
			"filter_prompt": "判断对方是否在找我问问题或要东西",
			"llm_prompt":    "帮我起草回复，我审批后发",
			"reply_mode":    watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	specificRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "周末拼车咨询",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"provider_id":   pid,
			"model":         "gpt-luna-mini",
			"filter_prompt": "判断私聊消息是否是周末拼车行程、上车点、时间或行李咨询",
			"llm_prompt":    strings.Repeat("拼车行程细节与上车点说明：", 40),
			"reply_mode":    watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var genericCalls, specificCalls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		if rule.ID == specificRule.ID {
			specificCalls.Add(1)
			if strings.Contains(ev.Text, "上车") {
				return IngressSemanticResult{Verdict: watchActionWake, Summary: "拼车咨询命中"}, nil
			}
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "非拼车"}, nil
		}
		if rule.ID == genericRule.ID {
			genericCalls.Add(1)
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "通用提问命中"}, nil
		}
		return IngressSemanticResult{Verdict: watchActionIgnore}, nil
	}
	sp.mu.Unlock()

	// Message 1 matches BOTH rules: only specificRule should claim it; genericRule should be skipped.
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_dedup_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_carpool", Sender: "ou_alice", SenderName: "Alice", Text: "明天在哪里上车", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if got := len(watchRuleTriggers(sp, specificRule.ID)); got != 1 {
		t.Fatalf("specific rule triggers = %d, want 1", got)
	}
	if got := len(watchRuleTriggers(sp, genericRule.ID)); got != 0 {
		t.Fatalf("generic rule triggers = %d, want 0 (deduped by specific rule)", got)
	}
	if genericCalls.Load() != 0 {
		t.Fatalf("generic rule hook ran %d times despite specific rule claiming first", genericCalls.Load())
	}

	// Message 2 misses specificRule and must fall back to genericRule.
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_dedup_dm", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_general", Sender: "ou_alice", SenderName: "Alice", Text: "方便发一下昨天的会议纪要吗", At: now.Add(time.Second), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if got := len(watchRuleTriggers(sp, genericRule.ID)); got != 1 {
		t.Fatalf("generic fallback rule triggers = %d, want 1", got)
	}
	if specificCalls.Load() != 2 || genericCalls.Load() != 1 {
		t.Fatalf("calls specific=%d generic=%d, want 2 and 1", specificCalls.Load(), genericCalls.Load())
	}
}

func TestWatchBatchPromptKeepsOriginalMessagesAndMsgKeysBeforeTruncation(t *testing.T) {
	rule := ExtWatchRule{
		ID:   "w_long",
		Name: "周末拼车咨询",
		Semantic: map[string]any{
			"exec_mode":  watchExecModeLLM,
			"reply_mode": watchReplyModeApproval,
			"llm_prompt": strings.Repeat("详细规则说明与FAQ条目，请核对集合时间、费用和上车地点。", 50),
		},
	}
	now := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	items := []watchBatchItem{
		{
			MsgKey: "larkx:oc_1:m1",
			Event: IngressEvent{
				Channel: larkxID, ConvID: "larkx:oc_1", Chat: "oc_1", ChatName: "Alice", ChatKind: watchScopeDM,
				Thread: "ext:larkx:oc_1", MsgID: "m1", MsgKey: "larkx:oc_1:m1",
				SenderName: "Alice", Text: "东门和西门都能上车吗", At: now, InboxHref: "#/inbox/larkx/oc_1",
			},
		},
		{
			MsgKey: "larkx:oc_1:m2",
			Event: IngressEvent{
				Channel: larkxID, ConvID: "larkx:oc_1", Chat: "oc_1", ChatName: "Alice", ChatKind: watchScopeDM,
				Thread: "ext:larkx:oc_1", MsgID: "m2", MsgKey: "larkx:oc_1:m2",
				SenderName: "Alice", Text: "我可能带个行李箱", At: now.Add(4 * time.Second), InboxHref: "#/inbox/larkx/oc_1",
			},
		},
	}
	prompt := formatWatchBatchWakePrompt(rule, watchReplyModeApproval, items)
	var rendered strings.Builder
	writeDeliveryText(&rendered, &Trigger{ID: "t1", Source: watchSource}, routerName, "duomu", prompt, false)
	out := rendered.String()

	for _, want := range []string{"larkx:oc_1:m1", "东门和西门都能上车吗", "larkx:oc_1:m2", "我可能带个行李箱"} {
		if !strings.Contains(out, want) {
			t.Fatalf("truncated delivery lost %q; rendered:\n%s", want, out)
		}
	}
	if !strings.Contains(prompt, `--draft "<草稿>" --re <当前事件ID> "<简短说明>"`) {
		t.Fatalf("batch prompt --draft example missing required body argument:\n%s", prompt)
	}
}

func TestDeliveryBatchCoalescesSameConversationWatchTriggers(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 46, 30, 0, time.Local)
	mkWatch := func(id, thread, ruleID, mode string, at time.Time) *Trigger {
		return &Trigger{
			ID: id, Source: watchSource, Thread: mainThread, At: at, Status: "queued",
			WatchOriginSource: larkSource, WatchOriginThread: thread, WatchOriginChatKind: watchScopeDM,
			WatchRuleID: ruleID, WatchReplyMode: mode,
			LarkRequest: &larkRequest{Actor: larkMember},
		}
	}
	t1 := mkWatch("t1", "ext:larkx:oc_dm_a", "w1", watchReplyModeApproval, now.Add(-120*time.Second))
	worker := &Trigger{ID: "w_mid", Source: "worker", Thread: mainThread, At: now.Add(-110 * time.Second), Status: "queued"}
	t2 := mkWatch("t2", "ext:larkx:oc_dm_a", "w1", watchReplyModeApproval, now.Add(-100*time.Second))
	otherConv := mkWatch("t_other", "ext:larkx:oc_dm_b", "w1", watchReplyModeApproval, now.Add(-90*time.Second))
	otherRule := mkWatch("t_rule2", "ext:larkx:oc_dm_a", "w2", watchReplyModeApproval, now.Add(-85*time.Second))
	otherMode := mkWatch("t_auto", "ext:larkx:oc_dm_a", "w1", watchReplyModeAuto, now.Add(-80*time.Second))
	t3 := mkWatch("t3", "ext:larkx:oc_dm_a", "w1", watchReplyModeApproval, now.Add(-60*time.Second))

	sp := &Super{nowFn: func() time.Time { return now }}
	queue := []*Trigger{t1, worker, t2, otherConv, otherRule, otherMode, t3}
	batch, tracked := sp.routerDeliveryBatchLocked(queue, false)
	if tracked {
		t.Fatal("watch batch should not be tracked")
	}
	if !slices.Equal(batch, []*Trigger{t1, t2, t3}) {
		t.Fatalf("got batch %v, want [t1 t2 t3] coalesced into one router turn", triggerIDs(batch))
	}
}

func TestDeliveryBatchDMApprovalAgingAndWorkerAntiStarvation(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 45, 0, 0, time.Local)
	mkDMApproval := func(id, chat string, at time.Time) *Trigger {
		return &Trigger{
			ID: id, Source: watchSource, Thread: mainThread, At: at, Status: "queued",
			WatchOriginSource: larkSource, WatchOriginThread: "ext:larkx:" + chat, WatchOriginChatKind: watchScopeDM,
			WatchRuleID: "w1", WatchReplyMode: watchReplyModeApproval,
			LarkRequest: &larkRequest{Actor: larkMember},
		}
	}

	// Case 1: Busy queue led by a fresh worker burst; a DM approval watch behind it must
	// preempt the worker batch instead of waiting behind an unbounded worker sweep.
	t.Run("dm approval preempts fresh worker burst", func(t *testing.T) {
		w1 := &Trigger{ID: "w1", Source: "worker", Thread: mainThread, At: now.Add(-20 * time.Second)}
		dm := mkDMApproval("dm1", "oc_1", now.Add(-15*time.Second))
		w2 := &Trigger{ID: "w2", Source: "worker", Thread: mainThread, At: now.Add(-5 * time.Second)}
		sp := &Super{nowFn: func() time.Time { return now }}
		batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{w1, dm, w2}, false)
		if !slices.Equal(batch, []*Trigger{dm}) {
			t.Fatalf("got %v, want DM approval [dm1] ahead of fresh workers", triggerIDs(batch))
		}
	})

	// Case 2: After one external turn, an aged DM approval watch (waiting 40s) must NOT
	// be jumped by brand-new 2s worker reports (the old routerPreferOrdinary 1:20 starvation bug).
	t.Run("aged external beats brand-new worker after one external turn", func(t *testing.T) {
		agedDM := mkDMApproval("dm_aged", "oc_2", now.Add(-40*time.Second))
		freshWorker := &Trigger{ID: "w_new", Source: "worker", Thread: mainThread, At: now.Add(-2 * time.Second)}
		sp := &Super{nowFn: func() time.Time { return now }, routerConsecutiveExternal: 1}
		batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{agedDM, freshWorker}, false)
		if !slices.Equal(batch, []*Trigger{agedDM}) {
			t.Fatalf("got %v, want aged DM [dm_aged] ahead of 2s worker", triggerIDs(batch))
		}
	})

	// Case 3: Worker anti-starvation — after hitting the consecutive external cap, ordinary
	// worker reports MUST get a turn even if more DM approval watches keep arriving.
	t.Run("workers are not starved by continuous external flood", func(t *testing.T) {
		dm := mkDMApproval("dm_flood", "oc_3", now.Add(-10*time.Second))
		w1 := &Trigger{ID: "w1", Source: "worker", Thread: mainThread, At: now.Add(-30 * time.Second)}
		w2 := &Trigger{ID: "w2", Source: "worker", Thread: mainThread, At: now.Add(-25 * time.Second)}
		sp := &Super{nowFn: func() time.Time { return now }, routerConsecutiveExternal: routerMaxConsecutiveExternal}
		batch, _ := sp.routerDeliveryBatchLocked([]*Trigger{dm, w1, w2}, false)
		if !slices.Equal(batch, []*Trigger{w1, w2}) {
			t.Fatalf("got %v, want worker batch [w1 w2] after consecutive external cap", triggerIDs(batch))
		}
	})
}

func TestWatchSelfReplyCancelsInFlightSemanticDecision(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	base := time.Date(2026, 12, 22, 20, 46, 18, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_inflight", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "在吗", At: base.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "周末拼车咨询",
		Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Action:       watchActionSemantic,
		TargetThread: mainThread,
		Semantic: map[string]any{
			"filter_mode":       watchFilterModeExact,
			"filter_exact":      "可能有行李箱",
			"exec_mode":         watchExecModeLLM,
			"llm_prompt":        "起草回复",
			"reply_mode":        watchReplyModeApproval,
			"include_ai_footer": true,
		},
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Human replies 2s after Alice's message, before the async classifier finishes.
	now = base.Add(2 * time.Second)
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_inflight", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m_self", Sender: "ou_me", SenderName: "我", Owner: true, Text: "没问题", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	// Classifier returns hit 1s later for Alice's earlier message.
	now = base.Add(3 * time.Second)
	conv := convID(larkxID, "oc_inflight")
	ev := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: "oc_inflight", ChatName: "Alice", ChatKind: watchScopeDM,
		Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
		Sender: "ou_alice", SenderName: "Alice", Text: "可能有行李箱", Live: true, At: base,
		InboxHref: "#/inbox/larkx/oc_inflight", LarkReq: &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, ev)

	now = base.Add(10 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("stale in-flight semantic hit still flushed: n=%d err=%v", n, err)
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("stale in-flight semantic hit created %d triggers, want 0", got)
	}
	hits := watchBatchHitsByKey(t, sp, rule.ID)
	if hit := hits[conv+":m1"]; hit.ReplyKind != watchReplyCancelledSelfReplied || !strings.Contains(hit.Summary, watchSelfRepliedReason) {
		t.Fatalf("in-flight hit = %+v, want cancelled_self_replied", hit)
	}
}

func TestWatchReplyCrossRuleConcurrentDBClaimDedup(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest(larkxID, "archive")
	now := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_db_dedup", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "你好", At: now.Add(-time.Minute), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	mkRule := func(name string, once bool) *ExtWatchRule {
		r, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         name,
			Once:         once,
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":  watchFilterModeExact,
				"filter_exact": "上车点",
				"exec_mode":    watchExecModeLLM,
				"llm_prompt":   "起草",
				"reply_mode":   watchReplyModeApproval,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r1 := mkRule("规则A", false)
	r2 := mkRule("规则B", true)

	conv := convID(larkxID, "oc_db_dedup")
	ev := IngressEvent{
		Channel: larkxID, ConvID: conv, Chat: "oc_db_dedup", ChatName: "Alice", ChatKind: watchScopeDM,
		Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
		Sender: "ou_alice", SenderName: "Alice", Text: "上车点", Live: true, At: now,
		InboxHref: "#/inbox/larkx/oc_db_dedup", LarkReq: &larkRequest{Actor: larkMember},
	}
	finishWatchBatchTestEvent(t, sp, r1.ID, ev)
	finishWatchBatchTestEvent(t, sp, r2.ID, ev)

	if got := len(watchRuleTriggers(sp, r1.ID)); got != 1 {
		t.Fatalf("r1 triggers = %d, want 1", got)
	}
	if got := len(watchRuleTriggers(sp, r2.ID)); got != 0 {
		t.Fatalf("r2 triggers = %d, want 0 (DB claim dedup)", got)
	}
	sp.mu.Lock()
	_, curR2 := sp.watchByIDLocked(r2.ID)
	sp.mu.Unlock()
	if !curR2.Enabled {
		t.Fatal("deduped once rule should not have been consumed")
	}
}

func TestDeliveryBatchCoalescedWatchEndToEndDelivery(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
	pane.sim = true
	base := time.Date(2026, 12, 22, 20, 44, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }

	conv := convID(larkxID, "oc_e2e_dm")
	var trigs []*Trigger
	for i := 1; i <= 3; i++ {
		tr := sp.Ingest(watchSource, mainThread, "w1", "消息原文 "+string(rune('0'+i)), "", routerName, "w1")
		sp.mu.Lock()
		tr.At = base.Add(time.Duration(i*5) * time.Second)
		tr.WatchOriginSource = larkSource
		tr.WatchOriginThread = extThreadPrefix + conv
		tr.WatchOriginChatKind = watchScopeDM
		tr.WatchRuleID = "w1"
		tr.WatchReplyMode = watchReplyModeApproval
		tr.LarkRequest = &larkRequest{Actor: larkOwner}
		sp.mu.Unlock()
		trigs = append(trigs, tr)
	}
	now = base.Add(30 * time.Second)
	sp.deliver(t.Context(), routerName, trigs)

	f.mu.Lock()
	prompts := slices.Clone(pane.said)
	f.mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("sent %d prompts, want 1 coalesced prompt", len(prompts))
	}
	prompt := prompts[0]
	for _, tr := range trigs {
		if tr.Status != "delivered" {
			t.Fatalf("trigger %s status = %q, want delivered", tr.ID, tr.Status)
		}
		if !strings.Contains(prompt, "#"+tr.ID+" · ") {
			t.Fatalf("coalesced prompt missing #%s:\n%s", tr.ID, prompt)
		}
	}
	if strings.Count(prompt, "Duomu 飞书投递标记") != 1 {
		t.Fatalf("expected 1 lark guard header in coalesced watch prompt, got %d", strings.Count(prompt, "Duomu 飞书投递标记"))
	}
	if !strings.Contains(prompt, "--re "+trigs[2].ID) {
		t.Fatalf("coalesced prompt missing latest --re guidance:\n%s", prompt)
	}
}

func triggerIDs(list []*Trigger) []string {
	out := make([]string, len(list))
	for i, t := range list {
		out[i] = t.ID
	}
	return out
}

func TestWatchAutoReplyRefusedAfterManualSelfReply(t *testing.T) {
	persistTrig := func(t *testing.T, sp *Super, tr *Trigger) {
		t.Helper()
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeTrigger(tx, tr); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("single_trigger_auto_reply_blocked_409_and_ledger_committed", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_guard", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_alice", SenderName: "Alice", Text: "你好", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "私聊自动回复护栏",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "上车点",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		conv := convID(larkxID, "oc_auto_guard")
		msgKey := conv + ":m1"
		// Record hit row in ext_watch_hits so we can verify ledger update commits on refusal.
		if _, err := sp.db.Exec(`INSERT INTO ext_watch_hits(rule_id, msg_key, verdict, summary, reply_kind, at) VALUES(?, ?, 'hit', 'matched', '', ?)`,
			rule.ID, msgKey, now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		trig := &Trigger{
			ID:                  "t_auto_single_1",
			Source:              watchSource,
			Status:              "delivered",
			Action:              "respond",
			Thread:              mainThread,
			At:                  now,
			WatchRuleID:         rule.ID,
			WatchMsgKey:         msgKey,
			WatchReplyMode:      watchReplyModeAuto,
			WatchOriginSource:   extThreadPrefix + larkxID,
			WatchOriginThread:   extThreadPrefix + conv,
			WatchOriginChatKind: watchScopeDM,
			WatchOriginMsgID:    "m1",
			WatchOriginAt:       now,
			WatchOriginSender:   "Alice",
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, trig)
		persistTrig(t, sp, trig)
		sp.mu.Unlock()

		// Human manually replies in Feishu while Router is still thinking.
		now = base.Add(8 * time.Second)
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_guard", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: "m_self", Sender: "ou_me", SenderName: "我", Owner: true, Text: "我手动回了", At: now, Live: true,
		}); err != nil {
			t.Fatal(err)
		}

		// Router attempts duomu reply via HTTP /api/super/reply -> must get 409 and write 0 outbox rows.
		body, _ := json.Marshal(map[string]any{
			"thread": extThreadPrefix + conv,
			"text":   "滞后的 AI 自动回复",
			"re":     trig.ID,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		sp.s.superReply(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("HTTP status = %d, want 409; body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), watchSelfRepliedReason) {
			t.Fatalf("expected self-replied error body, got %s", rec.Body.String())
		}

		var outCount int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_outbox WHERE conv = ?`, conv).Scan(&outCount); err != nil {
			t.Fatal(err)
		}
		if outCount != 0 {
			t.Fatalf("ext_outbox count = %d, want 0 (must not persist refused auto reply)", outCount)
		}
		var replyKind, summary string
		if err := sp.db.QueryRow(`SELECT reply_kind, summary FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`, rule.ID, msgKey).Scan(&replyKind, &summary); err != nil {
			t.Fatal(err)
		}
		if replyKind != watchReplyCancelledSelfReplied || summary != watchSelfRepliedReason {
			t.Fatalf("ledger hit = (%q, %q), want (%q, %q)", replyKind, summary, watchReplyCancelledSelfReplied, watchSelfRepliedReason)
		}
	})

	t.Run("batch_auto_reply_blocks_when_all_covered_allows_when_newer_msg_uncovered", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		base := time.Date(2026, 12, 23, 10, 10, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_batch", ChatName: "Bob", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_bob", SenderName: "Bob", Text: "hi", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "批量自动回复护栏",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "问题",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
			WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "10s"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_auto_batch")
		ev1 := IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_auto_batch", ChatName: "Bob", ChatKind: watchScopeDM,
			Thread: extThreadPrefix + conv, MsgID: "m1", MsgKey: conv + ":m1",
			Sender: "ou_bob", SenderName: "Bob", Text: "问题1", Live: true, At: base,
			InboxHref: "#/inbox/larkx/oc_auto_batch", LarkReq: &larkRequest{Actor: larkMember},
		}
		ev2 := IngressEvent{
			Channel: larkxID, ConvID: conv, Chat: "oc_auto_batch", ChatName: "Bob", ChatKind: watchScopeDM,
			Thread: extThreadPrefix + conv, MsgID: "m2", MsgKey: conv + ":m2",
			Sender: "ou_bob", SenderName: "Bob", Text: "问题2", Live: true, At: base.Add(2 * time.Second),
			InboxHref: "#/inbox/larkx/oc_auto_batch", LarkReq: &larkRequest{Actor: larkMember},
		}
		finishWatchBatchTestEvent(t, sp, rule.ID, ev1)
		now = base.Add(2 * time.Second)
		finishWatchBatchTestEvent(t, sp, rule.ID, ev2)
		now = base.Add(6 * time.Second)
		if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
			t.Fatalf("flush: n=%d err=%v", n, err)
		}
		trig := watchRuleTriggers(sp, rule.ID)[0]
		if len(trig.WatchBatchMsgs) != 2 {
			t.Fatalf("expected 2 merged batch msgs, got %d", len(trig.WatchBatchMsgs))
		}
		sp.mu.Lock()
		trig.Status = "delivered"
		persistTrig(t, sp, trig)
		sp.mu.Unlock()

		// Manual reply between m1 (0s) and m2 (2s): m2 is still unanswered -> allowed!
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_batch", ChatName: "Bob", ChatKind: watchScopeDM,
			ID: "m_mid", Sender: "ou_me", SenderName: "我", Owner: true, Text: "先回第一条", At: base.Add(1 * time.Second), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		sent, _, err := h.sendOutMessageWithWake(extThreadPrefix+conv, "回复问题2", extproto.KindAnswer, runInfo{}, trig.ID, nil, nil, nil, "", 0)
		if err != nil || sent == nil {
			t.Fatalf("expected auto reply allowed when newer batch item is uncovered: sent=%v err=%v", sent, err)
		}

		// Second batch where human replies AFTER both items -> refused with errWatchSelfReplied.
		ev3 := ev1
		ev3.MsgID, ev3.MsgKey, ev3.At = "m3", conv+":m3", base.Add(20*time.Second)
		ev4 := ev2
		ev4.MsgID, ev4.MsgKey, ev4.At = "m4", conv+":m4", base.Add(22*time.Second)
		now = ev3.At
		finishWatchBatchTestEvent(t, sp, rule.ID, ev3)
		now = ev4.At
		finishWatchBatchTestEvent(t, sp, rule.ID, ev4)
		now = base.Add(26 * time.Second)
		if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
			t.Fatalf("flush2: n=%d err=%v", n, err)
		}
		allTrigs := watchRuleTriggers(sp, rule.ID)
		trig2 := allTrigs[len(allTrigs)-1]
		sp.mu.Lock()
		trig2.Status = "delivered"
		persistTrig(t, sp, trig2)
		sp.mu.Unlock()

		now = base.Add(30 * time.Second)
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_batch", ChatName: "Bob", ChatKind: watchScopeDM,
			ID: "m_after_all", Sender: "ou_me", SenderName: "我", Owner: true, Text: "全回了", At: now, Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		wakePlan, err := prepareReplyWakePlan(extThreadPrefix+conv, "5m", nil, nil, "", "follow up", "", "", now)
		if err != nil {
			t.Fatal(err)
		}
		_, wakeTimer, err := h.sendOutMessageWithWake(extThreadPrefix+conv, "滞后批量自动回复", extproto.KindAnswer, runInfo{}, trig2.ID, nil, nil, wakePlan, "router", 0)
		if !errors.Is(err, errWatchSelfReplied) || !watchReplyRefused(err) {
			t.Fatalf("expected errWatchSelfReplied, got err=%v", err)
		}
		if wakeTimer != nil {
			t.Fatalf("expected no wake timer on refused auto reply, got %+v", wakeTimer)
		}
		for _, k := range []string{ev3.MsgKey, ev4.MsgKey} {
			var rk string
			if err := sp.db.QueryRow(`SELECT reply_kind FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`, rule.ID, k).Scan(&rk); err != nil {
				t.Fatalf("ledger lookup %s: %v", k, err)
			}
			if rk != watchReplyCancelledSelfReplied {
				t.Fatalf("ledger %s reply_kind = %q, want %q", k, rk, watchReplyCancelledSelfReplied)
			}
		}
	})

	t.Run("include_self_auto_rule_not_blocked_by_manual_reply", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		base := time.Date(2026, 12, 23, 10, 30, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_inc_self", ChatName: "Carol", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_carol", SenderName: "Carol", Text: "hi", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "允许含本人消息自动回复",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			IncludeSelf:  true,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "提醒",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_auto_inc_self")
		trig := &Trigger{
			ID:                  "t_auto_inc_self_1",
			Source:              watchSource,
			Status:              "delivered",
			Action:              "respond",
			Thread:              mainThread,
			At:                  now,
			WatchRuleID:         rule.ID,
			WatchMsgKey:         conv + ":m1",
			WatchReplyMode:      watchReplyModeAuto,
			WatchOriginSource:   extThreadPrefix + larkxID,
			WatchOriginThread:   extThreadPrefix + conv,
			WatchOriginChatKind: watchScopeDM,
			WatchOriginMsgID:    "m1",
			WatchOriginAt:       now,
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, trig)
		persistTrig(t, sp, trig)
		sp.mu.Unlock()

		now = base.Add(5 * time.Second)
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_auto_inc_self", ChatName: "Carol", ChatKind: watchScopeDM,
			ID: "m_self", Sender: "ou_me", SenderName: "我", Owner: true, Text: "本人补充", At: now, Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		sent, _, err := h.sendOutMessageWithWake(extThreadPrefix+conv, "含本人规则照常回复", extproto.KindAnswer, runInfo{}, trig.ID, nil, nil, nil, "", 0)
		if err != nil || sent == nil {
			t.Fatalf("IncludeSelf auto rule must not be blocked: sent=%v err=%v", sent, err)
		}
	})

	t.Run("pending_auto_reply_cancelled_before_connector_rpc_after_manual_reply", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		base := time.Date(2026, 12, 23, 10, 40, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_pending_guard", ChatName: "Dave", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_dave", SenderName: "Dave", Text: "你好", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "出队前复检护栏",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "进度",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_pending_guard")
		msgKey := conv + ":m1"
		if _, err := sp.db.Exec(`INSERT INTO ext_watch_hits(rule_id, msg_key, verdict, summary, reply_kind, at) VALUES(?, ?, 'hit', 'matched', '', ?)`,
			rule.ID, msgKey, now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		trig := &Trigger{
			ID:                  "t_pending_guard_1",
			Source:              watchSource,
			Status:              "delivered",
			Action:              "respond",
			Thread:              mainThread,
			At:                  now,
			WatchRuleID:         rule.ID,
			WatchMsgKey:         msgKey,
			WatchReplyMode:      watchReplyModeAuto,
			WatchOriginSource:   extThreadPrefix + larkxID,
			WatchOriginThread:   extThreadPrefix + conv,
			WatchOriginChatKind: watchScopeDM,
			WatchOriginMsgID:    "m1",
			WatchOriginAt:       now,
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, trig)
		persistTrig(t, sp, trig)
		sp.mu.Unlock()

		// Enqueue pending outbox item BEFORE any manual reply exists (connector offline).
		o := &OutboxItem{
			Ref: "pending-auto-1", Conv: conv, Kind: extproto.KindAnswer, Text: "待发自动回复",
			Trigger: trig.ID, State: outPending, At: now.Add(time.Second),
			WatchRuleID: rule.ID, WatchMsgKey: msgKey, WatchReplyKind: watchReplyKindAuto,
		}
		if err := h.store.putOut(o); err != nil {
			t.Fatal(err)
		}

		// Human manually replies while item is sitting in pending.
		now = base.Add(6 * time.Second)
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_pending_guard", ChatName: "Dave", ChatKind: watchScopeDM,
			ID: "m_self_pending", Sender: "ou_me", SenderName: "我", Owner: true, Text: "我先回了", At: now, Live: true,
		}); err != nil {
			t.Fatal(err)
		}

		// Attach a fake running connector and invoke trySend -> must NOT call channel.send.
		larkM.Contributes.Connector.Capabilities = append(larkM.Contributes.Connector.Capabilities, capSend)
		var sendCalls atomic.Int32
		client, server := net.Pipe()
		t.Cleanup(func() {
			_ = client.Close()
			_ = server.Close()
		})
		r := &extRun{h: h, man: larkM, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
		r.peer = extproto.NewPeer(client, client, "h", nil, nil)
		remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == extproto.MChannelSend || method == extproto.MActionsDo {
				sendCalls.Add(1)
			}
			return extproto.SendResult{MessageID: "remote-1"}, nil
		}, nil)
		go func() { _ = remote.Serve(context.Background()) }()
		go func() { _ = r.peer.Serve(context.Background()) }()

		if !h.trySend(r, o) {
			t.Fatalf("expected trySend to settle cancelled pending auto reply")
		}
		if got := sendCalls.Load(); got != 0 {
			t.Fatalf("connector received %d channel.send RPCs, want 0", got)
		}
		stored := h.store.out(o.Ref)
		if stored == nil || stored.State != extproto.DeliveryFailed || !strings.Contains(stored.Reason, watchSelfRepliedReason) {
			t.Fatalf("outbox state after pre-RPC cancel = %+v, want failed with %q", stored, watchSelfRepliedReason)
		}
		var rk string
		if err := sp.db.QueryRow(`SELECT reply_kind FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`, rule.ID, msgKey).Scan(&rk); err != nil {
			t.Fatal(err)
		}
		if rk != watchReplyCancelledSelfReplied {
			t.Fatalf("ledger reply_kind = %q, want %q", rk, watchReplyCancelledSelfReplied)
		}
	})

	t.Run("self_reply_db_query_error_fails_closed", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		base := time.Date(2026, 12, 23, 10, 50, 0, 0, time.Local)
		now := base
		sp.nowFn = func() time.Time { return now }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_db_err", ChatName: "Eve", ChatKind: watchScopeDM,
			ID: "m0", Sender: "ou_eve", SenderName: "Eve", Text: "hi", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "查库失败闭环",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "故障",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		conv := convID(larkxID, "oc_db_err")
		trig := &Trigger{
			ID:                  "t_db_err_1",
			Source:              watchSource,
			Status:              "delivered",
			Action:              "respond",
			Thread:              mainThread,
			At:                  now,
			WatchRuleID:         rule.ID,
			WatchMsgKey:         conv + ":m1",
			WatchReplyMode:      watchReplyModeAuto,
			WatchOriginSource:   extThreadPrefix + larkxID,
			WatchOriginThread:   extThreadPrefix + conv,
			WatchOriginChatKind: watchScopeDM,
			WatchOriginMsgID:    "m1",
			WatchOriginAt:       now,
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, trig)
		persistTrig(t, sp, trig)
		sp.mu.Unlock()

		// Fault injection: drop ext_self_replies so the self-reply query fails.
		if _, err := sp.db.Exec(`DROP TABLE ext_self_replies`); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{
			"thread": extThreadPrefix + conv,
			"text":   "查库失败时绝不能静默入队",
			"re":     trig.ID,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		sp.s.superReply(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("HTTP status on self-reply DB error = %d, want 500; body=%s", rec.Code, rec.Body.String())
		}
		var outCount int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_outbox WHERE conv = ?`, conv).Scan(&outCount); err != nil {
			t.Fatal(err)
		}
		if outCount != 0 {
			t.Fatalf("ext_outbox count = %d, want 0 when self-reply query fails", outCount)
		}
	})

	t.Run("fixed_group_topic_root_lookup_db_error_neither_cancels_nor_sends", func(t *testing.T) {
		newFakeRun := func(t *testing.T, h *extHost, larkM *ExtManifest) (*extRun, *atomic.Int32) {
			t.Helper()
			if !larkM.has(capSend) {
				larkM.Contributes.Connector.Capabilities = append(larkM.Contributes.Connector.Capabilities, capSend)
			}
			var sendCalls atomic.Int32
			client, server := net.Pipe()
			t.Cleanup(func() {
				_ = client.Close()
				_ = server.Close()
			})
			r := &extRun{h: h, man: larkM, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
			r.peer = extproto.NewPeer(client, client, "h", nil, nil)
			remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == extproto.MChannelSend || method == extproto.MActionsDo {
					sendCalls.Add(1)
				}
				return extproto.SendResult{MessageID: "remote-topic-1"}, nil
			}, nil)
			go func() { _ = remote.Serve(context.Background()) }()
			go func() { _ = r.peer.Serve(context.Background()) }()
			return r, &sendCalls
		}

		// Case A: legacy group fixed reply (no WatchOriginRootID), ext_msgs query fails,
		// unrelated main-timeline watermark exists -> must NOT falsely cancel or send.
		t.Run("main_timeline_watermark_does_not_falsely_cancel", func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			larkM := fakeManifest(larkxID, "archive")
			base := time.Date(2026, 12, 23, 11, 0, 0, 0, time.Local)
			sp.nowFn = func() time.Time { return base }

			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_err_a", ChatName: "项目群A", ChatKind: chatGroup,
				ID: "m_topic_1", RootID: "m_root_a", Sender: "ou_a", SenderName: "Alice", Text: "主题内提问", At: base, Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			conv := convID(larkxID, "oc_grp_root_err_a")
			// Unrelated manual reply on group main timeline (scope "").
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_err_a", ChatName: "项目群A", ChatKind: chatGroup,
				ID: "m_self_main", Sender: "ou_me", SenderName: "我", Owner: true, Text: "主群无关回复", At: base.Add(5 * time.Second), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			o := &OutboxItem{
				Ref: "fixed-legacy-a", Conv: conv, Kind: extproto.KindAnswer, Text: "固定回复", ReplyTo: "m_topic_1",
				State: outPending, At: base.Add(time.Second),
				WatchRuleID: "rule-a", WatchMsgKey: conv + ":m_topic_1", WatchReplyKind: watchReplyKindAuto,
				WatchLarkRequest: &larkRequest{Actor: larkMember},
			}
			if err := h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`DROP TABLE ext_msgs`); err != nil {
				t.Fatal(err)
			}
			r, sendCalls := newFakeRun(t, h, larkM)
			if h.trySend(r, o) {
				t.Fatalf("expected trySend to defer when ext_msgs lookup fails")
			}
			if got := sendCalls.Load(); got != 0 {
				t.Fatalf("channel.send RPCs = %d, want 0", got)
			}
			stored := h.store.out(o.Ref)
			if stored == nil || stored.State != outPending {
				t.Fatalf("outbox state = %+v, want pending (must not falsely cancel)", stored)
			}
		})

		// Case B: legacy group fixed reply (no WatchOriginRootID), ext_msgs query fails,
		// real topic-root watermark exists -> must NOT falsely send.
		t.Run("topic_root_watermark_does_not_falsely_send", func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			larkM := fakeManifest(larkxID, "archive")
			base := time.Date(2026, 12, 23, 11, 5, 0, 0, time.Local)
			sp.nowFn = func() time.Time { return base }

			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_err_b", ChatName: "项目群B", ChatKind: chatGroup,
				ID: "m_topic_b", RootID: "m_root_b", Sender: "ou_b", SenderName: "Bob", Text: "主题内提问", At: base, Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			conv := convID(larkxID, "oc_grp_root_err_b")
			// Real manual reply inside the same topic root.
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_err_b", ChatName: "项目群B", ChatKind: chatGroup,
				ID: "m_self_topic_b", RootID: "m_root_b", Sender: "ou_me", SenderName: "我", Owner: true, Text: "主题内我已回复", At: base.Add(5 * time.Second), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			o := &OutboxItem{
				Ref: "fixed-legacy-b", Conv: conv, Kind: extproto.KindAnswer, Text: "固定回复", ReplyTo: "m_topic_b",
				State: outPending, At: base.Add(time.Second),
				WatchRuleID: "rule-b", WatchMsgKey: conv + ":m_topic_b", WatchReplyKind: watchReplyKindAuto,
				WatchLarkRequest: &larkRequest{Actor: larkMember},
			}
			if err := h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`DROP TABLE ext_msgs`); err != nil {
				t.Fatal(err)
			}
			r, sendCalls := newFakeRun(t, h, larkM)
			if h.trySend(r, o) {
				t.Fatalf("expected trySend to defer when ext_msgs lookup fails")
			}
			if got := sendCalls.Load(); got != 0 {
				t.Fatalf("channel.send RPCs = %d, want 0 (must not send blindly)", got)
			}
			stored := h.store.out(o.Ref)
			if stored == nil || stored.State != outPending {
				t.Fatalf("outbox state = %+v, want pending", stored)
			}
		})

		// Case C: prepareFixedWatchReply stores enqueue-time topic root and origin time,
		// so topic scope stays accurate even if ext_msgs is unavailable later.
		t.Run("enqueued_fixed_reply_reuses_origin_root_and_time", func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			larkM := fakeManifest(larkxID, "archive")
			base := time.Date(2026, 12, 23, 11, 10, 0, 0, time.Local)
			sp.nowFn = func() time.Time { return base }

			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_reuse", ChatName: "项目群C", ChatKind: chatGroup,
				ID: "m_topic_c1", RootID: "m_root_c1", Sender: "ou_c", SenderName: "Carol", Text: "主题1", At: base, Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			conv := convID(larkxID, "oc_grp_root_reuse")
			rule, _, err := sp.addWatch(watchCreateSpec{
				Kind:         watchKindRule,
				Name:         "固定回复保留主题根",
				Filter:       WatchFilter{Channel: larkxID, Scopes: []string{chatGroup}, Chats: []string{"oc_grp_root_reuse"}},
				Action:       watchActionSemantic,
				TargetThread: mainThread,
				Semantic: map[string]any{
					"filter_mode":       watchFilterModeExact,
					"filter_exact":      "收到",
					"exec_mode":         watchExecModeFixed,
					"fixed_reply":       "已登记",
					"reply_mode":        watchReplyModeAuto,
					"include_ai_footer": false,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg := parseWatchSemanticConfig(rule.Semantic)
			ev1 := IngressEvent{
				Channel: larkxID, ConvID: conv, Chat: "oc_grp_root_reuse", ChatKind: chatGroup,
				MsgID: "m_topic_c1", MsgKey: conv + ":m_topic_c1", RootID: "m_root_c1", Topic: "m_root_c1",
				Sender: "ou_c", SenderName: "Carol", Text: "收到", At: base, Live: true,
				LarkReq: &larkRequest{Actor: larkMember},
			}
			ev2 := IngressEvent{
				Channel: larkxID, ConvID: conv, Chat: "oc_grp_root_reuse", ChatKind: chatGroup,
				MsgID: "m_topic_c2", MsgKey: conv + ":m_topic_c2", RootID: "m_root_c2", Topic: "m_root_c2",
				Sender: "ou_c", SenderName: "Carol", Text: "收到", At: base, Live: true,
				LarkReq: &larkRequest{Actor: larkMember},
			}
			sp.mu.Lock()
			o1, err1 := h.prepareFixedWatchReply(*rule, ev1, cfg)
			o2, err2 := h.prepareFixedWatchReply(*rule, ev2, cfg)
			sp.mu.Unlock()
			if err1 != nil || err2 != nil {
				t.Fatalf("prepareFixedWatchReply failed: err1=%v err2=%v", err1, err2)
			}
			// Simulate enqueue happening slightly after source message; human replies in topic 2
			// between ev2.At and o2.At, and posts an unrelated reply in the group main timeline.
			o1.At = base.Add(10 * time.Second)
			o2.At = base.Add(10 * time.Second)
			if err := h.store.putOut(o1); err != nil {
				t.Fatal(err)
			}
			if err := h.store.putOut(o2); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`INSERT INTO ext_watch_hits(rule_id, msg_key, verdict, summary, reply_kind, at) VALUES(?, ?, 'hit', 'matched', '', ?)`,
				rule.ID, ev2.MsgKey, base.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			// Main-timeline manual reply (must NOT block topic 1) + topic 2 manual reply (at base+2s < o2.At, MUST block topic 2 via WatchOriginAt).
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_reuse", ChatName: "项目群C", ChatKind: chatGroup,
				ID: "m_self_main_c", Sender: "ou_me", SenderName: "我", Owner: true, Text: "主群消息", At: base.Add(3 * time.Second), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_root_reuse", ChatName: "项目群C", ChatKind: chatGroup,
				ID: "m_self_topic_c2", RootID: "m_root_c2", Sender: "ou_me", SenderName: "我", Owner: true, Text: "主题2我已回", At: base.Add(2 * time.Second), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`DROP TABLE ext_msgs`); err != nil {
				t.Fatal(err)
			}

			r, sendCalls := newFakeRun(t, h, larkM)
			if !h.trySend(r, o1) {
				t.Fatalf("expected topic 1 fixed reply to send using enqueue-time root")
			}
			if !h.trySend(r, o2) {
				t.Fatalf("expected topic 2 fixed reply to cancel using enqueue-time root and origin time")
			}
			if got := sendCalls.Load(); got != 1 {
				t.Fatalf("channel.send RPCs = %d, want 1 (topic 1 sent, topic 2 cancelled)", got)
			}
			if st1 := h.store.out(o1.Ref); st1 == nil || st1.State != extproto.DeliverySent {
				t.Fatalf("topic 1 outbox = %+v, want sent", st1)
			}
			if st2 := h.store.out(o2.Ref); st2 == nil || st2.State != extproto.DeliveryFailed || !strings.Contains(st2.Reason, watchSelfRepliedReason) {
				t.Fatalf("topic 2 outbox = %+v, want failed self-replied", st2)
			}
			var rk string
			if err := sp.db.QueryRow(`SELECT reply_kind FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`, rule.ID, ev2.MsgKey).Scan(&rk); err != nil {
				t.Fatal(err)
			}
			if rk != watchReplyCancelledSelfReplied {
				t.Fatalf("topic 2 ledger reply_kind = %q, want %q", rk, watchReplyCancelledSelfReplied)
			}
		})

		// Case D: healthy ext_msgs with no matching row (sql.ErrNoRows) still treats a
		// rootless group message as main-timeline and cancels on main-timeline self-reply.
		t.Run("missing_ext_msgs_row_treated_as_rootless", func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			larkM := fakeManifest(larkxID, "archive")
			base := time.Date(2026, 12, 23, 11, 15, 0, 0, time.Local)
			sp.nowFn = func() time.Time { return base }

			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_no_row", ChatName: "项目群D", ChatKind: chatGroup,
				ID: "m_init", Sender: "ou_d", SenderName: "Dave", Text: "初始化", At: base.Add(-time.Minute), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			conv := convID(larkxID, "oc_grp_no_row")
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_grp_no_row", ChatName: "项目群D", ChatKind: chatGroup,
				ID: "m_self_d", Sender: "ou_me", SenderName: "我", Owner: true, Text: "主群我已回", At: base.Add(5 * time.Second), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			o := &OutboxItem{
				Ref: "fixed-norow-d", Conv: conv, Kind: extproto.KindAnswer, Text: "固定回复", ReplyTo: "m_pruned_main",
				State: outPending, At: base.Add(time.Second),
				WatchRuleID: "rule-d", WatchMsgKey: conv + ":m_pruned_main", WatchReplyKind: watchReplyKindAuto,
				WatchLarkRequest: &larkRequest{Actor: larkMember},
			}
			if err := h.store.putOut(o); err != nil {
				t.Fatal(err)
			}
			r, sendCalls := newFakeRun(t, h, larkM)
			if !h.trySend(r, o) {
				t.Fatalf("expected trySend to settle rootless message when ext_msgs has no row")
			}
			if got := sendCalls.Load(); got != 0 {
				t.Fatalf("channel.send RPCs = %d, want 0", got)
			}
			if st := h.store.out(o.Ref); st == nil || st.State != extproto.DeliveryFailed || !strings.Contains(st.Reason, watchSelfRepliedReason) {
				t.Fatalf("outbox state = %+v, want failed self-replied", st)
			}
		})
	})

	t.Run("self_reply_db_error_does_not_block_ordinary_pending_sends_and_recovers", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		larkM := fakeManifest(larkxID, "archive")
		larkM.Contributes.Connector.Capabilities = append(larkM.Contributes.Connector.Capabilities, capSend)
		base := time.Date(2026, 12, 23, 11, 20, 0, 0, time.Local)
		sp.nowFn = func() time.Time { return base }

		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_queue_a", ChatName: "Alpha", ChatKind: watchScopeDM,
			ID: "m_a0", Sender: "ou_a", SenderName: "Alpha", Text: "hi", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_queue_b", ChatName: "Beta", ChatKind: watchScopeDM,
			ID: "m_b0", Sender: "ou_b", SenderName: "Beta", Text: "hi", At: base.Add(-time.Minute), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
		rule, _, err := sp.addWatch(watchCreateSpec{
			Kind:         watchKindRule,
			Name:         "队列隔离复检",
			Filter:       WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
			Action:       watchActionSemantic,
			TargetThread: mainThread,
			Semantic: map[string]any{
				"filter_mode":       watchFilterModeExact,
				"filter_exact":      "状态",
				"exec_mode":         watchExecModeLLM,
				"llm_prompt":        "自动回复",
				"reply_mode":        watchReplyModeAuto,
				"include_ai_footer": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		convA := convID(larkxID, "oc_queue_a")
		convB := convID(larkxID, "oc_queue_b")
		trigA1 := &Trigger{
			ID: "t_iso_a1", Source: watchSource, Status: "delivered", Action: "respond", Thread: mainThread, At: base,
			WatchRuleID: rule.ID, WatchMsgKey: convA + ":m_a1", WatchReplyMode: watchReplyModeAuto,
			WatchOriginSource: extThreadPrefix + larkxID, WatchOriginThread: extThreadPrefix + convA,
			WatchOriginChatKind: watchScopeDM, WatchOriginMsgID: "m_a1", WatchOriginAt: base,
		}
		trigA2 := &Trigger{
			ID: "t_iso_a2", Source: watchSource, Status: "delivered", Action: "respond", Thread: mainThread, At: base.Add(time.Second),
			WatchRuleID: rule.ID, WatchMsgKey: convA + ":m_a2", WatchReplyMode: watchReplyModeAuto,
			WatchOriginSource: extThreadPrefix + larkxID, WatchOriginThread: extThreadPrefix + convA,
			WatchOriginChatKind: watchScopeDM, WatchOriginMsgID: "m_a2", WatchOriginAt: base.Add(time.Second),
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, trigA1, trigA2)
		persistTrig(t, sp, trigA1)
		persistTrig(t, sp, trigA2)
		sp.mu.Unlock()

		// Queue older auto replies ahead of ordinary pending sends in both the same and another conversation.
		auto1 := &OutboxItem{
			Ref: "iso-auto-1", Conv: convA, Kind: extproto.KindAnswer, Text: "自动回复1",
			Trigger: trigA1.ID, State: outPending, At: base.Add(1 * time.Second),
			WatchRuleID: rule.ID, WatchMsgKey: convA + ":m_a1", WatchReplyKind: watchReplyKindAuto,
		}
		auto2 := &OutboxItem{
			Ref: "iso-auto-2", Conv: convA, Kind: extproto.KindAnswer, Text: "自动回复2",
			Trigger: trigA2.ID, State: outPending, At: base.Add(2 * time.Second),
			WatchRuleID: rule.ID, WatchMsgKey: convA + ":m_a2", WatchReplyKind: watchReplyKindAuto,
		}
		ordinarySame := &OutboxItem{
			Ref: "iso-ordinary-same", Conv: convA, Kind: extproto.KindAnswer, Text: "同会话普通消息",
			State: outPending, At: base.Add(3 * time.Second),
		}
		ordinaryOther := &OutboxItem{
			Ref: "iso-ordinary-other", Conv: convB, Kind: extproto.KindAnswer, Text: "跨会话普通消息",
			State: outPending, At: base.Add(4 * time.Second),
		}
		for _, item := range []*OutboxItem{auto1, auto2, ordinarySame, ordinaryOther} {
			if err := h.store.putOut(item); err != nil {
				t.Fatal(err)
			}
		}

		// Inject persistent self-reply watermark table failure.
		if _, err := sp.db.Exec(`DROP TABLE ext_self_replies`); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var sentRefs []string
		client, server := net.Pipe()
		t.Cleanup(func() {
			_ = client.Close()
			_ = server.Close()
		})
		r := &extRun{h: h, man: larkM, proc: extProcState{State: extRunning}, pull: make(chan struct{}, 1)}
		r.peer = extproto.NewPeer(client, client, "h", nil, nil)
		remote := extproto.NewPeer(server, server, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
			if method == extproto.MChannelSend {
				var send extproto.Send
				_ = json.Unmarshal(params, &send)
				mu.Lock()
				sentRefs = append(sentRefs, send.Ref)
				mu.Unlock()
			} else if method == extproto.MActionsDo {
				var act extproto.ActionsDo
				_ = json.Unmarshal(params, &act)
				mu.Lock()
				sentRefs = append(sentRefs, act.RequestID)
				mu.Unlock()
			}
			return extproto.SendResult{MessageID: "remote-ok"}, nil
		}, nil)
		go func() { _ = remote.Serve(context.Background()) }()
		go func() { _ = r.peer.Serve(context.Background()) }()

		h.retrySends(r)

		mu.Lock()
		gotFirstPass := slices.Clone(sentRefs)
		mu.Unlock()
		wantFirstPass := []string{"iso-ordinary-same", "iso-ordinary-other"}
		if !slices.Equal(gotFirstPass, wantFirstPass) {
			t.Fatalf("first retrySends sent refs = %v, want %v", gotFirstPass, wantFirstPass)
		}
		for _, ref := range []string{"iso-auto-1", "iso-auto-2"} {
			st := h.store.out(ref)
			if st == nil || st.State != outPending || st.Tries != 0 {
				t.Fatalf("auto item %s after DB fault = %+v, want pending with Tries=0", ref, st)
			}
		}
		for _, ref := range wantFirstPass {
			st := h.store.out(ref)
			if st == nil || st.State != extproto.DeliverySent {
				t.Fatalf("ordinary item %s after DB fault = %+v, want sent", ref, st)
			}
		}

		// Restore ext_self_replies and verify the pending auto replies recover cleanly once each.
		if _, err := sp.db.Exec(`CREATE TABLE IF NOT EXISTS ext_self_replies (
			conv_id TEXT NOT NULL,
			scope TEXT NOT NULL,
			at INTEGER NOT NULL,
			PRIMARY KEY (conv_id, scope)
		)`); err != nil {
			t.Fatal(err)
		}
		h.retrySends(r)

		mu.Lock()
		gotAll := slices.Clone(sentRefs)
		mu.Unlock()
		wantAll := []string{"iso-ordinary-same", "iso-ordinary-other", "iso-auto-1", "iso-auto-2"}
		if !slices.Equal(gotAll, wantAll) {
			t.Fatalf("after recovery sent refs = %v, want %v", gotAll, wantAll)
		}
		for _, ref := range []string{"iso-auto-1", "iso-auto-2"} {
			st := h.store.out(ref)
			if st == nil || st.State != extproto.DeliverySent || st.Tries != 1 {
				t.Fatalf("auto item %s after recovery = %+v, want sent with Tries=1", ref, st)
			}
		}
	})
}
