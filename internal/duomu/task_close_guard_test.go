package duomu

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTaskCloseWorkerGuard(t *testing.T) {
	for _, state := range []string{"stopped", "ended", "gone", "forced", "reused", "unassigned"} {
		t.Run(state, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			now := time.Now()
			worker := &Worker{Name: "builder", CreatedAt: now, Thread: mainThread, Status: "idle"}
			start := TaskUpdate{Action: "start"}
			if state != "unassigned" {
				sp.st.Workers[worker.Name] = worker
				start.Worker = worker.Name
			}
			task := changeTask(t, sp, now, start)
			close := TaskUpdate{Action: "close", Path: task.Path, Version: task.Version, Detail: "verified"}

			if state == "stopped" {
				r := call("POST", "/api/super/task", close)
				if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "collie stop builder") {
					t.Fatalf("active worker close: %d %s", r.Code, r.Body)
				}
				if saved := restoreTasks(t, db).TaskFollowups[task.Path]; !saved.ClosedAt.IsZero() || saved.Version != task.Version {
					t.Fatalf("rejected close changed the task: %+v", saved)
				}
				if r := call("POST", "/api/super/stop", map[string]string{"worker": worker.Name}); r.Code != http.StatusOK {
					t.Fatalf("stop: %d %s", r.Code, r.Body)
				}
			}
			switch state {
			case "ended":
				worker.Ended = true
			case "gone":
				worker.Status = "gone"
			case "forced":
				if r := call("POST", "/api/super/task", map[string]any{
					"action": "close", "path": task.Path, "detail": "verified", "force": true,
				}); r.Code != http.StatusOK {
					t.Fatalf("forced close: %d %s", r.Code, r.Body)
				}
				if worker.Ended {
					t.Fatal("force close stopped the worker")
				}
				return
			case "reused":
				sp.st.Workers[worker.Name] = &Worker{Name: worker.Name, CreatedAt: now.Add(time.Minute)}
			}
			if r := call("POST", "/api/super/task", close); r.Code != http.StatusOK {
				t.Fatalf("close: %d %s", r.Code, r.Body)
			}
		})
	}
}
