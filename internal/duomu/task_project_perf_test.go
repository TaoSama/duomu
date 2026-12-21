package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"runtime"
	"strings"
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

func TestEnrichTaskPanelProjectsSlowReadDoesNotOverwriteCloseCache(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	startup := taskProject{ID: "root-repo", Name: "root-app"}
	oldProj := taskProject{ID: "old-repo", Name: "old-app"}
	newProj := taskProject{ID: "new-repo", Name: "new-app"}

	var calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})

	remote := http.NewServeMux()
	remote.HandleFunc("POST "+nodeTaskProjectsPath, func(w http.ResponseWriter, r *http.Request) {
		var req taskProjectsRequest
		if !decode(w, r, &req) {
			return
		}
		n := calls.Add(1)
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
			writeJSON(w, http.StatusOK, []taskProject{oldProj})
			return
		}
		writeJSON(w, http.StatusOK, []taskProject{oldProj, newProj})
	})
	attachTaskProjectNode(t, sp, remote)

	now := time.Now()
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/root-app",
		CreatedAt: now, Project: &startup,
		Session: "overlap-session", FirstSession: "overlap-session",
	}
	for _, p := range []string{"tasks/first.md", "tasks/second.md"} {
		writeTaskProjectFixture(t, sp, p, "# "+p+"\n- builder\n")
		changeTask(t, sp, now, TaskUpdate{Path: p, Action: "start", Worker: "builder"})
		sp.mu.Lock()
		sp.st.TaskFollowups[p].DeliveryCursor = &deliveryCursor{
			Session: "overlap-session", Generation: "g1", Offset: 64, Anchor: "a1",
		}
		sp.mu.Unlock()
	}

	verBefore := sp.s.tasksVersion.Load()

	// 1. Start a slow GET that sees only oldProj and blocks before returning.
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- call("GET", "/api/super/memory?area=tasks", nil)
	}()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first GET scan to start")
	}

	// 2. While GET #1 is blocked, close tasks/first.md: its bypass-cache scan returns
	//    [oldProj, newProj] first and updates the shared project cache.
	closeRes := call("POST", "/api/super/task", TaskUpdate{
		Path: "tasks/first.md", Action: "close", Detail: "done", Outcome: taskOutcomeDone, Force: true,
	})
	if closeRes.Code != http.StatusOK {
		t.Fatalf("close status=%d body=%s", closeRes.Code, closeRes.Body)
	}
	if got := sp.s.tasksVersion.Load(); got <= verBefore {
		t.Fatalf("close did not advance tasksVersion: before=%d after=%d", verBefore, got)
	}
	wantAll := mergeTaskProjects([]taskProject{startup, oldProj, newProj})
	if got := restoreTasks(t, sp.db).TaskFollowups["tasks/first.md"].Projects; !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("closed task projects=%+v, want %+v", got, wantAll)
	}

	// 3. Release slow GET #1 with stale [oldProj]. It must NOT overwrite the newer cache entry.
	close(releaseFirst)
	res1 := <-firstDone
	if res1.Code != http.StatusOK {
		t.Fatalf("GET #1 status=%d body=%s", res1.Code, res1.Body)
	}

	// 4. Subsequent GET #2 for remaining open tasks/second.md must still observe newProj from cache.
	res2 := call("GET", "/api/super/memory?area=tasks", nil)
	if res2.Code != http.StatusOK {
		t.Fatalf("GET #2 status=%d body=%s", res2.Code, res2.Body)
	}
	var panel struct {
		Files []memFile `json:"files"`
	}
	if err := json.Unmarshal(res2.Body.Bytes(), &panel); err != nil {
		t.Fatalf("GET #2 unmarshal: %v", err)
	}
	var second *memFile
	for i := range panel.Files {
		if panel.Files[i].Name == "tasks/second.md" {
			second = &panel.Files[i]
			break
		}
	}
	if second == nil {
		t.Fatalf("GET #2 missing tasks/second.md: %+v", panel.Files)
	}
	if !reflect.DeepEqual(second.Projects, wantAll) {
		t.Fatalf("GET #2 tasks/second.md projects=%+v, want %+v (stale GET #1 overwrote close cache)", second.Projects, wantAll)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("total remote scan calls=%d, want 2", got)
	}
}

func TestTaskProjectCacheSkipsCancelledContextResult(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	startup := taskProject{ID: "root-repo", Name: "root-app"}
	remoteProj := taskProject{ID: "remote-repo", Name: "remote-app"}

	ctx, cancel := context.WithCancel(context.Background())
	remote := http.NewServeMux()
	remote.HandleFunc("POST "+nodeTaskProjectsPath, func(w http.ResponseWriter, r *http.Request) {
		// Simulate a scan whose context cancels right before returning a partial/empty result.
		cancel()
		writeJSON(w, http.StatusOK, []taskProject{})
	})
	attachTaskProjectNode(t, sp, remote)

	now := time.Now()
	sp.st.Workers["builder"] = &Worker{
		Name: "builder", Machine: "node", Kind: "codex", Cwd: "/home/demo/root-app",
		CreatedAt: now, Project: &startup,
		Session: "cancel-session", FirstSession: "cancel-session",
	}
	writeTaskProjectFixture(t, sp, followupTestPath, "# Cancel\n- builder\n")
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "builder"})
	cursor := &deliveryCursor{Session: "cancel-session", Generation: "g1", Offset: 16, Anchor: "a1"}
	sp.mu.Lock()
	sp.st.TaskFollowups[followupTestPath].DeliveryCursor = cursor
	sp.mu.Unlock()

	files := []*memFile{{Name: followupTestPath, Text: "# Cancel\n- builder\n"}}
	snapshots := sp.taskProjectSnapshots(files)
	sp.s.collectTaskProjects(ctx, snapshots, false)

	key := taskProjectEditCacheKey("node", taskDeliveryRequest{
		Cwd: "/home/demo/root-app", Session: "cancel-session", Kind: "codex", Cursor: cursor,
	})
	if cached, ok := sp.s.taskProjectCache.get(key, time.Now()); ok {
		t.Fatalf("cancelled scan must not populate cache, got cached=%+v", cached)
	}
	// Also verify local taskProjectsOn rejects an already-cancelled context instead of returning err==nil.
	if got, err := sp.s.taskProjectsOn(ctx, "", taskProjectsRequest{Cwd: t.TempDir()}); err == nil {
		t.Fatalf("local taskProjectsOn with cancelled ctx returned err=nil, got=%+v", got)
	}
	_ = remoteProj
}

func TestTaskProjectCacheSkipsCancelWhileWaitingForCommitLock(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})

	attachTaskProjectNode(t, sp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		writeJSON(w, http.StatusOK, []taskProject{{ID: "cancelled-repo", Name: "cancelled-app"}})
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	file := &memFile{Name: "tasks/cancel-lock.md"}
	snapshots := []taskProjectSnapshot{{
		file: file,
		sources: []taskProjectSource{{
			worker: deliveryWorker{Machine: "node", Cwd: "/home/demo/cancel-lock"},
		}},
	}}
	go func() {
		defer close(done)
		sp.s.collectTaskProjects(ctx, snapshots, false)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for scan to start")
	}

	// Hold the cache mutex so the returning scan passes its pre-lock check and blocks on set().
	cache := &sp.s.taskProjectCache
	cache.mu.Lock()
	close(release)

	stack := make([]byte, 2<<20)
	deadline := time.Now().Add(2 * time.Second)
	waiting := false
	for time.Now().Before(deadline) {
		used := runtime.Stack(stack, true)
		for _, g := range strings.Split(string(stack[:used]), "\n\n") {
			if strings.Contains(g, "[sync.Mutex.Lock]") && strings.Contains(g, "taskProjectLookupCache).set(") {
				waiting = true
				break
			}
		}
		if waiting {
			break
		}
		time.Sleep(time.Millisecond)
	}

	// Cancel context BEFORE releasing the cache lock.
	cancel()
	cache.mu.Unlock()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled scan goroutine")
	}

	if !waiting {
		t.Fatal("could not confirm scan reached taskProjectLookupCache.set mutex before cancel")
	}
	if cached, ok := cache.get(taskProjectRootCacheKey("node", "/home/demo/cancel-lock"), time.Now()); ok {
		t.Fatalf("cancelled scan waiting on cache mutex must not populate cache, got %+v", cached)
	}
	if len(file.Projects) != 0 {
		t.Fatalf("cancelled scan must not apply projects to snapshot file, got %+v", file.Projects)
	}
}
