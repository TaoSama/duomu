package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKBHADemotedPrimaryRejectsStaleFirstSync(t *testing.T) {
	sp, p, _, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	current := kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady}
	if err := p.save(current); err != nil {
		t.Fatal(err)
	}
	p.publish(kbStatusStarting, kbOwnerView{})
	m := newHAManager(sp.s, sp.db, sp.dir, HAOptions{})
	sp.s.ha = m
	lease, err := m.DemoteLocal(0, "failback", "new-primary")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ensureNoSymlinkSubdir(sp.dir, haStandbySubdir)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := newKBTestEnv(t)
	commit := func(rec kbPlacementRecord) error {
		t.Helper()
		if err := kbPutKV(source.db, kbPlacementKey, rec); err != nil {
			t.Fatal(err)
		}
		return m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, source.s, dir, lease.Epoch, 1), lease.Epoch, 1, "verified", 1)
	}
	for _, bad := range []kbPlacementRecord{{Epoch: 1, Stage: kbPlacementReady}, {Machine: "other", Epoch: 2, Stage: kbPlacementReady}} {
		if err := commit(bad); err == nil || !strings.Contains(err.Error(), "归属冲突") {
			t.Fatalf("stale first sync: err=%v, owner=%v", err, m.Status().KBSnapshotOwner)
		}
		if _, err := os.Stat(filepath.Join(dir, "herd.db.snap")); !os.IsNotExist(err) || m.Status().KBSnapshotOwner != nil || m.standbySyncSeq != 0 {
			t.Fatalf("rejected snapshot published: %v", err)
		}
	}
	if err := commit(current); err != nil {
		t.Fatal(err)
	}
}

func TestKBHASnapshotOwnerSurvivesInvalidationAndRestart(t *testing.T) {
	sp, _, _, machine, _ := kbTestPlacement(t)
	sp.kb.stop()
	m := newHAManager(sp.s, sp.db, sp.dir, HAOptions{Standby: true})
	sp.s.ha = m
	dir, err := ensureNoSymlinkSubdir(sp.dir, haStandbySubdir)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := newKBTestEnv(t)
	remote := kbPlacementRecord{Machine: machine.ID, Epoch: 2, Stage: kbPlacementReady}
	if err := kbPutKV(source.db, kbPlacementKey, remote); err != nil {
		t.Fatal(err)
	}
	if err := m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, source.s, dir, 1, 1), 1, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	if err := kbPutKV(source.db, kbPlacementKey, kbPlacementRecord{Epoch: 1, Stage: kbPlacementReady}); err != nil {
		t.Fatal(err)
	}
	// A stale snapshot left by a previous version must not be renewable via 304.
	if err := os.Rename(kbHASnapshot(t, source.s), m.standbySnapPath); err != nil {
		t.Fatal(err)
	}
	if err := m.restoreKBSnapshotOwner(); err == nil || m.standbySnapSHA != "" || !m.standbySyncAt.IsZero() {
		t.Fatalf("restored stale snapshot: %v", err)
	}
	if err := m.saveLocalStateLocked(); err != nil {
		t.Fatal(err)
	}
	m = newHAManager(sp.s, sp.db, sp.dir, HAOptions{Standby: true})
	sp.s.ha = m
	if err := m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, source.s, dir, 1, 2), 1, 2, "stale", 1); err == nil {
		t.Fatal("lost owner with digest")
	}
	if err := kbPutKV(source.db, kbPlacementKey, remote); err != nil {
		t.Fatal(err)
	}
	if err := m.commitStagedSyncSnapshot(t.Context(), "", dir, kbHAVersionedSnapshot(t, source.s, dir, 1, 2), 1, 2, "fresh", 1); err != nil {
		t.Fatal(err)
	}
}

func TestKBHARollbackAcrossMissedSnapshots(t *testing.T) {
	p, _, _, in := kbAdoptFixture(t, false)
	var first kbPlacementRecord
	for i := range 2 {
		if _, err := p.recoverOwnership(t.Context(), kbPreviewAdoption(t, p, in)); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = p.record
		}
		id, err := kbKVString(p.host.currentSuper().db, kbRecoveryAuditKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "rollback", Revision: id}); err != nil {
			t.Fatal(err)
		}
	}
	db := p.host.currentSuper().db
	if !kbHARollbackMatches(first, p.record, db) {
		t.Fatal("missed intermediate adoption/rollback blocked audited return")
	}
	if _, err := db.Exec("UPDATE kv SET v=json_set(v,'$.previous',json_extract(v,'$.id')) WHERE k='kb_recovery_audit_'||(SELECT v FROM kv WHERE k=?)", kbRecoveryAuditKey); err != nil {
		t.Fatal(err)
	}
	if kbHARollbackMatches(first, p.record, db) {
		t.Fatal("accepted broken audit chain")
	}
}
