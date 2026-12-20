package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func delegatedFixture(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDelegatedClaudeScopeAndNode(t *testing.T) {
	s, f, pane := chatServer(t, 0, "claude")
	s.home = t.TempDir()
	claude := filepath.Join(s.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	f.panes[pane].session = "parent"
	delegatedFixture(t, claude, "projects/demo/parent.jsonl",
		`{"type":"assistant","timestamp":"2026-12-20T11:00:00Z","message":{"content":[{"type":"tool_use","id":"call","name":"Agent","input":{"description":"Read the tests"}}]}}`+"\n"+
			`{"type":"user","toolUseResult":{"agentId":"abc","status":"failed"},"message":{"content":[{"type":"tool_result","tool_use_id":"call","is_error":true,"content":"Task failed"}]}}`+"\n")
	delegatedFixture(t, claude, "projects/demo/parent/subagents/agent-abc.jsonl",
		`{"type":"system","content":"fixture-hidden-system-prompt"}`+"\n"+
			`{"type":"assistant","message":{"content":[{"type":"thinking","text":"fixture-hidden-reasoning"},{"type":"text","text":"Visible test result"}]}}`+"\n")
	delegatedFixture(t, claude, "projects/demo/parent/subagents/workflows/review/journal.jsonl",
		`{"type":"started","key":"review","agentId":"abc","attempt":1}`+"\n")
	delegatedFixture(t, claude, "projects/demo/other/subagents/agent-outside.jsonl", "secret")
	api := s.NodeRoutes()
	h, _ := remoteNode(t, f, api, true)
	old, _ := remoteNode(t, f, http.NewServeMux(), true)
	hubMux := func(h *Herdr) http.Handler {
		hub := &Server{herdr: h, token: "test-token", sup: &Super{}}
		mux := http.NewServeMux()
		hub.machineRoutes(mux, func(fn http.HandlerFunc) http.Handler { return hub.auth(hub.routed(fn)) })
		return mux
	}
	hub := hubMux(h)
	check := func(handler http.Handler, path string, code int, authed bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if authed {
			r.Header.Set("Authorization", "Bearer test-token")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s returned %d, want %d: %s", path, w.Code, code, w.Body.String())
		}
		return w
	}
	base := "?pane=" + url.QueryEscape(pane+"@mac")
	check(hub, delegatedPath+base, 401, false)
	w := check(hub, delegatedPath+base+"&session=parent&kind=claude", 200, true)
	var list delegatedList
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Tasks) != 2 ||
		list.Tasks[0].ID != "workflow-review" || list.Tasks[1].Status != "failed" || !list.Tasks[1].HasLog {
		t.Fatalf("list: %s, %v", w.Body.String(), err)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("response can be cached")
	}
	raw := check(hub, delegatedLogPath+base+"&task=claude-abc", 200, true).Body.String()
	if !strings.Contains(raw, "Visible test result") || strings.Contains(raw, "fixture-hidden") {
		t.Fatalf("projection: %s", raw)
	}
	check(hub, delegatedLogPath+base+"&task=claude-outside", 404, true)
	check(hub, delegatedLogPath+base+"&task=..%2F..%2Fsecret", 400, true)
	check(hub, delegatedPath+base+"&session=other", 409, true)
	check(hub, delegatedPath+base+"&machine=other", 400, true)
	externalCache.Lock()
	oldRows, oldAt := externalCache.list, externalCache.at
	externalCache.list = []*External{{ID: "fixture-external", Kind: "claude", Session: "parent", Cwd: "/tmp", path: filepath.Join(claude, "projects/demo/parent.jsonl")}}
	externalCache.at = time.Now()
	externalCache.Unlock()
	t.Cleanup(func() {
		externalCache.Lock()
		externalCache.list, externalCache.at = oldRows, oldAt
		externalCache.Unlock()
	})
	external := check(hub, delegatedPath+"?external=fixture-external@mac&session=parent", 200, true)
	if !strings.Contains(external.Body.String(), "claude-abc") {
		t.Fatal(external.Body.String())
	}
	if w := check(hubMux(old), delegatedPath+base, 200, true); !strings.Contains(w.Body.String(), `"unsupported":true`) {
		t.Fatal(w.Body.String())
	}
	h.detach("mac", nil)
	check(hub, delegatedPath+base, 503, true)
}

func TestDelegatedLogCursorAndContainment(t *testing.T) {
	dir := t.TempDir()
	const child = "jobs/task-123.log"
	text := strings.Repeat("清", delegatedMaxTail) + "\n"
	file := delegatedFixture(t, dir, child, text)
	task := delegatedTask{root: dir, path: child, format: "text", Status: "running", HasLog: true}
	out, err := readDelegatedLog(context.Background(), url.Values{"tail": {"99999999"}}, task)
	if err != nil || !out.Truncated || len(out.Text) > delegatedMaxTail || !utf8.ValidString(out.Text) || out.Cursor != int64(len(text)) {
		t.Fatalf("invalid tail: len %d cursor %d %v", len(out.Text), out.Cursor, err)
	}
	query := url.Values{"cursor": {strconv.FormatInt(out.Cursor, 10)}, "bookmark": {out.Bookmark}}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("新增一行\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	out, err = readDelegatedLog(context.Background(), query, task)
	if err != nil || out.Mode != "append" || out.Text != "新增一行\n" {
		t.Fatalf("append %+v %v", out, err)
	}
	rotated := delegatedFixture(t, dir, "jobs/rotated.log", text+"新增一行\n")
	if err := os.Rename(rotated, file); err != nil {
		t.Fatal(err)
	}
	out, err = readDelegatedLog(context.Background(), query, task)
	if err != nil || out.Mode != "replace" {
		t.Fatalf("rotated inode kept old cursor: %+v %v", out, err)
	}
	delegatedFixture(t, dir, child, "replacement\n")
	out, err = readDelegatedLog(context.Background(), query, task)
	if err != nil || out.Mode != "replace" || out.Text != "replacement\n" {
		t.Fatalf("replacement %+v %v", out, err)
	}
	secret := delegatedFixture(t, t.TempDir(), "secret.log", "private content")
	if err := os.Symlink(secret, filepath.Join(dir, "outside.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "jobs"), filepath.Join(dir, "sibling")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"outside.log", "sibling/task-123.log", "../secret.log"} {
		task.path = path
		if _, err = readDelegatedLog(context.Background(), nil, task); err == nil {
			t.Fatalf("read linked or escaped path %s", path)
		}
	}
}

func TestDelegatedAgyChildrenAndCommands(t *testing.T) {
	s := &Server{home: t.TempDir()}
	root := s.agyCLIHome()
	delegatedFixture(t, root, "brain/parent/"+agyTranscriptRelPath,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"command":"npm test","Description":"Run the checks"}},{"name":"schedule","args":{}}]}`+"\n"+
			`{"type":"GENERIC","status":"DONE","content":"Background identifier task-123"}`+"\n"+
			`{"type":"GENERIC","status":"DONE","content":"Scheduled task-456"}`+"\n")
	delegatedFixture(t, root, "brain/parent/.system_generated/tasks/task-123.log", "process exited with code 137\n")
	delegatedFixture(t, root, "brain/parent/.system_generated/tasks/task-456.log", "timer\n")
	delegatedFixture(t, root, "brain/child/"+agyTranscriptRelPath, `{"type":"PLANNER_RESPONSE","content":"Checking dependencies"}`+"\n")
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT,title TEXT,status TEXT,last_modified_time TEXT,last_user_input_time TEXT,killed INT,parent_conversation_id TEXT);
	 INSERT INTO conversation_summaries VALUES ('child','Inspect dependencies','CASCADE_RUN_STATUS_RUNNING','2026-12-20T11:00:00Z','2026-12-20T10:59:00Z',0,'parent'),
	 ('absent','No transcript','CASCADE_RUN_STATUS_WAITING_FOR_APPROVAL',NULL,NULL,0,'parent'),
	 ('sibling','Another session','CASCADE_RUN_STATUS_RUNNING',NULL,NULL,0,'others');`)
	if err != nil {
		t.Fatal(err)
	}
	list := s.discoverDelegated(context.Background(), delegatedScope{kind: "agy", session: "parent"})
	if len(list.Tasks) != 3 || list.Tasks[0].ID != "subagent-absent" || list.Tasks[0].LogReason != "no_child_transcript" || !list.Tasks[1].HasLog ||
		list.Tasks[2].ID != "task-123" || list.Tasks[2].Status != "failed" || list.Tasks[2].Title != "Run the checks" {
		t.Fatalf("%+v", list)
	}
}

func TestDelegatedCodexSpawnAndInProcess(t *testing.T) {
	s := &Server{home: t.TempDir()}
	root := filepath.Join(s.home, ".codex")
	t.Setenv("CODEX_HOME", root)
	now := time.Now()
	dir := filepath.Join("sessions", now.Format("2006/01/02"))
	parent := delegatedFixture(t, root, filepath.Join(dir, "rollout-parent.jsonl"),
		`{"type":"session_meta","payload":{"id":"parent"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call","arguments":"{\"cmd\":\"pnpm test\"}"}}`+"\n"+
			`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call","output":"Process running with session ID 12345"}}`+"\n")
	child := delegatedFixture(t, root, filepath.Join(dir, "rollout-child.jsonl"),
		`{"type":"session_meta","payload":{"id":"child","source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent","agent_nickname":"Reviewer"}}}}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"turn_aborted"}}`+"\n")
	scope := delegatedScope{kind: "codex", session: "parent", path: parent}
	assert := func() {
		t.Helper()
		list := s.discoverDelegated(context.Background(), scope)
		if len(list.Tasks) != 2 || list.Tasks[0].ID != "exec-12345" || list.Tasks[0].LogReason != "in_process_no_log" ||
			list.Tasks[1].ID != "codex-child" || list.Tasks[1].Status != "failed" || !list.Tasks[1].HasLog {
			t.Fatalf("%+v", list)
		}
	}
	assert()
	db, err := sql.Open("sqlite", filepath.Join(root, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE threads (id TEXT,rollout_path TEXT,title TEXT,cwd TEXT,created_at INT,updated_at INT);
	  CREATE TABLE thread_spawn_edges (parent_thread_id TEXT,child_thread_id TEXT,status TEXT);`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO threads VALUES ('child',?,'Reviewer','',?,?);`, child, now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO thread_spawn_edges VALUES ('parent','child','open')`); err != nil {
		t.Fatal(err)
	}
	assert()
	if err := os.Remove(child); err != nil {
		t.Fatal(err)
	}
	compressRollout(t, child, `{"type":"session_meta","payload":{"id":"child"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Archived test result"}]}}
`)
	list := s.discoverDelegated(context.Background(), scope)
	if len(list.Tasks) != 2 || !list.Tasks[1].HasLog || !compressedCodex(list.Tasks[1].path, "codex") {
		t.Fatalf("%+v", list)
	}
	log, err := readDelegatedLog(context.Background(), nil, list.Tasks[1])
	if err != nil || !strings.Contains(log.Text, "Archived test result") {
		t.Fatalf("%+v %v", log, err)
	}
}
