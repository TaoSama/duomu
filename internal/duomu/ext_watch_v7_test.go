package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

func boolPtr(v bool) *bool { return &v }

func enableSmallModelForTest(t *testing.T, h *extHost) {
	t.Helper()
	h.mu.Lock()
	if h.cat[featureSmallModel] == nil {
		m := &ExtManifest{ManifestVersion: 1, ID: featureSmallModel, Name: "小模型接入", Version: "1.0.0"}
		m.Runtime.Feature = featureSmallModel
		h.cat[featureSmallModel] = m
	}
	h.mu.Unlock()
	if _, err := h.configure(featureSmallModel, func(x *ExtSetting) { x.Enabled = true }); err != nil {
		t.Fatalf("enable small-model: %v", err)
	}
}

func addTestSmallModelProvider(t *testing.T, h *extHost) string {
	t.Helper()
	enableSmallModelForTest(t, h)
	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "Test SM",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      "https://api.example.invalid/v1",
		Models:       []string{"gpt-luna-mini", "m1"},
		DefaultModel: "gpt-luna-mini",
		APIKey:       "sk-test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func authorizeLarkGroupForTest(t *testing.T, h *extHost, chat, name string) {
	t.Helper()
	c := InboxConv{
		ID:     convID(larkxID, chat),
		Ext:    larkxID,
		Chat:   chat,
		Name:   name,
		Kind:   chatGroup,
		On:     true,
		Anyone: true,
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
}

func TestExtWatchSemanticHitSkipAndTimeoutFailClosed(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_duty", "Duty Group")

	var calls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		switch {
		case strings.Contains(ev.Text, "urgent"):
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "contains urgent", LatencyMs: 120}, nil
		case strings.Contains(ev.Text, "boom"):
			return IngressSemanticResult{LatencyMs: 300}, errors.New("small model timeout")
		default:
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "noise chat", LatencyMs: 80}, nil
		}
	}
	sp.mu.Unlock()

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Duty Filter", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_duty"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "only urgent", "llm_prompt": "read guide.md and draft reply", "reply_mode": "approval",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	inConv := func(chat, msgID, text string) {
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: chat, ChatName: "Duty Group", ChatKind: "group",
			ID: msgID, Sender: "u_other", SenderName: "Bob", Text: text, At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("fileIncoming %s: %v", msgID, err)
		}
	}

	inConv("oc_duty", "m_noise", "good morning everyone")
	inConv("oc_duty", "m_hit", "urgent alert: replica lag 3s")
	inConv("oc_duty", "m_err", "boom timeout case")
	sp.semanticWg.Wait()

	if calls.Load() != 3 {
		t.Fatalf("semantic calls=%d, want 3", calls.Load())
	}
	perRule, total, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	st := perRule[rule.ID]
	if st.Consumed != 2 || st.Matched != 1 || st.AutoReplied != 0 || st.ManualReplied != 0 || total.SavedPct != 50 {
		t.Fatalf("unexpected stats: rule=%+v total=%+v", st, total)
	}

	sp.mu.Lock()
	var watchTriggers []*Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == watchSource && tr.WatchRuleID == rule.ID {
			watchTriggers = append(watchTriggers, tr)
		}
	}
	sp.mu.Unlock()
	if len(watchTriggers) != 1 || watchTriggers[0].WatchMsgKey != "larkx:oc_duty:m_hit" {
		t.Fatalf("unexpected watch triggers: %+v", watchTriggers)
	}
	if !strings.Contains(watchTriggers[0].Text, "read guide.md and draft reply") {
		t.Fatalf("trigger text missing LLM prompt: %s", watchTriggers[0].Text)
	}

	allHits, err := sp.listWatchHits(rule.ID, "all", "all", 20)
	if err != nil || len(allHits) != 3 {
		t.Fatalf("allHits len=%d err=%v", len(allHits), err)
	}
	hitOnly, err := sp.listWatchHits(rule.ID, "hit", "all", 20)
	if err != nil || len(hitOnly) != 1 || hitOnly[0].MsgKey != "larkx:oc_duty:m_hit" {
		t.Fatalf("hitOnly unexpected: %+v err=%v", hitOnly, err)
	}
}

func TestExtWatchScopeIsolationAndIdempotency(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_selected", "Selected Group")
	authorizeLarkGroupForTest(t, h, "oc_unselected", "Other Group")

	var calls atomic.Int32
	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "ok", LatencyMs: 50}, nil
	}
	sp.mu.Unlock()

	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Scoped Rule", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_selected"}, AtMe: true},
		Semantic: map[string]any{
			"provider_id": pid, "model": "gpt-luna-mini",
			"filter_prompt": "check", "llm_prompt": "handle", "reply_mode": "approval",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, _, _ = h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_unselected", ChatName: "Other Group", ChatKind: "group",
		ID: "m1", Sender: "u1", SenderName: "A", Text: "hello", AtMe: true, At: time.Now(), Live: true,
	})
	_, _, _ = h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_selected", ChatName: "Selected Group", ChatKind: "group",
		ID: "m2", Sender: "u1", SenderName: "A", Text: "no mention", AtMe: false, At: time.Now(), Live: true,
	})
	_, _, _ = h.fileIncoming(larkM, incomingMsg{
		Chat: "oc_selected", ChatName: "Selected Group", ChatKind: "group",
		ID: "m3", Sender: "self", SenderName: "Me", Mine: true, Text: "my own msg", At: time.Now(), Live: true,
	})
	msg := incomingMsg{
		Chat: "oc_selected", ChatName: "Selected Group", ChatKind: "group",
		ID: "m4", Sender: "u2", SenderName: "Carol", Text: "@me please check", AtMe: true, At: time.Now(), Live: true,
	}
	_, _, _ = h.fileIncoming(larkM, msg)
	_, _, _ = h.fileIncoming(larkM, msg)
	sp.semanticWg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("semantic calls=%d, want 1", calls.Load())
	}
	perRule, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil || perRule[rule.ID].Consumed != 1 || perRule[rule.ID].Matched != 1 {
		t.Fatalf("unexpected stats after dedup: %+v err=%v", perRule[rule.ID], err)
	}
}

func TestExtWatchReplyAttributionAndSafetyBoundaries(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	fakeM := h.cat["fake"]

	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		if (ev.MsgID == "msg_1" && rule.Name != "Auto Rule") ||
			(ev.MsgID == "msg_1_appr" && rule.Name != "Approval Rule") {
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "other rule"}, nil
		}
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 45}, nil
	}
	sp.mu.Unlock()

	autoRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Auto Rule", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "fake", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "auto reply", "reply_mode": "auto"},
	})
	if err != nil {
		t.Fatal(err)
	}
	approvalRule, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Approval Rule", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "fake", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "draft reply", "reply_mode": "approval"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !parseWatchSemanticConfig(autoRule.Semantic).includeAIFooter() {
		t.Fatalf("expected include_ai_footer default true")
	}

	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "c_dm", ChatName: "Alice", ChatKind: "dm",
		ID: "msg_1", Sender: "u_alice", SenderName: "Alice", Text: "can you check?", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "c_dm", ChatName: "Alice", ChatKind: "dm",
		ID: "msg_1_appr", Sender: "u_alice", SenderName: "Alice", Text: "can you draft?", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()

	var autoTrig, apprTrig *Trigger
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == autoRule.ID {
			autoTrig = tr
		}
		if tr.WatchRuleID == approvalRule.ID {
			apprTrig = tr
		}
	}
	sp.mu.Unlock()
	if autoTrig == nil || apprTrig == nil {
		t.Fatalf("expected both triggers, got auto=%v appr=%v", autoTrig, apprTrig)
	}
	if _, err := h.sendOut("ext:fake:c_dm", "trying to bypass", extproto.KindAnswer, runInfo{}, apprTrig.ID); err == nil {
		t.Fatalf("expected approval-mode rule to reject direct sendOut")
	}
	sent, err := h.sendOut("ext:fake:c_dm", "auto reply text", extproto.KindAnswer, runInfo{}, autoTrig.ID)
	if err != nil {
		t.Fatalf("auto sendOut failed: %v", err)
	}
	if sent.WatchRuleID != autoRule.ID || sent.WatchReplyKind != "auto" || sent.Footer == "" || !strings.Contains(sent.Text, "AI") {
		t.Fatalf("unexpected auto sendOut: %+v", sent)
	}
	_, _ = sp.recordWatchReplySent(autoRule.ID, autoTrig.WatchMsgKey, "auto")

	h.configure("fake", func(x *ExtSetting) { x.NoWrites = true })
	if _, err := h.sendOut("ext:fake:c_dm", "blocked when no_writes", extproto.KindAnswer, runInfo{}, autoTrig.ID); err == nil {
		t.Fatalf("expected NoWrites=true to reject auto sendOut")
	}
	if _, _, err := h.fileIncoming(fakeM, incomingMsg{
		Chat: "c_dm", ChatName: "Alice", ChatKind: "dm",
		ID: "msg_2", Sender: "u_alice", SenderName: "Alice", Text: "second question", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	sp.mu.Lock()
	var downgradedMode string
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == autoRule.ID && tr.WatchMsgKey == "fake:c_dm:msg_2" {
			downgradedMode = tr.WatchReplyMode
		}
	}
	sp.mu.Unlock()
	if downgradedMode != "approval" {
		t.Fatalf("expected downgrade to approval, got %q", downgradedMode)
	}

	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: "e_rem_1", Role: "collie", Thread: mainThread, Text: "Draft ready", At: time.Now(),
		InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_dm", Draft: "Human-approved draft text", WatchRuleID: approvalRule.ID, WatchMsgKey: apprTrig.WatchMsgKey},
	})
	sp.mu.Unlock()
	sp.s.web = web.FS
	sp.s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	sp.s.extRoutes(mux)

	replyReq := httptest.NewRequest(http.MethodPost, "/api/inbox/reply", strings.NewReader(`{"id":"fake:c_dm","text":"Approved reply","reminder_entry_id":"e_rem_1"}`))
	replyReq.Header.Set("Authorization", "Bearer master")
	replyRec := httptest.NewRecorder()
	mux.ServeHTTP(replyRec, replyReq)
	if replyRec.Code != http.StatusOK {
		t.Fatalf("inbox reply status=%d body=%s", replyRec.Code, replyRec.Body.String())
	}

	perRule, total, err := sp.watchStatsByWindow([]string{autoRule.ID, approvalRule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if perRule[autoRule.ID].AutoReplied != 1 || perRule[approvalRule.ID].ManualReplied != 1 || total.AutoReplied != 1 || total.ManualReplied != 1 {
		t.Fatalf("unexpected reply stats: perRule=%+v total=%+v", perRule, total)
	}
}

func TestExtWatchIncludeAIFooterSwitchAutoAndApproval(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	fakeM := h.cat["fake"]

	sp.mu.Lock()
	sp.semanticHook = func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		if (ev.MsgID == "msg_f1" && rule.Name != "Auto No Footer") ||
			(ev.MsgID == "msg_f2" && rule.Name != "Approval No Footer") ||
			(ev.MsgID == "msg_f3" && rule.Name != "Approval With Footer") {
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "other rule"}, nil
		}
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 30}, nil
	}
	sp.mu.Unlock()

	autoNoFooter, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Auto No Footer", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "fake", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "reply", "reply_mode": "auto", "include_ai_footer": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	apprNoFooter, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Approval No Footer", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "fake", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "draft", "reply_mode": "approval", "include_ai_footer": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	apprWithFooter, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "Approval With Footer", Enabled: boolPtr(true), Action: "semantic",
		Filter:   WatchFilter{Channel: "fake", Scopes: []string{"dm"}},
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "draft", "reply_mode": "approval", "include_ai_footer": true},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"msg_f1", "msg_f2", "msg_f3"} {
		if _, _, err := h.fileIncoming(fakeM, incomingMsg{
			Chat: "c_footer", ChatName: "Alice", ChatKind: "dm",
			ID: id, Sender: "u_alice", SenderName: "Alice", Text: "check footer behavior", At: time.Now(), Live: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	sp.semanticWg.Wait()

	var autoT, apprNoT, apprWithT *Trigger
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		switch tr.WatchRuleID {
		case autoNoFooter.ID:
			autoT = tr
		case apprNoFooter.ID:
			apprNoT = tr
		case apprWithFooter.ID:
			apprWithT = tr
		}
	}
	sp.mu.Unlock()
	if autoT == nil || apprNoT == nil || apprWithT == nil || !autoT.WatchNoAIFooter || !apprNoT.WatchNoAIFooter || apprWithT.WatchNoAIFooter {
		t.Fatalf("unexpected triggers/flags: auto=%+v apprNo=%+v apprWith=%+v", autoT, apprNoT, apprWithT)
	}

	autoSent, err := h.sendOut("ext:fake:c_footer", "clean auto reply", extproto.KindAnswer, runInfo{}, autoT.ID)
	if err != nil || autoSent.Footer != "" || autoSent.Text != "clean auto reply" {
		t.Fatalf("auto reply should omit AI footer, got %+v err=%v", autoSent, err)
	}

	sp.s.web = web.FS
	sp.s.auths = newAuth(sp.db, "master")
	mux := http.NewServeMux()
	sp.s.extRoutes(mux)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: "e_rem_nofoot", Role: "collie", Thread: mainThread, Text: "Draft no footer", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "clean draft", WatchRuleID: apprNoFooter.ID, WatchMsgKey: apprNoT.WatchMsgKey, WatchNoAIFooter: true}},
		&Entry{ID: "e_rem_nofoot_manual", Role: "collie", Thread: mainThread, Text: "Draft no footer manual override", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "manual footer draft", WatchRuleID: apprNoFooter.ID, WatchMsgKey: "fake:c_footer:msg_f2_manual", WatchNoAIFooter: true}},
		&Entry{ID: "e_rem_withfoot", Role: "collie", Thread: mainThread, Text: "Draft with footer", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "ai draft", WatchRuleID: apprWithFooter.ID, WatchMsgKey: apprWithT.WatchMsgKey, WatchNoAIFooter: false}},
		&Entry{ID: "e_rem_withfoot_off", Role: "collie", Thread: mainThread, Text: "Draft with footer manual uncheck", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "manual no-footer draft", WatchRuleID: apprWithFooter.ID, WatchMsgKey: "fake:c_footer:msg_f3_manual", WatchNoAIFooter: false}},
	)
	sp.mu.Unlock()

	postReply := func(payload string) string {
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/reply", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer master")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("inbox reply status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Ref string `json:"ref"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Ref
	}

	// Default (omitted ai_footer) follows the rule's include_ai_footer=false.
	outNo, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"approved without footer","reminder_entry_id":"e_rem_nofoot"}`))
	if err != nil || outNo == nil || outNo.Footer != "" || outNo.Text != "approved without footer" {
		t.Fatalf("approved reply without explicit ai_footer should omit AI footer, got %+v err=%v", outNo, err)
	}
	// Explicit manual ai_footer=true overrides the rule's include_ai_footer=false when the channel supports footers.
	outManualOn, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"approved with manual footer","ai_footer":true,"reminder_entry_id":"e_rem_nofoot_manual"}`))
	if err != nil || outManualOn == nil || outManualOn.Footer == "" || !strings.Contains(outManualOn.Text, "AI") {
		t.Fatalf("explicit ai_footer=true should include AI footer even when rule defaults to false, got %+v err=%v", outManualOn, err)
	}
	// Default (omitted ai_footer) follows the rule's include_ai_footer=true.
	outWith, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"approved with footer","reminder_entry_id":"e_rem_withfoot"}`))
	if err != nil || outWith == nil || outWith.Footer == "" || !strings.Contains(outWith.Text, "AI") {
		t.Fatalf("approved reply should include AI footer, got %+v err=%v", outWith, err)
	}
	// Explicit manual ai_footer=false overrides the rule's include_ai_footer=true.
	outManualOff, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"approved with manual uncheck","ai_footer":false,"reminder_entry_id":"e_rem_withfoot_off"}`))
	if err != nil || outManualOff == nil || outManualOff.Footer != "" || outManualOff.Text != "approved with manual uncheck" {
		t.Fatalf("explicit ai_footer=false should omit AI footer, got %+v err=%v", outManualOff, err)
	}

	// R2 P1: updating a watch rule's include_ai_footer after an approval draft was created
	// must resolve identically on GET /api/inbox/reminder (UI checkbox) and POST /api/inbox/reply (send).
	getReminder := func(id string) inboxReminder {
		req := httptest.NewRequest(http.MethodGet, "/api/inbox/reminder?id="+id, nil)
		req.Header.Set("Authorization", "Bearer master")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("inbox reminder %s status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		var rem inboxReminder
		if err := json.Unmarshal(rec.Body.Bytes(), &rem); err != nil {
			t.Fatalf("decode reminder %s: %v", id, err)
		}
		return rem
	}

	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: "e_rem_flipped_on", Role: "collie", Thread: mainThread, Text: "Old draft before rule turned on", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "old clean draft", WatchRuleID: apprNoFooter.ID, WatchMsgKey: "fake:c_footer:msg_flip_on", WatchNoAIFooter: true}},
		&Entry{ID: "e_rem_flipped_on_manual_off", Role: "collie", Thread: mainThread, Text: "Old draft manual off", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "old clean draft manual off", WatchRuleID: apprNoFooter.ID, WatchMsgKey: "fake:c_footer:msg_flip_on_off", WatchNoAIFooter: true}},
		&Entry{ID: "e_rem_flipped_off", Role: "collie", Thread: mainThread, Text: "Old draft before rule turned off", At: time.Now(),
			InboxReminder: &inboxReminder{Href: "#/inbox/fake/c_footer", Draft: "old footer draft", WatchRuleID: apprWithFooter.ID, WatchMsgKey: "fake:c_footer:msg_flip_off", WatchNoAIFooter: false}},
	)
	sp.mu.Unlock()

	if _, found, err := sp.updateWatch(apprNoFooter.ID, watchUpdateSpec{
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "draft", "reply_mode": "approval", "include_ai_footer": true},
	}); err != nil || !found {
		t.Fatalf("update apprNoFooter to include_ai_footer=true: found=%v err=%v", found, err)
	}
	if _, found, err := sp.updateWatch(apprWithFooter.ID, watchUpdateSpec{
		Semantic: map[string]any{"provider_id": pid, "model": "m1", "filter_prompt": "yes", "llm_prompt": "draft", "reply_mode": "approval", "include_ai_footer": false},
	}); err != nil || !found {
		t.Fatalf("update apprWithFooter to include_ai_footer=false: found=%v err=%v", found, err)
	}

	// Rule flipped false -> true: reminder endpoint must reflect watch_no_ai_footer=false (checkbox checked),
	// matching omitted-ai_footer send which attaches the footer.
	remFlippedOn := getReminder("e_rem_flipped_on")
	if remFlippedOn.WatchNoAIFooter {
		t.Fatalf("GET /api/inbox/reminder must reflect live rule include_ai_footer=true (watch_no_ai_footer=false), got %+v", remFlippedOn)
	}
	outFlippedOn, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"old draft sent after rule enabled","reminder_entry_id":"e_rem_flipped_on"}`))
	if err != nil || outFlippedOn == nil || outFlippedOn.Footer == "" || !strings.Contains(outFlippedOn.Text, "AI") {
		t.Fatalf("omitted ai_footer after rule enabled should include AI footer, got %+v err=%v", outFlippedOn, err)
	}
	// Manual uncheck still overrides the updated live rule.
	outFlippedOnManualOff, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"old draft manually unchecked","ai_footer":false,"reminder_entry_id":"e_rem_flipped_on_manual_off"}`))
	if err != nil || outFlippedOnManualOff == nil || outFlippedOnManualOff.Footer != "" || outFlippedOnManualOff.Text != "old draft manually unchecked" {
		t.Fatalf("explicit ai_footer=false must override updated rule, got %+v err=%v", outFlippedOnManualOff, err)
	}

	// Rule flipped true -> false: reminder endpoint must reflect watch_no_ai_footer=true (checkbox unchecked),
	// matching omitted-ai_footer send which omits the footer.
	remFlippedOff := getReminder("e_rem_flipped_off")
	if !remFlippedOff.WatchNoAIFooter {
		t.Fatalf("GET /api/inbox/reminder must reflect live rule include_ai_footer=false (watch_no_ai_footer=true), got %+v", remFlippedOff)
	}
	outFlippedOff, err := h.store.readOut(postReply(`{"id":"fake:c_footer","text":"old draft sent after rule disabled","reminder_entry_id":"e_rem_flipped_off"}`))
	if err != nil || outFlippedOff == nil || outFlippedOff.Footer != "" || outFlippedOff.Text != "old draft sent after rule disabled" {
		t.Fatalf("omitted ai_footer after rule disabled should omit AI footer, got %+v err=%v", outFlippedOff, err)
	}

	// Rule deleted: both GET /api/inbox/reminder and POST /api/inbox/reply fall back consistently to the snapshot.
	if _, found, err := sp.deleteWatch(apprNoFooter.ID); err != nil || !found {
		t.Fatalf("delete apprNoFooter: found=%v err=%v", found, err)
	}
	remDeleted := getReminder("e_rem_flipped_on")
	if !remDeleted.WatchNoAIFooter {
		t.Fatalf("deleted rule must fall back to snapshot WatchNoAIFooter=true, got %+v", remDeleted)
	}
}
