package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWorkerSummaryIncludesThread(t *testing.T) {
	workers := summarizeWorkers([]*Worker{
		{Name: "main-task", Thread: mainThread},
		{Name: "external-task", Thread: "ext:larkx:conversation"},
	}, nil)
	if len(workers) != 2 || workers[0].Thread != mainThread || workers[1].Thread != "ext:larkx:conversation" {
		t.Fatalf("worker summary threads = %+v", workers)
	}
	raw, err := json.Marshal(workers)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"thread":"chat:main"`, `"thread":"ext:larkx:conversation"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("worker summary JSON %s missing %s", raw, want)
		}
	}
}

func TestRouterSnapshotKeepsInSessionRunSwitchOverStaleTurn(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.mu.Lock()
	sp.st.Settings.RouterKind = "codex"
	sp.st.Settings.RouterModel = "gpt-5.4"
	sp.st.Settings.RouterEffort = "high"
	sp.mu.Unlock()
	launchRouter(t, sp)
	pane := sp.s.herdr.paneOfName(t.Context(), routerName)

	// Normal RememberRun (zero switch timestamps): observed newer model overrides launch model.
	sp.s.herdr.RememberRun(pane, "gpt-5.4", "high")
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "gpt-5.4-observed", Effort: "low", ranAt: time.Now().Add(-time.Minute), effortAt: time.Now().Add(-time.Minute)}
	sp.mu.Unlock()
	view := sp.s.superState(t.Context()).Router
	if view.Model != "gpt-5.4-observed" || view.Effort != "low" {
		t.Fatalf("RememberRun baseline = %s/%s; want gpt-5.4-observed/low", view.Model, view.Effort)
	}

	// Explicit online /model switch (RememberRunSwitch stamps switchedAt[0] == switchedAt[1] == now).
	sp.s.herdr.RememberRunSwitch(pane, "gpt-5.4-mini", "medium")
	_, swAt, ok := sp.s.herdr.RunWithSwitch(pane)
	if !ok || swAt[0].IsZero() || swAt[1].IsZero() {
		t.Fatalf("RunWithSwitch after RememberRunSwitch = ok=%v swAt=%v", ok, swAt)
	}

	for _, tc := range []struct {
		name       string
		usage      ctxUsage
		wantModel  string
		wantEffort string
	}{
		{
			name:       "older codex turn",
			usage:      ctxUsage{Model: "gpt-5.4", Effort: "high", ranAt: swAt[0].Add(-time.Second), effortAt: swAt[1].Add(-time.Second)},
			wantModel:  "gpt-5.4-mini",
			wantEffort: "medium",
		},
		{
			name:       "same-timestamp turn keeps switch",
			usage:      ctxUsage{Model: "gpt-5.4", Effort: "high", ranAt: swAt[0], effortAt: swAt[1]},
			wantModel:  "gpt-5.4-mini",
			wantEffort: "medium",
		},
		{
			name:       "zero-timestamp AGY turn keeps switch",
			usage:      ctxUsage{Model: "gemini-old", Effort: "high"},
			wantModel:  "gpt-5.4-mini",
			wantEffort: "medium",
		},
		{
			name:       "newer turn supersedes switch",
			usage:      ctxUsage{Model: "gpt-5.4-mini", Effort: "low", ranAt: swAt[0].Add(time.Second), effortAt: swAt[1].Add(time.Second)},
			wantModel:  "gpt-5.4-mini",
			wantEffort: "low",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp.mu.Lock()
			sp.routerUsage = tc.usage
			sp.mu.Unlock()
			view := sp.s.superState(t.Context()).Router
			if view.Model != tc.wantModel || view.Effort != tc.wantEffort {
				t.Fatalf("Router view = %s/%s; want %s/%s", view.Model, view.Effort, tc.wantModel, tc.wantEffort)
			}
		})
	}

	// Switching to an effort-less model must not bleed previous turn's effort.
	sp.s.herdr.RememberRunSwitch(pane, "o3-mini", "")
	_, swAt2, _ := sp.s.herdr.RunWithSwitch(pane)
	sp.mu.Lock()
	sp.routerUsage = ctxUsage{Model: "gpt-5.4", Effort: "high", ranAt: swAt2[0].Add(-time.Second), effortAt: swAt2[1].Add(-time.Second)}
	sp.mu.Unlock()
	view = sp.s.superState(t.Context()).Router
	if view.Model != "o3-mini" || view.Effort != "" {
		t.Fatalf("effortless switch view = %s/%s; want o3-mini/\"\"", view.Model, view.Effort)
	}
}
