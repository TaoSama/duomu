package duomu

import "testing"

func TestHASuperReloadOutboxAndShutdown(t *testing.T) {
	h := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true})
	s := h.srv
	old := &Super{s: s, dir: h.dir, db: h.ha.db}
	if err := old.acquireHubLiveLock(); err != nil {
		t.Fatal(err)
	}
	defer old.releaseHubLiveLock()
	s.setSuper(old)
	status := s.isolatedWorkerLiveness
	path, _, sha, cleanup, err := h.ha.buildConsistentDBSnapshotFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if err := s.reloadFromHASnapshotWithSHA(path, sha); err != nil {
		t.Fatal(err)
	}
	active := s.sup
	defer active.releaseHubLiveLock()
	active.stopSearchBackfill()
	<-active.searchBackfillDone
	if active == old || old.hubLiveLock != nil || !active.hubLiveLockReady.Load() {
		t.Fatal("live lock did not transfer to the reloaded Super")
	}
	active.st.Workers["worker"] = &Worker{Name: "worker", InstanceID: "after", Ended: true, OutboxLockProtocol: true}
	active.dirty = true
	if got, _ := status("after"); got != isolatedWorkerEnded {
		t.Fatalf("outbox status after reload = %v", got)
	}
	s.ext = &extHost{store: &extStore{}}
	s.shutdownSuper(false)
	if active.hubLiveLockReady.Load() {
		t.Error("shutdown retained live lock")
	}
	state, err := loadState(active.db)
	if err != nil {
		t.Fatal(err)
	}
	if w := state.Workers["worker"]; w == nil || w.InstanceID != "after" {
		t.Fatalf("shutdown failed to persist active worker: %+v", w)
	}
}
