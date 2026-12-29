package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestMemNote(t *testing.T, sp *Super, rel, content string) {
	t.Helper()
	full := filepath.Join(sp.memDir(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sp.invalidateMemorySearchFile(rel)
}

func TestWholeWordContainsPreventsFalseTriggers(t *testing.T) {
	cases := []struct {
		text string
		term string
		want bool
	}{
		{"run the latest build", "test", false},
		{"join the contest tomorrow", "test", false},
		{"deep research notes", "search", false},
		{"sqliteish helper syntax", "sqlite", false},
		{"run unit test suite", "test", true},
		{"use sqlite wal mode", "sqlite", true},
		{"search_docs index", "search", true},
		{"SQLite-WAL config", "sqlite", true},
		{"部署灰度发布步骤", "灰度发布", true},
		{"部署灰度发布步骤", "回滚", false},
	}
	for _, tc := range cases {
		if got := wholeWordContains(tc.text, tc.term); got != tc.want {
			t.Errorf("wholeWordContains(%q, %q) = %v, want %v", tc.text, tc.term, got, tc.want)
		}
	}
}

func TestBuildAutoRecallDirectNoteBudgetAndLargeNoteFallback(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	sp.st.Settings.AutoMemoryRecall = true

	// 1. Small project note (<= 2048 B) is directly injected.
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- Always verify WAL checkpoint before release.\n")
	block, meta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "unrelated question")
	if meta == nil || meta.Mode != "direct" {
		t.Fatalf("expected direct recall meta, got %+v", meta)
	}
	if !strings.Contains(block, "WAL checkpoint") {
		t.Fatalf("expected direct note content in block: %q", block)
	}
	if len(meta.Hits) != 1 || meta.Hits[0].Kind != "direct" {
		t.Fatalf("unexpected hits: %+v", meta.Hits)
	}

	// 2. Project note between 1537 B and 2048 B is directly injected and trimmed so the
	// FINAL serialized block (headers + body + trailing newline) stays <= 1536 B budget.
	midBody := "# alpha\n" + strings.Repeat("rule-line-1234567890\n", 90) // ~1898 bytes
	if len(midBody) <= autoRecallBudgetBytes || len(midBody) > directNoteMaxBytes {
		t.Fatalf("test fixture size = %d, want (1536, 2048]", len(midBody))
	}
	writeTestMemNote(t, sp, "notes/alpha.md", midBody)
	midBlock, midMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "")
	if midMeta == nil || midMeta.Mode != "direct" {
		t.Fatalf("expected direct mode for 1898B note, got %+v", midMeta)
	}
	if len(midBlock) > autoRecallBudgetBytes {
		t.Fatalf("serialized recall block length %d exceeded budget %d", len(midBlock), autoRecallBudgetBytes)
	}
	if midMeta.Bytes != len(midBlock) {
		t.Fatalf("recall meta Bytes=%d != serialized block length %d", midMeta.Bytes, len(midBlock))
	}

	// 3. Project note > 2048 B is NOT direct-injected; falls back to FTS5 keyword recall.
	largeBody := "# alpha\n" + strings.Repeat("filler line without target keyword.\n", 70) + "\n## Canary\nUse bluegreen rollout for alpha gateway.\n"
	if len(largeBody) <= directNoteMaxBytes {
		t.Fatalf("expected large note > 2048 bytes, got %d", len(largeBody))
	}
	writeTestMemNote(t, sp, "notes/alpha.md", largeBody)

	// 3a. Query with 0 FTS hits returns empty string & nil meta (no fallback dump).
	emptyBlock, emptyMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "nonexistenttermxyz")
	if emptyBlock != "" || emptyMeta != nil {
		t.Fatalf("expected empty recall on 0 FTS hits, got block=%q meta=%+v", emptyBlock, emptyMeta)
	}

	// 3b. Query matching keyword in large note recalls via FTS5.
	ftsBlock, ftsMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "how does bluegreen rollout work?")
	if ftsMeta == nil || ftsMeta.Mode != "fts" {
		t.Fatalf("expected fts recall meta for >2KB note, got %+v", ftsMeta)
	}
	if !strings.Contains(ftsBlock, "bluegreen rollout") {
		t.Fatalf("expected FTS snippet in block: %q", ftsBlock)
	}
}

func TestAutoRecallStrictProjectIsolationAndWholeWordGuard(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	sp.st.Settings.AutoMemoryRecall = true

	// Seed project beta's note with a unique keyword "quorum" and a false-trigger word "sqliteish".
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\n- Quorum threshold is 3 nodes.\n- Legacy sqliteish adapter.\n")
	writeTestMemNote(t, sp, "memory.md", "# Global\n- Quorum global note from another context.\n")

	// Enable strict project isolation on alpha.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Instructions:       "Stay strictly inside alpha.",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}

	// Under strict isolation on alpha, querying "quorum" MUST NOT recall beta.md or global memory.md.
	strictBlock, strictMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "check quorum threshold")
	if strictBlock != "" || strictMeta != nil {
		t.Fatalf("strict isolation leaked cross-project memory: block=%q meta=%+v", strictBlock, strictMeta)
	}

	// Turn strict off on alpha -> cross-project FTS recall works for exact keyword "quorum".
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		StrictProjectScope: boolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	looseBlock, looseMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "check quorum threshold")
	if looseMeta == nil || !strings.Contains(looseBlock, "Quorum threshold") {
		t.Fatalf("expected non-strict FTS recall to match quorum, got block=%q meta=%+v", looseBlock, looseMeta)
	}

	// Whole-word guard: querying "sqlite" must NOT match "sqliteish" in beta.md.
	noFalseBlock, noFalseMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "check sqlite")
	if noFalseBlock != "" || noFalseMeta != nil {
		t.Fatalf("whole-word guard failed: sqlite matched sqliteish: block=%q meta=%+v", noFalseBlock, noFalseMeta)
	}
}

func TestDeliveryInjectionAndReplyAutoRecallMetadata(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	sp.st.Settings.AutoMemoryRecall = true

	// Configure project alpha + topic release + small project note.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Cwd:                "~/Workspaces/alpha",
		Instructions:       "Verify release checksums before tagging.",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "release",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- Tag format is vYYYY.MMDD.N.\n")

	// Seed a user entry + trigger on topic "release".
	sp.mu.Lock()
	userEntry := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Topic:  "release",
		Text:   "Prepare next release checklist",
		At:     time.Now(),
	}
	sp.st.Entries = append(sp.st.Entries, userEntry)
	trig := &Trigger{
		ID:     sp.st.nextID("t"),
		Source: "chat",
		Thread: mainThread,
		From:   "you",
		Ref:    userEntry.ID,
		Text:   userEntry.Text,
		At:     userEntry.At,
	}
	sp.st.Triggers = append(sp.st.Triggers, trig)
	sp.mu.Unlock()

	// Formatting alone is pure and must NOT record recall before delivery is confirmed.
	prompt, pendingMeta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{trig}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(prompt, "Verify release checksums before tagging.") {
		t.Fatalf("standing instructions missing from delivery prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "严格项目隔离") {
		t.Fatalf("strict isolation directive missing from delivery prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Tag format is vYYYY.MMDD.N.") {
		t.Fatalf("direct project note missing from delivery prompt:\n%s", prompt)
	}
	if pendingMeta == nil || !pendingMeta.Strict || pendingMeta.Project != "alpha" || pendingMeta.Mode != "direct" {
		t.Fatalf("unexpected pending recall meta: %+v", pendingMeta)
	}
	if sp.LastAutoRecallMeta() != nil {
		t.Fatalf("unconfirmed prompt build must not record LastAutoRecallMeta: %+v", sp.LastAutoRecallMeta())
	}

	// Simulate confirmed delivery.
	sp.routerRecall.record(trig.ID, &routerRecallAttempt{Order: 1, Meta: pendingMeta, Confirmed: true}, sp.now())
	lastMeta := sp.LastAutoRecallMeta()
	if lastMeta == nil || !lastMeta.Strict || lastMeta.Project != "alpha" || lastMeta.Mode != "direct" {
		t.Fatalf("unexpected LastAutoRecallMeta: %+v", lastMeta)
	}

	// Reply to that trigger attaches AutoRecall metadata to the assistant Entry.
	entry, _, err := sp.replyWithAutoPick(mainThread, "Checklist ready.", trig.ID, nil, false, nil, nil, "", "", "release", nil)
	if err != nil {
		t.Fatalf("replyWithAutoPick: %v", err)
	}
	if entry.AutoRecall == nil || entry.AutoRecall.Project != "alpha" || !entry.AutoRecall.Strict {
		t.Fatalf("expected AutoRecall on assistant entry, got %+v", entry.AutoRecall)
	}

	// P0 #2 regression: a subsequent reply on another trigger/topic with NO recall
	// must NEVER inherit alpha's LastAutoRecallMeta (neither with --re nor without --re).
	sp.mu.Lock()
	otherEntry := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Topic:  "other-topic",
		Text:   "Unrelated question with no memory match",
		At:     time.Now(),
	}
	sp.st.Entries = append(sp.st.Entries, otherEntry)
	otherTrig := &Trigger{
		ID:     sp.st.nextID("t"),
		Source: "chat",
		Thread: mainThread,
		From:   "you",
		Ref:    otherEntry.ID,
		Text:   otherEntry.Text,
		At:     otherEntry.At,
	}
	sp.st.Triggers = append(sp.st.Triggers, otherTrig)
	sp.mu.Unlock()

	_, otherPending := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{otherTrig}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if otherPending != nil {
		t.Fatalf("expected no recall for unrelated trigger, got %+v", otherPending)
	}
	sp.routerRecall.record(otherTrig.ID, &routerRecallAttempt{Order: 2, Confirmed: true}, sp.now())

	otherReply, _, err := sp.replyWithAutoPick(mainThread, "No recall here.", otherTrig.ID, nil, false, nil, nil, "", "", "other-topic", nil)
	if err != nil {
		t.Fatalf("replyWithAutoPick other: %v", err)
	}
	if otherReply.AutoRecall != nil {
		t.Fatalf("unrelated reply leaked previous AutoRecall: %+v", otherReply.AutoRecall)
	}

	// Reply with empty --re and empty/different topic must also not grab alpha's lastAutoRecall.
	bareReply, _, err := sp.replyWithAutoPick(mainThread, "Bare follow-up.", "", nil, false, nil, nil, "", "", "", nil)
	if err != nil {
		t.Fatalf("replyWithAutoPick bare: %v", err)
	}
	if bareReply.AutoRecall != nil {
		t.Fatalf("bare reply leaked previous AutoRecall: %+v", bareReply.AutoRecall)
	}

	// Independent status display still exposes the most recent confirmed recall.
	if sp.LastAutoRecallMeta() == nil || sp.LastAutoRecallMeta().Project != "alpha" {
		t.Fatalf("expected LastAutoRecallMeta to remain available for status display, got %+v", sp.LastAutoRecallMeta())
	}
}

func TestRouterBatchSplitsConflictingProjectsAndPreservesTopiclessProjectContext(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	sp.st.Settings.AutoMemoryRecall = true

	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		Instructions:       "ALPHA_ONLY_RULE",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "beta",
		Instructions:       "BETA_ONLY_RULE",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "alpha-topic",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "beta-topic",
		Project: "beta",
	}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- ALPHA_SECRET_ARCHIVE\n")
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\n- BETA_SECRET_ARCHIVE\n")

	now := time.Now()
	sp.mu.Lock()
	eAlpha := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "alpha-topic", Cwd: "/work/alpha", Text: "Alpha work", At: now.Add(-2 * time.Second)}
	eBeta := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "beta-topic", Cwd: "/work/beta", Text: "Beta work", At: now.Add(-1 * time.Second)}
	eTopiclessAlpha := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Cwd: "/work/alpha", Text: "Topicless alpha check", At: now}
	sp.st.Entries = append(sp.st.Entries, eAlpha, eBeta, eTopiclessAlpha)

	tAlpha := &Trigger{ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you", Ref: eAlpha.ID, Text: eAlpha.Text, At: eAlpha.At, Status: "queued", Targets: []string{routerName}, Receipt: &deliveryReceipt{Target: routerName}}
	tBeta := &Trigger{ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you", Ref: eBeta.ID, Text: eBeta.Text, At: eBeta.At, Status: "queued", Targets: []string{routerName}, Receipt: &deliveryReceipt{Target: routerName}}
	tTopicless := &Trigger{ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "you", Ref: eTopiclessAlpha.ID, Text: eTopiclessAlpha.Text, At: eTopiclessAlpha.At, Status: "queued", Targets: []string{routerName}, Receipt: &deliveryReceipt{Target: routerName}}
	sp.st.Triggers = append(sp.st.Triggers, tAlpha, tBeta, tTopicless)

	// 1. Busy-to-idle queue containing alpha + beta MUST split into isolated batches.
	batch1, _ := sp.routerDeliveryBatchLocked([]*Trigger{tAlpha, tBeta}, false)
	sp.mu.Unlock()
	if len(batch1) != 1 || batch1[0].ID != tAlpha.ID {
		t.Fatalf("expected strict alpha batch to isolate from beta, got %d triggers", len(batch1))
	}

	prompt1, meta1 := sp.buildDeliveryPromptWithTail(routerName, "duomu", batch1, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(prompt1, "ALPHA_ONLY_RULE") || !strings.Contains(prompt1, "ALPHA_SECRET_ARCHIVE") {
		t.Fatalf("alpha batch missing alpha instructions/archive:\n%s", prompt1)
	}
	if strings.Contains(prompt1, "BETA_ONLY_RULE") || strings.Contains(prompt1, "BETA_SECRET_ARCHIVE") || strings.Contains(prompt1, "Beta work") {
		t.Fatalf("alpha batch leaked beta content:\n%s", prompt1)
	}
	if meta1 == nil || meta1.Project != "alpha" {
		t.Fatalf("unexpected alpha batch recall meta: %+v", meta1)
	}

	// 2. Second batch delivers beta cleanly with ONLY beta's instructions & archive.
	sp.mu.Lock()
	batch2, _ := sp.routerDeliveryBatchLocked([]*Trigger{tBeta}, false)
	sp.mu.Unlock()
	prompt2, meta2 := sp.buildDeliveryPromptWithTail(routerName, "duomu", batch2, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(prompt2, "BETA_ONLY_RULE") || !strings.Contains(prompt2, "BETA_SECRET_ARCHIVE") {
		t.Fatalf("beta batch missing beta instructions/archive:\n%s", prompt2)
	}
	if strings.Contains(prompt2, "ALPHA_ONLY_RULE") || strings.Contains(prompt2, "ALPHA_SECRET_ARCHIVE") {
		t.Fatalf("beta batch leaked alpha content:\n%s", prompt2)
	}
	if meta2 == nil || meta2.Project != "beta" {
		t.Fatalf("unexpected beta batch recall meta: %+v", meta2)
	}

	// 3. Topicless trigger carrying Cwd=/work/alpha still resolves project:alpha.
	promptTopicless, metaTopicless := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tTopicless}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(promptTopicless, "ALPHA_ONLY_RULE") || !strings.Contains(promptTopicless, "ALPHA_SECRET_ARCHIVE") {
		t.Fatalf("topicless alpha trigger missed project-level instructions/archive:\n%s", promptTopicless)
	}
	if metaTopicless == nil || metaTopicless.Project != "alpha" || metaTopicless.Scope != "project:alpha" {
		t.Fatalf("unexpected topicless recall meta: %+v", metaTopicless)
	}

	// 4. Fail-closed safety: even if a synthetic mixed-project list is passed directly,
	// neither project's instructions nor archive bleeds into the mixed prompt.
	mixedPrompt, mixedMeta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tAlpha, tBeta}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if strings.Contains(mixedPrompt, "ALPHA_SECRET_ARCHIVE") || strings.Contains(mixedPrompt, "BETA_SECRET_ARCHIVE") || mixedMeta != nil {
		t.Fatalf("mixed-project batch must fail closed without bleeding archives: meta=%+v\n%s", mixedMeta, mixedPrompt)
	}
}

func TestStrictUnboundTopicSkipsMemoryRecall(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	sp.st.Settings.AutoMemoryRecall = true
	writeTestMemNote(t, sp, "notes/alpha.md", "bluegreen rollout")
	const scope = "topic:deploy"
	if block, _ := sp.BuildAutoRecallBlock(scope, "", "bluegreen"); !strings.Contains(block, "rollout") {
		t.Fatalf("unrestricted control missed note: %q", block)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind: "topic", Name: "deploy", StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if block, meta := sp.BuildAutoRecallBlock(scope, "", "bluegreen"); block != "" || meta != nil {
		t.Errorf("unbound strict recall = %q, %+v", block, meta)
	}
	if got := sp.FormatProjectInstructionsBlock(scope, ""); !strings.Contains(got, "未绑定项目") || strings.Contains(got, "项目「deploy」") {
		t.Errorf("incorrect topic scope: %q", got)
	}
}
