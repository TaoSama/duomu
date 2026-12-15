package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestMarksUnreadAtLifecycle(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	newSrv := func() *Server {
		s := &Server{sup: &Super{db: db}}
		s.marks.now = func() time.Time { return now }
		return s
	}
	postMark := func(s *Server, payload map[string]any) map[string]*sessionMark {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.setMark(w, httptest.NewRequest(http.MethodPost, "/api/marks", bytes.NewReader(b)))
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/marks status %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			Marks map[string]*sessionMark `json:"marks"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Marks
	}

	s := newSrv()
	key := "|codex|sess-1"

	// 1. false -> true writes unread_at.
	t1 := now
	marks := postMark(s, map[string]any{"key": key, "unread": true})
	if m := marks[key]; m == nil || !m.Unread || !m.UnreadAt.Equal(t1) {
		t.Fatalf("first mark unread: got %+v, want unread_at=%v", m, t1)
	}

	// 2. Repeated unread=true must NOT advance unread_at.
	now = now.Add(5 * time.Minute)
	marks = postMark(s, map[string]any{"key": key, "unread": true})
	if m := marks[key]; m == nil || !m.Unread || !m.UnreadAt.Equal(t1) {
		t.Fatalf("repeated unread overwrote unread_at: got %+v, want %v", m, t1)
	}

	// 3. Rename, pin, and archive update mark.at but must NOT affect unread_at.
	now = now.Add(5 * time.Minute)
	tRename := now
	marks = postMark(s, map[string]any{"key": key, "title": "Renamed"})
	if m := marks[key]; m == nil || m.Title != "Renamed" || !m.At.Equal(tRename) || !m.UnreadAt.Equal(t1) {
		t.Fatalf("rename altered unread_at: got %+v, want unread_at=%v at=%v", m, t1, tRename)
	}

	now = now.Add(5 * time.Minute)
	tPin := now
	marks = postMark(s, map[string]any{"key": key, "pinned": true})
	if m := marks[key]; m == nil || !m.Pinned || !m.At.Equal(tPin) || !m.UnreadAt.Equal(t1) {
		t.Fatalf("pin altered unread_at: got %+v, want unread_at=%v at=%v", m, t1, tPin)
	}

	now = now.Add(5 * time.Minute)
	marks = postMark(s, map[string]any{"key": key, "collie_archived": true, "archive": map[string]string{"name": "Renamed", "cwd": "/tmp", "surface": "cli"}})
	if m := marks[key]; m == nil || !m.CollieArchived || !m.UnreadAt.Equal(t1) {
		t.Fatalf("archive altered unread_at: got %+v, want unread_at=%v", m, t1)
	}

	// 4. Reload from DB preserves unread_at.
	reloaded := newSrv()
	w := httptest.NewRecorder()
	reloaded.listMarks(w, httptest.NewRequest(http.MethodGet, "/api/marks", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/marks status %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		Marks map[string]*sessionMark `json:"marks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if m := got.Marks[key]; m == nil || !m.Unread || !m.UnreadAt.Equal(t1) {
		t.Fatalf("reloaded unread_at mismatch: got %+v, want %v", m, t1)
	}

	// 5. Clearing unread zeros unread_at; marking unread again writes a fresh timestamp.
	now = now.Add(5 * time.Minute)
	marks = postMark(reloaded, map[string]any{"key": key, "unread": false})
	if m := marks[key]; m == nil || m.Unread || !m.UnreadAt.IsZero() {
		t.Fatalf("clear unread did not zero unread_at: got %+v", m)
	}

	now = now.Add(5 * time.Minute)
	t2 := now
	marks = postMark(reloaded, map[string]any{"key": key, "unread": true})
	if m := marks[key]; m == nil || !m.Unread || !m.UnreadAt.Equal(t2) {
		t.Fatalf("re-marking unread did not write fresh unread_at: got %+v, want %v", m, t2)
	}
}

func TestMarksLegacyUnreadZeroUnreadAtNotOverwritten(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed legacy DB JSON where unread=true without unread_at, plus a malformed
	// unread=false record carrying a stale unread_at.
	legacyJSON := `{
		"|claude|legacy-1": {"unread": true, "at": "2026-12-01T08:00:00Z"},
		"|claude|stale-1": {"unread": false, "unread_at": "2026-12-01T09:00:00Z", "pinned": true, "at": "2026-12-01T09:00:00Z"}
	}`
	if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES('session_marks', ?)`, legacyJSON); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := &Server{sup: &Super{db: db}}
	s.marks.now = func() time.Time { return now }

	// Repeated unread=true on legacy record (unread=true, unread_at=0) MUST keep unread_at zero.
	body, _ := json.Marshal(map[string]any{"key": "|claude|legacy-1", "unread": true})
	w := httptest.NewRecorder()
	s.setMark(w, httptest.NewRequest(http.MethodPost, "/api/marks", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/marks status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Marks map[string]*sessionMark `json:"marks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if m := resp.Marks["|claude|legacy-1"]; m == nil || !m.Unread || !m.UnreadAt.IsZero() {
		t.Fatalf("legacy unread=true, unread_at=0 was overwritten: got %+v", m)
	}
	if m := resp.Marks["|claude|stale-1"]; m == nil || m.Unread || !m.UnreadAt.IsZero() {
		t.Fatalf("stale unread_at on unread=false was not sanitized: got %+v", m)
	}

	// Renaming legacy unread record also keeps unread_at zero.
	now = now.Add(time.Minute)
	body, _ = json.Marshal(map[string]any{"key": "|claude|legacy-1", "title": "Legacy"})
	w = httptest.NewRecorder()
	s.setMark(w, httptest.NewRequest(http.MethodPost, "/api/marks", bytes.NewReader(body)))
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if m := resp.Marks["|claude|legacy-1"]; m == nil || !m.Unread || !m.UnreadAt.IsZero() || m.Title != "Legacy" {
		t.Fatalf("rename on legacy unread changed unread_at: got %+v", m)
	}
}
