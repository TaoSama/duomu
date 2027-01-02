package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fastCodexPanelTimings(t *testing.T) {
	t.Helper()
	oldEsc, oldPoll, oldStep := codexPanelEscWait, codexPanelPollWait, codexPanelPollStep
	codexPanelEscWait = 5 * time.Millisecond
	codexPanelPollWait = 20 * time.Millisecond
	codexPanelPollStep = 5 * time.Millisecond
	t.Cleanup(func() {
		codexPanelEscWait, codexPanelPollWait, codexPanelPollStep = oldEsc, oldPoll, oldStep
	})
}

func codexComposerScreen(draft string) string {
	line := "› Ask Codex to do anything"
	if draft != "" {
		line = "› " + draft
	}
	return "\n" + line + "\n\n  gpt-5.4 medium · Context 0% used\n"
}

func TestDetectCodexPanelFixtures(t *testing.T) {
	cases := []struct {
		name      string
		fixture   string
		screen    string
		want      codexPanelKind
		wantPanel string
	}{
		// Positively recognised first-level closable panels confirmed read-only/non-editable (0.153.4 & 0.173.0, wide & narrow).
		{name: "diff pager 0.153", fixture: "codex-panel-diff", want: codexPanelClosable, wantPanel: "/diff"},
		{name: "diff pager 0.173 wide", fixture: "codex-panel-diff-0173-wide", want: codexPanelClosable, wantPanel: "/diff"},
		{name: "diff pager 0.173 narrow", fixture: "codex-panel-diff-0173-narrow", want: codexPanelClosable, wantPanel: "/diff"},
		{name: "model picker 0.153", fixture: "codex-panel-model", want: codexPanelClosable, wantPanel: "/model"},
		{name: "model picker 0.173 wide", fixture: "codex-panel-model-0173-wide", want: codexPanelClosable, wantPanel: "/model"},
		{name: "model picker 0.173 narrow", fixture: "codex-panel-model-0173-narrow", want: codexPanelClosable, wantPanel: "/model"},
		{name: "permissions picker 0.153", fixture: "codex-panel-permissions", want: codexPanelClosable, wantPanel: "/permissions"},
		{name: "permissions picker 0.173 narrow", fixture: "codex-panel-permissions-0173-narrow", want: codexPanelClosable, wantPanel: "/permissions"},
		{name: "hooks viewer 0.153", fixture: "codex-panel-hooks", want: codexPanelClosable, wantPanel: "/hooks"},
		{name: "hooks viewer 0.173 wide", fixture: "codex-panel-hooks-0173-wide", want: codexPanelClosable, wantPanel: "/hooks"},
		{name: "hooks viewer 0.173 narrow", fixture: "codex-panel-hooks-0173-narrow", want: codexPanelClosable, wantPanel: "/hooks"},
		{name: "hooks viewer 0.173 after question", fixture: "codex-panel-hooks-after-question-0173", want: codexPanelClosable, wantPanel: "/hooks"},

		// Recognised interactive/filterable/editable/nested panels: DO NOT press Esc, fail naming the panel.
		{name: "model effort sub-panel 0.153", fixture: "codex-panel-model-effort", want: codexPanelManual, wantPanel: "/model"},
		{name: "model effort sub-panel 0.173", fixture: "codex-panel-model-effort-0173", want: codexPanelManual, wantPanel: "/model"},
		{name: "hooks detail sub-panel 0.153", fixture: "codex-panel-hooks-detail", want: codexPanelManual, wantPanel: "/hooks"},
		{name: "hooks detail sub-panel 0.153 narrow", fixture: "codex-panel-hooks-detail-0153-narrow", want: codexPanelManual, wantPanel: "/hooks"},
		{name: "hooks detail sub-panel 0.173", fixture: "codex-panel-hooks-detail-0173", want: codexPanelManual, wantPanel: "/hooks"},
		{name: "hooks detail sub-panel 0.173 narrow", fixture: "codex-panel-hooks-detail-0173-narrow", want: codexPanelManual, wantPanel: "/hooks"},
		{name: "agent command center 0.153 wide", fixture: "codex-panel-agent-0153-wide", want: codexPanelManual, wantPanel: "/agent"},
		{name: "agent command center 0.153 narrow", fixture: "codex-panel-agent-0153-narrow", want: codexPanelManual, wantPanel: "/agent"},
		{name: "agent command center 0.173 wide", fixture: "codex-panel-agent-0173-wide", want: codexPanelManual, wantPanel: "/agent"},
		{name: "agent command center 0.173 narrow", fixture: "codex-panel-agent-0173-narrow", want: codexPanelManual, wantPanel: "/agent"},
		{name: "two-column filtered theme no matches", fixture: "codex-panel-theme-twocol", want: codexPanelManual, wantPanel: "/theme"},
		{name: "theme 0.173 wide no matches", fixture: "codex-panel-theme-0173-wide", want: codexPanelManual, wantPanel: "/theme"},
		{name: "theme 0.173 narrow no matches", fixture: "codex-panel-theme-0173-narrow", want: codexPanelManual, wantPanel: "/theme"},
		{name: "keymap 0.173 narrow wrapped footer", fixture: "codex-panel-keymap-0173-narrow", want: codexPanelManual, wantPanel: "/keymap"},
		{name: "resume 0.173 narrow", fixture: "codex-panel-resume-0173-narrow", want: codexPanelResume, wantPanel: "/resume"},
		{name: "rename 0.173 wide", fixture: "codex-panel-rename-0173-wide", want: codexPanelManual, wantPanel: "/rename"},
		{name: "rename 0.173 narrow unnamed", fixture: "codex-panel-rename-0173-narrow", want: codexPanelManual, wantPanel: "/rename"},
		{name: "statusline 0.173 narrow", fixture: "codex-panel-statusline-0173-narrow", want: codexPanelManual, wantPanel: "/statusline"},
		{name: "experimental 0.173 narrow", fixture: "codex-panel-experimental-0173-narrow", want: codexPanelManual, wantPanel: "/experimental"},
		{name: "plugins 0.173 wide", fixture: "codex-panel-plugins-0173-wide", want: codexPanelManual, wantPanel: "/plugins"},
		{name: "skills 0.173 wide", fixture: "codex-panel-skills-0173-wide", want: codexPanelManual, wantPanel: "/skills"},
		{
			name:      "two-column filtered theme with matches",
			screen:    strings.Replace(readDialogFixture(t, "codex-panel-theme-twocol"), "  no matches", "› solarized-dark", 1),
			want:      codexPanelManual,
			wantPanel: "/theme",
		},
		{name: "plugins browser", fixture: "codex-panel-plugins", want: codexPanelManual, wantPanel: "/plugins"},
		{name: "keymap list", fixture: "codex-panel-keymap", want: codexPanelManual, wantPanel: "/keymap"},
		{
			name:      "wrapped go-back footer on theme picker",
			screen:    "  Select Syntax Theme\n  Type to filter themes...\n› catppuccin-mocha (current)\n\n  Press enter to confirm or\n  esc to go back\n",
			want:      codexPanelManual,
			wantPanel: "/theme",
		},
		{name: "rename prompt", fixture: "codex-panel-rename", want: codexPanelManual, wantPanel: "/rename"},
		{name: "feedback menu", fixture: "codex-panel-feedback", want: codexPanelManual, wantPanel: "/feedback"},
		{name: "custom review prompt", fixture: "codex-panel-review-custom", want: codexPanelManual, wantPanel: "/review"},
		{name: "statusline multi-select", fixture: "codex-panel-statusline", want: codexPanelManual, wantPanel: "/statusline"},
		{name: "experimental multi-select", fixture: "codex-panel-experimental", want: codexPanelManual, wantPanel: "/experimental"},
		{name: "keymap edit shortcut sub-panel", fixture: "codex-panel-keymap-edit", want: codexPanelManual, wantPanel: "/keymap"},
		{
			name:      "keymap with customized shortcuts",
			screen:    strings.Replace(readDialogFixture(t, "codex-panel-keymap"), "0 customized", "1 customized", 1),
			want:      codexPanelManual,
			wantPanel: "/keymap",
		},
		{
			name:      "keymap with search filter typed",
			screen:    strings.Replace(readDialogFixture(t, "codex-panel-keymap"), "Type to search shortcuts", "transcript", 1),
			want:      codexPanelManual,
			wantPanel: "/keymap",
		},
		{
			name:      "plugins with search filter typed",
			screen:    strings.Replace(readDialogFixture(t, "codex-panel-plugins"), "Type to search plugins", "web", 1),
			want:      codexPanelManual,
			wantPanel: "/plugins",
		},
		{
			name: "theme picker with filter typed",
			screen: "  Select Syntax Theme\n  catppuccin\n› catppuccin-mocha (current)\n\n  Press enter to confirm or esc to go back\n",
			want:   codexPanelManual, wantPanel: "/theme",
		},
		{
			name: "feedback upload logs confirmation",
			screen: "  Upload logs?\n\n  The following files will be sent:\n    • codex-logs.log\n\n› 1. Yes  Share the current Codex session logs\n  2. No\n\n  Press enter to confirm or esc to go back\n",
			want:   codexPanelManual, wantPanel: "/feedback",
		},

		// Resume-session list (must block send and never press Esc).
		{name: "codex resume cli", fixture: "codex-panel-resume", want: codexPanelResume, wantPanel: "/resume"},
		{
			name: "slash resume inside session",
			screen: " Resume a previous session\n\n Type to search   Filter: [Cwd] All\n\n  No sessions yet\n\n" +
				"──────────────────────────────────────── 0 / 0 · 100% ─\n" +
				" enter resume   esc exit   ctrl+c exit   tab focus   ←/→ option\n" +
				" ctrl+o comfy   ctrl+t preview   ctrl+e exp   ↑/↓ browse\n",
			want:      codexPanelResume,
			wantPanel: "/resume",
		},

		// Must NOT press Esc: inline /status, transcript viewer, composer/draft,
		// running turn, questions, approvals, hooks review, folder trust, auth, updates, unknown.
		{name: "inline status above composer", fixture: "codex-panel-status-inline", want: codexPanelNone},
		{name: "transcript overlay (esc edits prev)", fixture: "codex-panel-transcript", want: codexPanelNone},
		{name: "idle composer", screen: codexComposerScreen(""), want: codexPanelNone},
		{name: "composer with typed draft", screen: codexComposerScreen("keep my draft text"), want: codexPanelNone},
		{name: "running turn", screen: "• Working (4s • esc to interrupt)\n\n› Ask Codex to do anything\n", want: codexPanelNone},
		{name: "question expanded", fixture: "codex-question-expanded", want: codexPanelNone},
		{name: "question queued", fixture: "codex-question-queued", want: codexPanelNone},
		{name: "folder trust", fixture: "codex-folder-trust", want: codexPanelNone},
		{name: "folder child trust", fixture: "codex-folder-child", want: codexPanelNone},
		{name: "update npm", fixture: "codex-update-npm", want: codexPanelNone},
		{name: "update curl", fixture: "codex-update-curl", want: codexPanelNone},
		{name: "auth api key", fixture: "codex-auth-apikey", want: codexPanelNone},
		{name: "auth browser", fixture: "codex-auth-browser", want: codexPanelNone},
		{name: "auth device", fixture: "codex-auth-device", want: codexPanelNone},
		{name: "hooks need review fixture", fixture: "codex-hooks-review", want: codexPanelNone},
		{
			name:   "command approval",
			screen: "Would you like to run the following command?\n\n  $ git status\n\n› 1. Yes, proceed\n  2. No, and tell Codex what to do differently\n\n  Press enter to confirm or esc to cancel\n",
			want:   codexPanelNone,
		},
		{
			name:   "network approval",
			screen: "Allow network access?\n\n  example.com\n\n› 1. Allow once\n  2. Deny\n\n  Enter to confirm · Esc to cancel\n",
			want:   codexPanelNone,
		},
		{
			name:   "directory trust on startup",
			screen: "Do you trust the contents of this directory?\n\n› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n",
			want:   codexPanelNone,
		},
		{
			name:   "unrecognised screen",
			screen: "Some arbitrary terminal output\nwith no known Codex panel footer\n",
			want:   codexPanelNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			screen := tc.screen
			if tc.fixture != "" {
				screen = readDialogFixture(t, tc.fixture)
			}
			got, panel := detectCodexPanel(screen)
			if got != tc.want || panel != tc.wantPanel {
				t.Errorf("detectCodexPanel(%s) = (%v, %q), want (%v, %q)", tc.name, got, panel, tc.want, tc.wantPanel)
			}
		})
	}
}

func simCodexAgent(t *testing.T) (*fakeHerdr, *Super, *fakePane) {
	t.Helper()
	fastCodexPanelTimings(t)
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("wA", "w", "worker-1", "codex", "/")
	p := f.panes["wA:p1"]
	p.status = "done"
	return f, sp, p
}

func acceptCodexPrompt(p *fakePane) {
	p.onPrompt = func(text string) {
		p.seq++
		p.said = append(p.said, text)
		p.screen = "› " + text + "\n" + codexComposerScreen("")
	}
}

func TestPromptDismissesCodexFirstLevelPanelsWithSingleEsc(t *testing.T) {
	diffScreen := readDialogFixture(t, "codex-panel-diff")
	diff0173Screen := readDialogFixture(t, "codex-panel-diff-0173-wide")
	modelScreen := readDialogFixture(t, "codex-panel-model")
	permScreen := readDialogFixture(t, "codex-panel-permissions")
	hooksScreen := readDialogFixture(t, "codex-panel-hooks")
	hooks0173Screen := readDialogFixture(t, "codex-panel-hooks-0173-wide")

	for _, tc := range []struct {
		name    string
		screen  string
		wantKey string
	}{
		{name: "diff 0.153 single q", screen: diffScreen, wantKey: "q"},
		{name: "diff 0.173 single q", screen: diff0173Screen, wantKey: "q"},
		{name: "model single esc", screen: modelScreen, wantKey: "esc"},
		{name: "permissions single esc", screen: permScreen, wantKey: "esc"},
		{name: "hooks viewer 0.153 single esc", screen: hooksScreen, wantKey: "esc"},
		{name: "hooks viewer 0.173 single esc", screen: hooks0173Screen, wantKey: "esc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, p := simCodexAgent(t)
			acceptCodexPrompt(p)
			p.screen = tc.screen
			p.onKeys = func(keys []string) {
				if len(keys) == 1 && keys[0] == tc.wantKey {
					p.screen = codexComposerScreen("")
				}
			}

			if err := promptOnce(t, sp, "hello after panel"); err != nil {
				t.Fatalf("Prompt failed: %v", err)
			}
			if len(p.sentKeys) != 1 || p.sentKeys[0] != tc.wantKey {
				t.Errorf("sentKeys = %v, want single %s", p.sentKeys, tc.wantKey)
			}
			if len(p.said) != 1 || p.said[0] != "hello after panel" {
				t.Errorf("said = %q, want [hello after panel]", p.said)
			}
			if n := f.count("agent.prompt"); n != 1 {
				t.Errorf("agent.prompt = %d, want 1", n)
			}
		})
	}
}

func TestPromptChecksInputReadyAndDraftAfterClosingPanel(t *testing.T) {
	t.Run("preserves earlier draft revealed after closing panel", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = codexComposerScreen("earlier user draft")
			}
		}

		err := promptOnce(t, sp, "new message")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexDraftPresentCode {
			t.Fatalf("error = %v, want %s", err, codexDraftPresentCode)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Errorf("sentKeys = %v, want [q]", p.sentKeys)
		}
		if f.count("agent.prompt") != 0 || len(p.said) != 0 {
			t.Errorf("must not submit over existing draft: prompts=%d said=%q", f.count("agent.prompt"), p.said)
		}
	})

	t.Run("refuses to submit if input is not ready after panel closes", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = "Loading session view..."
			}
		}

		err := promptOnce(t, sp, "new message")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelOpenCode {
			t.Fatalf("error = %v, want %s", err, codexPanelOpenCode)
		}
		if f.count("agent.prompt") != 0 || len(p.said) != 0 {
			t.Errorf("must not submit when composer is not ready: prompts=%d said=%q", f.count("agent.prompt"), p.said)
		}
	})
}

func TestPromptRefusesManualPanelsNamingPanelWithoutEsc(t *testing.T) {
	cases := []struct {
		fixture   string
		wantPanel string
	}{
		{"codex-panel-rename", "/rename"},
		{"codex-panel-feedback", "/feedback"},
		{"codex-panel-review-custom", "/review"},
		{"codex-panel-statusline", "/statusline"},
		{"codex-panel-experimental", "/experimental"},
		{"codex-panel-keymap-edit", "/keymap"},
		{"codex-panel-model-effort", "/model"},
		{"codex-panel-hooks-detail", "/hooks"},
		{"codex-panel-theme-twocol", "/theme"},
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			f, sp, p := simCodexAgent(t)
			p.screen = readDialogFixture(t, tc.fixture)

			err := promptOnce(t, sp, "do not lose work")
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != codexPanelManualCode {
				t.Fatalf("error = %v, want %s", err, codexPanelManualCode)
			}
			if !strings.Contains(he.Message, tc.wantPanel) {
				t.Errorf("message = %q, want panel name %q", he.Message, tc.wantPanel)
			}
			if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 || len(p.said) != 0 {
				t.Errorf("must not press Esc or submit on %s: keys=%v prompts=%d", tc.fixture, p.sentKeys, f.count("agent.prompt"))
			}
		})
	}
}

func TestPromptWaitsForConcurrentCodexModelSwitch(t *testing.T) {
	f, sp, p := simCodexAgent(t)
	h := sp.s.herdr
	oldConfirm := codexModelConfirmWait
	codexModelConfirmWait = 2 * time.Second
	t.Cleanup(func() { codexModelConfirmWait = oldConfirm })

	p.screen = codexComposerScreen("")
	pickerOpened := make(chan struct{})
	releasePickerRead := make(chan struct{})

	p.onPrompt = func(cmd string) {
		if strings.HasPrefix(cmd, "/model ") {
			p.screen = readDialogFixture(t, "codex-panel-model")
			close(pickerOpened)
			<-releasePickerRead
		} else {
			p.seq++
			p.said = append(p.said, cmd)
		}
	}
	p.onKeys = func(keys []string) {
		if len(keys) == 1 && keys[0] == "esc" {
			p.screen = codexComposerScreen("")
		}
	}

	switchDone := make(chan error, 1)
	go func() {
		_, _, err := h.switchCodexModel(context.Background(), "wA:p1", "nonexistent", "")
		switchDone <- err
	}()

	<-pickerOpened

	promptDone := make(chan error, 1)
	go func() {
		promptDone <- h.Prompt(context.Background(), "wA:p1", "follow up after model switch")
	}()

	// Give the concurrent Prompt time to hit the per-pane model-switch barrier;
	// it must not close the model picker that switchCodexModel opened itself.
	time.Sleep(40 * time.Millisecond)
	if len(p.sentKeys) != 0 {
		t.Fatalf("concurrent Prompt sent keys %v while switchCodexModel owned the picker", p.sentKeys)
	}

	close(releasePickerRead)

	var swErr *HerdrError
	if err := <-switchDone; !errors.As(err, &swErr) || swErr.Code != "codex_model_rejected" {
		t.Fatalf("switchCodexModel err = %v, want codex_model_rejected", err)
	}
	if err := <-promptDone; err != nil {
		t.Fatalf("concurrent Prompt err = %v, want nil after switch completes", err)
	}
	// Only switchCodexModel's own closeCodexModelPicker should have sent Esc (1 total).
	if len(p.sentKeys) != 1 || p.sentKeys[0] != "esc" {
		t.Errorf("sentKeys = %v, want single esc from switchCodexModel only", p.sentKeys)
	}
	if len(p.said) != 1 || p.said[0] != "follow up after model switch" {
		t.Errorf("said = %q, want [follow up after model switch]", p.said)
	}
	_ = f
}

func TestPromptStopsWhenCodexPanelDoesNotChange(t *testing.T) {
	f, sp, p := simCodexAgent(t)
	p.screen = readDialogFixture(t, "codex-panel-diff")

	err := promptOnce(t, sp, "do not swallow")
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != codexPanelOpenCode {
		t.Fatalf("error = %v, want %s", err, codexPanelOpenCode)
	}
	if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
		t.Errorf("sentKeys = %v, want single q then stop", p.sentKeys)
	}
	if f.count("agent.prompt") != 0 || len(p.said) != 0 {
		t.Errorf("prompt must not be sent when panel stays open: prompts=%d said=%q", f.count("agent.prompt"), p.said)
	}
}

func TestPromptStopsAfterOneCodexEscWhenStillCovered(t *testing.T) {
	t.Run("redrawing diff still covered stops after one q naming /diff", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		diff := readDialogFixture(t, "codex-panel-diff")
		p.screen = "line A\n" + diff
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				// Screen changes slightly above /diff, but /diff is still covering input.
				p.screen = "line B\n" + diff
			}
		}

		err := promptOnce(t, sp, "still covered")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelOpenCode || !strings.Contains(he.Message, "/diff") {
			t.Fatalf("error = %v, want %s naming /diff", err, codexPanelOpenCode)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Errorf("sentKeys = %v, want single q", p.sentKeys)
		}
		if f.count("agent.prompt") != 0 || len(p.said) != 0 {
			t.Errorf("prompt must not be sent when still covered: prompts=%d said=%q", f.count("agent.prompt"), p.said)
		}
	})

	t.Run("panel falling back to another panel stops after one close key naming remaining panel", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = readDialogFixture(t, "codex-panel-permissions")
			}
		}

		err := promptOnce(t, sp, "still covered")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelOpenCode || !strings.Contains(he.Message, "/permissions") {
			t.Fatalf("error = %v, want %s naming /permissions", err, codexPanelOpenCode)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Errorf("sentKeys = %v, want single q", p.sentKeys)
		}
		if f.count("agent.prompt") != 0 || len(p.said) != 0 {
			t.Errorf("prompt must not be sent: prompts=%d said=%q", f.count("agent.prompt"), p.said)
		}
	})
}

func TestPromptRefusesCodexResumePickerWithoutEsc(t *testing.T) {
	f, sp, p := simCodexAgent(t)
	p.status = "unknown"
	p.screen = readDialogFixture(t, "codex-panel-resume")

	err := promptOnce(t, sp, "do not pick first session")
	var he *HerdrError
	if !errors.As(err, &he) || he.Code != codexResumePickerCode {
		t.Fatalf("error = %v, want %s", err, codexResumePickerCode)
	}
	if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 || f.count("pane.send_text") != 0 {
		t.Errorf("must send nothing on resume picker: keys=%v prompts=%d texts=%d", p.sentKeys, f.count("agent.prompt"), f.count("pane.send_text"))
	}
}

func TestPromptNeverPressesEscOnProtectedCodexScreens(t *testing.T) {
	cases := []struct {
		name     string
		status   string
		screen   string
		wantCode string
	}{
		{name: "question", status: "done", screen: readDialogFixture(t, "codex-question-expanded"), wantCode: "agent_blocked"},
		{name: "hooks review fixture", status: "done", screen: readDialogFixture(t, "codex-hooks-review"), wantCode: "agent_blocked"},
		{name: "folder trust", status: "done", screen: readDialogFixture(t, "codex-folder-trust"), wantCode: "agent_blocked"},
		{name: "api key auth", status: "done", screen: readDialogFixture(t, "codex-auth-apikey"), wantCode: "agent_blocked"},
		{name: "running turn with panel text", status: "working", screen: readDialogFixture(t, "codex-panel-diff"), wantCode: codexPanelManualCode},
		{name: "typed draft in composer", status: "idle", screen: codexComposerScreen("existing input"), wantCode: ""},
		{name: "transcript overlay", status: "done", screen: readDialogFixture(t, "codex-panel-transcript"), wantCode: ""},
		{name: "unrecognised screen", status: "idle", screen: "random screen output", wantCode: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, sp, p := simCodexAgent(t)
			p.status = tc.status
			p.screen = tc.screen
			if tc.wantCode == "" {
				p.onPrompt = func(text string) {
					p.seq++
					p.said = append(p.said, text)
				}
			}

			err := promptOnce(t, sp, "hello")
			if len(p.sentKeys) != 0 {
				t.Errorf("pressed keys %v on %s, want none", p.sentKeys, tc.name)
			}
			if tc.wantCode != "" {
				var he *HerdrError
				if !errors.As(err, &he) || he.Code != tc.wantCode {
					t.Errorf("error = %v, want code %s", err, tc.wantCode)
				}
			} else if err != nil {
				t.Errorf("unexpected error on %s: %v", tc.name, err)
			}
		})
	}
}

func TestPromptLeavesClaudeAndAgyUnchanged(t *testing.T) {
	diffScreen := readDialogFixture(t, "codex-panel-diff")
	for _, kind := range []string{"claude", "agy"} {
		t.Run(kind, func(t *testing.T) {
			fastCodexPanelTimings(t)
			wait := promptConfirmWait
			promptConfirmWait = time.Second
			t.Cleanup(func() { promptConfirmWait = wait })
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			f.add("wA", "w", "worker-1", kind, "/")
			p := f.panes["wA:p1"]
			p.status = "idle"
			p.screen = diffScreen
			p.onPrompt = func(text string) {
				p.seq++
				p.said = append(p.said, text)
			}

			if err := promptOnce(t, sp, "hello"); err != nil {
				t.Fatalf("Prompt(%s) failed: %v", kind, err)
			}
			if len(p.sentKeys) != 0 {
				t.Errorf("%s sent keys %v, want none", kind, p.sentKeys)
			}
		})
	}
}

func TestPaneSubmitCodexPanelAndResumeResponses(t *testing.T) {
	fastCodexPanelTimings(t)
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })

	t.Run("dismisses panel then submits", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		p := f.panes[pane]
		p.status = "done"
		p.screen = readDialogFixture(t, "codex-panel-diff")
		acceptCodexPrompt(p)
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = codexComposerScreen("")
			}
		}

		req := httptest.NewRequest(http.MethodPost, "/api/panes/"+pane+"/submit", strings.NewReader(`{"text":"after diff"}`))
		rec := httptest.NewRecorder()
		s.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Errorf("sentKeys = %v, want [q]", p.sentKeys)
		}
		if len(p.said) != 1 || p.said[0] != "after diff" {
			t.Errorf("said = %q, want [after diff]", p.said)
		}
	})

	t.Run("resume picker returns 409 with code and plain reason", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		p := f.panes[pane]
		p.status = "unknown"
		p.screen = readDialogFixture(t, "codex-panel-resume")

		req := httptest.NewRequest(http.MethodPost, "/api/panes/"+pane+"/submit", strings.NewReader(`{"text":"hello"}`))
		rec := httptest.NewRecorder()
		s.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["code"] != codexResumePickerCode || body["error"] != codexResumePickerMessage {
			t.Errorf("body = %+v, want code=%s error=%q", body, codexResumePickerCode, codexResumePickerMessage)
		}
		if len(p.sentKeys) != 0 || len(p.said) != 0 {
			t.Errorf("sent keys=%v said=%q, want none", p.sentKeys, p.said)
		}
	})

	t.Run("manual panel returns 409 naming panel without Esc", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		p := f.panes[pane]
		p.status = "done"
		p.screen = readDialogFixture(t, "codex-panel-statusline")

		req := httptest.NewRequest(http.MethodPost, "/api/panes/"+pane+"/submit", strings.NewReader(`{"text":"hello"}`))
		rec := httptest.NewRecorder()
		s.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["code"] != codexPanelManualCode || !strings.Contains(body["error"], "/statusline") {
			t.Errorf("body = %+v, want code=%s naming /statusline", body, codexPanelManualCode)
		}
		if len(p.sentKeys) != 0 || len(p.said) != 0 {
			t.Errorf("sent keys=%v said=%q, want none", p.sentKeys, p.said)
		}
	})

	t.Run("stuck panel returns 409 with code and plain reason", func(t *testing.T) {
		s, f, pane := chatServer(t, 0, "codex")
		p := f.panes[pane]
		p.status = "done"
		p.screen = readDialogFixture(t, "codex-panel-permissions")

		req := httptest.NewRequest(http.MethodPost, "/api/panes/"+pane+"/submit", strings.NewReader(`{"text":"hello"}`))
		rec := httptest.NewRecorder()
		s.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		wantMsg := codexPanelOpenMessageFor("/permissions")
		if body["code"] != codexPanelOpenCode || body["error"] != wantMsg {
			t.Errorf("body = %+v, want code=%s error=%q", body, codexPanelOpenCode, wantMsg)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "esc" || len(p.said) != 0 {
			t.Errorf("sent keys=%v said=%q, want [esc] and no prompt", p.sentKeys, p.said)
		}
	})
}

func TestSuperDeliveryCodexPanelDismissFailureAndRetry(t *testing.T) {
	t.Run("duomu send closes panel and delivers", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Thread: mainThread}
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"run tests"}`)))
		if rec.Code != http.StatusAccepted || len(sp.st.Entries) != 1 {
			t.Fatalf("superSend = %d %s", rec.Code, rec.Body.String())
		}
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		acceptCodexPrompt(p)
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = codexComposerScreen("")
			}
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "delivered" {
			t.Fatalf("trigger status = %q, want delivered (receipt=%+v)", tr.Status, tr.Receipt)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" || len(p.said) != 1 {
			t.Errorf("sentKeys=%v said=%d, want [q] and 1 send", p.sentKeys, len(p.said))
		}
	})

	t.Run("duomu send fails immediately on resume picker", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Thread: mainThread}
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"run tests"}`)))
		if rec.Code != http.StatusAccepted || len(sp.st.Entries) != 1 {
			t.Fatalf("superSend = %d %s", rec.Code, rec.Body.String())
		}
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
		p.screen = readDialogFixture(t, "codex-panel-resume")

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "failed" {
			t.Fatalf("trigger status = %q, want failed", tr.Status)
		}
		if tr.Receipt == nil || tr.Receipt.Reason != codexResumePickerMessage {
			t.Fatalf("receipt = %+v, want reason %q", tr.Receipt, codexResumePickerMessage)
		}
		if tr.RetryCount != 0 || len(p.sentKeys) != 0 || len(p.said) != 0 {
			t.Errorf("retries=%d keys=%v said=%q, want 0/none/none", tr.RetryCount, p.sentKeys, p.said)
		}
	})

	t.Run("duomu send fails naming manual panel without Esc", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Thread: mainThread}
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"run tests"}`)))
		if rec.Code != http.StatusAccepted || len(sp.st.Entries) != 1 {
			t.Fatalf("superSend = %d %s", rec.Code, rec.Body.String())
		}
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
		p.screen = readDialogFixture(t, "codex-panel-experimental")

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "failed" {
			t.Fatalf("trigger status = %q, want failed", tr.Status)
		}
		if tr.Receipt == nil || !strings.Contains(tr.Receipt.Reason, "/experimental") {
			t.Fatalf("receipt = %+v, want reason naming /experimental", tr.Receipt)
		}
		if tr.RetryCount != 0 || len(p.sentKeys) != 0 || len(p.said) != 0 {
			t.Errorf("retries=%d keys=%v said=%q, want 0/none/none", tr.RetryCount, p.sentKeys, p.said)
		}
	})

	t.Run("worker retry dismisses closable model picker instead of holding as dialog", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		const sessID = "00000000-0000-7000-8000-000000000099"
		codexHome := filepath.Join(sp.s.home, ".codex")
		t.Setenv("CODEX_HOME", codexHome)
		rolloutDir := filepath.Join(codexHome, "sessions", "2027", "01", "02")
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		rollout := filepath.Join(rolloutDir, "rollout-2027-01-02T00-00-00-"+sessID+".jsonl")
		if err := os.WriteFile(rollout, []byte(`{"type":"session_meta","payload":{"id":"`+sessID+`","cwd":"/"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p.session = sessID
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Session: sessID, Thread: mainThread}
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"retry payload"}`)))
		if rec.Code != http.StatusAccepted || len(sp.st.Entries) != 1 {
			t.Fatalf("superSend = %d %s", rec.Code, rec.Body.String())
		}
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
		tr.RetryCount = 1
		p.screen = readDialogFixture(t, "codex-panel-model")
		acceptCodexPrompt(p)
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "esc" {
				p.screen = codexComposerScreen("")
			}
		}

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "delivered" {
			t.Fatalf("retry trigger status = %q, want delivered (receipt=%+v)", tr.Status, tr.Receipt)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "esc" || len(p.said) != 1 {
			t.Errorf("sentKeys=%v said=%d, want [esc] and 1 send", p.sentKeys, len(p.said))
		}
	})
}

func TestCodexPanelNoFooterOnlyEscAndKeymapCount(t *testing.T) {
	t.Run("real question with go-back footer must not press Esc", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = "Which output do you prefer?\n\n› 1. Plain\n  2. JSON\n\n  Press enter to confirm or esc to go back\n"
		if kind, panel := detectCodexPanel(p.screen); kind != codexPanelNone {
			t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "answer via chat")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "agent_blocked" {
			t.Fatalf("err = %v, want agent_blocked", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("quoted docs line mentioning Press Esc to close must not press Esc", func(t *testing.T) {
		screen := "• Example from docs: Press Esc to close.\n"
		if kind, panel := detectCodexPanel(screen); kind != codexPanelNone {
			t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
		}
	})

	t.Run("unknown editor with Press esc to close must not press Esc", func(t *testing.T) {
		screen := "  Scratch Editor\n  unsaved buffer line\n\n  Press esc to close\n"
		if kind, panel := detectCodexPanel(screen); kind != codexPanelNone {
			t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
		}
	})

	t.Run("keymap with 10 customized must be manual not closable", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = strings.Replace(readDialogFixture(t, "codex-panel-keymap"), "0 customized", "10 customized", 1)
		if kind, panel := detectCodexPanel(p.screen); kind != codexPanelManual || panel != "/keymap" {
			t.Fatalf("detectCodexPanel = (%v, %q), want (manual, /keymap)", kind, panel)
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "hello")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelManualCode || !strings.Contains(he.Message, "/keymap") {
			t.Fatalf("err = %v, want codex_panel_manual naming /keymap", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})
}

func TestCodexPanelWorkingNeverSkipsGuard(t *testing.T) {
	t.Run("working status with resume picker refuses without Esc or prompt", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.status = "working"
		p.screen = readDialogFixture(t, "codex-panel-resume")
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not send")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("working status with rename panel refuses without Esc or prompt", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.status = "working"
		p.screen = readDialogFixture(t, "codex-panel-rename")
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not send")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelManualCode || !strings.Contains(he.Message, "/rename") {
			t.Fatalf("err = %v, want codex_panel_manual naming /rename", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("diff closing into working resume picker still blocks", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.status = "idle"
		p.screen = readDialogFixture(t, "codex-panel-diff")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.status = "working"
				p.screen = readDialogFixture(t, "codex-panel-resume")
			}
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not send")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if len(p.sentKeys) != 1 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 1 esc and 0 prompt", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("working status with closable diff refuses without Esc", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.status = "working"
		p.screen = readDialogFixture(t, "codex-panel-diff")
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not send")
		var he *HerdrError
		if !errors.As(err, &he) || !isCodexPanelBlockedCode(he.Code) {
			t.Fatalf("err = %v, want codex panel blocked error", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("normal working turn without panel still submits", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.status = "working"
		p.screen = "• Working (4s • esc to interrupt)\n\n› Ask Codex to do anything\n\n  gpt-5.4 medium · Context 10% used\n"
		acceptCodexPrompt(p)
		if err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "queue this"); err != nil {
			t.Fatalf("Prompt returned error on normal working turn: %v", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 1 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/1", p.sentKeys, f.count("agent.prompt"))
		}
	})
}

func TestCodexComposerAfterDismissDraftPreservation(t *testing.T) {
	cases := []struct {
		name  string
		draft string
	}{
		{name: "draft_starting_with_ask_codex", draft: "Ask Codex to review my private notes"},
		{name: "multiline_after_placeholder", draft: "Ask Codex to do anything\nsecond line draft"},
		{name: "single_pipe_draft", draft: "|"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, p := simCodexAgent(t)
			p.screen = readDialogFixture(t, "codex-panel-diff")
			p.onKeys = func(keys []string) {
				if len(keys) == 1 && keys[0] == "q" {
					p.screen = codexComposerScreen(tc.draft)
				}
			}
			err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "new msg")
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != codexDraftPresentCode {
				t.Fatalf("err = %v, want %s", err, codexDraftPresentCode)
			}
			if f.count("agent.prompt") != 0 {
				t.Fatalf("agent.prompt called %d times over draft %q, want 0", f.count("agent.prompt"), tc.draft)
			}
		})
	}
}

func TestCodexPromptFirstSerializesWithModelSwitch(t *testing.T) {
	f, sp, p := simCodexAgent(t)
	h := sp.s.herdr

	p.screen = readDialogFixture(t, "codex-panel-model")
	esc1Seen := make(chan struct{})
	switchStarted := make(chan struct{})
	var switchOwned atomic.Bool
	var escWhileOwned atomic.Bool
	p.onKeys = func(keys []string) {
		if len(keys) == 1 && keys[0] == "esc" {
			if switchOwned.Load() {
				escWhileOwned.Store(true)
			}
			p.screen = codexComposerScreen("")
			close(esc1Seen)
			<-switchStarted
			// Give an unsynchronized model switch time to grab the pane lock
			// if Prompt does not hold it across dismiss+submit.
			time.Sleep(40 * time.Millisecond)
		}
	}
	acceptCodexPrompt(p)

	promptDone := make(chan error, 1)
	go func() {
		promptDone <- h.Prompt(context.Background(), "wA:p1", "hello after single dismiss")
	}()

	<-esc1Seen
	switchDone := make(chan struct{})
	go func() {
		close(switchStarted)
		release, _, err := h.lockCodexPane(context.Background(), "wA:p1")
		if err != nil {
			t.Errorf("lockCodexPane: %v", err)
			close(switchDone)
			return
		}
		switchOwned.Store(true)
		f.mu.Lock()
		savedScreen := p.screen
		p.screen = readDialogFixture(t, "codex-panel-model")
		f.mu.Unlock()
		time.Sleep(80 * time.Millisecond)
		f.mu.Lock()
		p.screen = savedScreen
		f.mu.Unlock()
		switchOwned.Store(false)
		release()
		close(switchDone)
	}()

	if err := <-promptDone; err != nil {
		f.mu.Lock()
		t.Fatalf("Prompt: %v (calls=%v sentKeys=%v said=%q seq=%d)", err, f.calls, p.sentKeys, p.said, p.seq)
		f.mu.Unlock()
	}
	<-switchDone
	if escWhileOwned.Load() {
		t.Fatalf("Prompt sent Esc while concurrent model switch held pane lock")
	}
}

func TestCodexWorkerRetryNeverConfirmsOnResumeOrUnsent(t *testing.T) {
	f, sp, p := simCodexAgent(t)
	const sessID = "00000000-0000-7000-8000-000000000088"
	p.session = sessID
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Session: sessID, Thread: mainThread}

	rec := httptest.NewRecorder()
	sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"never sent payload"}`)))
	if rec.Code != http.StatusAccepted || len(sp.st.Entries) != 1 {
		t.Fatalf("superSend = %d %s", rec.Code, rec.Body.String())
	}
	tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
	tr.RetryCount = 1
	p.status = "blocked"
	// Old trigger ID line above the resume list must NEVER mark an unsent trigger delivered.
	p.screen = receiptProbe(tr.ID) + "old example\n" + readDialogFixture(t, "codex-panel-resume")

	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

	if tr.Status == "delivered" || (tr.Receipt != nil && tr.Receipt.Confirmed != nil) {
		t.Fatalf("unsent trigger marked delivered on resume screen: status=%q receipt=%+v", tr.Status, tr.Receipt)
	}
	if tr.Status != "failed" || tr.Receipt == nil || !strings.Contains(tr.Receipt.Reason, "会话恢复列表") {
		t.Fatalf("status=%q receipt=%+v, want failed with resume picker reason", tr.Status, tr.Receipt)
	}
	if tr.Receipt.Submitted != nil || len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
		t.Fatalf("submitted=%v sentKeys=%v prompts=%d, want nil/0/0", tr.Receipt.Submitted, p.sentKeys, f.count("agent.prompt"))
	}
}

func TestCodexPanelReCheckedBeforeRetryPasteAndFallback(t *testing.T) {
	oldConfirm := promptConfirmWait
	promptConfirmWait = 40 * time.Millisecond
	t.Cleanup(func() { promptConfirmWait = oldConfirm })

	t.Run("retry paste blocked when screen switches to resume picker", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.dropPrompts = 1
		f.beforeWrite = func(method string) {
			if method == "agent.prompt" {
				p.screen = readDialogFixture(t, "codex-panel-resume")
			}
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not paste into resume")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if f.count("pane.send_text") != 0 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 0/none", f.count("pane.send_text"), p.sentKeys)
		}
	})

	t.Run("submit fallback paste blocked when launch_pending screen switches to resume", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.launchPending = true
		f.beforeWrite = func(method string) {
			if method == "agent.prompt" {
				p.screen = readDialogFixture(t, "codex-panel-resume")
			}
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not fallback paste")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if f.count("pane.send_text") != 0 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 0/none", f.count("pane.send_text"), p.sentKeys)
		}
	})

	t.Run("retry paste checks log before final locked read so /resume during log lookup gets 0 paste", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.dropPrompts = 1
		logChecks := 0
		sp.s.herdr.logged = func(_ context.Context, _ string, probe string, _ int64) (int64, bool, bool) {
			if probe == "" {
				return 0, false, true
			}
			logChecks++
			if logChecks >= 2 {
				// Screen switches to /resume while log lookup is running right before retry paste.
				f.mu.Lock()
				p.screen = readDialogFixture(t, "codex-panel-resume")
				f.mu.Unlock()
			}
			return 0, false, true
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "no paste after slow log")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if f.count("pane.send_text") != 0 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 0 paste and 0 keys", f.count("pane.send_text"), p.sentKeys)
		}
	})

	t.Run("retry enter blocked when panel opens over typed prompt", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.onPrompt = func(text string) {
			p.screen = codexComposerScreen(text)
		}
		gets := 0
		f.onAgentGet = func() {
			gets++
			// 1: initial lookPrompt; 2: awaitPromptFor sees typed; 3+: retry Enter fresh lookPrompt
			if gets >= 3 {
				p.screen = readDialogFixture(t, "codex-panel-resume")
			}
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "unique-retry-enter-msg")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if len(p.sentKeys) != 0 {
			t.Fatalf("sentKeys=%v, want 0 (no enter into resume picker)", p.sentKeys)
		}
	})
}

// Replay Group 1: raw recent screens with startup banner and narrowed recognition.
func TestCodexPanelReplayStartupBannerAndNarrowedRecognition(t *testing.T) {
	const banner = "╭──────────────────────────────────────────────────────╮\n" +
		"│ >_ OpenAI Codex (v0.153.4)                           │\n" +
		"│ model:       gpt-5.4 medium       /model to change   │\n" +
		"╰──────────────────────────────────────────────────────╯\n"

	t.Run("startup banner above filtered /keymap must not match /status or press Esc", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = banner + strings.Replace(readDialogFixture(t, "codex-panel-keymap"), "Type to search shortcuts", "testquery", 1)
		if kind, panel := detectCodexPanel(p.screen); kind != codexPanelManual || panel != "/keymap" {
			t.Fatalf("detectCodexPanel = (%v, %q), want (manual, /keymap)", kind, panel)
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "hello")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelManualCode || !strings.Contains(he.Message, "/keymap") {
			t.Fatalf("err = %v, want codex_panel_manual naming /keymap", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("startup banner above /keymap 10 customized must be manual", func(t *testing.T) {
		screen := banner + strings.Replace(readDialogFixture(t, "codex-panel-keymap"), "0 customized", "10 customized", 1)
		if kind, panel := detectCodexPanel(screen); kind != codexPanelManual || panel != "/keymap" {
			t.Fatalf("detectCodexPanel = (%v, %q), want (manual, /keymap)", kind, panel)
		}
	})

	t.Run("startup banner above filtered /theme must be manual", func(t *testing.T) {
		screen := banner + "  Select Syntax Theme\n  solar\n› solarized-dark\n\n  Press enter to confirm or esc to go back\n"
		if kind, panel := detectCodexPanel(screen); kind != codexPanelManual || panel != "/theme" {
			t.Fatalf("detectCodexPanel = (%v, %q), want (manual, /theme)", kind, panel)
		}
	})

	t.Run("prose mentioning session status before a real question must not press Esc", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = "The session status is listed below.\nWhich output do you prefer?\n\n› 1. Plain\n  2. JSON\n\n  Press enter to confirm or esc to go back\n"
		if kind, panel := detectCodexPanel(p.screen); kind != codexPanelNone {
			t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "answer")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "agent_blocked" {
			t.Fatalf("err = %v, want agent_blocked", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("inline /status above usable composer sends directly with 0 Esc", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-status-inline")
		acceptCodexPrompt(p)
		if err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "send right away"); err != nil {
			t.Fatalf("Prompt failed on inline /status: %v", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 1 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/1", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("unchanged /diff after q reports /diff name in codex_panel_open", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "stuck diff")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexPanelOpenCode || !strings.Contains(he.Message, "/diff") {
			t.Fatalf("err = %v, want codex_panel_open naming /diff", err)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Fatalf("sentKeys=%v, want [q]", p.sentKeys)
		}
	})

	t.Run("blank-line multiline draft after /diff closes is preserved", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = readDialogFixture(t, "codex-panel-diff")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = "• No previous message to edit.\n\n\n›\n\n  handwritten second paragraph\n\n  gpt-5.4 medium · Context 0% used\n"
			}
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "do not clobber multiline draft")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexDraftPresentCode {
			t.Fatalf("err = %v, want %s", err, codexDraftPresentCode)
		}
		if f.count("agent.prompt") != 0 {
			t.Fatalf("prompts=%d, want 0", f.count("agent.prompt"))
		}
	})
}

// Replay Group 2: screen change while waiting for lock or after paste before Enter.
func TestCodexPanelReplayScreenChangeOnLockAndAfterPaste(t *testing.T) {
	t.Run("checkBeforeRetry re-reads under lock and sends 0 Esc when pane turns working", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", PaneID: "wA:p1", Kind: "codex", Thread: mainThread}
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest(http.MethodPost, "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"retry while locked"}`)))
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)
		tr.RetryCount = 1
		p.status = "idle"
		p.screen = readDialogFixture(t, "codex-panel-diff")

		release, _, err := sp.s.herdr.lockCodexPane(context.Background(), "wA:p1")
		if err != nil {
			t.Fatal(err)
		}
		firstReadSeen := make(chan struct{})
		reads := 0
		f.onAgentGet = func() {
			reads++
			if reads == 1 {
				close(firstReadSeen)
			}
		}

		done := make(chan bool, 1)
		go func() {
			done <- sp.checkBeforeRetry(context.Background(), "worker-1", "wA:p1", []*Trigger{tr})
		}()

		<-firstReadSeen
		// Give checkBeforeRetry time to reach lockCodexPane, then transition to working.
		time.Sleep(25 * time.Millisecond)
		f.mu.Lock()
		p.status = "working"
		p.screen = "• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n"
		f.mu.Unlock()
		release()

		<-done
		if len(p.sentKeys) != 0 {
			t.Fatalf("sent stale keys while working: %v", p.sentKeys)
		}
	})

	t.Run("launch_pending fallback paste checks screen before Enter and does not press Enter on /resume", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.launchPending = true
		f.afterSendText = func() {
			p.screen = readDialogFixture(t, "codex-panel-resume")
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "fallback paste text")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if f.count("pane.send_text") != 1 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 1 paste and 0 Enter", f.count("pane.send_text"), p.sentKeys)
		}
	})

	t.Run("retry paste checks screen before Enter and does not press Enter on /resume", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.dropPrompts = 1
		f.afterSendText = func() {
			p.screen = readDialogFixture(t, "codex-panel-resume")
		}
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "retry paste text")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != codexResumePickerCode {
			t.Fatalf("err = %v, want %s", err, codexResumePickerCode)
		}
		if f.count("pane.send_text") != 1 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 1 paste and 0 Enter", f.count("pane.send_text"), p.sentKeys)
		}
	})

	t.Run("retry paste does not press Enter when pasted text is absent from input box", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.dropPrompts = 1
		// Leave composer empty after SendText so pasted text never appears in input box.
		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "dropped paste text")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" {
			t.Fatalf("err = %v, want prompt_unconfirmed", err)
		}
		if f.count("pane.send_text") != 1 || len(p.sentKeys) != 0 {
			t.Fatalf("send_text=%d sentKeys=%v, want 1 paste and 0 Enter", f.count("pane.send_text"), p.sentKeys)
		}
	})
}

// Replay Group 3: original message already visible after closing panel (no duplicate send).
func TestCodexPanelReplayNoDuplicateAfterClosingPanel(t *testing.T) {
	for _, status := range []string{"idle", "blocked"} {
		t.Run("first_submit_taken_covered_by_diff_"+status, func(t *testing.T) {
			f, sp, p := simCodexAgent(t)
			p.screen = codexComposerScreen("")
			p.status = "idle"
			accepted := 0
			p.onPrompt = func(text string) {
				accepted++
				// Do not bump seq so read-back relies on screen evidence; cover with /diff.
				p.status = status
				p.screen = readDialogFixture(t, "codex-panel-diff")
			}
			p.onKeys = func(keys []string) {
				if len(keys) == 1 && keys[0] == "q" {
					p.status = "idle"
					p.screen = "› unique-already-taken-msg\n• Done.\n" + codexComposerScreen("")
				}
			}

			if err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "unique-already-taken-msg"); err != nil {
				t.Fatalf("Prompt returned error when original message was already visible after closing /diff: %v", err)
			}
			if accepted != 1 || f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
				t.Fatalf("duplicate send: accepted=%d prompts=%d pastes=%d, want 1/1/0", accepted, f.count("agent.prompt"), f.count("pane.send_text"))
			}
			if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
				t.Fatalf("sentKeys=%v, want [q] only (no Enter)", p.sentKeys)
			}
		})
	}

	t.Run("first_submit_found_in_transcript_log_after_closing_diff", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.status = "idle"
		logVisible := false
		sp.s.herdr.logged = func(_ context.Context, _ string, probe string, _ int64) (int64, bool, bool) {
			if probe == "" {
				return 0, false, true
			}
			return 100, logVisible && strings.Contains("logged-after-diff", probe), true
		}
		p.onPrompt = func(string) {
			p.screen = readDialogFixture(t, "codex-panel-diff")
		}
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				logVisible = true
				p.screen = codexComposerScreen("")
			}
		}

		if err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "logged-after-diff"); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
			t.Fatalf("prompts=%d pastes=%d, want 1/0", f.count("agent.prompt"), f.count("pane.send_text"))
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Fatalf("sentKeys=%v, want [q]", p.sentKeys)
		}
	})

	t.Run("unclear_after_closing_diff_reports_unconfirmed_without_paste", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = codexComposerScreen("")
		p.status = "idle"
		p.onPrompt = func(string) {
			p.screen = readDialogFixture(t, "codex-panel-diff")
		}
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "q" {
				p.screen = codexComposerScreen("")
			}
		}

		err := sp.s.herdr.Prompt(context.Background(), "wA:p1", "maybe-scrolled-away")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "prompt_unconfirmed" {
			t.Fatalf("err = %v, want prompt_unconfirmed", err)
		}
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
			t.Fatalf("prompts=%d pastes=%d, want 1/0", f.count("agent.prompt"), f.count("pane.send_text"))
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "q" {
			t.Fatalf("sentKeys=%v, want [q]", p.sentKeys)
		}
	})
}

func TestCodexPanelGeneralizedFootersAndUnknownPanelRefusal(t *testing.T) {
	t.Run("ordinary conversation mentioning esc close or q close is never a panel", func(t *testing.T) {
		screens := []string{
			"• Updated Codex footer parsing for esc close and q close.\n",
			"In newer releases, /diff prints q close instead of q to quit.\n",
			"Use enter details · esc close when inspecting hooks.\n",
			"Summary:\n  esc close\n",
			"• Here is the output:\n  q close\n\n› Ask Codex to do anything\n  Model Alpha medium · Context 10% used\n",
		}
		for _, screen := range screens {
			if kind, panel := detectCodexPanel(screen); kind != codexPanelNone {
				t.Fatalf("ordinary text misclassified as panel (%v, %q):\n%s", kind, panel, screen)
			}
		}
	})

	t.Run("future wording change on /hooks and /diff still closes cleanly", func(t *testing.T) {
		hooksFuture := "  Hooks\n  Lifecycle hooks from config and enabled plugins.\n\n› PreToolUse  0/0\n\n  enter open · esc dismiss\n"
		if kind, panel := detectCodexPanel(hooksFuture); kind != codexPanelClosable || panel != "/hooks" {
			t.Fatalf("future /hooks = (%v, %q), want closable /hooks", kind, panel)
		}
		diffFuture := "/ D I F F / / /\n-a\n+b\n────── 100% ─\n ↑/↓ scroll · pgup/pgdn page · home/end jump\n q quit\n"
		if kind, panel := detectCodexPanel(diffFuture); kind != codexPanelClosable || panel != "/diff" {
			t.Fatalf("future /diff = (%v, %q), want closable /diff", kind, panel)
		}
	})

	t.Run("unrecognised modal panel is refused without Esc and never typed into", func(t *testing.T) {
		screens := []string{
			"  Future Extensions\n  Manage workspace add-ons.\n\n› 1. Alpha\n  2. Beta\n\n  enter details · esc close\n",
			"  Custom Pager View\n  line 1\n  line 2\n────── 100% ─\n ↑/↓ to scroll · pgup/pgdn to page · home/end to jump\n q close\n",
			"  New Panel\n› Item A\n\n  esc back\n",
		}
		for _, screen := range screens {
			f, sp, p := simCodexAgent(t)
			p.screen = screen
			err := promptOnce(t, sp, "must not type into unknown panel")
			var he *HerdrError
			if !errors.As(err, &he) || he.Code != codexPanelManualCode {
				t.Fatalf("err = %v, want %s for screen:\n%s", err, codexPanelManualCode, screen)
			}
			if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 || f.count("pane.send_text") != 0 {
				t.Fatalf("sent keys=%v prompts=%d pastes=%d, want 0/0/0", p.sentKeys, f.count("agent.prompt"), f.count("pane.send_text"))
			}
		}
	})
}

func TestCodexPanelAfterConversationAnswersAndConversationQuestions(t *testing.T) {
	answers := []struct {
		name string
		text string
	}{
		{
			name: "question",
			text: "› Check status\n\n• Is this ready?\n\n  Worked for 2s • 6:02 PM\n\n",
		},
		{
			name: "question_without_turn_footer",
			text: "› Check status\n\n• Is this ready?\n\n",
		},
		{
			name: "numbered_list",
			text: "› Give options\n\n• Pick one:\n  1. Keep current behavior\n  2. Refactor into helper\n\n  Worked for 3s • 6:02 PM\n\n",
		},
		{
			name: "yes_no_prompt",
			text: "› Ask before continuing\n\n• Should I proceed with the change? (y/n)\n\n  Worked for 2s • 6:02 PM\n\n",
		},
	}

	t.Run("real conversation questions without panel accept normal replies", func(t *testing.T) {
		for _, ans := range answers {
			t.Run(ans.name, func(t *testing.T) {
				_, sp, p := simCodexAgent(t)
				acceptCodexPrompt(p)
				p.screen = ans.text + codexComposerScreen("")
				if kind, panel := detectCodexPanel(p.screen); kind != codexPanelNone {
					t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
				}
				if err := promptOnce(t, sp, "yes, go ahead"); err != nil {
					t.Fatalf("Prompt failed: %v", err)
				}
				if len(p.sentKeys) != 0 || len(p.said) != 1 || p.said[0] != "yes, go ahead" {
					t.Fatalf("sentKeys=%v said=%q, want [] and [yes, go ahead]", p.sentKeys, p.said)
				}
			})
		}
	})

	t.Run("earlier answers above closable panels still close and send once", func(t *testing.T) {
		panels := []struct {
			name    string
			fixture string
			wantKey string
		}{
			{"hooks", "codex-panel-hooks-0173-wide", "esc"},
			{"model", "codex-panel-model-0173-wide", "esc"},
			{"permissions", "codex-panel-permissions-0173-narrow", "esc"},
			{"diff", "codex-panel-diff-0173-wide", "q"},
		}
		for _, ans := range answers {
			for _, pan := range panels {
				t.Run(ans.name+"_"+pan.name, func(t *testing.T) {
					_, sp, p := simCodexAgent(t)
					acceptCodexPrompt(p)
					p.screen = ans.text + readDialogFixture(t, pan.fixture)
					p.onKeys = func(keys []string) {
						if len(keys) == 1 && keys[0] == pan.wantKey {
							p.screen = ans.text + codexComposerScreen("")
						}
					}
					if err := promptOnce(t, sp, "after "+ans.name); err != nil {
						t.Fatalf("Prompt failed: %v", err)
					}
					if len(p.sentKeys) != 1 || p.sentKeys[0] != pan.wantKey {
						t.Fatalf("sentKeys=%v, want [%s]", p.sentKeys, pan.wantKey)
					}
					if len(p.said) != 1 || p.said[0] != "after "+ans.name {
						t.Fatalf("said=%q, want 1 delivery", p.said)
					}
				})
			}
		}
	})

	t.Run("earlier answers above manual or unknown panels still refuse with 0 keys", func(t *testing.T) {
		manualPanels := []struct {
			name      string
			screen    string
			wantPanel string
		}{
			{"hooks_detail_0173_narrow", readDialogFixture(t, "codex-panel-hooks-detail-0173-narrow"), "/hooks"},
			{"hooks_detail_0153_narrow", readDialogFixture(t, "codex-panel-hooks-detail-0153-narrow"), "/hooks"},
			{"agent_0153_wide", readDialogFixture(t, "codex-panel-agent-0153-wide"), "/agent"},
			{"agent_0153_narrow", readDialogFixture(t, "codex-panel-agent-0153-narrow"), "/agent"},
			{"agent_0173", readDialogFixture(t, "codex-panel-agent-0173-wide"), "/agent"},
			{"agent_0173_narrow", readDialogFixture(t, "codex-panel-agent-0173-narrow"), "/agent"},
			{"unknown_modal", "  Future Panel\n  Manage items.\n\n› Item A\n  Item B\n\n  enter details · esc close\n", ""},
		}
		for _, ans := range answers {
			for _, pan := range manualPanels {
				t.Run(ans.name+"_"+pan.name, func(t *testing.T) {
					f, sp, p := simCodexAgent(t)
					p.screen = ans.text + pan.screen
					err := promptOnce(t, sp, "must refuse")
					var he *HerdrError
					if !errors.As(err, &he) || he.Code != codexPanelManualCode {
						t.Fatalf("err = %v, want %s", err, codexPanelManualCode)
					}
					if pan.wantPanel != "" && !strings.Contains(he.Message, pan.wantPanel) {
						t.Fatalf("message = %q, want %q", he.Message, pan.wantPanel)
					}
					if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 || f.count("pane.send_text") != 0 {
						t.Fatalf("sent keys=%v prompts=%d pastes=%d, want 0/0/0", p.sentKeys, f.count("agent.prompt"), f.count("pane.send_text"))
					}
				})
			}
		}
	})

	t.Run("real interactive question below an old panel title still blocks as agent_blocked", func(t *testing.T) {
		f, sp, p := simCodexAgent(t)
		p.screen = "Select Model and Effort\nWhich output do you prefer?\n\n› 1. Plain\n  2. JSON\n\n  Press enter to confirm or esc to go back\n"
		if kind, panel := detectCodexPanel(p.screen); kind != codexPanelNone {
			t.Fatalf("detectCodexPanel = (%v, %q), want none", kind, panel)
		}
		err := promptOnce(t, sp, "answer")
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "agent_blocked" {
			t.Fatalf("err = %v, want agent_blocked", err)
		}
		if len(p.sentKeys) != 0 || f.count("agent.prompt") != 0 {
			t.Fatalf("sentKeys=%v prompts=%d, want 0/0", p.sentKeys, f.count("agent.prompt"))
		}
	})

	t.Run("earlier answer quoting agent footer above composer sends normally", func(t *testing.T) {
		for _, quote := range []string{
			"• Agent command center footer is:\n  ? help  esc back  ↑/↓ move  enter open  n new\n\n  Worked for 1s • 6:02 PM\n",
			"• Agent command center\n  New task › Describe a task and press enter to dispatch it\n  ↑↓ navigate  enter open  ctrl+f search  esc back\n\n  Worked for 1s • 6:02 PM\n",
		} {
			_, sp, p := simCodexAgent(t)
			acceptCodexPrompt(p)
			p.screen = quote + codexComposerScreen("")
			if err := promptOnce(t, sp, "normal send"); err != nil {
				t.Fatalf("Prompt failed: %v", err)
			}
			if len(p.sentKeys) != 0 || len(p.said) != 1 {
				t.Fatalf("sentKeys=%v said=%d, want [] and 1", p.sentKeys, len(p.said))
			}
		}
	})

	t.Run("old agent text higher up above /hooks still closes /hooks and sends", func(t *testing.T) {
		_, sp, p := simCodexAgent(t)
		acceptCodexPrompt(p)
		oldAgent := "• Agent command center\n  New task › Describe a task and press enter to dispatch it\n\n  Worked for 1s • 6:02 PM\n\n"
		p.screen = oldAgent + readDialogFixture(t, "codex-panel-hooks-0173-wide")
		p.onKeys = func(keys []string) {
			if len(keys) == 1 && keys[0] == "esc" {
				p.screen = oldAgent + codexComposerScreen("")
			}
		}
		if err := promptOnce(t, sp, "after quoted agent"); err != nil {
			t.Fatalf("Prompt failed: %v", err)
		}
		if len(p.sentKeys) != 1 || p.sentKeys[0] != "esc" || len(p.said) != 1 {
			t.Fatalf("sentKeys=%v said=%q, want [esc] and 1 send", p.sentKeys, p.said)
		}
	})
}
