package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const claudeEffortTestPicker = `❯ /effort

────────────────────────────────────────────────────────────────────────────────────────────────────
  Effort

                   Faster                             Smarter
                   ──────────▲───────────────────────────────      Ultracode  off
                   low     medium     high     xhigh      max      Tab to toggle

`

const (
	claudeEffortTestPrompt = "\n──────────────────\n❯\u00a0\n──────────────────\n  ◐ medium · /effort\n"
	claudeEffortTestSaved  = "❯ /effort\n  ⎿  Set effort level to high (this session only): Comprehensive implementation"
)

func TestClaudeEffortPickerRequiresSessionKey(t *testing.T) {
	for _, hint := range []string{
		"←/→ to adjust · Enter to confirm · s for this session only · Esc to cancel",
		"←/→ to adjust · s to use this session only · Enter to save · Esc to cancel",
	} {
		levels, selection := claudeEffortPicker(claudeEffortTestPicker + "  " + hint + "\n\n")
		if !slices.Equal(levels, allEfforts) || selection != 1 {
			t.Fatalf("picker for %q: %v, %d", hint, levels, selection)
		}
	}
	for _, hint := range []string{
		"←/→ to adjust · Enter to save · Esc to cancel",
		"←/→ to adjust · s to use this session only · Enter to save ·\nEsc to cancel",
	} {
		if levels, _ := claudeEffortPicker(claudeEffortTestPicker + hint); levels != nil {
			t.Errorf("accepted unrecognized picker %q", hint)
		}
	}
}

func TestClaudeEffortPromptSuggestion(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		empty        bool
	}{
		{"startup placeholder", styledIdleClaude(), true},
		{"next prompt suggestion", strings.Replace(claudeEffortTestPrompt, "❯", "❯ \x1b[2m\x1b[7mT\x1b[27mest the change\x1b[0m", 1), true},
		{"truecolor light gray suggestion without caret", "\x1b[0m\x1b[38;2;138;138;138m──────────────────\x1b[0m\n❯\u00a0\x1b[0m\x1b[38;2;95;95;95mrun add.py with 2 and 3\x1b[0m\n\x1b[0m\x1b[38;2;138;138;138m──────────────────\x1b[0m\n  ◐ medium · /effort\n", true},
		{"truecolor dark gray suggestion with colon rules", "\x1b[38:2::138:138:138m──────────────────\x1b[0m\n❯\u00a0\x1b[38:2::153:153:153mrun add.py with 2 and 3\x1b[0m\n\x1b[38:2::138:138:138m──────────────────\x1b[0m\n  ◐ medium · /effort\n", true},
		{"256-color gray ramp suggestion", strings.Replace(claudeEffortTestPrompt, "❯", "❯ \x1b[38;5;245mrun tests\x1b[0m", 1), true},
		{"accepted suggestion is draft", "\x1b[0m\x1b[38;2;138;138;138m──────────────────\x1b[0m\n❯\u00a0run add.py with 2 and 3\n\x1b[0m\x1b[38;2;138;138;138m──────────────────\x1b[0m\n  ◐ medium · /effort\n", false},
		{"empty", claudeEffortTestPrompt, true},
		{"uncolored draft", idleClaude, false},
		{"draft before cursor", strings.Replace(claudeEffortTestPrompt, "❯", "❯ draft\x1b[7m \x1b[0m", 1), false},
		{"draft after cursor", strings.Replace(claudeEffortTestPrompt, "❯", "❯ \x1b[7md\x1b[0mraft", 1), false},
		{"multiline draft", strings.Replace(claudeEffortTestPrompt, "❯", "❯\n   draft", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, empty, ok := claudeEffortPrompt(tc.screen)
			if !ok || empty != tc.empty {
				t.Fatalf("empty = %v, recognized = %v", empty, ok)
			}
		})
	}
}

func TestClaudeEffortSuggestionSGR(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  bool
	}{
		{"combined reset dim and reverse", "\x1b[0;2;7mT\x1b[0;2mest", true},
		{"combined dim and reverse", "\x1b[2;7mT\x1b[27mest", true},
		{"combined reset and reverse", "\x1b[0;7m \x1b[0;2mTry", true},
		{"plain reverse first character", "\x1b[7mT\x1b[0m\x1b[2mry", true},
		{"one character draft", "\x1b[7mx\x1b[0m", false},
		{"draft after cursor", "\x1b[7md\x1b[0mraft", false},
		{"empty dim tail", "\x1b[7mx\x1b[0;2m ", false},
		{"indexed gray suggestion", "\x1b[7mT\x1b[0;38;5;8mry", true},
		{"gray persists after intensity reset", "\x1b[7mT\x1b[0;90;22mry", true},
		{"foreground reset keeps dim", "\x1b[7mT\x1b[0;2;90;39mry", true},
		{"foreground reset ends gray", "\x1b[7mx\x1b[0;90;39mrest", false},
		{"color arguments are not attributes", "\x1b[7mx\x1b[0;38;2;2;7;90;48;5;2;58;5;7mrest", false},
		{"dim survives color arguments", "\x1b[7mT\x1b[0;2;38;2;22;0;27;48;5;0;58;5;22mry", true},
		{"truecolor light gray without cursor", "\x1b[0m\x1b[38;2;95;95;95mrun add.py with 2 and 3\x1b[0m", true},
		{"truecolor dark gray without cursor", "\x1b[0m\x1b[38;2;153;153;153mrun tests\x1b[0m", true},
		{"truecolor gray with cursor on first char", "\x1b[7mr\x1b[0m\x1b[38;2;95;95;95mun tests\x1b[0m", true},
		{"colon truecolor gray with colorspace", "\x1b[38:2::95:95:95mrun tests\x1b[0m", true},
		{"colon truecolor gray without colorspace", "\x1b[38:2:153:153:153mrun tests\x1b[0m", true},
		{"256-color gray ramp without cursor", "\x1b[38;5;245mrun tests\x1b[0m", true},
		{"colon 256-color gray ramp", "\x1b[38:5:245mrun tests\x1b[0m", true},
		{"256-color cube gray without cursor", "\x1b[38;5;102mrun tests\x1b[0m", true},
		{"bright black without cursor", "\x1b[90mrun tests\x1b[0m", true},
		{"truecolor white is draft", "\x1b[38;2;255;255;255mrun tests\x1b[0m", false},
		{"truecolor black is draft", "\x1b[38;2;0;0;0mrun tests\x1b[0m", false},
		{"truecolor hue is draft", "\x1b[38;2;95;95;120mrun tests\x1b[0m", false},
		{"256-color system blue is draft", "\x1b[38;5;4mrun tests\x1b[0m", false},
		{"256-color system white is draft", "\x1b[38;5;7mrun tests\x1b[0m", false},
		{"gray reset mid-row is draft", "\x1b[38;2;95;95;95mrun\x1b[39m tests", false},
		{"typed text before gray is draft", "fix \x1b[38;2;95;95;95mthe build\x1b[0m", false},
		{"inverse cursor after gray is draft", "\x1b[38;2;95;95;95mrun \x1b[7m \x1b[0m", false},
		{"two separate inverse cells are draft", "\x1b[7m \x1b[0m\x1b[7m \x1b[0m", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := claudeEffortSuggestion("❯ " + tc.input); got != tc.want {
				t.Fatalf("suggestion = %v, want %v", got, tc.want)
			}
		})
	}
	if !claudeEffortSuggestion("\x1b[38;2;95;95;95m❯\u00a0run tests\x1b[0m") {
		t.Fatal("gray opened before prompt glyph should remain a suggestion")
	}
	if claudeEffortSuggestion("\x1b[38;2;95;95;95m❯\u00a0\x1b[0mrun tests") {
		t.Fatal("unstyled draft after gray prompt glyph should not be a suggestion")
	}
}

func styledIdleClaude() string {
	// idleClaude is the text capture. Add the cursor and dim styling carried
	// by Herdr's ANSI capture of the input box.
	return strings.Replace(idleClaude, "❯ Try", "❯\u00a0\x1b[7m \x1b[0m\x1b[2mTry", 1)
}

func TestClaudeEffortReceiptUsesLatestCommand(t *testing.T) {
	prompt, saved := claudeEffortTestPrompt, claudeEffortTestSaved
	styledPrompt := styledIdleClaude()[strings.Index(styledIdleClaude(), "────────────────"):]
	if _, effort, err := claudeEffortReceipt(saved + "\n" + styledPrompt); effort != "high" || err != nil {
		t.Fatalf("effort = %q, err = %v", effort, err)
	}
	locked := saved + "\n❯ /effort\n  ⎿  CLAUDE_CODE_EFFORT_LEVEL=low overrides this session — clear it and medium takes over"
	if _, effort, err := claudeEffortReceipt(locked + prompt); effort != "" || err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("locked effort = %q, err = %v", effort, err)
	}
	cancelled := saved + "\n❯ /effort\n  ⎿  Cancelled" + prompt
	if _, effort, err := claudeEffortReceipt(cancelled); effort != "" || err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("cancelled effort = %q, err = %v", effort, err)
	}
	if _, effort, err := claudeEffortReceipt(saved + "\n❯ hi\n● hello" + prompt); effort != "" || err != nil {
		t.Fatalf("historical effort = %q, err = %v", effort, err)
	}
}

func TestClaudeEffortSwitchWithHerdr(t *testing.T) {
	picker := claudeEffortTestPicker + "  " + claudeEffortHint
	for _, tc := range []struct {
		name, status, before, opened, after, wantError string
		keys                                           []string
		cancelOnMove                                   bool
	}{
		{name: "only session key", before: styledIdleClaude(), after: claudeEffortTestSaved, keys: []string{"right", "s"}},
		{name: "working", status: "working", wantError: "还没有空闲"},
		{name: "approval", before: trustDialog, wantError: "正在等你确认"},
		{name: "draft", before: idleClaude, wantError: "输入草稿"},
		{name: "old picker closes", opened: claudeEffortTestPicker + "  ←/→ to adjust · Enter to save · Esc to cancel", wantError: "没认出", keys: []string{"esc"}},
		{name: "cancelled during movement closes", cancelOnMove: true, wantError: "context canceled", keys: []string{"right", "esc"}},
		{name: "cancelled receipt", after: "❯ /effort\n  ⎿  Cancelled", wantError: "取消", keys: []string{"right", "s"}},
		{name: "different level rejected", after: strings.Replace(claudeEffortTestSaved, "high", "low", 1), wantError: "回执显示", keys: []string{"right", "s"}},
		{name: "identical historical receipt rejected", before: claudeEffortTestSaved + claudeEffortTestPrompt, after: claudeEffortTestSaved, wantError: "未读到", keys: []string{"right", "s"}},
	} {
		check := func(t *testing.T) {
			f := newFakeHerdr(t)
			pane := f.add("w1", "effort", "claude-1", "claude", "/")
			p := f.panes[pane]
			p.status, p.screen = tc.status, tc.before
			if p.screen == "" {
				p.screen = claudeEffortTestPrompt
			}
			h := newHerdr("", "test", t.TempDir())
			h.local.conn.dial = f.dial
			s := &Server{herdr: h}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p.onPrompt = func(text string) {
				p.said = append(p.said, text)
				p.screen = picker
				if tc.opened != "" {
					p.screen = tc.opened
				}
			}
			p.onKeys = func(keys []string) {
				switch strings.Join(keys, " ") {
				case "right":
					if tc.cancelOnMove {
						cancel()
						return
					}
					p.screen = strings.Replace(picker, "──────────▲──────────", "────────────────────▲", 1)
				case "s":
					p.screen = tc.after + claudeEffortTestPrompt
				case "esc":
					p.screen = "❯ /effort\n  ⎿  Cancelled" + claudeEffortTestPrompt
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"claude","model":"sonnet","from":["sonnet","medium"],"effort":"high"}`)).WithContext(ctx)
			req.SetPathValue("id", pane)
			w := httptest.NewRecorder()
			s.switchModel(w, req)
			status := http.StatusOK
			if tc.wantError != "" {
				status = http.StatusConflict
			}
			if tc.cancelOnMove {
				status = http.StatusBadGateway
			}
			if w.Code != status || !strings.Contains(w.Body.String(), tc.wantError) {
				t.Fatalf("status %d, body %s", w.Code, w.Body)
			}
			if !slices.Equal(p.sentKeys, tc.keys) {
				t.Fatalf("keys = %v, want %v", p.sentKeys, tc.keys)
			}
			if len(tc.keys) > 0 && !slices.Equal(p.said, []string{"/effort"}) || len(tc.keys) == 0 && len(p.said) != 0 {
				t.Fatalf("sent commands = %v", p.said)
			}
			if run, ok := h.Run(pane); ok != (status == http.StatusOK) || ok && run[1] != "high" {
				t.Fatalf("recorded run = %v", run)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, check)
		})
	}
}

func TestClaudeEffortStatusWithHerdr(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "effort", "claude-1", "claude", "/")
	p := f.panes[pane]
	p.status = "blocked"
	p.screen = claudeEffortTestPicker + "  ←/→ to adjust · Enter to save · Esc to cancel"
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	ctx := context.Background()
	status := func(want string) {
		t.Helper()
		var got struct{ Agent Agent }
		if err := h.Call(ctx, "agent.get", map[string]any{"target": pane}, &got); err != nil || got.Agent.AgentStatus != want {
			t.Fatalf("status = %q, want %q, err = %v", got.Agent.AgentStatus, want, err)
		}
	}
	status("unknown")
	status("unknown")
	if reads := f.count("pane.read"); reads != 1 {
		t.Fatalf("read screen %d times before cache expiry", reads)
	}
	p.screen = "❯ /effort\n  ⎿  Cancelled\n" + styledIdleClaude()[strings.Index(styledIdleClaude(), "────────────────"):]
	if err := h.SendKeys(ctx, pane, "esc"); err != nil {
		t.Fatal(err)
	}
	status("idle")
	p.screen = trustDialog
	if err := h.SendText(ctx, pane, ""); err != nil {
		t.Fatal(err)
	}
	status("blocked")
}

func TestPendingClaudeEffortKeepsDraftAndReportsPermanentRejection(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "effort", "claude-1", "claude", "/")
	p := f.panes[pane]
	p.status, p.screen = "idle", idleClaude
	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = f.dial
	s := &Server{herdr: h}
	sw := pendingModelSwitch{Kind: "claude", Model: "sonnet", From: [2]string{"sonnet", "medium"}, Effort: "max"}
	s.setPendingSwitch(pane, sw)
	t.Cleanup(func() { s.clearPendingSwitch(pane) })

	s.flushPendingSwitchBeforeSubmit(t.Context(), pane, nil)
	if pending, failure := s.pendingSwitchState(pane); pending == nil || failure != nil {
		t.Fatalf("draft discarded a queued effort switch: pending=%+v failure=%+v", pending, failure)
	}
	f.mu.Lock()
	p.screen = claudeEffortTestPrompt
	p.onPrompt = func(text string) {
		p.said = append(p.said, text)
		p.screen = strings.Replace(claudeEffortTestPicker, "      max ", "          ", 1) + "  " + claudeEffortHint
	}
	p.onKeys = func(keys []string) {
		if slices.Contains(keys, "esc") {
			p.screen = claudeEffortTestPrompt
		}
	}
	f.mu.Unlock()

	s.flushPendingSwitchBeforeSubmit(t.Context(), pane, nil)
	if pending, failure := s.pendingSwitchState(pane); pending != nil || failure == nil ||
		!strings.Contains(failure.Reason, "不提供这个思考强度") {
		t.Fatalf("unsupported effort did not clear the queue with a reason: pending=%+v failure=%+v", pending, failure)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(p.said, []string{"/effort"}) {
		t.Fatalf("sent commands = %v, want one after the draft cleared", p.said)
	}
}

func TestPendingClaudeEffortFailureExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		fail := func(id string) {
			s.setPendingSwitch(id, pendingModelSwitch{Kind: "claude", Effort: "max"})
			gen := s.pendingSwitches.by[id].gen
			if !s.finishPendingSwitch(id, gen, errors.New("unsupported effort")) {
				t.Fatalf("failed to settle pending switch for %s", id)
			}
		}
		fail("read")
		fail("prune")

		_, failure := s.pendingSwitchState("read")
		if failure == nil {
			t.Fatal("fresh failure missing from pane state")
		}
		// A hub can still hold a copy serialized by a node before expiry.
		data, err := json.Marshal(failure)
		if err != nil {
			t.Fatal(err)
		}
		var cached modelSwitchFailure
		if err := json.Unmarshal(data, &cached); err != nil {
			t.Fatal(err)
		}

		time.Sleep(modelSwitchFailureTTL - time.Second)
		if _, failure := s.pendingSwitchState("read"); failure == nil || !cached.activeAt(time.Now()) {
			t.Fatal("failure expired before the notification window closed")
		}

		fail("new")
		time.Sleep(time.Second)
		s.prunePendingSwitches(map[string]bool{"prune": true, "new": true, "read": true})
		if _, ok := s.pendingSwitches.failures["prune"]; ok {
			t.Fatal("prune kept an expired failure for a live pane")
		}
		if _, failure := s.pendingSwitchState("read"); failure != nil || cached.activeAt(time.Now()) {
			t.Fatalf("expired failure could be replayed on reconnect: %+v", failure)
		}
		if _, failure := s.pendingSwitchState("new"); failure == nil {
			t.Fatal("prune removed a fresh failure")
		}

		// A state read also cleans up an expired entry between prune passes.
		time.Sleep(modelSwitchFailureTTL - time.Second)
		if _, failure := s.pendingSwitchState("new"); failure != nil {
			t.Fatalf("state still exposes an expired failure: %+v", failure)
		}
		if len(s.pendingSwitches.failures) != 0 {
			t.Fatal("expired entries remained in the store")
		}
	})
}
