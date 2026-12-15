package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reportWriteJSONL(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func reportClaudeLine(t *testing.T, at time.Time, kind, id, text string) string {
	t.Helper()
	var content any = text
	if kind == "tool" {
		content = []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": text}}}
	} else if kind == "result" {
		content = []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": text}}
	} else if kind == "assistant" {
		content = []map[string]any{{"type": "text", "text": text}}
	}
	typeName := "user"
	if kind == "tool" || kind == "assistant" {
		typeName = "assistant"
	}
	line, err := json.Marshal(map[string]any{
		"type": typeName, "timestamp": at.UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"id": id, "content": content},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

func reportWorkerFixture(t *testing.T, transcript bool) (*Super, *Worker, *fakePane, string, time.Time) {
	t.Helper()
	_, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	p.sim = false
	var path string
	if transcript {
		path = filepath.Join(t.TempDir(), "worker-session.jsonl")
		p.log, p.sessionPath = path, true
	}
	return sp, w, p, path, time.Now()
}

func reportSettleTick(t *testing.T, sp *Super, w *Worker) {
	t.Helper()
	ctx := context.Background()
	sp.tick(ctx)
	sp.tick(ctx)
	if w.Background != nil {
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	}
	sp.tick(ctx)
}

func reportFinishedTurns(sp *Super) int {
	n := 0
	for _, trigger := range sp.st.Triggers {
		if strings.Contains(trigger.Text, "finished a turn") {
			n++
		}
	}
	return n
}

func TestClosingReportSuppressesOnlyDuplicateSettlement(t *testing.T) {
	sp, w, p, path, now := reportWorkerFixture(t, true)
	reportWriteJSONL(t, path, []string{
		reportClaudeLine(t, now.Add(-time.Second), "user", "u1", "finish the task"),
		reportClaudeLine(t, now, "tool", "report-1", `collie report "done"`),
		reportClaudeLine(t, now.Add(100*time.Millisecond), "result", "report-1", `{"ok":true}`),
		reportClaudeLine(t, now.Add(time.Second), "assistant", "a1", "Finished and verified."),
	})
	if err := sp.Report(t.Context(), w.Name, "Finished and verified"); err != nil {
		t.Fatal(err)
	}
	p.status, p.screen, p.detection = "done", "● Finished and verified.\n❯", "● Finished and verified.\n❯"
	p.completionSeq = 1
	reportSettleTick(t, sp, w)
	if len(sp.st.Triggers) != 1 || reportFinishedTurns(sp) != 0 {
		t.Fatalf("closing report must not create a duplicate completion: %+v", sp.st.Triggers)
	}
}

func TestClosingReportSettlementNotifiesBackgroundClear(t *testing.T) {
	sp, w, p, path, now := reportWorkerFixture(t, true)
	reportWriteJSONL(t, path, []string{
		reportClaudeLine(t, now.Add(-time.Second), "user", "u1", "finish the task"),
		reportClaudeLine(t, now, "tool", "report-1", `collie report "done"`),
		reportClaudeLine(t, now.Add(100*time.Millisecond), "result", "report-1", `{"ok":true}`),
		reportClaudeLine(t, now.Add(time.Second), "assistant", "a1", "Finished and verified."),
	})
	if err := sp.Report(t.Context(), w.Name, "Finished and verified"); err != nil {
		t.Fatal(err)
	}
	p.status, p.screen, p.detection = "done", "● Finished and verified.\n❯", "● Finished and verified.\n❯"
	p.completionSeq = 1
	updates, unsubscribe := sp.subscribe()
	defer unsubscribe()
	sp.tick(t.Context())
	sp.tick(t.Context())
	if w.Background == nil || !workerRunning(w) {
		t.Fatalf("completion grace should keep the worker active: %+v", w)
	}
	for len(updates) > 0 {
		<-updates
	}
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(t.Context())
	if w.Background != nil || workerRunning(w) {
		t.Fatalf("closing settlement did not clear the wait: %+v", w)
	}
	select {
	case <-updates:
	default:
		t.Fatal("clearing the report wait must notify SSE subscribers")
	}
}

func TestMidTurnReportStillSettlesAfterSubstantiveWork(t *testing.T) {
	sp, w, p, path, now := reportWorkerFixture(t, true)
	lines := []string{
		reportClaudeLine(t, now.Add(-time.Second), "user", "u1", "finish both phases"),
		reportClaudeLine(t, now, "tool", "report-1", `collie report "phase one done"`),
		reportClaudeLine(t, now.Add(100*time.Millisecond), "result", "report-1", `{"ok":true}`),
	}
	reportWriteJSONL(t, path, lines)
	if err := sp.Report(t.Context(), w.Name, "phase one done"); err != nil {
		t.Fatal(err)
	}
	lines = append(lines,
		reportClaudeLine(t, now.Add(time.Second), "tool", "report-2", `git grep -n "collie report" internal/collie/`),
		reportClaudeLine(t, now.Add(2*time.Second), "result", "report-2", "worker_spawn.go"),
		reportClaudeLine(t, now.Add(3*time.Second), "assistant", "a2", "Phase two is complete."),
	)
	reportWriteJSONL(t, path, lines)
	p.status, p.screen, p.detection = "done", "● Phase two is complete.\n❯", "● Phase two is complete.\n❯"
	p.completionSeq = 1
	reportSettleTick(t, sp, w)
	if len(sp.st.Triggers) != 2 || reportFinishedTurns(sp) != 1 || !strings.Contains(sp.st.Triggers[1].Text, "Phase two is complete") {
		t.Fatalf("progress report followed by work must produce one final completion: %+v", sp.st.Triggers)
	}
}

func TestRecentReportNeverSuppressesAgentError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		screen   string
		retrying bool
	}{
		{name: "permanent", screen: "■ API Error: 401 unauthorized\n❯ "},
		{name: "temporary", screen: "■ API Error: 503 service unavailable\n❯ ", retrying: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, w, p, path, now := reportWorkerFixture(t, true)
			reportWriteJSONL(t, path, []string{
				reportClaudeLine(t, now.Add(-time.Second), "user", "u1", "finish the task"),
				reportClaudeLine(t, now, "tool", "report-1", `collie report "progress"`),
				reportClaudeLine(t, now.Add(100*time.Millisecond), "result", "report-1", `{"ok":true}`),
			})
			if err := sp.Report(t.Context(), w.Name, "progress"); err != nil {
				t.Fatal(err)
			}
			p.status, p.screen, p.detection = "done", tc.screen, tc.screen
			p.completionSeq = 1
			reportSettleTick(t, sp, w)
			if reportFinishedTurns(sp) != 0 {
				t.Fatalf("an agent error is not a completed turn: %+v", sp.st.Triggers)
			}
			if w.LastError == "" || (!tc.retrying && !w.RuntimeError) || (tc.retrying && w.ResumeAt.IsZero()) {
				t.Fatalf("error recovery was not preserved: %+v", w)
			}
		})
	}
}

func TestNoTranscriptReportUsesScreenEvidence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		screen       string
		wantFinished int
	}{
		{name: "closing", screen: "⏺ Bash(collie report done)\n  ⎿ {\"ok\":true}\n● Done.\n❯ "},
		{name: "continued work", screen: "⏺ Bash(collie report progress)\n⏺ Edit(worker.go)\n● Done.\n❯ ", wantFinished: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, w, p, _, _ := reportWorkerFixture(t, false)
			if err := sp.Report(t.Context(), w.Name, "progress"); err != nil {
				t.Fatal(err)
			}
			p.status, p.screen, p.detection = "done", tc.screen, tc.screen
			p.completionSeq = 1
			reportSettleTick(t, sp, w)
			if got := reportFinishedTurns(sp); got != tc.wantFinished {
				t.Fatalf("finished turns = %d, want %d; triggers=%+v", got, tc.wantFinished, sp.st.Triggers)
			}
		})
	}
}
