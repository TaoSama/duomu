package duomu

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// newReactionRuleHub runs a larkx connector stub that records reaction calls.
func newReactionRuleHub(t *testing.T, noWrites bool) (*Super, *extHost, func() []extproto.InboxLarkActionRequest) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		if err := hubConn.Close(); err != nil {
			t.Error(err)
		}
		if err := extConn.Close(); err != nil {
			t.Error(err)
		}
	})
	var mu sync.Mutex
	var calls []extproto.InboxLarkActionRequest
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxLarkAction {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		calls = append(calls, req)
		mu.Unlock()
		return extproto.InboxLarkActionResult{}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	set := h.settingLocked(larkxID)
	set.NoWrites = noWrites
	h.sets[larkxID] = set
	h.mu.Unlock()
	return sp, h, func() []extproto.InboxLarkActionRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]extproto.InboxLarkActionRequest(nil), calls...)
	}
}

func reactionRuleSpec(key string) watchCreateSpec {
	sem := map[string]any{
		"filter_mode": watchFilterModeExact, "filter_exact": "收到",
		"exec_mode": watchExecModeReaction, "reply_mode": watchReplyModeApproval,
	}
	if key != "" {
		sem["reaction_key"] = key
	}
	return watchCreateSpec{
		Kind: watchKindRule, Name: "Reaction", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: sem,
	}
}

func TestWatchReactionRuleValidation(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule, _, err := sp.addWatch(reactionRuleSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	if rule.Semantic["exec_mode"] != watchExecModeReaction || rule.Semantic["reaction_key"] != nil {
		t.Fatalf("reaction rule saved as %+v", rule.Semantic)
	}
	rule, _, err = sp.addWatch(reactionRuleSpec("THUMBSUP"))
	if err != nil || rule.Semantic["reaction_key"] != "THUMBSUP" {
		t.Fatalf("reaction key: %+v err=%v", rule.Semantic, err)
	}
	if _, _, err := sp.addWatch(reactionRuleSpec("bad key")); err == nil {
		t.Fatal("an invalid emoji key must be rejected")
	}
	spec := reactionRuleSpec("")
	spec.Filter.Channel = "fake"
	if _, _, err := sp.addWatch(spec); err == nil {
		t.Fatal("reaction rules are larkx-only")
	}
}

func TestExtWatchReactionRuleReactsToMatchedMessage(t *testing.T) {
	tests := []struct {
		name               string
		noWrites           bool
		key, wantKey, text string
		wantSkip           string
	}{
		{name: "default follows working reaction", text: "收到", wantKey: defaultWorkingReaction},
		{name: "rule key", key: "THUMBSUP", text: "收到", wantKey: "THUMBSUP"},
		{name: "writes off", noWrites: true, text: "收到", wantSkip: "允许写入已关闭"},
		{name: "miss", text: "收到了吗"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, calls := newReactionRuleHub(t, tc.noWrites)
			rule, _, err := sp.addWatch(reactionRuleSpec(tc.key))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
				Chat: "dm_react", ChatName: "测试用户", ChatKind: watchScopeDM,
				ID: "7001", Sender: "u_test", SenderName: "测试用户", Text: tc.text, At: time.Now(), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()

			got := calls()
			if tc.wantKey == "" {
				if len(got) != 0 {
					t.Fatalf("no reaction expected, got %+v", got)
				}
			} else if len(got) != 1 || got[0].Action != "reaction" || got[0].ChatID != "dm_react" ||
				got[0].MessageID != "7001" || got[0].Key != tc.wantKey || got[0].Active == nil || !*got[0].Active {
				t.Fatalf("reaction calls = %+v, want %s on 7001", got, tc.wantKey)
			}
			sp.mu.Lock()
			triggers, entries := len(sp.st.Triggers), len(sp.st.Entries)
			sp.mu.Unlock()
			if triggers != 0 || entries != 0 {
				t.Fatalf("reaction must not wake the Agent or draft: triggers=%d entries=%d", triggers, entries)
			}
			if len(h.store.outs("conv = ?", "larkx:dm_react")) != 0 {
				t.Fatal("reaction must not send a text reply")
			}
			if tc.wantSkip != "" {
				hits, err := sp.listWatchHits(rule.ID, watchVerdictSkip, "all", 10)
				if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Summary, tc.wantSkip) {
					t.Fatalf("skip ledger: %+v err=%v", hits, err)
				}
			}
			if tc.wantKey != "" {
				waitFor(t, "reaction recorded as an auto reply", func() bool {
					stats, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
					return err == nil && stats[rule.ID].AutoReplied == 1
				})
			}
		})
	}
}

func TestWatchReactionRuleRejectsBatchAndQuota(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	for _, p := range []*WatchWakePolicy{
		{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}},
		{Quota: WatchQuotaPolicy{Max: 1, Window: "1h"}},
	} {
		spec := reactionRuleSpec("")
		spec.WakePolicy = p
		if _, _, err := sp.addWatch(spec); err == nil || !strings.Contains(err.Error(), "回表情不支持") {
			t.Fatalf("reaction rule accepted %+v: err=%v", p, err)
		}
	}

	// A replying rule with batch and quota drops both when switched to reaction.
	spec := reactionRuleSpec("")
	spec.Semantic["exec_mode"] = watchExecModeFixed
	spec.Semantic["fixed_reply"] = "好的"
	spec.WakePolicy = &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}, Quota: WatchQuotaPolicy{Max: 1, Window: "1h"}}
	rule, _, err := sp.addWatch(spec)
	if err != nil {
		t.Fatal(err)
	}
	updated, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: reactionRuleSpec("").Semantic})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := watchBatchTiming(updated); ok || updated.WakePolicy.Quota.Max != 0 {
		t.Fatalf("switching to reaction kept batch or quota: %+v", updated.WakePolicy)
	}
}

func TestExtWatchReactionRulesAddOneEmojiPerMessage(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, false)
	first, _, err := sp.addWatch(reactionRuleSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := sp.addWatch(reactionRuleSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := sp.addWatch(reactionRuleSpec("THUMBSUP"))
	if err != nil {
		t.Fatal(err)
	}
	msg := incomingMsg{Chat: "dm_react", ChatName: "测试用户", ChatKind: watchScopeDM,
		ID: "7002", Sender: "u_test", SenderName: "测试用户", Text: "收到", At: time.Now(), Live: true}
	for range 2 { // a redelivered message reacts only once
		if _, _, err := h.fileIncoming(h.cat[larkxID], msg); err != nil {
			t.Fatal(err)
		}
		sp.semanticWg.Wait()
	}
	keys := map[string]int{}
	for _, c := range calls() {
		keys[c.Key]++
	}
	if len(calls()) != 2 || keys[defaultWorkingReaction] != 1 || keys["THUMBSUP"] != 1 {
		t.Fatalf("reaction calls = %+v, want one per emoji", calls())
	}
	dup := 0
	for _, r := range []*ExtWatchRule{first, second, other} {
		hits, err := sp.listWatchHits(r.ID, watchVerdictHit, "all", 10)
		if err != nil || len(hits) != 1 {
			t.Fatalf("rule %s hits=%+v err=%v", r.ID, hits, err)
		}
		if strings.Contains(hits[0].Summary, "相同表情由其他规则负责添加") {
			dup++
		}
	}
	if dup != 1 {
		t.Fatalf("exactly one rule should record the shared emoji as already added, got %d", dup)
	}
}

// A reaction that never reached Feishu (the extension was down) gives up its
// claim: a later rule adds the emoji instead of reporting it as added.
func TestExtWatchReactionNotSentReleasesItsClaim(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, false)
	first, _, err := sp.addWatch(reactionRuleSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	run := h.runs[larkxID]
	delete(h.runs, larkxID)
	h.mu.Unlock()
	msg := incomingMsg{Chat: "dm_react", ChatName: "测试用户", ChatKind: watchScopeDM,
		ID: "7003", Sender: "u_test", SenderName: "测试用户", Text: "收到", At: time.Now(), Live: true}
	if _, _, err := h.fileIncoming(h.cat[larkxID], msg); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if hits, err := sp.listWatchHits(first.ID, watchVerdictError, "all", 10); err != nil || len(hits) != 1 {
		t.Fatalf("first rule failure ledger: %+v err=%v", hits, err)
	}

	h.mu.Lock()
	h.runs[larkxID] = run
	h.mu.Unlock()
	second, _, err := sp.addWatch(reactionRuleSpec(""))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(h.cat[larkxID], msg); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 1 || got[0].MessageID != "7003" {
		t.Fatalf("reaction calls = %+v, want the second rule to add the emoji", got)
	}
	hits, err := sp.listWatchHits(second.ID, watchVerdictHit, "all", 10)
	if err != nil || len(hits) != 1 || strings.Contains(hits[0].Summary, "其他规则") {
		t.Fatalf("second rule hits = %+v err=%v", hits, err)
	}
}

// Pre-Feishu extension error codes (not_running / not_signed_in / not_ready)
// prove Feishu was never called and must release the shared emoji claim, while
// an ambiguous error (timeout) keeps the claim to avoid duplicate reactions.
func TestExtWatchReactionPreFeishuErrorCodesReleaseClaim(t *testing.T) {
	for _, tc := range []struct {
		code        string
		wantRelease bool
	}{
		{extproto.ErrNotRunning, true},
		{extproto.ErrNotSignedIn, true},
		{extproto.ErrNotReady, true},
		{extproto.ErrTimeout, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			m := fakeManifest(larkxID, "receive")
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
			hubConn, extConn := net.Pipe()
			t.Cleanup(func() { _ = hubConn.Close(); _ = extConn.Close() })

			var mu sync.Mutex
			failNext := true
			succeeded := 0
			peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
			remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				mu.Lock()
				defer mu.Unlock()
				if failNext {
					failNext = false
					return nil, extproto.Errorf(tc.code, "pre-send %s", tc.code)
				}
				succeeded++
				return extproto.InboxLarkActionResult{}, nil
			}, nil)
			go peer.Serve(t.Context())
			go remote.Serve(t.Context())

			h.mu.Lock()
			h.cat[larkxID] = m
			h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
			h.mu.Unlock()

			if _, _, err := sp.addWatch(reactionRuleSpec("THUMBSUP")); err != nil {
				t.Fatal(err)
			}
			msg := incomingMsg{Chat: "dm_react", ChatName: "测试用户", ChatKind: watchScopeDM,
				ID: "7010-" + tc.code, Sender: "u_test", SenderName: "测试用户", Text: "收到", At: time.Now(), Live: true}
			if _, _, err := h.fileIncoming(h.cat[larkxID], msg); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()

			second, _, err := sp.addWatch(reactionRuleSpec("THUMBSUP"))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.fileIncoming(h.cat[larkxID], msg); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()

			mu.Lock()
			got := succeeded
			mu.Unlock()
			if tc.wantRelease {
				if got != 1 {
					t.Fatalf("code=%s: succeeded=%d, want 1 (claim should have been released)", tc.code, got)
				}
				hits, err := sp.listWatchHits(second.ID, watchVerdictHit, "all", 10)
				if err != nil || len(hits) != 1 || strings.Contains(hits[0].Summary, "其他规则") {
					t.Fatalf("code=%s: second rule hits=%+v err=%v", tc.code, hits, err)
				}
			} else if got != 0 {
				t.Fatalf("code=%s: succeeded=%d, want 0 (ambiguous error must keep claim)", tc.code, got)
			}
		})
	}
}

func TestExtHostStripsLegacyRuleReactionSetting(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	newExtStore(sp.db).setKV("ext_settings", `[{"id":"larkx","enabled":true,"config":{"region":"feishu","self_mention":true,"group_topics":true,"doc_read_back":true,"show_recalled":false,"hide_muted":true,"rule_reaction":false}}]`)

	h := newExtHost(sp.s, sp, t.TempDir())
	man := h.manifest(larkxID)
	if man == nil {
		t.Fatal("larkx manifest missing from catalog")
	}
	if _, exists := man.Configuration.Properties["rule_reaction"]; exists {
		t.Fatal("larkx manifest must not expose rule_reaction option")
	}
	if _, exists := h.setting(larkxID).Config["rule_reaction"]; exists {
		t.Fatalf("legacy rule_reaction remained in memory: %+v", h.setting(larkxID).Config)
	}
	if raw := h.store.kv("ext_settings"); strings.Contains(raw, "rule_reaction") {
		t.Fatalf("legacy rule_reaction remained in stored ext_settings: %s", raw)
	}
	before := h.setting(larkxID).Config
	after := man.configWithDefaults(map[string]any{"region": "feishu", "hide_muted": false})
	if !sameJSON(man.programConfig(before), man.programConfig(after)) {
		t.Fatalf("programConfig diverged after stripping legacy rule_reaction: before=%+v after=%+v", man.programConfig(before), man.programConfig(after))
	}
}

func TestExtHostLarkFooterDefaultDoesNotRestart(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	newExtStore(sp.db).setKV("ext_settings", `[{"id":"larkx","enabled":true,"config":{"region":"feishu","hide_muted":true}}]`)
	h := newExtHost(sp.s, sp, t.TempDir())
	stopped := false
	run := &extRun{h: h, man: h.manifest(larkxID), cancel: func() { stopped = true }}
	h.runs[larkxID] = run

	saved, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config = map[string]any{"region": "feishu", "hide_muted": false}
	})
	if err != nil {
		t.Fatal(err)
	}
	if stopped || h.run(larkxID) != run || saved.Config["footer_color"] != "default" {
		t.Fatalf("first save stopped=%v config=%v", stopped, saved.Config)
	}

	saved, err = h.configure(larkxID, func(x *ExtSetting) {
		x.Config = map[string]any{"region": "feishu", "hide_muted": false, "footer_color": "rainbow"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stopped || h.run(larkxID) == run || run.man.programConfig(saved.Config)["footer_color"] != "rainbow" {
		t.Fatalf("rainbow save stopped=%v config=%v", stopped, saved.Config)
	}
}
