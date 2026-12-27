package duomu

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRouterDocPermissionModeAndRichReply(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	for _, tc := range []struct {
		ask  bool
		mode string
	}{{false, "bypass"}, {true, "ask-before-tool"}} {
		sp.st.Settings.AskPermissions = tc.ask
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		var fullDoc string
		for _, name := range []string{"ROUTER.md", "CLAUDE.md", "AGENTS.md"} {
			data, err := os.ReadFile(filepath.Join(sp.routerDir(), name))
			if err != nil {
				t.Fatal(err)
			}
			doc := string(data)
			if fullDoc == "" {
				fullDoc = doc
			} else if doc != fullDoc {
				t.Errorf("%s differs from ROUTER.md", name)
			}
			mustInclude(t, doc, "is `"+tc.mode+"`.", "## Replies", "## Memory", "## Task follow-up", "## Worker and webhook events", "## Authorization and recovery")
			if strings.Contains(doc, "{{") {
				t.Errorf("%s: placeholder left in generated prompt", name)
			}
		}
		// Verify GEMINI.md + split .agents/rules/router-part*.md stay strictly under 23.5 KB each and reconstruct ROUTER.md verbatim.
		var gParts strings.Builder
		gMain, err := os.ReadFile(filepath.Join(sp.routerDir(), "GEMINI.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(gMain) > geminiRuleMaxBytes {
			t.Errorf("GEMINI.md size %d exceeds %dB cap", len(gMain), geminiRuleMaxBytes)
		}
		gParts.Write(gMain)
		rulesDir := filepath.Join(sp.routerDir(), ".agents", "rules")
		entries, err := os.ReadDir(rulesDir)
		if err != nil {
			t.Fatalf("expected split rules dir for %dB manual: %v", len(fullDoc), err)
		}
		var partNames []string
		for _, e := range entries {
			if isGeminiRouterPart(e.Name()) {
				partNames = append(partNames, e.Name())
			}
		}
		sort.Slice(partNames, func(i, j int) bool {
			ni, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(partNames[i], "router-part"), ".md"))
			nj, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(partNames[j], "router-part"), ".md"))
			return ni < nj
		})
		if len(partNames) == 0 {
			t.Fatalf("expected router-part*.md files for %dB manual", len(fullDoc))
		}
		var partSizes []string
		for _, name := range partNames {
			b, err := os.ReadFile(filepath.Join(rulesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > geminiRuleMaxBytes {
				t.Errorf("%s size %d exceeds strict %dB cap", name, len(b), geminiRuleMaxBytes)
			}
			if !strings.HasPrefix(string(b), geminiRuleFrontmatter) {
				t.Errorf("%s missing always_on frontmatter", name)
			}
			partSizes = append(partSizes, fmt.Sprintf("%s=%dB", name, len(b)))
			gParts.WriteString(strings.TrimPrefix(string(b), geminiRuleFrontmatter))
		}
		t.Logf("mode=%s ROUTER.md=%dB GEMINI.md=%dB parts=%v", tc.mode, len(fullDoc), len(gMain), partSizes)
		gDoc := gParts.String()
		if gDoc != fullDoc {
			t.Errorf("reconstructed GEMINI.md + router-part*.md (%dB) differs from ROUTER.md (%dB)", len(gDoc), len(fullDoc))
		}
		mustInclude(t, gDoc, "is `"+tc.mode+"`.", "## Replies", "## Memory", "## Task follow-up", "## Worker and webhook events", "## Authorization and recovery")
		if strings.Contains(gDoc, "{{") {
			t.Errorf("GEMINI split rules: placeholder left in generated prompt")
		}
	}
}

// The manual names every command and flag an event or reply flow relies on.
func TestRouterDocWorkflowCommands(t *testing.T) {
	mustInclude(t, routerDoc,
		"task start SLUG", "task review SLUG --worker WORKER", "task progress SLUG --detail",
		"task list", "task review SLUG --version N", "task wait SLUG --decision ENTRY",
		"task resolve SLUG --detail", "task close SLUG --outcome done", "task close SLUG --outcome abandoned",
		"tasks/done/", "--file PATH", "machine:/absolute/path", "[--opt CHOICE]", "[--check]",
		"reply --re wbask-", "reply --inbox LINK", "--draft TEXT", "ext list", "ext do",
		"reply --thread THREAD --re WORKER_EVENT_ID", "reply --to wechat", "spawn --re ID",
		"timer add", "timer ls", "timer rm ID")
}

func TestRouterDocLateReplyContextLead(t *testing.T) {
	const guidance = `For external or forwarded request acknowledgements and asynchronous, delayed,
topic-switching or timer updates, make the first sentence identify who is
reporting, the original conversation and request, and why the update is
arriving now; use the actual worker name when one did the work.`
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ROUTER.md"} {
		data, err := os.ReadFile(filepath.Join(sp.routerDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		mustInclude(t, string(data), guidance)
	}
}

func TestRouterDocWorkerDefaultsAndColdStart(t *testing.T) {
	sp := &Super{s: &Server{}, dir: t.TempDir(), bin: "collie", st: &State{}}
	sp.st.Settings.WorkerAgentSettings = WorkerAgentSettings{
		WorkerKind: "codex", WorkerMachine: "node-1", WorkerCwd: "/opt/work",
		WorkerModel: "stored-model", WorkerEffort: "high", WorkerAlias: "test-launcher",
	}
	read := func() string {
		t.Helper()
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(sp.routerDir(), "ROUTER.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	doc := read()
	mustInclude(t, doc, `kind "codex", computer "node-1", cwd "/opt/work"`, `alias "test-launcher" (supplies the model)`, `effort "high"`)
	if strings.Contains(doc, "stored-model") || strings.Contains(doc, "{{WDEFAULTS}}") {
		t.Fatal("manual has a stale model or unresolved defaults")
	}
	sp.st.Settings.WorkerAlias = ""
	sp.st.Settings.WorkerMachine = ""
	mustInclude(t, read(), `computer "hub"`, `model "stored-model"`)
	mustInclude(t, sp.sessionStart(), sessionStartMark, "ROUTER.md", "memory/instructions.md")
}

func TestRouterConditionalReplyKeepsScreenBoundary(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	prompt := sp.deliveryPrompt(routerName, "/opt/bin/collie", []*Trigger{{ID: "t3", Text: "rate limit reached"}}, larkDelivery{}, false, 120)
	_, guide, found := strings.Cut(prompt, "\n"+routerReplyGuidance)
	if !found {
		t.Fatal("delivery is missing the reply and screen boundary")
	}
	mustInclude(t, guide, "only for an answer, verified result or decision", "/opt/bin/collie reply", "≤120 characters", "Follow each event’s return instructions")
	for _, boundary := range []string{routerReplyGuidance + guide, "Reply with `collie reply`, usually ≤120 characters."} {
		screen := "rate limit reached\n" + boundary
		if msg, _ := routerScreenError(screen+"\nDone\n❯", false); msg != "" {
			t.Fatalf("counted a prompt echo as an API stop: %q", msg)
		}
		if msg, kind := routerScreenError(screen+"\nrate limit reached\n❯", false); msg != "rate limit reached" || kind != stopQuota {
			t.Fatalf("missed a real failure following the prompt: %q (%v)", msg, kind)
		}
	}
}

func TestReplyLengthWarningIsForPlainUpdates(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Settings.ReplyChars = 5
	long := "one two three four five six seven"
	if _, warn, err := sp.reply("", long, "", nil, false, nil, nil, "", "", ""); err != nil || !strings.Contains(warn, "reply is 7 characters") {
		t.Fatalf("plain update: warning = %q", warn)
	}
	if _, warn, err := sp.reply("", long, "", []string{"Ship it", "Hold"}, false, nil, nil, "", "", ""); err != nil || warn != "" {
		t.Fatalf("decision message: warning = %q", warn)
	}
	if _, warn, err := sp.reply("", long, "", nil, false, nil, []replyFile{{}}, "", "", ""); err != nil || warn != "" {
		t.Fatalf("reply with a report attached: warning = %q", warn)
	}
}

func TestRouterDocTopicCheckAcknowledgement(t *testing.T) {
	const rule = "quote it in a reply, or send a chat message\n  in the same topic"
	if count := strings.Count(routerDoc, rule); count != 1 {
		t.Fatalf("topic acknowledgement rule occurs %d times, want 1 in ROUTER.md (inlined & deduplicated)", count)
	}
}

func TestWriteGeminiRouterFilesSplitShrinkCleanupAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, ".agents", "rules")

	// 1. Short doc: no split, does not create .agents/rules.
	shortDoc := "# Short\n\n## Section A\nhello\n"
	if err := writeGeminiRouterFiles(dir, shortDoc); err != nil {
		t.Fatal(err)
	}
	gotShort, err := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
	if err != nil || string(gotShort) != shortDoc {
		t.Fatalf("short GEMINI.md = %q, err=%v", gotShort, err)
	}
	if _, err := os.Stat(rulesDir); !os.IsNotExist(err) {
		t.Fatalf("short doc should not create %s, err=%v", rulesDir, err)
	}

	// 2. Large doc needing 3 parts (> 2 * geminiRuleMaxBytes), plus a custom user rule file.
	sec := func(name string, size int) string {
		head := "## " + name + "\n"
		body := strings.Repeat("x", max(0, size-len(head)-1)) + "\n"
		return head + body
	}
	doc3 := "# Header\n" + sec("One", 15000) + sec("Two", 15000) + sec("Three", 15000) + sec("Four", 10000)
	if err := os.MkdirAll(rulesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	customRulePath := filepath.Join(rulesDir, "custom-user.md")
	if err := os.WriteFile(customRulePath, []byte("keep-me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeGeminiRouterFiles(dir, doc3); err != nil {
		t.Fatal(err)
	}
	verifySplit := func(wantDoc string, wantParts int) {
		t.Helper()
		mainBytes, err := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(mainBytes) > geminiRuleMaxBytes {
			t.Fatalf("GEMINI.md size %d exceeds %d", len(mainBytes), geminiRuleMaxBytes)
		}
		var joined strings.Builder
		joined.Write(mainBytes)
		entries, err := os.ReadDir(rulesDir)
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".duomu-archive-") {
				t.Fatalf("stray temp file left in rules dir: %s", e.Name())
			}
			if isGeminiRouterPart(e.Name()) {
				parts = append(parts, e.Name())
			}
		}
		sort.Strings(parts)
		if len(parts) != wantParts {
			t.Fatalf("router-part count = %d (%v), want %d", len(parts), parts, wantParts)
		}
		for i, name := range parts {
			wantName := fmt.Sprintf("router-part%d.md", i+2)
			if name != wantName {
				t.Fatalf("part[%d] = %q, want %q", i, name, wantName)
			}
			b, err := os.ReadFile(filepath.Join(rulesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > geminiRuleMaxBytes {
				t.Fatalf("%s size %d exceeds strict %d cap", name, len(b), geminiRuleMaxBytes)
			}
			if !strings.HasPrefix(string(b), geminiRuleFrontmatter) {
				t.Fatalf("%s missing always_on frontmatter", name)
			}
			joined.WriteString(strings.TrimPrefix(string(b), geminiRuleFrontmatter))
		}
		if joined.String() != wantDoc {
			t.Fatalf("joined len=%d != want len=%d", joined.Len(), len(wantDoc))
		}
		// Ensure custom user rule survived.
		if got, err := os.ReadFile(customRulePath); err != nil || string(got) != "keep-me\n" {
			t.Fatalf("custom user rule disturbed: %q, %v", got, err)
		}
		// Ensure no stray temp files in root dir.
		rootEntries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range rootEntries {
			if strings.HasPrefix(e.Name(), ".duomu-archive-") {
				t.Fatalf("stray temp file left in root dir: %s", e.Name())
			}
		}
	}
	verifySplit(doc3, 3)

	// 3. Idempotency: rewriting the exact same doc succeeds without altering files.
	infoBefore, err := os.Stat(filepath.Join(rulesDir, "router-part2.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeGeminiRouterFiles(dir, doc3); err != nil {
		t.Fatal(err)
	}
	infoAfter, err := os.Stat(filepath.Join(rulesDir, "router-part2.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(infoBefore, infoAfter) {
		t.Fatalf("idempotent rewrite replaced unchanged router-part2.md")
	}
	verifySplit(doc3, 3)

	// 4. Shrink from 3 overflow parts to 1 overflow part: stale router-part3.md & router-part4.md must be removed.
	doc2 := "# Header\n" + sec("One", 15000) + sec("Two", 15000)
	if err := writeGeminiRouterFiles(dir, doc2); err != nil {
		t.Fatal(err)
	}
	verifySplit(doc2, 1)

	// 5. Shrink back below single-file threshold: all router-part*.md must be removed while custom-user.md remains.
	if err := writeGeminiRouterFiles(dir, shortDoc); err != nil {
		t.Fatal(err)
	}
	verifySplit(shortDoc, 0)
}

func TestSplitMarkdownForRuleLimitEdgeCases(t *testing.T) {
	t.Run("frontmatter budget strictly respected on exact boundary", func(t *testing.T) {
		dir := t.TempDir()
		partMax := geminiRuleMaxBytes - len(geminiRuleFrontmatter)
		sec1 := "## First\n" + strings.Repeat("a", geminiRuleMaxBytes-len("## First\n")-1) + "\n"
		sec2 := "## Second\n" + strings.Repeat("b", partMax-len("## Second\n")-1) + "\n"
		doc := sec1 + sec2
		if err := writeGeminiRouterFiles(dir, doc); err != nil {
			t.Fatal(err)
		}
		mainBytes, err := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
		if err != nil {
			t.Fatal(err)
		}
		part2Bytes, err := os.ReadFile(filepath.Join(dir, ".agents", "rules", "router-part2.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(mainBytes) != geminiRuleMaxBytes {
			t.Fatalf("GEMINI.md = %dB, want %dB", len(mainBytes), geminiRuleMaxBytes)
		}
		if len(part2Bytes) != geminiRuleMaxBytes {
			t.Fatalf("router-part2.md = %dB, want exact %dB cap", len(part2Bytes), geminiRuleMaxBytes)
		}
	})

	t.Run("fenced code block with ## heading is not split inside fence", func(t *testing.T) {
		fenced := "## Code\n```md\n## Not a section heading\nbody\n```\n"
		doc := "# Intro\n" + strings.Repeat("x", 120) + "\n" + fenced + "## Tail\nend\n"
		chunks := splitMarkdownForRuleLimit(doc, 160, 140)
		if strings.Join(chunks, "") != doc {
			t.Fatal("round-trip mismatch")
		}
		foundFenced := false
		for _, ch := range chunks {
			if strings.Contains(ch, "```md\n## Not a section heading\nbody\n```") {
				foundFenced = true
			}
		}
		if !foundFenced {
			t.Fatalf("fenced block was broken across chunks: %q", chunks)
		}
	})

	t.Run("oversized single section and multibyte UTF-8 line stay within cap", func(t *testing.T) {
		hugeSub := "### Sub\n" + strings.Repeat("中文测试行\n", 2000)
		hugeLine := "### Line\n" + strings.Repeat("汉", 9000) + "\n"
		doc := "## Huge\n" + hugeSub + hugeLine
		partMax := geminiRuleMaxBytes - len(geminiRuleFrontmatter)
		chunks := splitMarkdownForRuleLimit(doc, geminiRuleMaxBytes, partMax)
		if len(chunks) < 3 {
			t.Fatalf("expected oversized section to split into >=3 chunks, got %d", len(chunks))
		}
		for i, ch := range chunks {
			limit := partMax
			if i == 0 {
				limit = geminiRuleMaxBytes
			}
			if len(ch) > limit {
				t.Fatalf("chunk[%d] len %d exceeds %d", i, len(ch), limit)
			}
			if !utf8.ValidString(ch) {
				t.Fatalf("chunk[%d] split a UTF-8 rune", i)
			}
		}
		if strings.Join(chunks, "") != doc {
			t.Fatal("round-trip mismatch on oversized section")
		}
	})
}

func TestWriteRouterFilesSyncsGeminiPartsToRemoteNode(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
	hubMain := readTestFile(t, hubDir, "GEMINI.md")
	nodeMain := readTestFile(t, nodeDir, "GEMINI.md")
	if !bytes.Equal(hubMain, nodeMain) || len(nodeMain) > geminiRuleMaxBytes {
		t.Fatalf("remote GEMINI.md mismatch or oversize: hub=%d node=%d", len(hubMain), len(nodeMain))
	}
	hubPart2 := readTestFile(t, hubDir, ".agents/rules/router-part2.md")
	nodePart2 := readTestFile(t, nodeDir, ".agents/rules/router-part2.md")
	if !bytes.Equal(hubPart2, nodePart2) || len(nodePart2) > geminiRuleMaxBytes {
		t.Fatalf("remote router-part2.md mismatch or oversize: hub=%d node=%d", len(hubPart2), len(nodePart2))
	}
	// Shrinking below single-file cap removes router-part*.md on hub and syncs deletions to node.
	if err := writeGeminiRouterFiles(hubDir, "# Short\n"); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md")); !os.IsNotExist(err) {
		t.Fatalf("stale remote router-part2.md should be removed after shrink, got err=%v", err)
	}
}
