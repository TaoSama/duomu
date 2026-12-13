package collie

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ── P1-01 A: collection-blocked text never enters aggregate index or file ──

func TestKBR3BlockedTextNeverEntersArchive(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest

	blocked := kbEvent{Source: "ext:larkx", Ref: "g-r3", MsgID: "m1", ChatKind: "group", Text: "blocked-secret-r3"}
	mentioned := kbEvent{Source: "ext:larkx", Ref: "g-r3", MsgID: "m2", ChatKind: "group", Mentioned: true, Text: "allowed-mention-r3"}
	if err := ingest.enqueue(blocked); err != nil {
		t.Fatal(err)
	}
	if err := ingest.enqueue(mentioned); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}

	var skippedStatus string
	sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`, "ext:larkx:g-r3:m1").Scan(&skippedStatus)
	if skippedStatus != kbOutboxSkipped {
		t.Fatalf("blocked row must be skipped, got %q", skippedStatus)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "blocked-secret-r3", "", 20, false)
	if err != nil || len(hits) != 0 {
		t.Fatalf("blocked text leaked into the index: %d hits err=%v", len(hits), err)
	}
	rel := "chats/" + kbSafeID("ext:larkx") + "/" + kbSafeID("g-r3") + "/messages.md"
	content, err := os.ReadFile(filepath.Join(sp.kb.store.root, rel))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "blocked-secret-r3") {
		t.Fatalf("blocked text leaked into the materialized file: %s", content)
	}
	if !strings.Contains(string(content), "allowed-mention-r3") {
		t.Fatal("the allowed message must still be archived")
	}
}

// ── P1-01 B: purged text cannot be resurrected by a later message ──

func TestKBR3PurgedTextCannotResurrect(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r3-purge", MsgID: "m1", ChatKind: "dm", Text: "old-expired-r3-token"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	if len(objs) != 1 {
		t.Fatalf("setup: %d objects", len(objs))
	}
	if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=1 WHERE object_id=?`, objs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(sp.kb.clock()); err != nil {
		t.Fatal(err)
	}
	var expired int
	sp.db.QueryRow(`SELECT count(*) FROM kb_outbox WHERE status=?`, kbOutboxExpired).Scan(&expired)
	if expired == 0 {
		t.Fatal("purge must expire the source outbox rows")
	}

	ev.MsgID = "m2"
	ev.Text = "fresh-new-r3-token"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "old-expired-r3-token", "", 20, false); len(hits) != 0 {
		t.Fatalf("purged text resurrected: %+v", hits)
	}
	if hits, _ := sp.kb.kbSearch(context.Background(), "fresh-new-r3-token", "", 20, false); len(hits) == 0 {
		t.Fatal("the new message must be searchable")
	}
}

// ── P1-02: receipt replay still rebuilds a missing file; notes are serialized ──

func TestKBR3ReplayRebuildsMissingFile(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r3-file", MsgID: "m1", ChatKind: "dm", Text: "reconcile-r3"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	rel := "chats/" + kbSafeID("ext:larkx") + "/" + kbSafeID("conv-r3-file") + "/messages.md"
	if err := sp.kb.store.remove(rel); err != nil {
		t.Fatal(err)
	}
	// Simulate the crash window: row goes back to pending while the receipt exists.
	if _, err := sp.db.Exec(`UPDATE kb_outbox SET status=?`, kbOutboxPending); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if !sp.kb.store.exists(rel) {
		t.Fatal("the receipt short-circuit must still reconcile a missing file")
	}
}

// ── P1-03: every search hit id resolves through show ──

func TestKBR3SearchHitFeedsShow(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-r3-show", MsgID: "m1", ChatKind: "dm", Text: "show-roundtrip-r3"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	ev.MsgID = "m2"
	ev.Text = "second-show-roundtrip"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	hits, err := sp.kb.kbSearch(context.Background(), "show-roundtrip-r3", "", 20, false)
	if err != nil || len(hits) == 0 {
		t.Fatalf("no search hits: %d err=%v", len(hits), err)
	}
	for _, h := range hits {
		if strings.Contains(h.ID, ":m:") {
			t.Fatalf("hit id must be the bare object id, got %q", h.ID)
		}
		res := call("GET", "/api/super/kb/show/"+h.ID, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("search hit %q must resolve via show, got %d %s", h.ID, res.Code, res.Body)
		}
	}
}
