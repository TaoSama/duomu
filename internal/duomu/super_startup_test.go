package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStartupChatWindow(t *testing.T) {
	entries := make([]*Entry, 40)
	for i := range entries {
		entries[i] = &Entry{Role: "event", Thread: mainThread}
	}

	// A recent main-chat message fits without extending the window.
	entries[20].Role = "user"
	if start := startupChatStart(entries); start != 16 {
		t.Fatalf("recent message: start = %d, want 16", start)
	}

	// Task chatter and deleted messages must not push the last message out.
	entries[6].Role = "collie"
	entries[20].Removed = true
	entries[35].Role = "user"
	entries[35].Thread = "chat:other"
	if start := startupChatStart(entries); start != 6 {
		t.Fatalf("older main-chat message: start = %d, want 6", start)
	}

	if start := startupChatStart(entries[:10]); start != 0 {
		t.Fatalf("short conversation: start = %d, want 0", start)
	}
}

func TestStartupChatWindowLimitsLargeEntries(t *testing.T) {
	entries := make([]*Entry, 6)
	for i := range entries {
		entries[i] = &Entry{Role: "user", Thread: mainThread, Text: strings.Repeat("x", 20<<10)}
	}
	if start := startupChatStart(entries); start != 3 {
		t.Fatalf("large entries: start = %d, want 3", start)
	}
	entries[5].Text = strings.Repeat("x", 100<<10)
	if start := startupChatStart(entries); start != 5 {
		t.Fatalf("one oversized latest message: start = %d, want 5", start)
	}
}

func TestSuperSnapshotWorkerSummary(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	alias := "sandbox"
	run := [2]string{"test-model", "medium"}
	active := &Worker{Name: "active", Kind: "codex", Status: "idle", ResumeAt: now.Add(time.Minute), PaneID: "pane", CreatedAt: now,
		Session: "live-session", Alias: &alias, Run: &run, Task: "private task", LastReport: "private report"}
	ended := &Worker{Name: "ended", Kind: "claude", Status: "done", CreatedAt: now.Add(-time.Hour),
		Session: "ended-session", Ended: true, Task: "archived task"}
	st := defaultState()
	st.Workers[active.Name] = active
	st.Workers[ended.Name] = ended
	st.Workers["old"] = &Worker{Name: "old", CreatedAt: now.Add(-24 * time.Hour), Ended: true}
	s := &Server{}
	s.setSuper(&Super{s: s, st: st})

	read := func(query string) []map[string]json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/super"+query, nil)
		w := httptest.NewRecorder()
		s.superSnapshot(w, req)
		var body struct {
			Router  *routerView                  `json:"router"`
			Workers []map[string]json.RawMessage `json:"workers"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || body.Router == nil || len(body.Workers) != 2 {
			t.Fatalf("snapshot status = %d, missing router or workers", w.Code)
		}
		return body.Workers
	}
	for _, query := range []string{"?workers=summary&startup=1", "?workers=summary"} {
		workers := read(query)
		var summary workerSummary
		data, err := json.Marshal(workers[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &summary); err != nil {
			t.Fatal(err)
		}
		if summary.Name != "active" || summary.Kind != "codex" || summary.Status != "idle" || summary.Recovery != "retrying" || summary.PaneID != "pane" || !summary.Searchable ||
			!summary.CreatedAt.Equal(now) || summary.Session != "live-session" ||
			summary.Alias == nil || *summary.Alias != alias || summary.Run == nil || *summary.Run != run {
			t.Fatalf("active worker metadata was lost: %+v", summary)
		}
		if len(workers[0]) != 10 || string(workers[1]["ended"]) != "true" ||
			string(workers[1]["session"]) != `"ended-session"` {
			t.Fatalf("unexpected worker summary: %s", data)
		}
	}
	full := read("")
	if string(full[0]["task"]) != `"private task"` || string(full[0]["last_report"]) != `"private report"` {
		t.Fatal("legacy API no longer returns the full worker record")
	}
}
