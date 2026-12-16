package duomu

import (
	"strings"
	"testing"
	"time"
)

func reportTestMessage(kind string) *Message {
	return &Message{Kind: kind}
}

func TestTranscriptHasPostReportWork(t *testing.T) {
	now := time.Now()
	report := func() *Message {
		return &Message{Kind: "tool", Name: "Bash", Input: `collie report "phase complete"`, ToolAt: now.UnixMilli()}
	}
	plan := &Message{Kind: "tool", Name: "TodoWrite", Input: "mark complete"}
	assistant := &Message{Kind: "assistant", Text: "All done."}
	tests := []struct {
		name string
		msgs []*Message
		want bool
	}{
		{name: "closing reply and plan closure", msgs: []*Message{reportTestMessage("user"), report(), plan, assistant}},
		{name: "substantive tool", msgs: []*Message{reportTestMessage("user"), report(), {Kind: "tool", Name: "Edit", Input: "worker.go"}}, want: true},
		{name: "new human turn", msgs: []*Message{reportTestMessage("user"), report(), reportTestMessage("user")}, want: true},
		{name: "new question", msgs: []*Message{reportTestMessage("user"), report(), reportTestMessage("ask")}, want: true},
		{name: "automatic retry starts work", msgs: []*Message{reportTestMessage("user"), report(), reportTestMessage("retry")}, want: true},
		{name: "latest closing report wins", msgs: []*Message{reportTestMessage("user"), report(), {Kind: "tool", Name: "Edit"}, report(), assistant}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := transcriptHasPostReportWork(tc.msgs, now); got != tc.want {
				t.Fatalf("transcriptHasPostReportWork() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTranscriptPostReportTimingAndCommandPrecision(t *testing.T) {
	now := time.Now()
	longReport := &Message{
		Kind: "tool", Name: "Bash", Input: `collie report "build started" && ./build.sh`,
		ToolAt: now.UnixMilli(), ToolEndAt: now.Add(20 * time.Second).UnixMilli(),
	}
	if !transcriptHasPostReportWork([]*Message{reportTestMessage("user"), longReport}, now) {
		t.Fatal("a compound command still running after its report is post-report work")
	}
	shortReport := *longReport
	shortReport.ToolEndAt = now.Add(time.Second).UnixMilli()
	if transcriptHasPostReportWork([]*Message{reportTestMessage("user"), &shortReport}, now) {
		t.Fatal("a promptly finished closing report must stay deduplicated")
	}

	parallel := &Message{Kind: "tool", Name: "Bash", Input: "./slow-test.sh", ToolAt: now.Add(-time.Second).UnixMilli(), ToolEndAt: now.Add(10 * time.Second).UnixMilli()}
	report := &Message{Kind: "tool", Name: "Bash", Input: `collie report "tests running"`, ToolAt: now.UnixMilli()}
	if !transcriptHasPostReportWork([]*Message{reportTestMessage("user"), parallel, report}, now) {
		t.Fatal("a parallel tool from the same turn must count as continuing work")
	}

	indirect := &Message{Kind: "tool", Name: "Edit", Input: "server.go", ToolAt: now.Add(3 * time.Second).UnixMilli()}
	if !transcriptHasPostReportWork([]*Message{reportTestMessage("user"), indirect}, now) {
		t.Fatal("timestamp fallback must detect work after an indirect report")
	}
	indirect.ToolAt = now.Add(-time.Second).UnixMilli()
	if transcriptHasPostReportWork([]*Message{reportTestMessage("user"), indirect}, now) {
		t.Fatal("an earlier tool is not post-report work")
	}

	grep := &Message{Kind: "tool", Name: "Bash", Input: `git grep -n "collie report" internal/collie/`}
	if isCollieReportTool(grep) {
		t.Fatal("a search mentioning the command is not a report invocation")
	}
	heredocProse := &Message{Kind: "tool", Name: "Bash", Input: "cat <<'EOF'\ncollie report \"quoted prose, not a command\"\nEOF"}
	if isCollieReportTool(heredocProse) {
		t.Fatal("a report command inside heredoc prose is not an invocation")
	}
	for _, input := range []string{
		`collie report "done"`,
		`COLLIE_HOME=/tmp/test /usr/local/bin/collie --host example report "done"`,
		`sh -c 'collie report "done"'`,
	} {
		if !isCollieReportTool(&Message{Kind: "tool", Name: "Bash", Input: input}) {
			t.Errorf("real invocation not recognized: %s", input)
		}
	}
}

func TestReportCommandPreservesExecutableHeredocsAndQuotedOperators(t *testing.T) {
	for _, input := range []string{
		"bash <<'EOF'\ncollie report \"done\"\nEOF",
		"sh -s <<-EOF\n\tcollie report \"done\"\n\tEOF",
		"echo \"<<EOF\"\ncollie report \"done\"\nEOF",
		"cat <<'EOF'\nquoted prose\nEOF\ncollie report \"after the heredoc\"",
	} {
		if !isCollieReportCommand(input) {
			t.Errorf("real report invocation not recognized: %s", input)
		}
	}
}

func TestInspectScreenPostReportTools(t *testing.T) {
	reportLine := `⏺ Bash(collie report "phase one complete")`
	tests := []struct {
		name      string
		screen    string
		sawReport bool
		worked    bool
		lastTool  string
	}{
		{name: "closing text", screen: reportLine + "\n  ⎿ {\"ok\":true}\n● All done.", sawReport: true},
		{name: "tool after report", screen: reportLine + "\n⏺ Edit(worker.go)", sawReport: true, worked: true, lastTool: "⏺ Edit(worker.go)"},
		{name: "plan closure ignored", screen: reportLine + "\n⏺ TodoWrite(mark done)", sawReport: true},
		{name: "search output is not a report", screen: `⏺ Bash(git grep "collie report")` + "\n⏺ Edit(worker.go)", worked: false, lastTool: "⏺ Edit(worker.go)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			saw, worked, last := inspectScreenPostReportTools(tc.screen)
			if saw != tc.sawReport || worked != tc.worked || last != tc.lastTool {
				t.Fatalf("got (%v, %v, %q), want (%v, %v, %q)", saw, worked, last, tc.sawReport, tc.worked, tc.lastTool)
			}
		})
	}
}

func TestHeredocProgressReportStillSeesLaterQuestion(t *testing.T) {
	now := time.Now()
	report := &Message{Kind: "tool", Name: "Bash", ToolAt: now.UnixMilli(), Input: "collie report --worker worker <<'EOF'\nit's still progressing\nEOF"}
	msgs := []*Message{reportTestMessage("user"), report, reportTestMessage("ask")}
	if !transcriptHasPostReportWork(msgs, now) {
		t.Fatal("a heredoc progress report followed by a question must not suppress settlement")
	}
}

func TestLatestHeredocOrTruncatedClosingReportWins(t *testing.T) {
	now := time.Now()
	longTruncated := clip(`collie report "`+strings.Repeat("verified output ", 40), maxInput)
	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "heredoc apostrophe", input: "collie report --worker worker <<'EOF'\nAll done; it's verified.\nEOF"},
		{name: "truncated quoted input", input: longTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			progress := &Message{Kind: "tool", Name: "Bash", Input: `collie report "progress"`, ToolAt: now.UnixMilli()}
			edit := &Message{Kind: "tool", Name: "Edit", Input: "worker.go", ToolAt: now.Add(time.Second).UnixMilli()}
			closingAt := now.Add(2 * time.Second)
			closing := &Message{Kind: "tool", Name: "Bash", Input: tc.input, ToolAt: closingAt.UnixMilli()}
			msgs := []*Message{reportTestMessage("user"), progress, edit, closing, {Kind: "assistant", Text: "Done"}}
			if transcriptHasPostReportWork(msgs, closingAt) {
				t.Fatal("work before the latest closing report must not cause a duplicate settlement")
			}
		})
	}
}

func TestInspectScreenRecognizesTruncatedReportQuote(t *testing.T) {
	saw, worked, _ := inspectScreenPostReportTools("⏺ Bash(collie report \"Completed phase 1 and verified…)")
	if !saw || worked {
		t.Fatalf("truncated closing report: saw=%v worked=%v, want true/false", saw, worked)
	}
}

func TestWorkerReportTrackingGenerationAndFreshReport(t *testing.T) {
	sp := &Super{st: &State{Workers: map[string]*Worker{}}, workerReportState: map[string]workerReportTrack{}}
	first := &Worker{Name: "worker", ReportAt: time.Now()}
	sp.st.Workers[first.Name] = first
	sp.trackWorkerReportLocked(first, first.ReportAt)
	screen := "⏺ Bash(collie report done)\n⏺ Edit(worker.go)"
	sp.observeWorkerPostReportScreenLocked(first.Name, screen, progressHash(screen), first.ReportAt.Add(time.Second))
	if !sp.workerReportState[first.Name].screenWorked {
		t.Fatal("screen tool after report was not tracked")
	}
	if sp.shouldSuppressSettledByReportLocked(first, first.ReportAt, workerReplyDetails{}, screenReportEvidence{sawReport: true}) {
		t.Fatal("post-report work must disable closing-report suppression")
	}

	replacement := &Worker{Name: first.Name, ReportAt: first.ReportAt}
	sp.st.Workers[first.Name] = replacement
	if sp.shouldSuppressSettledByReportLocked(replacement, replacement.ReportAt, workerReplyDetails{}, screenReportEvidence{}) {
		t.Fatal("a same-name replacement must not inherit the old generation's tracker")
	}

	sp.trackWorkerReportLocked(first, first.ReportAt)
	fresh := first.ReportAt.Add(time.Second)
	first.ReportAt = fresh
	sp.trackWorkerReportLocked(first, fresh)
	reply := workerReplyDetails{hasTranscript: true, postReportWork: true}
	if !sp.shouldSuppressSettledByReportLocked(first, first.ReportAt.Add(-time.Second), reply, screenReportEvidence{toolAfter: true}) {
		t.Fatal("stale IO evidence must not invalidate a fresh closing report")
	}
	first.TurnAt = fresh.Add(time.Second)
	if sp.shouldSuppressSettledByReportLocked(first, fresh, workerReplyDetails{hasTranscript: true}, screenReportEvidence{}) {
		t.Fatal("a report from before the current turn must not suppress its settlement")
	}
}

func TestDuomuReportCommandRecognitionAndSuppression(t *testing.T) {
	for _, input := range []string{
		`duomu report "done"`,
		`/home/user/.local/bin/duomu report --worker fix-code <<'EOF'` + "\nall done\nEOF",
		`DUOMU_HOME=/tmp/test /usr/local/bin/duomu --host example report "done"`,
		`sh -c 'duomu report "done"'`,
		`wsl /usr/local/bin/duomu report --worker w "done"`,
		`duomu.exe report "done"`,
		`'C:\tools\duomu.exe' report "done"`,
	} {
		if !isCollieReportCommand(input) {
			t.Errorf("duomu report invocation not recognized: %s", input)
		}
	}
	for _, input := range []string{
		`git grep -n "duomu report" internal/duomu/`,
		"cat <<'EOF'\nduomu report \"quoted prose, not a command\"\nEOF",
		`duomu list`,
	} {
		if isCollieReportCommand(input) {
			t.Errorf("non-report duomu invocation misclassified: %s", input)
		}
	}

	now := time.Now()
	closingReport := &Message{
		Kind:   "tool",
		Name:   "Bash",
		Input:  "/home/user/.local/bin/duomu report --worker w <<'EOF'\nAll done.\nEOF",
		ToolAt: now.UnixMilli(),
	}
	msgs := []*Message{reportTestMessage("user"), closingReport, {Kind: "assistant", Text: "Done."}}
	if transcriptHasPostReportWork(msgs, now) {
		t.Fatal("duomu closing report must not be treated as post-report work")
	}
	msgsWithFollowup := []*Message{reportTestMessage("user"), closingReport, {Kind: "tool", Name: "Edit", Input: "worker.go"}}
	if !transcriptHasPostReportWork(msgsWithFollowup, now) {
		t.Fatal("substantive tool after duomu report must be detected as post-report work")
	}

	saw, worked, last := inspectScreenPostReportTools("⏺ Bash(/home/user/.local/bin/duomu report --worker w)\n  ⎿ {\"ok\":true}\n● All done.")
	if !saw || worked || last != "" {
		t.Fatalf("inspectScreenPostReportTools(duomu report) = (%v, %v, %q), want (true, false, \"\")", saw, worked, last)
	}
	saw, worked, last = inspectScreenPostReportTools("⏺ Bash(duomu report --worker w)\n⏺ Edit(worker.go)")
	if !saw || !worked || last != "⏺ Edit(worker.go)" {
		t.Fatalf("inspectScreenPostReportTools(duomu report + edit) = (%v, %v, %q), want (true, true, %q)", saw, worked, last, "⏺ Edit(worker.go)")
	}

	sp := &Super{st: &State{Workers: map[string]*Worker{}}, workerReportState: map[string]workerReportTrack{}}
	w := &Worker{Name: "w", ReportAt: now}
	sp.st.Workers[w.Name] = w
	sp.trackWorkerReportLocked(w, now)
	closingScreen := "⏺ Bash(/home/user/.local/bin/duomu report --worker w)\n  ⎿ {\"ok\":true}\n● All done."
	sp.observeWorkerPostReportScreenLocked(w.Name, closingScreen, progressHash(closingScreen), now.Add(time.Second))
	if !sp.shouldSuppressSettledByReportLocked(w, now, workerReplyDetails{hasTranscript: true}, screenReportEvidence{sawReport: true}) {
		t.Fatal("duomu closing report must suppress redundant settled turn event")
	}
}
