package duomu

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Only a pane explicitly launched as a new session by the user is fresh until
// it is seen running or done, has context in use, or receives a message through
// the hub. Observed non-user panes (workers, extension agents, external panes)
// and panes already present at first sync are never fresh. Each answer survives
// a hub restart.
func TestSeenFreshPaneLifecycle(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	newSP := func() *seenPanes {
		sp := &seenPanes{now: func() time.Time { return now }}
		sp.attachDB(db)
		return sp
	}
	sp := newSP()
	idle := seenRound{HasAgent: true}
	sp.observe("old", "idle", idle)
	sp.finishSync(map[string]bool{"old": true}, map[string]bool{"": true}, map[string]bool{"": true})
	if sp.fresh("old", "idle", false) {
		t.Fatal("a pane there at the first look is not fresh")
	}

	// Non-user panes observed after baseline sync (e.g. workers, extension
	// agents, external panes) and non-user RecordStart launches are never fresh.
	sp.observe("worker-idle", "idle", idle)
	if sp.fresh("worker-idle", "idle", false) {
		t.Fatal("an observed non-user idle pane must not be fresh")
	}
	sp.RecordStart("resumed", now)
	if sp.fresh("resumed", "idle", false) {
		t.Fatal("a non-user RecordStart pane must not be fresh")
	}

	// User-created panes are fresh whether RecordUserStart runs before or after
	// observe sees the pane during launch.
	for _, pane := range []string{"typed", "ran", "finished", "context", "launched", "raced"} {
		if pane == "raced" {
			sp.observe(pane, "idle", idle)
			if sp.fresh(pane, "idle", false) {
				t.Fatalf("%s: must not be fresh before RecordUserStart", pane)
			}
			sp.RecordUserStart(pane, now.Add(time.Second))
		} else {
			sp.RecordUserStart(pane, now)
		}
		if !sp.fresh(pane, "idle", false) {
			t.Fatalf("%s: a user-created idle pane is fresh", pane)
		}
		if !sp.fresh(pane, "blocked", false) {
			t.Fatalf("%s: a folder-trust question does not use it", pane)
		}
	}
	// If observe saw a completion round before RecordUserStart caught up, the
	// pane is already used and must not flip to fresh.
	sp.observe("raced-done", "done", seenRound{HasAgent: true, CompletionSeq: 1})
	sp.RecordUserStart("raced-done", now.Add(time.Second))
	if sp.fresh("raced-done", "idle", false) {
		t.Fatal("a pane already observed done before RecordUserStart must not become fresh")
	}

	sp.markUsed("typed")
	if sp.fresh("typed", "idle", false) {
		t.Fatal("a message sent to it uses it before its status catches up")
	}
	if sp.fresh("ran", "working", false) || sp.fresh("ran", "idle", false) {
		t.Fatal("once seen working it stays used")
	}
	sp.observe("finished", "done", seenRound{HasAgent: true, CompletionSeq: 1})
	sp.mark("finished")
	if sp.fresh("finished", "idle", false) {
		t.Fatal("a finished round uses it even after it was looked at")
	}
	if sp.fresh("context", "idle", true) || sp.fresh("context", "idle", false) {
		t.Fatal("context in use means a turn happened")
	}

	now = now.Add(time.Minute)
	sp = newSP()
	for pane, want := range map[string]bool{
		"old":         false,
		"worker-idle": false,
		"resumed":     false,
		"typed":       false,
		"ran":         false,
		"finished":    false,
		"context":     false,
		"raced-done":  false,
		"launched":    true,
		"raced":       true,
	} {
		if got := sp.fresh(pane, "idle", false); got != want {
			t.Fatalf("after restart %s fresh = %v, want %v", pane, got, want)
		}
	}
}

// Rows written before used_at existed come back used, never fresh.
func TestMigratePaneSeenMarksExistingRowsUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE pane_seen (pane TEXT PRIMARY KEY, session TEXT NOT NULL DEFAULT '', completion_seq INTEGER NOT NULL DEFAULT 0, done INTEGER NOT NULL DEFAULT 0, done_since INTEGER NOT NULL DEFAULT 0, seen INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, first_seen_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0);
		INSERT INTO pane_seen(pane, first_seen_at) VALUES ('w1:p1', 5)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sp := &seenPanes{}
	sp.attachDB(db)
	if sp.fresh("w1:p1", "idle", false) {
		t.Fatal("a pane recorded before the migration is not fresh")
	}
}

// Rows written with used_at=0 before user_created existed (e.g. non-user
// workers observed under the old schema) come back with user_created=0 and
// are never reported as fresh.
func TestMigratePaneSeenExistingUnusedRowsNotFresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE pane_seen (pane TEXT PRIMARY KEY, session TEXT NOT NULL DEFAULT '', completion_seq INTEGER NOT NULL DEFAULT 0, done INTEGER NOT NULL DEFAULT 0, done_since INTEGER NOT NULL DEFAULT 0, seen INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, first_seen_at INTEGER NOT NULL DEFAULT 0, used_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0);
		INSERT INTO pane_seen(pane, first_seen_at, used_at) VALUES ('w1:p1@remote', 5, 0)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sp := &seenPanes{}
	sp.attachDB(db)
	if sp.fresh("w1:p1@remote", "idle", false) {
		t.Fatal("a pre-migration row without user_created must not be fresh")
	}
}

// A submit that went through marks a user-created pane used on the hub; a
// failed one does not.
func TestUsedOnSubmitMarksOnlyDelivered(t *testing.T) {
	s := &Server{}
	s.seen.finishSync(map[string]bool{}, map[string]bool{"remote": true}, map[string]bool{"remote": true})
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		pane string
		code int
	}{{"ok@remote", http.StatusOK}, {"refused@remote", http.StatusConflict}} {
		s.seen.RecordUserStart(tc.pane, now)
		mux := http.NewServeMux()
		mux.Handle(paneSubmitRoute, s.usedOnSubmit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
		})))
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/panes/"+tc.pane+"/submit", nil))
		if got, want := s.seen.fresh(tc.pane, "idle", false), tc.code != http.StatusOK; got != want {
			t.Fatalf("%s after %d: fresh = %v, want %v", tc.pane, tc.code, got, want)
		}
	}
}

func TestIsResumeLaunch(t *testing.T) {
	cases := []struct {
		kind string
		args []string
		want bool
	}{
		{"claude", nil, false},
		{"claude", []string{"--model", "opus"}, false},
		{"claude", []string{"--resume", "abc"}, true},
		{"claude", []string{"--resume=abc"}, true},
		{"claude", []string{"-r", "abc"}, true},
		{"claude", []string{"--continue"}, true},
		{"claude", []string{"-c"}, true},
		{"claude", []string{"--continue=false"}, false},
		{"claude", []string{"--continue=true"}, true},
		{"claude", []string{"--append-system-prompt", "--continue"}, false},
		{"codex", nil, false},
		{"codex", []string{"resume", "abc"}, true},
		{"codex", []string{"fork", "abc"}, true},
		{"codex", []string{"-m", "gpt-6.2-sol", "resume", "abc"}, true},
		{"codex", []string{"--no-alt-screen", "fork", "abc"}, true},
		{"codex", []string{"-m", "resume"}, false},
		{"codex", []string{"-m", "gpt-6.2-sol", "hello"}, false},
		{"codex", []string{"--", "resume", "abc"}, false},
		{"agy", []string{"--conversation", "abc"}, true},
		{"agy", []string{"--resume", "abc"}, true},
		{"agy", []string{"--resume=abc"}, true},
		{"agy", []string{"-r", "abc"}, true},
		{"agy", []string{"-r=abc"}, true},
		{"agy", []string{"--continue"}, true},
		{"agy", []string{"-c"}, true},
		{"agy", []string{"--continue=true"}, true},
		{"agy", []string{"--continue=false"}, false},
		{"agy", []string{"--continue=0"}, false},
		{"agy", []string{"--continue", "--continue=false"}, false},
		{"agy", []string{"--resume="}, false},
		{"agy", []string{"--prompt-interactive", "--continue"}, false},
		{"agy", []string{"-i", "--resume"}, false},
		{"agy", []string{"-p", "--continue"}, false},
		{"agy", []string{"--model", "--continue"}, false},
		{"agy", []string{"hello", "--continue"}, false},
		{"agy", []string{"--", "--resume", "abc"}, false},
		{"antigravity", []string{"--conversation=abc"}, true},
		{"antigravity", []string{"--model", "pro"}, false},
	}
	for _, tc := range cases {
		if got := isResumeLaunch(tc.kind, tc.args); got != tc.want {
			t.Errorf("isResumeLaunch(%q, %v) = %v, want %v", tc.kind, tc.args, got, tc.want)
		}
	}
}

// Local launchAgent and hub-forwarded remote launches only mark brand-new
// user-created blank agent sessions as fresh; shells, resumed history sessions,
// handover launches and launches whose initial prompt already succeeded are not.
func TestLaunchFreshPolicyLocalAndRemote(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)

	// Local launch cases.
	f := newBotTestFixture(t)
	s := f.sp.s
	s.home = home
	s.seen.now = func() time.Time { return now }
	s.seen.finishSync(map[string]bool{}, map[string]bool{"": true}, map[string]bool{"": true})

	postLocal := func(body map[string]any) (int, string) {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		s.launchAgent(rec, httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewReader(b)))
		var out struct {
			PaneID string `json:"pane_id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.PaneID
	}

	code, blankPane := postLocal(map[string]any{"kind": "claude", "name": "user-blank", "cwd": home})
	if code != http.StatusOK || blankPane == "" {
		t.Fatalf("local blank launch = %d, pane=%q", code, blankPane)
	}
	if !s.seen.fresh(blankPane, "idle", false) {
		t.Fatalf("local user-created blank pane %s should be fresh", blankPane)
	}

	code, promptedPane := postLocal(map[string]any{"kind": "claude", "name": "user-prompted", "cwd": home, "prompt": "hello"})
	if code != http.StatusOK || promptedPane == "" {
		t.Fatalf("local prompted launch = %d, pane=%q", code, promptedPane)
	}
	if s.seen.fresh(promptedPane, "idle", false) {
		t.Fatalf("local prompted pane %s should already be used (not fresh)", promptedPane)
	}

	code, resumedPane := postLocal(map[string]any{"kind": "claude", "name": "user-resume", "cwd": home, "args": []string{"--resume", "sess-1"}})
	if code != http.StatusOK || resumedPane == "" {
		t.Fatalf("local resume launch = %d, pane=%q", code, resumedPane)
	}
	if s.seen.fresh(resumedPane, "idle", false) {
		t.Fatalf("local resumed history pane %s must not be fresh", resumedPane)
	}

	code, shellPane := postLocal(map[string]any{"kind": "shell", "cwd": home})
	if code != http.StatusOK || shellPane == "" {
		t.Fatalf("local shell launch = %d, pane=%q", code, shellPane)
	}
	if s.seen.fresh(shellPane, "idle", false) {
		t.Fatalf("local shell pane %s must not be fresh", shellPane)
	}

	code, handoverOut := s.runAgentLaunch(t.Context(), agentLaunchRequest{Kind: "claude", Name: "handover-a", Cwd: home}, home, "", false)
	handoverPane, _ := handoverOut["pane_id"].(string)
	if code != http.StatusOK || handoverPane == "" {
		t.Fatalf("local handover launch = %d, pane=%q", code, handoverPane)
	}
	if s.seen.fresh(handoverPane, "idle", false) {
		t.Fatalf("local handover pane %s must not be fresh", handoverPane)
	}

	// Remote hub-forwarded launch cases.
	nextID := 0
	var remoteStatus int
	var observeBeforeReply bool
	hubServer := newRouterTestSuper(t, newFakeHerdr(t)).s
	hubServer.seen.now = func() time.Time { return now }
	hubServer.seen.finishSync(map[string]bool{}, map[string]bool{"remote": true}, map[string]bool{"remote": true})
	hubServer.herdr.attach(&Machine{
		ID:     "remote",
		Online: true,
		client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				nextID++
				pane := "w" + string(rune('a'+nextID)) + ":p1"
				if observeBeforeReply {
					hubServer.seen.observe(pane+"@remote", "idle", seenRound{HasAgent: true})
				}
				rec := httptest.NewRecorder()
				writeJSON(rec, remoteStatus, map[string]any{"pane_id": pane, "workspace_id": "w" + string(rune('a'+nextID))})
				return rec.Result(), nil
			}),
		},
	})

	postRemote := func(status int, raceObserve bool, body map[string]any) string {
		remoteStatus = status
		observeBeforeReply = raceObserve
		body["machine"] = "remote"
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewReader(b))
		hubServer.routed(hubServer.launchAgent)(rec, req)
		if rec.Code != status {
			t.Fatalf("remote launch status = %d, want %d: %s", rec.Code, status, rec.Body.String())
		}
		var out struct {
			PaneID string `json:"pane_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.PaneID == "" {
			t.Fatalf("remote launch body = %s", rec.Body.String())
		}
		return out.PaneID
	}

	if p := postRemote(http.StatusOK, false, map[string]any{"kind": "claude", "cwd": "~"}); !hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote blank launch %s should be fresh", p)
	}
	if p := postRemote(http.StatusOK, true, map[string]any{"kind": "codex", "cwd": "~"}); !hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote blank launch %s observed before reply should still be fresh", p)
	}
	if p := postRemote(http.StatusOK, false, map[string]any{"kind": "claude", "cwd": "~", "prompt": "do work"}); hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote prompted launch %s with 200 should not be fresh", p)
	}
	if p := postRemote(http.StatusAccepted, false, map[string]any{"kind": "claude", "cwd": "~", "prompt": "do work"}); !hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote prompted launch %s with 202 (prompt not delivered) should stay fresh", p)
	}
	if p := postRemote(http.StatusOK, false, map[string]any{"kind": "codex", "cwd": "~", "args": []string{"resume", "s1"}}); hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote resumed launch %s must not be fresh", p)
	}
	if p := postRemote(http.StatusOK, false, map[string]any{"kind": "shell", "cwd": "~"}); hubServer.seen.fresh(p, "idle", false) {
		t.Fatalf("remote shell launch %s must not be fresh", p)
	}
}
