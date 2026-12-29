package duomu

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestKBWorkbenchSnapshotEntersTheRealPipeline proves the production document
// adapter: a keep-tier workbench snapshot on disk becomes a real KB doc object
// through the same outbox/ingest path as conversations, with no mocks.
func TestKBWorkbenchSnapshotEntersTheRealPipeline(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.wb = newWorkbench(sp.db, sp.dir, sp.routerDir())
	sp.wb.mu.Lock()
	sp.wb.cfg = wbConfig{Modules: []WBModule{
		{ID: "mod-keep", Title: "Keep Module", Group: "g", Kind: wbKindLink, Share: wbShareKeep},
		{ID: "mod-off", Title: "Off Module", Group: "g", Kind: wbKindLink, Share: wbShareOff},
		{ID: "mod-secret", Title: "Secret", Group: "g", Kind: wbKindLink, Share: wbShareKeep, Sensitive: true},
	}}
	sp.wb.mu.Unlock()

	snapDir := sp.wb.modDir("mod-keep")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(snapDir, "2026-12-10.md")
	if err := os.WriteFile(snapPath, []byte("# keep snapshot\nreal production content"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Off and sensitive modules get no snapshots.
	for _, id := range []string{"mod-off", "mod-secret"} {
		dir := sp.wb.modDir(id)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "2026-12-10.md"), []byte("must not be archived"), 0o600)
	}

	if err := sp.kb.ingest.drainWorkbenchDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list(nil, 20)
	if err != nil || len(objs) != 1 {
		t.Fatalf("exactly one doc object expected, got %d err=%v", len(objs), err)
	}
	if objs[0].Kind != kbKindDoc || !objs[0].forcedPrivate() {
		t.Fatalf("workbench snapshot must be a private doc object: %+v", objs[0])
	}
	if !sp.kb.store.exists(objs[0].Path) || filepath.ToSlash(objs[0].Path)[:4] != "docs" {
		t.Fatalf("doc materialized outside docs/: %s", objs[0].Path)
	}

	// A second scan is idempotent: no new outbox row, no new object.
	if err := sp.kb.ingest.drainWorkbenchDocs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ = (&kbObjectStore{db: sp.db}).list(nil, 20)
	if len(objs) != 1 {
		t.Fatalf("unchanged snapshot must not duplicate objects, got %d", len(objs))
	}
}

// TestKBPublicIndexChangesThroughExplicitVisibility locks the sanitized
// index commit chain: only an explicit human expose writes kb_public, and the
// public body never carries raw text.
func TestKBPublicIndexChangesThroughExplicitVisibility(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	derived := kbSeedObject(t, sp, "topic-1", kbKindTopic)
	seedKBTopicOrigin(t, sp, derived.ID)
	c := &kbCorrect{db: sp.db}

	if err := c.setPrivate(derived.ID, false); err != nil {
		t.Fatal(err)
	}
	var publicCount int
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&publicCount)
	if publicCount != 1 {
		t.Fatalf("exposing a derived object must write one public doc, got %d", publicCount)
	}
	var body string
	sp.db.QueryRow(`SELECT body FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&body)
	if body != "" {
		t.Fatalf("public doc must be sanitized to a title-only row, got body %q", body)
	}
	external, err := sp.kb.kbSearch(context.Background(), derived.Title, "", 20, true)
	if err != nil || len(external) != 1 {
		t.Fatalf("external search should reach the exposed title, got %d err=%v", len(external), err)
	}

	if err := c.setPrivate(derived.ID, true); err != nil {
		t.Fatal(err)
	}
	sp.db.QueryRow(`SELECT count(*) FROM search_docs WHERE kind=?`, searchKindKBPublic).Scan(&publicCount)
	if publicCount != 0 {
		t.Fatal("making the object private must remove its public doc")
	}
}

// TestKBRetentionPurgeAndAutoFadeGate locks the nightly maintenance contract:
// expired objects disappear with their files, and fading respects the switch.
func TestKBRetentionPurgeAndAutoFadeGate(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	if err := ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "expiring", MsgID: "m1", ChatKind: "dm", Text: "ephemeral content"}); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	if len(objs) != 1 {
		t.Fatalf("setup: %d objects", len(objs))
	}
	path := objs[0].Path
	if _, err := sp.db.Exec(`UPDATE kb_objects SET expire_at=? WHERE object_id=?`, 1, objs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.purgeExpiredKBObjects(sp.kb.clock()); err != nil {
		t.Fatal(err)
	}
	if left, _ := (&kbObjectStore{db: sp.db}).list(nil, 10); len(left) != 0 {
		t.Fatalf("expired object must be purged, got %d", len(left))
	}
	if sp.kb.store.exists(path) {
		t.Fatal("purge must remove the materialized file")
	}

	// AutoFade off: nightly maintenance must not move objects to fading.
	sp.kb.mu.Lock()
	sp.kb.settings.AutoFade = false
	sp.kb.mu.Unlock()
	old := kbSeedObject(t, sp, "stale", kbKindProject)
	old.LastSeenAt = sp.kb.clock().AddDate(0, 0, -90).Unix()
	(&kbObjectStore{db: sp.db}).upsert(old)
	if err := sp.kb.runKBMaintenance(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := (&kbObjectStore{db: sp.db}).get("stale")
	if got.Status != kbObjectActive {
		t.Fatalf("auto_fade off must prevent fading, got %q", got.Status)
	}
}
