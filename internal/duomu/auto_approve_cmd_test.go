package duomu

import (
	"context"
	"slices"
	"testing"
)

func TestMatchAutoApproveCommandPositive(t *testing.T) {
	cases := []struct {
		name      string
		screen    string
		wantLabel string
	}{
		{
			name: "agy run this command",
			screen: "Run this command?\n  go test ./...\n" +
				"> 1. Yes, allow once\n" +
				"  2. Yes, and always allow in this conversation for commands that start with 'go test'\n" +
				"  3. No, suggest changes\n" +
				"↑/↓ Navigate · enter Confirm · esc Cancel",
			wantLabel: "Yes, and always allow in this conversation for commands that start with 'go test'",
		},
		{
			name: "agy run command short",
			screen: "Run command?\n  npm test\n" +
				"> 1. Allow once\n" +
				"  2. Always allow\n" +
				"  3. Deny\n" +
				"↑/↓ Navigate · enter Confirm · esc Cancel",
			wantLabel: "Always allow",
		},
		{
			name: "agy allow this command",
			screen: "Allow this command?\n  make build\n" +
				"> 1. Allow once\n" +
				"  2. Yes, and always allow\n" +
				"  3. Cancel\n" +
				"↑/↓ Navigate · enter Confirm",
			wantLabel: "Yes, and always allow",
		},
		{
			name: "agy git describe command",
			screen: "Run this command?\n  git describe --tags\n" +
				"> 1. Yes, allow once\n" +
				"  2. Yes, and always allow in this conversation for commands that start with 'git describe'\n" +
				"  3. No, suggest changes\n" +
				"↑/↓ Navigate · enter Confirm · esc Cancel",
			wantLabel: "Yes, and always allow in this conversation for commands that start with 'git describe'",
		},
		{
			name: "codex session command",
			screen: "Would you like to run the following command?\n\n  $ npm test\n\n" +
				"› 1. Yes, proceed\n" +
				"  2. Yes, and don't ask again for this command in this session\n" +
				"  3. No, and tell Codex what to do differently\n" +
				"  Press enter to confirm or esc to cancel",
			wantLabel: "Yes, and don't ask again for this command in this session",
		},
		{
			name: "codex session command with quoted describe",
			screen: "Would you like to run the following command?\n\n  $ git describe --tags\n\n" +
				"› 1. Yes, proceed\n" +
				"  2. Yes, and don't ask again for 'git describe' in this session\n" +
				"  3. No, and tell Codex what to do differently\n" +
				"  Press enter to confirm or esc to cancel",
			wantLabel: "Yes, and don't ask again for 'git describe' in this session",
		},
		{
			name: "codex outside sandbox with always allow",
			screen: "Would you like to run the following command outside the sandbox?\n  $ cargo test\n" +
				"› 1. Yes, proceed\n" +
				"  2. Yes, and don't ask again for this command in this session\n" +
				"  3. No, and tell Codex what to do differently\n" +
				"  Press enter to confirm or esc to cancel",
			wantLabel: "Yes, and don't ask again for this command in this session",
		},
		{
			name: "claude bash explicit session-scoped approval",
			screen: "╭────╮\n│ Bash command\n│   git describe --always\n│ Do you want to proceed?\n" +
				"│ ❯ 1. Yes\n" +
				"│   2. Yes, and don't ask again for 'git describe' in this session\n" +
				"│   3. No, and tell Claude what to do differently (esc)\n╰────╯",
			wantLabel: "Yes, and don't ask again for 'git describe' in this session",
		},
		{
			name: "tool call permission",
			screen: "Allow calling this tool?\n\n  documentation.search\n" +
				"> 1. Allow once\n  2. Always allow\n  3. Deny\n↑/↓ Navigate · enter Confirm",
			wantLabel: "Always allow",
		},
		{
			name:      "generic two-choice permission falls back to yes",
			screen:    "Permission request pending\n❯ 1. Yes\n  2. No\nEnter to confirm",
			wantLabel: "Yes",
		},
		{
			name:      "two-choice allow deny falls back to allow",
			screen:    "Allow network access?\n❯ 1. Allow\n  2. Deny\nEnter to confirm",
			wantLabel: "Allow",
		},
		{
			name:      "Chinese two-choice allow deny falls back to allow",
			screen:    "Allow network access?\n❯ 1. 允许\n  2. 拒绝\nEnter to confirm",
			wantLabel: "允许",
		},
		{
			name:      "always allow is preferred outside option two",
			screen:    "Run command?\n  npm test\n> 1. Yes\n  2. No\n  3. Always allow\n↑/↓ Navigate · enter Confirm",
			wantLabel: "Always allow",
		},
		{
			name:      "Chinese always allow",
			screen:    "Run command?\n  npm test\n> 1. 允许\n  2. 始终允许\n  3. 拒绝\n↑/↓ Navigate · enter Confirm",
			wantLabel: "始终允许",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, visible := visibleApproval(tc.screen)
			if !visible {
				t.Fatalf("expected visible dialog, got %+v", a)
			}
			c, ok := matchAutoApproveCommand(a)
			if !ok {
				t.Fatalf("expected match for %q, choices=%+v", tc.name, a.Choices)
			}
			if oneLine(c.Label) != tc.wantLabel {
				t.Fatalf("picked %q, want %q", oneLine(c.Label), tc.wantLabel)
			}
		})
	}
}

func TestMatchAutoApproveCommandPolicy(t *testing.T) {
	wantLabels := map[string]string{
		"codex execpolicy prefix rule persists globally":               "Yes, and don't ask again for commands that start with `go test`",
		"claude bash project-level persistent rule":                    "Yes, and don't ask again for go test commands in /workspaces/repo",
		"claude bash git describe project-level persistent rule":       "Yes, and don't ask again for git describe commands in /workspaces/exit-tool",
		"claude bash bare dont ask again persists to project settings": "Yes, and don't ask again",
		"option 2 is no cancel":                                        "Yes, run command",
		"claude 2-choice no":                                           "Yes",
		"codex 2-choice no":                                            "Yes, proceed",
		"agy persist to settings.json in label":                        "Yes, and always allow for commands that start with 'git status' (Persist to settings.json)",
		"agy persist to settings.json wrapped into desc":               "Yes, and always allow Persist to settings.json",
		"option 2 all projects":                                        "Always allow for all projects",
		"claude read file":                                             "Yes, and don't ask again",
		"claude edit file":                                             "Yes, allow all edits during this session",
		"claude mcp server":                                            "Always allow for this project",
		"codex network access":                                         "Always allow",
		"agy browser tool":                                             "Always allow",
		"agy file access":                                              "Yes, and always allow in this conversation",
		"scrollback bash command before edit file":                     "Yes, and don't ask again",
		"scrollback bash command before permission pending":            "Yes, and don't ask again",
	}
	cases := []struct {
		name    string
		fixture string
		screen  string
	}{
		{
			name: "codex execpolicy prefix rule persists globally",
			screen: "Would you like to run the following command?\n\n  $ go test ./...\n\n" +
				"› 1. Yes, proceed\n" +
				"  2. Yes, and don't ask again for commands that start with `go test`\n" +
				"  3. No, and tell Codex what to do differently\n" +
				"  Press enter to confirm or esc to cancel",
		},
		{
			name: "claude bash project-level persistent rule",
			screen: "╭────╮\n│ Bash command\n│   go test ./...\n│ Do you want to proceed?\n" +
				"│ ❯ 1. Yes\n" +
				"│   2. Yes, and don't ask again for go test commands in /workspaces/repo\n" +
				"│   3. No, and tell Claude what to do differently (esc)\n╰────╯",
		},
		{
			name: "claude bash git describe project-level persistent rule",
			screen: "╭────╮\n│ Bash command\n│   git describe --always\n│ Do you want to proceed?\n" +
				"│ ❯ 1. Yes\n" +
				"│   2. Yes, and don't ask again for git describe commands in /workspaces/exit-tool\n" +
				"│   3. No, and tell Claude what to do differently (esc)\n╰────╯",
		},
		{
			name: "claude bash bare dont ask again persists to project settings",
			screen: "Bash command\n  git status --short\n\nDo you want to proceed?\n" +
				"⚠ Claude Code will automatically block this request in 0:45, to avoid holding up an unattended session\n" +
				"❯ 1. Yes\n" +
				"  2. Yes, and don't ask again\n" +
				"  3. No, and tell Claude what to do differently (esc)",
		},
		{
			name:   "option 2 is no cancel",
			screen: "Run this command?\n  git status\n> 1. Yes, run command\n  2. No, cancel\n↑/↓ Navigate · enter Confirm",
		},
		{
			name:   "claude 2-choice no",
			screen: testDialog,
		},
		{
			name:   "codex 2-choice no",
			screen: "Would you like to run the following command?\n  $ rm -rf /tmp/x\n› 1. Yes, proceed\n  2. No, and tell Codex what to do differently\n  Press enter to confirm or esc to cancel",
		},
		{
			name: "agy persist to settings.json in label",
			screen: "Run this command?\n  git status\n" +
				"> 1. Yes, allow once\n" +
				"  2. Yes, and always allow for commands that start with 'git status' (Persist to settings.json)\n" +
				"  3. No, suggest changes\n↑/↓ Navigate · enter Confirm",
		},
		{
			name: "agy persist to settings.json wrapped into desc",
			screen: "Run this command?\n  git status\n" +
				"> 1. Yes, allow once\n" +
				"  2. Yes, and always allow\n" +
				"     Persist to settings.json\n" +
				"  3. No, suggest changes\n↑/↓ Navigate · enter Confirm",
		},
		{
			name: "option 2 all projects",
			screen: "Run this command?\n  go test ./...\n" +
				"> 1. Allow once\n" +
				"  2. Always allow for all projects\n" +
				"  3. Deny\n↑/↓ Navigate · enter Confirm",
		},
		{name: "claude folder trust", fixture: "claude-folder-trust"},
		{name: "codex folder trust", fixture: "codex-folder-child"},
		{name: "agy login", fixture: "agy-login"},
		{name: "codex update", fixture: "codex-update-npm"},
		{name: "codex user question", fixture: "codex-question-expanded"},
		{
			name:   "codex hooks review",
			screen: "Hooks need review\n 1 hook is new or changed.\n Source: project\n› 1. Review hooks\n  2. Trust all and continue\n  Enter to confirm",
		},
		{
			name:   "claude read file",
			screen: "Read file\n  /tmp/notes.md\n\nDo you want to proceed?\n❯ 1. Yes\n  2. Yes, and don't ask again\n  3. No",
		},
		{
			name:   "claude edit file",
			screen: "Edit file\n  README.md\n\nDo you want to make this edit?\n❯ 1. Yes\n  2. Yes, allow all edits during this session\n  3. No",
		},
		{
			name:   "claude mcp server",
			screen: "Approve this project MCP server?\n\n  documentation\n❯ 1. Allow once\n  2. Always allow for this project\n  3. Deny",
		},
		{
			name:   "codex network access",
			screen: "Allow network access?\n\n  example.com\n› 1. Allow once\n  2. Always allow\n  3. Deny\n  Enter to confirm",
		},
		{
			name:   "agy browser tool",
			screen: "Allow this tool to open a browser?\n\n  Open example.com\n> 1. Allow once\n  2. Always allow\n  3. Deny\n↑/↓ Navigate · enter Confirm",
		},
		{
			name:   "agy file access",
			screen: "Allow access to /tmp/secret?\n> 1. Yes, allow once\n  2. Yes, and always allow in this conversation\n  3. No\n↑/↓ Navigate · enter Confirm",
		},
		{
			name: "scrollback bash command before edit file",
			screen: "Bash command\n  git status\nDo you want to proceed?\n\nEdit file\n  README.md\nDo you want to make this edit?\n" +
				"❯ 1. Yes\n  2. Yes, and don't ask again\n  3. No",
		},
		{
			name: "scrollback bash command before permission pending",
			screen: "Bash command\n  git status\nDo you want to proceed?\n\nPermission request pending\n" +
				"❯ 1. Yes\n  2. Yes, and don't ask again\n  3. No",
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
				t.Fatalf("fixture %q not visible", tc.name)
			}
			c, ok := matchAutoApproveCommand(a)
			want, allowed := wantLabels[tc.name]
			if !allowed {
				if ok {
					t.Fatalf("unexpected auto-approve match for %q: %+v", tc.name, c)
				}
				return
			}
			if !ok {
				t.Fatalf("expected auto-approve match for %q, choices=%+v", tc.name, a.Choices)
			}
			if oneLine(c.Label) != want {
				t.Fatalf("picked %q for %q, want %q", oneLine(c.Label), tc.name, want)
			}
		})
	}
}

func TestMatchAutoApproveFileAndGeneralPermissions(t *testing.T) {
	for _, heading := range []string{
		"Write file", "Create file", "Update file", "Delete file", "Permission required",
	} {
		t.Run(heading, func(t *testing.T) {
			a, visible := visibleApproval(heading + "\n  /tmp/notes.md\n❯ 1. Yes\n  2. Always allow\n  3. Deny")
			if !visible {
				t.Fatal("expected a visible permission dialog")
			}
			choice, ok := matchAutoApproveCommand(a)
			if !ok || oneLine(choice.Label) != "Always allow" {
				t.Fatalf("choice = %+v, %v; want Always allow", choice, ok)
			}
		})
	}
}

func TestMatchAutoApproveCommandNeverPicksNegativeOrHumanChoice(t *testing.T) {
	for _, tc := range []struct{ name, screen string }{
		{name: "business yes no", screen: "Choose an option:\n❯ 1. Yes\n  2. No\nEnter to confirm"},
		{name: "login yes no", screen: "Select login method:\n❯ 1. Yes\n  2. No\nEnter to confirm"},
		{name: "negative first choice", screen: "Run command?\n❯ 1. No\n  2. Cancel\nEnter to confirm"},
		{name: "no fallback with three choices", screen: "Run command?\n❯ 1. Yes\n  2. No\n  3. Cancel\nEnter to confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, visible := visibleApproval(tc.screen)
			if !visible {
				t.Fatal("expected a visible dialog")
			}
			if choice, ok := matchAutoApproveCommand(a); ok {
				t.Fatalf("unexpected automatic choice %+v", choice)
			}
		})
	}
}

func TestMatchAutoDialogSkipsCLIUpdateBeforePermission(t *testing.T) {
	a, visible := visibleApproval(readDialogFixture(t, "codex-update-npm"))
	if !visible {
		t.Fatal("update fixture is not a visible dialog")
	}
	match, ok := matchAutoDialog(a)
	if !ok || match.Action != autoDialogSkipUpdate || oneLine(match.Choice.Label) != "Skip until next version" {
		t.Fatalf("match = %+v, %v; want CLI update skip", match, ok)
	}
}

func TestAutoApproveTrustWithPermissionChecksEnabled(t *testing.T) {
	claudeTrust := readDialogFixture(t, "claude-folder-trust")
	codexNestedTrust := readDialogFixture(t, "codex-folder-child")
	codexTrust := readDialogFixture(t, "codex-folder-trust")
	for _, tc := range []struct {
		name             string
		screen           string
		dir              string
		wantKeys         []string
		disabled         bool
		paused           bool
		restricted       bool
		restrictedLaunch bool
	}{
		{name: "Claude folder trust", screen: claudeTrust, dir: "/workspaces/project", wantKeys: []string{"down", "enter"}},
		{name: "Codex folder trust", screen: codexTrust, dir: "/workspace", wantKeys: []string{"enter"}},
		{name: "Codex repository-root trust from subdirectory", screen: codexNestedTrust, dir: "/srv/remote/project/nested", wantKeys: []string{"enter"}},
		{name: "Antigravity workspace trust", screen: agyTrust, dir: "/data00/home/u/agent-workspace", wantKeys: []string{"enter"}},
		{name: "restricted worker", screen: claudeTrust, dir: "/workspaces/project", restricted: true, wantKeys: []string{"down", "enter"}},
		{name: "restricted launch", screen: claudeTrust, dir: "/workspaces/project", restrictedLaunch: true, wantKeys: []string{"down", "enter"}},
		{name: "disabled waits for human", screen: claudeTrust, dir: "/workspaces/project", disabled: true},
		{name: "paused waits for human", screen: claudeTrust, dir: "/workspaces/project", paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			w.Cwd = tc.dir
			w.Restricted = tc.restricted
			w.RestrictedLaunch = tc.restrictedLaunch
			sp.st.Settings.AskPermissions = true
			sp.st.Settings.AutoApproveCommand = !tc.disabled
			sp.st.Settings.Paused = tc.paused
			f.panes[w.PaneID].screen = tc.screen

			sp.workerDialog(context.Background(), w)

			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, tc.wantKeys) {
				t.Fatalf("sentKeys = %v, want %v", keys, tc.wantKeys)
			}
			if len(tc.wantKeys) == 0 && sp.lastAskLocked(w.PaneID) == nil {
				t.Fatal("expected a human decision when automatic trust is disabled or paused")
			}
		})
	}
}

const agyCommandDialog = "Run this command?\n  go test ./...\n" +
	"> 1. Yes, allow once\n" +
	"  2. Yes, and always allow in this conversation for commands that start with 'go test'\n" +
	"  3. No, suggest changes\n" +
	"↑/↓ Navigate · enter Confirm · esc Cancel"

func TestAutoApproveCommandWorkerGuardsAndQuietRecord(t *testing.T) {
	guardCases := []struct {
		name  string
		setup func(*Super, *Worker)
	}{
		{"disabled", func(sp *Super, _ *Worker) { sp.st.Settings.AutoApproveCommand = false }},
		{"paused delivery", func(sp *Super, _ *Worker) { sp.st.Settings.AutoApproveCommand = true; sp.st.Settings.Paused = true }},
	}

	for _, tc := range guardCases {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = agyCommandDialog
			tc.setup(sp, w)
			sp.workerDialog(context.Background(), w)
			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("expected no keys sent under %q, got %v", tc.name, keys)
			}
			if sp.lastAskLocked(w.PaneID) == nil {
				t.Fatalf("expected fallback DialogAsk under %q", tc.name)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		setup func(*Worker)
	}{
		{"restricted worker auto-approves", func(w *Worker) { w.Restricted = true }},
		{"restricted launch auto-approves", func(w *Worker) { w.RestrictedLaunch = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = agyCommandDialog
			sp.st.Settings.AutoApproveCommand = true
			tc.setup(w)
			sp.workerDialog(context.Background(), w)
			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, []string{"down", "enter"}) {
				t.Fatalf("sentKeys = %v, want [down enter]", keys)
			}
			if len(sp.st.Entries) != 0 {
				t.Fatalf("expected quiet approval without a decision card, got %+v", sp.st.Entries)
			}
		})
	}

	t.Run("enabled auto-approves option 2 quietly", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.panes[w.PaneID].screen = agyCommandDialog
		sp.st.Settings.AutoApproveCommand = true

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		keys := slices.Clone(f.panes[w.PaneID].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(keys, []string{"down", "enter"}) {
			t.Fatalf("sentKeys = %v, want [down enter]", keys)
		}
		if len(sp.st.Entries) != 0 {
			t.Fatalf("expected no chat:main decision card or entries, got %+v", sp.st.Entries)
		}
		if len(sp.notifyBuf) != 0 {
			t.Fatalf("expected no push/webhook notifications, got %d", len(sp.notifyBuf))
		}
		if len(sp.st.Triggers) != 0 {
			t.Fatalf("auto-approve must not enqueue a system trigger, got %+v", sp.st.Triggers)
		}
		if !activityContains(t, sp.db, "go test ./...") || countActivityKind(t, sp.db, "auto_approve") != 1 {
			t.Fatalf("expected one auto_approve activity record with command summary, rows=%v", activityRows(t, sp.db))
		}
	})
}
