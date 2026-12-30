package duomu

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

var clockTime = regexp.MustCompile(`\b\d{2}:\d{2}\b`)

// The owner writes in a chat and a rule or timer, not a request to the
// assistant, hands that message on. The assistant then has none of the owner's
// freedom to send or merge, and has to be told: its brief leaves both to the
// rules in each delivery.
func TestRuleDeliveryOfOwnerMessageForbidsSendingAndMerging(t *testing.T) {
	check := func(t *testing.T, sp *Super, w *Worker) string {
		t.Helper()
		sp.semanticWg.Wait()
		sp.mu.Lock()
		triggers := sp.st.Triggers
		sp.mu.Unlock()
		if len(triggers) != 1 {
			t.Fatalf("got %d triggers, want 1", len(triggers))
		}
		trigger := triggers[0]
		d, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{trigger})
		if !ok || d.mode != larkOwner {
			t.Fatalf("delivery ok=%v mode=%q status=%q", ok, d.mode, trigger.Status)
		}
		prompt := sp.deliveryPrompt(w.Name, "duomu", triggers, d, false, 0)
		if got := strings.Count(prompt, fmt.Sprintf(larkNoActionRules, "duomu")); got != 1 {
			t.Errorf("the rules on sending and merging appear %d times, want once:\n%s", got, prompt)
		}
		// The result of a draft the assistant asks for along the way counts as passed on too.
		draft := &Trigger{ID: "t-draft", Source: inboxDraftResultSource, Thread: w.Thread, Status: "queued", At: trigger.At,
			DraftRequest: &draftRequestAnchor{ID: trigger.ID, Source: trigger.effectiveExtSource()}}
		sp.mu.Lock()
		sp.finishDeliveryLocked(w.Name, []*Trigger{trigger}, false, "")
		w.ConvTrigger = "" // the assistant's first turn is over
		sp.st.Triggers = append(sp.st.Triggers, draft)
		sp.mu.Unlock()
		draftDelivery, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{draft})
		if !ok || draftDelivery.mode != larkOwner {
			t.Fatalf("draft result delivery ok=%v mode=%q status=%q", ok, draftDelivery.mode, draft.Status)
		}
		// The main assistant gets the same opening when it handles the message.
		for _, prompt := range []string{
			prompt,
			sp.deliveryPrompt(routerName, "duomu", triggers, d, false, 0),
			sp.deliveryPrompt(w.Name, "duomu", []*Trigger{draft}, draftDelivery, false, 0),
		} {
			if strings.Count(prompt, larkPassedOnRules) != 1 || strings.Contains(prompt, "The owner made this request") {
				t.Errorf("a passed-on message must not read as the owner's request:\n%s", prompt)
			}
		}
		return prompt
	}
	semanticRule := func(t *testing.T, sp *Super, h *extHost, w *Worker, channel, chat, mode string) {
		t.Helper()
		provider := addTestSmallModelProvider(t, h)
		sp.SetIngressSemanticHook(func(context.Context, ExtWatchRule, IngressEvent) (IngressSemanticResult, error) {
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched"}, nil
		})
		if _, _, err := sp.addWatch(watchCreateSpec{Kind: watchKindRule, Name: "r", Enabled: boolPtr(true), Action: watchActionSemantic, IncludeSelf: channel == larkxID,
			Filter: WatchFilter{Channel: channel, Scopes: []string{watchScopeGroup}, Chats: []string{chat}}, Target: w.Name, TargetThread: w.Thread,
			Semantic: map[string]any{"provider_id": provider, "model": "m1", "filter_prompt": "x", "llm_prompt": "handle it", "reply_mode": mode}}); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name   string
		golden string // the whole delivery, when set
		setUp  func(*testing.T, *botTestFixture, *Worker)
	}{
		{"wake rule", "lark-passed-on-rule", func(t *testing.T, f *botTestFixture, w *Worker) {
			if _, _, err := f.sp.addWatch(watchCreateSpec{Name: "r", Filter: WatchFilter{Thread: w.Thread}, Action: watchActionWake, Target: w.Name, TargetThread: w.Thread}); err != nil {
				t.Fatal(err)
			}
		}},
		{"timer woken early", "lark-passed-on-timer", func(t *testing.T, f *botTestFixture, w *Worker) {
			filter, re, err := normalizeWatchFilter(WatchFilter{Thread: w.Thread})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.sp.addTimerDurable("in 1h", w.Thread, w.Name, "wait", "hub", "", time.Now().Add(time.Hour), &filter, re); err != nil {
				t.Fatal(err)
			}
		}},
		{"reply rule needing approval", "", func(t *testing.T, f *botTestFixture, w *Worker) {
			semanticRule(t, f.sp, f.h, w, larkBotID, botGroup, watchReplyModeApproval)
		}},
		{"automatic reply rule", "", func(t *testing.T, f *botTestFixture, w *Worker) {
			semanticRule(t, f.sp, f.h, w, larkBotID, botGroup, watchReplyModeAuto)
		}},
	} {
		t.Run("bot "+tc.name, func(t *testing.T) {
			f := newBotTestFixture(t)
			f.openGroup(t)
			id := convID(larkBotID, botGroup)
			w := &Worker{Name: "bot-w", Machine: f.run.set.Machine, Thread: extThreadPrefix + id, Conv: id, PaneID: "pane@" + f.run.set.Machine, Cwd: "/work/group"}
			f.sp.mu.Lock()
			f.sp.st.Workers[w.Name] = w
			f.sp.mu.Unlock()
			tc.setUp(t, f, w)
			botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "om_1", Sender: botOwner, SenderName: "Owner", Text: "status: tell the product group"})
			prompt := check(t, f.sp, w)
			if tc.golden != "" {
				checkPromptGolden(t, tc.golden, clockTime.ReplaceAllString(prompt, "HH:MM"))
			}
		})
	}

	t.Run("account automatic reply rule", func(t *testing.T) {
		_, sp, h := newWatchTestServer(t)
		w := &Worker{Name: "lark-w", Thread: "ext:larkx:oc_mine", Conv: "larkx:oc_mine", PaneID: "p1", OwnerSession: true}
		sp.mu.Lock()
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()
		semanticRule(t, sp, h, w, larkxID, "oc_mine", watchReplyModeAuto)
		if _, _, err := h.fileIncoming(watchTestManifest(larkxID), incomingMsg{Chat: "oc_mine", ChatName: "项目群", ChatKind: chatGroup, ID: "m1", Sender: "u1", SenderName: "Owner", Mine: true, Text: "status", At: time.Now(), Live: true}); err != nil {
			t.Fatal(err)
		}
		check(t, sp, w)
	})
}

// Asked directly, the owner's assistant keeps the owner's own rules.
func TestDirectOwnerRequestIsNotForbiddenToSend(t *testing.T) {
	for source, thread := range map[string]string{larkSource: "ext:larkx:c", larkBotSource: "ext:lark-bot:c"} {
		for _, wait := range []bool{true, false} {
			var b strings.Builder
			larkDelivery{toAssistant: true, actor: larkOwner, mode: larkOwner}.writePrompt(&b,
				&Trigger{ID: "t1", Source: source, Thread: thread, WaitForConvWorker: wait}, "w", "duomu")
			if strings.Contains(b.String(), "Do not send messages yourself") || strings.Contains(b.String(), "Do not merge to main or release on your own") || strings.Contains(b.String(), larkPassedOnRules) {
				t.Errorf("%s wait=%v: a direct request got the rules for passed-on messages:\n%s", source, wait, b.String())
			}
		}
	}
}
