package duomu

import (
	"context"
	"testing"
)

// A correction belongs to the topic in which it was made. Moving the point
// without its exclusion discloses it, and moving the exclusion instead hides
// independent facts already accepted by the other topic.
func TestKBTopicMergeKeepsExcludedEvidenceWithOriginalTopic(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"outgoing", "fold", "shared"},
		{"incoming", "shared", "fold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			ctx := context.Background()
			seedKBNode(t, sp, "shared", kbKindChat, "Shared")
			seedKBNode(t, sp, "other", kbKindChat, "Other")
			seedKBNode(t, sp, "keep", kbKindTopic, "Keep")
			seedKBNode(t, sp, "fold", kbKindTopic, "Fold")
			save := func(id string, pts ...kbStoredTopicPoint) {
				t.Helper()
				obj, err := (&kbObjectStore{db: sp.db}).get(id)
				if err != nil {
					t.Fatal(err)
				}
				tx, err := sp.db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := saveKBTopicPointsTx(ctx, tx, obj, pts, "", sp.kb.clock().Unix()); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			shared := kbMapSourceRef{Kind: kbKindChat, ID: "shared"}
			other := kbMapSourceRef{Kind: kbKindChat, ID: "other"}
			save("keep", kbStoredTopicPoint{ID: "p1", Kind: "fact", Text: "ACCEPTED", Sources: []kbMapSourceRef{shared}})
			batch := []kbTopicPendingRow{
				{Kind: "fact", Text: "EXCLUDEDWORDS", SourceKind: kbKindChat, SourceID: "shared"},
				{Kind: "fact", Text: "INDEPENDENT", SourceKind: kbKindChat, SourceID: "other"},
			}
			mixed, _ := applyKBTopicMergeOps(nil, batch, []kbTopicMergeOp{{
				Op: "add", From: []string{"c1", "c2"}, Text: "COMBINEDWORDS",
			}}, 3)
			if len(mixed) != 1 {
				t.Fatalf("expected one combined point, got %+v", mixed)
			}
			save("fold", mixed[0], kbStoredTopicPoint{ID: "p1", Kind: "fact", Text: "RESTRICTED", Why: "SECRETREASON", Sources: []kbMapSourceRef{shared, other}},
				kbStoredTopicPoint{ID: "p2", Kind: "fact", Text: "MOVABLE", Sources: []kbMapSourceRef{other}})
			if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,kind,text,source_id,created_at)
				VALUES('fold','fact','HIDDENPENDING','shared',1),('fold','fact','VISIBLEPENDING','other',2)`); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.correct().excludeLink(tc.from, tc.to, kbDerivedLinkRelation, kbWriterUser, "excluded here"); err != nil {
				t.Fatal(err)
			}
			check := func(word, want string) {
				t.Helper()
				hits, err := sp.kb.kbSearch(ctx, word, kbKindTopic, 10, false)
				if err != nil {
					t.Fatal(err)
				}
				if want == "" && len(hits) == 0 {
					return
				}
				if len(hits) != 1 || hits[0].ID != want {
					t.Errorf("search %s: got %+v, want topic %q", word, hits, want)
				}
			}
			checkPending := func(text, want string) {
				t.Helper()
				var got string
				if err := sp.db.QueryRow(`SELECT topic_id FROM kb_topic_pending WHERE text=?`, text).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("%s queued for %s, want %s", text, got, want)
				}
			}
			check("RESTRICTED", "")
			mid, err := sp.kb.mergeObjects("keep", "fold", kbKindTopic)
			if err != nil {
				t.Fatal(err)
			}
			check("RESTRICTED", "")
			check("SECRETREASON", "")
			check("EXCLUDEDWORDS", "")
			check("COMBINEDWORDS", "")
			check("INDEPENDENT", "keep")
			check("ACCEPTED", "keep")
			check("MOVABLE", "keep")
			checkPending("HIDDENPENDING", "fold")
			checkPending("VISIBLEPENDING", "keep")
			// The incoming case edits the independent copy before undo.
			// Undo may remove an unchanged copy but must keep later work.
			if tc.from == "shared" {
				if _, err := sp.db.Exec(`UPDATE kb_topic_points SET text='EDITED' WHERE topic_id='keep' AND text='INDEPENDENT'`); err != nil {
					t.Fatal(err)
				}
			}
			if err := sp.kb.unmerge(mid); err != nil {
				t.Fatal(err)
			}
			check("RESTRICTED", "")
			check("ACCEPTED", "keep")
			check("MOVABLE", "fold")
			if tc.from == "shared" {
				check("EDITED", "keep")
			}
			check("INDEPENDENT", "fold")
			check("COMBINEDWORDS", "")
			checkPending("HIDDENPENDING", "fold")
			checkPending("VISIBLEPENDING", "fold")
			if err := sp.kb.correct().reallowLink(tc.from, tc.to, kbDerivedLinkRelation); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.ingest.reconcileMaterializedFiles(); err != nil {
				t.Fatal(err)
			}
			check("RESTRICTED", "fold")
			check("COMBINEDWORDS", "fold")
			check("INDEPENDENT", "")
			check("ACCEPTED", "keep")
		})
	}
}
