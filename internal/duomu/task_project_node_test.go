package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestTaskProjectsNodeRouteResolvesOnWorkerMachine(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	node := &Server{home: t.TempDir(), node: true}
	dir := filepath.Join(node.home, "sample")
	createProjectDir(t, dir)
	attachTaskProjectNode(t, sp, node.NodeRoutes())
	got := sp.s.workerTaskProject("node", "~/sample")
	want := resolveTaskProject(t.Context(), dir, node.home, "node", false)
	if got == nil || want == nil || *got != *want {
		t.Fatalf("remote project: got %+v, want %+v", got, want)
	}
}

func TestTaskProjectsWithOlderNodeNeverInvokeDelivery(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	legacy := http.NewServeMux()
	var deliveryCalls, projectCalls atomic.Int32
	legacy.HandleFunc("POST "+nodeTaskDeliveryPath, func(w http.ResponseWriter, r *http.Request) {
		deliveryCalls.Add(1)
		writeJSON(w, http.StatusOK, map[string]string{"status": "unknown"})
	})
	attachTaskProjectNode(t, sp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeTaskProjectsPath {
			projectCalls.Add(1)
		}
		legacy.ServeHTTP(w, r)
	}))

	now := time.Now()
	known := taskProject{ID: "prior", Name: "known"}
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/project", CreatedAt: now,
		Project: &known,
	}
	writeTaskProjectFixture(t, sp, followupTestPath, "# Task\n- builder\n")
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "builder"})
	sp.st.Workers["builder"].Session, sp.st.Workers["builder"].FirstSession = "test-session", "test-session"
	if got := sp.s.workerTaskProject("node", "/home/demo/project"); got != nil {
		t.Fatalf("old node returned a startup project: %+v", got)
	}

	for i := 0; i < 2; i++ {
		response := call("GET", "/api/super/memory?area=tasks", nil)
		var panel struct{ Files []memFile }
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &panel) != nil ||
			len(panel.Files) != 1 || !reflect.DeepEqual(panel.Files[0].Projects, []taskProject{known}) {
			t.Fatalf("panel after old node response: %d %s", response.Code, response.Body)
		}
	}
	sp.st.Workers["builder"].Ended = true
	response := call("POST", "/api/super/task", TaskUpdate{
		Path: followupTestPath, Action: "close", Detail: "verified", Outcome: taskOutcomeDone,
	})
	if response.Code != http.StatusOK || !reflect.DeepEqual(restoreTasks(t, sp.db).TaskFollowups[followupTestPath].Projects, []taskProject{known}) {
		t.Fatalf("close with older node: %d %s", response.Code, response.Body)
	}
	if deliveryCalls.Load() != 0 || projectCalls.Load() != 4 {
		t.Fatalf("node calls: delivery=%d projects=%d", deliveryCalls.Load(), projectCalls.Load())
	}
}

func TestTaskProjectCloseCollectsArchivedWorkerEvidence(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	found := taskProject{ID: "write", Name: "other-repo"}
	startup := taskProject{ID: "startup", Name: "primary-repo"}
	remote := http.NewServeMux()
	remote.HandleFunc("POST "+nodeTaskProjectsPath, func(w http.ResponseWriter, r *http.Request) {
		var req taskProjectsRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Session == "test-session" && req.Cursor != nil && req.Machine == "node" {
			writeJSON(w, http.StatusOK, []taskProject{found})
			return
		}
		t.Errorf("unexpected project request: %+v", req)
		w.WriteHeader(http.StatusBadRequest)
	})
	attachTaskProjectNode(t, sp, remote)

	now := time.Now()
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/project", CreatedAt: now,
		Project: &startup,
	}
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "builder"})
	sp.st.Workers["builder"].Session, sp.st.Workers["builder"].FirstSession = "test-session", "test-session"
	writeTaskProjectFixture(t, sp, taskArchivePath(followupTestPath), "# Already archived\n")
	sp.st.Workers["builder"].Ended = true
	response := call("POST", "/api/super/task", TaskUpdate{
		Path: followupTestPath, Action: "close", Detail: "verified", Outcome: taskOutcomeDone,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("close: %d %s", response.Code, response.Body)
	}
	tasks := sp.completedTasks(now.Add(-time.Hour), now.Add(time.Hour))
	if len(tasks) != 1 || !reflect.DeepEqual(tasks[0].Projects, mergeTaskProjects([]taskProject{found, startup})) {
		t.Fatalf("archive projects: %+v", tasks)
	}
}

func attachTaskProjectNode(t *testing.T, sp *Super, node http.Handler) {
	t.Helper()
	t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
	h := newHerdr(filepath.Join(t.TempDir(), "missing.sock"), "hub", sp.s.home)
	h.attach(&Machine{ID: "node", Online: true, client: &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			response := httptest.NewRecorder()
			node.ServeHTTP(response, req)
			return response.Result(), nil
		}),
	}})
	sp.s.herdr = h
}
