package collie

import (
	"context"
	"os"
	"strings"
	"testing"
)

// C12-04 direction 1: B is folded into primary A and a new B line is ingested
// after the merge, so the surviving aggregate is tagged with B even though it
// also carries A's lines. Forgetting the primary source A must purge A's text
// from every index and materialization, while the aggregate survives rebuilt
// from the remaining B receipts.
func TestKBForgetPrimaryAfterPostMergeIngestRebuildsSurvivingAggregate(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest

	evA := kbEvent{Source: "ext:c1204p1-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "c1204p1alpha"}
	evB := kbEvent{Source: "ext:c1204p1-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "c1204p1bravo"}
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

	// A B-source line archived after the merge lands on the folded primary and
	// makes the aggregate's route source B.
	evBAfter := kbEvent{Source: evB.Source, Ref: evB.Ref, MsgID: "m2", ChatKind: "dm", Text: "c1204p1bravotwo"}
	ingestKBMergeEvents(t, in, evBAfter)

	requireKBSearchObject(t, sp, evA.Text, objA.ID)
	requireKBSearchObject(t, sp, evB.Text, objA.ID)
	requireKBSearchObject(t, sp, evBAfter.Text, objA.ID)

	if _, err := sp.kb.forgetSource(evA.Source); err != nil {
		t.Fatalf("forget primary source: %v", err)
	}

	// A's own lines must not remain searchable in any document.
	hits, err := sp.kb.kbSearch(context.Background(), evA.Text, "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("forgotten primary text %q still searchable: %+v", evA.Text, hits)
	}

	// B's generations survive on the primary object and resolve to it.
	requireKBSearchObject(t, sp, evB.Text, objA.ID)
	requireKBSearchObject(t, sp, evBAfter.Text, objA.ID)

	// The aggregate doc is rebuilt from the remaining B receipts only.
	var aggregate string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+kbKindChat+":"+objA.ID).Scan(&aggregate); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(aggregate, evA.Text) {
		t.Fatalf("surviving aggregate still contains forgotten primary line: %q", aggregate)
	}
	for _, want := range []string{evB.Text, evBAfter.Text} {
		if !strings.Contains(aggregate, want) {
			t.Fatalf("rebuilt aggregate lost surviving line %q: %q", want, aggregate)
		}
	}

	// The materialized file is re-rendered from the same remaining set.
	content, err := os.ReadFile(sp.kb.store.path(objA.Path))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), evA.Text) {
		t.Fatalf("materialized primary file still contains forgotten line: %s", content)
	}
	for _, want := range []string{evB.Text, evBAfter.Text} {
		if !strings.Contains(string(content), want) {
			t.Fatalf("rebuilt primary file lost surviving line %q", want)
		}
	}

	// No search document may carry A's source tag anymore.
	var tagged int
	if err := sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE json_extract(route_json,'$.source')=?`, evA.Source).Scan(&tagged); err != nil {
		t.Fatal(err)
	}
	if tagged != 0 {
		t.Fatalf("%d search docs still tagged with forgotten primary source %q", tagged, evA.Source)
	}
}

// C12-04 direction 2: B and C are both folded into A and the aggregate is
// still tagged A. Forgetting A deletes that aggregate by route source; it must
// be rebuilt from the surviving B/C receipts so a query combining one word
// from each retained source still matches the one aggregate holding both.
func TestKBForgetPrimaryWithTwoMergedSourcesKeepsCombinedQuery(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest

	evA := kbEvent{Source: "ext:c1204p2-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "c1204p2alpha"}
	evB := kbEvent{Source: "ext:c1204p2-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "c1204p2bravo"}
	evC := kbEvent{Source: "ext:c1204p2-c", Ref: "conv-c", MsgID: "m1", ChatKind: "dm", Text: "c1204p2charlie"}
	ingestKBMergeEvents(t, in, evA, evB, evC)

	store := &kbObjectStore{db: sp.db}
	objA, err := store.get(kbObjectIDFor(evA))
	if err != nil {
		t.Fatal(err)
	}
	objB, err := store.get(kbObjectIDFor(evB))
	if err != nil {
		t.Fatal(err)
	}
	objC, err := store.get(kbObjectIDFor(evC))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.mergeObjects(objA.ID, objB.ID, kbKindChat); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.mergeObjects(objA.ID, objC.ID, kbKindChat); err != nil {
		t.Fatal(err)
	}

	aggregateDocID := "kb:" + kbKindChat + ":" + objA.ID
	var routeSource string
	if err := sp.db.QueryRow(`SELECT json_extract(route_json,'$.source') FROM search_docs WHERE doc_id=?`, aggregateDocID).Scan(&routeSource); err != nil {
		t.Fatal(err)
	}
	if routeSource != evA.Source {
		t.Fatalf("setup: aggregate route source = %q, want primary %q (earliest receipt)", routeSource, evA.Source)
	}

	combined := evB.Text + " " + evC.Text
	requireKBSearchObject(t, sp, combined, objA.ID)

	if _, err := sp.kb.forgetSource(evA.Source); err != nil {
		t.Fatalf("forget primary source: %v", err)
	}

	// A's word is gone everywhere.
	hits, err := sp.kb.kbSearch(context.Background(), evA.Text, "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("forgotten primary text %q still searchable: %+v", evA.Text, hits)
	}

	// Each retained source still resolves to the surviving aggregate object.
	requireKBSearchObject(t, sp, evB.Text, objA.ID)
	requireKBSearchObject(t, sp, evC.Text, objA.ID)

	// The combined B+C query must still hit the rebuilt aggregate.
	hits, err = sp.kb.kbSearch(context.Background(), combined, "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != objA.ID {
		t.Fatalf("combined B/C query %q returned %+v, want only %s", combined, hits, objA.ID)
	}

	var aggregate string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, aggregateDocID).Scan(&aggregate); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(aggregate, evA.Text) {
		t.Fatalf("rebuilt aggregate still contains forgotten A line: %q", aggregate)
	}
	if !strings.Contains(aggregate, evB.Text) || !strings.Contains(aggregate, evC.Text) {
		t.Fatalf("rebuilt aggregate must keep both retained lines: %q", aggregate)
	}

	content, err := os.ReadFile(sp.kb.store.path(objA.Path))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), evA.Text) {
		t.Fatalf("materialized file still contains forgotten A line: %s", content)
	}
	if !strings.Contains(string(content), evB.Text) || !strings.Contains(string(content), evC.Text) {
		t.Fatalf("materialized file must keep B and C lines: %s", content)
	}
}
