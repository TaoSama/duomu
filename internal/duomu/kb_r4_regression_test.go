package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ── P1-06: @all markers require a token boundary ──

func TestKBR4MentionAllRequiresTokenBoundary(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"direct allison is not broadcast", "@allison please review direct-mention-prefix-r4", false},
		{"direct allen underscore is not broadcast", "@allen_pm ping me", false},
		{"everyoneish is not broadcast", "@everyoneish keep going", false},
		{"bare at-all", "@all", true},
		{"at-all before space", "call @all now", true},
		{"at-all before punctuation", "(@all) listen", true},
		{"upper case marker", "@ALL eyes here", true},
		{"at-channel comma", "@channel, pls look", true},
		{"chinese broadcast", "请看 @所有人 开会", true},
		{"chinese marker glued to text", "@所有人请注意", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := kbDetectMentionAll(tc.text); got != tc.want {
				t.Fatalf("kbDetectMentionAll(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestKBR4DirectMentionWithAllPrefixIsArchivedWhenIncludeAllOff(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rules := sp.kb.currentRules()
	rules.ChatRules[kbRuleMentions] = kbChatRule{Enabled: true} // IncludeAll defaults to false
	sp.kb.mu.Lock()
	sp.kb.rules = rules
	sp.kb.mu.Unlock()
	ingest := sp.kb.ingest

	direct := kbEvent{Source: "ext:larkx", Ref: "g-r4-prefix", MsgID: "m1", ChatKind: "group",
		Mentioned: true, MentionAll: kbDetectMentionAll("@allison please review direct-mention-prefix-r4"),
		Text: "@allison please review direct-mention-prefix-r4"}
	broadcast := kbEvent{Source: "ext:larkx", Ref: "g-r4-prefix", MsgID: "m2", ChatKind: "group",
		Mentioned: true, MentionAll: kbDetectMentionAll("@all broadcast-blocked-r4"),
		Text: "@all broadcast-blocked-r4"}
	if err := ingest.enqueue(direct); err != nil {
		t.Fatal(err)
	}
	if err := ingest.enqueue(broadcast); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var directStatus, broadcastStatus string
	sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`, "ext:larkx:g-r4-prefix:m1").Scan(&directStatus)
	sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`, "ext:larkx:g-r4-prefix:m2").Scan(&broadcastStatus)
	if directStatus != kbOutboxStored {
		t.Fatalf("direct @allison mention must be stored, got %q", directStatus)
	}
	if broadcastStatus != kbOutboxSkipped {
		t.Fatalf("real @all broadcast must be skipped with include_all off, got %q", broadcastStatus)
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "direct-mention-prefix-r4", "", 20, false); len(hits) == 0 {
		t.Fatal("the direct mention must be searchable")
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "broadcast-blocked-r4", "", 20, false); len(hits) != 0 {
		t.Fatal("the blocked broadcast must not reach the index")
	}
}

// ── P1-02: a real post-commit materialization fault retries and reconciles ──

func TestKBR4MaterializationFaultRequeuesAndRebuilds(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r4-io", MsgID: "m1", ChatKind: "dm", Text: "first-materialized-line-r4"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	rel := "chats/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/messages.md"
	full := sp.kb.store.path(rel)

	// Turn the materialization target into a directory: every atomic rename
	// onto it fails, reproducing a real post-commit write fault.
	if err := os.RemoveAll(full); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(full, 0o700); err != nil {
		t.Fatal(err)
	}
	ev.MsgID = "m2"
	ev.Text = "second-line-must-survive-retry-r4"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var status string
	var attempt int
	if err := sp.db.QueryRow(`SELECT status, attempt FROM kb_outbox WHERE event_id=?`,
		"ext:larkx:conv-r4-io:m2").Scan(&status, &attempt); err != nil {
		t.Fatal(err)
	}
	if status != kbOutboxPending || attempt != 1 {
		t.Fatalf("failed materialization must keep the row pending with a backoff, got status=%q attempt=%d", status, attempt)
	}

	// I/O recovery: drain again after clearing the backoff. The receipt
	// short-circuit now compares content generations and rebuilds.
	if err := os.RemoveAll(full); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_outbox SET next_at=0`); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`,
		"ext:larkx:conv-r4-io:m2").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != kbOutboxStored {
		t.Fatalf("recovered row must settle stored, got %q", status)
	}
	content, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "first-materialized-line-r4") ||
		!strings.Contains(string(content), "second-line-must-survive-retry-r4") {
		t.Fatalf("rebuilt file misses a generation: %q", content)
	}
	if err := ingest.reconcileMaterializedFiles(); err != nil {
		t.Fatal(err)
	}
}

func TestKBR4StaleFileGenerationIsRebuiltNotTrusted(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r4-stale", MsgID: "m1", ChatKind: "dm", Text: "first-materialized-line-r4"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	rel := "chats/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/messages.md"

	// Commit the second generation in the DB, then leave a stale old file on
	// disk: existence alone must not count as healthy.
	ev.MsgID = "m2"
	ev.Text = "second-generation-r4"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	full := sp.kb.store.path(rel)
	if err := os.RemoveAll(full); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(full, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(full); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(rel, "stale-only-generation\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_outbox SET next_at=0`); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "second-generation-r4") || strings.Contains(string(got), "stale-only-generation") {
		t.Fatalf("nightly-generation repair must replace the stale file, got %q", got)
	}
}

// ── P1-01: a purged merged generation cannot be resurrected by reconcile ──

func TestKBR4MergedGenerationPurgeCannotResurrect(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	evM := kbEvent{Source: "ext:larkx", Ref: "conv-r4-merged", MsgID: "m1", ChatKind: "dm", Text: "merged-expired-secret-r4"}
	evP := kbEvent{Source: "ext:larkx", Ref: "conv-r4-primary", MsgID: "m1", ChatKind: "dm", Text: "primary-lives-r4"}
	for _, ev := range []kbEvent{evM, evP} {
		if err := ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	store := &kbObjectStore{db: sp.db}
	merged, err := store.get(kbObjectIDFor(evM))
	if err != nil {
		t.Fatal(err)
	}
	primary, err := store.get(kbObjectIDFor(evP))
	if err != nil {
		t.Fatal(err)
	}
	mergedPath := merged.Path
	if _, err := sp.kb.mergeObjects(primary.ID, merged.ID, kbKindChat); err != nil {
		t.Fatal(err)
	}
	var staleReceipts int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_receipts WHERE path=?`, mergedPath).Scan(&staleReceipts); err != nil {
		t.Fatal(err)
	}
	if staleReceipts != 0 {
		t.Fatalf("merge must re-point every receipt at the primary path, %d still reference the merged path", staleReceipts)
	}
	primaryContent, err := os.ReadFile(sp.kb.store.path(primary.Path))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(primaryContent), "merged-expired-secret-r4") {
		t.Fatal("merge must fold the merged generation into the primary materialized file")
	}

	// Purge the merged shell, then reconcile: its file must stay gone.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=1 WHERE object_id=?`, merged.ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(sp.kb.clock()); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(mergedPath) {
		t.Fatal("purge must remove the merged shell's raw file")
	}
	if err := ingest.reconcileMaterializedFiles(); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(mergedPath) {
		t.Fatal("reconcile must not resurrect a purged merged generation")
	}

	// Purging the primary expires every folded outbox generation as well.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=1 WHERE object_id=?`, primary.ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(sp.kb.clock()); err != nil {
		t.Fatal(err)
	}
	if err := ingest.reconcileMaterializedFiles(); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(primary.Path) {
		t.Fatal("reconcile must not rebuild a fully purged primary file")
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "merged-expired-secret-r4", "", 20, false); len(hits) != 0 {
		t.Fatalf("purged secret stays searchable: %+v", hits)
	}
}

// ── P1-04: forget removes raw notes, merged shells and retries failed deletes ──

func TestKBR4ForgetRemovesRawChatNotes(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r4-notes", MsgID: "m1", ChatKind: "dm", Text: "note-source-r4"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	notesRel := "projects/" + kbSafeID(objs[0].ID) + "/notes.md"
	if err := sp.kb.store.appendText(notesRel, "- [user] raw chat agent note\n"); err != nil {
		t.Fatal(err)
	}
	if !sp.kb.store.exists(notesRel) {
		t.Fatal("setup: note missing")
	}
	if _, err := sp.kb.forgetSource(ev.Source); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(notesRel) {
		t.Fatal("forget must remove agent notes attached to raw chat material")
	}
}

func TestKBR4ForgetOfMergedSourceRemovesShellAndRebuildsPrimary(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	evM := kbEvent{Source: "ext:larkx-r4-a", Ref: "conv-r4-shell", MsgID: "m1", ChatKind: "dm", Text: "merged-source-secret-r4"}
	evP := kbEvent{Source: "ext:larkx-r4-b", Ref: "conv-r4-keep", MsgID: "m1", ChatKind: "dm", Text: "primary-keeps-r4"}
	for _, ev := range []kbEvent{evM, evP} {
		if err := ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	store := &kbObjectStore{db: sp.db}
	merged, err := store.get(kbObjectIDFor(evM))
	if err != nil {
		t.Fatal(err)
	}
	primary, err := store.get(kbObjectIDFor(evP))
	if err != nil {
		t.Fatal(err)
	}
	mergeID, err := sp.kb.mergeObjects(primary.ID, merged.ID, kbKindChat)
	if err != nil {
		t.Fatal(err)
	}
	var manifestPath string
	if err := sp.db.QueryRow(`SELECT manifest_path FROM kb_merges WHERE merge_id=?`, mergeID).Scan(&manifestPath); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.forgetSource(evM.Source); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(merged.Path) {
		t.Fatal("forget must remove the merged shell's raw file")
	}
	if sp.kb.store.exists(manifestPath) {
		t.Fatal("forget must remove the merge manifest once its shell is gone")
	}
	var mergeRows, shellRows int
	sp.db.QueryRow(`SELECT count(*) FROM kb_merges WHERE merge_id=?`, mergeID).Scan(&mergeRows)
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id=?`, merged.ID).Scan(&shellRows)
	if mergeRows != 0 || shellRows != 0 {
		t.Fatalf("merge row=%d shell row=%d must both be gone", mergeRows, shellRows)
	}
	got, err := os.ReadFile(sp.kb.store.path(primary.Path))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "merged-source-secret-r4") {
		t.Fatalf("forgotten generation must be rebuilt out of the primary file: %q", got)
	}
	if !strings.Contains(string(got), "primary-keeps-r4") {
		t.Fatalf("the surviving primary generation must stay intact: %q", got)
	}
}

func TestKBR4FailedFileDeleteIsDurablyRetried(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	store := sp.kb.store
	notesRel := "projects/r4-gc/notes.md"
	if err := store.writeText(notesRel, "retry-me"); err != nil {
		t.Fatal(err)
	}
	obj := &kbObject{ID: "r4-gc", Kind: kbKindProject, Path: "projects/r4-gc/profile.md", Title: "gc", Status: kbObjectActive}
	full := store.path(notesRel)
	parent := filepath.Dir(full)
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	if _, err := store.removeObjectProducts(obj); err == nil {
		t.Fatal("a read-only parent must make the product removal fail")
	}
	var pending kbPendingDeletes
	if err := store.readJSON(kbPendingDeletePath, &pending); err != nil {
		t.Fatalf("failed delete must be durably logged: %v", err)
	}
	found := false
	for _, p := range pending.Paths {
		if p == notesRel {
			found = true
		}
	}
	if !found {
		t.Fatalf("pending log must contain %q, got %+v", notesRel, pending.Paths)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	n, err := store.runPendingDeletes()
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 || store.exists(notesRel) {
		t.Fatalf("retry pass must finish the deletion, n=%d exists=%v", n, store.exists(notesRel))
	}
	if store.exists(kbPendingDeletePath) {
		t.Fatal("an emptied pending-delete log must be removed")
	}
}

// ── P1-05: self link plus same-relation incoming edge no longer blocks unmerge ──

func TestKBR4UnmergeSelfLoopAndIncomingEdge(t *testing.T) {
	for _, tc := range []struct {
		name            string
		primary, merged string
		kind            string
	}{
		{name: "chat pair a/z", primary: "primary-r4-a", merged: "merged-r4-a", kind: kbKindTopic},
		{name: "topic pair m/p", primary: "primary-r4-b", merged: "merged-r4-b", kind: kbKindProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			kbSeedObject(t, sp, tc.primary, kbKindProject)
			merged := kbSeedObject(t, sp, tc.merged, tc.kind)
			if tc.kind == kbKindTopic {
				seedKBTopicOrigin(t, sp, merged.ID)
			}
			merged.Status = kbObjectFading
			merged.ParentID = "original-parent-r4"
			if err := (&kbObjectStore{db: sp.db}).upsert(merged); err != nil {
				t.Fatal(err)
			}
			c := &kbCorrect{db: sp.db}
			// Excluded self link with custom evidence: unmerge must restore it
			// exactly rather than resetting to an active user link.
			if err := c.upsertLink(tc.merged, tc.merged, "related", kbLinkExcluded, kbWriterUser, "evidence-r4"); err != nil {
				t.Fatal(err)
			}
			if err := c.upsertLink(tc.primary, tc.merged, "related", kbLinkActive, kbWriterUser, ""); err != nil {
				t.Fatal(err)
			}
			mergeID, err := sp.kb.mergeObjects(tc.primary, tc.merged, tc.kind)
			if err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.unmerge(mergeID); err != nil {
				t.Fatalf("unmerge with self loop plus incoming edge must succeed: %v", err)
			}
			var selfState, selfHolder, selfEvidence string
			err = sp.db.QueryRow(`SELECT state,holder,evidence FROM kb_links WHERE from_id=? AND to_id=? AND relation='related'`,
				tc.merged, tc.merged).Scan(&selfState, &selfHolder, &selfEvidence)
			if err != nil {
				t.Fatalf("self link must be restored: %v", err)
			}
			if selfState != kbLinkExcluded || selfHolder != kbWriterUser || selfEvidence != "evidence-r4" {
				t.Fatalf("self link state not restored exactly: %q %q %q", selfState, selfHolder, selfEvidence)
			}
			var incoming, collapsed int
			sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation='related'`, tc.primary, tc.merged).Scan(&incoming)
			sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation='related'`, tc.primary, tc.primary).Scan(&collapsed)
			if incoming != 1 || collapsed != 0 {
				t.Fatalf("incoming edge=%d (want 1), collapsed primary row=%d (want 0)", incoming, collapsed)
			}
			restored, err := (&kbObjectStore{db: sp.db}).get(tc.merged)
			if err != nil {
				t.Fatal(err)
			}
			if restored.Status != kbObjectFading || restored.ParentID != "original-parent-r4" {
				t.Fatalf("lifecycle state not restored: %+v", restored)
			}
			if err := sp.kb.unmerge(mergeID); err != nil {
				t.Fatalf("idempotent re-unmerge must succeed: %v", err)
			}
		})
	}
}

// ── P1-03: real production chain from workbench doc to exposed derived object ──

func TestKBR4ProductionPromotionFeedsPublicIndex(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.wb = newWorkbench(sp.db, sp.dir, sp.routerDir())
	sp.wb.mu.Lock()
	sp.wb.cfg = wbConfig{Modules: []WBModule{
		{ID: "mod-r4", Title: "R4", Group: "g", Kind: wbKindLink, Share: wbShareKeep},
	}}
	sp.wb.mu.Unlock()
	snapDir := sp.wb.modDir("mod-r4")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapDir, "2026-12-10.md"), []byte("# r4 snapshot\npromote-chain-marker-r4"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainWorkbenchDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list(nil, 10)
	if err != nil || len(objs) != 1 || objs[0].Kind != kbKindDoc || !objs[0].forcedPrivate() {
		t.Fatalf("production adapter must produce one forced-private doc, got %+v err=%v", objs, err)
	}
	raw := objs[0]
	c := &kbCorrect{db: sp.db}
	if _, err := c.promoteObject(raw.ID, "bogus", ""); err == nil {
		t.Fatal("an unsupported derived kind must be rejected")
	}
	derived, err := c.promoteObject(raw.ID, kbKindTopic, "派生主题 r4")
	if err != nil {
		t.Fatalf("promotion through the production correct API: %v", err)
	}
	if !derived.forcedPrivate() || derived.Kind != kbKindTopic {
		t.Fatalf("promoted objects start private and carry the derived kind: %+v", derived)
	}
	if _, err := c.promoteObject(derived.ID, kbKindTopic, "again"); err == nil {
		t.Fatal("only raw material can be promoted")
	}
	prov, err := (&kbObjectStore{db: sp.db}).provenance(derived.ID)
	if err != nil || len(prov) == 0 {
		t.Fatalf("promotion must carry the real provenance chain: %+v err=%v", prov, err)
	}
	var lineage int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
		derived.ID, raw.ID, kbDerivedLinkRelation).Scan(&lineage); err != nil {
		t.Fatal(err)
	}
	if lineage != 1 {
		t.Fatal("promotion must record the derived_from lineage edge")
	}
	// The human exposes the derived object; only now does kb_public get a row.
	if err := c.setPrivate(derived.ID, false); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "派生主题 r4", "", 20, true)
	if err != nil || len(hits) != 1 {
		t.Fatalf("exposed derived title must reach the external index, hits=%d err=%v", len(hits), err)
	}
	var publicBodies int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=? AND body<>''`, searchKindKBPublic).Scan(&publicBodies)
	if publicBodies != 0 {
		t.Fatal("the public index must stay sanitized (title-only)")
	}
	res := call("POST", "/api/kb/entries/promote", map[string]string{"object_id": raw.ID, "kind": "project", "title": ""})
	if res.Code != http.StatusOK {
		t.Fatalf("promote endpoint must accept the production request, got %d %s", res.Code, res.Body)
	}
	var wire struct {
		Entry kbObject `json:"entry"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &wire); err != nil || wire.Entry.Kind != kbKindProject {
		t.Fatalf("promote endpoint response malformed: %s", res.Body)
	}
}
