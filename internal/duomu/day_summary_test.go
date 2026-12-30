package duomu

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type daySummaryHub struct {
	*Super
	t   *testing.T
	h   *extHost
	mu  sync.Mutex
	now time.Time
	// status and reply answer the next model calls; asked keeps what they got.
	status int
	reply  string
	asked  []string
	tasks  int
	during func() // runs while the model is answering
}

var daySummaryZone = time.FixedZone("hub", 8*3600)

func daySummaryAt(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, daySummaryZone)
}

// newDaySummaryHub is a hub on 9 December with a small model chosen for summaries.
func newDaySummaryHub(t *testing.T) *daySummaryHub {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	d := &daySummaryHub{Super: sp, t: t, h: h, now: daySummaryAt(9, 4, 0), status: http.StatusOK,
		reply: `{"overview":"处理了几件事。","points":[]}`}
	sp.nowFn = func() time.Time { d.mu.Lock(); defer d.mu.Unlock(); return d.now }
	sp.st.TaskFollowups = map[string]*TaskFollowup{}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		d.mu.Lock()
		during := d.during
		d.mu.Unlock()
		if during != nil {
			during()
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.asked = append(d.asked, string(body))
		if d.status != http.StatusOK {
			http.Error(w, "refused", d.status)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": d.reply}}}})
	}))
	t.Cleanup(model.Close)
	enableSmallModelForTest(t, h)
	// An earlier provider that could be called: it must never be picked by itself.
	d.provider("other", "https://api.example.invalid/v1", "other-model")
	p := d.provider("chosen", model.URL+"/v1", "chosen-model")
	d.choose(p.ID, "chosen-model")
	// The day before is out of the way.
	if err := sp.saveDaySummary(&daySummaryRow{Date: "2026-12-08", FinalizedAt: d.now}); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *daySummaryHub) provider(name, base, model string) SmallModelProvider {
	d.t.Helper()
	p, err := d.h.smallModel.upsertProvider(SmallModelUpsert{Name: name, Protocol: smallModelProtoOpenAIChat, BaseURL: base,
		Models: []string{model}, APIKey: "test-key-" + name})
	if err != nil {
		d.t.Fatal(err)
	}
	return p
}

func (d *daySummaryHub) choose(provider, model string) {
	d.t.Helper()
	d.post("/model", daySummaryChoice{provider, model}, http.StatusOK)
}

func (d *daySummaryHub) set(change func()) { d.mu.Lock(); defer d.mu.Unlock(); change() }

func (d *daySummaryHub) calls() int { d.mu.Lock(); defer d.mu.Unlock(); return len(d.asked) }

// finish closes n made-up tasks at the given time.
func (d *daySummaryHub) finish(at time.Time, n int) {
	d.Super.mu.Lock()
	defer d.Super.mu.Unlock()
	for range n {
		d.tasks++
		path := fmt.Sprintf("tasks/demo-%d.md", d.tasks)
		d.st.TaskFollowups[path] = &TaskFollowup{Path: path, ClosedAt: at, Outcome: taskOutcomeDone}
	}
}

// tick moves the clock, runs one check and reports how many times the model was called.
func (d *daySummaryHub) tick(at time.Time) int {
	d.t.Helper()
	before := d.calls()
	d.set(func() { d.now = at })
	d.daySummary.mu.Lock()
	d.daySummary.lastCheck = time.Time{}
	d.daySummary.mu.Unlock()
	d.checkDaySummary(d.t.Context())
	waitFor(d.t, "the check to end", func() bool { d.daySummary.mu.Lock(); defer d.daySummary.mu.Unlock(); return !d.daySummary.busy })
	return d.calls() - before
}

func (d *daySummaryHub) row(date string) *daySummaryRow {
	d.t.Helper()
	row, err := d.loadDaySummary(d.t.Context(), date)
	if err != nil {
		d.t.Fatal(err)
	}
	return row
}

func (d *daySummaryHub) serve(r *http.Request, want int) daySummaryView {
	d.t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/wb/day-summary", d.s.wbDaySummary)
	mux.HandleFunc("POST /refresh", d.s.wbDaySummaryRefresh)
	mux.HandleFunc("POST /dismiss", d.s.wbDaySummaryDismiss)
	mux.HandleFunc("POST /model", d.s.wbDaySummarySetModel)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != want {
		d.t.Fatalf("%s %s: status %d, want %d: %s", r.Method, r.URL, w.Code, want, w.Body)
	}
	var v daySummaryView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		d.t.Fatal(err)
	}
	return v
}

func (d *daySummaryHub) get(date, lang string) daySummaryView {
	d.t.Helper()
	return d.serve(httptest.NewRequest(http.MethodGet, "/api/wb/day-summary?date="+date+"&lang="+lang, nil), http.StatusOK)
}

func (d *daySummaryHub) post(path string, body any, want int) daySummaryView {
	d.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		d.t.Fatal(err)
	}
	return d.serve(httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw))), want)
}

func (d *daySummaryHub) expect(at time.Time, calls int) {
	d.t.Helper()
	if got := d.tick(at); got != calls {
		d.t.Fatalf("%s: %d model calls, want %d", at.Format("01-02 15:04"), got, calls)
	}
}

func TestDaySummaryFixedHours(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.expect(daySummaryAt(9, 11, 59), 0)
	d.expect(daySummaryAt(9, 12, 0), 1)
	d.expect(daySummaryAt(9, 12, 1), 0)
	d.expect(daySummaryAt(9, 18, 0), 0) // nothing new
	d.finish(daySummaryAt(9, 18, 30), 1)
	d.expect(daySummaryAt(9, 18, 31), 0) // the 18:00 write was skipped, not postponed
	d.expect(daySummaryAt(9, 22, 0), 1)
	if row := d.row("2026-12-09"); row.Auto != 2 || !row.Summary.At.Equal(daySummaryAt(9, 22, 0)) {
		t.Fatalf("row %+v", row)
	}
}

func TestDaySummaryExtraWrite(t *testing.T) {
	day := daySummaryDayAt(daySummaryAt(9, 13, 0))
	at := func(hour, minute, n int) []time.Time {
		return slices.Repeat([]time.Time{daySummaryAt(9, hour, minute)}, n)
	}
	written := func(hour, minute, auto int) *daySummaryRow {
		return &daySummaryRow{Auto: auto, Summary: &daySummaryText{At: daySummaryAt(9, hour, minute)}}
	}
	for name, c := range map[string]struct {
		now  time.Time
		row  *daySummaryRow
		done []time.Time
		want string
	}{
		"five things, two and a half hours": {daySummaryAt(9, 14, 30), written(12, 0, 1), at(13, 0, 5), daySummaryExtraKey},
		"four things":                       {daySummaryAt(9, 14, 30), written(12, 0, 1), at(13, 0, 4), ""},
		"a minute too soon":                 {daySummaryAt(9, 14, 29), written(12, 0, 1), at(13, 0, 5), ""},
		"an hour before the fixed one":      {daySummaryAt(9, 17, 0), written(12, 0, 1), at(16, 59, 5), daySummaryExtraKey},
		"within that hour":                  {daySummaryAt(9, 17, 1), written(12, 0, 1), at(17, 0, 5), ""},
		"the fixed hours need the rest":     {daySummaryAt(9, 15, 0), written(12, 0, 2), at(13, 0, 9), ""},
		"in the morning":                    {daySummaryAt(9, 9, 0), &daySummaryRow{}, at(8, 0, 9), ""},
		"after the last fixed hour":         {daySummaryAt(10, 1, 0), written(22, 0, 3), at(23, 0, 9), ""},
		"a late start catches up once":      {daySummaryAt(9, 15, 0), &daySummaryRow{}, at(9, 0, 1), "12:00"},
	} {
		if got := day.due(c.now, c.row, func(until time.Time) bool {
			return slices.ContainsFunc(c.done, func(at time.Time) bool { return at.After(c.row.coveredTo()) && !at.After(until) })
		}, c.done); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestDaySummaryDailyLimitAndFinal(t *testing.T) {
	d := newDaySummaryHub(t)
	total := 0
	// Two things finish every ten minutes, around the clock.
	for at := daySummaryAt(9, 0, 0); at.Before(daySummaryAt(10, 4, 0)); at = at.Add(10 * time.Minute) {
		d.finish(at, 2)
		total += d.tick(at)
	}
	if total != 4 || d.row("2026-12-09").Auto != 4 || d.row("2026-12-10").Auto != 0 {
		t.Fatalf("%d writes before the final one", total)
	}
	if v := d.get("2026-12-09", "zh"); v.State != "ready" || v.CanRefresh || !v.Summary.At.Equal(daySummaryAt(9, 22, 0)) {
		t.Fatalf("yesterday, before 04:00: %+v", v)
	}
	if v := d.get("2026-12-10", "zh"); v.State != "none" || !v.CanRefresh {
		t.Fatalf("today, before 04:00: %+v", v)
	}
	d.expect(daySummaryAt(10, 4, 0), 1)
	row := d.row("2026-12-09")
	if row.Auto != daySummaryMaxAuto || !row.FinalizedAt.Equal(daySummaryAt(10, 4, 0)) || !row.Summary.At.Equal(daySummaryAt(10, 0, 0)) {
		t.Fatalf("final row %+v", row)
	}
	// Final is final, whatever turns up later.
	d.finish(daySummaryAt(9, 23, 0), 3)
	d.expect(daySummaryAt(10, 4, 5), 0)
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusConflict)
	if err := d.saveDaySummary(&daySummaryRow{Date: "2026-12-09"}); err != errDaySummaryTaken {
		t.Fatalf("overwrote a final summary: %v", err)
	}
	if v := d.get("2026-12-09", "zh"); v.State != "final" || v.FinalizedAt == nil || v.CanRefresh {
		t.Fatalf("final view %+v", v)
	}
}

func TestDaySummaryFinalWithoutNews(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 21, 0), 1)
	d.expect(daySummaryAt(9, 22, 0), 1)
	d.expect(daySummaryAt(10, 4, 0), 0)
	if v := d.get("2026-12-09", "zh"); v.State != "final" || !v.Summary.At.Equal(daySummaryAt(9, 22, 0)) {
		t.Fatalf("got %+v", v)
	}
	d.expect(daySummaryAt(11, 4, 0), 0)
	if v := d.get("2026-12-10", "zh"); v.State != "quiet" || v.Summary != nil {
		t.Fatalf("a day without anything: %+v", v)
	}
}

func TestDaySummaryAcrossMidnight(t *testing.T) {
	d := newDaySummaryHub(t)
	writeTaskProjectFixture(t, d.Super, "tasks/done/late.md", "# 深夜收尾\n")
	writeTaskProjectFixture(t, d.Super, "tasks/done/early.md", "# 零点之后\n")
	d.finish(daySummaryAt(9, 21, 0), 1)
	d.expect(daySummaryAt(9, 22, 0), 1)
	d.st.TaskFollowups["tasks/late.md"] = &TaskFollowup{Path: "tasks/late.md", ClosedAt: daySummaryAt(9, 23, 59), Outcome: taskOutcomeDone}
	d.st.TaskFollowups["tasks/early.md"] = &TaskFollowup{Path: "tasks/early.md", ClosedAt: daySummaryAt(10, 0, 1), Outcome: taskOutcomeDone}
	d.st.Entries = []*Entry{{ID: "e1", Role: "user", Thread: mainThread, Text: "零点整说的话", At: daySummaryAt(10, 0, 0)}}
	d.expect(daySummaryAt(9, 23, 59), 0)
	d.expect(daySummaryAt(10, 0, 0), 0)
	d.expect(daySummaryAt(10, 3, 59), 0)

	// Today can be asked for at once, yesterday waits for its final write.
	d.set(func() { d.now = daySummaryAt(10, 1, 0) })
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusConflict)
	d.post("/refresh", daySummaryRequest{Date: "2026-12-10"}, http.StatusAccepted)
	d.expect(daySummaryAt(10, 1, 0), 1)
	d.expect(daySummaryAt(10, 4, 0), 1)
	today, final := d.asked[1], d.asked[2]
	if !strings.Contains(today, "零点之后") || !strings.Contains(today, "零点整说的话") || strings.Contains(today, "深夜收尾") {
		t.Errorf("today's material: %s", today)
	}
	if !strings.Contains(final, "深夜收尾") || strings.Contains(final, "零点") || !strings.Contains(final, "日期：2026-12-09，记录到 这一天结束") {
		t.Errorf("yesterday's final material: %s", final)
	}
}

// A summary still being written at midnight stops at midnight.
func TestDaySummaryWrittenOverMidnight(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 23, 0), 1)
	d.set(func() { d.now = daySummaryAt(9, 23, 59) })
	job, err := d.planDaySummary(t.Context(), d.nowFn(), "2026-12-09", time.Time{})
	if err != nil || job == nil {
		t.Fatalf("plan: %+v %v", job, err)
	}
	d.finish(daySummaryAt(10, 0, 1), 1)
	d.set(func() { d.now = daySummaryAt(10, 0, 2) })
	if err := d.writeDaySummary(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if row := d.row("2026-12-09"); !row.Summary.At.Equal(daySummaryAt(10, 0, 0)) || strings.Contains(d.asked[0], "已结案：2 件") {
		t.Fatalf("row %+v", row.Summary)
	}
	d.expect(daySummaryAt(10, 4, 0), 0) // nothing is left for the final one to add
	if v := d.get("2026-12-09", "zh"); v.State != "final" {
		t.Fatalf("got %+v", v)
	}
	// A request the clock overtook is dropped, not moved to another day.
	d.finish(daySummaryAt(10, 23, 0), 1)
	d.set(func() { d.now = daySummaryAt(10, 23, 59) })
	d.post("/refresh", daySummaryRequest{Date: "2026-12-10"}, http.StatusAccepted)
	d.expect(daySummaryAt(11, 0, 0), 0)
	if v := d.get("2026-12-10", "zh"); v.State != "none" {
		t.Fatalf("got %+v", v)
	}
}

// Another process takes over exactly at a boundary: with the attempt on record
// it waits, and with the result on record it has nothing to do.
func TestDaySummaryTakeoverAtBoundary(t *testing.T) {
	d := newDaySummaryHub(t)
	takeover := func() *Super {
		return &Super{s: d.s, db: d.db, dir: d.dir, st: d.st, nowFn: d.nowFn}
	}
	planned := func(sp *Super, at time.Time) bool {
		t.Helper()
		d.set(func() { d.now = at })
		job, err := sp.planDaySummary(t.Context(), at, "", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return job != nil
	}
	d.finish(daySummaryAt(9, 23, 0), 1)
	midnight, four := daySummaryAt(10, 0, 0), daySummaryAt(10, 4, 0)
	if planned(d.Super, midnight) || planned(takeover(), midnight) {
		t.Fatal("midnight is no time to write")
	}
	if !planned(d.Super, four) {
		t.Fatal("the final write is due at 04:00")
	}
	if planned(takeover(), four) || planned(takeover(), four.Add(29*time.Minute)) {
		t.Fatal("the new hub repeated the final write")
	}
	d.expect(four.Add(30*time.Minute), 1)
	if planned(takeover(), four.Add(31*time.Minute)) || d.row("2026-12-09").Auto != 1 {
		t.Fatal("the new hub rewrote a final summary")
	}
}

func TestDaySummaryRestartDoesNotRepeat(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	// The hub stopped after recording the attempt, before the model answered.
	d.set(func() { d.now = daySummaryAt(9, 12, 0) })
	job, err := d.planDaySummary(t.Context(), daySummaryAt(9, 12, 0), "", time.Time{})
	if err != nil || job == nil {
		t.Fatalf("plan: %+v %v", job, err)
	}
	restarted := &Super{s: d.s, db: d.db, dir: d.dir, st: d.st, nowFn: d.nowFn}
	for minute, want := range map[int]bool{0: false, 29: false, 30: true} {
		now := daySummaryAt(9, 12, minute)
		if job, err := restarted.planDaySummary(t.Context(), now, "", time.Time{}); err != nil || (job != nil) != want {
			t.Fatalf("12:%02d after a restart: job %+v, err %v", minute, job, err)
		}
		if want {
			break
		}
	}
	// One that did finish is not written again.
	d.expect(daySummaryAt(9, 13, 0), 1)
	restarted.daySummary = daySummaries{}
	if job, err := restarted.planDaySummary(t.Context(), daySummaryAt(9, 13, 1), "", time.Time{}); err != nil || job != nil {
		t.Fatalf("wrote 12:00 twice: %+v %v", job, err)
	}
}

func TestDaySummaryOnlyOnTheActiveHub(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.s.ha = &haManager{role: "standby"}
	d.expect(daySummaryAt(9, 12, 0), 0)
	d.get("2026-12-09", "en")
	if d.daySummaryLang() != "zh" {
		t.Fatal("reading on a standby changed its database")
	}
	d.s.ha = nil
	d.expect(daySummaryAt(9, 12, 1), 1)
}

func TestDaySummaryUnconfigured(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	chosen := d.daySummaryChoice()
	d.choose("", "")
	d.expect(daySummaryAt(9, 12, 0), 0) // another provider could be called; it is not
	v := d.get("2026-12-09", "zh")
	if v.State != "unconfigured" || v.CanRefresh || v.Notice == nil || v.Notice.Code != "no_model" || v.Notice.Href != daySummaryChoiceHref {
		t.Fatalf("nothing chosen: %+v %+v", v, v.Notice)
	}
	d.post("/refresh", daySummaryRequest{Date: "2026-12-09"}, http.StatusConflict)
	d.post("/model", daySummaryChoice{"gone", "chosen-model"}, http.StatusBadRequest)

	// Closed once it comes back after 30 days, closed twice it stays away.
	dismiss := daySummaryRequest{Date: "2026-12-09", Kind: "unconfigured"}
	if v := d.post("/dismiss", dismiss, http.StatusOK); v.Notice != nil || v.State != "unconfigured" {
		t.Fatalf("dismissed: %+v", v)
	}
	model := d.s.daySummaryModel()
	hides := func(days int) bool {
		return d.loadDaySummaryNotice().hides("unconfigured", model.missing, model.configuration, daySummaryAt(9+days, 12, 0))
	}
	if !hides(29) || hides(30) {
		t.Fatal("the first dismissal should last 30 days")
	}
	d.set(func() { d.now = daySummaryAt(9+30, 12, 0) })
	d.post("/dismiss", daySummaryRequest{Date: "2027-01-08", Kind: "unconfigured"}, http.StatusOK)
	if !hides(3000) {
		t.Fatal("the second dismissal should be for good")
	}

	d.set(func() { d.now = daySummaryAt(9, 15, 0) })
	d.choose(chosen.ProviderID, chosen.Model)
	d.expect(daySummaryAt(9, 15, 0), 1) // catches up as soon as a model is chosen
	if v := d.get("2026-12-09", "zh"); v.State != "ready" || v.Notice != nil {
		t.Fatalf("after choosing: %+v", v)
	}

	// The chosen one disappears: ask again, keep what was written.
	if _, err := d.h.smallModel.deleteProvider(chosen.ProviderID); err != nil {
		t.Fatal(err)
	}
	d.finish(daySummaryAt(9, 17, 0), 2)
	d.expect(daySummaryAt(9, 18, 0), 0)
	if v := d.get("2026-12-09", "zh"); v.State != "unconfigured" || v.Notice == nil || v.Notice.Code != "no_model" || v.Summary == nil {
		t.Fatalf("after the provider was deleted: %+v", v)
	}
	if _, err := d.h.configure(featureSmallModel, func(x *ExtSetting) { x.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	if v := d.get("2026-12-09", "en"); v.Notice == nil || v.Notice.Code != "off" || v.Notice.Href != daySummarySmallModelHref {
		t.Fatalf("switched off: %+v", v.Notice)
	}
}

func TestDaySummaryModelChoice(t *testing.T) {
	d := newDaySummaryHub(t)
	d.provider("empty", "https://api.example.invalid/v1", "temp")
	if _, err := d.h.smallModel.upsertProvider(SmallModelUpsert{Name: "no key", Protocol: smallModelProtoOpenAIChat,
		BaseURL: "https://api.example.invalid/v1", Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	v := d.s.daySummaryModelView()
	if v.State != "ready" || v.Code != "" || v.Model != "chosen-model" || len(v.Providers) != 3 {
		t.Fatalf("got %+v", v)
	}
	choice, rev := v.daySummaryChoice, d.daySummary.rev.Load()
	d.choose("", "")
	if v := d.s.daySummaryModelView(); v.State != "unset" || v.Code != "no_model" || d.daySummary.rev.Load() == rev {
		t.Fatalf("cleared: %+v", v)
	}
	d.choose(choice.ProviderID, choice.Model)
	// Unticked in the provider's list: still shown as the choice, no longer usable.
	p, _, _ := d.h.smallModel.providerWithSecret(choice.ProviderID)
	if _, err := d.h.smallModel.upsertProvider(SmallModelUpsert{ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL, Models: []string{"another"}}); err != nil {
		t.Fatal(err)
	}
	if v := d.s.daySummaryModelView(); v.State != "unavailable" || v.Code != "no_model" || v.daySummaryChoice != choice {
		t.Fatalf("unticked: %+v", v)
	}
	d.post("/model", choice, http.StatusBadRequest)
}

func TestDaySummaryModelUnusable(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.expect(daySummaryAt(9, 12, 0), 1)
	first := d.get("2026-12-09", "zh").Summary

	// Whatever went wrong, it says so and waits for the next fixed hour.
	d.finish(daySummaryAt(9, 17, 0), 1)
	d.set(func() { d.status = http.StatusBadGateway })
	d.expect(daySummaryAt(9, 18, 0), 1)
	d.finish(daySummaryAt(9, 18, 10), 9)
	d.expect(daySummaryAt(9, 18, 30), 0)
	d.expect(daySummaryAt(9, 20, 45), 0)
	v := d.get("2026-12-09", "zh")
	if v.State != "failed" || v.Notice == nil || v.Notice.Code != "service" || v.Notice.Text == "" || v.Summary == nil || v.Summary.Text != first.Text {
		t.Fatalf("after the failure: %+v", v)
	}
	// Failed tries leave the day's writes alone.
	if auto := d.row("2026-12-09").Auto; auto != 1 {
		t.Fatalf("auto = %d", auto)
	}
	if v := d.post("/dismiss", daySummaryRequest{Date: "2026-12-09", Kind: "failed"}, http.StatusOK); v.Notice != nil {
		t.Fatalf("dismissed: %+v", v.Notice)
	}

	// A refused key is not retried, and being another reason it shows again.
	d.set(func() { d.status = http.StatusUnauthorized })
	d.expect(daySummaryAt(9, 22, 0), 1)
	d.expect(daySummaryAt(9, 23, 0), 0)
	if v := d.get("2026-12-09", "zh"); v.State != "failed" || v.Notice == nil || v.Notice.Code != "auth" {
		t.Fatalf("refused key: %+v", v)
	}
	// Changed settings are tried at once.
	d.set(func() { d.status = http.StatusOK })
	choice := d.daySummaryChoice()
	p, _, _ := d.h.smallModel.providerWithSecret(choice.ProviderID)
	if _, err := d.h.smallModel.upsertProvider(SmallModelUpsert{ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL,
		Models: p.Models, APIKey: "test-key-new"}); err != nil {
		t.Fatal(err)
	}
	d.expect(daySummaryAt(9, 23, 1), 1)
	if v := d.get("2026-12-09", "zh"); v.State != "ready" || v.Notice != nil {
		t.Fatalf("after the fix: %+v", v)
	}
	if views := d.resourceAlertViews(d.nowFn()); len(views) != 0 {
		t.Fatalf("a summary raised an alert: %+v", views)
	}
}

func TestDaySummaryManualRefresh(t *testing.T) {
	d := newDaySummaryHub(t)
	today := daySummaryRequest{Date: "2026-12-09", Lang: "zh"}
	d.set(func() { d.now = daySummaryAt(9, 10, 0) })
	if v := d.post("/refresh", today, http.StatusOK); v.State != "none" { // nothing to write about
		t.Fatalf("got %+v", v)
	}
	d.post("/refresh", daySummaryRequest{Date: "2026-12-10"}, http.StatusConflict)
	d.finish(daySummaryAt(9, 9, 0), 1)
	for range 3 { // tapped again and again before the hub takes it
		if v := d.post("/refresh", today, http.StatusAccepted); v.State != "writing" {
			t.Fatalf("got %+v", v)
		}
	}
	d.expect(daySummaryAt(9, 10, 0), 1)
	d.expect(daySummaryAt(9, 10, 1), 0)
	d.post("/refresh", today, http.StatusOK) // nothing new since
	d.finish(daySummaryAt(9, 10, 1), 1)
	d.post("/refresh", today, http.StatusTooManyRequests)
	if row := d.row("2026-12-09"); row.Auto != 0 || row.Manual != 1 {
		t.Fatalf("manual writes must not use the automatic ones: %+v", row)
	}
	for i := 1; i < daySummaryMaxManual; i++ {
		at := daySummaryAt(9, 10, 3*i)
		d.finish(at, 1)
		d.set(func() { d.now = at })
		d.post("/refresh", today, http.StatusAccepted)
		d.expect(at, 1)
	}
	// Asked for while the hub was starting its own write: one is enough.
	if job, err := d.planDaySummary(t.Context(), d.row("2026-12-09").coveredTo().Add(time.Second), "2026-12-09", time.Time{}); err != nil || job != nil {
		t.Fatalf("wrote twice in a row: %+v %v", job, err)
	}
	d.set(func() { d.now = daySummaryAt(9, 11, 0) })
	d.finish(daySummaryAt(9, 11, 0), 1)
	d.post("/refresh", today, http.StatusTooManyRequests)
	// The fixed hour and the final one still get theirs.
	d.expect(daySummaryAt(9, 12, 0), 1)
	d.finish(daySummaryAt(9, 23, 0), 1)
	d.expect(daySummaryAt(10, 4, 0), 1)

	// A failure the human asked for shows right away.
	d.finish(daySummaryAt(10, 9, 0), 1)
	d.set(func() { d.now, d.status = daySummaryAt(10, 9, 0), http.StatusTooManyRequests })
	d.post("/refresh", daySummaryRequest{Date: "2026-12-10"}, http.StatusAccepted)
	d.expect(daySummaryAt(10, 9, 0), 1)
	if v := d.get("2026-12-10", "en"); v.State != "failed" || v.Notice.Code != "rate" || v.Notice.Text != daySummaryReasons["en"]["rate"] {
		t.Fatalf("got %+v", v)
	}
}

func TestDaySummaryPaused(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.st.Settings.Paused = true
	d.expect(daySummaryAt(9, 12, 0), 0)
	d.st.Settings.Paused = false
	d.expect(daySummaryAt(9, 12, 1), 1)
}

func TestDaySummaryMaterialAndLinks(t *testing.T) {
	d := newDaySummaryHub(t)
	writeTaskProjectFixture(t, d.Super, "tasks/done/export.md", "# export · 导出修复\n文件正文第一段。\n\n文件正文最后一段。\n")
	writeTaskProjectFixture(t, d.Super, "tasks/retry.md", "# 重连压测\n文件正文里的进展。\n")
	d.st.TaskFollowups["tasks/export.md"] = &TaskFollowup{Path: "tasks/export.md", ClosedAt: daySummaryAt(9, 9, 0), Outcome: taskOutcomeDone}
	d.st.TaskFollowups["tasks/retry.md"] = &TaskFollowup{Path: "tasks/retry.md", LastProgressAt: daySummaryAt(9, 10, 0), Detail: "任务说明里的进展", Evidence: "任务证据"}
	d.st.TaskFollowups["tasks/drop.md"] = &TaskFollowup{Path: "tasks/drop.md", ClosedAt: daySummaryAt(9, 9, 0), Outcome: "abandoned"}
	d.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "看看 导出\n为什么慢", At: daySummaryAt(9, 8, 0)},
		{ID: "e2", Role: "collie", Text: "灰度窗口选哪个？", Options: []string{"20:00", "明早 10:00"}, At: daySummaryAt(9, 11, 0)},
		{ID: "e3", Role: "collie", Thread: "ext:fake:room", Text: "外部会话的内容", At: daySummaryAt(9, 11, 0)},
		{ID: "e4", Role: "user", Thread: mainThread, Text: "password: hunter2hunter2X9", At: daySummaryAt(9, 11, 0)},
		{ID: "e5", Role: "event", Thread: mainThread, Text: "后台事件", At: daySummaryAt(9, 11, 0)},
		{ID: "e6", Role: "user", Thread: mainThread, Text: "昨天的话", At: daySummaryAt(8, 23, 59)},
	}
	d.leaders.runs = map[string]leaderRun{"r": {Title: "核对回归", State: "completed", Report: "汇报原文", Evidence: "任务证据", FinishedAt: daySummaryAt(9, 10, 30)}}
	d.set(func() {
		d.reply = "```json\n" + `{"overview":"导出修好了，压测还在跑。总共省了 99 小时。","points":[
			{"source":"t1","kind":"doing","title":"别的叫法","text":"已经改好。"},
			{"source":" [T2]","kind":"done","title":"压测","text":"第 7 轮通过。"},
			{"source":"t4","kind":"done","title":"导出为什么慢","text":""},
			{"source":"t1,t2","kind":"done","title":"说不清是哪条","text":""},
			{"source":"t9","kind":"done","title":"编出来的","text":"没有这件事"}]}` + "\n```"
	})
	d.expect(daySummaryAt(9, 12, 0), 1)
	for text, want := range map[string]bool{"已结案《导出修复》": true, "未结案《重连压测》": true, "已结案《核对回归》": true,
		"文件正文": false, "任务说明": false, "任务证据": false, "汇报原文": false, "看看 导出 为什么慢": true, "已结案：2 件": true, `"model":"chosen-model"`: true,
		"外部会话": false, "hunter2": false, "后台事件": false, "昨天的话": false, "tasks/drop": false, "{{": false} {
		if strings.Contains(d.asked[0], text) != want {
			t.Errorf("the model's input: contains %q = %v", text, !want)
		}
	}
	v := d.get("2026-12-09", "zh")
	if v.Summary.Text != "导出修好了，压测还在跑。" {
		t.Errorf("overview %q", v.Summary.Text)
	}
	want := []daySummaryPoint{
		{"done", "导出修复", "#/auto/memory?file=tasks%2Fdone%2Fexport.md", "已经改好。"},
		{"done", "导出为什么慢", "#/collie?entry=e1", ""},
		{"doing", "重连压测", "#/auto/memory?file=tasks%2Fretry.md", ""}, // 7 is in no record
		{"decide", "灰度窗口选哪个？", "#/d/e2", ""},
	}
	if !slices.Equal(v.Summary.Points, want) {
		t.Errorf("got %+v\nwant %+v", v.Summary.Points, want)
	}
}

// The page shortens a decision's title the way it does in the waiting list, so
// both must start from the same words.
func TestDaySummaryDecisionTitleIsTheWaitingListsSummary(t *testing.T) {
	d := newDaySummaryHub(t)
	text := "Move the nightly export to the morning shift or keep it at night: mornings are quieter"
	d.st.Entries = []*Entry{{ID: "e1", Role: "collie", Thread: mainThread, Text: text, Options: []string{"Move", "Keep"}, At: daySummaryAt(9, 11, 0)}}
	d.now = daySummaryAt(9, 12, 0)
	got := d.daySummaryDecisions(daySummaryDate(d.now))
	if len(got) != 1 || got[0].Title != text {
		t.Errorf("got %+v, want one titled %q", got, text)
	}
}

func TestDaySummaryCited(t *testing.T) {
	given := map[string]daySummaryItem{"t1": {id: "t1"}, "c2": {id: "c2"}, "t7": {id: "t7"}, "c7": {id: "c7"}}
	for source, want := range map[string]string{"t1": "t1", "c1": "t1", "t2": "c2", "[c2]": "c2", "2": "c2",
		"c3": "", "t7": "", "t1,c2": "", "": "", "t": "", "t12": "", "x-2": ""} {
		if got, ok := daySummaryCited(given, source); got.id != want || ok != (want != "") {
			t.Errorf("%q cites %q, want %q", source, got.id, want)
		}
	}
}

func TestDaySummaryDecisionsLeaveRoom(t *testing.T) {
	points := func(kinds ...string) (out []daySummaryPoint) {
		for i, kind := range kinds {
			out = append(out, daySummaryPoint{Kind: kind, Title: fmt.Sprint(i)})
		}
		return out
	}
	five := points("decide", "decide", "decide", "decide", "decide")
	for name, c := range map[string]struct {
		model, decisions []daySummaryPoint
		want, text       string
	}{
		"at most two decisions":      {points("doing", "done", "done", "blocked"), five, "done1 blocked3 decide0 decide1", "总起。还有 5 件等你定。"},
		"one decision":               {points("doing", "done", "done", "blocked"), five[:1], "done1 done2 blocked3 decide0", "总起。"},
		"a quiet model still counts": {points("doing"), five[:3], "doing0 decide0 decide1", "总起。还有 3 件等你定。"},
		"nothing else to say":        {nil, five, "decide0 decide1 decide2 decide3", "总起。还有 5 件等你定。"},
		"all of them fit":            {nil, five[:4], "decide0 decide1 decide2 decide3", "总起。"},
		"troubles leave room":        {points("blocked", "blocked", "done", "done"), five[:2], "done2 blocked0 decide0 decide1", "总起。"},
		"no decisions":               {points("doing", "done", "done", "blocked"), nil, "done1 done2 doing0 blocked3", "总起。"},
	} {
		got := daySummaryText{Lang: "zh", Text: "总起。", Points: c.model}.withDecisions(c.decisions)
		var kinds []string
		for _, p := range got.Points {
			kinds = append(kinds, p.Kind+p.Title)
		}
		if strings.Join(kinds, " ") != c.want || got.Text != c.text {
			t.Errorf("%s: %v %q", name, kinds, got.Text)
		}
	}
}

func TestDaySummaryDecisionCount(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.set(func() {
		d.reply = `{"overview":"修了导出。","points":[{"source":"t1","kind":"done","title":"","text":""}]}`
	})
	ask := func(n int) {
		d.Super.mu.Lock()
		defer d.Super.mu.Unlock()
		d.st.Entries = nil
		for i := range n {
			d.st.Entries = append(d.st.Entries, &Entry{ID: fmt.Sprintf("e%d", i+1), Role: "collie", Thread: mainThread,
				Text: fmt.Sprintf("选哪个方案 %c？", 'A'+i), Options: []string{"甲", "乙"}, At: daySummaryAt(9, 10, i)})
		}
	}
	ask(3)
	d.expect(daySummaryAt(9, 12, 0), 1)
	check := func(state, text string, hrefs ...string) {
		t.Helper()
		v := d.get("2026-12-09", "zh")
		var got []string
		for _, p := range v.Summary.Points {
			if p.Kind == "decide" {
				got = append(got, p.Href)
			}
		}
		if v.State != state || v.Summary.Text != text || !slices.Equal(got, hrefs) {
			t.Fatalf("got %s %q %v", v.State, v.Summary.Text, got)
		}
	}
	check("ready", "修了导出。还有 3 件等你定。", "#/d/e1", "#/d/e2") // the longest waits first
	check("ready", "修了导出。还有 3 件等你定。", "#/d/e1", "#/d/e2") // and not added up
	ask(2)
	check("ready", "修了导出。", "#/d/e1", "#/d/e2") // answered ones leave at once
	ask(4)
	d.finish(daySummaryAt(9, 23, 0), 1)
	d.expect(daySummaryAt(10, 4, 0), 1)
	ask(0)
	check("final", "修了导出。还有 4 件等你定。", "#/d/e1", "#/d/e2") // kept as it was when closed
	if strings.Contains(d.asked[1], "等你定") {
		t.Fatal("the count is the hub's, not the model's")
	}
}

func TestDaySummaryUnusableReplyAndLanguage(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.get("2026-12-09", "en")
	for i, reply := range []string{"对不起，我不能", `{"overview":"","points":[]}`, `{"overview":"做完了 88 件。"}`} {
		d.set(func() { d.reply = reply })
		d.expect(daySummaryAt(9, daySummaryHours[i], 0), 1)
		if row := d.row("2026-12-09"); row.Summary != nil || row.Attempt.Code != "reply" {
			t.Fatalf("%q: %+v", reply, row.Attempt)
		}
	}
	if !strings.Contains(d.asked[0], "都用英文") {
		t.Fatal("the summary should follow the interface language")
	}
}

func TestDaySummaryInputBudget(t *testing.T) {
	items := []daySummaryItem{{id: "t1", kind: "done", title: "任务", at: daySummaryAt(9, 5, 0)}}
	for i := range 400 {
		items = append(items, daySummaryItem{id: fmt.Sprintf("c%d", i+2), text: strings.Repeat("字", daySummaryItemRunes), at: daySummaryAt(9, 6, 0)})
	}
	input, given := daySummaryInput(items, 1, daySummaryDayAt(daySummaryAt(9, 22, 0)), daySummaryAt(9, 22, 0))
	if n := len([]rune(input)); n > daySummaryInputRunes {
		t.Fatalf("%d characters", n)
	}
	if _, ok := given["t1"]; !ok || given["c401"].id == "" || given["c2"].id != "" {
		t.Fatal("tasks and the latest talk should be kept, the oldest talk dropped")
	}
}

func TestDaySummaryDayBoundary(t *testing.T) {
	for _, c := range []struct {
		now  time.Time
		want string
	}{{daySummaryAt(8, 23, 59), "2026-12-08"}, {daySummaryAt(9, 0, 0), "2026-12-09"}, {daySummaryAt(9, 3, 59), "2026-12-09"}} {
		if got := daySummaryDayAt(c.now).date; got != c.want {
			t.Errorf("%s belongs to %s, want %s", c.now, got, c.want)
		}
	}
	day := daySummaryDayAt(daySummaryAt(9, 12, 0))
	if !day.finalAt().Equal(daySummaryAt(10, 4, 0)) || day.previous().date != "2026-12-08" {
		t.Fatalf("day %+v", day)
	}
}

func TestDaySummaryWiring(t *testing.T) {
	d := newDaySummaryHub(t)
	d.finish(daySummaryAt(9, 9, 0), 1)
	d.set(func() { d.now = daySummaryAt(9, 12, 0) })
	d.s.token = "test-token"
	ensureMap(&d.unanswered)
	mux := http.NewServeMux()
	d.s.wbRoutes(mux)
	get := func() (int, daySummaryView) {
		r := httptest.NewRequest(http.MethodGet, "/api/wb/day-summary?date=2026-12-09", nil)
		r.Header.Set("Authorization", "Bearer "+d.s.token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var v daySummaryView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return w.Code, v
	}
	d.Super.tick(t.Context())
	if code, _ := get(); code != http.StatusConflict || d.calls() != 0 {
		t.Fatalf("workbench off: status %d, %d model calls", code, d.calls())
	}
	turnOnWorkbench(t, d.h)
	rev := d.daySummary.rev.Load()
	d.Super.tick(t.Context())
	waitFor(t, "the noon summary", func() bool { _, v := get(); return v.State == "ready" })
	if d.calls() != 1 || d.s.superCompactState(false).DaySummaryRev == rev {
		t.Fatalf("%d model calls, revision still %d", d.calls(), rev)
	}
}
