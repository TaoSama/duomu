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

	// 2. Project note between 1537 B and 2048 B is directly injected and trimmed to 1536 B budget.
	midBody := "# alpha\n" + strings.Repeat("rule-line-1234567890\n", 90) // ~1898 bytes
	if len(midBody) <= autoRecallBudgetBytes || len(midBody) > directNoteMaxBytes {
		t.Fatalf("test fixture size = %d, want (1536, 2048]", len(midBody))
	}
	writeTestMemNote(t, sp, "notes/alpha.md", midBody)
	_, midMeta := sp.BuildAutoRecallBlock("project:alpha", "alpha", "")
	if midMeta == nil || midMeta.Mode != "direct" {
		t.Fatalf("expected direct mode for 1898B note, got %+v", midMeta)
	}
	if midMeta.Bytes > autoRecallBudgetBytes {
		t.Fatalf("recall bytes %d exceeded budget %d", midMeta.Bytes, autoRecallBudgetBytes)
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

	prompt := sp.deliveryPrompt(routerName, "duomu", []*Trigger{trig}, larkDelivery{}, false, 300)
	if !strings.Contains(prompt, "Verify release checksums before tagging.") {
		t.Fatalf("standing instructions missing from delivery prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "严格项目隔离") {
		t.Fatalf("strict isolation directive missing from delivery prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Tag format is vYYYY.MMDD.N.") {
		t.Fatalf("direct project note missing from delivery prompt:\n%s", prompt)
	}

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
}
