package collie

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestClaudeCLIRowsSkipSDKCLIAndKeepHeadlessResumed(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	proj := filepath.Join(claude, "projects", "-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(id, body string, mtime time.Time) {
		p := filepath.Join(proj, id+".jsonl")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	// Newer one-shot sdk-cli reviews must be skipped and must not crowd out user sessions.
	for i := range desktopMax + 3 {
		id := fmt.Sprintf("10000000-0000-0000-0000-%012d", i)
		write(id, `{"type":"user","entrypoint":"sdk-cli","cwd":"/work","timestamp":"2026-12-15T12:00:00Z","message":{"role":"user","content":"你是独立评审人，请评审当前分支"}}`+"\n",
			now.Add(-time.Duration(i)*time.Second))
	}
	// Interactive user session later resumed via headless `claude -p` (sdk-cli on turn 2) must stay.
	const resumedID = "30000000-0000-0000-0000-000000000001"
	write(resumedID,
		`{"type":"user","entrypoint":"cli","cwd":"/work","timestamp":"2026-12-15T10:00:00Z","message":{"role":"user","content":"帮我看下线上慢查询"}}`+"\n"+
			`{"type":"user","entrypoint":"sdk-cli","cwd":"/work","timestamp":"2026-12-15T10:05:00Z","message":{"role":"user","content":"继续排查"}}`+"\n",
		now.Add(-2*time.Minute))

	s := &Server{home: home}
	rows := s.claudeCLIRows(nil)
	if len(rows) != 1 || rows[0].session != resumedID {
		t.Fatalf("claudeCLIRows = %+v, want only interactive session %s", rows, resumedID)
	}
}

func TestFilterExternalClaudeRegsSkipsHerdrAndSDKCLI(t *testing.T) {
	ps := map[int]*proc{
		1:   {pid: 1, ppid: 0, name: "init"},
		10:  {pid: 10, ppid: 1, name: "herdr-server"},
		11:  {pid: 11, ppid: 10, name: "zsh"},
		12:  {pid: 12, ppid: 11, name: "claude"}, // interactive claude inside herdr
		13:  {pid: 13, ppid: 11, name: "claude"}, // claude -p review inside herdr
		20:  {pid: 20, ppid: 1, name: "tmux"},
		21:  {pid: 21, ppid: 20, name: "claude"}, // real external interactive CLI
		22:  {pid: 22, ppid: 20, name: "claude"}, // headless follow-up on user session
		30:  {pid: 30, ppid: 1, name: "Claude"},
		31:  {pid: 31, ppid: 30, name: "claude"}, // Claude Desktop
	}
	regs := map[int]*claudeReg{
		12: {PID: 12, SessionID: "herdr-interactive", Entrypoint: "cli", Status: "busy"},
		13: {PID: 13, SessionID: "herdr-review", Entrypoint: "sdk-cli", Status: "busy"},
		21: {PID: 21, SessionID: "user-external", Entrypoint: "cli", Status: "busy"},
		22: {PID: 22, SessionID: "user-headless", Entrypoint: "sdk-cli", Status: "busy"},
		31: {PID: 31, SessionID: "user-desktop", Entrypoint: "claude-desktop", Status: "idle"},
	}
	listed := map[string]*External{}
	headless := func(sess string) bool { return sess == "user-headless" }

	kept := filterExternalClaudeRegs(ps, regs, listed, headless)

	if _, ok := kept[12]; ok {
		t.Errorf("herdr interactive registration must be excluded from desktopRegs")
	}
	if _, ok := listed["herdr-interactive"]; !ok {
		t.Errorf("herdr interactive session must be recorded in listed")
	}
	if _, ok := kept[13]; ok {
		t.Errorf("herdr sdk-cli registration must be excluded from desktopRegs")
	}
	if _, ok := listed["herdr-review"]; !ok {
		t.Errorf("herdr sdk-cli review session must be recorded in listed")
	}
	if _, ok := kept[22]; ok {
		t.Errorf("headless sdk-cli registration must not be joined via desktopRegs")
	}
	if _, ok := listed["user-headless"]; ok {
		t.Errorf("active user headless follow-up must not be hidden via listed")
	}
	if _, ok := kept[21]; !ok {
		t.Errorf("external interactive CLI registration must be kept")
	}
	if _, ok := kept[31]; !ok {
		t.Errorf("Claude Desktop registration must be kept")
	}
}

func TestAgyDesktopRowsSkipCollieWorkersBeforeCap(t *testing.T) {
	home := t.TempDir()
	cliHome := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cliHome, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(cliHome, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		preview TEXT,
		workspace_uris TEXT,
		status TEXT,
		not_fully_idle INTEGER,
		last_modified_time TEXT,
		last_user_input_time TEXT,
		nesting_depth INTEGER,
		killed INTEGER,
		step_count INTEGER,
		source TEXT
	)`); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(id, firstUser string) {
		p := filepath.Join(cliHome, "brain", id, agyTranscriptRelPath)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		rec, _ := json.Marshal(map[string]any{
			"type":       "USER_INPUT",
			"content":    "<USER_REQUEST>\n" + firstUser + "\n</USER_REQUEST>",
			"created_at": "2026-12-15T12:00:00Z",
		})
		if err := os.WriteFile(p, append(rec, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	// Insert desktopMax+5 newer Collie workers with AI-generated summary titles.
	for i := range desktopMax + 5 {
		id := fmt.Sprintf("worker-agy-%02d", i)
		ts := base.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, '', '["file:///work"]', 'CASCADE_RUN_STATUS_IDLE', 0, ?, ?, 0, 0, 5, '')`,
			id, fmt.Sprintf("AI Summary Title %d", i), ts, ts); err != nil {
			t.Fatal(err)
		}
		writeTranscript(id, "[collie] 1 new event\n\n#t1 · chat:main · system\n  You are worker \"w\", managed by Collie")
	}
	// Insert desktopMax+2 older real user conversations.
	for i := range desktopMax + 2 {
		id := fmt.Sprintf("user-agy-%02d", i)
		ts := base.Add(-time.Hour - time.Duration(i)*time.Second).Format(time.RFC3339)
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, '', '["file:///work"]', 'CASCADE_RUN_STATUS_IDLE', 0, ?, ?, 0, 0, 3, '')`,
			id, fmt.Sprintf("User Summary %d", i), ts, ts); err != nil {
			t.Fatal(err)
		}
		writeTranscript(id, "帮我分析一下构建耗时")
	}

	s := &Server{home: home}
	rows := s.agyDesktopRows()
	if len(rows) != desktopMax {
		t.Fatalf("agyDesktopRows len = %d, want %d", len(rows), desktopMax)
	}
	for _, r := range rows {
		if r.session[:5] != "user-" {
			t.Fatalf("unexpected non-user agy row leaked: %+v", r)
		}
	}
}

func TestFilterCollieExternalOnHub(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	h := &Herdr{located: map[agentLocation]string{}}
	sp := &Super{
		db: db,
		st: &State{
			Workers: map[string]*Worker{
				"active-w":  {Name: "active-w", Session: "sess-active-worker", PaneID: "w1:p1@node-a"},
				"starting":  {Name: "starting", Session: "", PaneID: "w2:p1@node-a"},
				"larkx-dm":  {Name: "larkx-dm", Session: "sess-larkx", Ended: true, Conv: "larkx:oc_1"},
				"ended-agy": {Name: "ended-agy", Session: "sess-ended-agy", Ended: true},
			},
		},
	}
	s := &Server{herdr: h, sup: sp}
	sp.s = s
	sp.mu.Lock()
	sp.saveRouterLaunchLocked(routerLaunch{Machine: "node-b"})
	h.located[agentLocation{sp.routerAgentLocked(), "node-b", sp.routerCwd("node-b")}] = "w0:p1@node-b"
	sp.mu.Unlock()
	s.seen.entries = map[string]*seenPaneState{
		"w2:p1@node-a": {Pane: "w2:p1@node-a", Session: "sess-starting-worker"},
		"w0:p1@node-b": {Pane: "w0:p1@node-b", Session: "sess-router-live"},
	}
	s.seen.loaded = true

	// Persist an owned row in session_lifecycle (simulating a worker evicted from Workers/history).
	if _, err := db.Exec(`INSERT INTO session_lifecycle(key,id,machine,kind,session,owned) VALUES(?,?,?,?,?,1)`,
		sessionKey("node-a", "claude", "sess-lifecycle-owned"), "lc-1", "node-a", "claude", "sess-lifecycle-owned"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_lifecycle(key,id,machine,kind,session,owned) VALUES(?,?,?,?,?,0)`,
		sessionKey("node-a", "claude", "sess-user-normal"), "lc-2", "node-a", "claude", "sess-user-normal"); err != nil {
		t.Fatal(err)
	}

	isRouter := true
	history.Lock()
	prevList, prevLoaded := history.list, history.loaded
	history.list = []*Ended{
		{ID: "h1", Kind: "claude", Session: "sess-history-router", IsRouter: &isRouter},
		{ID: "h2", Kind: "codex", Session: "sess-history-worker", WorkerOwned: true},
		{ID: "h3", Kind: "claude", Session: "sess-user-ended", WorkerOwned: false},
	}
	history.loaded = true
	history.Unlock()
	defer func() {
		history.Lock()
		history.list, history.loaded = prevList, prevLoaded
		history.Unlock()
	}()

	input := []*External{
		{ID: "ag-1", Kind: "agy", Machine: "node-a", Session: "sess-active-worker", Title: "AI Summary"},
		{ID: "ag-2", Kind: "agy", Machine: "node-a", Session: "sess-starting-worker", Title: "AI Summary"},
		{ID: "cc-3", Kind: "claude", Machine: "node-a", Session: "sess-larkx", Title: "今日会议安排"},
		{ID: "ag-4", Kind: "agy", Machine: "node-a", Session: "sess-ended-agy", Title: "Group Models"},
		{ID: "cc-5", Kind: "claude", Machine: "node-b", Session: "sess-router-live", Title: "Collie"},
		{ID: "cc-6", Kind: "claude", Machine: "node-b", Session: "sess-history-router", Title: "Old Router"},
		{ID: "cx-7", Kind: "codex", Machine: "node-a", Session: "sess-history-worker", Title: "Renamed Worker"},
		{ID: "cc-8", Kind: "claude", Machine: "node-a", Session: "sess-lifecycle-owned", Title: "Archived Worker"},
		{ID: "cc-ok1", Kind: "claude", Machine: "node-a", Session: "sess-user-normal", Title: "排查慢查询"},
		{ID: "cc-ok2", Kind: "claude", Machine: "node-a", Session: "sess-user-ended", Title: "个人重构"},
	}

	got := s.filterCollieExternal(input)
	if len(got) != 2 || got[0].ID != "cc-ok1" || got[1].ID != "cc-ok2" {
		t.Fatalf("filterCollieExternal kept %+v, want only cc-ok1 and cc-ok2", got)
	}
}

func TestListExternalEndpointFiltersCollieSessionsOnHub(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	proj := filepath.Join(claude, "projects", "-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		workerSess = "40000000-0000-0000-0000-000000000001"
		userSess   = "40000000-0000-0000-0000-000000000002"
	)
	for id, text := range map[string]string{
		workerSess: "已被重命名的 worker 任务",
		userSess:   "用户自己在终端开的会话",
	} {
		line := fmt.Sprintf(`{"type":"user","entrypoint":"cli","cwd":"/work","timestamp":"2026-12-15T12:00:00Z","message":{"role":"user","content":%q}}`+"\n", text)
		if err := os.WriteFile(filepath.Join(proj, id+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	s := &Server{
		home:  home,
		herdr: newHerdr(filepath.Join(t.TempDir(), "missing.sock"), "hub", home),
		sup: &Super{
			db: db,
			st: &State{
				Workers: map[string]*Worker{
					"w-local": {Name: "w-local", Session: workerSess, Ended: true},
				},
			},
		},
	}
	origProcs := listExternalProcs
	listExternalProcs = func() (map[int]*proc, error) { return map[int]*proc{}, nil }
	defer func() {
		listExternalProcs = origProcs
		forgetExternal()
		forgetDesktopRows()
	}()
	forgetExternal()
	forgetDesktopRows()

	rec := httptest.NewRecorder()
	s.listExternal(rec, httptest.NewRequest(http.MethodGet, "/api/external", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/external = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Sessions []*External `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /api/external: %v", err)
	}
	if len(resp.Sessions) != 1 || resp.Sessions[0].Session != userSess {
		t.Fatalf("GET /api/external sessions = %+v, want only user session %s", resp.Sessions, userSess)
	}
}

func makeAgyRawSummary(mode uint64) []byte {
	var meta []byte
	meta = binary.AppendUvarint(meta, (18<<3)|2)
	proj := "default-cli-project"
	meta = binary.AppendUvarint(meta, uint64(len(proj)))
	meta = append(meta, proj...)
	if mode != 0 {
		meta = binary.AppendUvarint(meta, (25<<3)|0)
		meta = binary.AppendUvarint(meta, mode)
	}
	var raw []byte
	raw = binary.AppendUvarint(raw, (17<<3)|2)
	raw = binary.AppendUvarint(raw, uint64(len(meta)))
	raw = append(raw, meta...)
	return raw
}

func TestAgyRawSummaryPrintModeEdgeCases(t *testing.T) {
	if agyRawSummaryPrintMode(nil) {
		t.Error("nil raw_summary must not be treated as print mode")
	}
	if agyRawSummaryPrintMode([]byte{0xff, 0xff}) {
		t.Error("truncated varint must not be treated as print mode")
	}
	if agyRawSummaryPrintMode(makeAgyRawSummary(1)) {
		t.Error("interactive mode (25=1) must not be treated as print mode")
	}
	if agyRawSummaryPrintMode(makeAgyRawSummary(0)) {
		t.Error("missing field 25 must not be treated as print mode")
	}
	if !agyRawSummaryPrintMode(makeAgyRawSummary(2)) {
		t.Error("print mode (25=2) must be detected")
	}
	// Top-level field 25=2 outside field 17 must not match.
	var topOnly []byte
	topOnly = binary.AppendUvarint(topOnly, (25<<3)|0)
	topOnly = binary.AppendUvarint(topOnly, 2)
	if agyRawSummaryPrintMode(topOnly) {
		t.Error("top-level field 25 outside field 17 must not match")
	}
}

func TestAgyDesktopRowsSkipPrintModeBeforeCap(t *testing.T) {
	home := t.TempDir()
	cliHome := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cliHome, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(cliHome, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		preview TEXT,
		workspace_uris TEXT,
		status TEXT,
		not_fully_idle INTEGER,
		last_modified_time TEXT,
		last_user_input_time TEXT,
		nesting_depth INTEGER,
		killed INTEGER,
		step_count INTEGER,
		source TEXT,
		raw_summary BLOB
	)`); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(id, firstUser string) {
		p := filepath.Join(cliHome, "brain", id, agyTranscriptRelPath)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		rec, _ := json.Marshal(map[string]any{
			"type":       "USER_INPUT",
			"content":    "<USER_REQUEST>\n" + firstUser + "\n</USER_REQUEST>",
			"created_at": "2026-12-15T12:00:00Z",
		})
		if err := os.WriteFile(p, append(rec, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	base := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	// Insert desktopMax+3 newer print-mode (agy -p) review runs.
	for i := range desktopMax + 3 {
		id := fmt.Sprintf("print-agy-%02d", i)
		ts := base.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, '', '独立评审任务', '["file:///work"]', 'CASCADE_RUN_STATUS_IDLE', 0, ?, ?, 0, 0, 4, '', ?)`,
			id, ts, ts, makeAgyRawSummary(2)); err != nil {
			t.Fatal(err)
		}
		writeTranscript(id, "你是评审，我是作者")
	}
	// Insert one interactive (mode=1) and one legacy row (NULL raw_summary).
	for i, spec := range []struct {
		id  string
		raw any
	}{
		{"user-interactive", makeAgyRawSummary(1)},
		{"user-legacy-null", nil},
	} {
		ts := base.Add(-time.Hour - time.Duration(i)*time.Second).Format(time.RFC3339)
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, '', '["file:///work"]', 'CASCADE_RUN_STATUS_IDLE', 0, ?, ?, 0, 0, 4, '', ?)`,
			spec.id, "User Task "+spec.id, ts, ts, spec.raw); err != nil {
			t.Fatal(err)
		}
		writeTranscript(spec.id, "帮我看下构建日志")
	}

	s := &Server{home: home}
	// Mark one print-mode row as actively running a Collie headless turn so the
	// !s.headless.running(id) guard is also exercised.
	s.headless.mu.Lock()
	s.headless.slots = map[string]*headlessSlot{"print-agy-00": {running: true}}
	s.headless.mu.Unlock()
	rows := s.agyDesktopRows()
	if len(rows) != 3 || rows[0].session != "print-agy-00" || rows[1].session != "user-interactive" || rows[2].session != "user-legacy-null" {
		t.Fatalf("agyDesktopRows = %+v, want print-agy-00 (active headless), user-interactive and user-legacy-null", rows)
	}
}

func TestHasAgentAncestor(t *testing.T) {
	ps := map[int]*proc{
		1:  {pid: 1, ppid: 0, name: "init"},
		10: {pid: 10, ppid: 1, name: "herdr-server"},
		11: {pid: 11, ppid: 10, name: "zsh"},
		12: {pid: 12, ppid: 11, name: "agy"},    // top-level worker
		13: {pid: 13, ppid: 12, name: "bash"},   // worker tool shell
		14: {pid: 14, ppid: 13, name: "agy"},    // child agy spawned by agy worker
		20: {pid: 20, ppid: 11, name: "claude"}, // top-level claude worker
		21: {pid: 21, ppid: 20, name: "bash"},
		22: {pid: 22, ppid: 21, name: "agy"}, // child agy spawned by claude worker
	}
	if hasAgentAncestor(ps, ps[12]) {
		t.Error("top-level worker agy must not report an agent ancestor")
	}
	if !hasAgentAncestor(ps, ps[14]) {
		t.Error("child agy under agy worker must report an agent ancestor")
	}
	if !hasAgentAncestor(ps, ps[22]) {
		t.Error("child agy under claude worker must report an agent ancestor")
	}
}

func TestRecordHerdrAgyListedHidesNestedChildFromDesktopSessions(t *testing.T) {
	home := t.TempDir()
	cliHome := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(cliHome, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(cliHome, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		title TEXT,
		preview TEXT,
		workspace_uris TEXT,
		status TEXT,
		not_fully_idle INTEGER,
		last_modified_time TEXT,
		last_user_input_time TEXT,
		nesting_depth INTEGER,
		killed INTEGER,
		step_count INTEGER,
		source TEXT,
		raw_summary BLOB
	)`); err != nil {
		t.Fatal(err)
	}
	const (
		nestedID = "50000000-0000-0000-0000-000000000001"
		userID   = "50000000-0000-0000-0000-000000000002"
	)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, id := range []string{nestedID, userID} {
		p := filepath.Join(cliHome, "brain", id, agyTranscriptRelPath)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"type":"USER_INPUT","content":"<USER_REQUEST>\nhello\n</USER_REQUEST>"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, '', '["file:///work"]', 'CASCADE_RUN_STATUS_RUNNING', 0, ?, ?, 0, 0, 3, '', ?)`,
			id, "Task "+id, now, now, makeAgyRawSummary(1)); err != nil {
			t.Fatal(err)
		}
	}

	listed := map[string]*External{}
	herdrAgy := []*proc{{pid: 42, ppid: 41, name: "agy"}}
	recordHerdrAgyListed(herdrAgy, map[int][]int{42: {43}}, listed, func(pid int, kids []int) string {
		if pid == 42 && len(kids) == 1 && kids[0] == 43 {
			return nestedID
		}
		return ""
	})

	forgetDesktopRows()
	defer forgetDesktopRows()
	s := &Server{home: home}
	got := s.desktopSessions(nil, listed, time.Now())
	if len(got) != 1 || got[0].Session != userID {
		t.Fatalf("desktopSessions = %+v, want only external user session %s", got, userID)
	}
}
