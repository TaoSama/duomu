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
	"sync/atomic"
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
	physical, logical := delegatedLinkedHome(t)
	s.home = logical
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
	hubMux := func(h *Herdr, private string) http.Handler {
		hub := withTestSuper(&Server{herdr: h, token: "test-token"}, &Super{privateAskPane: private})
		mux := http.NewServeMux()
		hub.machineRoutes(mux, func(fn http.HandlerFunc) http.Handler { return hub.auth(hub.routed(fn)) })
		return mux
	}
	hub := hubMux(h, "")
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
	for range 4 {
		check(hub, delegatedLogPath+base+"&task=claude-abc", 200, true)
	}
	if got := f.count("pane.process_info"); got != 1 {
		t.Fatalf("repeated log reads rediscovered the pane %d times", got)
	}
	private := hubMux(h, join(pane, "mac"))
	before := f.count("agent.get")
	for _, query := range []string{base, "?pane=" + url.QueryEscape(pane) + "&machine=mac"} {
		check(private, delegatedPath+query, 404, true)
		check(private, delegatedLogPath+query+"&task=claude-abc", 404, true)
	}
	if got := f.count("agent.get"); got != before {
		t.Fatalf("private pane request reached the node: %d additional calls", got-before)
	}
	check(hub, delegatedLogPath+base+"&task=claude-outside", 404, true)
	check(hub, delegatedLogPath+base+"&task=..%2F..%2Fsecret", 400, true)
	check(hub, delegatedPath+base+"&session=other", 409, true)
	check(hub, delegatedPath+base+"&machine=other", 400, true)
	externalCache.Lock()
	oldRows, oldAt := externalCache.list, externalCache.at
	externalCache.list = []*External{{ID: "fixture-external", Kind: "claude", Session: "parent", Cwd: "/tmp", path: filepath.Join(physical, ".claude/projects/demo/parent.jsonl")}}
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
	externalLog := check(hub, delegatedLogPath+"?external=fixture-external@mac&session=parent&task=claude-abc", 200, true)
	if !strings.Contains(externalLog.Body.String(), "Visible test result") {
		t.Fatal(externalLog.Body.String())
	}
	if rel := delegatedRelative(filepath.Join(physical, ".claude"), filepath.Join(claude, "projects/demo/parent.jsonl")); rel != filepath.Join("projects", "demo", "parent.jsonl") {
		t.Fatalf("reverse home spelling: %q", rel)
	}
	if w := check(hubMux(old, ""), delegatedPath+base, 200, true); !strings.Contains(w.Body.String(), `"unsupported":true`) {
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
	delegatedFixture(t, root, "brain/parent/.system_generated/tasks/task-789.log", "previous check: exit code 137\nprocess exited with code 0\n")
	childPath := delegatedFixture(t, root, "brain/child/"+agyTranscriptRelPath, `{"type":"PLANNER_RESPONSE","content":"Checking dependencies"}`+"\n")
	at := time.Date(2026, 12, 20, 10, 59, 0, 0, time.UTC)
	if err := os.Chtimes(childPath, at, at); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT,title TEXT,status TEXT,last_modified_time TEXT,last_user_input_time TEXT,killed INT,parent_conversation_id TEXT);
	 INSERT INTO conversation_summaries VALUES ('child','Inspect dependencies','CASCADE_RUN_STATUS_RUNNING','2026-12-20 11:00:00','2026-12-20 10:59:00',0,'parent'),
	 ('absent','No transcript','CASCADE_RUN_STATUS_WAITING_FOR_APPROVAL',NULL,NULL,0,'parent'),
	 ('sibling','Another session','CASCADE_RUN_STATUS_RUNNING',NULL,NULL,0,'others');`)
	if err != nil {
		t.Fatal(err)
	}
	list := s.discoverDelegated(context.Background(), delegatedScope{kind: "agy", session: "parent"})
	if len(list.Tasks) != 4 || list.Tasks[0].ID != "subagent-absent" || list.Tasks[0].LogReason != "no_child_transcript" || !list.Tasks[1].HasLog ||
		!list.Tasks[1].Updated.Equal(at.Add(time.Minute)) || list.Tasks[2].ID != "task-123" || list.Tasks[2].Status != "failed" ||
		list.Tasks[2].Title != "Run the checks" || list.Tasks[3].ID != "task-789" || list.Tasks[3].Status != "done" {
		t.Fatalf("%+v", list)
	}
}

func TestDelegatedCodexSpawnAndInProcess(t *testing.T) {
	physical, logical := delegatedLinkedHome(t)
	s := &Server{home: logical}
	root := filepath.Join(physical, ".codex")
	t.Setenv("CODEX_HOME", filepath.Join(logical, ".codex"))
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
	if _, err := db.Exec(`INSERT INTO threads VALUES ('unwritten',NULL,'Pending','',?,?);
	  INSERT INTO thread_spawn_edges VALUES ('parent','unwritten',NULL);`, now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}
	indexed := s.discoverDelegated(context.Background(), scope)
	pending := delegatedTaskAt(indexed, "codex-unwritten")
	if pending == nil || pending.HasLog || pending.LogReason != "log_pending" {
		t.Fatalf("NULL rollout metadata: %+v", indexed)
	}
	log, err := readDelegatedLog(context.Background(), nil, list.Tasks[1])
	if err != nil || !strings.Contains(log.Text, "Archived test result") {
		t.Fatalf("%+v %v", log, err)
	}
}

func delegatedLinkedHome(t *testing.T) (physical, logical string) {
	t.Helper()
	physical = realDir(t.TempDir())
	logical = filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(physical, logical); err != nil {
		t.Fatal(err)
	}
	return physical, logical
}

func TestDelegatedRefreshIsSharedAndNonBlocking(t *testing.T) {
	cache := &delegatedCache{}
	var scans atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	})
	scan := func(ctx context.Context, _ delegatedScope) delegatedList {
		if scans.Add(1) == 1 {
			close(started)
			select {
			case <-finish:
			case <-ctx.Done():
			}
		}
		return delegatedList{Rev: "snapshot"}
	}
	scope := delegatedScope{kind: "claude", session: "parent"}
	list, ready := cache.request(scope, scan, false)
	if list.Rev != "" || ready == nil {
		t.Fatalf("snapshot %+v refresh %v", list, ready)
	}
	<-started
	for range 4 {
		if _, r := cache.request(scope, scan, false); r != ready {
			t.Fatal("parallel reader did not share refresh")
		}
	}
	close(finish)
	<-ready
	if got, r := cache.request(scope, scan, false); got.Rev != "snapshot" || r != nil || scans.Load() != 1 {
		t.Fatalf("warm cache: %+v scans=%d", got, scans.Load())
	}
	_, ready = cache.request(scope, scan, true)
	<-ready
	if _, r := cache.request(scope, scan, true); r != nil || scans.Load() != 2 {
		t.Fatal("repeated task misses restarted discovery")
	}
}

func TestDelegatedUnchangedParentAndProcessesReuseCache(t *testing.T) {
	dir := t.TempDir()
	delegatedFixture(t, dir, "parent.jsonl", "first\n")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var memo delegatedParentCache[string]
	parses := 0
	parse := func(b []byte, _ time.Time) string { parses++; return string(b) }
	for range 4 {
		if got := memo.read(root, "parent.jsonl", parse); got != "first\n" {
			t.Fatalf("parsed: %q", got)
		}
	}
	delegatedFixture(t, dir, "parent.jsonl", "larger second record\n")
	if got := memo.read(root, "parent.jsonl", parse); got != "larger second record\n" || parses != 2 {
		t.Fatalf("after append: %q, parses=%d", got, parses)
	}
	replacement := delegatedFixture(t, dir, "replacement.jsonl", "another same-length!\n")
	old, err := os.Stat(filepath.Join(dir, "parent.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(replacement, old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(replacement, filepath.Join(dir, "parent.jsonl")); err != nil {
		t.Fatal(err)
	}
	if got := memo.read(root, "parent.jsonl", parse); got != "another same-length!\n" || parses != 3 {
		t.Fatalf("after rotation: %q, parses=%d", got, parses)
	}
	var processes delegatedProcessCache
	calls := 0
	scan := func(context.Context) (map[int]*proc, error) {
		calls++
		return map[int]*proc{42: {pid: 42}}, nil
	}
	for range 4 {
		if result, _ := processes.snapshot(context.Background(), scan); result[42] == nil {
			t.Fatal("missing warm process snapshot")
		}
	}
	if calls != 1 {
		t.Fatalf("process scans=%d", calls)
	}
	processes.scanned = time.Now().Add(-delegatedProcessTTL)
	processes.snapshot(context.Background(), scan)
	if calls != 2 {
		t.Fatalf("expired process scans=%d", calls)
	}
}

func TestDelegatedLogScopeReusesConfirmedAgyProcess(t *testing.T) {
	s, f, pane := chatServer(t, 0, "agy")
	f.panes[pane].foregroundPID = 2000000000 // a herdr fixture, absent from the OS process table
	f.panes[pane].foregroundName = "agy"
	s.agy.byPane = map[string]agyBinding{
		pane: {pid: 2000000000, sessionID: "parent", checked: time.Now()},
	}
	q := url.Values{"pane": {pane}, "kind": {"agy"}, "session": {"parent"}}
	scope, status := s.resolveDelegated(context.Background(), q)
	if status != http.StatusOK || scope.session != "parent" {
		t.Fatalf("confirmed process: %d %+v", status, scope)
	}
	f.mu.Lock()
	f.panes[pane].foregroundPID--
	f.mu.Unlock()
	if _, status := s.resolveDelegated(context.Background(), q); status != http.StatusConflict {
		t.Fatalf("different foreground accepted old session: %d", status)
	}
}
