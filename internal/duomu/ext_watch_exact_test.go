package duomu

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func exactFixedReplySpec(channel, pattern string) watchCreateSpec {
	return watchCreateSpec{
		Kind: watchKindRule, Name: "Exact Fixed Reply", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: channel, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"filter_mode": watchFilterModeExact, "filter_exact": pattern,
			"exec_mode": watchExecModeFixed, "fixed_reply": "DeviceId: 100001",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	}
}

func TestWatchExactSemanticConfigParseAndValidate(t *testing.T) {
	cfg := parseWatchSemanticConfig(map[string]any{
		"filter_mode": " EXACT ", "filter_exact": " DeviceId\n/help ",
	})
	if cfg.filterMode() != watchFilterModeExact || !cfg.isDirectFilter() || !directFilterReady(cfg) {
		t.Fatalf("exact config should be a ready direct filter: %+v", cfg)
	}
	if directFilterReady(parseWatchSemanticConfig(map[string]any{"filter_mode": "exact"})) {
		t.Fatal("empty exact candidates must not be ready")
	}
	sanitized := sanitizeWatchSemanticMap(map[string]any{
		"filter_mode": "exact", "filter_exact": "DeviceId\n/help",
	})
	if sanitized["filter_mode"] != watchFilterModeExact || sanitized["filter_exact"] != "DeviceId\n/help" {
		t.Fatalf("exact fields not preserved by sanitize: %+v", sanitized)
	}

	sp, _, _ := newExtTestHub(t)
	if _, _, err := sp.addWatch(exactFixedReplySpec(larkxID, " \n ")); err == nil || !strings.Contains(err.Error(), "完全匹配内容不能为空") {
		t.Fatalf("empty exact candidates error = %v", err)
	}
	rule, _, err := sp.addWatch(exactFixedReplySpec(larkxID, "DeviceId\n/help"))
	if err != nil {
		t.Fatalf("valid exact fixed reply rejected without model provider: %v", err)
	}
	if rule.compiledDirectRe != nil {
		t.Fatal("exact matching must not compile its literal candidates as regex")
	}
	sp.mu.Lock()
	hook := sp.resolveSemanticHookLocked(rule)
	runnable := sp.canRunSemanticRuleLocked(rule)
	sp.mu.Unlock()
	if hook == nil || !runnable {
		t.Fatalf("exact rule must run locally: hook=%v runnable=%v", hook, runnable)
	}
}

func TestWatchExactCandidateSetIsCachedOnRule(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule, _, err := sp.addWatch(exactFixedReplySpec(larkxID, " DeviceId \n/help\n/help"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rule.compiledExactWants) != 2 {
		t.Fatalf("addWatch exact set = %#v, want two normalized candidates", rule.compiledExactWants)
	}
	if _, ok := rule.compiledExactWants["DeviceId"]; !ok {
		t.Fatal("trimmed exact candidate missing from cache")
	}

	// A cached rule must not reparse its source text for each incoming message.
	cachedOnly := *rule
	cachedOnly.Semantic = map[string]any{"filter_mode": watchFilterModeExact, "filter_exact": "Other"}
	got, err := evalExactWatchFilter(context.Background(), cachedOnly, IngressEvent{Text: "DeviceId"})
	if err != nil || got.Verdict != watchActionWake {
		t.Fatalf("cached exact verdict=%q err=%v", got.Verdict, err)
	}

	if err := sp.loadWatchRules(); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	idx, loaded := sp.watchByIDLocked(rule.ID)
	sp.mu.Unlock()
	if idx < 0 || loaded == nil || len(loaded.compiledExactWants) != 2 {
		t.Fatal("loadWatchRules must rebuild the exact candidate set")
	}

	updated, found, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: exactFixedReplySpec(larkxID, "Status").Semantic,
	})
	if err != nil || !found {
		t.Fatalf("updateWatch: found=%v err=%v", found, err)
	}
	if len(updated.compiledExactWants) != 1 {
		t.Fatalf("updated exact set = %#v, want one candidate", updated.compiledExactWants)
	}
	if _, ok := updated.compiledExactWants["Status"]; !ok {
		t.Fatal("updated exact candidate missing from cache")
	}
	if _, stale := updated.compiledExactWants["DeviceId"]; stale {
		t.Fatal("updating candidates must replace the cached set")
	}

	llm, found, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: map[string]any{
		"filter_prompt": "p", "llm_prompt": "h", "reply_mode": "approval",
	}})
	if err != nil || !found {
		t.Fatalf("switch to LLM: found=%v err=%v", found, err)
	}
	if llm.compiledExactWants != nil {
		t.Fatal("an LLM rule must not retain an exact candidate set")
	}
}

func TestEvalExactWatchFilterVerdicts(t *testing.T) {
	tests := []struct {
		name, pattern, text, want string
	}{
		{name: "hit", pattern: "DeviceId", text: "DeviceId", want: watchActionWake},
		{name: "trim message and candidate", pattern: " DeviceId \n/help", text: "  /help  ", want: watchActionWake},
		{name: "strip leading mention", pattern: "DeviceId", text: "@我 DeviceId", want: watchActionWake},
		{name: "prefix is not exact", pattern: "DeviceId", text: "DeviceId please", want: watchActionIgnore},
		{name: "case sensitive", pattern: "DeviceId", text: "deviceid", want: watchActionIgnore},
		{name: "regex metacharacters are literal", pattern: "^/help$", text: "/help", want: watchActionIgnore},
		{name: "empty message", pattern: "DeviceId", text: " ", want: watchActionIgnore},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rule := ExtWatchRule{Semantic: map[string]any{
				"filter_mode": watchFilterModeExact, "filter_exact": tc.pattern,
			}}
			got, err := evalExactWatchFilter(context.Background(), rule, IngressEvent{Text: tc.text})
			if err != nil || got.Verdict != tc.want {
				t.Fatalf("verdict=%q want=%q err=%v", got.Verdict, tc.want, err)
			}
		})
	}
}

func TestExtWatchExactFixedReplyScenarios(t *testing.T) {
	tests := []struct {
		name             string
		smallModelEnable bool
		text             string
		wantReply        bool
	}{
		{name: "hit", smallModelEnable: true, text: "DeviceId", wantReply: true},
		{name: "miss", smallModelEnable: true, text: "DeviceId please", wantReply: false},
		{name: "small_model_disabled", smallModelEnable: false, text: "@我 /help", wantReply: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			pid := addTestSmallModelProvider(t, h)
			if _, err := h.configure(featureSmallModel, func(x *ExtSetting) { x.Enabled = tc.smallModelEnable }); err != nil {
				t.Fatal(err)
			}
			startExt(t, h, "fake")
			if _, err := h.configure("fake", func(x *ExtSetting) { x.NoWrites = false }); err != nil {
				t.Fatal(err)
			}

			var modelCalls atomic.Int32
			sp.SetIngressSemanticHook(func(context.Context, ExtWatchRule, IngressEvent) (IngressSemanticResult, error) {
				modelCalls.Add(1)
				return IngressSemanticResult{}, errors.New("small model must not be called")
			})
			spec := exactFixedReplySpec("fake", "DeviceId\n/help")
			// Stale model fields must not make a deterministic rule depend on the model switch.
			spec.Semantic["provider_id"] = pid
			spec.Semantic["model"] = "m1"
			spec.Semantic["filter_prompt"] = "unused"
			rule, _, err := sp.addWatch(spec)
			if err != nil {
				t.Fatal(err)
			}

			if _, _, err := h.fileIncoming(h.cat["fake"], incomingMsg{
				Chat: "dm_exact", ChatName: "测试用户", ChatKind: watchScopeDM,
				ID: "msg_exact", Sender: "u_test", SenderName: "测试用户", Text: tc.text, At: time.Now(), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()

			outs := h.store.outs("conv = ?", "fake:dm_exact")
			if tc.wantReply {
				waitFor(t, "exact fixed reply sent", func() bool {
					outs = h.store.outs("conv = ?", "fake:dm_exact")
					return len(outs) == 1 && outs[0].State == extproto.DeliverySent
				})
				if outs[0].Text != "DeviceId: 100001" || outs[0].Footer != "" || outs[0].ReplyTo != "msg_exact" {
					t.Fatalf("unexpected exact fixed reply: %+v", outs[0])
				}
			} else if len(outs) != 0 {
				t.Fatalf("exact miss must not reply: %+v", outs)
			}
			if got := modelCalls.Load(); got != 0 {
				t.Fatalf("small-model hook calls = %d, want 0", got)
			}
			sp.mu.Lock()
			triggers := len(sp.st.Triggers)
			entries := len(sp.st.Entries)
			sp.mu.Unlock()
			if triggers != 0 || entries != 0 {
				t.Fatalf("fixed reply must bypass Agent triggers and drafts: triggers=%d entries=%d", triggers, entries)
			}

			wantVerdict := watchVerdictSkip
			wantMatched, wantAuto := 0, 0
			if tc.wantReply {
				wantVerdict = watchVerdictHit
				wantMatched, wantAuto = 1, 1
			}
			hits, err := sp.listWatchHits(rule.ID, wantVerdict, "all", 10)
			if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Summary, "完全匹配") {
				t.Fatalf("unexpected %s ledger: %+v err=%v", wantVerdict, hits, err)
			}
			stats, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
			if err != nil {
				t.Fatal(err)
			}
			if got := stats[rule.ID]; got.Consumed != 1 || got.Matched != wantMatched || got.AutoReplied != wantAuto {
				t.Fatalf("unexpected exact stats: %+v", got)
			}
		})
	}
}

func TestExtWatchMixedRulesUsePerRuleSemanticHooks(t *testing.T) {
	for _, tc := range []struct {
		name       string
		exactFirst bool
	}{
		{name: "exact_first", exactFirst: true},
		{name: "llm_first", exactFirst: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			pid := addTestSmallModelProvider(t, h)
			startExt(t, h, "fake")
			if _, err := h.configure("fake", func(x *ExtSetting) { x.NoWrites = false }); err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			calls := map[string]int{}
			sp.SetIngressSemanticHook(func(_ context.Context, rule ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
				mu.Lock()
				calls[rule.ID]++
				mu.Unlock()
				return IngressSemanticResult{Verdict: watchActionWake, Summary: "小模型命中"}, nil
			})
			addExact := func() *ExtWatchRule {
				rule, _, err := sp.addWatch(exactFixedReplySpec("fake", "DeviceId"))
				if err != nil {
					t.Fatal(err)
				}
				return rule
			}
			addLLM := func() *ExtWatchRule {
				rule, _, err := sp.addWatch(watchCreateSpec{
					Kind: watchKindRule, Name: "Model Fixed Reply", Enabled: boolPtr(true), Action: watchActionSemantic,
					Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}},
					Semantic: map[string]any{
						"provider_id": pid, "model": "m1", "filter_prompt": "match",
						"exec_mode": watchExecModeFixed, "fixed_reply": "Model matched",
						"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				return rule
			}
			var exactRule, llmRule *ExtWatchRule
			if tc.exactFirst {
				exactRule, llmRule = addExact(), addLLM()
			} else {
				llmRule, exactRule = addLLM(), addExact()
			}

			if _, _, err := h.fileIncoming(h.cat["fake"], incomingMsg{
				Chat: "dm_mixed", ChatName: "测试用户", ChatKind: watchScopeDM,
				ID: "msg_mixed", Sender: "u_test", SenderName: "测试用户", Text: "DeviceId", At: time.Now(), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			// A second message that misses the exact filter falls through to the LLM rule.
			if _, _, err := h.fileIncoming(h.cat["fake"], incomingMsg{
				Chat: "dm_mixed", ChatName: "测试用户", ChatKind: watchScopeDM,
				ID: "msg_mixed_llm", Sender: "u_test", SenderName: "测试用户", Text: "NeedModel", At: time.Now(), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()
			var outs []*OutboxItem
			waitFor(t, "both mixed-rule fixed replies sent", func() bool {
				outs = h.store.outs("conv = ?", "fake:dm_mixed")
				if len(outs) != 2 {
					return false
				}
				return outs[0].State == extproto.DeliverySent && outs[1].State == extproto.DeliverySent
			})
			byRule := map[string]string{}
			for _, out := range outs {
				byRule[out.WatchRuleID] = out.Text
			}
			if byRule[exactRule.ID] != "DeviceId: 100001" || byRule[llmRule.ID] != "Model matched" {
				t.Fatalf("mixed-rule replies used the wrong hooks: %+v", byRule)
			}
			mu.Lock()
			exactCalls, llmCalls := calls[exactRule.ID], calls[llmRule.ID]
			mu.Unlock()
			if exactCalls != 0 || llmCalls != 1 {
				t.Fatalf("model hook calls: exact=%d want 0, llm=%d want 1", exactCalls, llmCalls)
			}
		})
	}
}
