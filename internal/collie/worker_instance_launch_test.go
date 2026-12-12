package collie

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func stubLocalWorkerAgents(t *testing.T) {
	t.Helper()
	// Spawn consults the process-wide one-minute local agent list before the
	// binary cache. Keep both deterministic and restore them after the test.
	localAgentList.Lock()
	oldAgents := append([]string(nil), localAgentList.list...)
	oldAgentsAt := localAgentList.at
	localAgentList.list = []string{"claude", "codex", "agy"}
	localAgentList.at = time.Now()
	localAgentList.Unlock()
	t.Cleanup(func() {
		localAgentList.Lock()
		localAgentList.list, localAgentList.at = oldAgents, oldAgentsAt
		localAgentList.Unlock()
	})
	for _, name := range []string{"claude", "codex", "agy"} {
		old, hadOld := binCache.Swap(name, "/usr/bin/true")
		t.Cleanup(func() {
			if hadOld {
				binCache.Store(name, old)
			} else {
				binCache.Delete(name)
			}
		})
	}
}

func TestWorkerLaunchEnvironmentCarriesInstance(t *testing.T) {
	stubLocalWorkerAgents(t)
	for _, kind := range []string{"claude", "codex", "antigravity"} {
		t.Run(kind, func(t *testing.T) {
			herdr := newFakeHerdr(t)
			sp := newRouterTestSuper(t, herdr)
			worker, started, err := sp.Spawn(SpawnSpec{Kind: kind, Cwd: t.TempDir(), Task: "check instance environment", Thread: "chat:worker"})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-started:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("worker launch did not finish")
			}
			if !validInstanceID(worker.InstanceID) {
				t.Fatalf("worker instance ID %q", worker.InstanceID)
			}
			herdr.mu.Lock()
			env := make(map[string]string, len(herdr.createEnv))
			for key, value := range herdr.createEnv {
				env[key] = value
			}
			herdr.mu.Unlock()
			if env[workerInstanceEnv] != worker.InstanceID || env["COLLIE_HOME"] == "" {
				t.Fatalf("launch environment: instance=%q COLLIE_HOME=%q, worker=%q", env[workerInstanceEnv], env["COLLIE_HOME"], worker.InstanceID)
			}
			var generation string
			if err := sp.db.QueryRow(`SELECT worker_generation FROM worker_instances WHERE instance_id=?`, worker.InstanceID).Scan(&generation); err != nil {
				t.Fatal(err)
			}
			if generation != workerGeneration(worker) {
				t.Fatalf("durable generation %q, want %q", generation, workerGeneration(worker))
			}
		})
	}
}

func TestSpawnResumeStartsNewReportInstance(t *testing.T) {
	stubLocalWorkerAgents(t)
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = "report-test-token"
	old := &Worker{Name: "worker-1", Kind: "codex", Cwd: sp.s.home, Thread: "chat:earlier",
		Status: "done", Ended: true, Session: "native-session", InstanceID: uuid.NewString(), CreatedAt: time.Now().Add(-reportReceiptRetention - time.Hour)}
	sp.st.Workers[old.Name] = old
	if err := sp.persistWorkerRegistrationLocked(old); err != nil {
		t.Fatal(err)
	}
	sp.threadLocked(old.Thread)
	committedID := newReportID(t)
	status, committed := postV2Report(sp, old.InstanceID, committedID, old.Name, "committed before resume")
	if status != http.StatusOK {
		t.Fatalf("committed report: %d %+v", status, committed)
	}
	pendingID := newReportID(t)

	resumed, started, err := sp.Spawn(SpawnSpec{Kind: old.Kind, Name: old.Name, Cwd: old.Cwd,
		Task: "continue in another thread", Thread: "chat:later", Resume: old.Session})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker resume did not finish")
	}
	status, stale := postV2Report(sp, old.InstanceID, pendingID, old.Name, "pending before resume")
	if status != http.StatusConflict || stale["code"] != "stale_instance" {
		t.Fatalf("pending old report was rerouted: %d %+v", status, stale)
	}
	var pendingRows int
	if err := sp.db.QueryRow(`SELECT count(*) FROM report_receipts WHERE principal=? AND request_id=?`, old.InstanceID, pendingID).Scan(&pendingRows); err != nil || pendingRows != 0 {
		t.Fatalf("stale pending report persisted: rows=%d, %v", pendingRows, err)
	}

	if resumed.InstanceID == old.InstanceID || !validInstanceID(resumed.InstanceID) {
		t.Fatalf("resume reused the old dispatch instance: old=%q new=%q", old.InstanceID, resumed.InstanceID)
	}
	if err := sp.pruneReportReceipts(time.Now()); err != nil {
		t.Fatal(err)
	}
	status, replay := postV2Report(sp, old.InstanceID, committedID, old.Name, "committed before resume")
	if status != http.StatusOK || replay["replayed"] != true || replay["entry_id"] != committed["entry_id"] {
		t.Fatalf("committed old receipt did not replay: %d %+v", status, replay)
	}

	status, current := postV2Report(sp, resumed.InstanceID, newReportID(t), resumed.Name, "new generation report")
	if status != http.StatusOK || current["replayed"] != false {
		t.Fatalf("new generation report: %d %+v", status, current)
	}
	for entryID, wantThread := range map[any]string{committed["entry_id"]: "chat:earlier", current["entry_id"]: "chat:later"} {
		var thread string
		if err := sp.db.QueryRow(`SELECT thread FROM entries WHERE id=?`, entryID).Scan(&thread); err != nil || thread != wantThread {
			t.Fatalf("entry %v thread=%q, want %q, err=%v", entryID, thread, wantThread, err)
		}
	}
}

func TestWorkerInstanceBindingCannotRegress(t *testing.T) {
	sp := newReportReceiptFixture(t)
	instance := uuid.NewString()
	old := &Worker{Name: "old-worker", Kind: "codex", InstanceID: instance, CreatedAt: time.Now().Add(-time.Hour)}
	current := &Worker{Name: "current-worker", Kind: "codex", InstanceID: instance, CreatedAt: time.Now()}
	if err := sp.persistWorkerRegistrationLocked(current); err != nil {
		t.Fatal(err)
	}
	if err := sp.persistWorkerRegistrationLocked(old); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := sp.db.QueryRow(`SELECT worker_name FROM worker_instances WHERE instance_id=?`, instance).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != current.Name {
		t.Fatalf("stale worker rebound instance to %q", name)
	}
}

func TestWorkerInstanceRetentionKeepsRegisteredWorker(t *testing.T) {
	sp := newReportReceiptFixture(t)
	worker := sp.st.Workers["worker-1"]
	worker.InstanceID = uuid.NewString()
	worker.CreatedAt = time.Now().Add(-reportReceiptRetention - time.Hour)
	if err := sp.persistWorkerRegistrationLocked(worker); err != nil {
		t.Fatal(err)
	}
	if err := sp.pruneReportReceipts(time.Now()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := sp.db.QueryRow(`SELECT count(*) FROM worker_instances WHERE instance_id=?`, worker.InstanceID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("registered worker binding pruned: count=%d, %v", count, err)
	}
	if _, err := sp.db.Exec(`DELETE FROM workers WHERE name=?`, worker.Name); err != nil {
		t.Fatal(err)
	}
	if err := sp.pruneReportReceipts(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT count(*) FROM worker_instances WHERE instance_id=?`, worker.InstanceID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unregistered worker binding retained: count=%d, %v", count, err)
	}
}
