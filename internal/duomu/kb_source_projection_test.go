package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKBTopicDetailProjectsEverySourceField(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "topic", kbKindTopic, "Release")
	seedKBNode(t, sp, "open-source", kbKindChat, "Open")
	seedKBNode(t, sp, "raw", kbKindChat, "HIDDENTITLE")
	store := &kbObjectStore{db: sp.db}
	topic, err := store.get("topic")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const note = "HIDDENNOTE"
	if err := saveKBEntityMetaTx(tx, kbEntityMeta{ObjectID: topic.ID, Note: note}); err != nil {
		t.Fatal(err)
	}
	body, err := saveKBTopicPointsTx(context.Background(), tx, topic, []kbStoredTopicPoint{{ID: "p0", Kind: "fact", Text: "Public", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "open-source"}}}, {ID: "p1", Kind: "fact", Text: "HIDDENFACT", Why: "HIDDENWHY", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: "raw"}}}}, note, sp.kb.clock().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(topic), body); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("UPDATE kb_links SET evidence='HIDDENEVIDENCE' WHERE from_id='topic' AND to_id='raw'"); err != nil {
		t.Fatal(err)
	}
	seedKBLink(t, sp, "raw", "topic", "related")
	request := func(handler http.HandlerFunc) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/topic", nil)
		r.SetPathValue("id", "topic")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	handlers := map[string]http.HandlerFunc{"browser": sp.s.kbEntryDetail, "agent": sp.s.kbAgentShow, "sources": sp.s.kbGeneratedSources}
	for name, h := range handlers {
		if !strings.Contains(request(h), "HIDDENTITLE") {
			t.Fatalf("%s: missing live source", name)
		}
	}
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='raw'"); err != nil {
		t.Fatal(err)
	}
	for name, h := range handlers {
		if got := request(h); strings.Contains(got, "HIDDEN") {
			t.Errorf("%s leaked hidden fields: %s", name, got)
		}
	}
	known, err := kbKnownTopics(sp.db, 10)
	if err != nil || len(known) != 1 || known[0].Note != "" {
		t.Errorf("distillation prompt contains stale note: %+v, err=%v", known, err)
	}
	if ids, err := sp.s.kbSourceOwners(topic); err != nil || len(ids) != 1 || ids[0] != "open-source" {
		t.Errorf("source owners=%v, err=%v", ids, err)
	}
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='raw'"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.correct().excludeLink("raw", "topic", "related", kbWriterUser, "HIDDENREASON"); err != nil {
		t.Fatal(err)
	}
	for name, h := range handlers {
		if got := request(h); strings.Contains(got, "HIDDEN") {
			t.Errorf("%s leaked excluded fields: %s", name, got)
		}
	}
}

func TestKBVisibleLegacyPointsKeepIndexAndNeverBackfill(t *testing.T) {
	f := newKBRepairFixture(t)
	f.seed("visible")
	o, err := (&kbObjectStore{db: f.db}).get("topic")
	f.check(err)
	pts, err := loadKBTopicPoints(f.db, o.ID)
	f.check(err)
	first := pts[0]
	first.ID = "p2"
	second := first
	second.ID = "p10"
	second.Text = "OldVisibleToken"
	tx, err := f.db.Begin()
	f.check(err)
	defer tx.Rollback()
	f.check(saveKBEntityMetaTx(tx, kbEntityMeta{ObjectID: o.ID, Note: "OldNote"}))
	_, err = saveKBTopicPointsTx(context.Background(), tx, o, []kbStoredTopicPoint{first, second}, "OldNote", f.kb.clock().Unix())
	f.check(err)
	f.check(tx.Commit())
	for range 2 {
		hits, err := f.kb.kbSearch(context.Background(), "OldVisibleToken", kbKindTopic, 10, false)
		f.check(err)
		if len(hits) != 1 {
			t.Fatal("fully visible pre-upgrade points disappeared")
		}
		view, meta, _, err := (&kbObjectStore{db: f.db}).getEntryView(o.ID)
		f.check(err)
		if view.PointCount != 2 || view.Note != "OldNote" || meta.Note != view.Note {
			t.Fatalf("incorrect old topic projection: %+v", view)
		}
		f.check(f.kb.ingest.reconcileMaterializedFiles())
		f.check(f.kb.ingest.scheduleGeneration())
		if n := f.count("SELECT count(*) FROM kb_jobs WHERE job_id GLOB 'repair:*'"); n != 0 {
			t.Fatalf("visible old points scheduled %d repairs", n)
		}
	}
}
