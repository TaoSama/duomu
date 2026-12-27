package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readRouterManualAndHelp(t *testing.T, dir string, topics ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "ROUTER.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range topics {
		body, err := os.ReadFile(filepath.Join(dir, "help", topic+".md"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, body...)
	}
	return string(raw)
}

func TestSplitAndReadRouterHelp(t *testing.T) {
	doc := "# Router\nkeep\n<!-- help:cli -->\n## CLI\n{{BIN}} reply\n<!-- /help:cli -->\ntail\n"
	manual, topics, err := splitRouterHelp(doc)
	if err != nil {
		t.Fatal(err)
	}
	if manual != "# Router\nkeep\ntail\n" || len(topics) != 1 {
		t.Fatalf("manual = %q, topics = %+v", manual, topics)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "help"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "help", "stale.md"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	render := strings.NewReplacer("{{BIN}}", "/opt/collie", "{{WB}}", "").Replace
	topics["workbench"] = "{{WB}}\n"
	if err := writeRouterHelpFiles(dir, topics, render); err != nil {
		t.Fatal(err)
	}
	body, err := readRouterHelp(dir, "cli")
	if err != nil {
		t.Fatal(err)
	}
	if body != "## CLI\n/opt/collie reply\n" {
		t.Fatalf("help body = %q", body)
	}
	stale, err := os.ReadFile(filepath.Join(dir, "help", "stale.md"))
	if err != nil || string(stale) != "stale" {
		t.Fatalf("user help file changed: %q, %v", stale, err)
	}
	disabled, err := os.ReadFile(filepath.Join(dir, "help", "workbench.md"))
	if err != nil || len(disabled) != 0 {
		t.Fatalf("disabled help topic = %q, %v", disabled, err)
	}
}

func TestRouterHelpReadsCurrentManualSections(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	manual, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manual), "<!-- help:") {
		t.Fatal("generated up-front manual retains a help marker")
	}
	required := []string{"replies", "timers", "richtext", "cli", "topics", "okr", "ledger", "memory", "tasks", "workers", "external", "authorization"}
	for _, topic := range required {
		body, err := readRouterHelp(sp.routerDir(), topic)
		if err != nil || strings.TrimSpace(body) == "" {
			t.Fatalf("listed help topic %q is unreadable or empty: %v", topic, err)
		}
		if !strings.Contains(string(manual), "`"+topic+"`") {
			t.Fatalf("up-front manual does not list help topic %q", topic)
		}
	}
	for _, topic := range []string{"kb", "workbench"} {
		if body, err := readRouterHelp(sp.routerDir(), topic); err != nil || !strings.Contains(body, "is not enabled.") {
			t.Fatalf("disabled help topic %q: %q, %v", topic, body, err)
		}
	}
	rich, err := readRouterHelp(sp.routerDir(), "richtext")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rich, "Fenced `kpi`") || strings.Contains(rich, "## Memory") {
		t.Fatalf("wrong richtext section:\n%s", rich)
	}
	cli, err := readRouterHelp(sp.routerDir(), "cli")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cli, "collie spawn") || strings.Contains(cli, "## Task follow-up") {
		t.Fatalf("wrong CLI section:\n%s", cli)
	}
	if _, err := readRouterHelp(sp.routerDir(), "../secret"); err == nil {
		t.Fatal("unsafe help topic succeeded")
	}
	timers, err := readRouterHelp(sp.routerDir(), "timers")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# prints", "reply --re t97 --check", "timer rm m41"} {
		if !strings.Contains(timers, want) {
			t.Fatalf("timers help lost %q:\n%s", want, timers)
		}
	}
	if _, err := readRouterHelp(t.TempDir(), "cli"); err == nil || !strings.Contains(err.Error(), "Router working directory") {
		t.Fatalf("missing manual error is not actionable: %v", err)
	}
}

func TestRouterFeatureHelpAndReread(t *testing.T) {
	for _, topic := range []string{"kb", "workbench"} {
		t.Run(topic, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			dir := sp.routerDir()
			sp.kb = &kbEngine{status: kbStatusOff}
			sp.s.ext = &extHost{sets: map[string]ExtSetting{}}
			wantLabel := map[string]string{"kb": "Knowledge base: ", "workbench": "workbench: "}[topic]
			wantHelp := map[string]string{"kb": "kb search", "workbench": "wb ls"}[topic]
			for _, enabled := range []bool{false, true, false, false} {
				if topic == "kb" {
					sp.kb.status = kbStatusOff
					if enabled {
						sp.kb.status = kbStatusOn
					}
				} else {
					sp.s.ext.sets[featureWorkbench] = ExtSetting{Enabled: enabled}
				}
				before, _ := os.ReadFile(filepath.Join(dir, routerReadFile))
				if err := sp.writeRouterFiles(); err != nil {
					t.Fatal(err)
				}
				manual := string(readTestFile(t, dir, "ROUTER.md"))
				status := "not enabled"
				if enabled {
					status = "enabled (`collie help " + topic + "`)"
				}
				if !strings.Contains(manual, wantLabel+status) {
					t.Fatalf("manual missing %q", wantLabel+status)
				}
				body, err := readRouterHelp(dir, topic)
				if err != nil || (enabled && !strings.Contains(body, wantHelp)) || (!enabled && !strings.HasSuffix(body, " is not enabled.\n")) {
					t.Fatalf("enabled=%v: help %q, %v", enabled, body, err)
				}
				if want := len(before) != 0 && string(before) != manual; rereadQueued(sp) != want {
					t.Fatalf("enabled=%v: queued reread, want %v", enabled, want)
				}
				sp.routerReadsFresh()
			}
		})
	}
}

func TestRouterSlimWorkflowGuards(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
	if err != nil {
		t.Fatal(err)
	}
	manual := strings.Join(strings.Fields(string(raw)), " ")
	for _, want := range []string{
		"do **NOT** run `collie help` for these topics: `replies`, `authorization`, `tasks`, `workers`, `topics`, `cli`, `ledger`, `memory`",
		"they do not count against the 1–2 fast local lookup budget above",
		"follow the task rules below before `collie task start SLUG`",
		"`collie ledger list --re HUMAN_ENTRY --limit 0`",
		"read-only restriction scoped to extension actions",
		"Two consecutive checks without activity",
	} {
		if !strings.Contains(manual, want) {
			t.Fatalf("up-front manual lost %q:\n%s", want, manual)
		}
	}
	for _, unwanted := range []string{
		"No report for about 60 minutes",
		"ledger list --limit 0",
		"Outside conversations are read-only",
	} {
		if strings.Contains(manual, unwanted) {
			t.Fatalf("up-front manual retains conflicting rule %q", unwanted)
		}
	}
	t.Chdir(sp.routerDir())
	tasks, err := captureCommandStdout(t, func() error { return cliHelp([]string{"tasks"}) })
	if err != nil {
		t.Fatal(err)
	}
	const nudgeRule = "  - Only when this check has already verified no report for about 60 minutes\n" +
		"    and no new activity, send one specific nudge now with `collie send --task tasks/SLUG.md WORKER` (the\n" +
		"    `--task` link makes its delivery state land on the task row), stating\n" +
		"    exactly what to report now (blocker, last command, or expected artifact\n" +
		"    and ETA) in one line, then record `task review SLUG --version N --detail \"nudged: <ask>\"`.\n" +
		"    Do not send a generic \"progress?\" and do not repeat the same nudge.\n" +
		"    If either condition is not verified now, emit only `task review` for this\n" +
		"    rule; never emit a conditional or future `send`, such as \"nudge if there is\n" +
		"    still no report then\".\n"
	if !strings.Contains(tasks, nudgeRule) {
		t.Fatalf("task help does not contain the approved nudge rule verbatim:\n%s", tasks)
	}
	taskText := strings.Join(strings.Fields(tasks), " ")
	for _, want := range []string{
		"Two consecutive checks without activity",
		"A long test or check is liveness, not a stall",
	} {
		if !strings.Contains(taskText, want) {
			t.Fatalf("detailed task ladder lost %q", want)
		}
	}
	ledger, err := readRouterHelp(sp.routerDir(), "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ledger, "ledger list --re HUMAN_ENTRY --limit 0") || strings.Contains(ledger, "ledger list --limit 0") {
		t.Fatalf("ledger dedup is not complete and scoped by source message:\n%s", ledger)
	}
}

func TestSplitRouterHelpRejectsBadMarkers(t *testing.T) {
	for _, doc := range []string{
		"<!-- help:bad topic -->\nx\n<!-- /help:bad topic -->\n",
		"<!-- help:cli -->\nx\n",
		"<!-- /help:cli -->\n",
	} {
		if _, _, err := splitRouterHelp(doc); err == nil {
			t.Fatalf("splitRouterHelp(%q) succeeded", doc)
		}
	}
}

func TestWriteRouterFilesPreservesCustomHelpMemory(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	helpDir := filepath.Join(sp.routerDir(), "help")
	if err := os.MkdirAll(helpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const customMemory = "# Custom memory notes\nkeep user file intact\n"
	if err := os.WriteFile(filepath.Join(helpDir, "memory.md"), []byte(customMemory), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpDir, "custom.md"), []byte("custom-topic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	gotMem, err := readRouterHelp(sp.routerDir(), "memory")
	if err != nil || gotMem != customMemory {
		t.Fatalf("custom help/memory.md lost or overwritten: got=%q err=%v", gotMem, err)
	}
	t.Chdir(sp.routerDir())
	cliOut, err := captureCommandStdout(t, func() error { return cliHelp([]string{"memory"}) })
	if err != nil || cliOut != customMemory {
		t.Fatalf("cliHelp(memory) = %q, err=%v; want custom file", cliOut, err)
	}
	gotCustom, err := os.ReadFile(filepath.Join(helpDir, "custom.md"))
	if err != nil || string(gotCustom) != "custom-topic\n" {
		t.Fatalf("custom help/custom.md lost: got=%q err=%v", gotCustom, err)
	}
}
