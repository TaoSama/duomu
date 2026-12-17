package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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

func TestKBCoupledLinkCorrection(t *testing.T) {
	for _, tc := range []struct {
		fromKind, toKind string
		edges            [][3]string
	}{
		{kbKindProject, kbKindDoc, [][3]string{{"a", "b", kbDerivedLinkRelation}, {"a", "b", kbLinkItem}, {"b", "a", kbLinkItem}}},
		{kbKindPerson, kbKindProject, [][3]string{{"a", "b", kbLinkMember}, {"b", "a", kbLinkMember}}},
		{kbKindPerson, kbKindChat, [][3]string{{"a", "b", kbDerivedLinkRelation}, {"b", "a", kbLinkParticipates}}},
	} {
		t.Run(tc.fromKind+"/"+tc.toKind, func(t *testing.T) {
			sp, call := newKBTestEnv(t)
			startKBEngine(t, sp)
			kbSeedObject(t, sp, "a", tc.fromKind)
			kbSeedObject(t, sp, "b", tc.toKind)
			c := &kbCorrect{db: sp.db}
			for _, edge := range tc.edges {
				if err := c.upsertLink(edge[0], edge[1], edge[2], kbLinkActive, kbWriterPipeline, "fixture"); err != nil {
					t.Fatal(err)
				}
			}
			checkViews := func(want string) {
				t.Helper()
				for _, pair := range [][2]string{{"a", "b"}, {"b", "a"}} {
					rec := call(http.MethodGet, "/api/kb/entries/"+pair[0], nil)
					if rec.Code != http.StatusOK {
						t.Fatalf("detail: %d %s", rec.Code, rec.Body)
					}
					var response struct{ Links []kbLinkView }
					if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
						t.Fatal(err)
					}
					if ls := response.Links; len(ls) != 1 || ls[0].TargetID != pair[1] || ls[0].State != want {
						t.Fatalf("%s detail links: %+v, want one %s link to %s", pair[0], ls, want, pair[1])
					}
				}
			}
			checkRows := func(want string) {
				t.Helper()
				var matching int
				if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE state=?`, want).Scan(&matching); err != nil || matching != len(tc.edges) {
					t.Fatalf("%s rows = %d, want %d, err = %v", want, matching, len(tc.edges), err)
				}
			}
			post := func(action string, edge [3]string) {
				t.Helper()
				rec := call(http.MethodPost, "/api/kb/links/"+action, map[string]string{"from_id": edge[0], "to_id": edge[1], "relation": edge[2]})
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", action, rec.Code, rec.Body)
				}
			}
			checkViews(kbLinkActive)
			// An older hub changed one edge and left the other direction visible.
			if err := c.upsertLink("b", "a", tc.edges[len(tc.edges)-1][2], kbLinkExcluded, kbWriterUser, "old correction"); err != nil {
				t.Fatal(err)
			}
			checkViews(kbLinkExcluded)
			post("reallow", tc.edges[len(tc.edges)-1])
			checkRows(kbLinkActive)
			post("exclude", tc.edges[0])
			checkRows(kbLinkExcluded)
			checkViews(kbLinkExcluded)
			post("reallow", tc.edges[len(tc.edges)-1])
			checkRows(kbLinkActive)
			checkViews(kbLinkActive)
		})
	}
}

func TestKBLinkExclusionsV10Migration(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	kbSeedObject(t, sp, "person", kbKindPerson)
	kbSeedObject(t, sp, "chat", kbKindChat)
	if err := c.upsertLink("person", "chat", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.upsertLink("chat", "person", kbLinkParticipates, kbLinkExcluded, kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.upsertLink("person", "other-chat", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kv SET v='9' WHERE k=?`, kbSchemaKey); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
			t.Fatal(err)
		}
	}
	var active int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE state=? AND to_id='chat'`, kbLinkActive).Scan(&active); err != nil || active != 0 {
		t.Fatalf("legacy active aliases = %d, err = %v", active, err)
	}
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_links WHERE state=? AND to_id='other-chat'`, kbLinkActive).Scan(&active); err != nil || active != 1 {
		t.Fatalf("unrelated active edges = %d, err = %v", active, err)
	}
	people, err := kbChatPeopleIDs(sp.db, "chat")
	if err != nil || len(people) != 0 {
		t.Fatalf("excluded participant still active: %+v, err = %v", people, err)
	}
}

func TestKBExcludedPairPreventsMissingEdgesFromBeingRecreated(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	c := &kbCorrect{db: sp.db}
	if err := c.excludeLink("doc", "project", kbLinkItem, kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.excludeLink("project", "person", kbLinkMember, kbWriterUser, ""); err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := kbLinkItemProjectTx(context.Background(), tx, "project", "doc", "", 1); err != nil {
		t.Fatal(err)
	}
	if err := kbLinkPersonProjectTx(tx, "person", "project", 1); err != nil {
		t.Fatal(err)
	}
	var active int
	if err := tx.QueryRow(`SELECT count(*) FROM kb_links WHERE state=?`, kbLinkActive).Scan(&active); err != nil || active != 0 {
		t.Fatalf("pipeline recreated %d active edges for excluded pairs, err = %v", active, err)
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

func TestKBRestoreRejectsLiveMergedShellAndTrashHidesIt(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	kbSeedObject(t, sp, "keep", kbKindProject)
	kbSeedObject(t, sp, "fold", kbKindProject)
	kbSeedObject(t, sp, "deleted-normal", kbKindProject)

	mergeID, err := sp.kb.mergeObjects("keep", "fold", kbKindProject)
	if err != nil {
		t.Fatal(err)
	}
	c := &kbCorrect{db: sp.db}
	if err := c.moveToTrash("deleted-normal"); err != nil {
		t.Fatal(err)
	}

	// Trash must list normally deleted objects, not live merged shells.
	trashed, err := c.trash()
	if err != nil {
		t.Fatal(err)
	}
	if len(trashed) != 1 || trashed[0].ID != "deleted-normal" {
		t.Fatalf("trash() = %+v, want only deleted-normal", trashed)
	}

	// Restoring a live merged shell must fail transactionally and leave it trashed.
	if err := c.restore("fold"); !errors.Is(err, errKBMergedRestore) {
		t.Fatalf("restore(merged shell) = %v, want errKBMergedRestore", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/kb/trash/restore", strings.NewReader(`{"object_id":"fold"}`))
	sp.s.kbTrashRestore(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /api/kb/trash/restore merged shell status = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	stillFolded, err := (&kbObjectStore{db: sp.db}).get("fold")
	if err != nil || stillFolded.Status != kbObjectTrashed || stillFolded.ParentID != "keep" {
		t.Fatalf("merged shell modified by rejected restore: %+v err=%v", stillFolded, err)
	}

	// After unmerge + moveToTrash, the object is no longer a live merged shell and can be restored.
	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatal(err)
	}
	if err := c.moveToTrash("fold"); err != nil {
		t.Fatal(err)
	}
	if err := c.restore("fold"); err != nil {
		t.Fatalf("restore after unmerge + trash failed: %v", err)
	}
}

func TestKBAgentListExternalFiltersVisibilityBeforeLimit(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	store := &kbObjectStore{db: sp.db}
	base := time.Now().Unix() - 1000

	// Seed 2 older public derived projects.
	for i, id := range []string{"pub-1", "pub-2"} {
		if err := store.upsert(&kbObject{
			ID: id, Kind: kbKindProject, Path: id + ".md", Title: "Public " + id,
			Status: kbObjectActive, Private: false, Sensitive: false, UpdatedAt: base + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
		if err := (&kbCorrect{db: sp.db}).setPrivate(id, false); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec("UPDATE kb_objects SET updated_at=? WHERE object_id=?", base+int64(i), id); err != nil {
			t.Fatal(err)
		}
	}
	// Seed 45 newer private/raw/sensitive objects that would crowd out LIMIT 40 if filtered post-LIMIT.
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("priv-%02d", i)
		kind := kbKindProject
		priv, sens := true, false
		if i%3 == 0 {
			kind = kbKindChat
			priv = true
		} else if i%3 == 1 {
			kind = kbKindTopic
			priv = false
			sens = true
		}
		if err := store.upsert(&kbObject{
			ID: id, Kind: kind, Path: id + ".md", Title: "Private " + id,
			Status: kbObjectActive, Private: priv, Sensitive: sens, UpdatedAt: base + 100 + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// External caller (via pane header not owned by Router/Collie) must see both public objects.
	req := httptest.NewRequest(http.MethodGet, "/api/super/kb/list", nil)
	req.Header.Set("X-Duomu-Pane", "w-external:p1")
	rec := httptest.NewRecorder()
	sp.s.kbAgentList(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("kbAgentList external status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Entries  []kbObject `json:"entries"`
		External bool       `json:"external"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.External {
		t.Fatal("expected external=true")
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("external kbAgentList returned %d entries (%+v), want 2 public objects", len(resp.Entries), resp.Entries)
	}
	gotIDs := []string{resp.Entries[0].ID, resp.Entries[1].ID}
	slices.Sort(gotIDs)
	if !slices.Equal(gotIDs, []string{"pub-1", "pub-2"}) {
		t.Fatalf("external entries = %v, want [pub-1 pub-2]", gotIDs)
	}
}
