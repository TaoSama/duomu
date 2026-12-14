package collie

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func newWatchBatchTestRule(t *testing.T, sp *Super, mode, targetThread string, replyMode string) *ExtWatchRule {
	t.Helper()
	policy := &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: mode, Quiet: "3s", MaxWait: "10s"}}
	if mode == watchBatchModeOff {
		policy.Batch.Quiet = ""
		policy.Batch.MaxWait = ""
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:         watchKindRule,
		Name:         "batch test",
		Filter:       WatchFilter{Channel: "fakew", Scopes: []string{watchScopeDM}},
		Action:       watchActionSemantic,
		TargetThread: targetThread,
		Semantic: map[string]any{
			"filter_mode":       "exact",
			"filter_exact":      "match",
			"exec_mode":         watchExecModeLLM,
			"llm_prompt":        "handle the burst",
			"reply_mode":        replyMode,
			"include_ai_footer": true,
		},
		WakePolicy: policy,
	})
	if err != nil {
		t.Fatalf("add watch: %v", err)
	}
	return rule
}

func watchBatchTestEvent(conv string, n int, at time.Time) IngressEvent {
	msgID := fmt.Sprintf("m%d", n)
	return IngressEvent{
		Channel: "fakew", ConvID: conv, Chat: conv, ChatName: "测试会话", ChatKind: "dm",
		Thread: "ext:fakew:" + conv, MsgID: msgID, MsgKey: conv + ":" + msgID,
		Sender: "ou_test", SenderName: "Alice", Text: fmt.Sprintf("原文 %d", n),
		Live: true, At: at, InboxHref: "#/inbox/fakew/" + conv,
		LarkReq: &larkRequest{Actor: larkMember},
	}
}

func finishWatchBatchTestEvent(t *testing.T, sp *Super, ruleID string, ev IngressEvent) {
	t.Helper()
	sp.mu.Lock()
	_, rule := sp.watchByIDLocked(ruleID)
	snapshot := *rule.clone()
	sp.mu.Unlock()
	sp.finishSemanticDecision(snapshot, ev, IngressSemanticResult{Verdict: watchActionWake, Summary: "命中"}, nil)
}

func watchRuleTriggers(sp *Super, ruleID string) []*Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var out []*Trigger
	for _, trig := range sp.st.Triggers {
		if trig.Source == watchSource && trig.WatchRuleID == ruleID {
			out = append(out, trig)
		}
	}
	return out
}

func TestWatchBatchQuietTimingMatchesApprovedScenario(t *testing.T) {
	for _, targetThread := range []string{mainThread, "ext:fakew:worker"} {
		for _, mode := range []string{watchBatchModeOff, watchBatchModeQuiet} {
			t.Run(mode+"_"+strings.ReplaceAll(targetThread, ":", "_"), func(t *testing.T) {
				sp, _, _ := newExtTestHub(t)
				base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
				now := base
				sp.nowFn = func() time.Time { return now }
				rule := newWatchBatchTestRule(t, sp, mode, targetThread, watchReplyModeApproval)

				for i := 0; i < 6; i++ {
					now = base.Add(time.Duration(i) * time.Second)
					finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_batch", i+1, now))
				}
				before := watchRuleTriggers(sp, rule.ID)
				if mode == watchBatchModeOff {
					if len(before) != 6 {
						t.Fatalf("off mode: got %d triggers after six hits, want 6", len(before))
					}
				} else if len(before) != 0 {
					t.Fatalf("quiet mode: got %d triggers before the 8s quiet deadline, want 0", len(before))
				}

				if mode == watchBatchModeQuiet {
					now = base.Add(8 * time.Second)
					if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
						t.Fatalf("flush at 8s: n=%d err=%v, want 1", n, err)
					}
					triggers := watchRuleTriggers(sp, rule.ID)
					if len(triggers) != 1 {
						t.Fatalf("quiet mode at 8s: got %d triggers, want 1", len(triggers))
					}
					trig := triggers[0]
					if len(trig.WatchBatchMsgs) != 6 || trig.WatchMsgKey != "oc_batch:m6" {
						t.Fatalf("batch attribution: items=%d latest=%q, want 6 and m6", len(trig.WatchBatchMsgs), trig.WatchMsgKey)
					}
					if trig.Thread != targetThread {
						t.Fatalf("target thread=%q, want %q", trig.Thread, targetThread)
					}
					for i := 1; i <= 6; i++ {
						want := fmt.Sprintf("原文 %d", i)
						if !strings.Contains(trig.Text, want) {
							t.Fatalf("batch prompt missing %q", want)
						}
					}
					if strings.Index(trig.Text, "原文 1") > strings.Index(trig.Text, "原文 6") {
						t.Fatal("batch prompt does not preserve receive order")
					}
				}

				now = base.Add(12 * time.Second)
				finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_batch", 7, now))
				if mode == watchBatchModeOff {
					if got := len(watchRuleTriggers(sp, rule.ID)); got != 7 {
						t.Fatalf("off mode after 12s: got %d triggers, want 7", got)
					}
				} else {
					if got := len(watchRuleTriggers(sp, rule.ID)); got != 1 {
						t.Fatalf("quiet mode merged the 12s message into the old batch: %d triggers", got)
					}
					now = base.Add(15 * time.Second)
					if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
						t.Fatalf("flush single 12s message: n=%d err=%v, want 1", n, err)
					}
					triggers := watchRuleTriggers(sp, rule.ID)
					if len(triggers) != 2 || len(triggers[1].WatchBatchMsgs) != 1 || triggers[1].WatchMsgKey != "oc_batch:m7" {
						t.Fatalf("12s message must start a new single-item batch: %+v", triggers)
					}
				}

				var hits int
				if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_hits WHERE rule_id=? AND verdict='hit'`, rule.ID).Scan(&hits); err != nil {
					t.Fatal(err)
				}
				if hits != 7 {
					t.Fatalf("hit ledger=%d, want 7 message-level hits", hits)
				}
			})
		}
	}
}

func TestWatchBatchQuietMaxWaitFlushesContinuousStream(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	for i := 0; i <= 10; i++ {
		now = base.Add(time.Duration(i) * time.Second)
		if i == 10 {
			n, err := sp.flushDueWatchBatches(now)
			if err != nil || n != 1 {
				t.Fatalf("max-wait flush at 10s: n=%d err=%v", n, err)
			}
		}
		finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_busy", i+1, now))
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 10 {
		t.Fatalf("first max-wait batch: triggers=%d items=%d, want 1/10", len(triggers), batchItemCount(triggers))
	}
	var reason string
	if err := sp.db.QueryRow(`SELECT flush_reason FROM ext_watch_batches WHERE trigger_id=?`, triggers[0].ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != watchBatchFlushMaxWait {
		t.Fatalf("flush reason=%q, want %q", reason, watchBatchFlushMaxWait)
	}
	if triggers[0].WatchBatchMsgs[0].MsgKey != "oc_busy:m1" || triggers[0].WatchBatchMsgs[9].MsgKey != "oc_busy:m10" {
		t.Fatalf("continuous stream batch boundaries wrong: %+v", triggers[0].WatchBatchMsgs)
	}
}

func batchItemCount(triggers []*Trigger) int {
	if len(triggers) == 0 {
		return 0
	}
	return len(triggers[0].WatchBatchMsgs)
}

func TestWatchBatchQuietSeparatesConversationsAndActors(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_a", 1, now))
	now = base.Add(time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_b", 1, now))

	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush only oc_a at 3s: n=%d err=%v", n, err)
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || triggers[0].WatchBatchMsgs[0].Thread != "ext:fakew:oc_a" {
		t.Fatalf("cross-conversation leak: %+v", triggers)
	}
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush oc_b at 4s: n=%d err=%v", n, err)
	}

	owner := watchBatchTestEvent("oc_a", 2, now)
	owner.LarkReq.Actor = larkOwner
	member := watchBatchTestEvent("oc_a", 3, now)
	if watchBatchScopeKey(rule, watchReplyModeApproval, owner) ==
		watchBatchScopeKey(rule, watchReplyModeApproval, member) {
		t.Fatal("owner and member messages must not share a batch scope")
	}
}

func TestWatchBatchPolicyValidationAndReplySelection(t *testing.T) {
	filter := WatchFilter{Scopes: []string{watchScopeDM}}
	sem := map[string]any{"exec_mode": watchExecModeLLM, "reply_mode": watchReplyModeApproval, "filter_mode": "exact"}
	policy := &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "5s", MaxWait: "4s"}}
	err := normalizeWatchWakePolicy(policy, watchKindRule, watchActionSemantic, filter, sem, true)
	if err == nil || !strings.Contains(err.Error(), "最长等待") {
		t.Fatalf("quiet > maxWait error=%v", err)
	}
	if d, err := parseWatchBatchDelay("36028797018963971", 0); err == nil {
		t.Fatalf("oversized integer seconds wrapped to duration %s", d)
	}

	for _, exec := range []string{watchExecModeLLM, watchExecModeFixed} {
		for _, reply := range []string{watchReplyModeAuto, watchReplyModeApproval} {
			sem := map[string]any{"exec_mode": exec, "reply_mode": reply, "filter_mode": "exact", "fixed_reply": "x"}
			p := &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}}
			if err := normalizeWatchWakePolicy(p, watchKindRule, watchActionSemantic, filter, sem, true); err != nil || p.Batch.Mode != watchBatchModeQuiet {
				t.Fatalf("%s/%s rule rejected quiet batching: mode=%q err=%v", exec, reply, p.Batch.Mode, err)
			}
		}
	}

	trig := &Trigger{WatchBatchID: "wb_1", WatchBatchMsgs: []WatchBatchMsgRef{{MsgKey: "c:m1"}, {MsgKey: "c:m2"}}}
	if !trig.watchBatchHasMsgKey("c:m2") || trig.watchBatchHasMsgKey("c:m3") {
		t.Fatal("batch msg-key membership check is wrong")
	}
	if (&Trigger{WatchMsgKey: "c:m1"}).watchBatchHasMsgKey("c:m1") {
		t.Fatal("non-batch trigger accepted a batch msg-key")
	}
}

func TestWatchBatchSurvivesRestartThroughSQLite(t *testing.T) {
	sp, _, dir := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_restart", 1, now))

	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	sp2 := &Super{s: sp.s, db: sp.db, dir: dir, st: st, watches: sp.watches, nowFn: func() time.Time { return now }}
	now = base.Add(3 * time.Second)
	sp2.nowFn = func() time.Time { return now }
	if n, err := sp2.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("restart recovery flush: n=%d err=%v", n, err)
	}
	var triggerID, status string
	if err := sp.db.QueryRow(`SELECT trigger_id,status FROM ext_watch_batches WHERE rule_id=?`, rule.ID).Scan(&triggerID, &status); err != nil {
		t.Fatal(err)
	}
	if triggerID == "" || status != watchBatchStatusDone {
		t.Fatalf("recovered batch trigger=%q status=%q", triggerID, status)
	}
}
