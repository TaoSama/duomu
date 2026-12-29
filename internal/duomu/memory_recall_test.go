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

func TestRouterBatchDrainsRealisticMixedQueueInThreeTurns(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	// Replicate a realistic 60-event backlog across multiple topics, directories,
	// worker reports, task follow-ups, and watchdog system notices (all non-strict).
	cwds := []string{
		"/home/dev/Workspaces/collie",
		"/home/dev",
		"/home/dev/Workspaces/collie-extensions",
	}
	topics := []string{
		"收件箱表情面板", "性能后端优化", "知识库恢复", "手机抽屉筛选",
		"折叠屏侧栏", "安卓角标汇总", "扩展告警重试", "任务下拉白屏",
		"上游同步评审", "", // empty topic -> project:<cwdBase>
	}
	now := time.Now()
	sp.mu.Lock()
	workers := make([]*Worker, len(topics))
	for i, tp := range topics {
		name := "wk-" + string(rune('a'+i))
		w := &Worker{
			Name:      name,
			Kind:      "codex",
			Thread:    mainThread,
			Cwd:       cwds[i%len(cwds)],
			Topic:     tp,
			CreatedAt: now.Add(-time.Hour),
		}
		sp.st.Workers[name] = w
		workers[i] = w
	}

	const totalEvents = 60
	queue := make([]*Trigger, 0, totalEvents)
	for i := range totalEvents {
		at := now.Add(time.Duration(i) * time.Second)
		var tr *Trigger
		switch {
		case i%10 == 7:
			// Unscoped task-followup (no worker/entry match -> empty scope).
			tr = &Trigger{
				ID:      sp.st.nextID("t"),
				Source:  taskFollowupSource,
				Thread:  mainThread,
				From:    routerName,
				Ref:     "tasks/check-" + string(rune('a'+(i/10))) + ".md",
				Text:    "Internal follow-up progress check",
				At:      at,
				Status:  "queued",
				Targets: []string{routerName},
			}
		case i%15 == 11:
			// Watchdog system notice referencing a worker in another directory.
			w := workers[i%len(workers)]
			tr = &Trigger{
				ID:      sp.st.nextID("t"),
				Source:  "system",
				Thread:  mainThread,
				From:    "watchdog",
				Ref:     w.Name,
				Text:    "watchdog: worker " + w.Name + " has shown no visible progress for 12 min",
				At:      at,
				Status:  "queued",
				Targets: []string{routerName},
			}
		default:
			w := workers[i%len(workers)]
			tr = &Trigger{
				ID:      sp.st.nextID("t"),
				Source:  "worker",
				Thread:  mainThread,
				From:    w.Name,
				Ref:     w.Name,
				Text:    "report from " + w.Name + ":\nprogress update",
				At:      at,
				Status:  "queued",
				Targets: []string{routerName},
			}
		}
		sp.st.Triggers = append(sp.st.Triggers, tr)
		queue = append(queue, tr)
	}

	// Verify human chat still preempts the entire 60-event background backlog.
	eHuman := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "urgent human check", At: now.Add(time.Minute)}
	sp.st.Entries = append(sp.st.Entries, eHuman)
	tHuman := &Trigger{
		ID:      sp.st.nextID("t"),
		Source:  "chat",
		Thread:  mainThread,
		From:    "you",
		Ref:     eHuman.ID,
		Text:    eHuman.Text,
		At:      eHuman.At,
		Status:  "queued",
		Targets: []string{routerName},
		Receipt: &deliveryReceipt{Target: routerName},
	}
	withHuman := append(append([]*Trigger(nil), queue...), tHuman)
	humanBatch, tracked := sp.routerDeliveryBatchLocked(withHuman, false)
	if !tracked || len(humanBatch) != 1 || humanBatch[0].ID != tHuman.ID {
		sp.mu.Unlock()
		t.Fatalf("human chat must preempt mixed backlog, got tracked=%v len=%d", tracked, len(humanBatch))
	}

	// Drain all 60 background events and count turns; must clear in 3 turns (20+20+20).
	remaining := append([]*Trigger(nil), queue...)
	var drained []*Trigger
	var firstBatch []*Trigger
	turns := 0
	for len(remaining) > 0 {
		batch, isTracked := sp.routerDeliveryBatchLocked(remaining, false)
		if isTracked || len(batch) == 0 {
			sp.mu.Unlock()
			t.Fatalf("turn %d returned invalid batch: tracked=%v len=%d", turns+1, isTracked, len(batch))
		}
		if turns == 0 {
			firstBatch = append([]*Trigger(nil), batch...)
		}
		turns++
		drained = append(drained, batch...)
		batchSet := make(map[string]bool, len(batch))
		for _, item := range batch {
			batchSet[item.ID] = true
		}
		next := remaining[:0]
		for _, item := range remaining {
			if !batchSet[item.ID] {
				next = append(next, item)
			}
		}
		remaining = next
		if turns > totalEvents {
			sp.mu.Unlock()
			t.Fatal("drain loop did not terminate")
		}
	}
	sp.mu.Unlock()

	wantTurns := (totalEvents + maxDeliveryBatch - 1) / maxDeliveryBatch
	if turns != wantTurns {
		t.Fatalf("事件合批退化: drained %d mixed events (multi-topic/multi-dir/mixed-source) in %d turns, want %d turns (maxDeliveryBatch=%d)", totalEvents, turns, wantTurns, maxDeliveryBatch)
	}
	if len(drained) != len(queue) {
		t.Fatalf("drained %d events, want %d", len(drained), len(queue))
	}
	for i := range queue {
		if drained[i].ID != queue[i].ID {
			t.Fatalf("FIFO order violated at index %d: got %s, want %s", i, drained[i].ID, queue[i].ID)
		}
	}

	// Verify each event in the mixed batch still carries its own topic, source, and sender.
	prompt, meta := sp.buildDeliveryPromptWithTail(routerName, "duomu", firstBatch, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if meta != nil {
		t.Fatalf("auto-recall disabled mixed batch must have nil recall meta, got %+v", meta)
	}
	if !strings.Contains(prompt, "[collie] 20 new events (batched)") {
		t.Fatalf("expected 20-event batched header, got:\n%s", prompt[:min(len(prompt), 200)])
	}
	for _, tr := range firstBatch {
		if !strings.Contains(prompt, "#"+tr.ID+" · chat:main · "+tr.Source) {
			t.Fatalf("prompt missing trigger header for %s (%s)", tr.ID, tr.Source)
		}
		if tr.Source == "worker" {
			if w := sp.st.Workers[tr.Ref]; w != nil && w.Topic != "" {
				if !strings.Contains(prompt, "#"+tr.ID+" · chat:main · worker · from "+w.Name+" · [topic: "+w.Topic+"]") {
					t.Fatalf("prompt missing per-event topic tag for %s (topic=%q)", tr.ID, w.Topic)
				}
			}
		}
	}
}

func TestRouterBatchScopeIsolationAndAutoRecallBoundaries(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)

	// Configure:
	// - strictproj: strict isolation + instructions
	// - instproj: non-strict + standing instructions
	// - alpha / beta: non-strict, no standing instructions, both with project notes
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "strictproj",
		Instructions:       "STRICT_ONLY_RULE",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "project",
		Name:         "instproj",
		Cwd:          "/work/instproj",
		Instructions: "INST_SHARED_RULE",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:         "topic",
		Name:         "inst-override",
		Project:      "instproj",
		Instructions: "INST_OVERRIDE_RULE",
	}); err != nil {
		t.Fatal(err)
	}
	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- ALPHA_RECALL_SECRET\n")
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\n- BETA_RECALL_SECRET\n")
	writeTestMemNote(t, sp, "notes/strictproj.md", "# strictproj\n- STRICT_RECALL_SECRET\n")

	now := time.Now()
	sp.mu.Lock()
	addWorkerTrig := func(name, cwd, topic, text string, off int) *Trigger {
		sp.st.Workers[name] = &Worker{Name: name, Kind: "codex", Thread: mainThread, Cwd: cwd, Topic: topic, CreatedAt: now.Add(-time.Hour)}
		tr := &Trigger{
			ID: sp.st.nextID("t"), Source: "worker", Thread: mainThread, From: name, Ref: name,
			Text: text, At: now.Add(time.Duration(off) * time.Second), Status: "queued", Targets: []string{routerName},
		}
		sp.st.Triggers = append(sp.st.Triggers, tr)
		return tr
	}
	tAlpha1 := addWorkerTrig("wk-a1", "/work/alpha", "topic-a1", "alpha 1", 1)
	tAlpha2 := addWorkerTrig("wk-a2", "/work/alpha", "topic-a2", "alpha 2", 2)
	tBeta := addWorkerTrig("wk-b1", "/work/beta", "topic-b1", "beta 1", 3)
	tStrict := addWorkerTrig("wk-s1", "/work/strictproj", "topic-s1", "strict 1", 4)
	tFollow := &Trigger{
		ID: sp.st.nextID("t"), Source: taskFollowupSource, Thread: mainThread, From: routerName,
		Ref: "tasks/demo.md", Text: "followup", At: now.Add(5 * time.Second), Status: "queued", Targets: []string{routerName},
	}
	sp.st.Triggers = append(sp.st.Triggers, tFollow)
	tInst1 := addWorkerTrig("wk-i1", "/work/instproj", "inst-t1", "inst 1", 6)
	tInst2 := addWorkerTrig("wk-i2", "/work/instproj", "inst-t2", "inst 2", 7)
	tInstOverride := addWorkerTrig("wk-i3", "/work/instproj", "inst-override", "inst override", 8)

	// 1. Strict isolation boundary: non-strict alpha+beta batch together, strictproj splits out, trailing followup splits after strictproj.
	b1, _ := sp.routerDeliveryBatchLocked([]*Trigger{tAlpha1, tBeta, tStrict, tFollow}, false)
	if len(b1) != 2 || b1[0].ID != tAlpha1.ID || b1[1].ID != tBeta.ID {
		sp.mu.Unlock()
		t.Fatalf("expected non-strict prefix [alpha1, beta] to stop before strictproj, got len=%d", len(b1))
	}
	b2, _ := sp.routerDeliveryBatchLocked([]*Trigger{tStrict, tFollow}, false)
	if len(b2) != 1 || b2[0].ID != tStrict.ID {
		sp.mu.Unlock()
		t.Fatalf("strictproj must isolate from following unscoped trigger, got len=%d", len(b2))
	}

	// 2. Standing instructions boundary:
	// - instproj triggers with identical inherited instructions across two topics CAN batch together;
	// - topic with overriding instructions splits;
	// - plain trigger without instructions splits from instproj.
	bInst, _ := sp.routerDeliveryBatchLocked([]*Trigger{tInst1, tInst2, tInstOverride}, false)
	if len(bInst) != 2 || bInst[0].ID != tInst1.ID || bInst[1].ID != tInst2.ID {
		sp.mu.Unlock()
		t.Fatalf("same-project identical instructions should batch and split before override, got len=%d", len(bInst))
	}
	bInstVsPlain, _ := sp.routerDeliveryBatchLocked([]*Trigger{tInst1, tAlpha1}, false)
	if len(bInstVsPlain) != 1 || bInstVsPlain[0].ID != tInst1.ID {
		sp.mu.Unlock()
		t.Fatalf("trigger with standing instructions must split from trigger without instructions, got len=%d", len(bInstVsPlain))
	}
	sp.mu.Unlock()

	// Verify shared instructions render once cleanly for the 2-topic instproj batch.
	instPrompt, _ := sp.buildDeliveryPromptWithTail(routerName, "duomu", bInst, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if !strings.Contains(instPrompt, "INST_SHARED_RULE") || !strings.Contains(instPrompt, "[项目常驻指令 · instproj]") {
		t.Fatalf("expected shared project instructions header in multi-topic batch:\n%s", instPrompt)
	}
	if strings.Contains(instPrompt, "INST_OVERRIDE_RULE") {
		t.Fatalf("unexpected override rule leaked into shared batch:\n%s", instPrompt)
	}

	// 3. AutoMemoryRecall ON:
	// - Mixed non-strict projects [alpha, beta] batch together but MUST NOT leak cross-project recall.
	// - Same-project multi-topic [alpha1, alpha2] batch together AND cleanly inject alpha's recall.
	sp.st.Settings.AutoMemoryRecall = true
	mixedPrompt, mixedMeta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tAlpha1, tBeta}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if mixedMeta != nil || strings.Contains(mixedPrompt, "ALPHA_RECALL_SECRET") || strings.Contains(mixedPrompt, "BETA_RECALL_SECRET") {
		t.Fatalf("mixed-project batch with auto-recall ON leaked cross-project note: meta=%+v\n%s", mixedMeta, mixedPrompt)
	}
	if !strings.Contains(mixedPrompt, "[topic: topic-a1]") || !strings.Contains(mixedPrompt, "[topic: topic-b1]") {
		t.Fatalf("mixed-project batch lost per-event topic headers:\n%s", mixedPrompt)
	}

	sameProjPrompt, sameProjMeta := sp.buildDeliveryPromptWithTail(routerName, "duomu", []*Trigger{tAlpha1, tAlpha2}, larkDelivery{}, false, 300, "", coldDeliveryTail{})
	if sameProjMeta == nil || sameProjMeta.Project != "alpha" || sameProjMeta.Scope != "project:alpha" {
		t.Fatalf("same-project multi-topic batch should keep project-level recall meta, got %+v", sameProjMeta)
	}
	if !strings.Contains(sameProjPrompt, "ALPHA_RECALL_SECRET") || strings.Contains(sameProjPrompt, "BETA_RECALL_SECRET") {
		t.Fatalf("same-project multi-topic batch recall mismatch:\n%s", sameProjPrompt)
	}
}
