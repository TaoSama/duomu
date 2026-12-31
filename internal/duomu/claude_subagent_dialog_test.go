package duomu

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

const claudeAgentsKeyHint = " tab to amend · ctrl+x ctrl+k twice to stop background agents · esc to cancel"

// subagentDialogScreens is the captured dialog and the ways it varies: which
// agent asks, and how a narrow window cuts the key hint.
func subagentDialogScreens(t *testing.T) map[string]string {
	t.Helper()
	screen := readDialogFixture(t, "claude-subagent-command")
	if !strings.Contains(screen, claudeAgentsKeyHint) {
		t.Fatal("fixture lost its key hint")
	}
	hint := func(rows string) string { return strings.Replace(screen, claudeAgentsKeyHint, rows, 1) }
	from := func(title string) string {
		return strings.Replace(screen, "Bash command · from the Explore agent", title, 1)
	}
	return map[string]string{
		"captured":        screen,
		"general-purpose": from("Bash command · from the general-purpose agent"),
		"custom agent":    from("Bash command · from the code-reviewer agent"),
		"main agent":      from("Bash command"),
		// How Claude cuts the key hint as the window gets narrower.
		"74 columns": hint(" tab to amend · ctrl+x ctrl+k twice to stop background a… · esc to cancel"),
		"44 columns": hint(" tab to amend · ctrl+x ctr… · esc to cancel"),
		"34 columns": hint(" tab to amend · … · esc to cancel"),
		"30 columns": hint(" tab to amen… · esc to cancel"),
		"22 columns": hint(" tab… · esc to cancel"),
	}
}

func TestClaudeSubagentDialogAnswer(t *testing.T) {
	for name, screen := range subagentDialogScreens(t) {
		for choice, keys := range map[string][]string{
			"1": {"enter"}, "Yes": {"enter"}, "2": {"down", "enter"}, "No": {"down", "enter"},
		} {
			t.Run(name+"/"+choice, func(t *testing.T) {
				sp, f, worker, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = true
				pane := f.panes[worker.PaneID]
				pane.screen = screen
				sp.workerDialog(t.Context(), worker)
				entry := sp.lastAskLocked(worker.PaneID)
				if entry == nil || !slices.Equal(entry.Ask.Choices, []string{"Yes", "No"}) || len(pane.sentKeys) != 0 {
					t.Fatalf("card = %+v, keys = %v", entry, pane.sentKeys)
				}
				if resp := foldedDialogAnswer(t, sp, worker.Name, choice, "en"); resp.Code != http.StatusOK ||
					entry.Ask.Done == nil || !slices.Equal(pane.sentKeys, keys) {
					t.Fatalf("answer = %d %s, keys = %v", resp.Code, resp.Body, pane.sentKeys)
				}
			})
		}
	}
}

func TestClaudeSubagentDialogCard(t *testing.T) {
	for name, screen := range subagentDialogScreens(t) {
		t.Run(name, func(t *testing.T) {
			sp, f, worker, _ := decisionTestSuper(t)
			pane := f.panes[worker.PaneID]
			pane.screen = screen
			sig, a := readAsk(t, sp, worker.PaneID)
			if a.Truncated || !strings.Contains(a.Question, "cd /work/project;") || !strings.Contains(a.Question, "can't rule out a dangerous removal") {
				t.Fatalf("card = %+v", a)
			}
			if code, out := decide(t, sp, map[string]any{"pane": worker.PaneID, "sig": sig, "choice": "Yes"}); code != http.StatusOK || !slices.Equal(pane.sentKeys, []string{"enter"}) {
				t.Fatalf("card approval = %d %v, keys = %v", code, out, pane.sentKeys)
			}
		})
	}
}

// A dialog that hides part of the command stays No only with this key hint too.
func TestClaudeFoldedSubagentDialogOnlyTakesNo(t *testing.T) {
	const marker = "\n ↑ 12 more lines\n"
	for name, screen := range subagentDialogScreens(t) {
		body, hint, _ := strings.Cut(screen, "   2. No\n")
		body = body[strings.Index(body, " │  'Get"):] // the top scrolled away
		for side, folded := range map[string]string{
			"marker above": body + "   2. No\n" + marker + strings.TrimLeft(hint, "\n"),
			"marker below": body + "   2. No\n" + strings.TrimRight(hint, "\n") + marker,
		} {
			t.Run(name+"/"+side, func(t *testing.T) {
				sp, f, worker, _ := decisionTestSuper(t)
				sp.st.Settings.AutoApproveCommand = true
				pane := f.panes[worker.PaneID]
				pane.screen = folded
				if a, visible := visibleApproval(folded); !visible || !a.Truncated || a.foldedScreen == "" {
					t.Fatalf("visible = %v, approval = %+v", visible, a)
				}
				sp.workerDialog(t.Context(), worker)
				if resp := foldedDialogAnswer(t, sp, worker.Name, "Yes", "en"); resp.Code != http.StatusConflict || len(pane.sentKeys) != 0 {
					t.Fatalf("approval = %d %s, keys = %v", resp.Code, resp.Body, pane.sentKeys)
				}
				if resp := foldedDialogAnswer(t, sp, worker.Name, "No", "en"); resp.Code != http.StatusOK || !slices.Equal(pane.sentKeys, []string{"down", "enter"}) {
					t.Fatalf("rejection = %d %s, keys = %v", resp.Code, resp.Body, pane.sentKeys)
				}
			})
		}
	}
}

func TestClaudeAgentsKeyHintAboveNewTextIsStale(t *testing.T) {
	for name, screen := range subagentDialogScreens(t) {
		if a, visible := visibleApproval(strings.TrimRight(screen, "\n") + "\n\nA different question follows:\n"); visible {
			t.Fatalf("%s: stale choices became actionable: %+v", name, a)
		}
	}
}

func TestClaudeSubagentDialogInNarrowWindow(t *testing.T) {
	sp, f, worker, _ := decisionTestSuper(t)
	sp.st.Settings.AutoApproveCommand = true
	pane := f.panes[worker.PaneID]
	pane.screen = readDialogFixture(t, "claude-subagent-command-narrow")
	sp.workerDialog(t.Context(), worker)
	if resp := foldedDialogAnswer(t, sp, worker.Name, "No", "en"); resp.Code != http.StatusOK || !slices.Equal(pane.sentKeys, []string{"down", "enter"}) {
		t.Fatalf("rejection = %d %s, keys = %v", resp.Code, resp.Body, pane.sentKeys)
	}
}

func TestClaudeKeyHint(t *testing.T) {
	for row, want := range map[string][2]bool{
		"tab to amend · esc to cancel": {true, false},
		claudeAgentsKeyHint:            {true, true},
		"ctrl+x ctrl+k twice to stop background agents · esc to cancel": {true, true},
		"tab to amen… · esc to cancel":                                  {true, true},
		"tab to delete · esc to cancel":                                 {false, false},
		"rm -rf… · esc to cancel":                                       {false, false},
		"ctrl+x ctrl+k twice to stop background agents":                 {false, false},
	} {
		if ok, agents := claudeKeyHint(row); [2]bool{ok, agents} != want {
			t.Errorf("%q = %v %v, want %v", row, ok, agents, want)
		}
	}
}
