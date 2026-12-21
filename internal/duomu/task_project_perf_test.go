package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnrichTaskPanelProjectsNoVersionBumpAndDedupCache(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	var projectCalls atomic.Int32
	discovered := taskProject{ID: "edit-repo", Name: "edited-app"}
	startup := taskProject{ID: "root-repo", Name: "root-app"}

	remote := http.NewServeMux()
	remote.HandleFunc("POST "+nodeTaskProjectsPath, func(w http.ResponseWriter, r *http.Request) {
		var req taskProjectsRequest
		if !decode(w, r, &req) {
			return
		}
		projectCalls.Add(1)
		writeJSON(w, http.StatusOK, []taskProject{discovered})
	})
	attachTaskProjectNode(t, sp, remote)

	now := time.Now()
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/root-app",
		CreatedAt: now, Project: &startup,
		Session: "shared-session", FirstSession: "shared-session",
	}
	cursor := &deliveryCursor{Session: "shared-session", Generation: "g1", Offset: 128, Anchor: "a1"}
	for _, p := range []string{"tasks/first.md", "tasks/second.md"} {
		writeTaskProjectFixture(t, sp, p, "# "+p+"\n- builder\n")
		changeTask(t, sp, now, TaskUpdate{Path: p, Action: "start", Worker: "builder"})
		sp.mu.Lock()
		sp.st.TaskFollowups[p].DeliveryCursor = &deliveryCursor{
			Session: cursor.Session, Generation: cursor.Generation, Offset: cursor.Offset, Anchor: cursor.Anchor,
		}
		sp.mu.Unlock()
	}

	verBefore := sp.s.tasksVersion.Load()

	// Two consecutive GET /api/super/memory?area=tasks requests with 2 tasks sharing the same
	// worker/session/cursor:
	// 1. Must return the discovered project on both tasks and persist it.
	// 2. Must NOT bump tasksVersion on the read path (preventing a secondary SSE pull loop).
	// 3. Must deduplicate in-batch AND reuse the cached scan result across back-to-back GETs (1 call total).
	wantProjects := mergeTaskProjects([]taskProject{startup, discovered})
	for i := range 2 {
		res := call("GET", "/api/super/memory?area=tasks", nil)
		if res.Code != http.StatusOK {
			t.Fatalf("GET #%d status=%d body=%s", i+1, res.Code, res.Body)
		}
		var panel struct {
			Files []memFile `json:"files"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &panel); err != nil {
			t.Fatalf("GET #%d unmarshal: %v", i+1, err)
		}
		if len(panel.Files) != 2 {
			t.Fatalf("GET #%d files=%d, want 2", i+1, len(panel.Files))
		}
		for _, f := range panel.Files {
			if !reflect.DeepEqual(f.Projects, wantProjects) {
				t.Fatalf("GET #%d %s projects=%+v, want %+v", i+1, f.Name, f.Projects, wantProjects)
			}
		}
	}

	if got := sp.s.tasksVersion.Load(); got != verBefore {
		t.Fatalf("read path bumped tasksVersion: before=%d after=%d (triggers secondary SSE pull)", verBefore, got)
	}
	if got := projectCalls.Load(); got != 1 {
		t.Fatalf("node task-projects calls = %d, want 1 (in-batch dedup + short-lived cache)", got)
	}

	// Verify batch persistence actually committed both tasks to SQLite.
	restored := restoreTasks(t, sp.db)
	for _, p := range []string{"tasks/first.md", "tasks/second.md"} {
		if got := restored.TaskFollowups[p].Projects; !reflect.DeepEqual(got, wantProjects) {
			t.Fatalf("persisted %s projects=%+v, want %+v", p, got, wantProjects)
		}
	}
}

func TestEnrichTaskPanelProjectsConcurrentRaceAndCloseBypass(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	var phase atomic.Int32
	p1 := taskProject{ID: "p1", Name: "repo-one"}
	p2 := taskProject{ID: "p2", Name: "repo-two"}
	startup := taskProject{ID: "root", Name: "root"}

	remote := http.NewServeMux()
	remote.HandleFunc("POST "+nodeTaskProjectsPath, func(w http.ResponseWriter, r *http.Request) {
		var req taskProjectsRequest
		if !decode(w, r, &req) {
			return
		}
		if phase.Load() == 0 {
			writeJSON(w, http.StatusOK, []taskProject{p1})
			return
		}
		writeJSON(w, http.StatusOK, []taskProject{p1, p2})
	})
	attachTaskProjectNode(t, sp, remote)

	now := time.Now()
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/root",
		CreatedAt: now, Project: &startup,
		Session: "race-session", FirstSession: "race-session",
	}
	writeTaskProjectFixture(t, sp, followupTestPath, "# Race\n- builder\n")
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "builder"})
	sp.mu.Lock()
	sp.st.TaskFollowups[followupTestPath].DeliveryCursor = &deliveryCursor{Session: "race-session", Generation: "g1", Offset: 10, Anchor: "x"}
	sp.mu.Unlock()

	// Concurrent panel reads under -race must be race-free and never bump tasksVersion.
	verBefore := sp.s.tasksVersion.Load()
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			res := call("GET", "/api/super/memory?area=tasks", nil)
			if res.Code != http.StatusOK {
				t.Errorf("concurrent GET status=%d", res.Code)
			}
		})
	}
	wg.Wait()
	if got := sp.s.tasksVersion.Load(); got != verBefore {
		t.Fatalf("concurrent reads bumped tasksVersion: before=%d after=%d", verBefore, got)
	}

	// Closing the task must bypass the short-lived read cache and capture p2.
	phase.Store(1)
	sp.mu.Lock()
	sp.st.Workers["builder"].Ended = true
	sp.mu.Unlock()
	res := call("POST", "/api/super/task", TaskUpdate{
		Path: followupTestPath, Action: "close", Detail: "done", Outcome: taskOutcomeDone,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("close status=%d body=%s", res.Code, res.Body)
	}
	want := mergeTaskProjects([]taskProject{startup, p1, p2})
	if got := restoreTasks(t, sp.db).TaskFollowups[followupTestPath].Projects; !reflect.DeepEqual(got, want) {
		t.Fatalf("closed projects=%+v, want %+v", got, want)
	}
}

func TestCompletedTasksRespectContextCancellation(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	p := "tasks/cancel-me.md"
	writeTaskProjectFixture(t, sp, taskArchivePath(p), "# Cancelled\n")
	sp.mu.Lock()
	sp.st.TaskFollowups[p] = &TaskFollowup{
		Path:     p,
		Outcome:  taskOutcomeDone,
		ClosedAt: now,
	}
	sp.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q := url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339)},
		"to":   {now.Add(time.Hour).Format(time.RFC3339)},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/super/tasks/completed?"+q.Encode(), nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	sp.s.superCompletedTasks(rec, req)
	if rec.Body.Len() != 0 {
		t.Fatalf("cancelled /api/super/tasks/completed still wrote body: %s", rec.Body.String())
	}
}
