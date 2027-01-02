package duomu

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kbHASnapshot(t *testing.T, s *Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "herd.db.snap")
	if _, err := s.currentSuper().db.Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	return path
}

func kbHAVersionedSnapshot(t *testing.T, s *Server, dir string, epoch, seq uint64) string {
	t.Helper()
	path := filepath.Join(dir, "kb-"+randomToken()+".snap")
	if _, err := s.currentSuper().db.Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	tree, err := encodeHARouterTree(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := haRouterSnapshot{status: HARouterStatus{Supported: true, Verified: true, Epoch: epoch, Seq: seq, Digest: uploadDigest(tree)}, data: tree}
	if err := snap.seal(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	return path
}

func kbHAInstall(t *testing.T, s *Server, src string) {
	t.Helper()
	if err := s.reloadFromHASnapshot(src); err != nil {
		t.Fatal(err)
	}
	active := s.currentSuper()
	waitSearchBackfillEnd(t, active)
	t.Cleanup(func() {
		active.releaseHubLiveLock()
		if err := active.db.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestKBHAPromotionFailbackRestart(t *testing.T) {
	primary, p, node, machine, mux := kbTestPlacement(t)
	initializeKBPlacementWithArchive(t, primary, p)
	requestKBMove(t, mux, machine.ID)
	for range 3 {
		stepKBPlacement(t, p)
	}
	if err := kbPutKV(primary.db, kbSettingsKey, primary.kb.currentSettings()); err != nil {
		t.Fatal(err)
	}
	primary.s.ha = newHAManager(primary.s, primary.db, primary.dir, HAOptions{})
	warm, _ := newKBTestEnv(t)
	warm.s.herdr = primary.s.herdr
	warm.s.ha = newHAManager(warm.s, warm.db, warm.dir, HAOptions{Standby: true})
	standby, err := newKBPlacement(warm.s, warm.dir)
	if err != nil {
		t.Fatal(err)
	}
	warm.s.kbPlacement, warm.s.kbResourceHop = standby, standby.serveResource
	routes := http.NewServeMux()
	warm.s.kbRoutes(routes)
	if standby.record.Stage != kbPlacementInit {
		t.Fatal("standby did not cache init")
	}
	check := func(s *Server, mux http.Handler) {
		t.Helper()
		stepKBPlacement(t, s.kbPlacement)
		rec, err := readKBPlacement(s.currentSuper().db)
		if err != nil || rec.Epoch != 2 || rec.Machine != machine.ID || rec.Stage != kbPlacementReady {
			t.Fatalf("lost remote owner: %+v, %v", rec, err)
		}
		if _, err = os.Stat(s.kbPlacement.local.livePath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected local runtime: %v", err)
		}
		assertKBMoveArchivedSearch(t, mux)
	}
	// Promote a blank standby whose controller was created before the DB swap.
	kbHAInstall(t, warm.s, kbHASnapshot(t, primary.s))
	check(warm.s, routes)
	// Install the reverse snapshot over the original primary's local state.
	kbHAInstall(t, primary.s, kbHASnapshot(t, warm.s))
	check(primary.s, mux)
	// The restarted primary must use the same durable placement as both hubs.
	restarted, err := newKBPlacement(primary.s, primary.dir)
	if err != nil {
		t.Fatal(err)
	}
	primary.s.kbPlacement, primary.s.kbResourceHop = restarted, restarted.serveResource
	check(primary.s, mux)
	got, err := node.inspect(t.Context(), 2)
	if err != nil || got.Objects == 0 || got.Receipts != 1 {
		t.Fatalf("unexpected target: %+v, %v", got, err)
	}
}

func TestKBHAConflictingSnapshotKeepsOldDB(t *testing.T) {
	sp, p, _, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	sp.s.ha = newHAManager(sp.s, sp.db, sp.dir, HAOptions{})
	if err := p.save(kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady}); err != nil {
		t.Fatal(err)
	}
	incoming, _ := newKBTestEnv(t)
	for _, rec := range []kbPlacementRecord{
		{Epoch: 1, Stage: kbPlacementInit},
		{Epoch: 1, Stage: kbPlacementReady},
		{Epoch: 2, Stage: kbPlacementReady, Machine: "other-node"},
		{Epoch: 3, Stage: kbPlacementCopy, Machine: machine.ID},
	} {
		if err := kbPutKV(incoming.db, kbPlacementKey, rec); err != nil {
			t.Fatal(err)
		}
		if err := sp.s.reloadFromHASnapshot(kbHASnapshot(t, incoming.s)); err == nil {
			t.Fatalf("accepted %+v", rec)
		}
		current, err := readKBPlacement(sp.db)
		if err != nil || current.Machine != machine.ID || current.Epoch != 2 || sp.s.currentSuper() != sp {
			t.Fatalf("damaged old DB: %+v, %v", current, err)
		}
	}
}

func TestKBHAStaleInitNeverWrites(t *testing.T) {
	sp, p, _, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	if err := kbPutKV(sp.db, kbPlacementKey, kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady}); err != nil {
		t.Fatal(err)
	}
	if err := p.step(t.Context()); err == nil {
		t.Fatal("stale controller initialized local database")
	}
	if _, err := os.Stat(p.local.livePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected local runtime: %v", err)
	}
	rec, err := readKBPlacement(sp.db)
	if err != nil || rec.Epoch != 2 || rec.Machine != machine.ID {
		t.Fatalf("overwritten: %+v, %v", rec, err)
	}
}

func TestKBHAOwnerWarning(t *testing.T) {
	sp, p, _, machine, _ := kbTestPlacement(t)
	m := newHAManager(sp.s, sp.db, sp.dir, HAOptions{Standby: true})
	sp.s.ha = m
	m.standbySnapSHA = "snapshot"
	m.kbSnapshotOwner = &kbHAOwner{Epoch: 2, Machine: machine.ID}
	if w := p.haWarning(); !strings.Contains(w, machine.ID) {
		t.Fatalf("standby warning = %q", w)
	}
	m.role = "primary"
	m.kbPeerOwner, m.kbPeerID, m.cfg.ActiveWarmID = m.kbSnapshotOwner, "peer", "peer"
	if w := p.haWarning(); !strings.Contains(w, machine.ID) {
		t.Fatalf("primary warning = %q", w)
	}
	m.kbPeerOwner = &kbHAOwner{Epoch: 1}
	if w := p.haWarning(); w != "" {
		t.Fatalf("spurious warning: %q", w)
	}
}

func TestKBHAInitiallyEmptyRemoteIsNotActivated(t *testing.T) {
	sp, p, node, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	if err := createKBStageDB(t.Context(), node.livePath(), ""); err != nil {
		t.Fatal(err)
	}
	if err := writeKBOwnerRecord(node.livePath(), kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	p.record = kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady}
	p.verifyHAOwner = true
	if err := p.step(t.Context()); err == nil || !strings.Contains(err.Error(), "为空") {
		t.Fatalf("accepted empty remote: %v", err)
	}
	if _, ok := node.liveLease(); ok || p.view.Load().Owner.Issue != "ha_check_failed" {
		t.Fatal("issued lease or missed empty-owner warning")
	}
	if err := p.requestMove(t.Context(), ""); !errors.Is(err, errKBHAUnverified) {
		t.Fatalf("migration bypassed ownership check: %v", err)
	}
	if err := p.retryCurrent(t.Context()); !errors.Is(err, errKBHAUnverified) {
		t.Fatalf("retry bypassed ownership check: %v", err)
	}
	sp.s.herdr.detach(machine.ID, machine)
	if err := p.step(t.Context()); err == nil || !p.verifyHAOwner {
		t.Fatalf("disconnected node cleared the check: %v", err)
	}
}

func TestKBHAStandbyRestoresSnapshotOwner(t *testing.T) {
	sp, p, _, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	m := newHAManager(sp.s, sp.db, sp.dir, HAOptions{Standby: true})
	sp.s.ha = m
	dir, err := ensureNoSymlinkSubdir(sp.dir, haStandbySubdir)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := newKBTestEnv(t)
	old := kbPlacementRecord{Epoch: 1, Stage: kbPlacementReady}
	pending := kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady, Recovery: &kbRecoveryState{Before: &old, ID: "adoption"}}
	commit := func(seq uint64, r kbPlacementRecord) error {
		t.Helper()
		if err := kbPutKV(source.db, kbPlacementKey, r); err != nil {
			t.Fatal(err)
		}
		return m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, source.s, dir, 1, seq), 1, seq, "verified", 1)
	}
	if err := commit(1, pending); err != nil {
		t.Fatal(err)
	}
	m.kbSnapshotOwner = nil
	if err := m.restoreKBSnapshotOwner(); err != nil {
		t.Fatal(err)
	}
	if got := m.Status().KBSnapshotOwner; got == nil || *got != pending.haOwner() || p.haWarning() == "" {
		t.Fatalf("missing restored owner: %+v", got)
	}
	if err := commit(2, old); err == nil {
		t.Fatal("accepted unaudited downgrade")
	}
	if _, err := source.db.Exec("INSERT INTO kv(k,v) VALUES(?,?)", kbRecoveryAuditKey, "revision"); err != nil {
		t.Fatal(err)
	}
	if err := kbPutKV(source.db, "kb_recovery_audit_revision", map[string]any{"id": "revision", "action": "rollback", "from": pending, "to": old}); err != nil {
		t.Fatal(err)
	}
	if err := commit(3, old); err != nil {
		t.Fatal(err)
	}
	if got := m.Status().KBSnapshotOwner; got == nil || *got != old.haOwner() {
		t.Fatalf("missing rollback: %+v", got)
	}
}

func TestKBHAEmptyInitialLocalOwnerCanRestart(t *testing.T) {
	sp, p, _, _, _ := kbTestPlacement(t)
	sp.kb.stop()
	stepKBPlacement(t, p)
	p.verifyHAOwner = true
	stepKBPlacement(t, p)
	if p.verifyHAOwner || p.view.Load().Status != kbStatusOn {
		t.Fatal("a verified initial library must be able to receive its first event")
	}
}

func TestKBHARejectsMissingOwnerOnFirstSync(t *testing.T) {
	sp, _, _, _, _ := kbTestPlacement(t)
	sp.kb.stop()
	m := newHAManager(sp.s, sp.db, sp.dir, HAOptions{Standby: true})
	sp.s.ha = m
	dir, err := ensureNoSymlinkSubdir(sp.dir, haStandbySubdir)
	if err != nil {
		t.Fatal(err)
	}
	incoming, _ := newKBTestEnv(t)
	if err = m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, incoming.s, dir, 1, 1), 1, 1, "verified", 1); err != nil || m.kbSnapshotOwner != nil {
		t.Fatalf("disabled first snapshot: %v", err)
	}
	if err = m.restoreKBSnapshotOwner(); err != nil || m.kbSnapshotOwner != nil {
		t.Fatalf("restored invented owner: %v", err)
	}
	if err = kbPutKV(incoming.db, kbSettingsKey, kbSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err = m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, incoming.s, dir, 1, 2), 1, 2, "verified2", 1); err == nil || m.kbSnapshotOwner != nil {
		t.Fatal("accepted a snapshot without placement")
	}
}
