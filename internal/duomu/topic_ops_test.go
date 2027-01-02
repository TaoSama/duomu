package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reorgFixture(t *testing.T) (*Super, time.Time) {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	if err := os.MkdirAll(sp.memDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Topic: "oldzone", Text: "cold original", At: now.Add(-2 * time.Hour),
			Re: &Quote{Entry: "e0", Who: "you", Text: "linked task"}},
		{ID: "e2", Role: "collie", Thread: mainThread, Topic: "oldzone", Text: "hot reply", At: now.Add(-time.Hour)},
		{ID: "e3", Role: "collie", Thread: mainThread, Topic: "otherzone", Text: "untouched", At: now},
	}
	sp.st.Workers = map[string]*Worker{
		"w1": {Name: "w1", Thread: mainThread, Topic: "oldzone", Task: "keep my task link", CreatedAt: now.Add(-time.Hour)},
		"w2": {Name: "w2", Thread: mainThread, Topic: "otherzone", Task: "stay put", CreatedAt: now},
	}
	sp.st.Timers = []*Timer{{ID: "m1", Thread: mainThread, Topic: "oldzone", Spec: "in 1h", Text: "follow up",
		Enabled: true, NextRun: now.Add(time.Hour)}}
	sp.st.Seq = 3
	if err := saveState(sp.db, sp.st, nil); err != nil {
		t.Fatal(err)
	}
	// e1 is cold: only its SQLite row remains in the working state.
	sp.st.Entries = sp.st.Entries[1:]
	return sp, now
}

func reorgScalar[T any](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var value T
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("query %s: %v", query, err)
	}
	return value
}

func reorgTopicOfEntry(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	row := loadEntryByID(db, id)
	if row == nil {
		t.Fatalf("entry %s missing", id)
	}
	return row.Topic
}

func TestTopicOrganizeMovesColdAndHotRowsAtomically(t *testing.T) {
	sp, _ := reorgFixture(t)
	taskPath := filepath.Join(sp.memDir(), "tasks", "keep.md")
	if err := os.MkdirAll(filepath.Dir(taskPath), 0o700); err != nil {
		t.Fatal(err)
	}
	taskBody := "# keep\n\nWorker w1, event #t48946, entry e1.\n"
	if err := os.WriteFile(taskPath, []byte(taskBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO task_followups(path,data) VALUES('tasks/keep.md','{"path":"tasks/keep.md","worker":"w1"}')`); err != nil {
		t.Fatal(err)
	}

	result, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "oldzone", To: "newzone"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Entries != 2 || result.Workers != 1 || result.Timers != 1 || result.DryRun {
		t.Fatalf("result = %+v", result)
	}
	for _, id := range []string{"e1", "e2"} {
		if got := reorgTopicOfEntry(t, sp.db, id); got != "newzone" {
			t.Fatalf("entry %s topic = %q", id, got)
		}
	}
	if got := reorgTopicOfEntry(t, sp.db, "e3"); got != "otherzone" {
		t.Fatalf("unrelated entry moved to %q", got)
	}
	if reorgScalar[string](t, sp.db, `SELECT data->>'$.re.entry' FROM entries WHERE id='e1'`) != "e0" {
		t.Fatal("event quote reference was not preserved")
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data->>'$.topic' FROM workers WHERE name='w1'`); got != "newzone" {
		t.Fatalf("w1 topic = %q", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data->>'$.topic' FROM workers WHERE name='w2'`); got != "otherzone" {
		t.Fatalf("w2 topic = %q", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data->>'$.topic' FROM timers WHERE id='m1'`); got != "newzone" {
		t.Fatalf("timer topic = %q", got)
	}
	if sp.st.Workers["w1"].Topic != "newzone" || sp.st.Workers["w2"].Topic != "otherzone" ||
		sp.st.Timers[0].Topic != "newzone" || sp.st.ChatRevision != 1 {
		t.Fatalf("live state was not published: %+v", sp.st)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT v FROM kv WHERE k='chat_revision'`); got != "1" {
		t.Fatalf("chat_revision = %q", got)
	}
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ChatRevision != 1 {
		t.Fatalf("reloaded chat_revision = %d", reloaded.ChatRevision)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_docs WHERE doc_id='entry:e1' AND title='newzone'`); got != 1 {
		t.Fatalf("cold entry search doc not reindexed: %d", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_docs WHERE doc_id='worker:w1' AND body LIKE '%newzone%'`); got != 1 {
		t.Fatalf("worker search doc not reindexed: %d", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_docs WHERE doc_id='topic:oldzone'`); got != 0 {
		t.Fatalf("old aggregate topic doc survived: %d", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_docs WHERE doc_id='topic:newzone'`); got != 1 {
		t.Fatalf("new aggregate topic doc missing: %d", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'oldzone'`); got != 0 {
		t.Fatalf("old topic still matches %d FTS rows", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH 'newzone'`); got < 4 {
		t.Fatalf("new topic FTS matches = %d, want entry, worker and topic docs", got)
	}
	body, err := os.ReadFile(taskPath)
	if err != nil || string(body) != taskBody {
		t.Fatalf("task file changed: %q, %v", body, err)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data FROM task_followups WHERE path='tasks/keep.md'`); got != `{"path":"tasks/keep.md","worker":"w1"}` {
		t.Fatalf("task follow-up changed: %s", got)
	}
}

func TestTopicOrganizeDryRunAndMissingIDsDoNotWrite(t *testing.T) {
	sp, _ := reorgFixture(t)
	before := reorgScalar[int](t, sp.db, `SELECT total_changes()`)
	preview, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "oldzone", To: "newzone", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Entries != 2 || preview.Workers != 1 || preview.Timers != 1 || !preview.DryRun {
		t.Fatalf("preview = %+v", preview)
	}
	if after := reorgScalar[int](t, sp.db, `SELECT total_changes()`); after != before {
		t.Fatalf("dry run wrote rows: total_changes %d -> %d", before, after)
	}
	if got := reorgTopicOfEntry(t, sp.db, "e1"); got != "oldzone" {
		t.Fatalf("dry run moved e1 to %q", got)
	}
	if sp.st.ChatRevision != 0 {
		t.Fatalf("dry run bumped revision to %d", sp.st.ChatRevision)
	}

	_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{To: "newzone",
		Entries: []string{"e1", "e999"}, Workers: []string{"missing-w"}, Timers: []string{"m999"}})
	if !errors.Is(err, errTopicTargetNotFound) || !strings.Contains(err.Error(), "e999") ||
		!strings.Contains(err.Error(), "missing-w") || !strings.Contains(err.Error(), "m999") {
		t.Fatalf("missing-ID error = %v", err)
	}
	if after := reorgScalar[int](t, sp.db, `SELECT total_changes()`); after != before {
		t.Fatalf("rejected request wrote rows: total_changes %d -> %d", before, after)
	}
}

func TestTopicOrganizeRollsBackWhenIndexWriteFails(t *testing.T) {
	sp, _ := reorgFixture(t)
	if _, err := sp.db.Exec(`CREATE TRIGGER fail_new_topic_doc BEFORE INSERT ON search_docs
		WHEN NEW.doc_id='topic:newzone' BEGIN SELECT RAISE(ABORT, 'forced index failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "oldzone", To: "newzone"}); err == nil {
		t.Fatal("expected forced index failure")
	}
	for _, id := range []string{"e1", "e2"} {
		if got := reorgTopicOfEntry(t, sp.db, id); got != "oldzone" {
			t.Fatalf("rolled back entry %s to %q", id, got)
		}
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data->>'$.topic' FROM workers WHERE name='w1'`); got != "oldzone" {
		t.Fatalf("rolled back worker topic = %q", got)
	}
	if got := reorgScalar[string](t, sp.db, `SELECT data->>'$.topic' FROM timers WHERE id='m1'`); got != "oldzone" {
		t.Fatalf("rolled back timer topic = %q", got)
	}
	if got := reorgScalar[int](t, sp.db, `SELECT COUNT(*) FROM kv WHERE k='chat_revision' AND v='1'`); got != 0 {
		t.Fatalf("rolled back revision row remains: %d", got)
	}
	if sp.st.Workers["w1"].Topic != "oldzone" || sp.st.Timers[0].Topic != "oldzone" || sp.st.ChatRevision != 0 {
		t.Fatal("failed transaction published partial live changes")
	}
}

func TestTopicHTTPAndCLI(t *testing.T) {
	sp, _ := reorgFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+topicListPath, sp.s.superTopicList)
	mux.HandleFunc("POST "+topicOrganizePath, sp.s.superTopicOrganize)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	call := func(method, path string, body any) ([]byte, error) {
		var reader *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			reader = bytes.NewReader(raw)
		} else {
			reader = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, srv.URL+path, reader)
		if err != nil {
			return nil, err
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		if _, err := out.ReadFrom(resp.Body); err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			return out.Bytes(), &reorgHTTPError{status: resp.StatusCode, body: out.String()}
		}
		return out.Bytes(), nil
	}

	var out, errOut bytes.Buffer
	if err := runTopicCLI([]string{"ls", "--limit=1"}, call, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "otherzone") || strings.Contains(out.String(), "oldzone") {
		t.Fatalf("topic ls limit output:\n%s", out.String())
	}
	out.Reset()
	if err := runTopicCLI([]string{"mv", "oldzone", "newzone", "--dry-run"}, call, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `Would update 2 entries, 1 workers, 1 timers to "newzone"`) {
		t.Fatalf("dry-run output = %q", out.String())
	}
	out.Reset()
	if err := runTopicCLI([]string{"set", "finalzone", "--entry", "e1,e2", "--worker=w1", "--timer", "m1", "--json"}, call, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var result topicOrganizeResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("json output %q: %v", out.String(), err)
	}
	if result.Entries != 2 || result.Workers != 1 || result.Timers != 1 || result.To != "finalzone" {
		t.Fatalf("set result = %+v", result)
	}
	if err := runTopicCLI([]string{"set", "x", "--entry", "e999"}, call, &out, &errOut); err == nil || !strings.Contains(err.Error(), "e999") {
		t.Fatalf("missing ID CLI error = %v", err)
	}
	if err := runTopicCLI([]string{"mv", "x", "y", "--dry-rnu"}, call, &out, &errOut); err == nil {
		t.Fatal("mistyped flag was accepted")
	}

	req := httptest.NewRequest(http.MethodPost, topicOrganizePath, strings.NewReader(`{"from":"x","to":"y","unknown":true}`))
	rec := httptest.NewRecorder()
	sp.s.superTopicOrganize(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d", rec.Code)
	}
}

type reorgHTTPError struct {
	status int
	body   string
}

func (e *reorgHTTPError) Error() string { return e.body }

func TestTopicCLIShowsTaskCount(t *testing.T) {
	call := func(method, path string, body any) ([]byte, error) {
		return json.Marshal(topicOrganizeResult{From: "old", To: "new", Entries: 1, Workers: 1, Timers: 0, Tasks: 2, DryRun: true})
	}
	var out, errOut bytes.Buffer
	if err := runTopicCLI([]string{"mv", "old", "new", "--dry-run"}, call, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, `Would update 1 entries, 1 workers, 0 timers, 2 tasks to "new"`) {
		t.Fatalf("cli preview = %q", got)
	}
}
