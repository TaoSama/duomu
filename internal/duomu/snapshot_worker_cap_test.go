package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func seedEndedWorkers(t *testing.T, sp *Super, ended, active int) {
	t.Helper()
	now := time.Now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for i := 0; i < ended; i++ {
		w := &Worker{
			Name:      endedWorkerName(i),
			Kind:      "claude",
			CreatedAt: now.Add(-time.Duration(i+2) * time.Hour),
			Task:      strings.Repeat("heavy-task-payload-", 40),
			Note:      strings.Repeat("heavy-note-payload-", 40),
			Thread:    mainThread,
		}
		w.markEnded(now.Add(-time.Duration(i+1) * time.Minute))
		sp.st.Workers[w.Name] = w
	}
	for i := 0; i < active; i++ {
		name := "active-job-" + string(rune('a'+i))
		sp.st.Workers[name] = &Worker{
			Name: name, Kind: "claude", Status: "working",
			CreatedAt: now, Task: "running", Thread: mainThread,
		}
	}
	sp.changed()
}

func endedWorkerName(i int) string {
	return fmt.Sprintf("ended-job-%02d", i)
}

func snapshotJSON(t *testing.T, sp *Super, target string) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != 200 {
		t.Fatalf("%s status = %d body=%s", target, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSnapshotEndedWorkerCapAndIndex(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	seedEndedWorkers(t, sp, 20, 2)

	out := snapshotJSON(t, sp, "/api/super")
	workers := out["workers"].([]any)
	if len(workers) != endedWorkerSnapshotCap+2 {
		t.Fatalf("default snapshot workers = %d, want %d (15 ended + 2 active)", len(workers), endedWorkerSnapshotCap+2)
	}
	if int(out["ended_workers_total"].(float64)) != 20 {
		t.Fatalf("ended_workers_total = %v, want 20", out["ended_workers_total"])
	}
	if int(out["ended_workers_omitted"].(float64)) != 5 {
		t.Fatalf("ended_workers_omitted = %v, want 5", out["ended_workers_omitted"])
	}
	index := out["ended_worker_index"].([]any)
	if len(index) != 5 {
		t.Fatalf("index entries = %d, want 5", len(index))
	}
	for _, raw := range index {
		entry := raw.(map[string]any)
		if entry["name"] == nil || entry["status"] == nil || entry["ended_at"] == nil {
			t.Fatalf("index entry missing identity fields: %+v", entry)
		}
		if _, hasTask := entry["task"]; hasTask {
			t.Fatalf("compact index must not carry task text: %+v", entry)
		}
		if _, hasNote := entry["note"]; hasNote {
			t.Fatalf("compact index must not carry note text: %+v", entry)
		}
	}
	// Newest ended worker stays in the full list, oldest moves to the index.
	fullNames := map[string]bool{}
	for _, raw := range workers {
		fullNames[raw.(map[string]any)["name"].(string)] = true
	}
	if !fullNames[endedWorkerName(0)] {
		t.Fatal("newest ended worker must remain in the full worker list")
	}
	if fullNames[endedWorkerName(19)] {
		t.Fatal("oldest ended worker must move to the compact index")
	}

	// workers=all restores every record.
	allOut := snapshotJSON(t, sp, "/api/super?workers=all")
	if got := len(allOut["workers"].([]any)); got != 22 {
		t.Fatalf("workers=all returned %d, want 22", got)
	}
	if allOut["ended_worker_index"] != nil {
		t.Fatalf("workers=all must omit the compact index, got %v", allOut["ended_worker_index"])
	}
	t.Logf("snapshot payload with 20 ended workers: default=%dB workers=all=%dB (default %.1f%% of full)",
		defaultRecSize(t, sp), allRecSize(t, sp),
		100*float64(defaultRecSize(t, sp))/float64(allRecSize(t, sp)))
}

// TestEndedWorkerIndexCarriesPaneID locks the pane link needed by topic/pane
// resolution: a worker pushed into the compact index must still expose pane_id,
// otherwise ended-pane topic lookups miss it.
func TestEndedWorkerIndexCarriesPaneID(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	sp.mu.Lock()
	for i := 0; i < endedWorkerSnapshotCap+1; i++ {
		w := &Worker{
			Name: endedWorkerName(i), Kind: "claude",
			CreatedAt: now.Add(-time.Duration(i+2) * time.Hour),
			PaneID:   "w9:p" + strconv.Itoa(i), Thread: mainThread,
		}
		w.markEnded(now.Add(-time.Duration(i+1) * time.Minute))
		sp.st.Workers[w.Name] = w
	}
	sp.changed()
	sp.mu.Unlock()

	out := snapshotJSON(t, sp, "/api/super")
	index := out["ended_worker_index"].([]any)
	if len(index) != 1 {
		t.Fatalf("index entries = %d, want 1", len(index))
	}
	entry := index[0].(map[string]any)
	if entry["pane_id"] != "w9:p"+strconv.Itoa(endedWorkerSnapshotCap) {
		t.Fatalf("index pane_id = %v, want the oldest worker's pane", entry["pane_id"])
	}
}

func defaultRecSize(t *testing.T, sp *Super) int {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, "/api/super", nil))
	return rec.Body.Len()
}

func allRecSize(t *testing.T, sp *Super) int {
	t.Helper()
	rec := httptest.NewRecorder()
	sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, "/api/super?workers=all", nil))
	return rec.Body.Len()
}

func TestCompactSnapshotAlsoCapsEndedWorkers(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	seedEndedWorkers(t, sp, 20, 1)

	out := snapshotJSON(t, sp, "/api/super?workers=summary&entries=0")
	workers := out["workers"].([]any)
	if len(workers) != endedWorkerSnapshotCap+1 {
		t.Fatalf("compact snapshot workers = %d, want %d", len(workers), endedWorkerSnapshotCap+1)
	}
	if int(out["ended_workers_omitted"].(float64)) != 5 {
		t.Fatalf("compact omitted = %v, want 5", out["ended_workers_omitted"])
	}
	if len(out["ended_worker_index"].([]any)) != 5 {
		t.Fatal("compact snapshot must carry the same index")
	}
}

func TestWorkerDetailEndpointHydratesOmittedWorker(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	seedEndedWorkers(t, sp, 20, 0)
	oldest := endedWorkerName(19)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/super/worker/"+oldest, nil)
	req.SetPathValue("name", oldest)
	sp.s.superWorkerDetail(rec, req)
	if rec.Code != 200 {
		t.Fatalf("detail status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Worker Worker `json:"worker"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Worker.Name != oldest || out.Worker.Task == "" {
		t.Fatalf("detail must return the full worker record: %+v", out.Worker)
	}

	missing := httptest.NewRecorder()
	missingReq := httptest.NewRequest(http.MethodGet, "/api/super/worker/nope", nil)
	missingReq.SetPathValue("name", "nope")
	sp.s.superWorkerDetail(missing, missingReq)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown worker status = %d, want 404", missing.Code)
	}

	// The real mux must populate the {name} path value end to end.
	sp.s.token = "route-token"
	ts := httptest.NewServer(sp.s.Routes())
	defer ts.Close()
	muxReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/super/worker/"+oldest, nil)
	muxReq.Header.Set("Authorization", "Bearer "+sp.s.token)
	res, err := http.DefaultClient.Do(muxReq)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("mux worker detail = %d, want 200", res.StatusCode)
	}
	var routed struct {
		Worker Worker `json:"worker"`
	}
	if err := json.NewDecoder(res.Body).Decode(&routed); err != nil {
		t.Fatal(err)
	}
	if routed.Worker.Name != oldest {
		t.Fatalf("mux returned worker %q, want %q", routed.Worker.Name, oldest)
	}
}

// TestWorkerDetailEndpointRaceFree exercises the detail endpoint under
// concurrent writers so cloneWorker cannot read a mutating worker outside
// the state lock. Run with -race to validate.
func TestWorkerDetailEndpointRaceFree(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	seedEndedWorkers(t, sp, 20, 0)
	name := endedWorkerName(19)
	sp.s.token = "race-token"
	ts := httptest.NewServer(sp.s.Routes())
	defer ts.Close()

	const readers, writers = 16, 4
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					sp.mu.Lock()
					if wk, ok := sp.st.Workers[name]; ok {
						wk.Task = wk.Task + "x"
						wk.Note = wk.Note + "y"
						wk.LastReport = wk.LastReport + "z"
					}
					sp.mu.Unlock()
				}
			}
		}()
	}
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := &http.Client{Timeout: 5 * time.Second}
			for {
				select {
				case <-stop:
					return
				default:
					req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/super/worker/"+name, nil)
					req.Header.Set("Authorization", "Bearer "+sp.s.token)
					res, err := client.Do(req)
					if err != nil {
						t.Errorf("detail request: %v", err)
						return
					}
					res.Body.Close()
					if res.StatusCode != 200 {
						t.Errorf("status = %d", res.StatusCode)
						return
					}
				}
			}
		}()
	}
	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
}

// TestSnapshotWorkersAllIgnoresRetentionWindow covers P1-9: workers=all must
// return ended workers older than the default 12-hour retention window.
func TestSnapshotWorkersAllIgnoresRetentionWindow(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	old := &Worker{Name: "old-ended", Kind: "claude", CreatedAt: now.Add(-30 * time.Hour), Task: "ancient", Thread: mainThread}
	old.markEnded(now.Add(-24 * time.Hour))
	fresh := &Worker{Name: "fresh-ended", Kind: "claude", CreatedAt: now.Add(-2 * time.Hour), Task: "recent", Thread: mainThread}
	fresh.markEnded(now.Add(-time.Hour))
	active := &Worker{Name: "live", Kind: "claude", Status: "working", CreatedAt: now, Task: "now", Thread: mainThread}
	sp.mu.Lock()
	sp.st.Workers[old.Name] = old
	sp.st.Workers[fresh.Name] = fresh
	sp.st.Workers[active.Name] = active
	sp.mu.Unlock()

	sp.mu.Lock()
	defaultList := sp.snapshotWorkersLocked(now, false)
	allList := sp.snapshotWorkersLocked(now, true)
	sp.mu.Unlock()

	has := func(list []*Worker, name string) bool {
		for _, w := range list {
			if w.Name == name {
				return true
			}
		}
		return false
	}
	if has(defaultList, old.Name) {
		t.Fatal("default snapshot must hide workers beyond the 12h window")
	}
	if !has(defaultList, fresh.Name) || !has(defaultList, active.Name) {
		t.Fatal("default snapshot must keep fresh ended and active workers")
	}
	if !has(allList, old.Name) {
		t.Fatal("workers=all must include workers beyond the 12h window")
	}
	if !has(allList, fresh.Name) || !has(allList, active.Name) {
		t.Fatal("workers=all must keep fresh and active workers")
	}

	for _, target := range []string{"/api/super?workers=all", "/api/super?workers=all&entries=0"} {
		rec := httptest.NewRecorder()
		sp.s.superSnapshot(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != 200 {
			t.Fatalf("%s status = %d", target, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "old-ended") {
			t.Fatalf("%s body missing old-ended worker", target)
		}
	}
}
