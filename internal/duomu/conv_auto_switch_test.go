package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newConvRetryTestSuper(t *testing.T, s *Server) (*Super, *extHost) {
	t.Helper()
	sp, h, _ := newExtTestHubOn(t, s)
	return sp, h
}

func writeCodexRolloutFixture(t *testing.T, codexHome, session, body string) {
	t.Helper()
	p := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30-"+session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func codexUserTurnLine(triggerID, body string) string {
	msg := "[collie] 1 new event\n\n#" + triggerID + " · ext:larkx · from user · 21:00\n" + body
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]string{
				{"type": "input_text", "text": msg},
			},
		},
	})
	return string(raw) + "\n"
}

func convTestStrPtr(s string) *string { return &s }

func codexTurnCompleteLine() string {
	return `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}` + "\n"
}

func codexConvAssistantLine(text string) string {
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []map[string]string{
				{"type": "output_text", "text": text},
			},
		},
	})
	return string(raw) + "\n"
}

func codexToolCallLine(callID, name string, args any) string {
	argBytes, _ := json.Marshal(args)
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type":      "function_call",
			"call_id":   callID,
			"name":      name,
			"arguments": string(argBytes),
		},
	})
	return string(raw) + "\n"
}

func codexApplyPatchLine(callID, patch string) string {
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type":    "custom_tool_call",
			"call_id": callID,
			"name":    "apply_patch",
			"input":   patch,
		},
	})
	return string(raw) + "\n"
}

func TestConvSideEffectClassifierRulesBToD(t *testing.T) {
	cases := []struct {
		name     string
		tool     *Message
		wantLvl  convSideEffectLevel
		wantSafe bool
	}{
		{"read_file is none", &Message{Kind: "tool", Name: "Read", Input: "a.go"}, convSideEffectNone, true},
		{"grep is none", &Message{Kind: "tool", Name: "Grep", Input: "foo"}, convSideEffectNone, true},
		{"any shell command is unknown (never guess read-only)", &Message{Kind: "tool", Name: "Bash", Input: "git status && go test ./internal/duomu"}, convSideEffectUnknown, false},
		{"local edit Edit allowed", &Message{Kind: "tool", Name: "Edit", Input: "a.go"}, convSideEffectLocalEditOnly, true},
		{"local write Write allowed", &Message{Kind: "tool", Name: "Write", Input: "b.go"}, convSideEffectLocalEditOnly, true},
		{"apply_patch update allowed", &Message{Kind: "tool", Name: "apply_patch", Input: "*** Begin Patch\n*** Update File: a.go\n*** End Patch"}, convSideEffectLocalEditOnly, true},
		{"apply_patch delete blocked", &Message{Kind: "tool", Name: "apply_patch", Input: "gone.go", hasDelete: true}, convSideEffectDetected, false},
		{"delete tool blocked", &Message{Kind: "tool", Name: "delete_file", Input: "a.go"}, convSideEffectDetected, false},
		{"shell rm blocked", &Message{Kind: "tool", Name: "Bash", Input: "rm -rf /tmp/x"}, convSideEffectDetected, false},
		{"shell git reset hard blocked", &Message{Kind: "tool", Name: "Bash", Input: "git reset --hard HEAD"}, convSideEffectDetected, false},
		{"shell git push blocked", &Message{Kind: "tool", Name: "Bash", Input: "git push origin main"}, convSideEffectDetected, false},
		{"shell duomu reply blocked", &Message{Kind: "tool", Name: "Bash", Input: "duomu reply hello"}, convSideEffectDetected, false},
		{"shell duomu ext do blocked", &Message{Kind: "tool", Name: "Bash", Input: "duomu ext do larkx send_message"}, convSideEffectDetected, false},
		{"shell curl POST blocked", &Message{Kind: "tool", Name: "Bash", Input: "curl -X POST https://example.com -d '{}'"}, convSideEffectDetected, false},
		{"opaque shell python script fail-closed", &Message{Kind: "tool", Name: "Bash", Input: "python3 deploy.py"}, convSideEffectUnknown, false},
		{"opaque shell subshell fail-closed", &Message{Kind: "tool", Name: "Bash", Input: "echo $(whoami)"}, convSideEffectUnknown, false},
		{"shared doc write MCP tool blocked", &Message{Kind: "tool", Name: "mcp__feishu__update_doc", Input: "doc1"}, convSideEffectDetected, false},
		{"readonly MCP tool allowed", &Message{Kind: "tool", Name: "mcp__feishu__get_doc", Input: "doc1"}, convSideEffectNone, true},
		{"unknown MCP tool fail-closed", &Message{Kind: "tool", Name: "custom_mystery_op", Input: "{}"}, convSideEffectUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lvl, _, sum := classifyToolMessageSideEffect(tc.tool)
			if lvl != tc.wantLvl || lvl.safeToAutoSwitch() != tc.wantSafe {
				t.Fatalf("classify(%s) = (%q, safe=%v), want (%q, safe=%v)", tc.name, lvl, lvl.safeToAutoSwitch(), tc.wantLvl, tc.wantSafe)
			}
			for _, leak := range []string{"rm -rf", "python3", "deploy.py", "curl", "apply_patch", "mcp__", "delete_file", "git push", "git reset", "whoami", "custom_mystery_op"} {
				if strings.Contains(sum, leak) {
					t.Fatalf("classify(%s) leaked raw command/tool %q in step summary %q", tc.name, leak, sum)
				}
			}
		})
	}
}

func TestConvPlainLanguageCopyTemplates(t *testing.T) {
	// Side-effect unknown with step
	gotUnknown := formatConvSideEffectBlockedMessage("研发群", "larkx:oc_1", convTurnSafety{
		Level:       convSideEffectUnknown,
		ReasonCode:  "opaque_command",
		StepSummary: "执行过无法确认后果的操作",
	})
	wantUnknown := "「研发群」这一轮执行过无法确认后果的操作，不确定有没有影响到外面，所以没有自动重答；请看一眼再决定要不要换通道重试"
	if gotUnknown != wantUnknown {
		t.Fatalf("unknown step copy = %q, want %q", gotUnknown, wantUnknown)
	}
	// Missing/unreadable full log
	for _, rc := range []string{"unreadable_transcript", "unmatched_turn", "legacy_node"} {
		gotLog := formatConvSideEffectBlockedMessage("研发群", "larkx:oc_1", convTurnSafety{
			Level:      convSideEffectUnknown,
			ReasonCode: rc,
		})
		wantLog := "「研发群」没读到这一轮的完整记录，不确定有没有发过消息或删过东西，所以没有自动重答；请打开原会话看一眼"
		if gotLog != wantLog {
			t.Fatalf("missing log copy (%s) = %q, want %q", rc, gotLog, wantLog)
		}
	}
	// Detected outbound / shared doc / delete — strictly plain step
	gotDetected := formatConvSideEffectBlockedMessage("研发群", "larkx:oc_1", convTurnSafety{
		Level:       convSideEffectDetected,
		ReasonCode:  "outbound_action",
		StepSummary: "改过共享文档",
	})
	wantDetected := "「研发群」这一轮改过共享文档，没有自动重答，避免重复执行，也没有发回飞书；请看一眼再决定要不要换通道重试"
	if gotDetected != wantDetected {
		t.Fatalf("detected copy = %q, want %q", gotDetected, wantDetected)
	}
	// Answer written but not sent
	gotNotSent := formatConvAnswerNotSentMessage("研发群", "larkx:oc_1")
	wantNotSent := "「研发群」的回答已经写好，但没能发回飞书；请打开原会话查看"
	if gotNotSent != wantNotSent {
		t.Fatalf("not sent copy = %q, want %q", gotNotSent, wantNotSent)
	}
	// None of the failure templates use the old "没有回到" phrasing
	for _, msg := range []string{
		formatConvNoReplyFailure("研发群", "larkx:oc_1", []string{"备用 #1（ccf）"}),
		formatConvErrorFailure("研发群", "larkx:oc_1", nil, "HTTP 500"),
		formatConvQuotaFailure("研发群", "larkx:oc_1", nil, "429"),
		formatConvFirstTokenFailure("研发群", "larkx:oc_1", nil),
		gotDetected,
	} {
		if strings.Contains(msg, "没有回到") || !strings.Contains(msg, "没有发回飞书") {
			t.Fatalf("expected 没有发回飞书 and no 没有回到 in %q", msg)
		}
	}
}

func TestConvAutoSwitchFirstTokenTimeoutInvalidatesOldChannelZeroDuplicates(t *testing.T) {
	oldTimeout := convFirstTokenTimeout
	convFirstTokenTimeout = 50 * time.Millisecond
	t.Cleanup(func() { convFirstTokenTimeout = oldTimeout })

	s, f, pane := chatServer(t, 0, "codex")
	codexHome := t.TempDir()
	s.home = codexHome
	t.Setenv("CODEX_HOME", codexHome)

	sp, h := newConvRetryTestSuper(t, s)
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx-main"
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
		Enabled:             true,
		BaseCooldownMinutes: 15,
		Chain: []RouterFallbackTarget{
			{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1", Machine: ""},
		},
	}
	sp.mu.Unlock()

	conv, req := seedDedicatedLarkConv(t, sp, h, "oc_ft_timeout", larkOwner)
	sp.mu.Lock()
	req.Status = "delivered"
	req.ConvAttempt = 1
	w := &Worker{
		Name: "larkx-ft", Kind: "codex", Alias: convTestStrPtr("cx-main"), Thread: req.Thread, Conv: conv.ID,
		PaneID: pane, Session: "ft-sess", Status: "working",
		ConvTrigger: req.ID, ConvAttempt: 1, ConvStartedAt: time.Now().Add(-2 * time.Second),
		CreatedAt: time.Now().Add(-5 * time.Second),
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	// Transcript has user turn but zero assistant/tool output yet (first token waiting > 60s).
	writeCodexRolloutFixture(t, codexHome, "ft-sess", codexUserTurnLine(req.ID, "请帮我查一下"))

	sp.checkConvFirstTokenTimeouts(t.Context())

	sp.mu.Lock()
	if req.Status != "queued" || req.ConvChannel == nil || req.ConvChannel.SlotID != "dfb_1" {
		t.Fatalf("expected trigger queued on dfb_1, got status=%q ch=%+v", req.Status, req.ConvChannel)
	}
	if req.ConvAttempt != 2 {
		t.Fatalf("expected ConvAttempt incremented to 2, got %d", req.ConvAttempt)
	}
	if req.ConvAutoSwitchReason != convReasonFirstToken {
		t.Fatalf("expected ConvAutoSwitchReason=%q, got %q", convReasonFirstToken, req.ConvAutoSwitchReason)
	}
	if !w.BotAgentRetiring || w.ConvTrigger != "" || w.ConvAttempt != 0 {
		t.Fatalf("expected old worker invalidated/retiring, got retiring=%v trig=%q attempt=%d", w.BotAgentRetiring, w.ConvTrigger, w.ConvAttempt)
	}
	sp.mu.Unlock()

	// Now simulate the old worker waking up late and writing an answer to its transcript.
	writeCodexRolloutFixture(t, codexHome, "ft-sess",
		codexUserTurnLine(req.ID, "请帮我查一下")+codexConvAssistantLine("旧通道迟到的答案"))
	oldSnap := *w
	oldSnap.ConvTrigger = req.ID
	oldSnap.ConvAttempt = 1
	oldSnap.BotAgentRetiring = false
	sp.mu.Lock()
	if sp.isConvTurnAttemptCurrentLocked(oldSnap, w, req.ID) {
		t.Fatal("stale attempt from switched-away worker must not be considered current")
	}
	sp.mu.Unlock()
	f.panes[pane].screen = "❯"
	sp.workerSettled(t.Context(), w, false)
	if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
		t.Fatalf("late answer from old channel leaked %d message(s): %+v", len(outs), outs)
	}

	// Now simulate backup #1 answering and settling: answer is sent ONCE and a
	// single quiet gray .event line is added to chat:main.
	pane2 := f.add("w2", "b1", "larkx-ft-b1", "codex", t.TempDir())
	writeCodexRolloutFixture(t, codexHome, "b1-sess",
		codexUserTurnLine(req.ID, "请帮我查一下")+codexConvAssistantLine("备用 #1 的完整答复"))
	sp.mu.Lock()
	req.Status = "delivered"
	w2 := &Worker{
		Name: "larkx-ft-b1", Kind: "codex", Alias: convTestStrPtr("cc-b1"), Thread: req.Thread, Conv: conv.ID,
		PaneID: pane2, Session: "b1-sess", Status: "done",
		ConvTrigger: req.ID, ConvAttempt: 2, ConvStartedAt: time.Now(),
		CreatedAt: time.Now(), FollowedFallback: true, FallbackGen: 1,
	}
	sp.st.Workers[w2.Name] = w2
	sp.mu.Unlock()
	f.panes[pane2].screen = "❯"

	sp.workerSettled(t.Context(), w2, false)
	outs := h.store.outs("conv = ?", conv.ID)
	if len(outs) != 1 || !strings.Contains(outs[0].Text, "备用 #1 的完整答复") {
		t.Fatalf("expected exactly 1 backup answer sent, got %+v", outs)
	}
	sp.mu.Lock()
	var quietEvents []string
	for _, e := range sp.st.Entries {
		if e.Role == "event" && e.Tone == "info" && e.Ref == "" && strings.Contains(e.Text, "已自动换到") {
			quietEvents = append(quietEvents, e.Text)
		}
	}
	sp.mu.Unlock()
	if len(quietEvents) != 1 || !strings.Contains(quietEvents[0], "等首字超过 60 秒") || !strings.Contains(quietEvents[0], "备用 #1（cc-b1）") {
		t.Fatalf("expected 1 quiet gray auto-switch event line, got %+v", quietEvents)
	}
}

func TestConvAutoSwitchFirstTokenTimeoutSkipsActiveToolWork(t *testing.T) {
	oldTimeout := convFirstTokenTimeout
	convFirstTokenTimeout = 50 * time.Millisecond
	t.Cleanup(func() { convFirstTokenTimeout = oldTimeout })

	s, _, pane := chatServer(t, 0, "codex")
	codexHome := t.TempDir()
	s.home = codexHome
	t.Setenv("CODEX_HOME", codexHome)

	sp, h := newConvRetryTestSuper(t, s)
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
		Enabled: true,
		Chain:   []RouterFallbackTarget{{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1"}},
	}
	sp.mu.Unlock()

	conv, req := seedDedicatedLarkConv(t, sp, h, "oc_ft_active", larkOwner)
	sp.mu.Lock()
	req.Status = "delivered"
	w := &Worker{
		Name: "larkx-long", Kind: "codex", Thread: req.Thread, Conv: conv.ID,
		PaneID: pane, Session: "active-sess", Status: "working",
		ConvTrigger: req.ID, ConvStartedAt: time.Now().Add(-5 * time.Minute), CreatedAt: time.Now(),
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	// Transcript already has a Read tool call => first token seen, must NOT kill!
	writeCodexRolloutFixture(t, codexHome, "active-sess",
		codexUserTurnLine(req.ID, "分析代码")+codexToolCallLine("c1", "Read", map[string]string{"file_path": "main.go"}))

	sp.checkConvFirstTokenTimeouts(t.Context())
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !w.ConvFirstTokenSeen || w.BotAgentRetiring || req.Status != "delivered" {
		t.Fatalf("long-running active tool turn must not be switched: seen=%v retiring=%v status=%q", w.ConvFirstTokenSeen, w.BotAgentRetiring, req.Status)
	}
}

func TestConvAutoSwitchAllowsLocalEditAndBlocksSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rolloutExtra   string
		seedHubLedger  bool
		wantAutoSwitch bool
	}{
		{
			name:           "local apply_patch update allowed (rule c)",
			rolloutExtra:   codexApplyPatchLine("p1", "*** Begin Patch\n*** Update File: note.md\n@@\n-a\n+b\n*** End Patch"),
			wantAutoSwitch: true,
		},
		{
			name:           "apply_patch delete blocked (rule b)",
			rolloutExtra:   codexApplyPatchLine("p2", "*** Begin Patch\n*** Delete File: old.md\n*** End Patch"),
			wantAutoSwitch: false,
		},
		{
			name:           "opaque shell command blocked (rule b)",
			rolloutExtra:   codexToolCallLine("s1", "exec_command", map[string]string{"cmd": "python3 run_job.py"}),
			wantAutoSwitch: false,
		},
		{
			name:           "hub outbound ext action ledger blocked (rule b)",
			rolloutExtra:   "",
			seedHubLedger:  true,
			wantAutoSwitch: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, pane := chatServer(t, 0, "codex")
			codexHome := t.TempDir()
			s.home = codexHome
			t.Setenv("CODEX_HOME", codexHome)

			sp, h := newConvRetryTestSuper(t, s)
			sp.mu.Lock()
			sp.st.Settings.WorkerKind = "codex"
			sp.st.Settings.WorkerAlias = "cx-main"
			sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
				Enabled: true,
				Chain:   []RouterFallbackTarget{{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1"}},
			}
			sp.mu.Unlock()

			conv, req := seedDedicatedLarkConv(t, sp, h, "oc_se_"+strings.ReplaceAll(tc.name, " ", "_"), larkOwner)
			if tc.seedHubLedger {
				recordTriggerSideEffect(sp.db, req.ID, conv.ID, "larkx-se", "ext_action", "larkx.send_message", time.Now())
			}
			writeCodexRolloutFixture(t, codexHome, "se-sess", codexUserTurnLine(req.ID, "处理一下")+tc.rolloutExtra)

			sp.mu.Lock()
			req.Status = "delivered"
			req.ConvNoReplyRetries = 1
			w := &Worker{
				Name: "larkx-se", Kind: "codex", Alias: convTestStrPtr("cx-main"), Thread: req.Thread, Conv: conv.ID,
				PaneID: pane, Session: "se-sess", Status: "done",
				ConvTrigger: req.ID, CreatedAt: time.Now(),
			}
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()
			f.panes[pane].screen = "❯"

			sp.workerSettled(t.Context(), w, false)

			sp.mu.Lock()
			switched := req.Status == "queued" && req.ConvChannel != nil && req.ConvChannel.SlotID == "dfb_1"
			entries := append([]*Entry(nil), sp.st.Entries...)
			sp.mu.Unlock()
			if switched != tc.wantAutoSwitch {
				t.Fatalf("switched=%v, want %v (entries=%+v)", switched, tc.wantAutoSwitch, entries)
			}
			if !tc.wantAutoSwitch {
				if len(entries) == 0 || !strings.Contains(entries[len(entries)-1].Text, "没有自动重答") {
					t.Fatalf("expected plain-language side-effect stop card, got %+v", entries)
				}
			}
		})
	}
}

func TestConvManualRetryUnifiedSafetyRulesAtoE(t *testing.T) {
	t.Run("rule a: manual retry recovers already-written answer without rerunning", func(t *testing.T) {
		s, _, pane := chatServer(t, 0, "codex")
		codexHome := t.TempDir()
		s.home = codexHome
		t.Setenv("CODEX_HOME", codexHome)

		sp, h := newConvRetryTestSuper(t, s)
		sp.mu.Lock()
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
			Enabled: true,
			Chain:   []RouterFallbackTarget{{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1"}},
		}
		sp.mu.Unlock()
		s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc-b1", Kind: "claude"}}}, nil)
		conv, req := seedDedicatedLarkConv(t, sp, h, "oc_rule_a", larkOwner)
		writeCodexRolloutFixture(t, codexHome, "rec-sess",
			codexUserTurnLine(req.ID, "总结一下")+codexConvAssistantLine("已经写好的完整回答")+codexTurnCompleteLine())
		sp.mu.Lock()
		req.Status = "failed"
		w := &Worker{
			Name: "larkx-rec", Kind: "codex", Thread: req.Thread, Conv: conv.ID, OwnerSession: true,
			PaneID: pane, Session: "rec-sess", Status: "idle", RuntimeError: true, LastFailedTrigger: req.ID,
			CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w
		h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name }) })
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]any{"trigger_id": req.ID, "worker": w.Name, "channel_id": "dfb_1"})
		rec := httptest.NewRecorder()
		s.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recovered_answer":true`) {
			t.Fatalf("expected HTTP 200 recovered_answer, got %d %s", rec.Code, rec.Body.String())
		}
		outs := h.store.outs("conv = ?", conv.ID)
		if len(outs) != 1 || !strings.Contains(outs[0].Text, "已经写好的完整回答") {
			t.Fatalf("expected recovered answer sent once, got %+v", outs)
		}
	})

	t.Run("rules b+e: consumed owner confirm blocks uncertain replay and partial history requires force confirm while stripping consumed item", func(t *testing.T) {
		s, _, pane := chatServer(t, 0, "codex")
		codexHome := t.TempDir()
		s.home = codexHome
		t.Setenv("CODEX_HOME", codexHome)

		sp, h := newConvRetryTestSuper(t, s)
		sp.mu.Lock()
		sp.st.Settings.WorkerKind = "codex"
		sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
			Enabled: true,
			Chain:   []RouterFallbackTarget{{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1"}},
		}
		sp.mu.Unlock()
		s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "cc-b1", Kind: "claude"}}}, nil)
		conv, req := seedDedicatedLarkConv(t, sp, h, "oc_rule_e", larkOwner)
		writeCodexRolloutFixture(t, codexHome, "conf-sess", codexUserTurnLine(req.ID, "确认发送"))

		now := time.Now()
		cfUsed := ownerConfirm{
			ID: "cf_used", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_other", "text": "hi"}, Approved: true, At: now,
		}
		cfPending := ownerConfirm{
			ID: "cf_pending", Ext: larkxID, Action: "send_message",
			Args: map[string]any{"chat": "oc_other2", "text": "next"}, Approved: true, At: now,
		}
		// 1) Uncertain single consumed confirm is hard-blocked even with force=true.
		sp.mu.Lock()
		req.Status = "failed"
		req.OwnerApproved = []ownerConfirm{cfUsed}
		recordTriggerSideEffect(sp.db, req.ID, conv.ID, "larkx-conf", "owner_confirm", "larkx.send_message", now)
		w := &Worker{
			Name: "larkx-conf", Kind: "codex", Thread: req.Thread, Conv: conv.ID, OwnerSession: true,
			PaneID: pane, Session: "conf-sess", Status: "error", Ended: true, RuntimeError: true, LastFailedTrigger: req.ID,
			CreatedAt: now,
		}
		sp.st.Workers[w.Name] = w
		sp.mu.Unlock()

		bodyUncertain, _ := json.Marshal(map[string]any{"trigger_id": req.ID, "worker": w.Name, "channel_id": "dfb_1", "force": true})
		recUnc := httptest.NewRecorder()
		s.superConvRetryChannel(recUnc, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyUncertain)))
		if recUnc.Code != http.StatusConflict || !strings.Contains(recUnc.Body.String(), "结果不明") {
			t.Fatalf("uncertain single confirm must stay hard-blocked with 409, got %d %s", recUnc.Code, recUnc.Body.String())
		}

		// 2) Partial history (cf_used succeeded + cf_pending still pending):
		// without force -> 409 needs_confirm=true; with force=true -> 202 and strips cf_used.
		h.store.update(conv.ID, func(ic *InboxConv) {
			ic.setAsk("", func(a *ConvAsk) {
				a.Confirms = []ownerConfirm{cfPending}
				a.ConfirmStates = []ownerConfirmState{{ID: cfUsed.ID, State: ownerConfirmStateSucceeded, At: now}}
			})
		})
		sp.mu.Lock()
		req.OwnerApproved = []ownerConfirm{cfUsed, cfPending}
		sp.mu.Unlock()

		body, _ := json.Marshal(map[string]any{"trigger_id": req.ID, "worker": w.Name, "channel_id": "dfb_1"})
		rec := httptest.NewRecorder()
		s.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"needs_confirm":true`) {
			t.Fatalf("expected 409 needs_confirm, got %d %s", rec.Code, rec.Body.String())
		}

		bodyForce, _ := json.Marshal(map[string]any{"trigger_id": req.ID, "worker": w.Name, "channel_id": "dfb_1", "force": true})
		rec2 := httptest.NewRecorder()
		s.superConvRetryChannel(rec2, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyForce)))
		if rec2.Code != http.StatusAccepted {
			t.Fatalf("expected 202 with force=true, got %d %s", rec2.Code, rec2.Body.String())
		}
		sp.mu.Lock()
		reloaded, _ := sp.deliveryTriggerLocked(req.ID)
		sp.mu.Unlock()
		if len(reloaded.OwnerApproved) != 1 || reloaded.OwnerApproved[0].ID != cfPending.ID {
			t.Fatalf("consumed OwnerApproved must be stripped on retry (rule e), leaving only cf_pending; got %+v", reloaded.OwnerApproved)
		}
	})
}

func TestConvNoReplySameChannelThenBackupThenPlainFailure(t *testing.T) {
	oldRetries, oldWait := convReplyRetries, convReplyWait
	convReplyRetries, convReplyWait = 1, time.Millisecond
	t.Cleanup(func() { convReplyRetries, convReplyWait = oldRetries, oldWait })

	s, f, pane := chatServer(t, 0, "codex")
	codexHome := t.TempDir()
	s.home = codexHome
	t.Setenv("CODEX_HOME", codexHome)

	sp, h := newConvRetryTestSuper(t, s)
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx-main"
	sp.st.Settings.DispatchFailover = RouterFailoverPolicy{
		Enabled: true,
		Chain:   []RouterFallbackTarget{{ID: "dfb_1", Enabled: true, Kind: "claude", Alias: "cc-b1"}},
	}
	sp.mu.Unlock()

	conv, req := seedDedicatedLarkConv(t, sp, h, "oc_noreply_chain", larkOwner)
	writeCodexRolloutFixture(t, codexHome, "nr-sess", codexUserTurnLine(req.ID, "测试空答复"))

	// Step 1: First confirmed no-reply -> same-channel retry (ConvNoReplyRetries=1).
	sp.mu.Lock()
	req.Status = "delivered"
	w := &Worker{
		Name: "larkx-nr", Kind: "codex", Alias: convTestStrPtr("cx-main"), Thread: req.Thread, Conv: conv.ID,
		PaneID: pane, Session: "nr-sess", Status: "done", ConvTrigger: req.ID, CreatedAt: time.Now(),
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	f.panes[pane].screen = "❯"
	sp.workerSettled(t.Context(), w, false)

	sp.mu.Lock()
	if req.Status != "queued" || req.ConvNoReplyRetries != 1 || req.ConvChannel == nil || req.ConvChannel.Alias != "cx-main" {
		t.Fatalf("step 1 expected same-channel retry, got status=%q same=%d ch=%+v", req.Status, req.ConvNoReplyRetries, req.ConvChannel)
	}
	// Step 2: Same-channel retry also produces no reply -> switches to backup #1 (dfb_1).
	req.Status = "delivered"
	w2 := &Worker{
		Name: "larkx-nr-2", Kind: "codex", Alias: convTestStrPtr("cx-main"), Thread: req.Thread, Conv: conv.ID,
		PaneID: pane, Session: "nr-sess", Status: "done", ConvTrigger: req.ID, ConvAttempt: req.ConvAttempt, CreatedAt: time.Now(),
	}
	sp.st.Workers[w2.Name] = w2
	sp.mu.Unlock()
	sp.workerSettled(t.Context(), w2, false)

	sp.mu.Lock()
	if req.Status != "queued" || req.ConvChannel == nil || req.ConvChannel.SlotID != "dfb_1" {
		t.Fatalf("step 2 expected switch to dfb_1, got status=%q ch=%+v", req.Status, req.ConvChannel)
	}
	// Step 3: Backup #1 also produces no reply -> all exhausted -> plain-language failure card!
	req.Status = "delivered"
	w3 := &Worker{
		Name: "larkx-nr-3", Kind: "claude", Alias: convTestStrPtr("cc-b1"), Thread: req.Thread, Conv: conv.ID,
		PaneID: pane, Session: "nr-sess", Status: "done", ConvTrigger: req.ID, ConvAttempt: req.ConvAttempt, CreatedAt: time.Now(),
	}
	sp.st.Workers[w3.Name] = w3
	sp.mu.Unlock()
	sp.workerSettled(t.Context(), w3, false)

	sp.mu.Lock()
	entries := append([]*Entry(nil), sp.st.Entries...)
	sp.mu.Unlock()
	if len(entries) != 1 || !strings.Contains(entries[0].Text, "这条没有答上来") ||
		!strings.Contains(entries[0].Text, "备用 #1（cc-b1）也试过了") ||
		!strings.Contains(entries[0].Text, "没有发回飞书") ||
		entries[0].RetryTrigger != req.ID {
		t.Fatalf("step 3 expected plain-language failure card with backup list & retry_trigger, got %+v", entries)
	}
}

func TestConvAnswerWrittenNotSentOmitsRetryTrigger(t *testing.T) {
	s, _, _ := chatServer(t, 0, "codex")
	sp, _ := newConvRetryTestSuper(t, s)
	w := &Worker{Name: "larkx-nosend", Conv: "larkx:oc_nosend"}
	sp.notifyConvErrorNoRetry(w, formatConvAnswerNotSentMessage("开发群", "larkx:oc_nosend"))
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(sp.st.Entries))
	}
	e := sp.st.Entries[0]
	if e.RetryTrigger != "" {
		t.Fatalf("answer-written-but-not-sent must omit retry_trigger, got %q", e.RetryTrigger)
	}
	if e.Text != "「开发群」的回答已经写好，但没能发回飞书；请打开原会话查看" {
		t.Fatalf("unexpected plain-language copy: %q", e.Text)
	}
}

func TestConvSafetyDoesNotRecoverCutCodexTurn(t *testing.T) {
	s, _, _ := chatServer(t, 0, "codex")
	sp, h := newConvRetryTestSuper(t, s)
	conv, req := seedDedicatedLarkConv(t, sp, h, "oc_cut_turn", larkOwner)
	pre := workerReplyDetails{
		hasTranscript: true,
		text:          "半截进度播报",
		turn:          turnCut,
		sideEffect:    convSideEffectNone,
	}
	safety := sp.inspectConvTriggerSafety(t.Context(), nil, conv.ID, "", req, &pre)
	if safety.HasAnswer {
		t.Fatalf("cut Codex turn must never be treated as a completed answer: %+v", safety)
	}
}
