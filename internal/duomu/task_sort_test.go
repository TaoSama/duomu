package duomu

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestTaskStartPersistsCreatedAt(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	created := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)

	started := changeTask(t, sp, created, TaskUpdate{Action: "start"})
	if !started.CreatedAt.Equal(created) {
		t.Fatalf("started.CreatedAt = %v, want %v", started.CreatedAt, created)
	}
	progressed := changeTask(t, sp, created.Add(20*time.Minute), TaskUpdate{
		Action: "progress", Detail: "step 1", Version: started.Version,
	})
	if !progressed.CreatedAt.Equal(created) {
		t.Fatalf("progress mutated CreatedAt: got %v, want %v", progressed.CreatedAt, created)
	}
	restored := restoreTasks(t, sp.db).TaskFollowups[followupTestPath]
	if !restored.CreatedAt.Equal(created) {
		t.Fatalf("restored CreatedAt = %v, want %v", restored.CreatedAt, created)
	}
}

func TestTaskProjectsStayStableOnTimeoutAndPreferBoundWorker(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	primary := taskProject{ID: "p-main", Name: "alpha"}
	mentioned := taskProject{ID: "p-other", Name: "beta"}

	sp.st.Workers["bound-w"] = &Worker{
		Name: "bound-w", Machine: "node", Kind: "codex", Cwd: "/home/demo/alpha",
		CreatedAt: now, Project: &primary,
	}
	sp.st.Workers["casual-w"] = &Worker{
		Name: "casual-w", Machine: "node", Kind: "codex", Cwd: "/home/demo/beta",
		CreatedAt: now, Project: &mentioned,
	}
	writeTaskProjectFixture(t, sp, followupTestPath, "# Task\n- bound-w compared notes with casual-w\n")
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "bound-w"})

	// Attach a node that always fails/times out on project lookup.
	attachTaskProjectNode(t, sp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	// Even if bound-w's cached Project is cleared and RPC fails, persisted Projects stay intact.
	sp.mu.Lock()
	sp.st.Workers["bound-w"].Project = nil
	sp.st.Workers["bound-w"].Session = "sess-1"
	sp.st.Workers["bound-w"].FirstSession = "sess-1"
	sp.mu.Unlock()

	res := call("GET", "/api/super/memory?area=tasks", nil)
	var panel struct{ Files []memFile }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &panel) != nil || len(panel.Files) != 1 {
		t.Fatalf("panel response: %d %s", res.Code, res.Body)
	}
	if !reflect.DeepEqual(panel.Files[0].Projects, []taskProject{primary}) {
		t.Fatalf("projects drifted on RPC error or casual mention: got %+v, want %+v", panel.Files[0].Projects, []taskProject{primary})
	}
	if got := restoreTasks(t, sp.db).TaskFollowups[followupTestPath].Projects; !reflect.DeepEqual(got, []taskProject{primary}) {
		t.Fatalf("persisted projects cleared: %+v", got)
	}

	// Even when the bound worker is gone, persisted projects stay locked and do not absorb casual-w.
	sp.mu.Lock()
	delete(sp.st.Workers, "bound-w")
	sp.mu.Unlock()
	res = call("GET", "/api/super/memory?area=tasks", nil)
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &panel) != nil || len(panel.Files) != 1 {
		t.Fatalf("panel response after worker removal: %d %s", res.Code, res.Body)
	}
	if !reflect.DeepEqual(panel.Files[0].Projects, []taskProject{primary}) {
		t.Fatalf("projects drifted after bound worker disappeared: %+v", panel.Files[0].Projects)
	}
}

func TestTaskProjectsFallbackToMentionedWorkersWhenUnbound(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	proj := taskProject{ID: "p-fallback", Name: "gamma"}
	sp.st.Workers["helper-w"] = &Worker{Name: "helper-w", CreatedAt: now, Project: &proj}
	writeTaskProjectFixture(t, sp, followupTestPath, "# Unbound task\n- helper-w\n")

	res := call("GET", "/api/super/memory?area=tasks", nil)
	var panel struct{ Files []memFile }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &panel) != nil || len(panel.Files) != 1 {
		t.Fatalf("panel response: %d %s", res.Code, res.Body)
	}
	if !reflect.DeepEqual(panel.Files[0].Projects, []taskProject{proj}) {
		t.Fatalf("unbound fallback projects = %+v, want %+v", panel.Files[0].Projects, []taskProject{proj})
	}
}

func TestCompletedTasksIncludeJustClosedBeforeArchiveAndOrderDeterministically(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	tz := time.FixedZone("UTC+8", 8*3600)
	from := time.Date(2026, 12, 8, 0, 0, 0, 0, tz)
	to := from.AddDate(0, 0, 1)
	proj := taskProject{ID: "p-web", Name: "web"}

	sp.st.Workers["w-done"] = &Worker{Name: "w-done", CreatedAt: from, Project: &proj}

	// Task 1: closed and not yet moved to tasks/done/ (open file still exists).
	p1 := "tasks/just-closed.md"
	writeTaskProjectFixture(t, sp, p1, "# Just closed task\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: p1, Action: "start", Worker: "w-done"})
	sp.st.Workers["w-done"].Ended = true
	changeTask(t, sp, from.Add(3*time.Hour), TaskUpdate{Path: p1, Action: "close", Detail: "shipped", Outcome: taskOutcomeDone})

	// Tasks 2 & 3: archived with identical ClosedAt to verify deterministic path ascending tie-breaker.
	tieAt := from.Add(2 * time.Hour)
	for _, name := range []string{"tie-b", "tie-a"} {
		path := "tasks/" + name + ".md"
		changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: path, Action: "start"})
		changeTask(t, sp, tieAt, TaskUpdate{Path: path, Action: "close", Detail: "done", Outcome: taskOutcomeDone})
		writeTaskProjectFixture(t, sp, taskArchivePath(path), "# "+name+"\n")
	}

	// Open task panel must already exclude p1, while completed endpoint includes p1 immediately.
	openFiles, _ := sp.taskPanel()
	if len(openFiles) != 0 {
		t.Fatalf("just-closed task stayed in open panel: %+v", openFiles)
	}
	params := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	res := call("GET", "/api/super/tasks/completed?"+params.Encode(), nil)
	var got struct{ Tasks []completedTask }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &got) != nil {
		t.Fatalf("completed response: %d %s", res.Code, res.Body)
	}
	wantPaths := []string{"tasks/just-closed.md", "tasks/done/tie-a.md", "tasks/done/tie-b.md"}
	if len(got.Tasks) != len(wantPaths) {
		t.Fatalf("completed count = %d, want %d: %+v", len(got.Tasks), len(wantPaths), got.Tasks)
	}
	for i, want := range wantPaths {
		if got.Tasks[i].Path != want {
			t.Fatalf("tasks[%d].Path = %q, want %q (all=%+v)", i, got.Tasks[i].Path, want, got.Tasks)
		}
	}
	if got.Tasks[0].Title != "Just closed task" || !reflect.DeepEqual(got.Tasks[0].Projects, []taskProject{proj}) {
		t.Fatalf("just-closed task metadata = %+v", got.Tasks[0])
	}

	// Delivery key must stay resolvable for the just-closed task before archive move.
	sp.mu.Lock()
	key := sp.taskDeliveryKeyLocked(p1)
	sp.mu.Unlock()
	if key != p1 {
		t.Fatalf("taskDeliveryKeyLocked(%q) = %q, want %q", p1, key, p1)
	}

	// Once moved to done/, completedTasks switches cleanly to the archive path.
	archiveDisk := filepath.Join(sp.memDir(), taskArchivePath(p1))
	if err := os.MkdirAll(filepath.Dir(archiveDisk), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(sp.memDir(), p1), archiveDisk); err != nil {
		t.Fatal(err)
	}
	after := sp.completedTasks(from, to)
	if len(after) != 3 || after[0].Path != "tasks/done/just-closed.md" {
		t.Fatalf("after archive move: %+v", after)
	}
}

func TestCompletedTasksExcludeTaskMovedBackFromArchive(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	tz := time.FixedZone("UTC+8", 8*3600)
	from := time.Date(2026, 12, 8, 0, 0, 0, 0, tz)
	to := from.AddDate(0, 0, 1)

	path := "tasks/reopened.md"
	openDisk := writeTaskProjectFixture(t, sp, path, "# Reopened task\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: path, Action: "start"})
	changeTask(t, sp, from.Add(2*time.Hour), TaskUpdate{Path: path, Action: "close", Detail: "done", Outcome: taskOutcomeDone})

	// Before archive move: immediately listed as pending-archive completion.
	beforeArchive := sp.completedTasks(from, to)
	if len(beforeArchive) != 1 || beforeArchive[0].Path != path {
		t.Fatalf("before archive = %+v, want [%s]", beforeArchive, path)
	}

	// Move to done/: transitions to archived state and persists ArchivedAt.
	archiveDisk := filepath.Join(sp.memDir(), taskArchivePath(path))
	if err := os.MkdirAll(filepath.Dir(archiveDisk), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(openDisk, archiveDisk); err != nil {
		t.Fatal(err)
	}
	archived := sp.completedTasks(from, to)
	if len(archived) != 1 || archived[0].Path != taskArchivePath(path) {
		t.Fatalf("archived = %+v, want [%s]", archived, taskArchivePath(path))
	}
	if persisted := restoreTasks(t, sp.db).TaskFollowups[path]; persisted == nil || persisted.ArchivedAt.IsZero() {
		t.Fatalf("ArchivedAt not persisted: %+v", persisted)
	}

	// Moving the archived file back into tasks/ must NOT resurrect it in completedTasks or delivery.
	if err := os.Rename(archiveDisk, openDisk); err != nil {
		t.Fatal(err)
	}
	if got := sp.completedTasks(from, to); len(got) != 0 {
		t.Fatalf("moved back from archive still listed as completed: %+v", got)
	}
	sp.mu.Lock()
	key := sp.taskDeliveryKeyLocked(path)
	sp.mu.Unlock()
	if key != "" {
		t.Fatalf("moved back from archive still resolved delivery key %q", key)
	}

	// Reload from SQLite and verify the exclusion persists across restart.
	reloaded := restoreTasks(t, sp.db)
	sp.mu.Lock()
	sp.st.TaskFollowups = reloaded.TaskFollowups
	sp.mu.Unlock()
	if got := sp.completedTasks(from, to); len(got) != 0 {
		t.Fatalf("after reload moved-back task listed as completed: %+v", got)
	}
}

func TestArchivedStatePersistedWithoutCompletedEndpointAndRecoversOnDBFailure(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	tz := time.FixedZone("UTC+8", 8*3600)
	from := time.Date(2026, 12, 8, 0, 0, 0, 0, tz)
	to := from.AddDate(0, 0, 1)

	moveToDone := func(path, openDisk string) string {
		t.Helper()
		archiveDisk := filepath.Join(sp.memDir(), taskArchivePath(path))
		if err := os.MkdirAll(filepath.Dir(archiveDisk), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(openDisk, archiveDisk); err != nil {
			t.Fatal(err)
		}
		return archiveDisk
	}

	// Path 1: Close -> move to tasks/done/ -> access archived delivery ONLY (never call completedTasks) -> move back.
	pDelivery := "tasks/delivery-only.md"
	openDelivery := writeTaskProjectFixture(t, sp, pDelivery, "# Delivery only\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: pDelivery, Action: "start"})
	changeTask(t, sp, from.Add(2*time.Hour), TaskUpdate{Path: pDelivery, Action: "close", Detail: "done", Outcome: taskOutcomeDone})
	archiveDelivery := moveToDone(pDelivery, openDelivery)

	if _, _, _, err := sp.taskDeliverySnapshot(taskArchivePath(pDelivery)); err != nil {
		t.Fatalf("archived delivery snapshot failed: %v", err)
	}
	if persisted := restoreTasks(t, sp.db).TaskFollowups[pDelivery]; persisted == nil || persisted.ArchivedAt.IsZero() {
		t.Fatalf("ArchivedAt not persisted by archived delivery lookup: %+v", persisted)
	}
	if err := os.Rename(archiveDelivery, openDelivery); err != nil {
		t.Fatal(err)
	}
	if got := sp.completedTasks(from, to); len(got) != 0 {
		t.Fatalf("moved-back task after delivery-only lookup listed as completed: %+v", got)
	}
	sp.mu.Lock()
	if key := sp.taskDeliveryKeyLocked(pDelivery); key != "" {
		sp.mu.Unlock()
		t.Fatalf("moved-back task still resolved open delivery key %q", key)
	}
	sp.mu.Unlock()

	// Path 2: Tick and tasksDigest persist ArchivedAt without calling completedTasks.
	pTick := "tasks/tick-archived.md"
	openTick := writeTaskProjectFixture(t, sp, pTick, "# Tick archived\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: pTick, Action: "start"})
	changeTask(t, sp, from.Add(3*time.Hour), TaskUpdate{Path: pTick, Action: "close", Detail: "done", Outcome: taskOutcomeDone})
	archiveTick := moveToDone(pTick, openTick)

	sp.mu.Lock()
	sp.tickTaskFollowupsLocked(from.Add(4*time.Hour), nil)
	sp.mu.Unlock()
	if err := os.Rename(archiveTick, openTick); err != nil {
		t.Fatal(err)
	}

	pDigest := "tasks/digest-archived.md"
	openDigest := writeTaskProjectFixture(t, sp, pDigest, "# Digest archived\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: pDigest, Action: "start"})
	changeTask(t, sp, from.Add(3*time.Hour+time.Minute), TaskUpdate{Path: pDigest, Action: "close", Detail: "done", Outcome: taskOutcomeDone})
	archiveDigest := moveToDone(pDigest, openDigest)

	srv := withTestSuper(&Server{}, sp)
	_ = srv.tasksDigest()
	if err := os.Rename(archiveDigest, openDigest); err != nil {
		t.Fatal(err)
	}
	if got := sp.completedTasks(from, to); len(got) != 0 {
		t.Fatalf("tick/digest archived tasks resurrected after move back: %+v", got)
	}

	// Path 3: Failure recovery between file move and DB write leaves memory unsynced until DB recovers.
	pRecover := "tasks/recover-archived.md"
	openRecover := writeTaskProjectFixture(t, sp, pRecover, "# Recover archived\n")
	changeTask(t, sp, from.Add(time.Hour), TaskUpdate{Path: pRecover, Action: "start"})
	changeTask(t, sp, from.Add(4*time.Hour), TaskUpdate{Path: pRecover, Action: "close", Detail: "done", Outcome: taskOutcomeDone})
	archiveRecover := moveToDone(pRecover, openRecover)

	badDB, err := openDB(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	badDB.Close()
	sp.mu.Lock()
	origDB := sp.db
	sp.db = badDB
	writeErr := sp.markTasksArchivedLocked([]string{pRecover}, from.Add(5*time.Hour))
	memAfterFail := sp.st.TaskFollowups[pRecover].ArchivedAt
	sp.db = origDB
	sp.syncArchivedTasksLocked(from.Add(5*time.Hour + time.Minute))
	memAfterRecover := sp.st.TaskFollowups[pRecover].ArchivedAt
	sp.mu.Unlock()

	if writeErr == nil || !memAfterFail.IsZero() {
		t.Fatalf("DB failure should error without setting memory ArchivedAt: err=%v at=%v", writeErr, memAfterFail)
	}
	if memAfterRecover.IsZero() {
		t.Fatalf("syncArchivedTasksLocked failed to recover ArchivedAt after DB restored")
	}
	if persisted := restoreTasks(t, sp.db).TaskFollowups[pRecover]; persisted == nil || persisted.ArchivedAt.IsZero() {
		t.Fatalf("recovered ArchivedAt not persisted to SQLite: %+v", persisted)
	}
	if err := os.Rename(archiveRecover, openRecover); err != nil {
		t.Fatal(err)
	}
	if got := sp.completedTasks(from, to); len(got) != 0 {
		t.Fatalf("recovered archived task resurrected after move back: %+v", got)
	}
}
