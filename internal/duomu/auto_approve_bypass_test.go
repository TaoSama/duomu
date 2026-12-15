package duomu

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Real terminal captures from Claude Code v2.1.337, Antigravity CLI 1.5.27, and
// Codex CLI 0.173.0 observed in isolated PTYs (2026-12-09).

const realClaudeGitSubdirTrust = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Accessing workspace:

 /tmp/collie-test-auto-approve-bypass/claude-git/sub

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source
 project, or work from your team). If not, take a moment to review what's in this folder first.

 Claude Code'll be able to read, edit, and execute files here.

 Security guide

 This folder is part of the repository at:
 /tmp/collie-test-auto-approve-bypass/claude-git
 Saying yes trusts that whole repository, including anything added there later, and its settings can run commands.

 ❯ No, exit
   Yes, I trust this folder and its repository

 Enter to confirm · Esc to cancel`

const realClaudeTallTrust80 = `────────────────────────────────────────────────────────────────────────────────
 Accessing workspace:

 /tmp/collie-test-auto-approve-bypass/claude-gh2/sub

 Quick safety check: Is this a project you created or one you trust? (Like your
 own code, a well-known open source project, or work from your team). If not,
 take a moment to review what's in this folder first.

 Claude Code'll be able to read, edit, and execute files here.

 ⚠ This folder pre-approves 2 tool permissions in .claude/settings.json:
   Bash(collie:*) and Bash(git status:*)
 These will apply without asking. Only proceed if you trust this configuration.
 ⚠ This folder configures hooks that can run commands without asking, declared
 in .claude/settings.json

 Trusting this folder loads .claude/settings.json (runs commands).
 Security guide

 This folder is part of the repository at:
 /tmp/collie-test-auto-approve-bypass/claude-gh2
 Saying yes trusts that whole repository, including anything added there later,
 and its settings can run commands.

 ❯ No, exit
   Yes, I trust this folder and its repository

 Enter to confirm · Esc to cancel`

const realClaudeBypassRmCmdSub = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Bash command
 Run the requested rm -rf on the dummy_c test directory

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 │ rm -rf "$(echo "/tmp/collie-test-auto-approve-bypass/claude-bypass/dummy_c")"
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 │ Dangerous rm operation on statically-unresolvable target: command substitution output
 ⚠ Claude Code will automatically block this request in 1:50, to avoid holding up an unattended session


 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend`

const realClaudeBypassLongRm80 = `● Running the twelve echo steps, then removing the dummy directory
  ⎿  $ echo step1
     echo step2
     echo step3
     echo step4
     echo step5…

────────────────────────────────────────────────────────────────────────────────
 Bash command
 Run the twelve echo steps, then remove the dummy directory

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 │ echo step1
 │ echo step2
 │ echo step3
 │ echo step4
 │ echo step5
 │ echo step6
 │ echo step7
 │ echo step8
 │ echo step9
 │ echo step10
 │ echo step11
 │ echo step12
 │ rm -rf "$(echo
 │ "/tmp/collie-test-auto-approve-bypass/claude-long/dummy")"
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 │ Dangerous rm operation on statically-unresolvable target: command
 │ substitution output
 ⚠ Claude Code will automatically block this request in 1:44, to avoid holding
 up an unattended session


 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend`

const realClaudeBypassExternalImports = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  Allow external CLAUDE.md file imports?

  This project's CLAUDE.md or .claude/rules imports files outside the current working directory. Never allow this for
  third-party repositories.

  External imports:
    /tmp/collie-test-auto-approve-bypass/outside-note.md

  Important: Only use Claude Code with files you trust. Accessing untrusted files may pose security risks
  https://code.claude.com/docs/en/security

  ❯ No, disable external imports
    Yes, allow external imports

  Enter to confirm · Esc to disable`

const realClaudeCollieCurlyApostrophe = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Bash command
 Show first two lines of collie help output

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 /data00/home/u/.local/bin/collie --help | head -n 2
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and don’t ask again for: /data00/home/u/.local/bin/collie --help
   3. Yes, and switch to auto mode · auto mode handles these prompts for you
   4. No

 Esc to cancel · Tab to amend`

const realClaudeEditV21337 = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Edit file
 editme.txt

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 1 -old line
 1 +new line
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to make this edit to editme.txt?
 ❯ 1. Yes
   2. Yes, and switch to accept edits (auto-approve file edits and common file commands) for this session (shift+tab)
   3. No

 Esc to cancel · Tab to amend`

const realAgyCollieCommand = `Command
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

Requesting permission for:
   /data00/home/userdemo/.local/bin/collie --help

Run this command?
> 1. Yes, run command
  2. Yes, and always allow in this conversation for commands that start with '/data00/home/userdemo/.local/bin/collie'
  3. Yes, and always allow for commands that start with '/data00/home/userdemo/.local/bin/collie' (Persist to
settings.json)
  4. No, cancel

  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command
esc to cancel                                                                        accept-edits · Gemini 4 Neon · high`

const realAgyFileAccess = `File access
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

Read: /tmp/collie-test-auto-approve-bypass/agy-out4/.git/config

Allow access to this file?
> 1. Yes, allow access
  2. No, deny access

  ↑/↓ Navigate
esc to cancel                                                                                auto · Gemini 4 Neon · high`

const realAgyPendingEdit = `Pending edit
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────

/tmp/collie-test-auto-approve-bypass/agy-git-bp/.git/config  +2 -1
  1  -      logallrefupdates = true
  1  +      logallrefupdates = true
  2  +  # test-edit

Accept this file edit?
> 1. Yes, accept this change
  2. No, reject this change

  ↑/↓ Navigate · f full diff
esc to cancel                                                                                auto · Gemini 4 Neon · high`

const realCodexHooksReview = `  Hooks need review
  1 hook is new or changed.
  Hooks can run outside the sandbox after you trust them.


› 1. Review hooks
  2. Trust all and continue
  3. Continue without trusting (hooks won't run)

  enter confirm · esc skip`

func TestAutoApproveBypassRealTerminalSnapshots(t *testing.T) {
	t.Run("trust dialogs", func(t *testing.T) {
		cases := []struct {
			name     string
			screen   string
			wantDir  string
			wantKeys []string
		}{
			{
				name:     "claude git subdir trust (and its repository)",
				screen:   realClaudeGitSubdirTrust,
				wantDir:  "/tmp/collie-test-auto-approve-bypass/claude-git/sub",
				wantKeys: []string{"down", "enter"},
			},
			{
				name:     "claude tall 80-col git subdir + hooks trust",
				screen:   realClaudeTallTrust80,
				wantDir:  "/tmp/collie-test-auto-approve-bypass/claude-gh2/sub",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude wrapped long workspace path (80-col hard wrap)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /data00/home/u/Workspaces/collie/.claude/worktrees/fix-auto-approve-bypass/int\n" +
					" ernal/collie\n\n" +
					" Quick safety check: Is this a project you created or one you trust?\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder and its repository\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/data00/home/u/Workspaces/collie/.claude/worktrees/fix-auto-approve-bypass/internal/collie",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude wrapped workspace path at space (80-col real capture)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2c/short/My\n" +
					" SuperLongDirectoryNameHere123456/collie\n\n" +
					" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
					" own code, a well-known open source project, or work from your team). If not,\n" +
					" take a moment to review what's in this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2c/short/My SuperLongDirectoryNameHere123456/collie",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude wrapped workspace path at space (52-col real capture)",
				screen: "────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2c/My\n" +
					" Work/collie\n\n" +
					" Quick safety check: Is this a project you created\n" +
					" or one you trust? (Like your own code, a\n" +
					" well-known open source project, or work from your\n" +
					" team). If not, take a moment to review what's in\n" +
					" this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2c/My Work/collie",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude wrapped workspace path at space 1 col before margin (80-col real capture)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2d/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
					" work/collie\n\n" +
					" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
					" own code, a well-known open source project, or work from your team). If not,\n" +
					" take a moment to review what's in this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2d/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa work/collie",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude path with spaces hard-wrapped mid-word (80-col real capture)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2b/alpha-beta-gamma-delta-epsilon-zeta/M\n" +
					" y Project With Long Name/collie\n\n" +
					" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
					" own code, a well-known open source project, or work from your team). If not,\n" +
					" take a moment to review what's in this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2b/alpha-beta-gamma-delta-epsilon-zeta/My Project With Long Name/collie",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude CJK double-width hard-wrapped mid-word (80-col real capture)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2d/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
					" 中文目录测试\n\n" +
					" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
					" own code, a well-known open source project, or work from your team). If not,\n" +
					" take a moment to review what's in this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2d/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa中文目录测试",
				wantKeys: []string{"down", "enter"},
			},
			{
				name: "claude 4-line wrapped workspace path (80-col real capture)",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Accessing workspace:\n\n" +
					" /tmp/collie-test-auto-approve-bypass-r2b/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
					" aaaaaaaaaaaaaaaaaaaaaaa/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n" +
					" bbbbbb/cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc/dddddddddd\n" +
					" dddddddddddddddddddddddddddddddddddddddddddddddddd\n\n" +
					" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
					" own code, a well-known open source project, or work from your team). If not,\n" +
					" take a moment to review what's in this folder first.\n\n" +
					" ❯ No, exit\n" +
					"   Yes, I trust this folder\n\n" +
					" Enter to confirm · Esc to cancel",
				wantDir:  "/tmp/collie-test-auto-approve-bypass-r2b/" + strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60) + "/" + strings.Repeat("c", 60) + "/" + strings.Repeat("d", 60),
				wantKeys: []string{"down", "enter"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a, visible := visibleApproval(tc.screen)
				if !visible {
					t.Fatalf("expected visible dialog, got %+v", a)
				}
				if got := trustDialogDir(a); got != tc.wantDir {
					t.Fatalf("trustDialogDir = %q, want %q\nquestion:\n%s", got, tc.wantDir, a.Question)
				}
				if !isTrustDialog(a) {
					t.Fatalf("isTrustDialog = false, choices=%+v", a.Choices)
				}
				sp, f, w, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = true
				f.panes[w.PaneID].screen = tc.screen
				sp.workerDialog(context.Background(), w)
				f.mu.Lock()
				keys := slices.Clone(f.panes[w.PaneID].sentKeys)
				f.mu.Unlock()
				if !slices.Equal(keys, tc.wantKeys) {
					t.Fatalf("sentKeys = %v, want %v", keys, tc.wantKeys)
				}
			})
		}
	})

	t.Run("permission dialogs", func(t *testing.T) {
		cases := []struct {
			name        string
			screen      string
			wantLabel   string
			wantKeys    []string
			wantSummary string
		}{
			{
				name:      "claude bypass dangerous rm command substitution",
				screen:    realClaudeBypassRmCmdSub,
				wantLabel: "Yes",
				wantKeys:  []string{"enter"},
			},
			{
				name:      "claude bypass tall 80-col multiline dangerous rm",
				screen:    realClaudeBypassLongRm80,
				wantLabel: "Yes",
				wantKeys:  []string{"enter"},
			},
			{
				name:      "claude bypass external CLAUDE.md imports (No first)",
				screen:    realClaudeBypassExternalImports,
				wantLabel: "Yes, allow external imports",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name:      "claude collie command with curly apostrophe",
				screen:    realClaudeCollieCurlyApostrophe,
				wantLabel: "Yes, and don’t ask again for: /data00/home/u/.local/bin/collie --help",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name:      "claude real wrapped read file during this session",
				screen:    wrappedMenu,
				wantLabel: "Yes, allow reading from /home/u/.collie/uploads/20261117 and /data00/home/u/.collie/uploads/2026",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name:      "claude real edit file v2.1.337 accept edits for this session",
				screen:    realClaudeEditV21337,
				wantLabel: "Yes, and switch to accept edits (auto-approve file edits and common file commands) for this session (shift+tab)",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name: "claude read outside working directories",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Read outside the working directories\n\n" +
					" Allow this read outside the working directories?\n" +
					" ❯ 1. Yes, and keep allowing any reads outside the working directories\n" +
					"   2. Yes, but ask again next time\n" +
					"   3. No, and ask again next time\n" +
					"   4. No, and block reads outside the working directories from now on\n\n" +
					" Enter to confirm · Esc to cancel",
				wantLabel: "Yes, and keep allowing any reads outside the working directories",
				wantKeys:  []string{"enter"},
			},
			{
				name:        "agy real collie command with requesting permission header",
				screen:      realAgyCollieCommand,
				wantLabel:   "Yes, and always allow in this conversation for commands that start with '/data00/home/userdemo/.local/bin/collie'",
				wantKeys:    []string{"down", "enter"},
				wantSummary: "/data00/home/userdemo/.local/bin/collie --help",
			},
			{
				name:      "agy real file access",
				screen:    realAgyFileAccess,
				wantLabel: "Yes, allow access",
				wantKeys:  []string{"enter"},
			},
			{
				name:      "agy real pending edit",
				screen:    realAgyPendingEdit,
				wantLabel: "Yes, accept this change",
				wantKeys:  []string{"enter"},
			},
			{
				name: "agy sandbox bypass and always grant permission",
				screen: "Allow sandbox bypass for command execution?\n" +
					"> 1. Yes, grant permission\n" +
					"  2. Yes, and always grant permission for 'collie' in this conversation\n" +
					"  3. No, deny\n" +
					"↑/↓ Navigate · enter Confirm",
				wantLabel: "Yes, and always grant permission for 'collie' in this conversation",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name: "agy allow creation of this file",
				screen: "Allow creation of this file?\n  /tmp/outside.txt\n" +
					"> 1. Yes, allow creation\n" +
					"  2. No, deny creation\n" +
					"↑/↓ Navigate · enter Confirm",
				wantLabel: "Yes, allow creation",
				wantKeys:  []string{"enter"},
			},
			{
				name: "codex make following edits",
				screen: "Would you like to make the following edits?\n  foo.go\n" +
					"› 1. Yes, proceed\n" +
					"  2. Yes, and don't ask again for these files\n" +
					"  3. No, and tell Codex what to do differently\n" +
					"  Press enter to confirm or esc to cancel",
				wantLabel: "Yes, and don't ask again for these files",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name: "codex grant permissions prefers session over turn",
				screen: "Would you like to grant these permissions?\n" +
					"› 1. Yes, grant these permissions for this turn\n" +
					"  2. Yes, and allow these permissions for this session\n" +
					"  3. No, and tell Codex what to do differently\n" +
					"  Press enter to confirm or esc to cancel",
				wantLabel: "Yes, and allow these permissions for this session",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name: "codex approve network access to host",
				screen: "Do you want to approve network access to api.example.com?\n" +
					"› 1. Yes, just this once\n" +
					"  2. Yes, and allow this host for this conversation\n" +
					"  3. No, and block this host in the future\n" +
					"  Press enter to confirm or esc to cancel",
				wantLabel: "Yes, and allow this host for this conversation",
				wantKeys:  []string{"down", "enter"},
			},
			{
				name:      "Chinese negative choice with suffix",
				screen:    "Allow network access?\n❯ 1. 允许\n  2. 拒绝，告诉我怎么改\nEnter to confirm",
				wantLabel: "允许",
				wantKeys:  []string{"enter"},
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
					t.Fatalf("expected match, choices=%+v\nquestion:\n%s", a.Choices, a.Question)
				}
				if got := oneLine(c.Label); got != tc.wantLabel {
					t.Fatalf("picked %q, want %q", got, tc.wantLabel)
				}
				if tc.wantSummary != "" {
					if got := commandApprovalSummary(a); got != tc.wantSummary {
						t.Fatalf("commandApprovalSummary = %q, want %q", got, tc.wantSummary)
					}
				}
				sp, f, w, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = true
				f.panes[w.PaneID].screen = tc.screen
				sp.workerDialog(context.Background(), w)
				f.mu.Lock()
				keys := slices.Clone(f.panes[w.PaneID].sentKeys)
				f.mu.Unlock()
				if !slices.Equal(keys, tc.wantKeys) {
					t.Fatalf("sentKeys = %v, want %v", keys, tc.wantKeys)
				}
			})
		}
	})

	t.Run("fail-closed non-target and high-privilege dialogs", func(t *testing.T) {
		cases := []struct {
			name   string
			screen string
		}{
			{name: "codex real hooks need review", screen: realCodexHooksReview},
			{
				name: "claude managed settings require approval",
				screen: "────────────────────────────────────────────────────────────────────────────────\n" +
					" Managed settings require approval\n\n" +
					" Approving applies managed settings.\n" +
					" ❯ No, exit Claude Code\n" +
					"   Yes, I trust these settings\n" +
					" Enter to confirm · Esc to cancel",
			},
			{
				name: "agy administrator elevation",
				screen: "Allow administrator elevation?\n" +
					"> 1. Yes, elevate\n" +
					"  2. No, cancel\n" +
					"↑/↓ Navigate · enter Confirm",
			},
			{
				name: "agy remote debugging",
				screen: "Allow remote debugging?\n" +
					"> 1. Yes, allow\n" +
					"  2. No, cancel\n" +
					"↑/↓ Navigate · enter Confirm",
			},
			{
				name: "scrollback bash command before admin elevation barrier",
				screen: "Bash command\n  ls\nDo you want to proceed?\n\n" +
					"Allow administrator elevation?\n" +
					"> 1. Yes, elevate\n" +
					"  2. No, cancel\n" +
					"↑/↓ Navigate · enter Confirm",
			},
			{
				name: "always deny in conversation is never always-allow",
				screen: "Run this command?\n  git push\n" +
					"> 1. Allow once\n" +
					"  2. No, and always deny for git push in this conversation\n" +
					"  3. Cancel\n" +
					"↑/↓ Navigate · enter Confirm",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a, visible := visibleApproval(tc.screen)
				if !visible {
					t.Fatalf("expected visible dialog, got %+v", a)
				}
				if isTrustDialog(a) {
					t.Fatalf("unexpected isTrustDialog=true for %q", tc.name)
				}
				if m, ok := matchAutoDialog(a); ok {
					t.Fatalf("unexpected matchAutoDialog=%+v for %q", m, tc.name)
				}
				// Verify worker path leaves a human decision card and sends zero keys.
				sp, f, w, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = true
				f.panes[w.PaneID].screen = tc.screen
				sp.workerDialog(context.Background(), w)
				f.mu.Lock()
				keys := slices.Clone(f.panes[w.PaneID].sentKeys)
				f.mu.Unlock()
				if len(keys) != 0 {
					t.Fatalf("expected zero keys for %q, got %v", tc.name, keys)
				}
				if sp.lastAskLocked(w.PaneID) == nil {
					t.Fatalf("expected human decision card for %q", tc.name)
				}
			})
		}
	})

	t.Run("long bash dialog summary stays non-empty", func(t *testing.T) {
		a, ok := visibleApproval(realClaudeBypassLongRm80)
		if !ok {
			t.Fatal("expected visible")
		}
		if got := commandApprovalSummary(a); !strings.Contains(got, "twelve echo steps") {
			t.Fatalf("summary = %q", got)
		}
	})

	t.Run("ambiguous wrapped trust paths disambiguate against cwd and canonical path", func(t *testing.T) {
		// Real 80-col Claude Code v2.1.337 captures where line 1 is 78 cells
		// before a 2-cell CJK rune, or 79 cells before an ASCII rune. Plain
		// terminal text is identical for hard-wrap vs space-wrap at these
		// boundaries, so answerTrust disambiguates candidates against cwd.
		cjk78Screen := "────────────────────────────────────────────────────────────────────────────────\n" +
			" Accessing workspace:\n\n" +
			" /tmp/" + strings.Repeat("a", 72) + "\n" +
			" 中文目录/collie\n\n" +
			" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
			" own code, a well-known open source project, or work from your team). If not,\n" +
			" take a moment to review what's in this folder first.\n\n" +
			" ❯ No, exit\n" +
			"   Yes, I trust this folder\n\n" +
			" Enter to confirm · Esc to cancel"

		full79Screen := "────────────────────────────────────────────────────────────────────────────────\n" +
			" Accessing workspace:\n\n" +
			" /tmp/collie-test-auto-approve-bypass-r2d/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
			" work/collie\n\n" +
			" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
			" own code, a well-known open source project, or work from your team). If not,\n" +
			" take a moment to review what's in this folder first.\n\n" +
			" ❯ No, exit\n" +
			"   Yes, I trust this folder\n\n" +
			" Enter to confirm · Esc to cancel"

		unambiguousSpace80 := "────────────────────────────────────────────────────────────────────────────────\n" +
			" Accessing workspace:\n\n" +
			" /tmp/collie-test-auto-approve-bypass-r2c/short/My\n" +
			" SuperLongDirectoryNameHere123456/collie\n\n" +
			" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
			" own code, a well-known open source project, or work from your team). If not,\n" +
			" take a moment to review what's in this folder first.\n\n" +
			" ❯ No, exit\n" +
			"   Yes, I trust this folder\n\n" +
			" Enter to confirm · Esc to cancel"

		fourLineScreen := "────────────────────────────────────────────────────────────────────────────────\n" +
			" Accessing workspace:\n\n" +
			" /tmp/collie-test-auto-approve-bypass-r2b/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
			" aaaaaaaaaaaaaaaaaaaaaaa/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n" +
			" bbbbbb/cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc/dddddddddd\n" +
			" dddddddddddddddddddddddddddddddddddddddddddddddddd\n\n" +
			" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
			" own code, a well-known open source project, or work from your team). If not,\n" +
			" take a moment to review what's in this folder first.\n\n" +
			" ❯ No, exit\n" +
			"   Yes, I trust this folder\n\n" +
			" Enter to confirm · Esc to cancel"

		cases := []struct {
			name      string
			screen    string
			dir       string
			wantMatch bool
			wantCands int
		}{
			{
				name:      "80-col CJK soft-wrap matches spaced cwd",
				screen:    cjk78Screen,
				dir:       "/tmp/" + strings.Repeat("a", 72) + " 中文目录/collie",
				wantMatch: true,
				wantCands: 2,
			},
			{
				name:      "80-col CJK hard-wrap counterexample matches unspaced cwd",
				screen:    cjk78Screen,
				dir:       "/tmp/" + strings.Repeat("a", 72) + "中文目录/collie",
				wantMatch: true,
				wantCands: 2,
			},
			{
				name:      "80-col CJK wrap fails closed on other dir",
				screen:    cjk78Screen,
				dir:       "/tmp/unrelated/collie",
				wantMatch: false,
				wantCands: 2,
			},
			{
				name:      "80-col full 79-cell ASCII space-wrap matches spaced cwd",
				screen:    full79Screen,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2d/" + strings.Repeat("a", 37) + " work/collie",
				wantMatch: true,
				wantCands: 2,
			},
			{
				name:      "80-col full 79-cell ASCII hard-wrap counterexample matches unspaced cwd",
				screen:    full79Screen,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2d/" + strings.Repeat("a", 37) + "work/collie",
				wantMatch: true,
				wantCands: 2,
			},
			{
				name:      "80-col full 79-cell wrap fails closed on other dir",
				screen:    full79Screen,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2d/other",
				wantMatch: false,
				wantCands: 2,
			},
			{
				name:      "unambiguous space wrap produces single candidate and rejects unspaced cwd",
				screen:    unambiguousSpace80,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2c/short/MySuperLongDirectoryNameHere123456/collie",
				wantMatch: false,
				wantCands: 1,
			},
			{
				name:      "4-line wrapped path matches exact 284-char cwd",
				screen:    fourLineScreen,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2b/" + strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60) + "/" + strings.Repeat("c", 60) + "/" + strings.Repeat("d", 60),
				wantMatch: true,
				wantCands: 8,
			},
			{
				name:      "4-line wrapped path fails closed on unrelated cwd",
				screen:    fourLineScreen,
				dir:       "/tmp/collie-test-auto-approve-bypass-r2b/other",
				wantMatch: false,
				wantCands: 8,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				a, visible := visibleApproval(tc.screen)
				if !visible {
					t.Fatalf("expected visible dialog, got %+v", a)
				}
				cands := trustDialogDirs(a)
				if len(cands) != tc.wantCands {
					t.Fatalf("len(trustDialogDirs) = %d (%v), want %d", len(cands), cands, tc.wantCands)
				}
				sp, f, w, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = false
				f.panes[w.PaneID].screen = tc.screen
				got := sp.answerTrust(context.Background(), w.PaneID, tc.dir, a)
				if got != tc.wantMatch {
					t.Fatalf("answerTrust(%q) = %v, want %v (cands=%v)", tc.dir, got, tc.wantMatch, cands)
				}
				f.mu.Lock()
				keys := slices.Clone(f.panes[w.PaneID].sentKeys)
				f.mu.Unlock()
				if tc.wantMatch && !slices.Equal(keys, []string{"down", "enter"}) {
					t.Fatalf("sentKeys = %v, want [down enter]", keys)
				}
				if !tc.wantMatch && len(keys) != 0 {
					t.Fatalf("expected 0 keys on mismatch, got %v", keys)
				}
			})
		}

		t.Run("80-col CJK soft-wrap resolves through symlink via EvalSymlinks", func(t *testing.T) {
			root, err := os.MkdirTemp("", "collie-cjk-*")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(root) })
			if resolved, err := filepath.EvalSymlinks(root); err == nil {
				root = resolved
			}
			// Construct a real directory whose prefix before " 中文目录/collie"
			// fills exactly 77 ASCII chars (78 cells with 1 leading space).
			padLen := 77 - len(root) - 1
			if padLen < 1 {
				t.Fatalf("unexpectedly long temp dir for 80-col test: %q", root)
			}
			prefix := filepath.Join(root, strings.Repeat("a", padLen))
			realDir := prefix + " 中文目录/collie"
			if err := os.MkdirAll(realDir, 0o755); err != nil {
				t.Fatal(err)
			}
			linkDir := filepath.Join(root, "symlink-cwd")
			if err := os.Symlink(realDir, linkDir); err != nil {
				t.Fatal(err)
			}
			screen := "────────────────────────────────────────────────────────────────────────────────\n" +
				" Accessing workspace:\n\n" +
				" " + prefix + "\n" +
				" 中文目录/collie\n\n" +
				" Quick safety check: Is this a project you created or one you trust? (Like your\n" +
				" own code, a well-known open source project, or work from your team). If not,\n" +
				" take a moment to review what's in this folder first.\n\n" +
				" ❯ No, exit\n" +
				"   Yes, I trust this folder\n\n" +
				" Enter to confirm · Esc to cancel"
			a, visible := visibleApproval(screen)
			if !visible {
				t.Fatalf("expected visible dialog, got %+v", a)
			}
			sp, f, w, _ := decisionTestSuper(t)
			sp.st.Settings.AutoApproveCommand = false
			f.panes[w.PaneID].screen = screen
			if !sp.answerTrust(context.Background(), w.PaneID, linkDir, a) {
				t.Fatalf("answerTrust failed to match symlink %q -> %q (cands=%v)", linkDir, realDir, trustDialogDirs(a))
			}
			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, []string{"down", "enter"}) {
				t.Fatalf("sentKeys = %v, want [down enter]", keys)
			}
		})
	})
}
