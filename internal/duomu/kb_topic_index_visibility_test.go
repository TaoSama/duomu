package duomu

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestKBTopicIndexVisibility(t *testing.T) {
	for _, scenario := range []string{"legacy", "repointed", "drift", "public", "unmerge"} {
		t.Run(scenario, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			ctx := context.Background()
			store := &kbObjectStore{db: sp.db}
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			exec := func(query string, args ...any) { t.Helper(); _, err := sp.db.Exec(query, args...); check(err) }
			get := func(id string) *kbObject { t.Helper(); obj, err := store.get(id); check(err); return obj }
			hits := func(q string, external bool, want int) {
				t.Helper()
				got, err := sp.kb.kbSearch(ctx, q, kbKindTopic, 10, external)
				check(err)
				if len(got) != want {
					t.Errorf("search %s external=%v: got %+v, want %d hits", q, external, got, want)
				}
			}
			save := func(id, source, token string) {
				t.Helper()
				topic := get(id)
				tx, err := sp.db.Begin()
				check(err)
				defer tx.Rollback()
				pts := []kbStoredTopicPoint{{ID: "p1", Kind: "fact", Text: token, Sources: []kbMapSourceRef{{ID: source, Kind: kbKindChat}}}}
				body, err := saveKBTopicPointsTx(ctx, tx, topic, pts, "", sp.kb.clock().Unix())
				check(err)
				_, err = tx.Exec("UPDATE kb_objects SET output_hash=? WHERE object_id=?", kbHash(body), id)
				check(err)
				check(tx.Commit())
				check(sp.kb.store.writeText(summaryPathFor(topic), body))
			}
			seedKBNode(t, sp, "a", kbKindChat, "A")
			seedKBNode(t, sp, "b", kbKindChat, "B")
			seedKBNode(t, sp, "t", kbKindTopic, "PublicTitle")
			seedKBNode(t, sp, "u", kbKindTopic, "OtherTitle")
			save("t", "a", "PrivateReason")
			save("u", "b", "VisibleReason")
			check(sp.kb.correct().setPrivate("t", false))
			reconcile := sp.kb.ingest.reconcileMaterializedFiles
			switch scenario {
			case "legacy":
				exec("DELETE FROM kb_topic_points WHERE topic_id='t'")
				exec("INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES('t','a','h','PrivateReason'),('t','b','h','LegacyVisible')")
				seedKBLink(t, sp, "t", "b", kbDerivedLinkRelation)
				exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='a'")
				for i := 0; i < 2; i++ {
					hits("PrivateReason", false, 0)
					s, err := sp.s.kbReadSummary(get("t"))
					check(err)
					if strings.Contains(s, "PrivateReason") || !strings.Contains(s, "LegacyVisible") {
						t.Errorf("legacy summary=%q", s)
					}
					check(reconcile())
				}
				hits("LegacyVisible", false, 1)
				exec("UPDATE kb_objects SET sensitive=0 WHERE object_id='a'")
				check(reconcile())
				hits("PrivateReason", false, 1)
			case "repointed":
				exec("UPDATE search_docs SET route_json=json_set(route_json,'$.id','u') WHERE doc_id IN ('kb:topic:t','kbpub:topic:t')")
				exec("UPDATE kb_objects SET status='trashed' WHERE object_id='t'")
				exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='a'")
				for i := 0; i < 2; i++ {
					hits("PrivateReason", false, 0)
					hits("VisibleReason", false, 1)
					hits("PublicTitle", true, 0)
					entries, err := store.listPublic(nil, 20)
					check(err)
					for _, entry := range entries {
						if entry.Title == "PublicTitle" {
							t.Errorf("misrouted public list: %+v", entry)
						}
					}
					check(reconcile())
				}
				var n int
				check(sp.db.QueryRow("SELECT count(*) FROM search_docs WHERE doc_id IN ('kb:topic:t','kbpub:topic:t')").Scan(&n))
				if n != 0 {
					t.Errorf("still have %d misrouted documents", n)
				}
			case "drift":
				check(upsertSearchDoc(sp.db, searchDoc{DocID: "kb:topic:t", Kind: searchKindKB, Title: "PublicTitle", Body: "StaleBody", RouteJSON: kbRouteJSON(get("t"), kbEvent{})}.withHash()))
				hits("StaleBody", false, 0)
				check(reconcile())
				hits("StaleBody", false, 0)
				hits("PrivateReason", false, 1)
			case "public", "unmerge":
				hits("PublicTitle", true, 1)
				if scenario == "unmerge" {
					mergeID, err := sp.kb.mergeObjects("u", "t", kbKindTopic)
					check(err)
					hits("PublicTitle", true, 0)
					check(sp.kb.unmerge(mergeID))
				} else {
					check(sp.kb.correct().excludeLink("t", "a", kbDerivedLinkRelation, kbWriterUser, "exclude"))
					check(reconcile())
					check(sp.kb.correct().reallowLink("t", "a", kbDerivedLinkRelation))
					check(reconcile())
				}
				hits("PrivateReason", false, 1)
				hits("PublicTitle", true, 1)
				hits("PrivateReason", true, 0)
				if _, err := store.getPublic("u"); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("rebuild exposed unpublished topic, err=%v", err)
				}
				entry, err := store.getPublic("t")
				check(err)
				if entry.Title != "PublicTitle" {
					t.Errorf("wrong public title: %+v", entry)
				}
				check(sp.kb.correct().setPrivate("t", true))
				check(reconcile())
				if _, err := store.getPublic("t"); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("private topic returned, err=%v", err)
				}
			}
		})
	}
}

// The summary text and point count may be identical after hiding a source.
// A matching rendering hash alone cannot authorize the old automatic note.
func TestKBTopicNoteVisibilityWithIdenticalEvidence(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	seedKBNode(t, sp, "a", kbKindChat, "A")
	seedKBNode(t, sp, "b", kbKindChat, "B")
	seedKBNode(t, sp, "t", kbKindTopic, "Shared")
	store := &kbObjectStore{db: sp.db}
	topic, err := store.get("t")
	if err != nil {
		t.Fatal(err)
	}
	const note = "SecretAnnotation"
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveKBEntityMetaTx(tx, kbEntityMeta{ObjectID: "t", Note: note}); err != nil {
		t.Fatal(err)
	}
	pts := []kbStoredTopicPoint{{ID: "p1", Kind: "fact", Text: "SharedFact", Sources: []kbMapSourceRef{
		{Kind: kbKindChat, ID: "a"}, {Kind: kbKindChat, ID: "b", Evidence: &KBPoint{Kind: "fact", Text: "SharedFact"}},
	}}}
	before, err := saveKBTopicPointsTx(context.Background(), tx, topic, pts, note, sp.kb.clock().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, note) {
		t.Fatalf("fixture lacks note: %s", before)
	}
	if _, err := sp.db.Exec("UPDATE kb_objects SET sensitive=1 WHERE object_id='a'"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		topic, err = store.get("t")
		if err != nil {
			t.Fatal(err)
		}
		summary, meta, err := kbTopicSummary(sp.db, topic, sp.kb.clock().Unix())
		if err != nil {
			t.Fatal(err)
		}
		if meta.Note != "" || strings.Contains(summary, note) || !strings.Contains(summary, "SharedFact") {
			t.Errorf("summary %q note %q", summary, meta.Note)
		}
		hits, err := sp.kb.kbSearch(context.Background(), note, kbKindTopic, 10, false)
		if err != nil || len(hits) != 0 {
			t.Errorf("note matches %v, err=%v", hits, err)
		}
		if err := sp.kb.ingest.reconcileDerivedTopics(); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := loadKBEntityMeta(sp.db, "t")
	if err != nil || meta.Note != "" {
		t.Fatalf("retained note %q, err=%v", meta.Note, err)
	}
	meta.Note, meta.LockedFields = "HumanNote", []string{"note"}
	if err := saveKBEntityMetaTx(sp.db, meta); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.reconcileDerivedTopics(); err != nil {
		t.Fatal(err)
	}
	entries, _, _, err := store.listVisiblePage([]string{kbKindTopic}, "", 0, 10)
	if err != nil || len(entries) != 1 || entries[0].Note != meta.Note {
		t.Fatalf("locked note lost from browser: entries=%+v err=%v", entries, err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), meta.Note, kbKindTopic, 10, false)
	if err != nil || len(hits) != 1 {
		t.Errorf("locked note lost from search: hits=%+v err=%v", hits, err)
	}
}
