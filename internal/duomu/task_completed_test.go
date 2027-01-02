package duomu

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTaskProjectsAggregateWorkersAndSurviveArchive(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	panelProject := taskProject{ID: "panel", Name: "collie"}
	extensionProject := taskProject{ID: "ext", Name: "duomu-extensions", Context: "node"}
	sp.st.Workers["panel-worker"] = &Worker{Name: "panel-worker", CreatedAt: now, Project: &panelProject}
	sp.st.Workers["extension-worker"] = &Worker{Name: "extension-worker", CreatedAt: now, Project: &extensionProject}
	sp.st.Workers["panel-check"] = &Worker{Name: "panel-check", CreatedAt: now, Project: &panelProject}
	source := writeTaskProjectFixture(t, sp, followupTestPath, "# Deploy both projects\n- panel-worker, extension-worker, panel-check\n")
	start := changeTask(t, sp, now, TaskUpdate{Action: "start", Worker: "panel-worker"})

	// While bound to panel-worker, another worker merely mentioned in Markdown does not hijack the project group.
	res := call("GET", "/api/super/memory?area=tasks", nil)
	var panel struct{ Files []memFile }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &panel) != nil || len(panel.Files) != 1 || len(panel.Files[0].Projects) != 1 || panel.Files[0].Projects[0] != panelProject {
		t.Fatalf("bound task panel: %d %s", res.Code, res.Body)
	}
	// Binding the second worker explicitly aggregates both projects and persists them through archive.
	progress := changeTask(t, sp, now.Add(time.Minute), TaskUpdate{
		Path: start.Path, Action: "progress", Worker: "extension-worker", Detail: "verify extension", Version: start.Version,
	})
	res = call("GET", "/api/super/memory?area=tasks", nil)
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &panel) != nil || len(panel.Files) != 1 || len(panel.Files[0].Projects) != 2 {
		t.Fatalf("multi-project task panel: %d %s", res.Code, res.Body)
	}
	if got := panel.Files[0].Projects; got[0] != extensionProject || got[1] != panelProject {
		t.Fatalf("projects = %+v", got)
	}
	sp.st.Workers["panel-worker"].Ended = true
	sp.st.Workers["extension-worker"].Ended = true
	res = call("POST", "/api/super/task", TaskUpdate{
		Path: start.Path, Action: "close", Detail: "both verified", Version: progress.Version, Outcome: taskOutcomeDone,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("close: %d %s", res.Code, res.Body)
	}
	done := filepath.Join(sp.memDir(), "tasks/done", filepath.Base(source))
	if err := os.MkdirAll(filepath.Dir(done), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(source, done); err != nil {
		t.Fatal(err)
	}
	restored := restoreTasks(t, sp.db).TaskFollowups[start.Path]
	if restored.Outcome != taskOutcomeDone || len(restored.Projects) != 2 {
		t.Fatalf("persisted closure = %+v", restored)
	}
	for _, workbench := range []bool{false, true} {
		sp.mu.Lock()
		sp.st.Workers = nil
		sp.mu.Unlock()
		sp.s.setExt(&extHost{sets: map[string]ExtSetting{featureWorkbench: {Enabled: workbench}}})
		if sp.s.workbenchOn() != workbench {
			t.Fatal("incorrect Workbench fixture")
		}
		params := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}
		res := call("GET", "/api/super/tasks/completed?"+params.Encode(), nil)
		var summary struct{ Tasks []completedTask }
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &summary) != nil || len(summary.Tasks) != 1 {
			t.Fatalf("workbench=%v: %d %s", workbench, res.Code, res.Body)
		}
		task := summary.Tasks[0]
		if task.Title != "Deploy both projects" || task.Path != "tasks/done/"+filepath.Base(done) || len(task.Projects) != 2 {
			t.Fatalf("archived task = %+v", task)
		}
	}
}

func TestCompletedTasksRequireExplicitArchivedOutcomeAndLocalWindow(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	tz := time.FixedZone("test day", 8*60*60)
	from := time.Date(2026, 12, 2, 0, 0, 0, 0, tz)
	to := from.AddDate(0, 0, 1)
	for _, tc := range []struct {
		name, outcome string
		at            time.Time
		archive, open bool
	}{
		{"counted", "done", from, true, false},
		{"before", "done", from.Add(-time.Second), true, false},
		{"next-day", "done", to, true, false},
		{"legacy", "", from, true, false},
		{"abandoned", "abandoned", from, true, false},
		{"reopened", "done", from, true, true},
		{"missing", "done", from, false, false},
	} {
		path := "tasks/" + tc.name + ".md"
		changeTask(t, sp, from.Add(-time.Hour), TaskUpdate{Path: path, Action: "start"})
		changeTask(t, sp, tc.at, TaskUpdate{Path: path, Action: "close", Detail: "result", Outcome: tc.outcome})
		if tc.archive {
			writeTaskProjectFixture(t, sp, "tasks/done/"+tc.name+".md", "# "+tc.name+" · **Title** with `code` （#t42 note） (t99) #t88\n")
		}
		if tc.open {
			writeTaskProjectFixture(t, sp, path, "# Reopened")
		}
	}
	tasks := sp.completedTasks(from, to)
	if len(tasks) != 1 || tasks[0].Path != "tasks/done/counted.md" || tasks[0].Title != "Title with code" {
		t.Fatalf("unexpected completed: %+v", tasks)
	}
}

func writeTaskProjectFixture(t *testing.T, sp *Super, relative, text string) string {
	t.Helper()
	path := filepath.Join(sp.memDir(), relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
