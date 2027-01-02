package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type memSummaryResponse struct {
	SummaryMode bool      `json:"summary_mode"`
	MetaMode    bool      `json:"meta_mode"`
	DoneCount   int       `json:"done_count"`
	DoneSig     string    `json:"done_sig"`
	Files       []memFile `json:"files"`
	Dreams      []memFile `json:"dreams"`
	ReadErrors  []struct {
		Path  string `json:"path"`
		Error string `json:"error"`
	} `json:"read_errors"`
}

func newSummaryTestSuper(t *testing.T) *Super {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	return &Super{dir: dir, db: db, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}}
}

func writeMemFixture(t *testing.T, sp *Super) {
	t.Helper()
	mem := sp.memDir()
	heavy := strings.Repeat("这是一段用于模拟真实记忆正文的较长内容，包含多个句子与细节描述。", 20)
	files := map[string]string{
		"instructions.md":          "# 长期指令\n保持简洁优先。\n" + heavy,
		"tasks/active.md":          "# 进行中任务\n推进首屏瘦身。\n" + heavy,
		"notes/meeting.md":         "# 会议笔记\n第一条实质性内容用于预览。\n" + heavy,
		"tasks/done/archived-a.md": "# 已完成 A\n旧任务正文甲。\n" + heavy,
		"tasks/done/archived-b.md": "# 已完成 B\n旧任务正文乙。\n" + heavy,
	}
	for name, body := range files {
		p := filepath.Join(mem, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dreams := filepath.Join(sp.routerDir(), "dreams")
	if err := os.MkdirAll(dreams, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"2026-12-10-0200.md": "# 凌晨做梦\n整理了旧任务。\n",
		"2026-12-09-0200.md": "# 前夜做梦\n更早的日记。\n",
	} {
		if err := os.WriteFile(filepath.Join(dreams, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func memSummaryReq(t *testing.T, sp *Super, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	(withTestSuper(&Server{}, sp)).superMemory(rec, req)
	return rec
}

func findMemFile(files []memFile, name string) *memFile {
	for i := range files {
		if files[i].Name == name {
			return &files[i]
		}
	}
	return nil
}

var memoryListEndpoints = []string{
	"/api/super/memory",
	"/api/super/memory?full=1",
	"/api/super/memory?include_done=1",
	"/api/super/memory?meta=1&include_done=1",
}

func assertMemoryListReadFailures(t *testing.T, sp *Super, leakPath string) {
	t.Helper()
	for _, target := range memoryListEndpoints {
		rec := memSummaryReq(t, sp, target, nil)
		if rec.Code != http.StatusBadGateway {
			t.Errorf("%s read failure = %d %s, want 502", target, rec.Code, rec.Body.String())
			continue
		}
		body := rec.Body.String()
		if !strings.Contains(body, "无法读取已完成任务，请重试") || strings.Contains(body, leakPath) {
			t.Errorf("%s error leaks or omits diagnostic: %s", target, body)
		}
	}
}

func TestSuperMemorySummaryModeAnd304(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)

	rec := memSummaryReq(t, sp, "/api/super/memory", nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("summary response must carry an ETag")
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache-control = %q, want no-cache", rec.Header().Get("Cache-Control"))
	}
	var out memSummaryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.SummaryMode {
		t.Fatal("default response must be summary mode")
	}
	if out.DoneCount != 2 {
		t.Fatalf("done_count = %d, want 2", out.DoneCount)
	}
	// Up-front files keep full bodies.
	if f := findMemFile(out.Files, "instructions.md"); f == nil || f.Text == "" || f.SummaryOnly {
		t.Fatalf("instructions must carry full text: %+v", f)
	}
	if f := findMemFile(out.Files, "tasks/active.md"); f == nil || f.Text == "" {
		t.Fatalf("active task must carry full text: %+v", f)
	}
	// Ordinary notes are metadata-only.
	note := findMemFile(out.Files, "notes/meeting.md")
	if note == nil || !note.SummaryOnly || note.Text != "" {
		t.Fatalf("note should be summary-only without body: %+v", note)
	}
	if note.Title != "会议笔记" || note.Preview == "" {
		t.Fatalf("note title/preview not derived: %+v", note)
	}
	// Done files are omitted from the listing but counted.
	if f := findMemFile(out.Files, "tasks/done/archived-a.md"); f != nil {
		t.Fatalf("done file must be omitted in summary mode: %+v", f)
	}
	// Newest dream keeps its body; older journals are metadata-only.
	if len(out.Dreams) != 2 {
		t.Fatalf("dreams = %d, want 2", len(out.Dreams))
	}
	if out.Dreams[0].Text == "" || out.Dreams[0].SummaryOnly {
		t.Fatalf("newest dream must keep its body: %+v", out.Dreams[0])
	}
	if !out.Dreams[1].SummaryOnly || out.Dreams[1].Text != "" {
		t.Fatalf("older dream must be metadata-only: %+v", out.Dreams[1])
	}

	// Identical request answers 304 with no body.
	notModified := memSummaryReq(t, sp, "/api/super/memory", map[string]string{"If-None-Match": etag})
	if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 {
		t.Fatalf("conditional request = %d body=%dB, want 304 empty", notModified.Code, notModified.Body.Len())
	}
}

// TestSuperMemoryDoneSigDetectsSameCountSwap covers the case the count alone
// cannot see: one completed task is removed while another is archived, so the
// done group changes contents while done_count stays identical. The name/size/
// mtime digest must move in both summary and full responses, and stay stable
// across identical reads.
func TestSuperMemoryDoneSigDetectsSameCountSwap(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)

	var first memSummaryResponse
	rec := memSummaryReq(t, sp, "/api/super/memory", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.DoneCount != 2 || first.DoneSig == "" {
		t.Fatalf("summary done count=%d sig=%q, want count 2 with a digest", first.DoneCount, first.DoneSig)
	}
	// Repeated reads of an unchanged directory produce the identical digest.
	var again memSummaryResponse
	if err := json.Unmarshal(memSummaryReq(t, sp, "/api/super/memory", nil).Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.DoneSig != first.DoneSig {
		t.Fatalf("done_sig unstable across reads: %q vs %q", first.DoneSig, again.DoneSig)
	}

	// Same-count swap: delete one archived task, add a differently named one.
	doneDir := filepath.Join(sp.memDir(), "tasks", "done")
	if err := os.Remove(filepath.Join(doneDir, "archived-b.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doneDir, "archived-c.md"),
		[]byte("# 已完成 C\n同数替换的新任务正文。\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var swapped memSummaryResponse
	if err := json.Unmarshal(memSummaryReq(t, sp, "/api/super/memory", nil).Body.Bytes(), &swapped); err != nil {
		t.Fatal(err)
	}
	if swapped.DoneCount != 2 {
		t.Fatalf("done_count = %d, want 2 after the swap", swapped.DoneCount)
	}
	if swapped.DoneSig == "" || swapped.DoneSig == first.DoneSig {
		t.Fatalf("done_sig = %q, must change on a same-count swap (was %q)", swapped.DoneSig, first.DoneSig)
	}

	// Full mode carries the same digest for the same directory.
	var full memSummaryResponse
	if err := json.Unmarshal(memSummaryReq(t, sp, "/api/super/memory?full=1", nil).Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if full.DoneSig != swapped.DoneSig {
		t.Fatalf("full done_sig = %q, want summary digest %q", full.DoneSig, swapped.DoneSig)
	}
}

func TestSuperMemoryFullAndMetaModes(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)

	var full memSummaryResponse
	fullRec := memSummaryReq(t, sp, "/api/super/memory?full=1", nil)
	if err := json.Unmarshal(fullRec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if full.SummaryMode {
		t.Fatal("full=1 must disable summary mode")
	}
	if f := findMemFile(full.Files, "tasks/done/archived-a.md"); f == nil || f.Text == "" {
		t.Fatalf("full mode must inline done file bodies: %+v", f)
	}

	includedRec := memSummaryReq(t, sp, "/api/super/memory?meta=1&include_done=1", nil)
	if includedRec.Code != http.StatusOK {
		t.Fatalf("include_done summary = %d %s", includedRec.Code, includedRec.Body.String())
	}
	var included memSummaryResponse
	if err := json.Unmarshal(includedRec.Body.Bytes(), &included); err != nil {
		t.Fatal(err)
	}
	if !included.SummaryMode || !included.MetaMode || included.DoneCount != 2 || included.DoneSig != full.DoneSig {
		t.Fatalf("include_done summary = %+v, want two tasks and the full digest", included)
	}

	metaRec := memSummaryReq(t, sp, "/api/super/memory?meta=1", nil)
	var meta memSummaryResponse
	if err := json.Unmarshal(metaRec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if !meta.MetaMode {
		t.Fatal("meta=1 must set meta mode")
	}
	for _, f := range meta.Files {
		if f.Text != "" {
			t.Fatalf("meta mode must not inline bodies, %s has text", f.Name)
		}
	}
	for _, d := range meta.Dreams {
		if d.Text != "" {
			t.Fatalf("meta mode must not inline dream bodies, %s has text", d.Name)
		}
	}

	// Summary payload must be visibly smaller than the full one.
	summaryRec := memSummaryReq(t, sp, "/api/super/memory", nil)
	if summaryRec.Body.Len() >= fullRec.Body.Len() {
		t.Fatalf("summary %dB should be smaller than full %dB", summaryRec.Body.Len(), fullRec.Body.Len())
	}
	t.Logf("memory listing payload: full=%dB summary=%dB meta=%dB (summary %.1f%% of full)",
		fullRec.Body.Len(), summaryRec.Body.Len(), metaRec.Body.Len(),
		100*float64(summaryRec.Body.Len())/float64(fullRec.Body.Len()))
}

func TestSuperMemorySingleFileETagAndTraversal(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)

	rec := memSummaryReq(t, sp, "/api/super/memory?file=notes/meeting.md", nil)
	if rec.Code != 200 {
		t.Fatalf("single file status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("single file response must carry an ETag")
	}
	var out struct {
		File memFile `json:"file"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.File.Name != "notes/meeting.md" || out.File.Text == "" {
		t.Fatalf("unexpected file payload: %+v", out.File)
	}

	cached := memSummaryReq(t, sp, "/api/super/memory?file=notes/meeting.md", map[string]string{"If-None-Match": etag})
	if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Fatalf("conditional file request = %d, want 304", cached.Code)
	}

	// Dream journals are reachable through the same endpoint.
	dream := memSummaryReq(t, sp, "/api/super/memory?file=dreams/2026-12-09-0200.md", nil)
	if dream.Code != 200 {
		t.Fatalf("dream file status = %d", dream.Code)
	}

	// Path traversal and non-markdown names are rejected.
	for _, evil := range []string{
		"/api/super/memory?file=../herd.db",
		"/api/super/memory?file=/etc/passwd",
		"/api/super/memory?file=notes",
		"/api/super/memory?file=../../etc/hosts",
	} {
		if got := memSummaryReq(t, sp, evil, nil).Code; got != http.StatusNotFound && got != http.StatusBadRequest {
			t.Fatalf("%s -> %d, want 404/400", evil, got)
		}
	}
	// Cleaned paths that stay inside the memory root are allowed.
	if got := memSummaryReq(t, sp, "/api/super/memory?file=notes/../instructions.md", nil).Code; got != 200 {
		t.Fatalf("in-root normalized path -> %d, want 200", got)
	}
}

func TestSuperMemoryDoneDirectoryReadErrorFailsRequest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read directories without permission bits")
	}
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	doneDir := filepath.Join(sp.memDir(), "tasks", "done")
	if err := os.Chmod(doneDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(doneDir, 0o700); err != nil {
			t.Errorf("restore done directory permissions: %v", err)
		}
	})

	assertMemoryListReadFailures(t, sp, doneDir)
}

func TestSuperMemoryDoneParentReadErrorFailsRequest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read directories without permission bits")
	}
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	tasksDir := filepath.Join(sp.memDir(), "tasks")
	if err := os.Chmod(tasksDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(tasksDir, 0o700); err != nil {
			t.Errorf("restore tasks directory permissions: %v", err)
		}
	})

	assertMemoryListReadFailures(t, sp, tasksDir)
}

func TestSuperMemoryTraverseOnlyTasksDirectoryFailsRequest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can list directories without permission bits")
	}
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	tasksDir := filepath.Join(sp.memDir(), "tasks")
	doneDir := filepath.Join(tasksDir, "done")
	if err := os.Chmod(tasksDir, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(tasksDir, 0o700); err != nil {
			t.Errorf("restore tasks directory permissions: %v", err)
		}
	})
	if entries, err := os.ReadDir(doneDir); err != nil || len(entries) != 2 {
		t.Fatalf("direct done directory read = %d entries, %v; want 2 readable entries", len(entries), err)
	}
	if _, err := os.ReadDir(tasksDir); err == nil {
		t.Fatal("tasks directory is unexpectedly listable")
	}

	assertMemoryListReadFailures(t, sp, tasksDir)
}

func TestSuperMemoryUnreadableNotesReturnsPartialContent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can list directories without permission bits")
	}
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	notesDir := filepath.Join(sp.memDir(), "notes")
	doneDir := filepath.Join(sp.memDir(), "tasks", "done")
	if err := os.Chmod(notesDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(notesDir, 0o700); err != nil {
			t.Errorf("restore notes directory permissions: %v", err)
		}
	})
	if entries, err := os.ReadDir(doneDir); err != nil || len(entries) != 2 {
		t.Fatalf("done directory remains readable = %d entries, %v; want 2", len(entries), err)
	}
	if _, err := os.ReadDir(notesDir); err == nil {
		t.Fatal("notes directory is unexpectedly listable")
	}

	for i, target := range memoryListEndpoints {
		rec := memSummaryReq(t, sp, target, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s with unreadable notes = %d %s, want partial 200", target, rec.Code, rec.Body.String())
			continue
		}
		body := rec.Body.String()
		if strings.Contains(body, notesDir) || strings.Contains(body, "无法读取已完成任务") {
			t.Errorf("%s response has a misattributed or absolute error: %s", target, body)
		}
		var out memSummaryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.DoneCount != 2 || out.DoneSig == "" {
			t.Errorf("%s done summary = %d, %q; want two readable tasks", target, out.DoneCount, out.DoneSig)
		}
		if findMemFile(out.Files, "instructions.md") == nil || findMemFile(out.Files, "tasks/active.md") == nil {
			t.Errorf("%s lost readable memory files: %+v", target, out.Files)
		}
		if findMemFile(out.Files, "notes/meeting.md") != nil {
			t.Errorf("%s returned an unreadable note: %+v", target, out.Files)
		}
		if i > 0 && findMemFile(out.Files, "tasks/done/archived-a.md") == nil {
			t.Errorf("%s lost readable completed task bodies: %+v", target, out.Files)
		}
		if len(out.ReadErrors) != 1 || out.ReadErrors[0].Path != "notes" ||
			!strings.Contains(out.ReadErrors[0].Error, "notes") || strings.Contains(out.ReadErrors[0].Error, "permission denied") {
			t.Errorf("%s read_errors = %+v, want one redacted notes error", target, out.ReadErrors)
		}
	}
}

func TestSuperMemoryMissingDoneDirectoryIsEmpty(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	if err := os.RemoveAll(filepath.Join(sp.memDir(), "tasks", "done")); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"/api/super/memory", "/api/super/memory?full=1"} {
		rec := memSummaryReq(t, sp, target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s with missing done directory = %d %s, want 200", target, rec.Code, rec.Body.String())
		}
		var out memSummaryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.DoneCount != 0 || out.DoneSig != "" {
			t.Errorf("%s done count=%d sig=%q, want empty", target, out.DoneCount, out.DoneSig)
		}
	}
}

func TestSuperMemoryMissingRootIsEmpty(t *testing.T) {
	sp := newSummaryTestSuper(t)
	for _, target := range memoryListEndpoints {
		rec := memSummaryReq(t, sp, target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s with missing memory root = %d %s, want 200", target, rec.Code, rec.Body.String())
		}
		var out memSummaryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Files) != 0 || out.DoneCount != 0 || out.DoneSig != "" {
			t.Errorf("%s with missing memory root = %+v, want empty", target, out)
		}
	}
}

// TestMemoryETagMatchesWeakValidatorThroughGzip covers P1-4: the gzip layer
// rewrites strong ETags to W/"…", and a browser echoes that weak tag back.
// The conditional request must still answer 304 rather than re-sending bytes.
func TestMemoryETagMatchesWeakValidatorThroughGzip(t *testing.T) {
	sp := newSummaryTestSuper(t)
	writeMemFixture(t, sp)
	srv := withTestSuper(&Server{}, sp)
	handler := compress(http.HandlerFunc(srv.superMemory))

	// First response goes through gzip and carries a weak ETag.
	first := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/super/memory", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(first, req)
	if first.Code != 200 {
		t.Fatalf("first status = %d", first.Code)
	}
	if got := first.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("content-encoding = %q, want gzip", got)
	}
	weak := first.Header().Get("ETag")
	if !strings.HasPrefix(weak, "W/\"") {
		t.Fatalf("gzipped ETag = %q, want weak W/ prefix", weak)
	}

	// Echoing the exact weak validator returns 304 with no body.
	cond := httptest.NewRecorder()
	condReq := httptest.NewRequest(http.MethodGet, "/api/super/memory", nil)
	condReq.Header.Set("Accept-Encoding", "gzip")
	condReq.Header.Set("If-None-Match", weak)
	handler.ServeHTTP(cond, condReq)
	if cond.Code != http.StatusNotModified || cond.Body.Len() != 0 {
		t.Fatalf("weak conditional = %d body=%dB, want 304 empty", cond.Code, cond.Body.Len())
	}

	// The same applies to single-file responses.
	fileFirst := httptest.NewRecorder()
	fileReq := httptest.NewRequest(http.MethodGet, "/api/super/memory?file=notes/meeting.md", nil)
	fileReq.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(fileFirst, fileReq)
	fileWeak := fileFirst.Header().Get("ETag")
	if !strings.HasPrefix(fileWeak, "W/\"") {
		t.Fatalf("file gzipped ETag = %q, want weak", fileWeak)
	}
	fileCond := httptest.NewRecorder()
	fileCondReq := httptest.NewRequest(http.MethodGet, "/api/super/memory?file=notes/meeting.md", nil)
	fileCondReq.Header.Set("Accept-Encoding", "gzip")
	fileCondReq.Header.Set("If-None-Match", fileWeak)
	handler.ServeHTTP(fileCond, fileCondReq)
	if fileCond.Code != http.StatusNotModified {
		t.Fatalf("file weak conditional = %d, want 304", fileCond.Code)
	}

	// A stale validator must not match.
	miss := httptest.NewRecorder()
	missReq := httptest.NewRequest(http.MethodGet, "/api/super/memory", nil)
	missReq.Header.Set("If-None-Match", `"00000000000000000000000000000000"`)
	srv.superMemory(miss, missReq)
	if miss.Code != 200 {
		t.Fatalf("stale validator = %d, want 200", miss.Code)
	}
}

func TestSuperMemoryMetaOnlyFiltersGeneratedTaskIndexHeaders(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantFound bool
	}{
		{name: "new Duomu generated header", body: taskIndexHeader + "\n(no open tasks)\n", wantFound: false},
		{name: "legacy Collie generated header", body: legacyTaskIndexHeader + "\n(no open tasks)\n", wantFound: false},
		{name: "handwritten task named index", body: "# 手写任务 index\n这是用户手写的任务。\n", wantFound: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp := newSummaryTestSuper(t)
			writeMemFixture(t, sp)
			indexPath := filepath.Join(sp.memDir(), taskIndexPath)
			if err := os.WriteFile(indexPath, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, endpoint := range []string{"/api/super/memory?meta=1", "/api/super/memory", "/api/super/memory?full=1"} {
				rec := memSummaryReq(t, sp, endpoint, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s = %d %s", endpoint, rec.Code, rec.Body.String())
				}
				var resp memSummaryResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("%s decode: %v", endpoint, err)
				}
				found := findMemFile(resp.Files, taskIndexPath) != nil
				if found != tc.wantFound {
					t.Errorf("%s found %s = %v, want %v", endpoint, taskIndexPath, found, tc.wantFound)
				}
			}
		})
	}
}

// The page names a card by the title the hub sends, whether or not the body
// came with it, so opening one never renames it.
func TestMemoryTitleIsTheSameWithAndWithoutTheBody(t *testing.T) {
	sp := newSummaryTestSuper(t)
	want := map[string]string{
		"tasks/heading.md": "二级标题",
		"tasks/code.md":    "",
		"notes/heading.md": "二级标题",
		"notes/code.md":    "",
	}
	for name := range want {
		body := "\n## 二级标题 ##\n正文\n"
		if strings.HasSuffix(name, "code.md") {
			body = "先看命令\n```sh\n# restart hub\n```\n"
		}
		p := filepath.Join(sp.memDir(), name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, _, _, _, err := sp.memSummaryFiles(false, false)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		title, ok := want[f.Name]
		if !ok {
			continue
		}
		seen++
		if f.Title != title || f.SummaryOnly != strings.HasPrefix(f.Name, "notes/") {
			t.Errorf("%s: title %q, summary only %v", f.Name, f.Title, f.SummaryOnly)
		}
	}
	if seen != len(want) {
		t.Fatalf("listed %d of %d files", seen, len(want))
	}
}
