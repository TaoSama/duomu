package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLeaderCommandParsing(t *testing.T) {
	tests := []struct {
		input, primitive, body string
	}{
		{" /goal ccx 去 laptop 执行验收", "/goal", "ccx 去 laptop 执行验收"},
		{"/loop 30m 检查构建", "/loop", "30m 检查构建"},
		{"/ultracode", "/ultracode", ""},
		{"/goal\nnext", "/goal", "\nnext"},
		{"/goals continue", "", ""},
		{"test /goal continue", "", ""},
	}
	for _, tt := range tests {
		if command, body := leaderPrimitive(tt.input); command != tt.primitive || body != tt.body {
			t.Errorf("%q → %q %q", tt.input, command, body)
		}
	}
	machines := []Machine{{Local: true, Name: "hub"}, {ID: "p", Name: "laptop"}, {ID: "d", Name: "desktop"}}
	if id, err := leaderMachine("ccx 去 laptop 执行验收", "d", machines); err != nil || id != "p" {
		t.Fatalf("machine = %q, %v", id, err)
	}
	if _, err := leaderMachine("去 laptop 和在 desktop 执行验收", "", machines); err == nil {
		t.Fatal("accepted two target machines")
	}
}

func TestLeaderNativeRouting(t *testing.T) {
	tests := []struct {
		primitive, kind, body, command string
	}{
		{"/goal", "codex", "check build", "/goal check build"},
		{"/goal", "agy", "检查构建", "/goal 检查构建"},
		{"/goal", "claude", "clear", ""},
		{"/loop", "claude", "check build", "/loop check build"},
		{"/loop", "codex", "30m check build", ""},
		{"/loop", "agy", "30m 检查构建", "/schedule 按五字段 cron「*/30 * * * *」重复执行以下指令：检查构建"},
		{"/loop", "agy", "check every 2 hours", "/schedule 按五字段 cron「0 */2 * * *」重复执行以下指令：check"},
		{"/loop", "agy", "1d check", "/schedule 按五字段 cron「0 0 * * *」重复执行以下指令：check"},
		{"/loop", "agy", "7m check", ""},
		{"/loop", "agy", "90m check", ""},
		{"/loop", "agy", "5m check every 5 minutes", ""},
		{"/ultracode", "claude", "check", "ultracode: check"},
		{"/ultracode", "agy", "check", ""},
	}
	for _, tt := range tests {
		if got, _, err := leaderNative(tt.primitive, tt.kind, tt.body); got != tt.command || (err != nil) != (tt.command == "") {
			t.Errorf("%+v: %q, %v", tt, got, err)
		}
	}
}

func TestLeaderSettingsAndChatIsolation(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	post := func(path string, body any, status int) string {
		t.Helper()
		w := call(http.MethodPost, "/api/super/"+path, body)
		if w.Code != status {
			t.Fatalf("%s = %d: %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	message := map[string]any{"text": "/goal check", "client_id": "once", "report_replay": true}
	for i, replayed := range []bool{false, true} {
		if ack := post("say", message, http.StatusOK); strings.Contains(ack, `"replayed":true`) != replayed {
			t.Fatalf("try %d: %s", i+1, ack)
		}
	}
	if entries := sp.st.Entries; len(entries) != 2 || entries[1].Tone != "leader-off" || entries[1].Ref != entries[0].ID {
		t.Fatalf("entries = %+v", entries)
	}
	if got := len(sp.st.Triggers); got != 0 {
		t.Fatalf("sent disabled command to Router: %d triggers", got)
	}
	post("leader-mode", map[string]bool{"experimental_leader_mode": true}, http.StatusOK)
	post("leader-mode", map[string]bool{"experimental_leader_mode": false}, http.StatusConflict)
	book, err := loadLeaderBook(db)
	if err != nil || book.settings != (leaderSettings{Enabled: true, MaxChildren: 6, Version: 1}) {
		t.Fatalf("stored config = %+v, %v", book.settings, err)
	}
	sp.leaders = book
	run := leaderRun{ID: "l1", Name: "leader-l1", Title: "check", State: "creating", Created: time.Now()}
	if err := sp.saveLeaderLocked(&run, &leaderOp{Actor: run.ID, Request: "launch", State: "prepared"}); err != nil {
		t.Fatal(err)
	}
	post("leaders/l1/stop", nil, http.StatusAccepted)
	book, err = loadLeaderBook(db)
	if err != nil || book.runs["l1"].State != "stopping" {
		t.Fatalf("stored stop = %+v, %v", book.runs["l1"], err)
	}
}

func TestLeaderViewExposesTimestampsAndOmitsZeroValues(t *testing.T) {
	created := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	finished := time.Date(2026, 12, 15, 9, 30, 0, 0, time.UTC)

	doneView := leaderRunView(leaderRun{
		ID: "done-1", Title: "check", State: "stopped", Created: created, FinishedAt: finished,
	})
	if !doneView.Created.Equal(created) || !doneView.FinishedAt.Equal(finished) {
		t.Fatalf("timestamps = (%v, %v), want (%v, %v)", doneView.Created, doneView.FinishedAt, created, finished)
	}
	raw, err := json.Marshal(doneView)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["created"] != "2026-12-13T12:00:00Z" || decoded["finished_at"] != "2026-12-15T09:30:00Z" {
		t.Fatalf("json timestamps = %v", decoded)
	}

	activeView := leaderRunView(leaderRun{
		ID: "live-1", Title: "running", State: "running", Created: created,
	})
	raw, err = json.Marshal(activeView)
	if err != nil {
		t.Fatal(err)
	}
	decoded = nil
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["created"] != "2026-12-13T12:00:00Z" {
		t.Fatalf("active created = %v", decoded["created"])
	}
	if _, ok := decoded["finished_at"]; ok {
		t.Fatalf("active run should omit zero finished_at: %s", raw)
	}
}
