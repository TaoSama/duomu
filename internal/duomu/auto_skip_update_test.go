package duomu

import (
	"slices"
	"testing"
)

func TestMatchAutoSkipCLIUpdatePositive(t *testing.T) {
	cases := []struct {
		name      string
		fixture   string
		screen    string
		wantLabel string
		wantKeys  []string
	}{
		{
			name:      "codex npm update fixture",
			fixture:   "codex-update-npm",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name:      "codex curl update fixture",
			fixture:   "codex-update-curl",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name:      "codex narrow update fixture",
			fixture:   "codex-update-narrow",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name: "codex classic exclamation heading with emoji",
			screen: "  ✨ Update available! 0.167.0 -> 0.172.0\n" +
				"  Release notes: https://github.com/openai/codex/releases/latest\n\n" +
				"› 1. Update now (runs `sh -c 'curl -fsSL https://example.com/install.sh || exit 1'`)\n" +
				"  2. Skip\n" +
				"  3. Skip until next version\n\n" +
				"  enter continue · esc skip",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name: "codex reordered skip until next version at option 1",
			screen: "  Update available · 0.167.0 → 0.172.0\n\n" +
				"› 1. Skip until next version\n" +
				"  2. Update now (runs `npm install -g @openai/codex`)\n" +
				"  3. Skip\n\n" +
				"  enter continue · esc skip",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"enter"},
		},
		{
			name: "codex reordered skip until next version at option 2",
			screen: "  Update available · 0.167.0 → 0.172.0\n\n" +
				"› 1. Update now (runs `npm install -g @openai/codex`)\n" +
				"  2. Skip until next version\n" +
				"  3. Skip\n\n" +
				"  enter continue · esc skip",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "enter"},
		},
		{
			name: "codex cursor already on option 2 moves once down to option 3",
			screen: "  Update available · 0.167.0 → 0.172.0\n\n" +
				"  1. Update now (runs `npm install -g @openai/codex`)\n" +
				"› 2. Skip\n" +
				"  3. Skip until next version\n\n" +
				"  enter continue · esc skip",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "enter"},
		},
		{
			name: "codex 2-choice fallback to Skip when Skip until next version absent",
			screen: "  Update available · 0.167.0 → 0.172.0\n\n" +
				"› 1. Update now (runs `npm install -g @openai/codex`)\n" +
				"  2. Skip\n\n" +
				"  enter continue · esc skip",
			wantLabel: "Skip",
			wantKeys:  []string{"down", "enter"},
		},
		{
			name: "claude interactive update prefers Skip until next version over Remind me later",
			screen: "╭────╮\n" +
				"│ Update available: 2.1.338\n" +
				"│ Install update?\n" +
				"│ ❯ 1. Install update\n" +
				"│   2. Remind me later\n" +
				"│   3. Skip until next version (esc)\n" +
				"╰────╯",
			wantLabel: "Skip until next version (esc)",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name: "claude 2-choice fallback to Remind me later",
			screen: "Claude Code update available (2.1.337 -> 2.1.338)\n" +
				"❯ 1. Install update\n" +
				"  2. Remind me later\n" +
				"Enter to confirm · Esc to cancel",
			wantLabel: "Remind me later",
			wantKeys:  []string{"down", "enter"},
		},
		{
			name: "claude 2-choice fallback to Not now",
			screen: "Update Claude Code?\n" +
				"❯ 1. Update now\n" +
				"  2. Not now\n" +
				"Enter to confirm · Esc to cancel",
			wantLabel: "Not now",
			wantKeys:  []string{"down", "enter"},
		},
		{
			name: "claude unnumbered cursor menu",
			screen: "New version available: 2.1.338\n\n" +
				"❯ Update now\n" +
				"  Skip\n" +
				"  Skip until next version\n\n" +
				"Enter to confirm · Esc to cancel",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name: "agy reserved numbered update prompt prefers Skip until next version",
			screen: "Antigravity CLI update available (1.5.26 → 1.6.0)\n" +
				"> 1. Install update\n" +
				"  2. Not now\n" +
				"  3. Skip until next version\n" +
				"↑/↓ Navigate · enter Confirm · esc Cancel",
			wantLabel: "Skip until next version",
			wantKeys:  []string{"down", "down", "enter"},
		},
		{
			name: "agy reserved 2-choice update prompt falls back to Later",
			screen: "New version available (1.6.0)\n" +
				"> 1. Update now\n" +
				"  2. Later\n" +
				"↑/↓ Navigate · enter Confirm · esc Cancel",
			wantLabel: "Later",
			wantKeys:  []string{"down", "enter"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			screen := tc.screen
			if tc.fixture != "" {
				screen = readDialogFixture(t, tc.fixture)
			}
			a, visible := visibleApproval(screen)
			if !visible {
				t.Fatalf("expected visible dialog, got %+v", a)
			}
			c, ok := matchAutoSkipCLIUpdate(a)
			if !ok {
				t.Fatalf("expected CLI update skip match for %q, choices=%+v", tc.name, a.Choices)
			}
			if oneLine(c.Label) != tc.wantLabel {
				t.Fatalf("picked %q, want %q", oneLine(c.Label), tc.wantLabel)
			}
			if !slices.Equal(c.Keys, tc.wantKeys) {
				t.Fatalf("keys = %v, want %v", c.Keys, tc.wantKeys)
			}
			// Must never also match command auto-approval.
			if cmdChoice, cmdOK := matchAutoApproveCommand(a); cmdOK {
				t.Fatalf("update dialog unexpectedly matched command approval: %+v", cmdChoice)
			}
		})
	}
}

func TestMatchAutoSkipCLIUpdateNegativeAndFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		screen  string
	}{
		{
			name: "update modal without skip option fails closed",
			screen: "  Update available · 0.167.0 → 0.172.0\n\n" +
				"› 1. Update now (runs `npm install -g @openai/codex`)\n" +
				"  2. View release notes\n\n" +
				"  enter continue · esc skip",
		},
		{
			name: "update modal with only bare No fails closed",
			screen: "Update available: 2.1.338\n" +
				"Install update?\n" +
				"❯ 1. Install update\n" +
				"  2. No\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "update modal with only Cancel fails closed",
			screen: "Update available!\n" +
				"› 1. Update now\n" +
				"  2. Cancel\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "update modal with No exit fails closed",
			screen: "Update available!\n" +
				"› 1. Update now\n" +
				"  2. No, exit\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "update modal with ambiguous same-tier skip choices fails closed",
			screen: "Update available!\n" +
				"› 1. Update now\n" +
				"  2. Skip\n" +
				"  3. Skip for now\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "update heading with no install action choice fails closed",
			screen: "Update available: 2.1.338\n" +
				"❯ 1. Yes, load plugins\n" +
				"  2. Not now\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "claude device re-enroll with Not now must not match",
			screen: "This computer was removed from your devices\n" +
				"❯ 1. Yes, register this computer again\n" +
				"  2. Not now\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "non-update heading with Update now and Skip fails closed",
			screen: "Choose an option:\n" +
				"› 1. Update now\n" +
				"  2. Skip until next version\n" +
				"  Enter to confirm · Esc to cancel",
		},
		{
			name: "update file edit prompt must not match",
			screen: "Update file\n  README.md\n" +
				"❯ 1. Update now\n" +
				"  2. Skip\n" +
				"Enter to confirm · Esc to cancel",
		},
		{
			name: "scrollback update banner before folder access must not match",
			screen: "Update available · 0.167.0 → 0.172.0\n\n" +
				"Folder access\n  /workspace\n  Trust this folder?\n" +
				"› 1. Trust and continue\n" +
				"  2. Skip\n" +
				"  Enter to confirm · Esc to cancel",
		},
		{
			name: "scrollback update banner before login must not match",
			screen: "Update available: 2.1.338\n\n" +
				"Select login method:\n" +
				"> 1. Google OAuth\n" +
				"  2. Not now\n" +
				"↑/↓ Navigate · enter Confirm",
		},
		{
			name: "bash command mimicking update heading must not match",
			screen: "Bash command\n" +
				"  Update available\n" +
				"Do you want to proceed?\n" +
				"❯ 1. Update now\n" +
				"  2. Skip until next version",
		},
		{
			name: "codex user question with update labels must not match",
			screen: "Update available?\n" +
				"› 1. Update now\n" +
				"  2. Skip until next version\n" +
				"  enter submit · ⌃] skip · ⇧→ main prompt",
		},
		{
			name: "claude user question with Chat about this must not match",
			screen: "Update available\n" +
				"❯ 1. Update now\n" +
				"  2. Skip until next version\n" +
				"  3. Chat about this\n" +
				"Enter to select · Esc to cancel",
		},
		{name: "claude folder trust", fixture: "claude-folder-trust"},
		{name: "codex folder trust", fixture: "codex-folder-child"},
		{name: "agy login", fixture: "agy-login"},
		{name: "codex user question", fixture: "codex-question-expanded"},
		{name: "agy command dialog", screen: agyCommandDialog},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			screen := tc.screen
			if tc.fixture != "" {
				screen = readDialogFixture(t, tc.fixture)
			}
			a, visible := visibleApproval(screen)
			if !visible {
				t.Fatalf("case %q not visible", tc.name)
			}
			if c, ok := matchAutoSkipCLIUpdate(a); ok {
				t.Fatalf("unexpected CLI update skip match for %q: %+v", tc.name, c)
			}
		})
	}
}
