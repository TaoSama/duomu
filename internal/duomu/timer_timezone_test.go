package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestTimerTimezonePersistsAcrossSQLiteReloadAndDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("America/New_York tzdata unavailable: %v", err)
	}
	sp, _, _ := newExtTestHub(t)
	s := withTestSuper(&Server{}, sp)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)

	call := func(path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest(http.MethodPost, path, &buf)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// Create a daily 09:00 New York timer and verify Timezone is saved.
	w := call("/api/super/timers", map[string]any{
		"spec":     "daily 09:00",
		"text":     "ny morning check",
		"timezone": "America/New_York",
	})
	if w.Code != 200 {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	var created Timer
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.Timezone != "America/New_York" {
		t.Fatalf("created.Timezone=%q, want America/New_York", created.Timezone)
	}

	// Anchor on 2027-03-13 09:00 EST (day before US DST spring-forward), save to SQLite, and reload.
	preDST := time.Date(2027, 3, 13, 9, 0, 0, 0, ny) // 14:00Z (-05:00)
	sp.mu.Lock()
	sp.st.Timers[0].NextRun = preDST
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("saveState: %v", err)
	}
	sp.mu.Unlock()

	reloadedState, err := loadState(sp.db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	if len(reloadedState.Timers) != 1 {
		t.Fatalf("reloaded %d timers, want 1", len(reloadedState.Timers))
	}
	reloaded := reloadedState.Timers[0]
	if reloaded.Timezone != "America/New_York" {
		t.Fatalf("reloaded.Timezone=%q, want America/New_York", reloaded.Timezone)
	}

	// Advance using a UTC clock right at 2027-03-13 14:00Z: next run must be 2027-03-14 09:00 EDT (13:00Z), not 10:00 EDT (14:00Z).
	reloaded.advance(preDST.UTC())
	wantPostDST := time.Date(2027, 3, 14, 9, 0, 0, 0, ny) // 13:00Z (-04:00)
	if !reloaded.NextRun.Equal(wantPostDST) {
		t.Fatalf("reloaded advance across DST = %v (UTC %v), want %v (UTC %v)",
			reloaded.NextRun, reloaded.NextRun.UTC(), wantPostDST, wantPostDST.UTC())
	}

	// Updating same literal spec between two IANA zones that share the same current offset
	// (America/Phoenix vs America/Denver in winter, both -07:00) must update Timezone.
	phoenix, err := time.LoadLocation("America/Phoenix")
	if err != nil {
		t.Skipf("America/Phoenix tzdata unavailable: %v", err)
	}
	denver, err := time.LoadLocation("America/Denver")
	if err != nil {
		t.Skipf("America/Denver tzdata unavailable: %v", err)
	}
	sp.mu.Lock()
	tzTimer := &Timer{
		ID:       sp.st.nextID("m"),
		Spec:     "daily 09:00",
		Thread:   mainThread,
		Text:     "mountain check",
		NextRun:  time.Date(2027, 3, 13, 9, 0, 0, 0, phoenix), // 16:00Z (-07:00)
		Enabled:  true,
		Timezone: "America/Phoenix",
	}
	sp.st.Timers = append(sp.st.Timers, tzTimer)
	sp.mu.Unlock()

	w = call("/api/super/timers/"+tzTimer.ID, map[string]any{
		"spec":     "daily 09:00",
		"timezone": "America/Denver",
	})
	if w.Code != 200 {
		t.Fatalf("same-offset zone switch status=%d body=%s", w.Code, w.Body.String())
	}
	var switched Timer
	if err := json.Unmarshal(w.Body.Bytes(), &switched); err != nil {
		t.Fatalf("decode switched: %v", err)
	}
	if switched.Timezone != "America/Denver" {
		t.Fatalf("switched.Timezone=%q, want America/Denver", switched.Timezone)
	}
	switched.NextRun = time.Date(2027, 3, 13, 9, 0, 0, 0, denver)
	switched.advance(switched.NextRun.UTC())
	wantDenverPostDST := time.Date(2027, 3, 14, 9, 0, 0, 0, denver) // 15:00Z (-06:00)
	if !switched.NextRun.Equal(wantDenverPostDST) {
		t.Fatalf("denver advance = %v, want %v", switched.NextRun, wantDenverPostDST)
	}
}

func TestWorkbenchAgendaUsesTimerTimezoneAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("America/New_York tzdata unavailable: %v", err)
	}
	sp, _, _ := newExtTestHub(t)

	// Simulate a timer reloaded from SQLite (NextRun carries only a fixed -05:00 offset,
	// while Timezone carries "America/New_York") on a UTC hub.
	preDSTFixed := time.Date(2027, 3, 13, 9, 0, 0, 0, time.FixedZone("", -5*3600))
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, &Timer{
		ID:       sp.st.nextID("m"),
		Spec:     "daily 09:00",
		Thread:   mainThread,
		Text:     "ny daily review",
		NextRun:  preDSTFixed,
		Enabled:  true,
		Timezone: "America/New_York",
	})
	sp.mu.Unlock()

	// Preview 2027-03-14 in UTC day boundaries: must show 13:00Z (09:00 EDT), not 09:00Z.
	day := wbAgendaDay{
		from: time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC),
		to:   time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC),
	}
	rows := sp.wbAgendaPlan(day, day.from)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(rows), rows)
	}
	want := time.Date(2027, 3, 14, 9, 0, 0, 0, ny) // 13:00Z
	if !rows[0].At.Equal(want) {
		t.Fatalf("wbAgendaPlan At=%v (UTC %v), want %v (UTC %v)",
			rows[0].At, rows[0].At.UTC(), want, want.UTC())
	}
}

func TestWorkbenchAgendaLegacyTimerFallsBackToHubTimezone(t *testing.T) {
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skipf("America/New_York tzdata unavailable: %v", err)
	}
	if _, err := time.LoadLocation("America/Chicago"); err != nil {
		t.Skipf("America/Chicago tzdata unavailable: %v", err)
	}

	// In-process check with two distinct historical offsets so at least one
	// differs from whatever time.Local the host uses, plus an unparseable timezone.
	sp, _, _ := newExtTestHub(t)
	rawTimers := []string{
		`{"id":"m1","spec":"daily 09:00","thread":"chat:main","text":"legacy-minus6","next_run":"2027-03-13T09:00:00-06:00","enabled":true}`,
		`{"id":"m2","spec":"daily 09:00","thread":"chat:main","text":"legacy-plus545","next_run":"2027-03-13T09:00:00+05:45","enabled":true}`,
		`{"id":"m3","spec":"daily 09:00","thread":"chat:main","text":"invalid-tz","next_run":"2027-03-13T09:00:00-06:00","enabled":true,"timezone":"Invalid/Zone"}`,
	}
	sp.mu.Lock()
	for _, raw := range rawTimers {
		var tm Timer
		if err := json.Unmarshal([]byte(raw), &tm); err != nil {
			sp.mu.Unlock()
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		sp.st.Timers = append(sp.st.Timers, &tm)
	}
	sp.mu.Unlock()

	wantLocal := time.Date(2027, 3, 14, 9, 0, 0, 0, time.Local)
	day := wbAgendaDay{
		from: time.Date(2027, 3, 14, 0, 0, 0, 0, time.Local).UTC(),
		to:   time.Date(2027, 3, 15, 0, 0, 0, 0, time.Local).UTC(),
	}
	rows := sp.wbAgendaPlan(day, day.from)
	got := map[string]time.Time{}
	for _, row := range rows {
		got[row.Title] = row.At
	}
	for _, title := range []string{"legacy-minus6", "legacy-plus545", "invalid-tz"} {
		at, ok := got[title]
		if !ok || !at.Equal(wantLocal) {
			t.Fatalf("%s At=%v (present=%v, UTC %v), want %v (UTC %v)",
				title, at, ok, at.UTC(), wantLocal, wantLocal.UTC())
		}
	}

	// Subprocess check with TZ=America/New_York simulating a Hub timezone change
	// across US DST spring-forward (2027-03-14): legacy -06:00 timer must preview
	// at 09:00 EDT (13:00Z), while persisted IANA/fixed zones keep their own zone.
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkbenchAgendaLegacyTimerHubTZSwitchHelper$")
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TZ=") && !strings.HasPrefix(kv, "COLLIE_TEST_WB_HUB_TZ=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "TZ=America/New_York", "COLLIE_TEST_WB_HUB_TZ=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("TZ=America/New_York helper failed: %v\n%s", err, out)
	}
}

func TestWorkbenchAgendaLegacyTimerHubTZSwitchHelper(t *testing.T) {
	if os.Getenv("COLLIE_TEST_WB_HUB_TZ") != "1" {
		return
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("America/New_York unavailable: %v", err)
	}
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("America/Chicago unavailable: %v", err)
	}
	sp, _, _ := newExtTestHub(t)
	rawTimers := []string{
		`{"id":"m1","spec":"daily 09:00","thread":"chat:main","text":"legacy-chicago","next_run":"2027-03-13T09:00:00-06:00","enabled":true}`,
		`{"id":"m2","spec":"daily 09:00","thread":"chat:main","text":"saved-chicago","next_run":"2027-03-13T09:00:00-06:00","enabled":true,"timezone":"America/Chicago"}`,
		`{"id":"m3","spec":"daily 09:00","thread":"chat:main","text":"saved-fixed","next_run":"2027-03-13T09:00:00-06:00","enabled":true,"timezone":"-06:00"}`,
	}
	sp.mu.Lock()
	for _, raw := range rawTimers {
		var tm Timer
		if err := json.Unmarshal([]byte(raw), &tm); err != nil {
			sp.mu.Unlock()
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		sp.st.Timers = append(sp.st.Timers, &tm)
	}
	sp.mu.Unlock()

	day := wbAgendaDay{
		from: time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC),
		to:   time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC),
	}
	rows := sp.wbAgendaPlan(day, day.from)
	got := map[string]time.Time{}
	for _, row := range rows {
		got[row.Title] = row.At
	}
	want := map[string]time.Time{
		"legacy-chicago": time.Date(2027, 3, 14, 9, 0, 0, 0, ny),                        // 13:00Z (Hub local EDT)
		"saved-chicago":  time.Date(2027, 3, 14, 9, 0, 0, 0, chicago),                   // 14:00Z (saved IANA CDT)
		"saved-fixed":    time.Date(2027, 3, 14, 9, 0, 0, 0, fixedOffsetLocation(-360)), // 15:00Z (saved -06:00)
	}
	for title, wantAt := range want {
		at, ok := got[title]
		if !ok || !at.Equal(wantAt) {
			t.Fatalf("%s At=%v (present=%v, UTC %v), want %v (UTC %v)",
				title, at, ok, at.UTC(), wantAt, wantAt.UTC())
		}
	}
}

func TestOneShotAtTimerDSTGapAndOverlap(t *testing.T) {
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skipf("America/New_York tzdata unavailable: %v", err)
	}
	if _, err := time.LoadLocation("Europe/Berlin"); err != nil {
		t.Skipf("Europe/Berlin tzdata unavailable: %v", err)
	}
	sp, _, _ := newExtTestHub(t)
	s := withTestSuper(&Server{}, sp)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/super/timers", s.superAddTimer)
	mux.HandleFunc("POST /api/super/timers/{id}", s.superUpdateTimer)

	call := func(path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest(http.MethodPost, path, &buf)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// Non-existent spring-forward time (New York 2027-03-14 02:30) must be rejected with or without 'at'.
	if w := call("/api/super/timers", map[string]any{
		"spec":     "at 2027-03-14 02:30",
		"text":     "dst gap",
		"timezone": "America/New_York",
	}); w.Code != 400 {
		t.Fatalf("gap without at status=%d body=%s, want 400", w.Code, w.Body.String())
	}
	if w := call("/api/super/timers", map[string]any{
		"spec":      "at 2027-03-14 02:30",
		"at":        "2027-03-14T02:30:00-05:00",
		"text":      "dst gap with fake offset",
		"timezone":  "America/New_York",
		"tz_offset": -300,
	}); w.Code != 400 {
		t.Fatalf("gap with fake offset status=%d body=%s, want 400", w.Code, w.Body.String())
	}

	// Ambiguous fall-back time (Berlin 2027-10-31 02:30): explicit RFC3339 'at' picks exact instant (first: 00:30Z).
	w := call("/api/super/timers", map[string]any{
		"spec":      "at 2027-10-31 02:30",
		"at":        "2027-10-31T02:30:00+02:00",
		"text":      "berlin overlap first",
		"timezone":  "Europe/Berlin",
		"tz_offset": 120,
	})
	if w.Code != 200 {
		t.Fatalf("berlin first status=%d body=%s", w.Code, w.Body.String())
	}
	var first Timer
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatalf("decode first: %v", err)
	}
	wantFirst := time.Date(2027, 10, 31, 0, 30, 0, 0, time.UTC)
	if !first.NextRun.Equal(wantFirst) {
		t.Fatalf("berlin first NextRun=%v (UTC %v), want %v", first.NextRun, first.NextRun.UTC(), wantFirst)
	}

	// Updating to the second overlap instant (+01:00 -> 01:30Z) must update NextRun even though spec string is identical.
	w = call("/api/super/timers/"+first.ID, map[string]any{
		"spec":      "at 2027-10-31 02:30",
		"at":        "2027-10-31T02:30:00+01:00",
		"timezone":  "Europe/Berlin",
		"tz_offset": 60,
	})
	if w.Code != 200 {
		t.Fatalf("berlin second status=%d body=%s", w.Code, w.Body.String())
	}
	var second Timer
	if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode second: %v", err)
	}
	wantSecond := time.Date(2027, 10, 31, 1, 30, 0, 0, time.UTC)
	if !second.NextRun.Equal(wantSecond) {
		t.Fatalf("berlin second NextRun=%v (UTC %v), want %v", second.NextRun, second.NextRun.UTC(), wantSecond)
	}

	// Legacy single-digit hour ('at 2027-03-15 9:00') must still be accepted while real DST gaps remain rejected.
	legacyParsed, err := parseSpec("at 2027-03-15 9:00", time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	wantLegacy := time.Date(2027, 3, 15, 9, 0, 0, 0, time.UTC)
	if err != nil || !legacyParsed.Equal(wantLegacy) {
		t.Fatalf("parseSpec single-digit hour = (%v, %v), want (%v, nil)", legacyParsed, err, wantLegacy)
	}
	w = call("/api/super/timers", map[string]any{
		"spec":     "at 2027-03-15 9:00",
		"text":     "legacy single-digit hour",
		"timezone": "UTC",
	})
	if w.Code != 200 {
		t.Fatalf("legacy single-digit hour API status=%d body=%s", w.Code, w.Body.String())
	}
	var legacyTimer Timer
	if err := json.Unmarshal(w.Body.Bytes(), &legacyTimer); err != nil {
		t.Fatalf("decode legacyTimer: %v", err)
	}
	if !legacyTimer.NextRun.Equal(wantLegacy) {
		t.Fatalf("legacyTimer NextRun=%v, want %v", legacyTimer.NextRun, wantLegacy)
	}
	if w := call("/api/super/timers", map[string]any{
		"spec":     "at 2027-03-15 9:00",
		"at":       "2027-03-15T09:00:00Z",
		"text":     "legacy single-digit hour with at",
		"timezone": "UTC",
	}); w.Code != 200 {
		t.Fatalf("legacy single-digit hour with at status=%d body=%s", w.Code, w.Body.String())
	}
	if w := call("/api/super/timers", map[string]any{
		"spec":     "at 2027-03-14 2:30",
		"text":     "single-digit dst gap",
		"timezone": "America/New_York",
	}); w.Code != 400 {
		t.Fatalf("single-digit dst gap status=%d body=%s, want 400", w.Code, w.Body.String())
	}

	// Mismatched 'at' wall clock vs 'spec' must be rejected.
	if w := call("/api/super/timers", map[string]any{
		"spec":     "at 2027-10-31 02:30",
		"at":       "2027-10-31T03:30:00+01:00",
		"text":     "mismatch",
		"timezone": "Europe/Berlin",
	}); w.Code != 400 {
		t.Fatalf("mismatched at status=%d body=%s, want 400", w.Code, w.Body.String())
	}
}
