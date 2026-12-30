package duomu

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updatePrompts = flag.Bool("update-prompts", false, "rewrite testdata/prompts from the current templates")

// Prompts assembled from several pieces are compared whole, so a change to
// a template or to the code that joins it shows up as one reviewable diff.
// After an intended change: go test ./internal/duomu -run TestPromptGolden -update-prompts
func TestPromptGolden(t *testing.T) {
	const bin = "/opt/test tools/duomu"
	cmd := shellQuote(bin)
	cases := map[string]string{
		"session-start":             sessionStartText(nil, false, 0),
		"session-start-tasks":       sessionStartText([]string{"alpha.md", "beta.md"}, false, 0),
		"session-start-over-budget": sessionStartText(nil, false, 3*upFrontBudget),
		"session-start-legacy":      sessionStartText([]string{"alpha.md"}, true, 3*upFrontBudget),
		"handover-context-full":     handoverText("context-full", 83, false),
		"handover-settings-changed": handoverText("settings-changed", 83, false),
		"handover-restart":          handoverText("restart-requested", 83, false),
		"handover-legacy":           handoverText("context-full", 83, true),
		"dream":                     dreamText("2026-01-02-0304", bin, false, false),
		"dream-workbench":           dreamText("2026-01-02-0304", bin, false, true),
		"dream-legacy":              dreamText("2026-01-02-0304", bin, true, false),
		"router-help-kb":            routerKBSection(true, cmd),
		"worker-brief":              workerBrief(bin, &Worker{Name: "fix-build", Thread: "chat:main", Task: "  Investigate the failed build.\nReport the cause.  "}),
		"leader-root":               leaderBrief(cmd, "run-1", false, false, true),
		"leader-loop":               leaderBrief(cmd, "run-1", false, true, true),
		"leader-native-delegation":  leaderBrief(cmd, "run-1", false, false, false),
		"leader-child":              leaderBrief(cmd, "run-1", true, false, true),
	}
	for name, got := range cases {
		checkPromptGolden(t, name, got)
	}
}

// checkPromptGolden compares got with testdata/prompts/NAME.golden, or rewrites
// the file under -update-prompts.
func checkPromptGolden(t *testing.T, name, got string) {
	t.Helper()
	if strings.Contains(got, "{{") {
		t.Errorf("%s: placeholder left in prompt:\n%s", name, got)
	}
	path := filepath.Join("testdata", "prompts", name+".golden")
	if *updatePrompts {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: %v (run with -update-prompts)", name, err)
	} else if got != string(want) {
		t.Errorf("%s changed; review the diff and run with -update-prompts\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

// Code finds these marks in prompts it wrote earlier.
func TestPromptMarksMatchTemplates(t *testing.T) {
	for _, parts := range []struct {
		doc   map[string]string
		names []string
	}{
		{sessionStartParts, []string{"start", "tasks", "no-tasks", "legacy", "over-budget", "migrate"}},
		{handoverParts, []string{"prompt", "context-full", "settings-changed", "restart-requested"}},
		{dreamParts, []string{"prompt", "workbench-dir", "workbench-step", "okr-step", "migrate-first"}},
		{leaderParts, []string{"base", "base-single-line", "child", "loop", "root", "blocked", "delegate"}},
	} {
		for _, name := range parts.names {
			if parts.doc[name] == "" {
				t.Errorf("template part %q is missing or empty", name)
			}
		}
	}
	if !strings.HasPrefix(sessionStartParts["start"], sessionStartMark) {
		t.Errorf("session start no longer begins with %q", sessionStartMark)
	}
	if !strings.HasPrefix(workerBriefDoc, workerBriefStart) || !strings.Contains(workerBriefDoc, workerBriefTask+workerBriefFooter) {
		t.Errorf("worker brief lost its start, task slot or footer mark")
	}
	w := &Worker{Name: "w-1", Thread: "chat:main", Task: "do it"}
	brief := workerBrief("collie", w)
	if !collieSession(brief) || !strings.HasPrefix(brief, workerBriefHeader(w.Name, w.Thread)+"\n") ||
		strings.Count(brief, workerBriefFooter) != 1 {
		t.Errorf("worker brief is not recognised by its readers:\n%s", brief)
	}
}
