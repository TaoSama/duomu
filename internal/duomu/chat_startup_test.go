package duomu

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStartupIssue(t *testing.T) {
	tests := []struct {
		name, screen, want string
	}{
		{"login menu", "Select login method:\n  1. Anthropic account\n  2. API key", "login"},
		{"login failure", "  ⎿  Not logged in · Please run /login\n❯", "login"},
		{"conversation login failure", "⎿ Failed to start a conversation: Not logged in, please run /login", "login"},
		{"conversation payload too large", "⚠ Send Message Error\n  ⎿  Failed to start a conversation: HTTP 413 Payload Too Large", "error"},
		{"conversation bad gateway", "⚠ Send Message Error\n  ⎿  Failed to start a conversation: API error 502 bad gateway", "error"},
		{"conversation rate limit", "⚠ Send Message Error\n  ⎿  Failed to start a conversation: 429 Too Many Requests", "error"},
		{"folder trust", trustDialog, "trust"},
		{"invalid flag", "❯ claude --bad-flag\nerror: unknown option '--bad-flag'\n❯", "error"},
		{"missing command", "zsh: command not found: claude\n❯", "error"},
		{"localized missing command", "zsh: 未找到命令： example-cli\n% ", "error"},
		{"empty conversation", "Send Message Error\n  ⎿ Failed to start a conversation: backend returned an empty conversation id", "error"},
		{"normal startup", idleClaude, ""},
		{"plain shell", "alex@example:~/project$ \n", ""},
		{"echoed login", `❯ echo "Not logged in · Please run /login"`, ""},
		{"echoed trust", `❯ echo "Trust this folder?"`, ""},
		{"host prompt echo", `alex@example:~/project$ printf "No conversation found with session ID: fake"`, ""},
		{"bare echo", `echo "Invalid API key · Please run /login"`, ""},
		{"TUI apostrophe before login", "❯ Fix the user's login bug\n  ⎿  Not logged in · Please run /login", "login"},
		{"TUI contraction before startup error", "❯ 1. Yes, don't ask again\n  ⎿  Failed to start a conversation: API error 502 bad gateway", "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := startupIssue(tt.screen); got != tt.want {
				t.Fatalf("startupIssue() = %q, want %q\nscreen:\n%s", got, tt.want, tt.screen)
			}
		})
	}
}

func TestStartupIssueIgnoresMultilineCommandArguments(t *testing.T) {
	screen := "❯ claude --append-system-prompt \"first line for user's login\n" +
		"Not logged in · Please run /login\n" +
		"No conversation found with session ID: fake\n" +
		"last line\"\n"
	if got := startupIssue(screen); got != "" {
		t.Fatalf("quoted launch arguments produced %q", got)
	}
	realFailure := screen + "zsh: command not found: claude\n"
	if got := startupIssue(realFailure); got != "error" {
		t.Fatalf("real failure after launch command = %q, want error", got)
	}

	continued := "❯ claude \\\n  --append-system-prompt \"Trust this folder?\"\n"
	if got := startupIssue(continued); got != "" {
		t.Fatalf("continued launch command produced %q", got)
	}
}

func TestStartupIssuePrefersLoginOverOtherVisibleOutput(t *testing.T) {
	screen := "Select login method:\n  1. Account\nerror: unknown option '--old'\n"
	if got := startupIssue(screen); got != "login" {
		t.Fatalf("startupIssue() = %q, want login", got)
	}
}

func TestChatStreamReportsStartupIssue(t *testing.T) {
	s, f, pane := chatServer(t, 0, "")
	f.panes[pane].screen = "Select login method:\n  1. Account\n"
	evs := paneChatEvents(t, s, pane, 1500*time.Millisecond)
	if !slices.Contains(evs, `startup {"kind":"login"}`) {
		t.Fatalf("chat events missing startup diagnosis: %v", evs)
	}
	if strings.Contains(strings.Join(evs, "\n"), "Select login method") {
		t.Fatalf("startup diagnosis leaked terminal text: %v", evs)
	}
}

func TestChatStreamReportsStartupIssueWithEmptyTranscript(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	path := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.panes[pane].log, f.panes[pane].sessionPath = path, true
	f.panes[pane].screen = "Select login method:\n  1. Account\n"
	evs := paneChatEvents(t, s, pane, 1500*time.Millisecond)
	if !slices.Contains(evs, `startup {"kind":"login"}`) {
		t.Fatalf("empty transcript did not report startup diagnosis: %v", evs)
	}
	if slices.Contains(evs, "log") {
		t.Fatalf("structured empty transcript unexpectedly fell back to raw terminal logs: %v", evs)
	}
}
