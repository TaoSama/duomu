package duomu

import (
	"os"
	"path/filepath"
	"slices"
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
