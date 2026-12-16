package duomu

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Plain-text pane captures and the Codex 0.172.0 renderer snapshot for a nested Git directory.
func readDialogFixture(t *testing.T, fixture string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", fixture+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestCLIDialogFixtures(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		choices []string
		dir     string
	}{
		{"claude-folder-trust", []string{"No, exit", "Yes, I trust this folder"}, "/workspaces/project"},
		{"codex-folder-trust", []string{"Trust and continue", "Back to Agent Command Center"}, "/workspace"},
		{"agy-login", []string{"Google OAuth", "Use a Google Cloud project"}, ""},
		{"codex-folder-child", []string{"Trust and continue", "Back to Agent Command Center"}, "/srv/remote/project"},
		{"codex-update-npm", []string{"Update now (runs `npm install -g @openai/codex`)", "Skip", "Skip until next version"}, ""},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			dialog, visible := visibleApproval(readDialogFixture(t, tc.fixture))
			if !visible || !slices.Equal(choiceLabels(dialog), tc.choices) || trustDialogDir(dialog) != tc.dir {
				t.Fatalf("dialog choices=%v trustDir=%q visible=%v", choiceLabels(dialog), trustDialogDir(dialog), visible)
			}
		})
	}
}

func TestTrustDialogQuestionIgnoresEarlierTerminalText(t *testing.T) {
	// Only the text after the current heading can identify the trust menu.
	question := "Do you trust the contents of this project?\n" +
		"Accessing workspace:\n/workspaces/project\n\nQuick safety check: Is this a project you trust?"
	if dir := trustDialogDir(Approval{Question: question}); dir != "/workspaces/project" {
		t.Fatalf("Claude trust directory = %q", dir)
	}
}

func TestTrustDialogRootMarkerUsesOriginalStringOffsets(t *testing.T) {
	question := "Folder access\n/workspace\nİ APPLY TO THE REPOSITORY ROOT:\n/srv/remote/project\nTrust this folder?"
	if dir := trustDialogDir(Approval{Question: question}); dir != "/srv/remote/project" {
		t.Fatalf("repository root = %q", dir)
	}
}

func TestCodexNewTrustDialogStripsAnimatedBannerAndParsesDir(t *testing.T) {
	frame1 := strings.Join([]string{
		"   ___  ___  ___  _____  __",
		"  / __|/ _ \\|   \\| __\\ \\/ /",
		" | (__| (_) | |) | _| >  < ",
		"  \\___|\\___/|___/|___/_/\\_\\",
		"      · · · frame 1 · · ·  ",
		"Welcome to Codex, OpenAI's command-line coding agent",
		"",
		"> You are in /workspaces/sample-repo",
		"",
		"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.",
		"",
		"› 1. Yes, continue",
		"  2. No, quit",
		"",
		"  Press enter to continue",
	}, "\n")
	frame2 := strings.Join([]string{
		"  ####  ####  ####  ##### # #",
		"  #     #  #  #  #  #      # ",
		"  #     #  #  #  #  ####  # #",
		"  ####  ####  ####  ##### # #",
		"      * * * frame 2 * * *    ",
		"Welcome to Codex, OpenAI's command-line coding agent",
		"",
		"> You are in /workspaces/sample-repo",
		"",
		"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.",
		"",
		"› 1. Yes, continue",
		"  2. No, quit",
		"",
		"  Press enter to continue",
	}, "\n")

	a1, ok1 := visibleApproval(frame1)
	a2, ok2 := visibleApproval(frame2)
	if !ok1 || !ok2 {
		t.Fatalf("expected visible approvals, got ok1=%v ok2=%v", ok1, ok2)
	}
	if strings.Contains(a1.Question, "frame 1") || strings.Contains(a2.Question, "frame 2") {
		t.Fatalf("animated banner leaked into question:\nq1=%q\nq2=%q", a1.Question, a2.Question)
	}
	if askSig(a1) != askSig(a2) {
		t.Fatalf("signature drifted across animation frames: %q vs %q\nq1=%q\nq2=%q", askSig(a1), askSig(a2), a1.Question, a2.Question)
	}
	if dir := trustDialogDir(a1); dir != "/workspaces/sample-repo" {
		t.Fatalf("trustDialogDir = %q, want /workspaces/sample-repo", dir)
	}
	if !isTrustDialog(a1) {
		t.Fatalf("isTrustDialog = false for new Codex trust dialog (choices=%+v)", a1.Choices)
	}

	wrapped := strings.Join([]string{
		"Welcome to Codex, OpenAI's command-line coding agent",
		"",
		"> You are in /workspaces/very-long-directory-name-0123456789/aaaaaaaaaaaaaaaaaaa",
		"  bbbb/project",
		"",
		"  Do you trust the contents of this directory? Working with untrusted contents.",
		"",
		"› 1. Yes, continue",
		"  2. No, quit",
	}, "\n")
	aw, okw := visibleApproval(wrapped)
	if !okw {
		t.Fatal("wrapped Codex trust dialog not visible")
	}
	wantWrapped := "/workspaces/very-long-directory-name-0123456789/aaaaaaaaaaaaaaaaaaabbbb/project"
	if cands := trustDialogDirs(aw); !slices.Contains(cands, wantWrapped) {
		t.Fatalf("wrapped trustDialogDirs = %v, want candidate %q", cands, wantWrapped)
	}
}
