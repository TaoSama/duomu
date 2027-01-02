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
	okr, err := readRouterHelp(sp.routerDir(), "okr")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strings.Fields(okr), " "), "When marking a key result `[x]`, include the completion date (e.g. `2027-01-03 完成`) before any trailing `（话题：TITLE）`.") {
		t.Fatalf("okr help lost completion date rule:\n%s", okr)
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
		"Before doing or delegating work, run `collie task start SLUG`",
		"Task follow-up checks and fresh-session recovery are exceptions",
		"and `collie ledger list --open --limit 0` for unfinished requests",
		"On a task-followup event, check the current task and version (`task list`) before acting on it",
		"Record nudges, stalls and reassignments with `task review` unless `task progress` or `task close` already handled the check; then do not add `task review`",
		"Check delivered results and pending follow-ups before stopping a worker",
		"Never choose “Review hooks” or trust unreviewed hooks. In `ask-before-tool`, leave confirmations to the human",
		"Declare it whenever a card cleanly fits one of them",
		"While waiting for a choice, do only approved, reversible preparation that applies to every option.",
		"records every explicit choice or conclusion",
		"update `memory/okr.md`",
		"finds nothing new, record it and stay silent",
		"`collie ext do larkx get_personal_tone`",
		"Never resend a reply marked `deferred` or `uncertain`",
		"For an unanswered approval request, submit a draft for review. If the rule clearly mismatched, flag it in Duomu instead. Never send it directly.",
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
		"resource-guard", // the guard no longer sends the Router events
		"### Task follow-up details",
		"unreviewed hooks as a routine step",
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

func legacyBuiltInHelpFixture(t *testing.T, topic, bin string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_help", topic+".md"))
	if err != nil {
		t.Fatalf("read legacy help fixture %s: %v", topic, err)
	}
	repl := strings.NewReplacer(
		"{{BIN}}", bin,
		"{{WORDS}}", "180",
		"{{PERMS}}", "bypass",
		"{{WDEFAULTS}}", workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude", WorkerModel: "sonnet"}),
	)
	return repl.Replace(string(raw))
}

func TestUpgradeCleansLegacyInlinedHelpFilesAndPrefersManual(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "duomu", st: &State{}}
	dir := sp.routerDir()
	helpDir := filepath.Join(dir, "help")
	if err := os.MkdirAll(helpDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// First generate a fresh manual so ROUTER.md is up to date.
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}

	// Simulate an upgraded instance that still has the 7 real v2026.1227.7
	// built-in help/*.md files rendered with old settings/bin, alongside custom
	// help/memory.md and user-defined help/custom.md.
	inlined := []string{"authorization", "cli", "ledger", "replies", "tasks", "topics", "workers"}
	for _, topic := range inlined {
		stale := legacyBuiltInHelpFixture(t, topic, "/opt/old/collie")
		if err := os.WriteFile(filepath.Join(helpDir, topic+".md"), []byte(stale), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const customMemory = "# User custom memory help\nkeep intact\n"
	const customTopic = "# User custom topic\nkeep intact\n"
	if err := os.WriteFile(filepath.Join(helpDir, "memory.md"), []byte(customMemory), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpDir, "custom.md"), []byte(customTopic), 0o600); err != nil {
		t.Fatal(err)
	}

	// Even before writeRouterFiles runs again, readRouterHelp must prefer
	// ROUTER.md for all 7 stale built-in files rather than returning stale files
	// rendered with /opt/old/collie, while honoring custom help/memory.md and help/custom.md.
	for _, topic := range inlined {
		got, err := readRouterHelp(dir, topic)
		if err != nil {
			t.Fatalf("readRouterHelp(%q) before cleanup: %v", topic, err)
		}
		if strings.Contains(got, "/opt/old/collie") {
			t.Fatalf("readRouterHelp(%q) was shadowed by stale legacy file:\n%s", topic, got)
		}
		if !strings.HasPrefix(got, inlinedHelpSections[topic]) {
			t.Fatalf("readRouterHelp(%q) did not read ROUTER.md section %q:\n%s", topic, inlinedHelpSections[topic], got)
		}
	}
	if got, err := readRouterHelp(dir, "memory"); err != nil || got != customMemory {
		t.Fatalf("readRouterHelp(memory) = %q, %v; want custom file", got, err)
	}
	if got, err := readRouterHelp(dir, "custom"); err != nil || got != customTopic {
		t.Fatalf("readRouterHelp(custom) = %q, %v; want custom file", got, err)
	}

	// Running writeRouterFiles after a settings change must delete only the 7
	// untouched built-in files, keep the 6 on-demand files, and preserve custom
	// help/memory.md and help/custom.md.
	sp.st.Settings.AskPermissions = true
	sp.st.Settings.ReplyChars = 321
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	for _, topic := range inlined {
		if _, err := os.Stat(filepath.Join(helpDir, topic+".md")); !os.IsNotExist(err) {
			t.Fatalf("legacy inlined help/%s.md was not removed: err=%v", topic, err)
		}
	}
	workersBody, err := readRouterHelp(dir, "workers")
	if err != nil || !strings.Contains(workersBody, "is `ask-before-tool`.") {
		t.Fatalf("workers help did not reflect updated AskPermissions setting: err=%v\n%s", err, workersBody)
	}
	repliesBody, err := readRouterHelp(dir, "replies")
	if err != nil || !strings.Contains(repliesBody, "321") {
		t.Fatalf("replies help did not reflect updated ReplyChars setting: err=%v\n%s", err, repliesBody)
	}
	for _, kept := range []string{"timers", "richtext", "external", "workbench", "okr", "kb"} {
		if _, err := os.Stat(filepath.Join(helpDir, kept+".md")); err != nil {
			t.Fatalf("on-demand help/%s.md missing after writeRouterFiles: %v", kept, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(helpDir, "memory.md")); err != nil || string(got) != customMemory {
		t.Fatalf("custom help/memory.md changed: %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(helpDir, "custom.md")); err != nil || string(got) != customTopic {
		t.Fatalf("custom help/custom.md changed: %q, %v", got, err)
	}

	// User-authored files sharing the exact same filename as an inlined topic
	// AND copies based on v2026.1227.7 with a custom appended appendix must NOT
	// be deleted on regeneration and must still be returned by readRouterHelp.
	appendedCLI := legacyBuiltInHelpFixture(t, "cli", "duomu") + "\n## Local appendix\nKeep my custom CLI shortcuts.\n"
	const userWorkers = "# My custom workers notes\nkeep me\n"
	if err := os.WriteFile(filepath.Join(helpDir, "cli.md"), []byte(appendedCLI), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpDir, "workers.md"), []byte(userWorkers), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(helpDir, "cli.md")); err != nil || string(got) != appendedCLI {
		t.Fatalf("legacy help/cli.md with custom appendix was deleted or modified: err=%v", err)
	}
	if got, err := os.ReadFile(filepath.Join(helpDir, "workers.md")); err != nil || string(got) != userWorkers {
		t.Fatalf("user-authored help/workers.md was deleted or modified: %q, %v", got, err)
	}
	if got, err := readRouterHelp(dir, "cli"); err != nil || got != appendedCLI {
		t.Fatalf("readRouterHelp(cli) did not preserve appended custom file: err=%v", err)
	}
	if got, err := readRouterHelp(dir, "workers"); err != nil || got != userWorkers {
		t.Fatalf("readRouterHelp(workers) = %q, %v; want user-authored file", got, err)
	}

	// Fallback check: an older ROUTER.md without the inlined section still falls
	// back to legacy built-in help/<topic>.md when present.
	oldDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(oldDir, "help"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "ROUTER.md"), []byte("# Old Router\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldLegacyCLI := legacyBuiltInHelpFixture(t, "cli", "collie")
	if err := os.WriteFile(filepath.Join(oldDir, "help", "cli.md"), []byte(oldLegacyCLI), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readRouterHelp(oldDir, "cli"); err != nil || got != oldLegacyCLI {
		t.Fatalf("legacy manual fallback for cli mismatch: err=%v", err)
	}
}

func TestLegacyCLIHelpDefaultsStrictNormalization(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "legacy_help", "cli.md"))
	if err != nil {
		t.Fatalf("read legacy cli fixture: %v", err)
	}
	renderCLI := func(defaultsLine string) string {
		return strings.NewReplacer(
			"{{BIN}}", "/opt/old/collie",
			"{{WDEFAULTS}}", defaultsLine,
		).Replace(string(raw))
	}

	// All legitimate historical workerDefaultsText variants must match and clean up.
	validVariants := []struct {
		name string
		st   WorkerAgentSettings
	}{
		{"agent-chosen model", WorkerAgentSettings{WorkerKind: "claude"}},
		{"explicit model", WorkerAgentSettings{WorkerKind: "claude", WorkerModel: "sonnet"}},
		{"explicit model with effort", WorkerAgentSettings{WorkerKind: "codex", WorkerMachine: "mac", WorkerCwd: "/Users/me/My, Repo", WorkerModel: "gpt-5", WorkerEffort: "high"}},
		{"alias supplies model", WorkerAgentSettings{WorkerKind: "claude", WorkerAlias: "fast"}},
		{"alias with effort", WorkerAgentSettings{WorkerKind: "claude", WorkerAlias: "fast", WorkerEffort: "medium"}},
		{"empty kind default", WorkerAgentSettings{}},
	}
	for _, tc := range validVariants {
		body := renderCLI(workerDefaultsText(tc.st))
		if !isLegacyInlinedHelpFile("cli", []byte(body)) {
			t.Fatalf("valid variant %q (%s) was not recognized as legacy cli.md", tc.name, workerDefaultsText(tc.st))
		}
	}

	// Appending any custom rule/free text before the trailing period on the
	// Defaults: line must NOT normalize to {{WDEFAULTS}} and must preserve the file.
	baseDefaults := workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude", WorkerModel: "sonnet"})
	customDefaultsCases := []struct {
		name string
		line string
	}{
		{"semicolon team rule", baseDefaults + "; team rule: always pass --effort high"},
		{"parenthetical note", baseDefaults + " (team override for prod)"},
		{"extra unknown key", baseDefaults + `, note "always review diffs"`},
		{"trailing text after effort", workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude", WorkerModel: "sonnet", WorkerEffort: "high"}) + "; extra rule"},
		{"trailing text after alias", workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude", WorkerAlias: "fast"}) + "; extra rule"},
		{"trailing text after agent model", workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude"}) + "; prefer opus"},
	}

	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "duomu", st: &State{}}
	dir := sp.routerDir()
	helpDir := filepath.Join(dir, "help")
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range customDefaultsCases {
		customCLI := renderCLI(tc.line)
		if isLegacyInlinedHelpFile("cli", []byte(customCLI)) {
			t.Fatalf("custom Defaults case %q was falsely matched as legacy built-in cli.md", tc.name)
		}
		if err := os.WriteFile(filepath.Join(helpDir, "cli.md"), []byte(customCLI), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(helpDir, "cli.md")); err != nil || string(got) != customCLI {
			t.Fatalf("custom Defaults case %q was deleted or modified on writeRouterFiles: err=%v", tc.name, err)
		}
		if got, err := readRouterHelp(dir, "cli"); err != nil || got != customCLI {
			t.Fatalf("readRouterHelp(cli) did not preserve custom Defaults case %q: err=%v", tc.name, err)
		}
	}

	// Confirm a clean valid historical variant IS removed when written back.
	cleanValid := renderCLI(workerDefaultsText(WorkerAgentSettings{WorkerKind: "claude", WorkerAlias: "fast", WorkerEffort: "high"}))
	if err := os.WriteFile(filepath.Join(helpDir, "cli.md"), []byte(cleanValid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(helpDir, "cli.md")); !os.IsNotExist(err) {
		t.Fatalf("clean valid legacy cli.md variant was not removed: err=%v", err)
	}
}
