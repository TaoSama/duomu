package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

func TestExtWatchFixedReplyValidation(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Missing Fixed Text", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match id query", "exec_mode": watchExecModeFixed, "fixed_reply": "   ",
			"reply_mode": watchReplyModeApproval,
		},
	}); err == nil || !strings.Contains(err.Error(), "固定回复") {
		t.Fatalf("expected empty fixed_reply error, got %v", err)
	}

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Invalid Exec Mode", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match", "exec_mode": "script", "reply_mode": watchReplyModeApproval,
		},
	}); err == nil {
		t.Fatal("expected invalid exec_mode to be rejected")
	}

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Fixed Reply Valid", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match id query", "exec_mode": watchExecModeFixed,
			"fixed_reply": "DeviceId: 100001, Uid: 200002", "reply_mode": watchReplyModeAuto,
		},
	})
	if err != nil {
		t.Fatalf("valid fixed reply rule rejected: %v", err)
	}
	cfg := parseWatchSemanticConfig(rule.Semantic)
	if !cfg.isFixedReply() || cfg.FixedReply != "DeviceId: 100001, Uid: 200002" {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}

	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "match id query", "exec_mode": watchExecModeFixed,
			"fixed_reply": "", "reply_mode": watchReplyModeAuto,
		},
	}); err == nil {
		t.Fatal("expected updateWatch with empty fixed_reply to fail")
	}
}

func TestExtWatchFixedReplyAutoZeroLLMAndFooterToggle(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	fakeM := h.cat["fake"]

	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		switch ev.Text {
		case "noise":
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "not an id query", LatencyMs: 12}, nil
		case "classify error":
			return IngressSemanticResult{LatencyMs: 18}, errors.New("small model timeout")
		default:
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "asks for id", LatencyMs: 32}, nil
		}
	})

	ruleNoFooter, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Fixed Auto Plain", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}, Senders: []string{"u_alice"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "ID: 100001",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ruleWithFooter, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Fixed Auto Footer", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}, Senders: []string{"u_bob"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "ID: 200002",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "dm_fixed", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "msg_fx_1", Sender: "u_alice", SenderName: "Alice", Text: "what is your id?", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "dm_fixed", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "msg_fx_2", Sender: "u_bob", SenderName: "Bob", Text: "what is your id with footer?", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	sp.mu.Lock()
	trigCount := len(sp.st.Triggers)
	sp.mu.Unlock()
	if trigCount != 0 {
		t.Fatalf("fixed reply must invoke 0 LLM triggers, got %d", trigCount)
	}

	var outs []*OutboxItem
	var stats map[string]WatchStats
	var total WatchStats
	waitFor(t, "two fixed auto replies and their delivery ledger", func() bool {
		outs = h.store.outs("conv = ?", "fake:dm_fixed")
		if len(outs) != 2 {
			return false
		}
		for _, o := range outs {
			if o.State != extproto.DeliverySent {
				return false
			}
		}
		stats, total, err = sp.watchStatsByWindow([]string{ruleNoFooter.ID, ruleWithFooter.ID}, "all")
		return err == nil && total.AutoReplied == 2
	})
	byRule := map[string]*OutboxItem{}
	for _, o := range outs {
		byRule[o.WatchRuleID] = o
	}
	plainOut := byRule[ruleNoFooter.ID]
	footerOut := byRule[ruleWithFooter.ID]
	if plainOut == nil || plainOut.State != extproto.DeliverySent || plainOut.Text != "ID: 100001" || plainOut.Footer != "" || plainOut.ReplyTo != "msg_fx_1" {
		t.Fatalf("unexpected plain fixed reply outbox: %+v", plainOut)
	}
	if footerOut == nil || footerOut.State != extproto.DeliverySent || footerOut.Footer == "" || !strings.Contains(footerOut.Text, "ID: 200002") || !strings.Contains(footerOut.Footer, "固定回复") {
		t.Fatalf("unexpected footer fixed reply outbox: %+v", footerOut)
	}
	if stats[ruleNoFooter.ID].AutoReplied != 1 || stats[ruleWithFooter.ID].AutoReplied != 1 || total.Matched != 2 {
		t.Fatalf("unexpected stats: perRule=%+v total=%+v", stats, total)
	}
	hits, err := sp.listWatchHits(ruleNoFooter.ID, "hit", "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyKindAuto || hits[0].TriggerID != "" {
		t.Fatalf("unexpected hit ledger: %+v err=%v", hits, err)
	}

	for _, tc := range []struct{ id, text string }{{"msg_fx_noise", "noise"}, {"msg_fx_error", "classify error"}} {
		if _, _, err := h.fileIncoming(fakeM, incomingMsg{
			Chat: "dm_fixed", ChatName: "Alice", ChatKind: watchScopeDM,
			ID: tc.id, Sender: "u_alice", SenderName: "Alice", Text: tc.text, At: time.Now(), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	sp.semanticWg.Wait()
	if got := len(h.store.outs("conv = ?", "fake:dm_fixed")); got != 2 {
		t.Fatalf("miss/error must not add fixed replies, got %d", got)
	}
	sp.mu.Lock()
	triggerCount := len(sp.st.Triggers)
	entryCount := len(sp.st.Entries)
	sp.mu.Unlock()
	if triggerCount != 0 || entryCount != 0 {
		t.Fatalf("miss/error must not create triggers or drafts: triggers=%d entries=%d", triggerCount, entryCount)
	}
	for _, verdict := range []string{watchVerdictSkip, watchVerdictError} {
		records, err := sp.listWatchHits(ruleNoFooter.ID, verdict, "all", 10)
		if err != nil || len(records) != 1 {
			t.Fatalf("expected one %s ledger row, got %+v err=%v", verdict, records, err)
		}
	}
	_, total, err = sp.watchStatsByWindow([]string{ruleNoFooter.ID, ruleWithFooter.ID}, "all")
	if err != nil || total.Consumed != 3 || total.Matched != 2 || total.AutoReplied != 2 {
		t.Fatalf("unexpected stats after miss/error: total=%+v err=%v", total, err)
	}
}

func TestExtWatchFixedReplyApprovalDraftAndNoWritesDowngrade(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = true })
	fakeM := h.cat["fake"]
	larkM := fakeManifest(larkxID, "archive")

	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "asks for device id", LatencyMs: 25}, nil
	})

	// 1. Unauthorized larkx DM in approval mode -> creates draft entry in chat:main, 0 triggers, 0 sends.
	larkRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "DM Fixed Draft", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask device id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "DeviceId: 100001",
			"reply_mode": watchReplyModeApproval, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "peer_dm", ChatName: "Peer", ChatKind: watchScopeDM,
		ID: "m_lark_1", Sender: "u_peer", SenderName: "Peer", Text: "发下你的 deviceid", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	sp.mu.Lock()
	var draftEntry *Entry
	for _, e := range sp.st.Entries {
		if e.Ref == larkRule.ID && e.InboxReminder != nil {
			draftEntry = e
		}
	}
	trigCount := len(sp.st.Triggers)
	sp.mu.Unlock()
	if trigCount != 0 {
		t.Fatalf("approval fixed draft must not create triggers, got %d", trigCount)
	}
	if draftEntry == nil || draftEntry.Role != "collie" || draftEntry.Thread != mainThread {
		t.Fatalf("missing collie draft entry: %+v", draftEntry)
	}
	rem := draftEntry.InboxReminder
	if rem.Href != "#/inbox/larkx/peer_dm" || rem.Draft != "DeviceId: 100001" || rem.WatchRuleID != larkRule.ID || rem.WatchMsgKey != "larkx:peer_dm:m_lark_1" || !rem.WatchNoAIFooter || !rem.DirectSend {
		t.Fatalf("unexpected draft reminder: %+v", rem)
	}
	if outs := h.store.outs("conv = ?", "larkx:peer_dm"); len(outs) != 0 {
		t.Fatalf("approval mode must not auto-send: %+v", outs)
	}

	draftRec := httptest.NewRecorder()
	sp.s.inboxReminderDraft(draftRec, httptest.NewRequest(http.MethodGet, "/api/inbox/reminder?id="+draftEntry.ID, nil))
	var fetched inboxReminder
	if draftRec.Code != http.StatusOK || json.Unmarshal(draftRec.Body.Bytes(), &fetched) != nil || fetched != *rem {
		t.Fatalf("fetch reminder failed: status=%d body=%s", draftRec.Code, draftRec.Body)
	}

	// 2. Auto mode downgraded to approval draft when NoWrites == true; user confirmation via /api/inbox/reply attributes manual_replied.
	downgradeRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Auto Downgraded", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "Fixed Downgraded Text",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "dm_down", ChatName: "Bob", ChatKind: watchScopeDM,
		ID: "m_down_1", Sender: "u_bob", SenderName: "Bob", Text: "need id", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if outs := h.store.outs("conv = ?", "fake:dm_down"); len(outs) != 0 {
		t.Fatalf("NoWrites=true must not auto-send fixed reply: %+v", outs)
	}
	sp.mu.Lock()
	var downEntry *Entry
	for _, e := range sp.st.Entries {
		if e.Ref == downgradeRule.ID && e.InboxReminder != nil {
			downEntry = e
		}
	}
	trigCountAfter := len(sp.st.Triggers)
	sp.mu.Unlock()
	if trigCountAfter != 0 || downEntry == nil || downEntry.InboxReminder.Draft != "Fixed Downgraded Text" {
		t.Fatalf("expected downgraded draft entry with 0 triggers: triggers=%d entry=%+v", trigCountAfter, downEntry)
	}

	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	sp.s.web = web.FS
	sp.s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	sp.s.extRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/inbox/reply", strings.NewReader(`{"id":"fake:dm_down","text":"Fixed Downgraded Text","reminder_entry_id":"`+downEntry.ID+`"}`))
	req.Header.Set("Authorization", "Bearer master")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm draft status=%d body=%s", rec.Code, rec.Body)
	}
	stats, _, err := sp.watchStatsByWindow([]string{downgradeRule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if stats[downgradeRule.ID].ManualReplied != 1 || stats[downgradeRule.ID].AutoReplied != 0 {
		t.Fatalf("expected manual_replied=1 after draft confirmation, got %+v", stats[downgradeRule.ID])
	}

	h.configure("fake", func(x *ExtSetting) { x.NoWrites = true })
	if _, err := h.prepareFixedWatchReply(*downgradeRule, IngressEvent{ConvID: "fake:dm_down"}, parseWatchSemanticConfig(downgradeRule.Semantic)); !errors.Is(err, errFixedReplyNeedsApproval) {
		t.Fatalf("NoWrites must request the approval-draft fallback, got %v", err)
	}
}

func TestExtWatchFixedReplySecurityBoundaries(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest(larkxID, "archive")
	putTestManifest(h, larkM)
	authorizeLarkGroupForTest(t, h, "oc_sec_group", "Sec Group")
	h.configure(larkxID, func(x *ExtSetting) { x.NoWrites = false })

	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 15}, nil
	})

	// 1. Credential leak check blocks auto-sending a fixed reply containing a token.
	credRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Cred Block Rule", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_sec_group"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask key",
			"exec_mode": watchExecModeFixed, "fixed_reply": "key: sk-1234567890abcdefghijklmnopqrstuvwxyz123456",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_sec_group", ChatName: "Sec Group", ChatKind: chatGroup,
		ID: "m_cred_1", Sender: "u_ext", SenderName: "Eve", Text: "send key", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	if outs := h.store.outs("conv = ?", "larkx:oc_sec_group"); len(outs) != 0 {
		t.Fatalf("credential-bearing fixed reply must not be queued: %+v", outs)
	}
	stats, _, err := sp.watchStatsByWindow([]string{credRule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if stats[credRule.ID].AutoReplied != 0 {
		t.Fatalf("blocked credential reply must not increment auto_replied: %+v", stats[credRule.ID])
	}
	errorHits, err := sp.listWatchHits(credRule.ID, watchVerdictError, "all", 10)
	if err != nil || len(errorHits) != 1 || !strings.Contains(errorHits[0].Summary, "固定回复发送失败") {
		t.Fatalf("credential block must be visible in the error ledger: %+v err=%v", errorHits, err)
	}
	sp.mu.Lock()
	credentialNotice := false
	for _, entry := range sp.st.Entries {
		if entry.Role == "event" && entry.Tone == "error" && strings.Contains(entry.Text, "已拦截发往飞书会话") {
			credentialNotice = true
		}
	}
	sp.mu.Unlock()
	if !credentialNotice {
		t.Fatal("credential block must keep the existing visible error event")
	}

	// 2. Turning off the per-conversation /ai switch does not revoke a queued
	// fixed auto-reply: message rules authorize through their own configuration.
	_, _, err = sp.updateWatch(credRule.ID, watchUpdateSpec{
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "Safe public info",
			"reply_mode": watchReplyModeAuto, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_sec_group", ChatName: "Sec Group", ChatKind: chatGroup,
		ID: "m_revoke_1", Sender: "u_ext", SenderName: "Eve", Text: "send info", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	outs := h.store.outs("conv = ?", "larkx:oc_sec_group")
	if len(outs) != 1 || outs[0].State != outPending {
		t.Fatalf("expected 1 pending outbox item while offline, got %+v", outs)
	}
	allowedBefore, err := h.larkxReplyAllowed(outs[0])
	if err != nil || !allowedBefore {
		t.Fatalf("expected allowed before switch-off, got ok=%v err=%v", allowedBefore, err)
	}

	h.store.mu.Lock()
	c := h.store.convs[convID(larkxID, "oc_sec_group")]
	prev := *c
	c.On = false
	_ = c.setLarkAccess(prev, nil)
	h.store.mu.Unlock()

	allowedAfter, err := h.larkxReplyAllowed(outs[0])
	if err != nil || !allowedAfter {
		t.Fatalf("closed /ai switch must not revoke queued fixed auto-reply, got ok=%v err=%v", allowedAfter, err)
	}

	r := startExt(t, h, larkxID)

	h.configure(larkxID, func(x *ExtSetting) { x.NoWrites = true })
	noWrites := &OutboxItem{
		Ref: "fixed-no-writes-retry", Conv: outs[0].Conv, State: outPending, At: time.Now(),
		WatchRuleID: credRule.ID, WatchMsgKey: "larkx:oc_sec_group:m_no_writes", WatchReplyKind: watchReplyKindAuto,
		WatchLarkRequest: outs[0].WatchLarkRequest,
	}
	if err := h.store.putOut(noWrites); err != nil {
		t.Fatal(err)
	}
	if !h.trySend(r, noWrites) {
		t.Fatal("NoWrites must produce a terminal failed send, not a retry")
	}
	blocked := h.store.out(noWrites.Ref)
	if blocked == nil || blocked.State != extproto.DeliveryFailed || !strings.Contains(blocked.Reason, "允许写入已关闭") {
		t.Fatalf("NoWrites retry must persist delivery failure: %+v", blocked)
	}
}

func TestExtWatchSemanticVerdictDroppedWhenPolicyChangedDuringEvaluation(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })

	sp.SetIngressSemanticHook(func(_ context.Context, rule ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		// The rule is switched from approval to auto send while it is being judged.
		sp.mu.Lock()
		_, cur := sp.watchByIDLocked(rule.ID)
		next := map[string]any{}
		for k, v := range cur.Semantic {
			next[k] = v
		}
		next["reply_mode"] = watchReplyModeAuto
		cur.Semantic = next
		sp.mu.Unlock()
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "asks for id"}, nil
	})
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Fixed Approval", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1", "filter_prompt": "ask id",
			"exec_mode": watchExecModeFixed, "fixed_reply": "ID: 100001",
			"reply_mode": watchReplyModeApproval,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(h.cat["fake"], incomingMsg{
		Chat: "dm_fixed", ChatName: "Alice", ChatKind: watchScopeDM,
		ID: "msg_policy_1", Sender: "u_alice", SenderName: "Alice", Text: "what is your id?", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	sp.mu.Lock()
	entries := len(sp.st.Entries)
	sp.mu.Unlock()
	if outs := h.store.outs("conv = ?", "fake:dm_fixed"); len(outs) != 0 || entries != 0 {
		t.Fatalf("stale verdict ran under the new policy: outbox=%d entries=%d", len(outs), entries)
	}
}
