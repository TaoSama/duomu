package collie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDeliveryEvidenceKeepsOldBytesAndReadsDiffFromRepository(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	dir := filepath.Join(root, "repo")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		output, err := deliveryGit(context.Background(), dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return output
	}
	git("init", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("config", "commit.gpgsign", "false")
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	baseAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	commit := func(text string, at time.Time) string {
		t.Helper()
		t.Setenv("GIT_AUTHOR_DATE", at.Format(time.RFC3339))
		t.Setenv("GIT_COMMITTER_DATE", at.Format(time.RFC3339))
		put(filepath.Join(dir, "logic.txt"), text+"\n")
		git("add", "logic.txt")
		git("commit", "-m", text)
		return git("rev-parse", "HEAD")
	}
	base := commit("base", baseAt)
	session := filepath.Join(root, "claude/projects/project/bound.jsonl")
	log := "{\"type\":\"user\",\"message\":{\"content\":\"start\"}}\n"
	put(session, log)
	const taskPath = "tasks/delivery.md"
	put(filepath.Join(sp.memDir(), taskPath), "# Delivery verification\n")
	sp.st.Workers["worker"] = &Worker{Name: "worker", Cwd: alias, Kind: "claude", Session: "bound",
		FirstSession: "bound", Thread: mainThread, CreatedAt: baseAt, Status: "working"}
	if r := call("POST", "/api/super/task", TaskUpdate{Action: "start", Path: taskPath, Worker: "worker"}); r.Code != 200 {
		t.Fatalf("start: %d %s", r.Code, r.Body)
	}
	report := filepath.Join(dir, "review-report.md")
	observe := func(text string, when time.Time) {
		t.Helper()
		put(report, text)
		if err := os.Chtimes(report, when, when); err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]any{"type": "assistant", "timestamp": when.Add(time.Second),
			"message": map[string]string{"content": "[Review](review-report.md)"}})
		if err != nil {
			t.Fatal(err)
		}
		log += string(row) + "\n"
		put(session, log)
	}
	path := taskPath
	draw := func() taskDelivery {
		t.Helper()
		r := call("GET", "/api/super/task/delivery?path="+path, nil)
		var got taskDelivery
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil {
			t.Fatalf("drawer: %d %s", r.Code, r.Body)
		}
		return got
	}
	diff := func(head, line string) {
		t.Helper()
		r := call("GET", "/api/super/task/delivery/diff?path="+path, nil)
		var got deliveryDiff
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil || got.Change == nil ||
			got.Change.Base != base || got.Change.Head != head || !strings.Contains(got.Patch, line) || strings.Contains(got.Patch, "review-report.md") {
			t.Fatalf("diff: %d %s", r.Code, r.Body)
		}
	}
	first := commit("first revision", baseAt.Add(time.Hour))
	observe("first report", baseAt.Add(time.Hour+time.Minute))
	sp.mu.Lock()
	jobs := sp.deliveryEvidenceJobsLocked(sp.st.Workers["worker"])
	sp.mu.Unlock()
	if len(jobs) != 1 {
		t.Fatalf("expected one evidence job, got %d", len(jobs))
	}
	sp.captureWorkerDeliveryEvidence(context.Background(), jobs[0], time.Now())
	var stored string
	if err := sp.db.QueryRow("SELECT v FROM kv WHERE k=?", "task-delivery-evidence:"+taskPath).Scan(&stored); err != nil || !strings.Contains(stored, first) {
		t.Fatalf("evidence saved before opening the drawer: %q, %v", stored, err)
	}
	a := draw()
	if a.Change == nil || a.Head != first || len(a.Artifacts) != 1 || a.Artifacts[0].Version != first || a.Artifacts[0].Old {
		t.Fatalf("first observation: %+v", a)
	}
	diff(first, "+first revision")

	second := commit("second revision", baseAt.Add(2*time.Hour))
	b := draw()
	if len(b.Artifacts) != 2 || b.Artifacts[0].Version != "" || b.Artifacts[1].Version != first || !b.Artifacts[1].Old {
		t.Fatalf("a stale report was stamped against the new checkout: %+v", b.Artifacts)
	}
	observe("second report", baseAt.Add(2*time.Hour+time.Minute))
	c := draw()
	if len(c.Artifacts) != 2 || c.Artifacts[0].Version != second || c.Artifacts[0].Old ||
		c.Artifacts[1].Version != first || !c.Artifacts[1].Old || c.Artifacts[0].Digest == c.Artifacts[1].Digest {
		t.Fatalf("history: %+v", c.Artifacts)
	}
	for i, expected := range []string{"second report", "first report"} {
		raw, err := os.ReadFile(c.Artifacts[i].Snapshot)
		if err != nil || string(raw) != expected {
			t.Fatalf("snapshot %d: %q (%v)", i, raw, err)
		}
	}
	diff(second, "+second revision")

	put(filepath.Join(dir, "logic.txt"), "dirty")
	observe("unstamped report", baseAt.Add(3*time.Hour))
	d := draw()
	if len(d.Artifacts) != 3 || d.Artifacts[0].Version != "" || !d.Artifacts[1].Old || !d.Artifacts[2].Old {
		t.Fatalf("dirty checkout: %+v", d.Artifacts)
	}

	sp.st.Workers["worker"].Ended = true
	if r := call("POST", "/api/super/task", TaskUpdate{Action: "close", Path: taskPath, Outcome: "done", Detail: "Reviewed"}); r.Code != 200 {
		t.Fatalf("close: %d %s", r.Code, r.Body)
	}
	path = taskArchivePath(taskPath)
	archive := filepath.Join(sp.memDir(), path)
	if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(sp.memDir(), taskPath), archive); err != nil {
		t.Fatal(err)
	}
	archived := draw()
	if len(archived.Artifacts) != len(d.Artifacts) || archived.Artifacts[1].Snapshot != d.Artifacts[1].Snapshot {
		t.Fatalf("archived evidence: %+v", archived.Artifacts)
	}
	diff(second, "+second revision")
	for _, endpoint := range []string{"/api/super/task/delivery", "/api/super/task/delivery/diff"} {
		for _, invalid := range []string{taskPath, "tasks/done/../done/delivery.md", "tasks/./done/delivery.md", "tasks/done/../../delivery.md"} {
			if r := call("GET", endpoint+"?path="+url.QueryEscape(invalid), nil); r.Code != 404 {
				t.Errorf("%s path %q: %d %s", endpoint, invalid, r.Code, r.Body)
			}
		}
	}
}

func TestDeliveryDiffEndpointDoesNotUseLegacyNodeRoute(t *testing.T) {
	node := &Server{node: true}
	handler := node.NodeRoutes()
	for path, want := range map[string]string{nodeTaskDeliveryPath: `{"status":"unknown","version":0,"external_artifacts":null}`, nodeTaskDeliveryDiffPath: `{}`} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", path, strings.NewReader("{}"))
		handler.ServeHTTP(rec, req)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("%s = %d %s, want %s", path, rec.Code, rec.Body, want)
		}
	}
}

func TestDeliveryDiffRejectsMachinesAndHandlesOldNodeAndReassignment(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	const taskPath = "tasks/diff.md"
	const endpoint = "/api/super/task/delivery/diff?path=" + taskPath
	file := filepath.Join(sp.memDir(), taskPath)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("# Review change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sp.st.Workers["worker"] = &Worker{Name: "worker", Cwd: sp.dir, Machine: "remote",
		Kind: "claude", Session: "bound", CreatedAt: now}
	sp.st.TaskFollowups[taskPath] = &TaskFollowup{Path: taskPath, Worker: "worker", WorkerCreated: now,
		DeliveryCursor: &deliveryCursor{Session: "bound", FromStart: true}}

	old := http.NewServeMux()
	old.HandleFunc("POST "+nodeTaskDeliveryPath, func(w http.ResponseWriter, r *http.Request) {
		t.Error("diff must not fall back to the legacy node route")
		writeJSON(w, http.StatusOK, taskDelivery{Status: "unknown"})
	})
	var node http.Handler = old
	var nodeCalls int
	sp.s.herdr = newHerdr("", "hub", sp.dir)
	sp.s.herdr.attach(&Machine{ID: "remote", Online: true, client: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			nodeCalls++
			if r.Method != http.MethodPost || r.URL.Path != nodeTaskDeliveryDiffPath {
				t.Errorf("unexpected node request %s %s", r.Method, r.URL.Path)
			}
			rec := httptest.NewRecorder()
			node.ServeHTTP(rec, r)
			return rec.Result(), nil
		}),
	}})

	sp.s.auths = newAuth(db, sp.s.token)
	code, _ := sp.s.auths.newCode("machine")
	_, token, err := sp.s.auths.redeem(code, "machine", "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || nodeCalls != 0 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("machine request = %d, node calls = %d: %s", rec.Code, nodeCalls, rec.Body)
	}

	rec = call(http.MethodGet, endpoint, nil)
	if rec.Code != http.StatusBadGateway || nodeCalls != 1 || !strings.Contains(rec.Body.String(), "暂时无法从任务所在电脑读取改动") {
		t.Fatalf("old node request = %d, node calls = %d: %s", rec.Code, nodeCalls, rec.Body)
	}

	node = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sp.mu.Lock()
		next := sp.st.TaskFollowups[taskPath]
		next.Worker, next.WorkerCreated = "replacement", now.Add(time.Second)
		sp.st.Workers[next.Worker] = &Worker{Name: next.Worker, CreatedAt: next.WorkerCreated}
		sp.mu.Unlock()
		writeJSON(w, http.StatusOK, deliveryDiff{Change: &deliveryChange{Title: "previous run"}, Patch: "private to the previous run"})
	})
	rec = call(http.MethodGet, endpoint, nil)
	if rec.Code != http.StatusConflict || nodeCalls != 2 ||
		!strings.Contains(rec.Body.String(), "任务已更新") || strings.Contains(rec.Body.String(), "previous run") {
		t.Fatalf("task reassigned = %d, node calls = %d: %s", rec.Code, nodeCalls, rec.Body)
	}
}

func TestDeliveryEvidenceSnapshotByteBudgets(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	for _, args := range [][]string{{"init", "-b", "main"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Base"}} {
		if _, err := deliveryGit(ctx, dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	a := newDeliveryArtifacts(sp.s)
	a.at = time.Date(2026, 1, 2, 0, 0, 1, 0, time.UTC)
	for i, size := range []int{1, deliveryEvidenceBytes, deliveryEvidenceBytes, deliveryEvidenceBytes, deliveryEvidenceBytes, deliveryEvidenceBytes + 1} {
		name := fmt.Sprintf("review-%d.md", i)
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(int64(size)); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		written := a.at.Add(-time.Second)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		a.add(dir, name)
	}
	head := localDeliveryHead(ctx, dir)
	if got := a.captureEvidence(ctx, dir, head); got != head || len(a.items) != 6 {
		t.Fatalf("captured head %q and %d candidates", got, len(a.items))
	}
	var total int64
	for i, item := range a.items {
		if i == 0 || i == len(a.items)-1 {
			if item.Snapshot != "" || item.Version != "" {
				t.Fatalf("item %d exceeded a snapshot budget: %+v", i, item)
			}
			continue
		}
		info, err := os.Stat(item.Snapshot)
		if err != nil || item.Version != head || info.Size() != deliveryEvidenceBytes {
			t.Fatalf("item %d was not captured at the exact per-file limit: %+v (%v)", i, item, err)
		}
		total += info.Size()
	}
	if total != 20<<20 {
		t.Fatalf("captured %d bytes, expected exactly 20 MiB", total)
	}
}

func TestDeliveryEvidenceKeepsNewestFiftyAndMarksLateSnapshotOld(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	const head = "same-commit"
	files := make([]deliveryArtifact, deliveryEvidenceLimit+1)
	for i := range files {
		files[i] = deliveryArtifact{Path: "/review.md", Version: head, Digest: fmt.Sprint(i),
			Snapshot: fmt.Sprintf("/snapshots/%d", i), Captured: now.Add(time.Duration(i) * time.Second)}
	}
	const path = "tasks/history.md"
	if _, err := sp.mergeDeliveryEvidence(t.Context(), path, head, "", files, now); err != nil {
		t.Fatal(err)
	}
	prior := []deliveryArtifact{files[1]}
	view, err := sp.mergeDeliveryEvidence(t.Context(), path, head, "", prior, now.Add(-time.Second))
	if err != nil || len(view) != deliveryEvidenceLimit || !view[0].Old {
		t.Fatalf("late snapshot or history cap: %d entries, first old %v, error %v", len(view), prior[0].Old, err)
	}
	for _, file := range view {
		if file.Digest == "0" || file.Old != (file.Digest != fmt.Sprint(deliveryEvidenceLimit)) {
			t.Fatalf("unexpected snapshot or age: %+v", file)
		}
	}
}

func TestDeliveryEvidenceCanceledCaptureDoesNotWriteIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// Neither path has a task database to touch.
	(&Super{}).captureWorkerDeliveryEvidence(t.Context(), deliveryEvidenceJob{}, time.Now())
	(&Super{s: &Server{}}).captureWorkerDeliveryEvidence(ctx, deliveryEvidenceJob{}, time.Now())
}

func TestDeliveryDiffTruncatesLargeOutputAndReapsGit(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := deliveryGit(ctx, dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git("init", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("config", "commit.gpgsign", "false")
	git("commit", "--allow-empty", "-m", "Base")
	base := localDeliveryHead(ctx, dir)
	content := strings.Repeat("证", deliveryDiffLimit/3+4096)
	var head string
	for padding := 0; padding < 3; padding++ {
		if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte(strings.Repeat("a", padding)+content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "report.txt")
		git("commit", "-m", "Add report")
		candidate := localDeliveryHead(ctx, dir)
		raw := git("diff", "--no-color", base, candidate, "--")
		if len(raw) > deliveryDiffLimit && !utf8.RuneStart(raw[deliveryDiffLimit]) {
			head = candidate
			break
		}
	}
	if head == "" {
		t.Fatal("fixture did not place a UTF-8 rune across the truncation boundary")
	}

	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	log := filepath.Join(config, "projects", "fixture", "bound.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("{\"type\":\"user\",\"message\":{\"content\":\"start\"}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(bin, "diff.pid")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DELIVERY_TEST_GIT", realGit)
	t.Setenv("DELIVERY_TEST_DIFF_PID", pidFile)
	script := `#!/bin/sh
if [ "$3" = diff ]; then printf '%s\n' "$$" > "$DELIVERY_TEST_DIFF_PID"; fi
exec "$DELIVERY_TEST_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	result, err := s.readTaskDeliveryDiff(ctx, taskDeliveryRequest{Cwd: dir, Kind: "claude", Session: "bound",
		Cursor: &deliveryCursor{Session: "bound", FromStart: true, Head: base}})
	if err != nil || result.Change == nil || result.Change.Head != head || !result.Truncated ||
		len(result.Patch) > deliveryDiffLimit || len(result.Patch) < deliveryDiffLimit-3 || !utf8.ValidString(result.Patch) {
		t.Fatalf("diff = %v, %d bytes, truncated = %v, valid UTF-8 = %v, error = %v",
			result.Change, len(result.Patch), result.Truncated, utf8.ValidString(result.Patch), err)
	}
	record, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(record)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid diff PID %q: %v", record, err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("git diff PID %d still exists: %v", pid, err)
	}
}
