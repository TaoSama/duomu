package collie

import (
	"context"
	"testing"
	"time"
)

func kbSeedObject(t *testing.T, sp *Super, id, kind string) *kbObject {
	t.Helper()
	o := &kbObject{ID: id, Kind: kind, Path: "test/" + id, Title: id, Status: kbObjectActive}
	if err := (&kbObjectStore{db: sp.db}).upsert(o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestKBProjectTreeRejectsCycles(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	kbSeedObject(t, sp, "p1", kbKindProject)
	kbSeedObject(t, sp, "p2", kbKindProject)
	kbSeedObject(t, sp, "p3", kbKindProject)
	if err := c.setParent("p3", "p2"); err != nil {
		t.Fatal(err)
	}
	if err := c.setParent("p2", "p1"); err != nil {
		t.Fatal(err)
	}
	// Pointing p1 under p3 would close a loop.
	if err := c.setParent("p1", "p3"); err == nil {
		t.Fatal("cycle must be rejected")
	}
	if err := c.setParent("p1", "p1"); err == nil {
		t.Fatal("self-parent must be rejected")
	}
	tree, err := c.tree()
	if err != nil || len(tree["p2"]) != 1 || tree["p2"][0] != "p3" {
		t.Fatalf("unexpected tree: %+v err=%v", tree, err)
	}
}

func TestKBFadeAndTrashRestore(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	old := kbSeedObject(t, sp, "old", kbKindProject)
	old.LastSeenAt = time.Now().AddDate(0, 0, -90).Unix()
	if err := (&kbObjectStore{db: sp.db}).upsert(old); err != nil {
		t.Fatal(err)
	}
	pinned := kbSeedObject(t, sp, "pinned", kbKindProject)
	pinned.Pinned = true
	pinned.LastSeenAt = old.LastSeenAt
	(&kbObjectStore{db: sp.db}).upsert(pinned)

	n, err := c.markFading(time.Now())
	if err != nil || n != 1 {
		t.Fatalf("fading count = %d err=%v, want 1 (pinned protected)", n, err)
	}
	if err := c.moveToTrash("old"); err != nil {
		t.Fatal(err)
	}
	trashed, _ := c.trash()
	if len(trashed) != 1 {
		t.Fatalf("trash should hold one object, got %d", len(trashed))
	}
	if err := c.restore("old"); err != nil {
		t.Fatal(err)
	}
	got, _ := (&kbObjectStore{db: sp.db}).get("old")
	if got.Status != kbObjectActive {
		t.Fatalf("restore failed: %+v", got)
	}
}

func TestKBRawObjectCannotBeMadePublic(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	// A raw chat is forced private on insert.
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "priv", MsgID: "m", ChatKind: "dm", Text: "secret"}); err != nil {
		t.Fatal(err)
	}
	sp.kb.ingest.drainDue(context.Background(), 10)
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 5)
	if len(objs) != 1 {
		t.Fatalf("setup: %d", len(objs))
	}
	if err := c.setPrivate(objs[0].ID, false); err == nil {
		t.Fatal("raw material must never be exposed")
	}
}

func TestKBLinkExcludeAndReallow(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	if err := c.excludeLink("a", "b", "related", kbWriterUser, "manual"); err != nil {
		t.Fatal(err)
	}
	excluded, _ := c.links("a", kbLinkExcluded)
	if len(excluded) != 1 {
		t.Fatalf("expected one excluded link, got %+v", excluded)
	}
	if err := c.reallowLink("a", "b", "related"); err != nil {
		t.Fatal(err)
	}
	active, _ := c.links("a", kbLinkActive)
	if len(active) != 1 {
		t.Fatalf("expected one active link after reallow, got %+v", active)
	}
}

func TestKBForgetSourcePurgesDerivedDataOnly(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "gone", MsgID: "m", ChatKind: "dm", Text: "doomed"}); err != nil {
		t.Fatal(err)
	}
	sp.kb.ingest.drainDue(context.Background(), 10)
	report, err := sp.kb.forgetSource("ext:larkx")
	if err != nil || report["objects"] != 1 {
		t.Fatalf("forget report=%v err=%v", report, err)
	}
	var docs, receipts, prov int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind IN (?,?)`, searchKindKB, searchKindKBPublic).Scan(&docs)
	sp.db.QueryRow(`SELECT count(*) FROM kb_receipts`).Scan(&receipts)
	sp.db.QueryRow(`SELECT count(*) FROM kb_provenance`).Scan(&prov)
	if docs != 0 || receipts != 0 || prov != 0 {
		t.Fatalf("derived data remains: docs=%d receipts=%d provenance=%d", docs, receipts, prov)
	}
	// The delete generation moved so a stale snapshot cannot resurrect the rows.
	if gen := readSearchDeleteGen(sp.db); gen < 1 {
		t.Fatalf("delete generation not bumped: %d", gen)
	}
}

func TestKBMergeAndUnmergeLedger(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	kbSeedObject(t, sp, "keep", kbKindProject)
	kbSeedObject(t, sp, "fold", kbKindProject)
	// Seed associations on the object that is about to be merged away.
	if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
		VALUES('s','r','fold','p','lh','bh','rule',?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES('fold','s','r','loc',?,?)`, time.Now().Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	c := &kbCorrect{db: sp.db}
	if err := c.upsertLink("fold", "other", "related", kbLinkActive, kbWriterPipeline, ""); err != nil {
		t.Fatal(err)
	}
	mergeID, err := sp.kb.mergeObjects("keep", "fold", kbKindProject)
	if err != nil || mergeID == "" {
		t.Fatalf("merge: id=%q err=%v", mergeID, err)
	}
	folded, _ := (&kbObjectStore{db: sp.db}).get("fold")
	if folded.Status != kbObjectTrashed || folded.ParentID != "keep" {
		t.Fatalf("merged object not rehomed: %+v", folded)
	}
	var movedReceipts int
	sp.db.QueryRow(`SELECT count(*) FROM kb_receipts WHERE object_id='keep'`).Scan(&movedReceipts)
	if movedReceipts != 1 {
		t.Fatalf("receipts should follow the merge, got %d on primary", movedReceipts)
	}

	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatal(err)
	}
	var split int
	sp.db.QueryRow(`SELECT split FROM kb_merges WHERE merge_id=?`, mergeID).Scan(&split)
	if split != 1 {
		t.Fatal("unmerge must record the split flag")
	}
	// Idempotent: a second unmerge changes nothing and does not error.
	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatalf("repeated unmerge must be idempotent, got %v", err)
	}
	restored, err := (&kbObjectStore{db: sp.db}).get("fold")
	if err != nil || restored.Status != kbObjectActive || restored.ParentID != "" {
		t.Fatalf("unmerge must restore the object: %+v err=%v", restored, err)
	}
	var backReceipts, backProv, backLinks int
	sp.db.QueryRow(`SELECT count(*) FROM kb_receipts WHERE object_id='fold'`).Scan(&backReceipts)
	sp.db.QueryRow(`SELECT count(*) FROM kb_provenance WHERE object_id='fold'`).Scan(&backProv)
	sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id='fold'`).Scan(&backLinks)
	if backReceipts != 1 || backProv != 1 || backLinks != 1 {
		t.Fatalf("associations not reversed: receipts=%d provenance=%d links=%d", backReceipts, backProv, backLinks)
	}
}
