package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

func timerAPI(t *testing.T) (func(path string, body any) *httptest.ResponseRecorder, string) {
	t.Helper()
	sp, _, _ := newExtTestHub(t)
	s := withTestSuper(&Server{}, sp)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)
	mux.HandleFunc("POST /api/super/timers/{id}/delete", s.superDeleteTimer)
	call := func(path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, &buf))
		return w
	}
	w := call("/api/super/timers", map[string]any{"spec": "every 24h", "text": "原始", "owner": "you"})
	var created Timer
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	return call, "/api/super/timers/" + created.ID
}

func timerText(t *testing.T, w *httptest.ResponseRecorder) Timer {
	t.Helper()
	var got Timer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Scenario 4: two editors opened the timer with text "原始". A saves first;
// B, still on "原始", must not silently overwrite A.
func TestTimerSameFieldConcurrentEditConflicts(t *testing.T) {
	call, path := timerAPI(t)
	if w := call(path, map[string]any{"text": "A版", "if_match": map[string]any{"text": "原始"}}); w.Code != 200 {
		t.Fatalf("A: %d %s", w.Code, w.Body.String())
	}
	w := call(path, map[string]any{"text": "B版", "if_match": map[string]any{"text": "原始"}})
	if w.Code != http.StatusConflict {
		t.Fatalf("B: %d %s, want 409", w.Code, w.Body.String())
	}
	var body struct {
		Code   string
		Fields []string
		Timer  Timer
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != timerChangedCode || !slices.Equal(body.Fields, []string{"text"}) || body.Timer.Text != "A版" {
		t.Fatalf("conflict body %+v", body)
	}
	// B chose to keep its version, against what it now knows.
	if w := call(path, map[string]any{"text": "B版", "if_match": map[string]any{"text": "A版"}}); w.Code != 200 || timerText(t, w).Text != "B版" {
		t.Fatalf("B overwrite: %d %s", w.Code, w.Body.String())
	}
}

func TestTimerDifferentFieldEditsStillMerge(t *testing.T) {
	call, path := timerAPI(t)
	if w := call(path, map[string]any{"spec": "every 12h", "if_match": map[string]any{"spec": "every 24h"}}); w.Code != 200 {
		t.Fatalf("A: %d %s", w.Code, w.Body.String())
	}
	w := call(path, map[string]any{"text": "B2", "if_match": map[string]any{"text": "原始"}})
	if got := timerText(t, w); w.Code != 200 || got.Spec != "every 12h" || got.Text != "B2" {
		t.Fatalf("B: %d %s", w.Code, w.Body.String())
	}
}

func TestTimerSaveAfterDeleteIsNotFound(t *testing.T) {
	call, path := timerAPI(t)
	if w := call(path+"/delete", map[string]any{}); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := call(path, map[string]any{"text": "B3", "if_match": map[string]any{"text": "原始"}}); w.Code != 404 {
		t.Fatalf("save after delete: %d %s", w.Code, w.Body.String())
	}
}

func TestTimerWithoutIfMatchKeepsOldBehavior(t *testing.T) {
	call, path := timerAPI(t)
	call(path, map[string]any{"text": "A版"})
	if w := call(path, map[string]any{"text": "CLI"}); w.Code != 200 || timerText(t, w).Text != "CLI" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestTimerThreadPreconditionTreatsEmptyAsMain(t *testing.T) {
	call, path := timerAPI(t)
	if w := call(path, map[string]any{"thread": "ext:lark:x", "if_match": map[string]any{"thread": ""}}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// Racing saves of one field from one baseline: exactly one wins.
func TestTimerConcurrentSavesOneWins(t *testing.T) {
	call, path := timerAPI(t)
	var wg sync.WaitGroup
	codes := make([]int, 16)
	for i := range codes {
		wg.Go(func() {
			codes[i] = call(path, map[string]any{"text": "v", "if_match": map[string]any{"text": "原始"}}).Code
		})
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case http.StatusConflict:
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if ok != 1 {
		t.Fatalf("%d saves won, want 1: %v", ok, codes)
	}
}

// A moved the timer to another zone without touching the spec string; B,
// still on the old zone, must not move it back silently.
func TestTimerZoneChangeConflicts(t *testing.T) {
	call, path := timerAPI(t)
	if w := call(path, map[string]any{"spec": "daily 09:00", "timezone": "Asia/Shanghai"}); w.Code != 200 {
		t.Fatalf("setup: %d %s", w.Code, w.Body.String())
	}
	if w := call(path, map[string]any{"spec": "daily 09:00", "timezone": "America/New_York",
		"if_match": map[string]any{"spec": "daily 09:00", "timezone": "Asia/Shanghai"}}); w.Code != 200 {
		t.Fatalf("A: %d %s", w.Code, w.Body.String())
	}
	w := call(path, map[string]any{"spec": "daily 09:00", "timezone": "Asia/Shanghai",
		"if_match": map[string]any{"spec": "daily 09:00", "timezone": "Asia/Shanghai"}})
	var body struct {
		Code   string
		Fields []string
		Timer  Timer
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusConflict || !slices.Equal(body.Fields, []string{"timezone"}) || body.Timer.Timezone != "America/New_York" {
		t.Fatalf("B: %d %s", w.Code, w.Body.String())
	}
}
