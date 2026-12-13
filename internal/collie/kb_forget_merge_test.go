package collie

import (
	"context"
	"strings"
	"testing"
)

// Forgetting a merged source removes both its per-message docs and its lines
// from the surviving primary's aggregate while preserving the primary's own lines.
func TestKBForgetMergedSourceRevokesSourceIndexes(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest

	evA := kbEvent{Source: "ext:c1204-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "c1204-alpha-anchor"}
	evB := kbEvent{Source: "ext:c1204-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "c1204-beta-before-merge"}
	ingestKBMergeEvents(t, in, evA, evB)

	store := &kbObjectStore{db: sp.db}
	objA, err := store.get(kbObjectIDFor(evA))
	if err != nil {
		t.Fatal(err)
	}
	objB, err := store.get(kbObjectIDFor(evB))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.mergeObjects(objA.ID, objB.ID, kbKindChat); err != nil {
		t.Fatal(err)
	}

	// A B-source line archived after the merge is indexed under A's doc id.
	evBAfter := kbEvent{Source: evB.Source, Ref: evB.Ref, MsgID: "m2", ChatKind: "dm", Text: "c1204-beta-after-merge"}
	ingestKBMergeEvents(t, in, evBAfter)

	// Baseline: both B generations are findable through the surviving primary.
	requireKBSearchObject(t, sp, evB.Text, objA.ID)
	requireKBSearchObject(t, sp, evBAfter.Text, objA.ID)

	if _, err := sp.kb.forgetSource(evB.Source); err != nil {
		t.Fatalf("forget source: %v", err)
	}

	// B's content must no longer match anywhere in the internal KB index.
	for _, text := range []string{evB.Text, evBAfter.Text} {
		hits, err := sp.kb.kbSearch(context.Background(), text, "", 20, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 0 {
			t.Fatalf("forgotten source text %q still searchable: %+v", text, hits)
		}
	}
	// A's own content survives and still resolves to A.
	requireKBSearchObject(t, sp, evA.Text, objA.ID)

	// No search document may carry B's source tag anymore.
	var tagged int
	if err := sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE json_extract(route_json,'$.source')=?`, evB.Source).Scan(&tagged); err != nil {
		t.Fatal(err)
	}
	if tagged != 0 {
		t.Fatalf("%d search docs still tagged with forgotten source %q", tagged, evB.Source)
	}
	// In particular, B's per-message docs written under A's id are gone.
	var underPrimary int
	if err := sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE doc_id LIKE ? AND json_extract(route_json,'$.source')=?`,
		kbMessagePattern(objA.ID), evB.Source).Scan(&underPrimary); err != nil {
		t.Fatal(err)
	}
	if underPrimary != 0 {
		t.Fatalf("%d B per-message docs remain under primary %s", underPrimary, objA.ID)
	}
	// The rebuilt A aggregate keeps A's lines and drops every B line.
	var aggregate string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+kbKindChat+":"+objA.ID).Scan(&aggregate); err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"beta-before-merge", "beta-after-merge"} {
		if strings.Contains(aggregate, banned) {
			t.Fatalf("primary aggregate still contains forgotten line %q: %q", banned, aggregate)
		}
	}
	if !strings.Contains(aggregate, "alpha-anchor") {
		t.Fatalf("primary aggregate lost A's own line: %q", aggregate)
	}
	// The shell row and its aggregate doc are purged, while A stays live.
	if _, err := store.get(objB.ID); err == nil {
		t.Fatal("merged shell B must be removed by forget")
	}
	if _, err := store.get(objA.ID); err != nil {
		t.Fatalf("primary A must survive forget: %v", err)
	}
}
