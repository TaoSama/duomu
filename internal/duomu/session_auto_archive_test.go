package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAutoArchiveDelayAndUndo(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = defaultState()
	c := autoArchiveCandidate{
		Key: "|claude|sample", Kind: "claude", Session: "sample", Cwd: "/project",
	}
	stopped := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	c.Stopped = stopped.UnixMilli()
	s.recordStopped(&Ended{Kind: c.Kind, Session: c.Session, Cwd: c.Cwd, Ended: stopped})
	safe := autoArchiveResult{Safe: true, ActivityAt: c.Stopped}
	apply := func(now time.Time, evidence autoArchiveResult) {
		t.Helper()
		if evidence.Safe {
			evidence.CheckedAt = now.UnixMilli()
		}
		if err := s.applyAutoArchiveCheck(t.Context(), c, evidence, now); err != nil {
			t.Fatal(err)
		}
	}
	read := func(group string) []sessionLifecycle {
		t.Helper()
		rows, _ := lifecyclePage(t, s, group, "", "")
		return rows
	}
	apply(stopped, safe)
	if len(read("archived")) != 0 {
		t.Fatal("the default-off setting archived a session")
	}
	if err := s.currentSuper().db.QueryRow(`SELECT count(*) FROM session_auto_archive`).Scan(&c.Verified); err != nil || c.Verified != 0 {
		t.Fatalf("default-off setting started a timer: %d %v", c.Verified, err)
	}
	s.currentSuper().st.Settings.AutoArchive = true
	apply(stopped, safe)
	c.Verified = stopped.UnixMilli()
	apply(stopped.Add(24*time.Hour-time.Second), safe)
	if len(read("archived")) != 0 {
		t.Fatal("archived before the default delay")
	}

	// An inconclusive probe at the deadline clears the previous timer.
	apply(stopped.Add(24*time.Hour), autoArchiveResult{})
	if len(read("archived")) != 0 {
		t.Fatal("archived when the machine was unconfirmed")
	}
	c.Verified = 0
	recovered := stopped.Add(25 * time.Hour)
	apply(recovered, safe)
	c.Verified = recovered.UnixMilli()
	// Transcript activity between probes restarts the delay.
	safe.ActivityAt = recovered.Add(2 * time.Hour).UnixMilli()
	apply(recovered.Add(24*time.Hour), safe)
	if len(read("archived")) != 0 {
		t.Fatal("archived despite newer transcript activity")
	}
	c.Verified = safe.ActivityAt
	apply(recovered.Add(26*time.Hour), safe)
	rows := read("archived")
	if len(rows) != 1 || rows[0].AutoReason != "stopped" {
		t.Fatalf("archive after the new deadline: %+v", rows)
	}

	w := httptest.NewRecorder()
	body, err := json.Marshal(map[string]any{
		"key": c.Key, "collie_archived": false, "expected_version": rows[0].Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.setMark(w, httptest.NewRequest(http.MethodPost, "/api/marks", strings.NewReader(string(body))))
	if w.Code != http.StatusOK || len(read("stopped")) != 1 {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	var after string
	if err := s.scanAutoArchives(t.Context(), &after, recovered.Add(50*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(read("archived")) != 0 {
		t.Fatal("automatically archived the same stopped session after undo")
	}
}

func TestAutoArchiveClosedTaskWaitsForStopAndDelay(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = defaultState()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	stopped := base.Add(2 * time.Hour)
	w := &Worker{Name: "worker", Kind: "claude", Session: "sample", CreatedAt: base}
	s.currentSuper().st.Workers = map[string]*Worker{w.Name: w}
	task := &TaskFollowup{Worker: w.Name, WorkerCreated: w.CreatedAt, ClosedAt: base.Add(time.Hour)}
	s.currentSuper().st.TaskFollowups = map[string]*TaskFollowup{"tasks/sample.md": task}
	s.currentSuper().st.Settings = Settings{AutoArchive: true, AutoArchiveHours: 1}
	var after string
	if err := s.scanAutoArchives(t.Context(), &after, stopped); err != nil {
		t.Fatal(err)
	}
	c := autoArchiveCandidate{
		Key: "|claude|sample", Kind: "claude", Session: w.Session, Stopped: stopped.UnixMilli(),
		Verified: stopped.UnixMilli(),
	}
	s.recordStopped(&Ended{Kind: c.Kind, Session: c.Session, Ended: stopped})
	apply := func(now time.Time) []sessionLifecycle {
		t.Helper()
		if err := s.applyAutoArchiveCheck(t.Context(), c, autoArchiveResult{Safe: true, ActivityAt: c.Stopped, CheckedAt: now.UnixMilli()}, now); err != nil {
			t.Fatal(err)
		}
		rows, _ := lifecyclePage(t, s, "archived", "", "")
		return rows
	}
	if rows := apply(stopped.Add(2 * time.Hour)); len(rows) != 0 {
		t.Fatalf("worker still active: %+v", rows)
	}
	w.Ended = true
	if rows := apply(stopped.Add(59 * time.Minute)); len(rows) != 0 {
		t.Fatalf("archived before the stop delay: %+v", rows)
	}
	if rows := apply(stopped.Add(time.Hour)); len(rows) != 1 || rows[0].AutoReason != "task_closed" {
		t.Fatalf("archive for a closed task: %+v", rows)
	}
}

func TestAutoArchiveChecksOnlyTheTargetNativeSession(t *testing.T) {
	s := lifecycleFixture(t)
	check := autoArchiveCheck{Kind: "codex", Session: "this-session"}
	root := s.codexHome()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, "sessions", "rollout-this-session.jsonl")
	native := filepath.Join(root, "archived_sessions", "rollout-this-session.jsonl")
	if s.autoArchiveNativeClear(t.Context(), check, native) {
		t.Fatal("an archived rollout was treated as eligible")
	}
	index := filepath.Join(root, "state_5.sqlite")
	db, err := sql.Open("sqlite", index)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = db.Exec(`CREATE TABLE threads(id TEXT PRIMARY KEY, archived INTEGER);
		INSERT INTO threads VALUES('this-session',0),('other-session',1)`)
	if err != nil {
		t.Fatal(err)
	}
	if !s.autoArchiveNativeClear(t.Context(), check, active) {
		t.Fatal("a different native archive made the session ineligible")
	}
	if _, err := db.Exec(`UPDATE threads SET archived=1 WHERE id='this-session'`); err != nil {
		t.Fatal(err)
	}
	if s.autoArchiveNativeClear(t.Context(), check, active) {
		t.Fatal("native archived flag was ignored")
	}
	if _, err := db.Exec(`DROP TABLE threads`); err != nil {
		t.Fatal(err)
	}
	if s.autoArchiveNativeClear(t.Context(), check, active) {
		t.Fatal("unreadable native metadata was treated as safe")
	}
	if !s.nativeInventory.at.IsZero() {
		t.Fatal("targeted check refreshed the sidebar inventory")
	}
}

func TestAutoArchiveProbeChecksClaudeProjectSchedulesAndLiveRegistration(t *testing.T) {
	s := lifecycleFixture(t)
	work := t.TempDir()
	config := filepath.Join(s.home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	bin := t.TempDir()
	write := func(path, contents string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "ps"), "#!/bin/sh\nexit 0\n", 0o700)
	t.Setenv("PATH", bin)
	s.herdr = newHerdr("", "test", s.home)
	s.herdr.local.conn.dial = newFakeHerdr(t).dial
	const session = "probe-session"
	check := autoArchiveCheck{Kind: "claude", Session: session, Cwd: work}
	write(filepath.Join(config, "projects", "example", session+".jsonl"), "{}", 0o600)
	schedule := filepath.Join(work, ".claude", "scheduled_tasks.json")
	write(schedule, `{"tasks":[{"createdBySessionId":"probe-session"}]}`, 0o600)
	if got := s.sessionAutoArchiveCheck(t.Context(), check); got.Safe {
		t.Fatalf("scheduled Claude session looked idle: %+v", got)
	}
	write(schedule, "{", 0o600)
	if got := s.sessionAutoArchiveCheck(t.Context(), check); got.Safe {
		t.Fatal("invalid schedules looked safe")
	}
	write(schedule, `{"tasks":[]}`, 0o600)
	reg := filepath.Join(config, "sessions", "process.json")
	write(reg, fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, os.Getpid(), session), 0o600)
	if got := s.sessionAutoArchiveCheck(t.Context(), check); got.Safe {
		t.Fatal("registered Claude session looked idle")
	}
	if err := os.Remove(reg); err != nil {
		t.Fatal(err)
	}
	if got := s.sessionAutoArchiveCheck(t.Context(), check); !got.Safe || got.CheckedAt < got.ActivityAt {
		t.Fatalf("eligible Claude session: %+v", got)
	}
}

func TestAutoArchiveRecognizesHerdrSessionPathsAndSymlinks(t *testing.T) {
	const id = "769a15bf-31d2-46ac-8b71-4f749c5ecd01"
	cwd := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	check := autoArchiveCheck{Kind: "codex", Session: id, Cwd: root}
	var agent Agent
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"agent_session":{"kind":"path","value":"/elsewhere/rollout-%s.jsonl"},"display_agent":"codex","cwd":"/elsewhere"}`, id)), &agent); err != nil {
		t.Fatal(err)
	}
	if !archiveAgentUncertain(check, []Agent{agent}) {
		t.Fatal("missed a running Codex with a matching rollout path")
	}
	agent.Session, agent.Cwd = nil, &alias
	if !archiveAgentUncertain(check, []Agent{agent}) {
		t.Fatal("missed running agent in a symlinked working directory")
	}
	missing := filepath.Join(cwd, "missing")
	agent.Cwd = &missing
	if !archiveAgentUncertain(check, []Agent{agent}) {
		t.Fatal("unreadable working directory was treated as safe")
	}
}

func TestAutoArchiveChecksAntigravityStatusAndPresence(t *testing.T) {
	s := lifecycleFixture(t)
	root := s.agyCLIHome()
	const id = "769a15bf-31d2-46ac-8b71-4f749c5ecd01"
	if err := os.MkdirAll(filepath.Join(root, "presence"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries(conversation_id TEXT,status TEXT,not_fully_idle INTEGER);
		INSERT INTO conversation_summaries VALUES(?, 'CASCADE_RUN_STATUS_RUNNING', 0)`, id); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		status  string
		pending int
		want    bool
	}{
		{"CASCADE_RUN_STATUS_RUNNING", 0, false},
		{"CASCADE_RUN_STATUS_IDLE", 1, false},
		{"unknown", 0, false},
		{"CASCADE_RUN_STATUS_IDLE", 0, true},
	} {
		if _, err := db.Exec(`UPDATE conversation_summaries SET status=?,not_fully_idle=?`, sample.status, sample.pending); err != nil {
			t.Fatal(err)
		}
		if present, idle := agyArchiveIndexIdle(t.Context(), root, id); idle != sample.want || sample.want && !present {
			t.Errorf("%+v: present=%v idle=%v", sample, present, idle)
		}
	}
	f, err := os.OpenFile(filepath.Join(root, "presence", id+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if s.confirmAgyArchiveIdle(t.Context(), id, nil) {
		t.Fatal("held Antigravity presence lock was ignored")
	}
}

func TestAutoArchiveProbeChecksCodexDesktopTurn(t *testing.T) {
	s := lifecycleFixture(t)
	work := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	s.herdr = newHerdr("", "test", s.home)
	s.herdr.local.conn.dial = newFakeHerdr(t).dial
	const id = "769a15bf-31d2-46ac-8b71-4f749c5ecd01"
	startFakeCodexDaemon(t, func(method string, _ json.RawMessage) (any, *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}) {
		if method != "thread/read" {
			t.Errorf("unexpected daemon method %s", method)
		}
		return map[string]any{"thread": map[string]any{"id": id, "status": map[string]any{"type": "notLoaded"}}}, nil
	})
	dir := filepath.Join(s.codexHome(), "sessions", "2026", "12", "02")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-test-"+id+".jsonl")

	if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := autoArchiveCheck{Kind: "codex", Session: id, Cwd: work}
	if got := s.sessionAutoArchiveCheck(t.Context(), check); got.Safe {
		t.Fatal("running desktop turn looked idle")
	}
	if err := os.WriteFile(path, []byte(`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.sessionAutoArchiveCheck(t.Context(), check); !got.Safe {
		t.Fatalf("completed turn did not become safe: %+v", got)
	}
}

func TestAutoArchiveRemoteEvidenceKeepsItsTimerAndTranslatesClock(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = defaultState()
	s.currentSuper().st.Settings.AutoArchive = true
	s.currentSuper().st.Settings.AutoArchiveHours = 1
	s.herdr = newHerdr("", "test", s.home)
	now := time.Now()
	stop := now.Add(-2 * time.Hour)
	const id, machine = "remote-session", "node"
	key := sessionKey(machine, "codex", id)
	s.recordStopped(&Ended{Kind: "codex", Machine: machine, Session: id, Ended: stop})
	if _, err := s.currentSuper().db.Exec(`INSERT INTO session_auto_archive(key,stopped,verified) VALUES(?,?,?)`, key, stop.UnixMilli(), stop.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := s.scanAutoArchives(t.Context(), &after, now); err != nil {
		t.Fatal(err)
	}
	var verified int64
	if err := s.currentSuper().db.QueryRow(`SELECT verified FROM session_auto_archive WHERE key=?`, key).Scan(&verified); err != nil || verified != stop.UnixMilli() {
		t.Fatalf("offline timer changed: %d %v", verified, err)
	}
	nodeNow := now.Add(-3 * time.Hour)
	s.herdr.attach(&Machine{ID: machine, Online: true, autoArchiveCheck: true, client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != autoArchiveCheckPath {
			t.Errorf("wrong node path %q", req.URL.Path)
		}
		w := httptest.NewRecorder()
		writeJSON(w, 200, autoArchiveResult{Safe: true, CheckedAt: nodeNow.UnixMilli(), ActivityAt: nodeNow.Add(-5 * time.Minute).UnixMilli()})
		return w.Result(), nil
	})}})
	if err := s.scanAutoArchives(t.Context(), &after, now); err != nil {
		t.Fatal(err)
	}
	var archived int64
	if err := s.currentSuper().db.QueryRow(`SELECT archived FROM session_lifecycle WHERE key=?`, key).Scan(&archived); err != nil || archived != 0 {
		t.Fatalf("recent activity on skewed node was archived: %d %v", archived, err)
	}
	if err := s.currentSuper().db.QueryRow(`SELECT verified FROM session_auto_archive WHERE key=?`, key).Scan(&verified); err != nil || verified < now.Add(-6*time.Minute).UnixMilli() {
		t.Fatalf("node activity wasn't translated to Hub clock: %d %v", verified, err)
	}
}
