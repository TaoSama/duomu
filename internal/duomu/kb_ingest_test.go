package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func startKBEngine(t *testing.T, sp *Super) {
	t.Helper()
	sp.kb.mu.Lock()
	sp.kb.settings.Enabled = true
	sp.kb.mu.Unlock()
	sp.kb.start()
	if !sp.kbOn() {
		t.Fatal("engine did not reach on state")
	}
	t.Cleanup(sp.kb.stop)
}

// startKBEngineByHand turns the engine on without its background pass, for a
// test that runs scheduling and jobs itself. The pass comes due every two
// seconds and would do some of that work in between on a slow computer.
func startKBEngineByHand(t *testing.T, sp *Super) {
	t.Helper()
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
}

func TestKBIngestStoresPrivateChatAndReplayIsIdempotent(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest

	ev := kbEvent{
		Source: "ext:larkx", Ref: "conv-1", MsgID: "m1", Sender: "Alex",
		ChatKind: "dm", Text: "quarterly-secret-word-42",
	}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}

	store := &kbObjectStore{db: sp.db}
	objs, err := store.list(nil, 20)
	if err != nil || len(objs) != 1 {
		t.Fatalf("expected one object, got %d err=%v", len(objs), err)
	}
	obj := objs[0]
	if !obj.forcedPrivate() {
		t.Fatal("raw chat material must be forced private")
	}
	// Internal FTS holds one per-message doc plus the conversation aggregate;
	// the public index stays empty because raw chat is forced private.
	var internalCount, publicCount int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKB).Scan(&internalCount)
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&publicCount)
	if internalCount != 2 || publicCount != 0 {
		t.Fatalf("fts docs internal=%d public=%d, want 2 and 0", internalCount, publicCount)
	}
	var body string
	sp.db.QueryRow(`SELECT body FROM search_docs WHERE kind=?`, searchKindKB).Scan(&body)
	if body != ev.Text {
		t.Fatalf("internal body = %q, want full text", body)
	}
	// The private word is absent from the public index entirely.
	var publicHit int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=? AND body LIKE ?`, searchKindKBPublic, "%quarterly-secret-word-42%").Scan(&publicHit)
	if publicHit != 0 {
		t.Fatal("private message text must never appear in the public index")
	}
	// The authoritative file line was written once.
	rel := "chats/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/messages.md"
	if !sp.kb.store.exists(rel) {
		t.Fatal("chat message file was not written")
	}

	// Replay the identical event: receipts keep it from duplicating.
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var receiptCount, objCount int
	sp.db.QueryRow(`SELECT count(*) FROM kb_receipts`).Scan(&receiptCount)
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects`).Scan(&objCount)
	if receiptCount != 1 || objCount != 1 {
		t.Fatalf("replay duplicated data: receipts=%d objects=%d", receiptCount, objCount)
	}
}

func TestKBIngestChatNameBecomesRawObjectTitle(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest

	// First arrival without a human name: the protocol ref is the title.
	ev := kbEvent{
		Source: "ext:larkx", Ref: "conv-42", MsgID: "m1", Sender: "Alex",
		ChatKind: "dm", Text: "first line",
	}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	id := kbObjectIDFor(ev)
	store := &kbObjectStore{db: sp.db}
	if obj, err := store.get(id); err != nil || obj.Title != "conv-42" {
		t.Fatalf("without ChatName title=%q err=%v, want the ref", objTitle(obj), err)
	}

	// A later event carries the conversation display name: upsert self-heals
	// the stored title instead of leaving the internal ref on show.
	named := ev
	named.MsgID = "m2"
	named.Text = "second line"
	named.ChatName = "前端平台周会"
	if err := ingest.enqueue(named); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	obj, err := store.get(id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Title != "前端平台周会" {
		t.Fatalf("title=%q, want the human ChatName", obj.Title)
	}
}

func objTitle(o *kbObject) string {
	if o == nil {
		return ""
	}
	return o.Title
}

func TestKBIngestBlockedEventCreatesNothing(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	// Group chats are off in the default rules.
	err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "g1", MsgID: "m9", ChatKind: "group", Text: "noise"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var n int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects`).Scan(&n)
	if n != 0 {
		t.Fatalf("blocked event must not create an object, got %d", n)
	}
	var status string
	sp.db.QueryRow(`SELECT status FROM kb_outbox`).Scan(&status)
	if status != kbOutboxSkipped {
		t.Fatalf("blocked event should be marked skipped, got %q", status)
	}
}

func TestKBIngestOffWritesNothingAndNeverErrors(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	// Engine stays off: enqueue is a silent no-op and the origin flow is unaffected.
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "c", MsgID: "m", ChatKind: "dm", Text: "x"}); err != nil {
		t.Fatalf("enqueue while off must not error: %v", err)
	}
	var n int
	sp.db.QueryRow(`SELECT count(*) FROM kb_outbox`).Scan(&n)
	if n != 0 {
		t.Fatalf("closed experiment must not write the outbox, got %d rows", n)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatalf("drain while off must be inert, got %v", err)
	}
}

func TestStoredKBEventsForObjectKeepsOwnedGenerationsInOrder(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
		t.Fatal(err)
	}
	const target = "obj-target"
	type row struct {
		msg, text, status string
		created           int64
		receiptObject     string
	}
	rows := []row{
		{msg: "m1", text: "one", status: kbOutboxStored, created: 100, receiptObject: target},
		{msg: "m2", text: "split sibling", status: kbOutboxStored, created: 101, receiptObject: "obj-other"},
		{msg: "m3", text: "legacy", status: kbOutboxLegacyDone, created: 90, receiptObject: target},
		{msg: "m4", text: "pending", status: kbOutboxPending, created: 91, receiptObject: target},
		{msg: "m5", text: "merged", status: kbOutboxStored, created: 95, receiptObject: target},
		{msg: "noise", text: "unrelated", status: kbOutboxStored, created: 1},
	}
	for _, r := range rows {
		source, ref := "ext:larkx", "conv-a"
		if r.msg == "m5" {
			ref = "conv-b"
		}
		if r.msg == "noise" {
			source, ref = "noise", "conv-noise"
		}
		ev := kbEvent{Source: source, Ref: ref, MsgID: r.msg, Text: r.text}
		payload, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at)
			VALUES(?,?,?,?,?,0,0,?)`, source+":"+ref+":"+r.msg, source, ref, string(payload), r.status, r.created); err != nil {
			t.Fatal(err)
		}
		if r.receiptObject == "" {
			continue
		}
		lineHash := kbHash(source, ref, r.msg, r.text)
		if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
			VALUES(?,?,?,'',?,?,'',?)`, source, ref, r.receiptObject, lineHash, kbHash(r.text), r.created); err != nil {
			t.Fatal(err)
		}
	}
	// Another owned line on conv-a must not duplicate joined outbox rows.
	if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
		VALUES('ext:larkx','conv-a',?,'','other-hash','','',1)`, target); err != nil {
		t.Fatal(err)
	}

	events, err := storedKBEventsForObject(sp.db, target)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(events))
	for _, ev := range events {
		ids = append(ids, ev.MsgID)
	}
	if got, want := strings.Join(ids, ","), "m3,m5,m1"; got != want {
		t.Fatalf("stored event order = %q, want %q", got, want)
	}
}
