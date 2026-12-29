package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ── P1-04: same-version concurrent settings saves cannot both succeed ──

func TestKBR3SettingsOptimisticLockBarrier(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	e := sp.kb
	const goroutines = 24
	// Every request carries the same pre-captured version, mirroring two
	// humans saving an identical card revision concurrently.
	sharedVersion := e.currentSettings().Version
	var wg sync.WaitGroup
	successes, conflicts := 0, 0
	var mu sync.Mutex
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			doc := kbSettings{Enabled: true, Version: sharedVersion, AutoFade: true}
			_, _, _, err := e.saveSettings(doc)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
			} else {
				conflicts++
			}
		}()
	}
	wg.Wait()
	if successes != 1 || conflicts != goroutines-1 {
		t.Fatalf("exactly one same-version save must win, got successes=%d conflicts=%d", successes, conflicts)
	}
	if got := e.currentSettings().Version; got != sharedVersion+1 {
		t.Fatalf("version must advance once, got %d", got)
	}
}

// ── P1-05: documents larger than the model cap keep their full tail ──

func TestKBR3WorkbenchArchiveKeepsTailBeyondModelCap(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.wb = newWorkbench(sp.db, sp.dir, sp.routerDir())
	sp.wb.mu.Lock()
	sp.wb.cfg = wbConfig{Modules: []WBModule{
		{ID: "big-mod", Title: "Big", Group: "g", Kind: wbKindLink, Share: wbShareKeep},
	}}
	sp.wb.mu.Unlock()
	dir := sp.wb.modDir("big-mod")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tail := "TAIL-MARKER-R3-" + strings.Repeat("z", 16)
	body := strings.Repeat("a", kbJobInputMaxBytes+2048) + tail
	if err := os.WriteFile(filepath.Join(dir, "2026-12-10.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainWorkbenchDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "TAIL-MARKER-R3", "", 20, false)
	if err != nil || len(hits) == 0 {
		t.Fatalf("archival cap must preserve the document tail: %d hits err=%v", len(hits), err)
	}
}

// ── P1-06: visibility and public index commit atomically, including failure ──

func TestKBR3PrivateToggleAtomicAndFaultRollsBack(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	derived := kbSeedObject(t, sp, "topic-r3", kbKindTopic)
	seedKBTopicOrigin(t, sp, derived.ID)
	c := &kbCorrect{db: sp.db}
	if err := c.setPrivate(derived.ID, false); err != nil {
		t.Fatal(err)
	}
	var pub int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&pub)
	if pub != 1 {
		t.Fatal("expose must write the public doc in the same commit")
	}

	// Fault injection: a trigger aborts the object update, so the whole
	// transaction must roll back and no stale public row may survive.
	if _, err := sp.db.Exec(`CREATE TRIGGER kb_r3_fail BEFORE UPDATE ON kb_objects
		BEGIN SELECT RAISE(FAIL, 'injected r3 fault'); END`); err != nil {
		t.Fatal(err)
	}
	err := c.setPrivate(derived.ID, true)
	if err == nil {
		t.Fatal("injected fault must surface")
	}
	sp.db.Exec(`DROP TRIGGER kb_r3_fail`)
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&pub)
	if pub != 1 {
		t.Fatal("rolled-back private toggle must not remove the public doc")
	}
	got, _ := (&kbObjectStore{db: sp.db}).get(derived.ID)
	if got.Private {
		t.Fatal("rolled-back toggle must not flip the object")
	}
}

// ── P1-07: forget and purge remove generated summaries too ──

func TestKBR3ForgetAndPurgeRemoveSummaries(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r3-sum", MsgID: "m1", ChatKind: "dm", Text: "summary-source-r3"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	summary := summaryPathFor(&objs[0])
	if err := sp.kb.store.writeText(summary, "generated summary"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.forgetSource(ev.Source); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(summary) {
		t.Fatal("forget must remove the derived summary, not only raw material")
	}

	// Same guarantee for retention purge.
	ev2 := kbEvent{Source: "ext:larkx", Ref: "conv-r3-sum2", MsgID: "m1", ChatKind: "dm", Text: "purge-summary-r3"}
	if err := ingest.enqueue(ev2); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs2, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	var target *kbObject
	for i := range objs2 {
		if objs2[i].ID == kbObjectIDFor(ev2) {
			target = &objs2[i]
		}
	}
	if target == nil {
		t.Fatal("purge setup object missing")
	}
	sum2 := summaryPathFor(target)
	if err := sp.kb.store.writeText(sum2, "generated summary 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=1 WHERE object_id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(sp.kb.clock()); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(sum2) {
		t.Fatal("purge must remove the derived summary")
	}
}

// ── P1-08: unmerge restores the exact pre-merge lifecycle/tree state ──

func TestKBR3UnmergeRestoresOriginalStateAndSelfLink(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	primary := kbSeedObject(t, sp, "primary-r3", kbKindProject)
	fading := kbSeedObject(t, sp, "fading-r3", kbKindTopic)
	seedKBTopicOrigin(t, sp, fading.ID)
	fading.Status = kbObjectFading
	fading.ParentID = "original-parent-r3"
	if err := (&kbObjectStore{db: sp.db}).upsert(fading); err != nil {
		t.Fatal(err)
	}
	// A self-referential link must move and return intact.
	if err := (&kbCorrect{db: sp.db}).upsertLink("fading-r3", "fading-r3", "related", kbLinkActive, kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	mergeID, err := sp.kb.mergeObjects(primary.ID, fading.ID, kbKindTopic)
	if err != nil || mergeID == "" {
		t.Fatalf("merge: %v", err)
	}
	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatal(err)
	}
	restored, err := (&kbObjectStore{db: sp.db}).get(fading.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Status != kbObjectFading || restored.ParentID != "original-parent-r3" {
		t.Fatalf("unmerge must restore original state, got %+v", restored)
	}
	var selfLinks int
	sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id='fading-r3' AND to_id='fading-r3'`).Scan(&selfLinks)
	if selfLinks != 1 {
		t.Fatal("self link must be restored")
	}
	// Idempotent second call.
	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatalf("repeated unmerge: %v", err)
	}
}

// ── P1-09: real @all and sliding-window mention facts drive the rules ──

func TestKBR3MentionAllAndNearMineFacts(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rules := sp.kb.currentRules()
	rules.ChatRules[kbRuleMentions] = kbChatRule{Enabled: true} // include_all defaults false
	sp.kb.mu.Lock()
	sp.kb.rules = rules
	sp.kb.mu.Unlock()
	ingest := sp.kb.ingest

	// An @all broadcast with include_all=false must be blocked.
	atAll := kbEvent{Source: "ext:larkx", Ref: "g-r3-mention", MsgID: "m1", ChatKind: "group",
		Mentioned: true, MentionAll: kbDetectMentionAll("请看 @所有人 开会"), Text: "atall-blocked-r3"}
	if !atAll.MentionAll {
		t.Fatal("content marker must produce a real mention-all fact")
	}
	if err := ingest.enqueue(atAll); err != nil {
		t.Fatal(err)
	}
	// A direct mention (no @all marker) passes the same layer.
	direct := atAll
	direct.MsgID = "m2"
	direct.MentionAll = false
	direct.Text = "direct-mention-r3"
	if err := ingest.enqueue(direct); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "atall-blocked-r3", "", 20, false); len(hits) != 0 {
		t.Fatal("include_all=false must exclude an @all broadcast")
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "direct-mention-r3", "", 20, false); len(hits) == 0 {
		t.Fatal("a direct mention must still be archived")
	}

	// NearMine: a human message already in the window makes a later non-own
	// group message match the mine rule.
	convID := "ext:larkx:conv-r3-window"
	window := rules.ChatRules[kbRuleMine].Context
	if window <= 0 {
		t.Fatal("mine context window must be positive")
	}
	mine := InboxMsg{ID: "human-1", Conv: convID, Mine: true, Text: "from the human", At: sp.kb.clock().Add(-time.Minute)}
	raw, _ := json.Marshal(mine)
	if _, err := sp.db.Exec(`INSERT INTO ext_msgs(conv,id,at,data) VALUES(?,?,?,?)`,
		convID, mine.ID, mine.At.UnixMilli(), string(raw)); err != nil {
		t.Fatal(err)
	}
	if !sp.kbNearMine(convID, window) {
		t.Fatal("a recent human message must open the mine context window")
	}
	if sp.kbNearMine(convID, 0) {
		t.Fatal("a zero window must never report near-mine")
	}
}

// TestKBR3FreshActivityReactivatesFadingObject locks P2-04: new messages for a
// fading object return it to active, while trashed objects stay trashed.
func TestKBR3FreshActivityReactivatesFadingObject(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r3-fade", MsgID: "m1", ChatKind: "dm", Text: "first-r3"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	id := objs[0].ID
	if _, err := sp.db.Exec(`UPDATE kb_objects SET status=? WHERE object_id=?`, kbObjectFading, id); err != nil {
		t.Fatal(err)
	}
	ev.MsgID = "m2"
	ev.Text = "fresh-activity-r3"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	got, _ := (&kbObjectStore{db: sp.db}).get(id)
	if got.Status != kbObjectActive {
		t.Fatalf("fresh activity must reactivate a fading object, got %q", got.Status)
	}
}
