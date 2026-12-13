package collie

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// TestKBR5TailMessagePastAggregateCapStaysSearchable locks the r4 search
// regression: once the aggregate doc no longer contains a tail message (the
// 64KiB aggregate keeps the head and drops later lines), that message exists
// only in its per-message document, whose timestamp is older than the
// aggregate's. A max-ts predicate would silently drop the hit; the windowed
// CTE must still return it.
func TestKBR5TailMessagePastAggregateCapStaysSearchable(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	conv := "conv-r5-cap"
	// First fill beyond the aggregate cap with head filler, then add the
	// needle as the newest line so it lives only in its per-message doc.
	filler := kbEvent{Source: "ext:larkx", Ref: conv, ChatKind: "dm"}
	for i := 0; i < 700; i++ {
		filler.MsgID = "f" + strings.Repeat("a", 6) + "-" + string(rune('a'+i%26)) + "-" + strconv.Itoa(i)
		filler.Text = "filler-r5-" + strconv.Itoa(i) + "-" + strings.Repeat("z", 80)
		if err := ingest.enqueue(filler); err != nil {
			t.Fatal(err)
		}
	}
	needle := kbEvent{Source: "ext:larkx", Ref: conv, MsgID: "needle-1", ChatKind: "dm",
		Text: "unique-tail-needle-r5probe only in per-message doc"}
	if err := ingest.enqueue(needle); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if err := ingest.drainDue(context.Background(), 100); err != nil {
			t.Fatal(err)
		}
	}
	var pending int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_outbox WHERE status<>?`, kbOutboxStored).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("setup: %d rows did not settle stored", pending)
	}
	// Prove the aggregate really dropped the tail needle.
	var aggregateBody string
	if err := sp.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`,
		"kb:chat:"+kbObjectIDFor(needle)).Scan(&aggregateBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(aggregateBody, "unique-tail-needle-r5probe") {
		t.Fatal("setup invariant failed: the needle must be outside the capped aggregate")
	}
	// Reproduce the cross-second shape: later aggregate ticks outrank the
	// needle's per-message document.
	if _, err := sp.db.Exec(`UPDATE search_docs SET ts=? WHERE doc_id LIKE ? ESCAPE '\'`,
		100, kbMessagePattern(kbObjectIDFor(needle))); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE search_docs SET ts=? WHERE doc_id=?`,
		200, "kb:chat:"+kbObjectIDFor(needle)); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "unique-tail-needle-r5probe", "", 20, false)
	if err != nil || len(hits) != 1 {
		t.Fatalf("older per-message hit must survive, got %d hits err=%v", len(hits), err)
	}
}

// TestKBR5SameSecondBatchDoesNotStarveLimit locks the second r4 search
// regression: one conversation archived in a single same-second batch owns
// several documents sharing one timestamp; they must collapse to one object
// instead of consuming the whole LIMIT and hiding other matching objects.
func TestKBR5SameSecondBatchDoesNotStarveLimit(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	batch := kbEvent{Source: "ext:larkx", Ref: "conv-r5-batch-a", ChatKind: "dm"}
	for i := 0; i < 5; i++ {
		batch.MsgID = "m" + strconv.Itoa(i)
		batch.Text = "deployplan-r5 shared term batch A " + strconv.Itoa(i)
		if err := ingest.enqueue(batch); err != nil {
			t.Fatal(err)
		}
	}
	other := kbEvent{Source: "ext:larkx", Ref: "conv-r5-batch-b", MsgID: "m1", ChatKind: "dm",
		Text: "deployplan-r5 shared term from conversation B"}
	if err := ingest.enqueue(other); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	// Pin every document to the same second, the production shape of one
	// drainDue tick using time.Now().Unix().
	if _, err := sp.db.Exec(`UPDATE search_docs SET ts=500`); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "deployplan-r5", "", 3, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, h := range hits {
		seen[h.ID] = true
	}
	if len(hits) != 2 || !seen[kbObjectIDFor(batch)] || !seen[kbObjectIDFor(other)] {
		t.Fatalf("LIMIT must count objects, not same-second documents, got %+v", hits)
	}
}

// TestKBR5ForgetAfterUnmergeKeepsActiveMultiSourceObject locks the r4
// forgetSource regression: a reversed merge (split=1) is history, not a live
// fold, so its surviving multi-source primary must not be treated as a shell
// when one of its original sources is forgotten.
func TestKBR5ForgetAfterUnmergeKeepsActiveMultiSourceObject(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	events := []kbEvent{
		{Source: "ext:srcA-r5", Ref: "conv-a", MsgID: "m1", ChatKind: "dm", Text: "source-a-r5"},
		{Source: "ext:srcB-r5", Ref: "conv-b", MsgID: "m1", ChatKind: "dm", Text: "source-b-r5"},
		{Source: "ext:srcC-r5", Ref: "conv-c", MsgID: "m1", ChatKind: "dm", Text: "source-c-r5"},
	}
	for _, ev := range events {
		if err := ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := ingest.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	store := &kbObjectStore{db: sp.db}
	objA, err := store.get(kbObjectIDFor(events[0]))
	if err != nil {
		t.Fatal(err)
	}
	objB, err := store.get(kbObjectIDFor(events[1]))
	if err != nil {
		t.Fatal(err)
	}
	objC, err := store.get(kbObjectIDFor(events[2]))
	if err != nil {
		t.Fatal(err)
	}
	// Fold B and C into A, then reverse only the C merge: A stays a live
	// object supported by srcA and srcB, and a split=1 history row names A as
	// the primary of the restored C generation.
	mergeBC, err := sp.kb.mergeObjects(objA.ID, objB.ID, kbKindChat)
	if err != nil {
		t.Fatal(err)
	}
	mergeCC, err := sp.kb.mergeObjects(objA.ID, objC.ID, kbKindChat)
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.unmerge(mergeCC); err != nil {
		t.Fatal(err)
	}
	report, err := sp.kb.forgetSource(events[2].Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.get(objA.ID); err != nil {
		t.Fatalf("multi-source primary must survive forgetting a reversed-merge source: %v", err)
	}
	if _, err := store.get(objB.ID); err != nil {
		t.Fatalf("the still-folded generation must survive: %v", err)
	}
	if _, err := store.get(objC.ID); err == nil {
		t.Fatal("the single-source restored object is a legitimate orphan and must be forgotten")
	}
	if report["objects"] != 1 {
		t.Fatalf("exactly one orphan object must be counted, got report=%v", report)
	}
	// The reversed merge row and its manifest stay as history.
	var split int
	if err := sp.db.QueryRow(`SELECT split FROM kb_merges WHERE merge_id=?`, mergeCC).Scan(&split); err != nil {
		t.Fatal(err)
	}
	if split != 1 {
		t.Fatal("unmerge history must remain untouched by forget")
	}
	// And the live merge still resolves.
	var live int
	sp.db.QueryRow(`SELECT count(*) FROM kb_merges WHERE merge_id=? AND split=0`, mergeBC).Scan(&live)
	if live != 1 {
		t.Fatal("the live merge must remain active")
	}
}

// TestKBR5MentionAllRequiresLeadingBoundary locks the email-like prefix edge:
// a marker glued to an identifier character on its left is not a broadcast.
func TestKBR5MentionAllRequiresLeadingBoundary(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"email local part is not at-all", "reach me at foo@all.com later", false},
		{"everyone domain is not at-all", "see docs@everyone.net now", false},
		{"channel glued to prefix", "x@channel y", false},
		{"parenthesized marker stays broadcast", "(@all) listen", true},
		{"marker after space stays broadcast", "call @all now", true},
		{"marker at text start stays broadcast", "@all eyes", true},
		{"marker after newline stays broadcast", "line one\n@all line two", true},
		{"chinese marker unaffected", "foo@所有人 请看", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := kbDetectMentionAll(tc.text); got != tc.want {
				t.Fatalf("kbDetectMentionAll(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}
