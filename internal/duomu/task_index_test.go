package duomu

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTaskIndexFollowsRegistry(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	sp.ensureMemory()
	dir := filepath.Join(sp.memDir(), "tasks")
	index := filepath.Join(dir, "index.md")
	must(t, os.WriteFile(filepath.Join(dir, "unregistered.md"), []byte("Legacy task"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "verify-release.md"), []byte(strings.Repeat("x", taskFileBudget+1)), 0o600))
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(index)
		must(t, err)
		return string(b)
	}
	now := time.Now()
	sp.st.Workers["worker"] = &Worker{Name: "worker", CreatedAt: now}
	changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "worker"})
	changeTask(t, sp, now, TaskUpdate{Action: "progress", Detail: "Verified tests\nNext is sign-off"})
	if body := read(); !strings.Contains(body, `"tasks/verify-release.md" · active · worker worker · next check `) ||
		!strings.Contains(body, "Verified tests Next is sign-off") || strings.Contains(body, "unregistered") {
		t.Fatal(body)
	}
	if got := sp.openTasks(); !slices.Equal(got, []string{"unregistered.md", "verify-release.md"}) {
		t.Fatalf("open tasks: %v", got)
	}
	for _, f := range sp.taskMemFiles() {
		if f.Name == taskIndexPath {
			t.Fatal("the index was listed as a task")
		}
	}
	if _, err := sp.updateTask(TaskUpdate{Action: "start", Path: taskIndexPath}); err == nil {
		t.Fatal("registered the generated index as a task")
	}
	if audit := sp.memoryBudgetAudit(); !strings.Contains(audit, ", task index ") ||
		!strings.Contains(audit, `oversized "tasks/verify-release.md" 1025/1024 bytes`) {
		t.Fatal(audit)
	}
	changeTask(t, sp, now, TaskUpdate{Action: "close", Detail: "verified", Force: true})
	files, readErrors, err := sp.memFiles()
	must(t, err)
	if len(readErrors) != 0 {
		t.Fatalf("unexpected memory read errors: %+v", readErrors)
	}
	for _, f := range files {
		if f.Name == taskIndexPath {
			t.Fatal("generated file listed in editable memory")
		}
	}
	if body := read(); !strings.Contains(body, "(no open tasks)") || strings.Contains(body, "verify-release") {
		t.Fatal(body)
	}
}

func TestTaskIndexPreservesExistingNote(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	const legacy = "# Existing task called index\n"
	writeFiles(t, sp.memDir(), map[string]string{taskIndexPath: legacy})
	sp.ensureMemory()
	changeTask(t, sp, time.Now(), TaskUpdate{Action: "start", Path: taskIndexPath})
	p := filepath.Join(sp.memDir(), taskIndexPath)
	body, err := os.ReadFile(p)
	must(t, err)
	if string(body) != legacy || !slices.Contains(sp.openTasks(), "index.md") {
		t.Fatalf("existing file changed: %q", body)
	}

	path := "memory/" + taskIndexPath
	generated := routerFile{Data: []byte(taskIndexHeader)}
	manual := routerFile{Data: []byte(legacy)}
	push, pull, _ := planRouterSync(map[string]routerFile{path: generated}, map[string]routerFile{path: manual}, nil)
	if len(push.Put) != 0 || string(pull.Put[path].Data) != legacy {
		t.Fatal("a remote legacy task should survive synchronization")
	}
	push, pull, _ = planRouterSync(map[string]routerFile{path: generated}, map[string]routerFile{path: {Data: []byte(taskIndexHeader + "stale")}}, nil)
	if len(pull.Put) != 0 || string(push.Put[path].Data) != taskIndexHeader {
		t.Fatal("the hub should supply the current generated index")
	}

	// A copy still at the known base should follow the hub's archive or deletion.
	before := hashOf(manual, true)
	push, pull, _ = planRouterSync(map[string]routerFile{path: generated}, map[string]routerFile{path: manual}, map[string]string{path: before})
	if len(pull.Put) != 0 || push.Put[path].Replace != before {
		t.Fatal("the tracked legacy copy may be replaced if it still matches the base")
	}
	node := t.TempDir()
	writeFiles(t, node, map[string]string{path: legacy + "new edit"})
	must(t, applyRouterChanges(node, push))
	got, err := os.ReadFile(filepath.Join(node, path))
	must(t, err)
	if string(got) != legacy+"new edit" {
		t.Fatal("sync replaced a concurrent legacy edit")
	}
	writeFiles(t, node, map[string]string{path: legacy})
	must(t, applyRouterChanges(node, push))
	got, err = os.ReadFile(filepath.Join(node, path))
	must(t, err)
	if !generatedTaskIndex(got) {
		t.Fatal("sync should replace the unchanged legacy copy after archive")
	}

	mixed := "memory/tasks/Index.md"
	push, pull, _ = planRouterSync(map[string]routerFile{path: generated}, map[string]routerFile{mixed: manual}, nil)
	if len(push.Put) != 0 || len(push.Del) != 0 || string(pull.Put[mixed].Data) != legacy {
		t.Fatal("sync could replace the legacy task on a case-insensitive computer")
	}
	push, pull, _, _, _ = planRouterSyncDetailed(map[string]routerFile{path: generated}, map[string]routerFile{mixed: manual}, map[string]string{mixed: before}, map[string]string{mixed: before}, nil, false)
	if len(push.Put) != 0 || len(pull.Put) != 0 || !slices.Equal(push.Del, []string{mixed}) {
		t.Fatal("the unchanged remote case variant should follow a hub archive")
	}

	push, _, _ = planRouterSync(map[string]routerFile{path: generated, mixed: manual}, nil, nil)
	if _, ok := push.Put[path]; ok || string(push.Put[mixed].Data) != legacy {
		t.Fatal("sync should not send conflicting spellings to a fresh node")
	}

	remote := map[string]routerFile{path: manual, mixed: manual}
	push, pull, next := planRouterSync(map[string]routerFile{path: generated}, remote, map[string]string{path: before})
	if _, overwrote := push.Put[path]; overwrote || len(pull.Put) != 1 || next[path] != before {
		t.Fatal("deferring the generated index should keep the last known canonical base")
	}
	push, pull, _ = planRouterSync(map[string]routerFile{path: generated, mixed: manual}, remote, next)
	if len(push.Put) != 0 || len(pull.Put) != 0 {
		t.Fatal("an unchanged remote legacy copy must stay archived while a case variant exists")
	}

	other, _, _ := newPendingTestEnv(t)
	writeFiles(t, other.memDir(), map[string]string{"tasks/Index.md": legacy})
	other.ensureMemory()
	entries, err := os.ReadDir(filepath.Join(other.memDir(), "tasks"))
	must(t, err)
	for _, entry := range entries {
		if entry.Name() == "index.md" {
			t.Fatal("generation should preserve the legacy case variant")
		}
	}
	got, err = os.ReadFile(filepath.Join(other.memDir(), "tasks", "Index.md"))
	must(t, err)
	if string(got) != legacy {
		t.Fatal("generation changed the legacy case variant")
	}
}

func TestTaskIndexPreservesRegisteredCaseVariant(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	const path = "tasks/Index.md"
	now := time.Now()
	changeTask(t, sp, now, TaskUpdate{Action: "start", Path: path})
	sp.ensureMemory()
	index := filepath.Join(sp.memDir(), taskIndexPath)
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatal("an existing open registry entry must reserve the case-insensitive path")
	}
	changeTask(t, sp, now, TaskUpdate{Action: "progress", Path: path, Detail: "checked"})
	changeTask(t, sp, now, TaskUpdate{Action: "close", Path: path, Detail: "verified"})
	body, err := os.ReadFile(index)
	must(t, err)
	if !generatedTaskIndex(body) {
		t.Fatal("the index should appear after closing the legacy task")
	}
}

func TestTaskIndexLegacyCollieHeaderUpgradesAndSyncs(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	legacyBody := legacyTaskIndexHeader + "\n- \"tasks/old.md\" · active\n"
	writeFiles(t, sp.memDir(), map[string]string{taskIndexPath: legacyBody})

	// Legacy Collie header must be recognized as an official generated index everywhere.
	if !generatedTaskIndex([]byte(legacyBody)) {
		t.Fatal("generatedTaskIndex rejected legacy Collie header")
	}
	if !isGeneratedTaskIndex(taskIndexPath, legacyBody) {
		t.Fatal("isGeneratedTaskIndex rejected legacy Collie header")
	}
	if !sp.hasGeneratedTaskIndex(taskIndexPath) {
		t.Fatal("hasGeneratedTaskIndex rejected legacy Collie header")
	}
	if got := sp.openTasks(); slices.Contains(got, "index.md") {
		t.Fatalf("legacy Collie index leaked into openTasks: %v", got)
	}
	for _, f := range sp.taskMemFiles() {
		if f.Name == taskIndexPath {
			t.Fatal("legacy Collie index leaked into taskMemFiles")
		}
	}
	files, _, err := sp.memFiles()
	must(t, err)
	for _, f := range files {
		if f.Name == taskIndexPath {
			t.Fatal("legacy Collie index leaked into memFiles")
		}
	}

	// Refreshing must automatically overwrite and upgrade the legacy Collie header to Duomu.
	sp.refreshTaskIndex()
	upgraded, err := os.ReadFile(filepath.Join(sp.memDir(), taskIndexPath))
	must(t, err)
	if !strings.HasPrefix(string(upgraded), taskIndexHeader) {
		t.Fatalf("expected upgraded Duomu header, got:\n%s", string(upgraded))
	}
	if !strings.Contains(string(upgraded), "(no open tasks)") {
		t.Fatalf("expected refreshed index content, got:\n%s", string(upgraded))
	}

	// Remote node still carrying legacy Collie header must be pushed the new Duomu header, not pulled back.
	path := routerTaskIndexPath
	localDuomu := routerFile{Data: []byte(taskIndexHeader + "\n(no open tasks)\n")}
	remoteCollie := routerFile{Data: []byte(legacyBody)}
	push, pull, _ := planRouterSync(map[string]routerFile{path: localDuomu}, map[string]routerFile{path: remoteCollie}, nil)
	if len(pull.Put) != 0 {
		t.Fatalf("planRouterSync pulled legacy Collie index back as manual task: %+v", pull.Put)
	}
	if got := string(push.Put[path].Data); got != string(localDuomu.Data) {
		t.Fatalf("planRouterSync did not push Duomu index over legacy Collie index: got %q", got)
	}

	// Genuine handwritten conflict file must still be preserved and never overwritten.
	manualBody := "# My handwritten index task\nKeep this untouched.\n"
	manualSp, _, _ := newPendingTestEnv(t)
	writeFiles(t, manualSp.memDir(), map[string]string{taskIndexPath: manualBody})
	manualSp.refreshTaskIndex()
	gotManual, err := os.ReadFile(filepath.Join(manualSp.memDir(), taskIndexPath))
	must(t, err)
	if string(gotManual) != manualBody {
		t.Fatalf("handwritten tasks/index.md was overwritten: %q", string(gotManual))
	}
	if !slices.Contains(manualSp.openTasks(), "index.md") {
		t.Fatalf("handwritten tasks/index.md missing from openTasks: %v", manualSp.openTasks())
	}
}
