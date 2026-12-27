package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
			if !strings.HasPrefix(string(b), geminiRuleHeader) {
				t.Errorf("%s missing always_on frontmatter + ownership marker", name)
			}
			partSizes = append(partSizes, fmt.Sprintf("%s=%dB", name, len(b)))
			gParts.WriteString(strings.TrimPrefix(string(b), geminiRuleHeader))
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
			if !strings.HasPrefix(string(b), geminiRuleHeader) {
				t.Fatalf("%s missing always_on frontmatter + ownership marker", name)
			}
			joined.WriteString(strings.TrimPrefix(string(b), geminiRuleHeader))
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
		partMax := geminiRuleMaxBytes - len(geminiRuleHeader)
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
		chunks, err := splitMarkdownForRuleLimit(doc, 160, 140)
		if err != nil {
			t.Fatal(err)
		}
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
		partMax := geminiRuleMaxBytes - len(geminiRuleHeader)
		chunks, err := splitMarkdownForRuleLimit(doc, geminiRuleMaxBytes, partMax)
		if err != nil {
			t.Fatal(err)
		}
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

func TestWriteGeminiRouterFilesPreservesCustomAndUnmanagedRuleFiles(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, ".agents", "rules")
	if err := os.MkdirAll(rulesDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Custom rule files with router-part* prefixes or non-canonical numbers, plus an unmanaged numbered file.
	keepFiles := map[string]string{
		"router-part-personal.md": "personal rule\n",
		"router-part0.md":         "zero rule\n",
		"router-part1.md":         "one rule\n",
		"router-part02.md":        "padded rule\n",
		"router-part9.md":         "---\ntrigger: always_on\n---\nuser-authored numbered rule\n",
	}
	for name, content := range keepFiles {
		if err := os.WriteFile(filepath.Join(rulesDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Generate a short manual: must NOT remove any custom or unmanaged files.
	const v1 = "# Short v1\nhello\n"
	if err := writeGeminiRouterFiles(dir, v1); err != nil {
		t.Fatal(err)
	}
	for name, want := range keepFiles {
		got, err := os.ReadFile(filepath.Join(rulesDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s disturbed after short write: got=%q err=%v", name, got, err)
		}
	}

	// Place an unmanaged file at router-part2.md; spilling into part 2 must report conflict
	// and preserve BOTH router-part2.md and the previous GEMINI.md intact.
	const userPart2 = "---\ntrigger: always_on\n---\nmy own router-part2\n"
	if err := os.WriteFile(filepath.Join(rulesDir, "router-part2.md"), []byte(userPart2), 0o600); err != nil {
		t.Fatal(err)
	}
	bigDoc := "## Sec1\n" + strings.Repeat("a", 15000) + "\n## Sec2\n" + strings.Repeat("b", 15000) + "\n"
	if err := writeGeminiRouterFiles(dir, bigDoc); err == nil {
		t.Fatal("expected conflict error when router-part2.md is occupied by unmanaged user file")
	}
	if got, err := os.ReadFile(filepath.Join(rulesDir, "router-part2.md")); err != nil || string(got) != userPart2 {
		t.Fatalf("unmanaged router-part2.md overwritten: got=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "GEMINI.md")); err != nil || string(got) != v1 {
		t.Fatalf("previous GEMINI.md clobbered on conflict: got=%q err=%v", got, err)
	}
}

func TestWriteGeminiRouterFilesFailedPublishKeepsPreviousSetAndBlocksLaunchSync(t *testing.T) {
	t.Run("hub blocking directory keeps previous complete set", func(t *testing.T) {
		dir := t.TempDir()
		const prevMain = "# Complete v1 GEMINI\n"
		if err := writeGeminiRouterFiles(dir, prevMain); err != nil {
			t.Fatal(err)
		}
		// Block router-part2.md with a directory so publishing a multi-part update fails.
		blocker := filepath.Join(dir, ".agents", "rules", "router-part2.md")
		if err := os.MkdirAll(blocker, 0o700); err != nil {
			t.Fatal(err)
		}
		bigDoc := "## PartA\n" + strings.Repeat("x", 15000) + "\n## PartB\n" + strings.Repeat("y", 15000) + "\n"
		if err := writeGeminiRouterFiles(dir, bigDoc); err == nil {
			t.Fatal("expected error when router-part2.md is blocked by a directory")
		}
		if got, err := os.ReadFile(filepath.Join(dir, "GEMINI.md")); err != nil || string(got) != prevMain {
			t.Fatalf("previous GEMINI.md was replaced by partial publish: len=%d err=%v", len(got), err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".duomu-archive-") {
				t.Fatalf("stray temp file left after failed publish: %s", e.Name())
			}
		}
	})

	t.Run("mid-commit rename failure rolls back already renamed files", func(t *testing.T) {
		dir := t.TempDir()
		p1 := filepath.Join(dir, "part2.md")
		p2 := filepath.Join(dir, "part3.md")
		p3 := filepath.Join(dir, "GEMINI.md")
		if err := os.WriteFile(p1, []byte("old-part2"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p3, []byte("old-main"), 0o600); err != nil {
			t.Fatal(err)
		}
		s1, err := stageArchiveFile(p1, []byte("new-part2"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		s2, err := stageArchiveFile(p2, []byte("new-part3"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		s3, err := stageArchiveFile(p3, []byte("new-main"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		ops := []stagedFileOp{
			{target: p1, staged: s1, hadPrev: true, prevBytes: []byte("old-part2")},
			{target: p2, staged: s2, hadPrev: false},
			{target: p3, staged: s3, hadPrev: true, prevBytes: []byte("old-main")},
		}
		calls := 0
		err = commitStagedFiles(ops, func(oldpath, newpath string) error {
			calls++
			if calls == 3 {
				return errors.New("injected rename failure")
			}
			return os.Rename(oldpath, newpath)
		})
		if err == nil {
			t.Fatal("expected error from injected rename failure")
		}
		if got, err := os.ReadFile(p1); err != nil || string(got) != "old-part2" {
			t.Fatalf("p1 not rolled back: got=%q err=%v", got, err)
		}
		if _, err := os.Stat(p2); !os.IsNotExist(err) {
			t.Fatalf("newly created p2 not removed on rollback: err=%v", err)
		}
		if got, err := os.ReadFile(p3); err != nil || string(got) != "old-main" {
			t.Fatalf("p3 altered despite failed rename: got=%q err=%v", got, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".duomu-archive-") {
				t.Fatalf("stray temp file left after rollback: %s", e.Name())
			}
		}
	})

	t.Run("remote node apply failure preserves previous node GEMINI.md", func(t *testing.T) {
		sp, hubDir, nodeDir := remoteRig(t)
		const prevNodeMain = "# Complete Node v1 GEMINI\n"
		writeTestFile(t, hubDir, "GEMINI.md", []byte(prevNodeMain))
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := string(readTestFile(t, nodeDir, "GEMINI.md")); got != prevNodeMain {
			t.Fatalf("initial sync did not populate node GEMINI.md: got=%q", got)
		}
		// Block router-part2.md on the remote node with a directory.
		if err := os.MkdirAll(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err == nil {
			t.Fatal("expected remote sync to fail when node router-part2.md is blocked")
		}
		if got := string(readTestFile(t, nodeDir, "GEMINI.md")); got != prevNodeMain {
			t.Fatalf("node GEMINI.md was partially replaced: len=%d", len(got))
		}
	})

	t.Run("launch does not sync or start router when writeRouterFiles fails", func(t *testing.T) {
		sp, f, hubDir, nodeDir := remoteLaunchRig(t)
		fullState(t, sp)
		const prevMain = "# Complete v1 GEMINI\n"
		writeTestFile(t, hubDir, "GEMINI.md", []byte(prevMain))
		writeTestFile(t, nodeDir, "GEMINI.md", []byte(prevMain))
		// Block hub router-part2.md so writeRouterFiles fails during launch.
		if err := os.MkdirAll(filepath.Join(hubDir, ".agents", "rules", "router-part2.md"), 0o700); err != nil {
			t.Fatal(err)
		}
		launchRouter(t, sp)
		if f.count("agent.start") != 0 {
			t.Fatalf("router should not launch after writeRouterFiles failure, got %d starts", f.count("agent.start"))
		}
		if got := string(readTestFile(t, hubDir, "GEMINI.md")); got != prevMain {
			t.Fatalf("hub GEMINI.md changed after failed launch write: len=%d", len(got))
		}
		if got := string(readTestFile(t, nodeDir, "GEMINI.md")); got != prevMain {
			t.Fatalf("node GEMINI.md changed after failed launch write: len=%d", len(got))
		}
	})
}

func TestSplitMarkdownForRuleLimitFencePreservationAndContinuation(t *testing.T) {
	t.Run("normal fenced block in oversized section moves whole instead of splitting", func(t *testing.T) {
		plain := "## Huge\n" + strings.Repeat("plain line of normal text\n", 885) // ~23,018 B
		fenceBody := strings.Repeat("echo 'command line example'\n", 171)        // ~4,788 B
		fenced := "~~~sh\n" + fenceBody + "~~~\n"
		tail := "trailing paragraph after fence\n"
		doc := plain + fenced + tail

		partMax := geminiRuleMaxBytes - len(geminiRuleHeader)
		chunks, err := splitMarkdownForRuleLimit(doc, geminiRuleMaxBytes, partMax)
		if err != nil {
			t.Fatal(err)
		}
		if len(chunks) != 2 {
			t.Fatalf("expected 2 chunks, got %d", len(chunks))
		}
		if len(chunks[0]) > geminiRuleMaxBytes || len(chunks[1]) > partMax {
			t.Fatalf("chunk sizes exceed cap: chunk0=%d chunk1=%d", len(chunks[0]), len(chunks[1]))
		}
		if strings.Contains(chunks[0], "~~~sh") {
			t.Fatalf("fenced block was split into chunk 0 instead of moving whole to chunk 1")
		}
		if !strings.Contains(chunks[1], fenced) {
			t.Fatalf("fenced block not preserved whole in chunk 1")
		}
		if strings.Join(chunks, "") != doc {
			t.Fatal("round-trip mismatch")
		}
	})

	t.Run("closing fence requires matching length and trailing whitespace only", func(t *testing.T) {
		fenced := "````md\n```\n````not-a-close\n## InsideFence\nbody\n````   \n"
		doc := "## Intro\n" + strings.Repeat("x", 120) + "\n## Sec\n" + fenced + "## Tail\nend\n"
		chunks, err := splitMarkdownForRuleLimit(doc, 160, 140)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, ch := range chunks {
			if strings.Contains(ch, fenced) {
				found = true
			}
		}
		if !found {
			t.Fatalf("4-backtick fence was falsely closed or split: %q", chunks)
		}
		if strings.Join(chunks, "") != doc {
			t.Fatal("round-trip mismatch")
		}
	})

	t.Run("single oversized fenced block splits cleanly with valid open and close fences under cap", func(t *testing.T) {
		dir := t.TempDir()
		var body strings.Builder
		for i := 0; i < 900; i++ {
			fmt.Fprintf(&body, "echo 'oversized fenced line %04d padding text'\n", i)
		}
		doc := "## HugeFence\n~~~sh\n" + body.String() + "~~~\n"
		if err := writeGeminiRouterFiles(dir, doc); err != nil {
			t.Fatal(err)
		}
		mainBytes, err := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
		if err != nil {
			t.Fatal(err)
		}
		if len(mainBytes) > geminiRuleMaxBytes {
			t.Fatalf("GEMINI.md size %d exceeds %d", len(mainBytes), geminiRuleMaxBytes)
		}
		rulesDir := filepath.Join(dir, ".agents", "rules")
		entries, err := os.ReadDir(rulesDir)
		if err != nil {
			t.Fatal(err)
		}
		var partNames []string
		for _, e := range entries {
			if isGeminiRouterPart(e.Name()) {
				partNames = append(partNames, e.Name())
			}
		}
		sort.Strings(partNames)
		if len(partNames) == 0 {
			t.Fatal("expected oversized fence to spill into router-part*.md")
		}
		allChunks := []string{string(mainBytes)}
		for _, name := range partNames {
			b, err := os.ReadFile(filepath.Join(rulesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > geminiRuleMaxBytes {
				t.Fatalf("%s size %d exceeds strict %d cap", name, len(b), geminiRuleMaxBytes)
			}
			if !strings.HasPrefix(string(b), geminiRuleHeader) {
				t.Fatalf("%s missing header", name)
			}
			allChunks = append(allChunks, strings.TrimPrefix(string(b), geminiRuleHeader))
		}
		// Every continuation chunk containing the fence must have balanced open/close fences
		// and together reconstruct the exact inner code body.
		var recovered strings.Builder
		for i, ch := range allChunks {
			blocks := splitMarkdownBlocks(ch)
			fenceCount := 0
			for _, blk := range blocks {
				if blk.fence != nil {
					fenceCount++
					if !blk.hasClose {
						t.Fatalf("chunk[%d] has unclosed fenced code block:\n%s", i, ch)
					}
					if blk.fence.openLine != "~~~sh\n" {
						t.Fatalf("chunk[%d] fence open = %q, want ~~~sh\\n", i, blk.fence.openLine)
					}
					recovered.WriteString(blk.body)
				}
			}
			if fenceCount != 1 {
				t.Fatalf("chunk[%d] fenceCount = %d, want 1", i, fenceCount)
			}
		}
		if recovered.String() != body.String() {
			t.Fatalf("recovered fence body len=%d != original len=%d", recovered.Len(), body.Len())
		}
	})

	t.Run("long closing fence with trailing spaces or extra markers normalizes cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			closeLine string
		}{
			{"trailing_spaces", "~~~" + strings.Repeat(" ", 23435) + "\n"},
			{"extra_tildes", strings.Repeat("~", 23435) + "\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				var body strings.Builder
				for i := 0; i < 900; i++ {
					fmt.Fprintf(&body, "echo 'long close line %04d padding payload text'\n", i)
				}
				doc := "## HugeFence\n~~~sh\n" + body.String() + tc.closeLine
				if err := writeGeminiRouterFiles(dir, doc); err != nil {
					t.Fatalf("writeGeminiRouterFiles failed: %v", err)
				}
				mainBytes, err := os.ReadFile(filepath.Join(dir, "GEMINI.md"))
				if err != nil {
					t.Fatal(err)
				}
				if len(mainBytes) > geminiRuleMaxBytes {
					t.Fatalf("GEMINI.md size %d exceeds %d", len(mainBytes), geminiRuleMaxBytes)
				}
				rulesDir := filepath.Join(dir, ".agents", "rules")
				entries, err := os.ReadDir(rulesDir)
				if err != nil {
					t.Fatal(err)
				}
				var partNames []string
				for _, e := range entries {
					if isGeminiRouterPart(e.Name()) {
						partNames = append(partNames, e.Name())
					}
				}
				sort.Strings(partNames)
				if len(partNames) == 0 {
					t.Fatal("expected split parts for 40KB fenced block")
				}
				allChunks := []string{string(mainBytes)}
				for _, name := range partNames {
					b, err := os.ReadFile(filepath.Join(rulesDir, name))
					if err != nil {
						t.Fatal(err)
					}
					if len(b) > geminiRuleMaxBytes {
						t.Fatalf("%s size %d exceeds strict %d cap", name, len(b), geminiRuleMaxBytes)
					}
					allChunks = append(allChunks, strings.TrimPrefix(string(b), geminiRuleHeader))
				}
				var recovered strings.Builder
				for i, ch := range allChunks {
					blocks := splitMarkdownBlocks(ch)
					fenceCount := 0
					for _, blk := range blocks {
						if blk.fence != nil {
							fenceCount++
							if !blk.hasClose {
								t.Fatalf("chunk[%d] has unclosed fence", i)
							}
							recovered.WriteString(blk.body)
						}
					}
					if fenceCount != 1 {
						t.Fatalf("chunk[%d] fenceCount = %d, want 1", i, fenceCount)
					}
				}
				if recovered.String() != body.String() {
					t.Fatalf("recovered body len=%d != original len=%d", recovered.Len(), body.Len())
				}
			})
		}
	})

	t.Run("unfittable fence opening returns error and preserves previous rule set", func(t *testing.T) {
		dir := t.TempDir()
		const prev = "# Valid v1 GEMINI\n"
		if err := writeGeminiRouterFiles(dir, prev); err != nil {
			t.Fatal(err)
		}
		badDoc := "## Bad\n~~~" + strings.Repeat("x", geminiRuleMaxBytes) + "\necho hi\n~~~\n"
		if err := writeGeminiRouterFiles(dir, badDoc); err == nil {
			t.Fatal("expected error for unfittable fence opening marker")
		}
		if got, err := os.ReadFile(filepath.Join(dir, "GEMINI.md")); err != nil || string(got) != prev {
			t.Fatalf("previous GEMINI.md disturbed on fence error: got=%q err=%v", got, err)
		}
	})
}

func TestWriteGeminiRouterFilesShrinkReadOnlyRulesDirPreservesPreviousSet(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses 0500 directory permissions")
	}

	t.Run("hub shrink fails atomically when rules dir is read-only", func(t *testing.T) {
		dir := t.TempDir()
		rulesDir := filepath.Join(dir, ".agents", "rules")
		doc2 := "## PartOne\n" + strings.Repeat("a", 15000) + "\n## PartTwo\n" + strings.Repeat("b", 15000) + "\n"
		if err := writeGeminiRouterFiles(dir, doc2); err != nil {
			t.Fatal(err)
		}
		prevMain := readTestFile(t, dir, "GEMINI.md")
		prevPart2 := readTestFile(t, dir, ".agents/rules/router-part2.md")

		if err := os.Chmod(rulesDir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(rulesDir, 0o700)

		if err := writeGeminiRouterFiles(dir, "# Short v2\n"); err == nil {
			t.Fatal("expected permission error when rules dir is 0500")
		}
		if got := readTestFile(t, dir, "GEMINI.md"); !bytes.Equal(got, prevMain) {
			t.Fatalf("hub GEMINI.md changed despite shrink delete failure: len=%d want=%d", len(got), len(prevMain))
		}
		if got := readTestFile(t, dir, ".agents/rules/router-part2.md"); !bytes.Equal(got, prevPart2) {
			t.Fatalf("hub router-part2.md changed despite shrink delete failure")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".duomu-archive-") {
				t.Fatalf("stray temp file left in hub root: %s", e.Name())
			}
		}
	})

	t.Run("remote node shrink fails atomically when node rules dir is read-only", func(t *testing.T) {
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
		prevNodeMain := readTestFile(t, nodeDir, "GEMINI.md")
		prevNodePart2 := readTestFile(t, nodeDir, ".agents/rules/router-part2.md")

		nodeRulesDir := filepath.Join(nodeDir, ".agents", "rules")
		if err := os.Chmod(nodeRulesDir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(nodeRulesDir, 0o700)

		if err := writeGeminiRouterFiles(hubDir, "# Short v2\n"); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err == nil {
			t.Fatal("expected sync error when node rules dir is 0500")
		}
		if got := readTestFile(t, nodeDir, "GEMINI.md"); !bytes.Equal(got, prevNodeMain) {
			t.Fatalf("node GEMINI.md changed despite shrink delete failure: len=%d want=%d", len(got), len(prevNodeMain))
		}
		if got := readTestFile(t, nodeDir, ".agents/rules/router-part2.md"); !bytes.Equal(got, prevNodePart2) {
			t.Fatalf("node router-part2.md changed despite shrink delete failure")
		}
	})

	t.Run("rollback restores hidden deleted part when subsequent GEMINI.md rename fails", func(t *testing.T) {
		dir := t.TempDir()
		mainPath := filepath.Join(dir, "GEMINI.md")
		partPath := filepath.Join(dir, "router-part2.md")
		if err := os.WriteFile(mainPath, []byte("old-main"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(partPath, []byte(geminiRuleHeader+"old-part2"), 0o600); err != nil {
			t.Fatal(err)
		}
		staged, err := stageArchiveFile(mainPath, []byte("new-short-main"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		ops := []stagedFileOp{{target: mainPath, staged: staged, hadPrev: true, prevBytes: []byte("old-main")}}
		dels := []stagedDeleteOp{newStagedDeleteOp(partPath)}
		calls := 0
		err = commitStagedAndDeletes(ops, dels, func(oldpath, newpath string) error {
			calls++
			if calls == 2 {
				return errors.New("injected GEMINI.md rename failure")
			}
			return os.Rename(oldpath, newpath)
		})
		if err == nil {
			t.Fatal("expected error from injected rename failure")
		}
		if got := string(readTestFile(t, dir, "GEMINI.md")); got != "old-main" {
			t.Fatalf("GEMINI.md = %q, want old-main", got)
		}
		if got := string(readTestFile(t, dir, "router-part2.md")); got != geminiRuleHeader+"old-part2" {
			t.Fatalf("router-part2.md was not restored on rollback: got=%q", got)
		}
	})
}

func TestRemoteSyncStalePullDoesNotOverwriteFreshGeminiRules(t *testing.T) {
	postStarted := make(chan struct{}, 1)
	releasePost := make(chan struct{})
	var pauseNextPost atomic.Bool
	sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/router/files" && pauseNextPost.CompareAndSwap(true, false) {
				postStarted <- struct{}{}
				<-releasePost
			}
			next.ServeHTTP(w, r)
		})
	})

	// Initial sync with bypass mode so both Hub and Node hold identical v1 rules.
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Node modifies GEMINI.md (so sync plans a pull of GEMINI.md), while Hub
	// writes an unrelated note (so sync issues a POST we can pause mid-flight).
	const staleNodeGemini = "# Stale Node Edit GEMINI\n"
	writeTestFile(t, nodeDir, "GEMINI.md", []byte(staleNodeGemini))
	writeTestFile(t, hubDir, "memory/notes/trigger-post.md", []byte("trigger post\n"))

	pauseNextPost.Store(true)
	syncDone := make(chan error, 1)
	go func() {
		syncDone <- sp.syncRouter(context.Background())
	}()

	<-postStarted
	// While sync POST is paused, Hub renders fresh ask-before-tool manual.
	time.Sleep(15 * time.Millisecond)
	sp.mu.Lock()
	sp.st.Settings.AskPermissions = true
	sp.mu.Unlock()
	if err := sp.writeRouterFiles(); err != nil {
		close(releasePost)
		t.Fatal(err)
	}
	wantRouter := readTestFile(t, hubDir, "ROUTER.md")
	wantGemini := readTestFile(t, hubDir, "GEMINI.md")
	wantPart2 := readTestFile(t, hubDir, ".agents/rules/router-part2.md")

	close(releasePost)
	if err := <-syncDone; err != nil {
		t.Fatalf("first sync failed: %v", err)
	}

	// Stale pull must NOT overwrite Hub's newly rendered GEMINI.md.
	if got := readTestFile(t, hubDir, "GEMINI.md"); !bytes.Equal(got, wantGemini) {
		t.Fatalf("stale pull overwrote Hub GEMINI.md: got %dB (%q...), want %dB", len(got), string(got[:min(40, len(got))]), len(wantGemini))
	}
	if got := readTestFile(t, hubDir, ".agents/rules/router-part2.md"); !bytes.Equal(got, wantPart2) {
		t.Fatalf("Hub router-part2.md changed unexpectedly")
	}

	// Next sync pushes the complete fresh ask-before-tool Gemini rule group to Node.
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	nodeMain := readTestFile(t, nodeDir, "GEMINI.md")
	nodePart2 := readTestFile(t, nodeDir, ".agents/rules/router-part2.md")
	if !bytes.Equal(nodeMain, wantGemini) || !bytes.Equal(nodePart2, wantPart2) {
		t.Fatalf("node did not converge to complete fresh Gemini rules")
	}
	reconstructed := string(nodeMain) + strings.TrimPrefix(string(nodePart2), geminiRuleHeader)
	if reconstructed != string(wantRouter) {
		t.Fatalf("reconstructed node Gemini rules (%dB) != ask-before-tool ROUTER.md (%dB)", len(reconstructed), len(wantRouter))
	}

	t.Run("node clock 5s ahead never overwrites hub across two sync rounds", func(t *testing.T) {
		postStarted := make(chan struct{}, 1)
		releasePost := make(chan struct{})
		var pauseNextPost atomic.Bool
		sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/router/files" && pauseNextPost.CompareAndSwap(true, false) {
					postStarted <- struct{}{}
					<-releasePost
				}
				next.ServeHTTP(w, r)
			})
		})

		// Initial sync with bypass mode so both Hub and Node hold identical v1 rules.
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		bypassPart2 := readTestFile(t, nodeDir, ".agents/rules/router-part2.md")

		// Simulate node clock running 5 seconds ahead of Hub with stale/edited Gemini files.
		skewed := time.Now().Add(5 * time.Second)
		const staleNodeGemini = "# Skewed Stale Node GEMINI\n"
		writeTestFile(t, nodeDir, "GEMINI.md", []byte(staleNodeGemini))
		if err := os.Chtimes(filepath.Join(nodeDir, "GEMINI.md"), skewed, skewed); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md"), skewed, skewed); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, hubDir, "memory/notes/skew-trigger.md", []byte("skew trigger\n"))

		pauseNextPost.Store(true)
		syncDone := make(chan error, 1)
		go func() {
			syncDone <- sp.syncRouter(context.Background())
		}()

		<-postStarted
		sp.mu.Lock()
		sp.st.Settings.AskPermissions = true
		sp.mu.Unlock()
		if err := sp.writeRouterFiles(); err != nil {
			close(releasePost)
			t.Fatal(err)
		}
		wantRouter := readTestFile(t, hubDir, "ROUTER.md")
		wantGemini := readTestFile(t, hubDir, "GEMINI.md")
		wantPart2 := readTestFile(t, hubDir, ".agents/rules/router-part2.md")

		close(releasePost)
		if err := <-syncDone; err != nil {
			t.Fatalf("first sync failed: %v", err)
		}

		// Re-skew node files +5s with stale bypass content before round 2 to prove
		// node clock skew cannot win on the follow-up sync either.
		skewed2 := time.Now().Add(5 * time.Second)
		writeTestFile(t, nodeDir, "GEMINI.md", []byte(staleNodeGemini))
		writeTestFile(t, nodeDir, ".agents/rules/router-part2.md", bypassPart2)
		if err := os.Chtimes(filepath.Join(nodeDir, "GEMINI.md"), skewed2, skewed2); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md"), skewed2, skewed2); err != nil {
			t.Fatal(err)
		}

		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatalf("second sync failed: %v", err)
		}
		if got := readTestFile(t, hubDir, "GEMINI.md"); !bytes.Equal(got, wantGemini) {
			t.Fatalf("hub GEMINI.md overwritten by skewed node: got %dB, want %dB", len(got), len(wantGemini))
		}
		if got := readTestFile(t, hubDir, ".agents/rules/router-part2.md"); !bytes.Equal(got, wantPart2) {
			t.Fatalf("hub router-part2.md overwritten by skewed node: got %dB, want %dB", len(got), len(wantPart2))
		}
		nodeMain := readTestFile(t, nodeDir, "GEMINI.md")
		nodePart2 := readTestFile(t, nodeDir, ".agents/rules/router-part2.md")
		if !bytes.Equal(nodeMain, wantGemini) || !bytes.Equal(nodePart2, wantPart2) {
			t.Fatalf("node did not converge to hub ask-before-tool Gemini group on round 2")
		}
		reconstructed := string(nodeMain) + strings.TrimPrefix(string(nodePart2), geminiRuleHeader)
		if reconstructed != string(wantRouter) {
			t.Fatalf("reconstructed node Gemini rules (%dB) != ask-before-tool ROUTER.md (%dB)", len(reconstructed), len(wantRouter))
		}
	})

	t.Run("unmanaged remote router-part2 returns explicit conflict and preserves node files", func(t *testing.T) {
		sp, hubDir, nodeDir := remoteRig(t)
		const prevNodeMain = "# Existing Node GEMINI\n"
		const customPart2 = "---\ntrigger: always_on\n---\n# User-owned part2\n"
		writeTestFile(t, hubDir, "GEMINI.md", []byte(prevNodeMain))
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, nodeDir, ".agents/rules/router-part2.md", []byte(customPart2))
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err == nil {
			t.Fatal("expected explicit conflict error when remote router-part2.md is unmanaged")
		}
		if got := string(readTestFile(t, nodeDir, "GEMINI.md")); got != prevNodeMain {
			t.Fatalf("node GEMINI.md changed despite unmanaged part2 conflict: got=%q", got)
		}
		if got := string(readTestFile(t, nodeDir, ".agents/rules/router-part2.md")); got != customPart2 {
			t.Fatalf("node unmanaged router-part2.md was modified: got=%q", got)
		}
	})
}

func TestRemoteSyncOversizedGeminiGroupRejected(t *testing.T) {
	t.Run("oversized node GEMINI.md fails sync and never installs partial part2", func(t *testing.T) {
		sp, _, nodeDir := remoteRig(t)
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		big := bytes.Repeat([]byte("x"), maxRouterFile+1)
		writeTestFile(t, nodeDir, "GEMINI.md", big)
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err == nil {
			t.Fatal("expected sync error when node GEMINI.md exceeds mirror limit")
		}
		if got := readTestFile(t, nodeDir, "GEMINI.md"); !bytes.Equal(got, big) {
			t.Fatalf("node oversized GEMINI.md was modified: len=%d want=%d", len(got), len(big))
		}
		if _, err := os.Stat(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md")); !os.IsNotExist(err) {
			t.Fatalf("partial router-part2.md was installed despite oversized GEMINI.md: err=%v", err)
		}
	})

	t.Run("oversized node GEMINI.md blocks remote agy router launch", func(t *testing.T) {
		sp, f, _, nodeDir := remoteLaunchRig(t)
		fullState(t, sp)
		sp.st.Settings.RouterKind = "agy"
		sp.s.herdr.remote["mac"].Agents = []string{"agy"}
		binCache.Store("agy", "/usr/bin/true")
		t.Cleanup(func() { binCache.Delete("agy") })

		big := bytes.Repeat([]byte("x"), maxRouterFile+1)
		writeTestFile(t, nodeDir, "GEMINI.md", big)

		launchRouter(t, sp)
		if f.count("agent.start") != 0 {
			t.Fatalf("agy router should not launch when node GEMINI.md is oversized, got %d starts", f.count("agent.start"))
		}
		if got := readTestFile(t, nodeDir, "GEMINI.md"); !bytes.Equal(got, big) {
			t.Fatalf("node oversized GEMINI.md changed during blocked launch: len=%d", len(got))
		}
		if _, err := os.Stat(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md")); !os.IsNotExist(err) {
			t.Fatalf("partial router-part2.md was installed during blocked launch: err=%v", err)
		}
	})

	t.Run("oversized node router-part2.md fails sync and preserves node GEMINI.md", func(t *testing.T) {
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
		prevNodeMain := readTestFile(t, nodeDir, "GEMINI.md")
		bigPart2 := append([]byte(geminiRuleHeader), bytes.Repeat([]byte("y"), maxRouterFile+1)...)
		writeTestFile(t, nodeDir, ".agents/rules/router-part2.md", bigPart2)

		// Update Hub GEMINI group so sync would otherwise push a new GEMINI.md.
		if err := writeGeminiRouterFiles(hubDir, "# Short v2 GEMINI\n"); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err == nil {
			t.Fatal("expected sync error when node router-part2.md exceeds mirror limit")
		}
		if got := readTestFile(t, nodeDir, "GEMINI.md"); !bytes.Equal(got, prevNodeMain) {
			t.Fatalf("node GEMINI.md changed despite oversized router-part2.md: len=%d want=%d", len(got), len(prevNodeMain))
		}
		if got := readTestFile(t, nodeDir, ".agents/rules/router-part2.md"); !bytes.Equal(got, bigPart2) {
			t.Fatalf("node oversized router-part2.md changed: len=%d", len(got))
		}
	})

	t.Run("claude router with oversized node GEMINI.md skips whole Gemini group without installing part2", func(t *testing.T) {
		sp, hubDir, nodeDir := remoteRig(t)
		sp.st.Settings.RouterKind = "claude"
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatal(err)
		}
		big := bytes.Repeat([]byte("x"), maxRouterFile+1)
		writeTestFile(t, nodeDir, "GEMINI.md", big)
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		if err := sp.syncRouter(context.Background()); err != nil {
			t.Fatalf("claude sync should not fail on unused oversized GEMINI.md: %v", err)
		}
		if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), readTestFile(t, hubDir, "ROUTER.md")) {
			t.Fatal("ROUTER.md did not sync for claude router")
		}
		if got := readTestFile(t, nodeDir, "GEMINI.md"); !bytes.Equal(got, big) {
			t.Fatalf("node oversized GEMINI.md changed: len=%d", len(got))
		}
		if _, err := os.Stat(filepath.Join(nodeDir, ".agents", "rules", "router-part2.md")); !os.IsNotExist(err) {
			t.Fatalf("partial router-part2.md was installed alongside oversized GEMINI.md: err=%v", err)
		}
	})
}
