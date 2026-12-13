package collie

import (
	"context"
	"testing"
)

func TestKBSearchExternalOnlyReachesPublicIndex(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest

	// Raw chat material is private and only lands in the internal index.
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-x", MsgID: "m1", ChatKind: "dm", Text: "zephyr-unique-private-token"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}

	internal, err := sp.kb.kbSearch(context.Background(), "zephyr", "", 20, false)
	if err != nil || len(internal) == 0 {
		t.Fatalf("internal search should find the private token, got %d err=%v", len(internal), err)
	}
	external, err := sp.kb.kbSearch(context.Background(), "zephyr", "", 20, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(external) != 0 {
		t.Fatalf("external search must never match private raw material, got %+v", external)
	}
}

func TestKBListFiltersPrivateForExternal(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "c", MsgID: "m", ChatKind: "dm", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	store := &kbObjectStore{db: sp.db}
	objs, err := store.list(nil, 20)
	if err != nil || len(objs) != 1 {
		t.Fatalf("setup: %d objs err=%v", len(objs), err)
	}
	var visible int
	for _, o := range objs {
		if !o.forcedPrivate() {
			visible++
		}
	}
	if visible != 0 {
		t.Fatal("raw objects must all be invisible to external callers")
	}
}

func TestKBIngestIndependentOfInboxTrim(t *testing.T) {
	// The KB outbox is a separate table written from the full normalized
	// event, so the inbox's keep=false / 50-message trim cannot remove it.
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	for i := 0; i < inboxKeepMsgs+5; i++ {
		if err := sp.kb.ingest.enqueue(kbEvent{
			Source: "ext:larkx", Ref: "busy-conv", MsgID: "msg-" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			ChatKind: "dm", Text: "retained-line",
		}); err != nil {
			t.Fatal(err)
		}
	}
	var outbox int
	sp.db.QueryRow(`SELECT count(*) FROM kb_outbox`).Scan(&outbox)
	if outbox != inboxKeepMsgs+5 {
		t.Fatalf("KB must retain every event regardless of inbox trim, got %d", outbox)
	}
}
