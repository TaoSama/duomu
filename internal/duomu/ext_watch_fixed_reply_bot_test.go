package duomu

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtWatchFixedReplyLarkBotDedicatedGroupAndLegacyLLM(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	pid := addTestSmallModelProvider(t, f.h)

	// Production enablement always sets EnabledAt. Keep it non-zero to cover
	// both authorization probes instead of the zero-value test-only shortcut.
	f.h.mu.Lock()
	setting := f.h.sets[larkBotID]
	setting.EnabledAt = time.Now().Add(-time.Hour)
	f.h.sets[larkBotID] = setting
	f.h.mu.Unlock()

	botThread := extThreadPrefix + convID(larkBotID, botGroup)
	worker := &Worker{
		Name: "bot-fixed-e2e", Machine: f.run.set.Machine, Thread: botThread,
		Conv: convID(larkBotID, botGroup), PaneID: "pane@" + f.run.set.Machine,
		Cwd: "/work/group",
	}
	f.sp.mu.Lock()
	f.sp.st.Workers[worker.Name] = worker
	f.sp.mu.Unlock()
	f.sp.SetIngressSemanticHook(func(_ context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		if ev.MsgID == "om_legacy_group_req" && rule.Name == "Bot Fixed Auto" {
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "not fixed"}, nil
		}
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 20}, nil
	})

	fixedRule, _, err := f.sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Bot Fixed Auto", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkBotID, Scopes: []string{watchScopeGroup}, Chats: []string{botGroup}},
		Target: worker.Name, TargetThread: botThread,
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "DeviceId: 100001",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	botReceive(t, f.bot, extproto.Message{
		ChatID: botGroup, ChatKind: chatGroup, ID: "om_fixed_group_req",
		Sender: botOwner, SenderName: "Owner", Text: "what is your device id?",
	})
	f.sp.semanticWg.Wait()

	var outs []*OutboxItem
	waitFor(t, "lark-bot fixed auto reply", func() bool {
		outs = f.h.store.outs("conv = ?", convID(larkBotID, botGroup))
		return len(outs) == 1 && outs[0].State == extproto.DeliverySent
	})
	out := outs[0]
	if out.WatchRuleID != fixedRule.ID || !out.WatchBotDedicated || out.ReplyTo != "om_fixed_group_req" || out.Text != "DeviceId: 100001" {
		t.Fatalf("unexpected lark-bot fixed reply: %+v", out)
	}
	f.sp.mu.Lock()
	fixedTriggers := 0
	for _, trigger := range f.sp.st.Triggers {
		if trigger.WatchRuleID == fixedRule.ID {
			fixedTriggers++
		}
	}
	f.sp.mu.Unlock()
	if fixedTriggers != 0 {
		t.Fatalf("fixed reply must not invoke an LLM trigger, got %d", fixedTriggers)
	}

	// The moved authorization check must preserve the legacy LLM path too.
	llmRule, _, err := f.sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Bot Legacy LLM", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkBotID, Scopes: []string{watchScopeGroup}, Chats: []string{botGroup}},
		Target: worker.Name, TargetThread: botThread,
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"llm_prompt": "legacy LLM prompt", "reply_mode": watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	botReceive(t, f.bot, extproto.Message{
		ChatID: botGroup, ChatKind: chatGroup, ID: "om_legacy_group_req",
		Sender: botOwner, SenderName: "Owner", Text: "please answer with the model",
	})
	f.sp.semanticWg.Wait()

	f.sp.mu.Lock()
	var legacy *Trigger
	for _, trigger := range f.sp.st.Triggers {
		if trigger.WatchRuleID == llmRule.ID {
			legacy = trigger
			break
		}
	}
	f.sp.mu.Unlock()
	if legacy == nil || !strings.Contains(legacy.Text, "legacy LLM prompt") {
		t.Fatalf("legacy LLM trigger was not preserved: %+v", legacy)
	}
}
