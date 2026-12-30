package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTimerPauseTestServer(t *testing.T, nowFn func() time.Time) (*Super, *http.ServeMux) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	if nowFn != nil {
		sp.nowFn = nowFn
	}
	s := sp.s
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/super/timers", s.superTimers)
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)
	mux.HandleFunc("POST /api/super/timers/{id}/pause", s.superPauseTimer)
	mux.HandleFunc("POST /api/super/timers/{id}/resume", s.superResumeTimer)
	mux.HandleFunc("POST /api/super/timers/{id}/delete", s.superDeleteTimer)
	return sp, mux
}

func doTimerJSON(mux *http.ServeMux, method, path string, body any) *httptest.ResponseRecorder {
	var r io.Reader
	if body != nil {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		r = &buf
	}
	req := httptest.NewRequest(method, path, r)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestTimerPauseSkipsTickAndResumeSkipsMissedRuns(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	cur := time.Date(2026, 12, 20, 8, 0, 0, 0, loc)
	sp, mux := newTimerPauseTestServer(t, func() time.Time { return cur })

	// Create three timers: recurring interval, daily calendar, and one-shot "in".
	create := func(spec, text string) Timer {
		w := doTimerJSON(mux, http.MethodPost, "/api/super/timers", map[string]any{
			"spec":     spec,
			"text":     text,
			"timezone": "+08:00",
		})
		if w.Code != 200 {
			t.Fatalf("create %q status=%d body=%s", spec, w.Code, w.Body.String())
		}
		var tm Timer
		if err := json.Unmarshal(w.Body.Bytes(), &tm); err != nil {
			t.Fatalf("decode timer: %v", err)
		}
		return tm
	}

	tmEvery := create("every 30m", "interval check")
	tmDaily := create("daily 09:00", "morning check")
	tmIn := create("in 20m", "one-shot check")
	tmActive := create("every 30m", "active check")

	// Pause tmEvery, tmDaily, and tmIn at 08:00.
	for _, id := range []string{tmEvery.ID, tmDaily.ID, tmIn.ID} {
		w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+id+"/pause", nil)
		if w.Code != 200 {
			t.Fatalf("pause %s status=%d body=%s", id, w.Code, w.Body.String())
		}
		var paused Timer
		if err := json.Unmarshal(w.Body.Bytes(), &paused); err != nil {
			t.Fatalf("decode paused: %v", err)
		}
		if !paused.Paused || paused.PausedAt == nil || !paused.PausedAt.Equal(cur) {
			t.Fatalf("pause %s returned paused=%v paused_at=%v", id, paused.Paused, paused.PausedAt)
		}
	}

	// Idempotent pause keeps original paused_at.
	cur = cur.Add(10 * time.Minute)
	w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tmEvery.ID+"/pause", nil)
	if w.Code != 200 {
		t.Fatalf("idempotent pause status=%d", w.Code)
	}
	var againPaused Timer
	_ = json.Unmarshal(w.Body.Bytes(), &againPaused)
	if againPaused.PausedAt == nil || !againPaused.PausedAt.Equal(time.Date(2026, 12, 20, 8, 0, 0, 0, loc)) {
		t.Fatalf("idempotent pause overwrote paused_at=%v", againPaused.PausedAt)
	}

	// Advance clock to 10:15 (past multiple 30m intervals, 09:00 daily, and 08:20 in).
	cur = time.Date(2026, 12, 20, 10, 15, 0, 0, loc)
	sp.tick(t.Context())

	// Only tmActive should have fired; none of the paused timers may fire.
	sp.mu.Lock()
	firedRefs := map[string]int{}
	for _, tr := range sp.st.Triggers {
		if tr.Source == "timer" {
			firedRefs[tr.Ref]++
		}
	}
	sp.mu.Unlock()
	if firedRefs[tmActive.ID] != 1 {
		t.Fatalf("active timer fires = %d, want 1", firedRefs[tmActive.ID])
	}
	for _, id := range []string{tmEvery.ID, tmDaily.ID, tmIn.ID} {
		if firedRefs[id] != 0 {
			t.Fatalf("paused timer %s fired %d times, want 0", id, firedRefs[id])
		}
	}

	// Resume at 10:15 -> recomputes next future run without catching up missed runs.
	resume := func(id string) Timer {
		w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+id+"/resume", nil)
		if w.Code != 200 {
			t.Fatalf("resume %s status=%d body=%s", id, w.Code, w.Body.String())
		}
		var tm Timer
		if err := json.Unmarshal(w.Body.Bytes(), &tm); err != nil {
			t.Fatalf("decode resumed: %v", err)
		}
		if tm.Paused || tm.PausedAt != nil {
			t.Fatalf("resumed %s still paused=%v paused_at=%v", id, tm.Paused, tm.PausedAt)
		}
		return tm
	}

	resEvery := resume(tmEvery.ID)
	wantEvery := time.Date(2026, 12, 20, 10, 45, 0, 0, loc)
	if !resEvery.NextRun.Equal(wantEvery) {
		t.Fatalf("resumed every NextRun = %v, want %v", resEvery.NextRun, wantEvery)
	}

	resDaily := resume(tmDaily.ID)
	wantDaily := time.Date(2026, 12, 21, 9, 0, 0, 0, loc)
	if !resDaily.NextRun.Equal(wantDaily) {
		t.Fatalf("resumed daily NextRun = %v, want %v (must skip missed 09:00)", resDaily.NextRun, wantDaily)
	}

	resIn := resume(tmIn.ID)
	wantIn := time.Date(2026, 12, 20, 10, 35, 0, 0, loc)
	if !resIn.NextRun.Equal(wantIn) {
		t.Fatalf("resumed in NextRun = %v, want %v", resIn.NextRun, wantIn)
	}

	// Running tick right after resume must NOT trigger any catch-up runs.
	sp.tick(t.Context())
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		if tr.Source == "timer" && (tr.Ref == tmEvery.ID || tr.Ref == tmDaily.ID || tr.Ref == tmIn.ID) {
			sp.mu.Unlock()
			t.Fatalf("resumed timer %s unexpectedly caught up on immediate tick", tr.Ref)
		}
	}
	sp.mu.Unlock()

	// Idempotent resume on already-active timer returns 200 without shifting NextRun.
	cur = cur.Add(5 * time.Minute)
	resAgain := resume(tmEvery.ID)
	if !resAgain.NextRun.Equal(wantEvery) {
		t.Fatalf("idempotent resume shifted NextRun from %v to %v", wantEvery, resAgain.NextRun)
	}
}

func TestTimerPauseAtOneShotExpiryAndEditKeepsPaused(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	cur := time.Date(2026, 12, 20, 8, 0, 0, 0, loc)
	sp, mux := newTimerPauseTestServer(t, func() time.Time { return cur })

	w := doTimerJSON(mux, http.MethodPost, "/api/super/timers", map[string]any{
		"spec":     "at 2026-12-20 09:00",
		"text":     "one-shot at",
		"timezone": "+08:00",
	})
	if w.Code != 200 {
		t.Fatalf("create at timer status=%d body=%s", w.Code, w.Body.String())
	}
	var tm Timer
	_ = json.Unmarshal(w.Body.Bytes(), &tm)

	// Pause at 08:00.
	if w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID+"/pause", nil); w.Code != 200 {
		t.Fatalf("pause status=%d", w.Code)
	}

	// Resume at 08:30 (still in future) succeeds and keeps 09:00.
	cur = time.Date(2026, 12, 20, 8, 30, 0, 0, loc)
	w = doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID+"/resume", nil)
	if w.Code != 200 {
		t.Fatalf("resume before deadline status=%d body=%s", w.Code, w.Body.String())
	}
	var resumed Timer
	_ = json.Unmarshal(w.Body.Bytes(), &resumed)
	wantAt := time.Date(2026, 12, 20, 9, 0, 0, 0, loc)
	if !resumed.NextRun.Equal(wantAt) {
		t.Fatalf("resumed at NextRun = %v, want %v", resumed.NextRun, wantAt)
	}

	// Pause again, advance past 09:00 -> resume must return 400 and stay paused.
	if w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID+"/pause", nil); w.Code != 200 {
		t.Fatalf("re-pause status=%d", w.Code)
	}
	cur = time.Date(2026, 12, 20, 9, 30, 0, 0, loc)
	w = doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID+"/resume", nil)
	if w.Code != 400 {
		t.Fatalf("expired at resume status=%d, want 400 body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "原定时间已过") {
		t.Fatalf("expired at error = %s, want 原定时间已过", w.Body.String())
	}

	// Edit paused timer (title, text, and new future spec) -> must remain paused!
	w = doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID, map[string]any{
		"spec":     "at 2026-12-20 11:00",
		"title":    "延期检查",
		"text":     "更新后的检查内容",
		"timezone": "+08:00",
	})
	if w.Code != 200 {
		t.Fatalf("edit paused timer status=%d body=%s", w.Code, w.Body.String())
	}
	var edited Timer
	_ = json.Unmarshal(w.Body.Bytes(), &edited)
	if !edited.Paused || edited.PausedAt == nil {
		t.Fatalf("editing paused timer lost paused state: paused=%v paused_at=%v", edited.Paused, edited.PausedAt)
	}

	// Now resume succeeds with the updated 11:00 time.
	w = doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+tm.ID+"/resume", nil)
	if w.Code != 200 {
		t.Fatalf("resume after editing spec status=%d body=%s", w.Code, w.Body.String())
	}

	// Closed timer rejects both pause and resume with 400.
	sp.mu.Lock()
	closed := &Timer{
		ID:      sp.st.nextID("m"),
		Spec:    "at 2026-12-19 10:00",
		Thread:  mainThread,
		Text:    "already done",
		Enabled: false,
	}
	sp.st.Timers = append(sp.st.Timers, closed)
	sp.mu.Unlock()
	if w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+closed.ID+"/pause", nil); w.Code != 400 {
		t.Fatalf("pause closed timer status=%d, want 400", w.Code)
	}
	if w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/"+closed.ID+"/resume", nil); w.Code != 400 {
		t.Fatalf("resume closed timer status=%d, want 400", w.Code)
	}
	if w := doTimerJSON(mux, http.MethodPost, "/api/super/timers/missing/pause", nil); w.Code != 404 {
		t.Fatalf("pause missing timer status=%d, want 404", w.Code)
	}
}

func TestTimerSummarySortingPersistenceAndPruneProtection(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, loc)
	sp, mux := newTimerPauseTestServer(t, func() time.Time { return now })

	old := now.AddDate(0, 0, -45)
	p1 := now.Add(-2 * time.Hour)
	p2 := now.Add(-1 * time.Hour)
	e1 := now.Add(-3 * time.Hour)

	sp.mu.Lock()
	sp.st.Timers = []*Timer{
		{ID: "m1", Spec: "every 1h", Thread: mainThread, Text: "active late", Enabled: true, NextRun: now.Add(2 * time.Hour)},
		{ID: "m2", Spec: "every 30m", Thread: mainThread, Text: "active soon", Enabled: true, NextRun: now.Add(30 * time.Minute)},
		{ID: "m3", Spec: "daily 09:00", Thread: mainThread, Text: "paused earlier", Enabled: true, Paused: true, PausedAt: &p1, NextRun: old},
		{ID: "m4", Spec: "in 30m", Thread: mainThread, Text: "paused newer", Enabled: true, Paused: true, PausedAt: &p2, NextRun: old, LastRun: &old},
		{ID: "m5", Spec: "in 10m", Thread: mainThread, Text: "closed recent", Enabled: false, LastRun: &e1},
		{ID: "m6", Spec: "in 10m", Thread: mainThread, Text: "closed stale", Enabled: false, LastRun: &old},
		{ID: "m7", Spec: "in 5m", Thread: mainThread, Text: "auto-pick hidden", Enabled: true, DecisionID: "d1", NextRun: now.Add(time.Minute)},
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("saveState: %v", err)
	}
	sp.mu.Unlock()

	// GET /api/super/timers returns summary and active -> paused (paused_at desc) -> closed order.
	w := doTimerJSON(mux, http.MethodGet, "/api/super/timers", nil)
	if w.Code != 200 {
		t.Fatalf("GET /api/super/timers status=%d", w.Code)
	}
	var resp struct {
		Timers  []Timer      `json:"timers"`
		Summary timerSummary `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	wantSummary := timerSummary{Total: 6, Active: 2, Paused: 2, Closed: 2}
	if resp.Summary != wantSummary {
		t.Fatalf("summary = %+v, want %+v", resp.Summary, wantSummary)
	}
	var gotIDs []string
	for _, tm := range resp.Timers {
		gotIDs = append(gotIDs, tm.ID)
	}
	wantIDs := []string{"m2", "m1", "m4", "m3", "m5", "m6"}
	if strings.Join(gotIDs, ",") != strings.Join(wantIDs, ",") {
		t.Fatalf("sorted IDs = %v, want %v", gotIDs, wantIDs)
	}

	// SQLite reload preserves paused/paused_at and zero-migrates legacy rows without paused.
	if _, err := sp.db.Exec(`INSERT INTO timers(id, data) VALUES('m9', '{"id":"m9","spec":"daily 09:00","thread":"chat:main","text":"legacy","enabled":true}')`); err != nil {
		t.Fatalf("insert legacy timer: %v", err)
	}
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	byID := map[string]*Timer{}
	for _, tm := range reloaded.Timers {
		byID[tm.ID] = tm
	}
	if !byID["m3"].Paused || byID["m3"].PausedAt == nil || !byID["m3"].PausedAt.Equal(p1) {
		t.Fatalf("reloaded m3 paused=%v paused_at=%v", byID["m3"].Paused, byID["m3"].PausedAt)
	}
	if byID["m9"].Paused || byID["m9"].PausedAt != nil {
		t.Fatalf("legacy m9 should default to unpaused, got paused=%v", byID["m9"].Paused)
	}

	// Maintenance prune must keep paused timers (even with old timestamps) and prune only stale closed one-shots.
	cutoff := now.AddDate(0, 0, -30)
	if isStaleDisabledTimer(byID["m3"], cutoff) || isStaleDisabledTimer(byID["m4"], cutoff) {
		t.Fatalf("paused timer must never be classified as stale")
	}
	if isStaleDisabledTimer(&Timer{ID: "m-edge", Spec: "in 10m", Enabled: false, Paused: true, LastRun: &old}, cutoff) {
		t.Fatalf("paused timer flag must protect from prune")
	}
	if !isStaleDisabledTimer(byID["m6"], cutoff) {
		t.Fatalf("stale closed one-shot m6 should be eligible for prune")
	}
	delTimers, err := sp.pruneStaleTimers(now, dbMaintenanceOpts{DisabledTimerRetention: 30 * 24 * time.Hour, BatchSize: 50})
	if err != nil {
		t.Fatalf("pruneStaleTimers: %v", err)
	}
	if len(delTimers) != 1 || delTimers[0] != "m6" {
		t.Fatalf("deleted timers = %v, want [m6]", delTimers)
	}
}

func TestPausedTimerSkippedInWorkbenchTopicsAndFollowup(t *testing.T) {
	loc := time.FixedZone("hub", 8*3600)
	now := time.Date(2026, 12, 20, 8, 0, 0, 0, loc)
	day := wbAgendaDay{
		from: time.Date(2026, 12, 20, 0, 0, 0, 0, loc),
		to:   time.Date(2026, 12, 21, 0, 0, 0, 0, loc),
	}
	sp, _, _ := newExtTestHub(t)
	pausedAt := now.Add(-time.Hour)
	sp.mu.Lock()
	sp.st.Timers = []*Timer{
		{
			ID:       "m1",
			Spec:     "daily 09:00",
			Timezone: "Asia/Shanghai",
			Thread:   mainThread,
			Title:    "活跃晨检",
			Text:     "active",
			Enabled:  true,
			NextRun:  time.Date(2026, 12, 20, 9, 0, 0, 0, loc),
		},
		{
			ID:       "m2",
			Spec:     "daily 10:00",
			Timezone: "Asia/Shanghai",
			Thread:   mainThread,
			Title:    "已暂停巡检",
			Text:     "paused",
			Enabled:  true,
			Paused:   true,
			PausedAt: &pausedAt,
			NextRun:  time.Date(2026, 12, 20, 10, 0, 0, 0, loc),
		},
		{
			ID:       "m3",
			Spec:     "in 30m",
			Thread:   mainThread,
			Topic:    "release",
			Owner:    "duomu",
			Text:     "paused followup",
			Enabled:  true,
			Paused:   true,
			PausedAt: &pausedAt,
			NextRun:  time.Now().Add(30 * time.Minute),
		},
	}
	sp.mu.Unlock()

	// Workbench agenda plan must include m1 and strictly exclude paused m2 and m3.
	rows := sp.wbAgendaPlan(day, now)
	if len(rows) != 1 || rows[0].Title != "活跃晨检" {
		t.Fatalf("wbAgendaPlan rows = %+v, want only 活跃晨检", rows)
	}
	if runs := day.timerRuns(*sp.st.Timers[1]); len(runs) != 0 {
		t.Fatalf("timerRuns for paused timer = %v, want empty", runs)
	}

	// Topics waiting timer & router follow-up skip paused one-shots, while thread delete still protects paused timers.
	if isWaitingTopicTimer(sp.st.Timers[2]) {
		t.Fatalf("paused one-shot timer must not keep topic in waiting state")
	}
	sp.mu.Lock()
	if f := sp.followLocked(); f != nil {
		sp.mu.Unlock()
		t.Fatalf("followLocked returned %+v for paused timer, want nil", f)
	}
	if err := sp.checkThreadDeleteTimersLocked(map[string]bool{mainThread: true}); err == nil {
		sp.mu.Unlock()
		t.Fatalf("checkThreadDeleteTimersLocked must still protect paused timers")
	}
	sp.mu.Unlock()
}

func TestCLITimerPauseResumeAndList(t *testing.T) {
	var paths []string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/super/timers/m1/pause":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "m1", "paused": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/super/timers/m1/resume":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "m1", "paused": false})
		case r.Method == http.MethodGet && r.URL.Path == "/api/super/timers":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timers": []Timer{
					{ID: "m1", Spec: "every 1h", Text: "check", Enabled: true, Paused: true},
					{ID: "m2", Spec: "daily 09:00", Text: "active", Enabled: true, NextRun: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)},
					{ID: "m3", Spec: "in 10m", Text: "done", Enabled: false},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()

	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv(workerInstanceEnv, "")
	for name, value := range map[string]string{"addr": hub.URL, "token": "test-token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Capture stdout from cliTimer.
	captureStdout := func(fn func() error) (string, error) {
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		runErr := fn()
		_ = w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		_ = r.Close()
		return string(out), runErr
	}

	if err := cliTimer(nil); err == nil || !strings.Contains(err.Error(), "pause|resume") {
		t.Fatalf("empty args err = %v, want pause|resume in usage", err)
	}
	if _, err := captureStdout(func() error { return cliTimer([]string{"pause", "m1"}) }); err != nil {
		t.Fatalf("cliTimer pause: %v", err)
	}
	if _, err := captureStdout(func() error { return cliTimer([]string{"resume", "m1"}) }); err != nil {
		t.Fatalf("cliTimer resume: %v", err)
	}
	lsOut, err := captureStdout(func() error { return cliTimer([]string{"ls"}) })
	if err != nil {
		t.Fatalf("cliTimer ls: %v", err)
	}
	if !strings.Contains(lsOut, "paused") || !strings.Contains(lsOut, "next 12-21 09:00") || !strings.Contains(lsOut, "off") {
		t.Fatalf("cliTimer ls output missing expected states:\n%s", lsOut)
	}
	wantPaths := []string{
		"POST /api/super/timers/m1/pause",
		"POST /api/super/timers/m1/resume",
		"GET /api/super/timers",
	}
	if strings.Join(paths, "\n") != strings.Join(wantPaths, "\n") {
		t.Fatalf("CLI requests = %v, want %v", paths, wantPaths)
	}
}

func doAuthTimerJSON(mux *http.ServeMux, token, method, path string, body any) *httptest.ResponseRecorder {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestTimerPauseBlocksWakeOnAndLinkedWatch(t *testing.T) {
	loc := time.FixedZone("hub", 8*3600)
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, loc)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	sp, mux := newTimerPauseTestServer(t, nowFn)
	if sp.s.token == "" {
		sp.s.token = "test-master-token"
	}
	tok := sp.s.token

	// 1. --wake-on timer: pause must block pre-check, formal match, and keep timer enabled+paused until resumed.
	wakeTimer := &Timer{
		ID:        "mw1",
		Spec:      "in 30m",
		Thread:    mainThread,
		Text:      "等待审批回复",
		Enabled:   true,
		CreatedAt: now,
		NextRun:   now.Add(30 * time.Minute),
		WakeOn: &WatchFilter{
			Channel:  larkxID,
			Chats:    []string{"oc_chat_1"},
			Keywords: []string{"已批准"},
		},
	}
	// 2. Linked watch rule + fallback timer: pausing the linked timer must disable watch eligibility too.
	linkedTimer := &Timer{
		ID:            "mw2",
		Spec:          "in 30m",
		Thread:        mainThread,
		Text:          "等待部署回执",
		Enabled:       true,
		CreatedAt:     now,
		NextRun:       now.Add(30 * time.Minute),
		LinkedWatchID: "wr1",
	}
	linkedWatch := &ExtWatchRule{
		ID:            "wr1",
		Kind:          "watch",
		Action:        watchActionWake,
		Enabled:       true,
		Once:          true,
		LinkedTimerID: "mw2",
		TargetThread:  mainThread,
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     now.Add(30 * time.Minute),
		Filter: WatchFilter{
			Channel:  larkxID,
			Chats:    []string{"oc_chat_2"},
			Keywords: []string{"部署完成"},
		},
	}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{wakeTimer, linkedTimer}
	sp.watches = []*ExtWatchRule{linkedWatch}
	if err := writeTimerRow(sp.db, wakeTimer); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeTimerRow(sp.db, linkedTimer); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := writeWatchRule(sp.db, linkedWatch); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Pause both conditional timers via API with authorized watch caller.
	if rec := doAuthTimerJSON(mux, tok, "POST", "/api/super/timers/mw1/pause", nil); rec.Code != 200 {
		t.Fatalf("pause mw1: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuthTimerJSON(mux, tok, "POST", "/api/super/timers/mw2/pause", nil); rec.Code != 200 {
		t.Fatalf("pause mw2: %d %s", rec.Code, rec.Body.String())
	}

	ev1 := IngressEvent{
		Live: true, Channel: larkxID, Chat: "oc_chat_1", MsgID: "msg-1", MsgKey: "larkx:msg-1",
		Text: "老板已批准本次发布", SenderName: "Alice", At: now.Add(2 * time.Minute),
	}
	ev2 := IngressEvent{
		Live: true, Channel: larkxID, Chat: "oc_chat_2", MsgID: "msg-2", MsgKey: "larkx:msg-2",
		Text: "生产部署完成", SenderName: "Bob", At: now.Add(2 * time.Minute),
	}

	evalOnce := func(ev IngressEvent, at time.Time) (bool, ingressEvalResult) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		pre := sp.mayMatchIngressWatchLocked(ev, at)
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		staged := map[string]*Thread{}
		res, err := sp.evalIngressInTxLocked(tx, ev, at, false, staged, nil)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := persistStagedThreads(tx, staged); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		sp.applyIngressEvalLocked(res, staged)
		return pre, res
	}

	evalAt := now.Add(2 * time.Minute)
	sp.mu.Lock()
	if sp.hasActiveWatchOrWakeTimerLocked(evalAt) {
		sp.mu.Unlock()
		t.Fatalf("hasActiveWatchOrWakeTimerLocked should be false when both conditional timers are paused")
	}
	if _, ok := sp.watchRuleDeadlineLocked(linkedWatch); ok {
		sp.mu.Unlock()
		t.Fatalf("watchRuleDeadlineLocked should be false when linked timer is paused")
	}
	sp.mu.Unlock()

	if pre, res := evalOnce(ev1, evalAt); pre || len(res.triggers) != 0 {
		t.Fatalf("paused wake-on timer matched! pre=%v triggers=%d", pre, len(res.triggers))
	}
	if pre, res := evalOnce(ev2, evalAt); pre || len(res.triggers) != 0 {
		t.Fatalf("paused linked-watch timer matched! pre=%v triggers=%d", pre, len(res.triggers))
	}
	sp.mu.Lock()
	if !wakeTimer.Enabled || !wakeTimer.Paused {
		sp.mu.Unlock()
		t.Fatalf("mw1 must remain enabled+paused, got enabled=%v paused=%v", wakeTimer.Enabled, wakeTimer.Paused)
	}
	if !linkedTimer.Enabled || !linkedTimer.Paused || !linkedWatch.Enabled {
		sp.mu.Unlock()
		t.Fatalf("mw2/wr1 must remain intact while paused, got tm(%v,%v) rule(%v)", linkedTimer.Enabled, linkedTimer.Paused, linkedWatch.Enabled)
	}
	sp.mu.Unlock()

	// Advance clock and resume both; matching messages must now wake normally.
	clockMu.Lock()
	now = now.Add(5 * time.Minute)
	resumedAt := now
	clockMu.Unlock()
	if rec := doAuthTimerJSON(mux, tok, "POST", "/api/super/timers/mw1/resume", nil); rec.Code != 200 {
		t.Fatalf("resume mw1: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doAuthTimerJSON(mux, tok, "POST", "/api/super/timers/mw2/resume", nil); rec.Code != 200 {
		t.Fatalf("resume mw2: %d %s", rec.Code, rec.Body.String())
	}

	ev1After := ev1
	ev1After.MsgID, ev1After.MsgKey, ev1After.At = "msg-3", "larkx:msg-3", resumedAt.Add(time.Minute)
	ev2After := ev2
	ev2After.MsgID, ev2After.MsgKey, ev2After.At = "msg-4", "larkx:msg-4", resumedAt.Add(time.Minute)
	if pre, res := evalOnce(ev1After, resumedAt.Add(time.Minute)); !pre || len(res.triggers) != 1 {
		t.Fatalf("resumed wake-on timer should wake, got pre=%v triggers=%d", pre, len(res.triggers))
	}
	if pre, res := evalOnce(ev2After, resumedAt.Add(time.Minute)); !pre || len(res.triggers) != 1 {
		t.Fatalf("resumed linked-watch timer should wake, got pre=%v triggers=%d", pre, len(res.triggers))
	}
}

func TestTimerResumeLockRaceExpiredAtRejectsAndPreservesState(t *testing.T) {
	loc := time.FixedZone("hub", 8*3600)
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, loc)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	sp, mux := newTimerPauseTestServer(t, nowFn)

	origPausedAt := time.Date(2026, 12, 21, 9, 59, 0, 0, loc)
	origNextRun := time.Date(2026, 12, 21, 10, 1, 0, 0, loc)
	tm := &Timer{
		ID:       "m-at-race",
		Spec:     "at 2026-12-21 10:01",
		Thread:   mainThread,
		Text:     "一次性定点检查",
		Enabled:  true,
		Paused:   true,
		PausedAt: &origPausedAt,
		NextRun:  origNextRun,
	}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tm}
	if err := writeTimerRow(sp.db, tm); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	// Keep sp.mu locked while launching resume at 10:00, then advance clock past 10:01 before unlocking.
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doTimerJSON(mux, "POST", "/api/super/timers/m-at-race/resume", nil)
	}()
	time.Sleep(25 * time.Millisecond)
	clockMu.Lock()
	now = time.Date(2026, 12, 21, 10, 2, 0, 0, loc)
	clockMu.Unlock()
	sp.mu.Unlock()

	rec := <-done
	if rec.Code != 400 {
		t.Fatalf("resume after lock crossed expiry = %d %s, want 400", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !tm.Enabled || !tm.Paused || tm.PausedAt == nil || !tm.PausedAt.Equal(origPausedAt) || !tm.NextRun.Equal(origNextRun) {
		t.Fatalf("expired resume mutated timer state: enabled=%v paused=%v pausedAt=%v next=%v", tm.Enabled, tm.Paused, tm.PausedAt, tm.NextRun)
	}
}

func TestTimerPauseResumeEmitsSSEVersionEvent(t *testing.T) {
	loc := time.FixedZone("hub", 8*3600)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, loc)
	sp, mux := newTimerPauseTestServer(t, func() time.Time { return now })
	secret := "SECRET_RECURRING_TIMER_PAYLOAD"
	tm := &Timer{
		ID:      "m-sse",
		Spec:    "daily 09:00",
		Thread:  mainThread,
		Title:   "周期巡检",
		Text:    secret,
		Enabled: true,
		NextRun: time.Date(2026, 12, 22, 9, 0, 0, 0, loc),
	}
	sp.mu.Lock()
	sp.st.Timers = []*Timer{tm}
	if err := writeTimerRow(sp.db, tm); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	srv := sp.s
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.streamState(w, r)
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events?workers=summary", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	versions := make(chan string, 16)
	var leakedMu sync.Mutex
	leaked := false
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var eventName string
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, secret) {
				leakedMu.Lock()
				leaked = true
				leakedMu.Unlock()
			}
			if strings.HasPrefix(line, "event: ") {
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			} else if strings.HasPrefix(line, "data: ") && eventName == "timers-version" {
				versions <- strings.TrimSpace(strings.TrimPrefix(line, "data: "))
				eventName = ""
			} else if line == "" {
				eventName = ""
			}
		}
	}()

	waitVer := func(stage string) string {
		t.Helper()
		select {
		case v := <-versions:
			return v
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for timers-version SSE event at %s", stage)
			return ""
		}
	}

	v0 := waitVer("initial")
	if rec := doTimerJSON(mux, "POST", "/api/super/timers/m-sse/pause", nil); rec.Code != 200 {
		t.Fatalf("pause m-sse: %d %s", rec.Code, rec.Body.String())
	}
	v1 := waitVer("after pause")
	if v1 == v0 {
		t.Fatalf("timers-version did not change after pause: %q == %q", v1, v0)
	}
	if rec := doTimerJSON(mux, "POST", "/api/super/timers/m-sse/resume", nil); rec.Code != 200 {
		t.Fatalf("resume m-sse: %d %s", rec.Code, rec.Body.String())
	}
	v2 := waitVer("after resume")
	if v2 == v1 {
		t.Fatalf("timers-version did not change after resume: %q == %q", v2, v1)
	}

	cancel()
	leakedMu.Lock()
	if leaked {
		leakedMu.Unlock()
		t.Fatalf("SSE stream leaked timer text payload")
	}
	leakedMu.Unlock()
}
