package duomu

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func ingestKBMergeEvents(t *testing.T, in *kbIngest, events ...kbEvent) {
	t.Helper()
	for _, ev := range events {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
}

func requireKBSearchObject(t *testing.T, sp *Super, text, wantID string) {
	t.Helper()
	hits, err := sp.kb.kbSearch(context.Background(), text, "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != wantID {
		t.Fatalf("search %q returned %+v, want only %s", text, hits, wantID)
	}
}

func TestKBMergedConversationIngestsIntoPrimary(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	evA := kbEvent{Source: "ext:merge-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "primary-before-merge"}
	evB := kbEvent{Source: "ext:merge-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "merged-before-merge"}
	ingestKBMergeEvents(t, in, evA, evB)

	store := &kbObjectStore{db: sp.db}
	primary, err := store.get(kbObjectIDFor(evA))
	if err != nil {
		t.Fatal(err)
	}
	merged, err := store.get(kbObjectIDFor(evB))
	if err != nil {
		t.Fatal(err)
	}
	mergeID, err := sp.kb.mergeObjects(primary.ID, merged.ID, kbKindChat)
	if err != nil {
		t.Fatal(err)
	}

	after := kbEvent{Source: evB.Source, Ref: evB.Ref, MsgID: "m2", ChatKind: "dm", Text: "merged-after-merge"}
	ingestKBMergeEvents(t, in, after)
	var receiptObject, receiptPath string
	if err := sp.db.QueryRow(`SELECT object_id,path FROM kb_receipts WHERE source=? AND ref=? AND line_hash=?`,
		after.Source, after.Ref, kbHash(after.Source, after.Ref, after.MsgID, after.Text)).Scan(&receiptObject, &receiptPath); err != nil {
		t.Fatal(err)
	}
	if receiptObject != primary.ID || receiptPath != primary.Path {
		t.Fatalf("post-merge receipt points at %s/%s, want %s/%s", receiptObject, receiptPath, primary.ID, primary.Path)
	}
	content, err := os.ReadFile(sp.kb.store.path(primary.Path))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), after.Text) {
		t.Fatalf("primary file does not contain the post-merge message: %q", content)
	}
	requireKBSearchObject(t, sp, evB.Text, primary.ID)
	requireKBSearchObject(t, sp, after.Text, primary.ID)
	var aggregate string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:chat:"+primary.ID).Scan(&aggregate); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{evA.Text, evB.Text, after.Text} {
		if !strings.Contains(aggregate, want) {
			t.Fatalf("primary aggregate is missing %q: %q", want, aggregate)
		}
	}

	if err := sp.kb.unmerge(mergeID); err != nil {
		t.Fatal(err)
	}
	requireKBSearchObject(t, sp, evB.Text, merged.ID)
}

func TestKBChainedMergeIngestsIntoCurrentPrimary(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	events := []kbEvent{
		{Source: "ext:chain-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "chain primary"},
		{Source: "ext:chain-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "chain merged"},
		{Source: "ext:chain-c", Ref: "conv-c", MsgID: "m1", ChatKind: "dm", Text: "chain root"},
	}
	ingestKBMergeEvents(t, in, events...)
	store := &kbObjectStore{db: sp.db}
	objects := make([]*kbObject, len(events))
	for i, ev := range events {
		obj, err := store.get(kbObjectIDFor(ev))
		if err != nil {
			t.Fatal(err)
		}
		objects[i] = obj
	}
	if _, err := sp.kb.mergeObjects(objects[0].ID, objects[1].ID, kbKindChat); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{objects[1].ID, objects[0].ID}, {objects[2].ID, objects[1].ID}} {
		if _, err := sp.kb.mergeObjects(pair[0], pair[1], kbKindChat); err == nil {
			t.Fatalf("merge %s <- %s must reject a trashed endpoint", pair[0], pair[1])
		}
	}
	if _, err := sp.kb.mergeObjects(objects[2].ID, objects[0].ID, kbKindChat); err != nil {
		t.Fatal(err)
	}

	after := kbEvent{Source: events[1].Source, Ref: events[1].Ref, MsgID: "m2", ChatKind: "dm", Text: "chain-after-both-merges"}
	ingestKBMergeEvents(t, in, after)
	var objectID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_receipts WHERE source=? AND ref=? AND line_hash=?`,
		after.Source, after.Ref, kbHash(after.Source, after.Ref, after.MsgID, after.Text)).Scan(&objectID); err != nil {
		t.Fatal(err)
	}
	if objectID != objects[2].ID {
		t.Fatalf("chained merge routed the new receipt to %s, want %s", objectID, objects[2].ID)
	}
	requireKBSearchObject(t, sp, events[1].Text, objects[2].ID)
	requireKBSearchObject(t, sp, after.Text, objects[2].ID)
}

func TestKBCurrentObjectIDRejectsMergeCycle(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	events := []kbEvent{
		{Source: "ext:cycle-a", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "cycle a"},
		{Source: "ext:cycle-b", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "cycle b"},
	}
	ingestKBMergeEvents(t, in, events...)
	store := &kbObjectStore{db: sp.db}
	objects := make([]*kbObject, len(events))
	for i, ev := range events {
		obj, err := store.get(kbObjectIDFor(ev))
		if err != nil {
			t.Fatal(err)
		}
		objects[i] = obj
	}
	if _, err := sp.kb.mergeObjects(objects[0].ID, objects[1].ID, kbKindChat); err != nil {
		t.Fatal(err)
	}
	// Simulate a persisted merge cycle in SQLite directly (restore now rejects
	// live merged shells) and verify currentObjectID terminates with an error.
	if _, err := sp.db.Exec(`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,created_at,split) VALUES(?,?,?,?,?,?,0)`,
		"m-cycle", kbKindChat, objects[1].ID, objects[0].ID, "", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := in.currentObjectID(objects[0].ID)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a persisted merge cycle must return an error")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("currentObjectID did not terminate on a persisted merge cycle")
	}
}
