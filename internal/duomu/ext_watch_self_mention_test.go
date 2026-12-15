package duomu

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildIngressEventCountsSelfMentionAsAtMe(t *testing.T) {
	c := InboxConv{ID: convID(larkxID, "oc_g"), Ext: larkxID, Chat: "oc_g", Name: "G", Kind: chatGroup}
	base := incomingMsg{Chat: "oc_g", ChatKind: chatGroup, ID: "m1", Sender: "u_me", Mine: true, Text: "hi", At: time.Now(), Live: true}

	selfMention := base
	selfMention.Mention = true // extension switch on: own @-mention, legacy adapter sends no at_me
	ev := buildIngressEvent(c, selfMention, "", false, true, false, nil)
	if !ev.AtMe || !ev.FromYou {
		t.Fatalf("self mention must be AtMe, got AtMe=%v FromYou=%v", ev.AtMe, ev.FromYou)
	}

	switchOff := base
	switchOff.ID = "m2"
	ev2 := buildIngressEvent(c, switchOff, "", false, true, false, nil)
	if ev2.AtMe {
		t.Fatal("with the switch off the own message must not count as AtMe")
	}

	other := base
	other.ID = "m3"
	other.Sender, other.Mine, other.AtMe = "u_a", false, true
	ev3 := buildIngressEvent(c, other, "", false, true, false, nil)
	if !ev3.AtMe || ev3.FromYou {
		t.Fatalf("someone else @-ing you stays AtMe and not FromYou: %+v", ev3)
	}
}

func TestExtWatchSelfMentionReachesAtMeRulesBySwitch(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_g", "Duty Group")

	var calls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil
	}
	sp.mu.Unlock()

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Only", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_g"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me only", "llm_prompt": "handle", "reply_mode": "approval",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The rule intentionally has no include_self flag, like every UI-created rule.
	if rule.IncludeSelf {
		t.Fatal("test rule must keep IncludeSelf=false")
	}

	incoming := func(msgID string, mine, atMe, mention bool, sender string) {
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_g", ChatName: "Duty Group", ChatKind: "group",
			ID: msgID, Sender: sender, SenderName: sender, Mine: mine,
			AtMe: atMe, Mention: mention, Text: "/help", At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("fileIncoming %s: %v", msgID, err)
		}
	}

	// Switch ON, legacy adapter wire shape: mention only, no at_me flag.
	incoming("self_on_legacy", true, false, true, "u_me")
	// Switch ON, updated adapter: both flags arrive.
	incoming("self_on_new", true, true, true, "u_me")
	// Switch OFF: neither flag — the rule must not see the own message.
	incoming("self_off", true, false, false, "u_me")
	// Someone else @-ing you keeps working.
	incoming("other_at", false, true, false, "u_a")
	sp.semanticWg.Wait()

	if got := calls.Load(); got != 3 {
		t.Fatalf("semantic calls=%d, want 3 (two self-mention states on + one other @)", got)
	}
	perRule, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if perRule[rule.ID].Matched != 3 {
		t.Fatalf("matched=%d, want 3; stats=%+v", perRule[rule.ID].Matched, perRule[rule.ID])
	}
}

// findTriggerByKeyLocked returns the in-memory trigger with the given idempotency key.
func findTriggerByKeyLocked(t *testing.T, sp *Super, key string) *Trigger {
	t.Helper()
	for _, tr := range sp.st.Triggers {
		if tr.Key == key {
			return tr
		}
	}
	return nil
}

// TestExtWatchSelfMentionHeldWakeFinalizedByVerdict drives the durable held
// legacy wake through every verdict: ignore/error release the same trigger back
// to the queue, wake/notify revoke it so the rule's own trigger is the only wake.
func TestExtWatchSelfMentionHeldWakeFinalizedByVerdict(t *testing.T) {
	cases := []struct {
		name        string
		verdict     string
		hookErr     error
		wantQueued  bool
		wantWakeTrg bool
	}{
		{name: "llm ignore releases held wake", verdict: watchActionIgnore, wantQueued: true},
		{name: "regex miss releases held wake", verdict: watchActionIgnore, wantQueued: true},
		{name: "hook error releases held wake", hookErr: errors.New("gateway down"), wantQueued: true},
		{name: "wake revokes held wake without duplicate", verdict: watchActionWake, wantWakeTrg: true},
		{name: "notify revokes held wake without duplicate", verdict: watchActionNotify},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			pid := addTestSmallModelProvider(t, h)
			larkM := fakeManifest("larkx", "archive")
			authorizeLarkGroupForTest(t, h, "oc_g", "Duty Group")
			sp.mu.Lock()
			sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
				if tc.hookErr != nil {
					return IngressSemanticResult{}, tc.hookErr
				}
				return IngressSemanticResult{Verdict: tc.verdict, Summary: tc.name}, nil
			}
			sp.mu.Unlock()

			if _, _, err := sp.addWatch(watchCreateSpec{
				Kind: "rule", Name: "AtMe Rule", Enabled: boolPtr(true), Action: "semantic",
				Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_g"}, AtMe: true},
				Semantic: map[string]any{
					"provider_id": pid, "model": "gpt-luna-mini",
					"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
				},
			}); err != nil {
				t.Fatal(err)
			}

			msgID := "self_" + tc.name
			if _, _, err := h.fileIncoming(larkM, incomingMsg{
				Chat: "oc_g", ChatName: "Duty Group", ChatKind: "group",
				ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
				AtMe: false, Mention: true, Text: "/help look at this", At: time.Now(), Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			sp.semanticWg.Wait()

			legacyKey := "ext:larkx:oc_g:" + msgID
			sp.mu.Lock()
			legacy := findTriggerByKeyLocked(t, sp, legacyKey)
			watchCount := 0
			for _, tr := range sp.st.Triggers {
				if strings.HasPrefix(tr.Key, "watch:") {
					watchCount++
				}
			}
			// The coordination map is keyed by the full event MsgKey, not the bare msgID.
			_, pending := sp.selfMentionTakeovers[convID(larkxID, "oc_g")+":"+msgID]
			sp.mu.Unlock()

			if legacy == nil {
				t.Fatalf("held legacy trigger %s must be persisted and finalized", legacyKey)
			}
			if tc.wantQueued && legacy.Status != "queued" {
				t.Fatalf("legacy status=%q want queued (released unchanged)", legacy.Status)
			}
			if !tc.wantQueued && !tc.wantWakeTrg && legacy.Status != "ignored" {
				t.Fatalf("legacy status=%q want ignored (revoked by notify takeover)", legacy.Status)
			}
			if tc.wantWakeTrg && legacy.Status != "ignored" {
				t.Fatalf("legacy status=%q want ignored when a wake rule takes over", legacy.Status)
			}
			if tc.wantQueued {
				if !strings.HasPrefix(legacy.Text, "[larkx ·") || !strings.Contains(legacy.Text, "/help look at this") {
					t.Fatalf("released legacy lost context assembly: %q", legacy.Text)
				}
			}
			if (watchCount > 0) != tc.wantWakeTrg {
				t.Fatalf("watch trigger count=%d, want wake=%v", watchCount, tc.wantWakeTrg)
			}
			if pending {
				t.Fatal("takeover coordination must be cleaned up using the full MsgKey")
			}
		})
	}
}

func TestExtWatchSelfMentionOneWakeAmongIgnoresRevokesHeldWake(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_g", "Duty Group")
	var ruleCounter atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		// The second rule wakes; the first one ignores.
		if ruleCounter.Add(1)%2 == 0 {
			return IngressSemanticResult{Verdict: watchActionWake}, nil
		}
		return IngressSemanticResult{Verdict: watchActionIgnore}, nil
	}
	sp.mu.Unlock()

	spec := func(name string) watchCreateSpec {
		return watchCreateSpec{
			Kind: "rule", Name: name, Enabled: boolPtr(true), Action: "semantic",
			Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_g"}, AtMe: true},
			Semantic: map[string]any{
				"provider_id": pid, "model": "gpt-luna-mini",
				"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
			},
		}
	}
	if _, _, err := sp.addWatch(spec("Rule A")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.addWatch(spec("Rule B")); err != nil {
		t.Fatal(err)
	}

	msgID := "self_multi"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_g", ChatName: "Duty Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: true, Mention: true, Text: "/help", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	sp.mu.Lock()
	legacy := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_g:"+msgID)
	watchCount := 0
	for _, tr := range sp.st.Triggers {
		if strings.HasPrefix(tr.Key, "watch:") {
			watchCount++
		}
	}
	_, pending := sp.selfMentionTakeovers[convID(larkxID, "oc_g")+":"+msgID]
	sp.mu.Unlock()

	if legacy == nil || legacy.Status != "ignored" {
		t.Fatalf("one waking rule must revoke the held legacy wake: %+v", legacy)
	}
	if watchCount == 0 {
		t.Fatal("the waking rule must produce a watch trigger")
	}
	if pending {
		t.Fatal("takeover state must be cleaned up")
	}
}

// TestExtWatchSelfMentionRegexMissReleasesHeldWakeWithoutModel reproduces the
// P1 scenario through the real zero-token regex hook (no model provider): a self
// @-mention the regex does not match still wakes the agent, while a match takes
// over and revokes the duplicate legacy wake.
func TestExtWatchSelfMentionRegexMissReleasesHeldWakeWithoutModel(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_g", "Duty Group")

	// No small-model extension/provider is configured: the regex hook is local.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Deploy Regex", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_g"}, AtMe: true},
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": `^/deploy\b`,
			"llm_prompt": "run the deploy", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	msgID := "self_regex_miss"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_g", ChatName: "Duty Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "帮我看下这个 bug", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	sp.mu.Lock()
	miss := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_g:"+msgID)
	watchCount := 0
	for _, tr := range sp.st.Triggers {
		if strings.HasPrefix(tr.Key, "watch:") {
			watchCount++
		}
	}
	_, pending := sp.selfMentionTakeovers[convID(larkxID, "oc_g")+":"+msgID]
	sp.mu.Unlock()

	if miss == nil || miss.Status != "queued" {
		t.Fatalf("a regex miss must release the held self @-mention wake: %+v", miss)
	}
	if watchCount != 0 {
		t.Fatal("the non-matching regex rule must not produce a watch trigger")
	}
	if pending {
		t.Fatal("takeover state must be cleaned up")
	}

	// And when the regex matches, the rule takes over and revokes the held wake.
	hitID := "self_regex_hit"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_g", ChatName: "Duty Group", ChatKind: "group",
		ID: hitID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/deploy now", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	sp.mu.Lock()
	hit := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_g:"+hitID)
	watchHits := 0
	for _, tr := range sp.st.Triggers {
		if strings.HasPrefix(tr.Key, "watch:") {
			watchHits++
		}
	}
	sp.mu.Unlock()
	if hit == nil || hit.Status != "ignored" {
		t.Fatalf("a regex match must revoke the held legacy wake: %+v", hit)
	}
	if watchHits != 1 {
		t.Fatalf("want exactly one regex watch trigger, got %d", watchHits)
	}
}

// authorizeDedicatedAgentConvForTest creates an agent-handled group conversation
// so prepareConvDeliveryLocked exercises the WaitForConvWorker path.
func authorizeDedicatedAgentConvForTest(t *testing.T, h *extHost, chat, name string) InboxConv {
	t.Helper()
	c := InboxConv{
		ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: name,
		Kind: chatGroup, On: true, Anyone: true, Handler: handlerAgent,
	}
	tx, err := h.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := putInboxConv(tx, &c); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	h.store.mu.Lock()
	h.store.convs[c.ID] = &c
	h.store.mu.Unlock()
	return c
}

// TestExtWatchSelfMentionHeldWakeFieldEquivalence guards R2 P1-1: the held wake
// released after a rule declines must be field-identical to an ordinary legacy
// trigger that no rule intercepted — same action, dedicated-worker wait, lark
// request/text/images, alias and thread linkage.
func TestExtWatchSelfMentionHeldWakeFieldEquivalence(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	c := authorizeDedicatedAgentConvForTest(t, h, "oc_ded", "Dedicated Group")

	image := "router/larkx/img-a.png"
	incoming := func(msgID, text string) {
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: "oc_ded", ChatName: "Dedicated Group", ChatKind: "group",
			ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
			AtMe: false, Mention: true, Text: text, Images: []string{image},
			At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("fileIncoming %s: %v", msgID, err)
		}
	}

	// Baseline: no matching rule yet, so the ordinary legacy path fires immediately.
	incoming("base_msg", "/help baseline")
	baseline := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_ded:base_msg")
	if baseline == nil {
		t.Fatal("baseline legacy trigger not created")
	}

	// Now add a rule that always ignores; the next self @-mention is held then released.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "AtMe Ignore", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_ded"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "noise"}, nil
	}
	sp.mu.Unlock()

	incoming("held_msg", "/help held then released")
	sp.semanticWg.Wait()
	released := findTriggerByKeyLocked(t, sp, "ext:larkx:oc_ded:held_msg")
	if released == nil {
		t.Fatal("released held trigger not found")
	}

	// Explicit delivery fields the lossy replay used to drop.
	if released.Status != "queued" {
		t.Fatalf("released trigger status=%q want queued", released.Status)
	}
	if released.Action != "respond" {
		t.Fatalf("released trigger action=%q want respond (ordinary legacy path promotes candidate)", released.Action)
	}
	if !released.WaitForConvWorker {
		t.Fatal("released trigger must keep WaitForConvWorker for the dedicated agent conversation")
	}
	if released.LarkRequest == nil {
		t.Fatal("released trigger lost its LarkRequest")
	}
	if baseline.LarkText == "" {
		t.Fatal("baseline LarkText should be populated for a trigger request")
	}
	// LarkText carries each message's own raw request, so assert preservation
	// against its own body rather than across the two different messages.
	if released.LarkText == "" || !strings.Contains(released.LarkText, "held then released") {
		t.Fatalf("released trigger lost its raw LarkText: %q", released.LarkText)
	}
	if !slices.Equal(released.LarkImages, []string{image}) {
		t.Fatalf("released LarkImages=%v want [%s]", released.LarkImages, image)
	}
	if released.From != "you" || released.Source != "ext:larkx" {
		t.Fatalf("released routing From=%q Source=%q", released.From, released.Source)
	}
	if released.Thread != baseline.Thread || released.Thread != "ext:"+c.ID {
		t.Fatalf("released thread=%q want %q", released.Thread, baseline.Thread)
	}
	// The in-memory thread must link the released trigger, exactly like the baseline.
	th := sp.st.Threads[released.Thread]
	if th == nil || !slices.Contains(th.Triggers, released.ID) {
		t.Fatalf("released trigger %s not linked in thread %s", released.ID, released.Thread)
	}
	// The conversation hand-off/ask markers mirror the ordinary legacy path too.
	stored, ok := h.store.conv(c.ID)
	if !ok {
		t.Fatal("dedicated conversation not found in store")
	}
	if stored.Handed.IsZero() || stored.AskMsg != "held_msg" {
		t.Fatalf("released wake lost conversation state: handed=%v askMsg=%q", stored.Handed, stored.AskMsg)
	}
}

// TestExtWatchSelfMentionHeldWakeSurvivesRestart guards R2 P1-2: while a verdict
// is blocked, the held legacy wake is already committed to SQLite; a hub restart
// (simulated by reloading state and running startup recovery) releases it instead
// of dropping the explicit self @-mention.
func TestExtWatchSelfMentionHeldWakeSurvivesRestart(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	c := authorizeDedicatedAgentConvForTest(t, h, "oc_rb", "Restart Group")

	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-block // stay blocked until the test releases it
		return IngressSemanticResult{Verdict: watchActionIgnore}, nil
	}
	sp.mu.Unlock()

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Blocking AtMe", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_rb"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "at me", "llm_prompt": "handle", "reply_mode": "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	msgID := "self_restart"
	image := "router/larkx/img-rb.png"
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_rb", ChatName: "Restart Group", ChatKind: "group",
		ID: msgID, Sender: "u_me", SenderName: "Me", Mine: true,
		AtMe: false, Mention: true, Text: "/help do not lose me", Images: []string{image},
		At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking semantic hook was never invoked")
	}

	msgKey := convID(larkxID, "oc_rb") + ":" + msgID
	legacyKey := "ext:larkx:oc_rb:" + msgID
	sp.mu.Lock()
	held := findTriggerByKeyLocked(t, sp, legacyKey)
	takeover, takeoverPresent := sp.selfMentionTakeovers[msgKey]
	sp.mu.Unlock()
	if held == nil || held.Status != triggerStatusHeld {
		t.Fatalf("legacy wake must be persisted as held while the verdict is blocked: %+v", held)
	}
	if !takeoverPresent || takeover.triggerID != held.ID {
		t.Fatalf("takeover must reference the held trigger via full MsgKey %s: %+v", msgKey, takeover)
	}

	// Simulate a hub restart: reload durable state from the same database. The
	// in-memory coordination map is gone, but the held trigger row must survive.
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	var reloadedHeld *Trigger
	for _, tr := range reloaded.Triggers {
		if tr.Key == legacyKey {
			reloadedHeld = tr
		}
	}
	if reloadedHeld == nil {
		t.Fatal("held legacy wake did not survive a state reload")
	}
	if reloadedHeld.Status != triggerStatusHeld {
		t.Fatalf("reloaded trigger status=%q want held", reloadedHeld.Status)
	}

	// Startup recovery releases every leftover held wake with its full fields.
	sp2 := &Super{db: sp.db, st: reloaded, subs: map[chan struct{}]bool{}}
	sp2.recoverHeldSelfMentionTriggers()
	var recovered *Trigger
	for _, tr := range reloaded.Triggers {
		if tr.Key == legacyKey {
			recovered = tr
		}
	}
	if recovered == nil || recovered.Status != "queued" {
		t.Fatalf("startup recovery must release the held wake to queued: %+v", recovered)
	}
	if !recovered.WaitForConvWorker || recovered.LarkRequest == nil ||
		recovered.Action != "respond" || !slices.Equal(recovered.LarkImages, []string{image}) ||
		recovered.Thread != "ext:"+c.ID {
		t.Fatalf("recovered wake lost legacy delivery fields: %+v", recovered)
	}

	// Unblock the original verdicts. Their resolve updates the same trigger row
	// (already queued) rather than creating a second wake, and the coordination map
	// is still cleaned up.
	close(block)
	sp.semanticWg.Wait()
	sp.mu.Lock()
	final := findTriggerByKeyLocked(t, sp, legacyKey)
	_, stillPending := sp.selfMentionTakeovers[msgKey]
	sp.mu.Unlock()
	if final == nil || final.Status != "queued" {
		t.Fatalf("original hub must settle its held wake to queued, no duplicate: %+v", final)
	}
	if stillPending {
		t.Fatal("takeover coordination must be cleaned up after the verdicts land")
	}
}

func TestExtWatchSelfMentionOffLeavesPrivateChatAndOtherRulesUntouched(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")

	// A DM-scoped rule without the @me gate: private chats never depended on it.
	dmConv := InboxConv{
		ID: convID(larkxID, "oc_dm"), Ext: larkxID, Chat: "oc_dm",
		Name: "Alice", Kind: "dm", On: true, Anyone: true,
	}
	tx, err := h.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := putInboxConv(tx, &dmConv); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	h.store.mu.Lock()
	h.store.convs[dmConv.ID] = &dmConv
	h.store.mu.Unlock()

	var calls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake}, nil
	}
	sp.mu.Unlock()

	dmRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "DM Rule", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"dm"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "dm", "llm_prompt": "handle", "reply_mode": "approval",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_dm", ChatName: "Alice", ChatKind: "dm",
		ID: "dm1", Sender: "u_a", SenderName: "Alice", Mine: false,
		Text: "hello", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Own DM message with the switch off: self messages still skip rules without include_self.
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_dm", ChatName: "Alice", ChatKind: "dm",
		ID: "dm2", Sender: "u_me", SenderName: "Me", Mine: true,
		Text: "note to self", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("dm rule calls=%d, want 1 (other people's DM only)", calls.Load())
	}
	perRule, _, err := sp.watchStatsByWindow([]string{dmRule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if perRule[dmRule.ID].Matched != 1 {
		t.Fatalf("dm matched=%d, want 1", perRule[dmRule.ID].Matched)
	}
}

// TestSelfMentionHeldWakeResolveFailureStaysRecoverable proves a failed
// finalization never silently drops the wake: it stays held (invisible to the
// router) and startup recovery releases it once the database is writable again.
func TestSelfMentionHeldWakeResolveFailureStaysRecoverable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "herd.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp := &Super{db: db, st: st, dir: dir, subs: map[chan struct{}]bool{}}

	sp.mu.Lock()
	trig, _ := sp.prepareTriggerLocked("ext:larkx", "ext:larkx:oc_x", "you",
		"wake me", "ext:larkx:oc_x:m1", "", "m1")
	if trig == nil {
		sp.mu.Unlock()
		t.Fatal("prepareTriggerLocked returned nil")
	}
	trig.Status = triggerStatusHeld
	tx, err := db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeStateSeq(tx, sp.st.Seq); err != nil || writeTrigger(tx, trig) != nil {
		_ = tx.Rollback()
		sp.mu.Unlock()
		t.Fatal("seed held trigger")
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Triggers = append(sp.st.Triggers, trig)
	sp.mu.Unlock()

	// Force every subsequent write to fail: the wake must remain held, not vanish.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.resolveHeldSelfMentionLocked(trig.ID, false)
	sp.mu.Unlock()
	if trig.Status != triggerStatusHeld {
		t.Fatalf("after a write failure the wake must stay held, got %q", trig.Status)
	}

	// A restart opens a writable database; recovery releases the parked wake.
	db2, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	sp.db = db2
	sp.recoverHeldSelfMentionTriggers()
	if trig.Status != "queued" {
		t.Fatalf("startup recovery must release the held wake, got %q", trig.Status)
	}
	reloaded, err := loadState(db2)
	if err != nil {
		t.Fatal(err)
	}
	var durable *Trigger
	for _, tr := range reloaded.Triggers {
		if tr.Key == "ext:larkx:oc_x:m1" {
			durable = tr
		}
	}
	if durable == nil || durable.Status != "queued" || durable.Text != "wake me" {
		t.Fatalf("durable wake not recovered as queued with its text: %+v", durable)
	}
}
