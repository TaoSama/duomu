package duomu

import (
	"database/sql"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkbenchAgendaDecisionIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	start := time.Date(2026, 12, 2, 0, 0, 0, 0, time.FixedZone("viewer", 8*3600))
	day := wbAgendaDay{start, start.AddDate(0, 0, 1)}
	closeDB := func(db *sql.DB) {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}
	checkPlan := func(db *sql.DB, want ...string) {
		t.Helper()
		rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+wbAgendaDecisionQuery,
			day.from.Unix(), day.to.Unix(), day.from.Unix(), day.to.Unix())
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, part := range want {
			if !slices.ContainsFunc(plan, func(detail string) bool { return strings.Contains(detail, part) }) {
				t.Fatalf("query plan %v is missing %q", plan, part)
			}
		}
		t.Log(plan)
	}
	scanned := func() map[string]*Entry {
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer closeDB(db)
		if _, err := db.Exec("DROP INDEX entries_reply_at; DROP INDEX entries_decision_done_at"); err != nil {
			t.Fatal(err)
		}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, entry := range []*Entry{
			{ID: "e1", Role: "user", Re: &Quote{Entry: "e0"}, At: day.from},
			{ID: "e2", Role: "user", Re: &Quote{Entry: "e0"}, At: day.to},
			{ID: "e3", Role: "event", At: day.from},
			{ID: "e4", Role: "event", At: day.from.Add(-time.Hour),
				Ask: &DialogAsk{Done: &Answer{At: day.to.Add(-100 * time.Microsecond)}}},
			{ID: "e5", Role: "event", At: day.from.Add(-time.Hour),
				Ask: &DialogAsk{Done: &Answer{At: day.to}}},
		} {
			if err := writeEntry(tx, entry); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		checkPlan(db, "SCAN entries")
		entries, err := (&Super{db: db}).wbAgendaDecisionEntries(t.Context(), day)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}()
	if ids := slices.Sorted(maps.Keys(scanned)); !slices.Equal(ids, []string{"e1", "e4", "e5"}) {
		t.Fatalf("scan found %v", ids)
	}

	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(db)
	checkPlan(db, "MULTI-INDEX OR", "SEARCH entries USING INDEX entries_reply_at (at>? AND at<?)",
		"SEARCH entries USING INDEX entries_decision_done_at (<expr>>? AND <expr><?)")
	indexed, err := (&Super{db: db}).wbAgendaDecisionEntries(t.Context(), day)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(indexed, scanned) {
		t.Fatalf("index candidates differ from the scan: indexed %v, scanned %v",
			slices.Sorted(maps.Keys(indexed)), slices.Sorted(maps.Keys(scanned)))
	}
}

func TestWorkbenchAgendaTimerRuns(t *testing.T) {
	loc := time.FixedZone("hub", 8*3600)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, loc) }
	friday := wbAgendaDay{at(4, 0, 0), at(5, 0, 0)}
	saturday := wbAgendaDay{at(5, 0, 0), at(6, 0, 0)}
	for _, tc := range []struct {
		name, spec string
		day        wbAgendaDay
		next       time.Time
		enabled    bool
		want       []time.Time
	}{
		{"daily from prior day", "daily 09:00", friday, at(3, 9, 0), true, []time.Time{at(4, 9, 0)}},
		{"weekday from prior day", "weekdays 09:00", friday, at(3, 9, 0), true, []time.Time{at(4, 9, 0)}},
		{"weekend skipped", "weekdays 09:00", saturday, at(3, 9, 0), true, nil},
		{"weekly accepted", "weekly thu,fri 09:00", friday, at(3, 9, 0), true, []time.Time{at(4, 9, 0)}},
		{"weekly skipped", "weekly thu 09:00", friday, at(3, 9, 0), true, nil},
		{"daily multi clock", "daily 10:35,13:30,16:30", friday, at(3, 10, 35), true, []time.Time{at(4, 10, 35), at(4, 13, 30), at(4, 16, 30)}},
		{"daily multi clock after first slot", "daily 10:35,13:30,16:30", friday, at(4, 13, 30), true, []time.Time{at(4, 13, 30), at(4, 16, 30)}},
		{"weekly multi clock accepted", "weekly tue,fri 10:10,16:10", friday, at(3, 10, 10), true, []time.Time{at(4, 10, 10), at(4, 16, 10)}},
		{"weekdays multi clock weekend skipped", "weekdays 10:10,16:10", saturday, at(3, 10, 10), true, nil},
		{"interval anchored", "every 8h30m", friday, at(3, 20, 45), true, []time.Time{at(4, 5, 15), at(4, 13, 45), at(4, 22, 15)}},
		{"one shot inside", "at 2026-12-04 00:00", friday, at(4, 0, 0), true, []time.Time{at(4, 0, 0)}},
		{"exclusive end", "in 1h", friday, at(5, 0, 0), true, nil},
		{"before first occurrence", "daily 09:00", friday, at(6, 9, 0), true, nil},
		{"disabled", "daily 09:00", friday, at(4, 9, 0), false, nil},
		{"malformed", "every 0s", friday, at(4, 9, 0), true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.day.timerRuns(Timer{Spec: tc.spec, NextRun: tc.next, Enabled: tc.enabled})
			if !slices.EqualFunc(got, tc.want, time.Time.Equal) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	viewer := wbAgendaDay{time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)}
	got := viewer.timerRuns(Timer{Spec: "daily 04:00", NextRun: at(3, 4, 0), Enabled: true})
	if !slices.EqualFunc(got, []time.Time{at(5, 4, 0)}, time.Time.Equal) {
		t.Fatalf("viewer day got %v", got)
	}
	gotMulti := viewer.timerRuns(Timer{Spec: "daily 04:00,10:00,20:00", NextRun: at(3, 4, 0), Enabled: true})
	wantMulti := []time.Time{at(4, 10, 0), at(4, 20, 0), at(5, 4, 0)}
	if !slices.EqualFunc(gotMulti, wantMulti, time.Time.Equal) {
		t.Fatalf("viewer multi day got %v, want %v", gotMulti, wantMulti)
	}
}

func TestWorkbenchAgendaPlanLimits(t *testing.T) {
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	day := wbAgendaDay{start, start.AddDate(0, 0, 1)}
	frequent := Timer{Spec: "every 1m", NextRun: start.Add(-time.Hour), Enabled: true}
	runs := day.timerRuns(frequent)
	last := start.Add(time.Duration(wbAgendaMaxRunsPerTimer-1) * time.Minute)
	if len(runs) != wbAgendaMaxRunsPerTimer || !runs[0].Equal(start) || !runs[len(runs)-1].Equal(last) {
		t.Fatalf("first runs not bounded: %v", runs)
	}
	sp, _, _ := newExtTestHub(t)
	for i := range wbAgendaMaxPlanRows/wbAgendaMaxRunsPerTimer + 1 {
		timer := frequent
		timer.Text = fmt.Sprintf("重复安排 %d", i)
		sp.st.Timers = append(sp.st.Timers, &timer)
	}
	sp.st.Timers = append(sp.st.Timers, &Timer{Spec: "in 1h", Text: "一次性安排", NextRun: start.Add(time.Hour), Enabled: true})
	sp.st.TaskFollowups = map[string]*TaskFollowup{
		"tasks/fallback.md": {Path: "tasks/fallback.md", NextAt: start.Add(time.Hour)},
	}
	rows := sp.wbAgendaPlan(day, start)
	if len(rows) != wbAgendaMaxPlanRows {
		t.Fatalf("got %d plan rows, want %d", len(rows), wbAgendaMaxPlanRows)
	}
	for _, title := range []string{"一次性安排", "fallback"} {
		if !slices.ContainsFunc(rows, func(row wbAgendaRow) bool { return row.Title == title }) {
			t.Fatalf("crowded out %q", title)
		}
	}
}

func TestWorkbenchAgendaHistoryAndFollowups(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	start := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	history := wbAgendaDay{start, start.AddDate(0, 0, 1)}
	plan := wbAgendaDay{start.AddDate(0, 0, 2), start.AddDate(0, 0, 3)}
	writeTaskProjectFixture(t, sp, "tasks/done/check.md", "# check · 核对记录\n")
	writeTaskProjectFixture(t, sp, "tasks/in-place.md", "# 尚未归档的结案\n")
	writeTaskProjectFixture(t, sp, "tasks/due.md", "说明\n# 检查后续进展\n")
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("# 不在记忆目录中的文件"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sp.memDir(), "tasks/done/in-place.md")); err != nil {
		t.Fatal(err)
	}
	sp.st.TaskFollowups = map[string]*TaskFollowup{
		"tasks/check.md":    {Path: "tasks/check.md", ClosedAt: start.Add(time.Hour), Outcome: taskOutcomeDone},
		"tasks/in-place.md": {Path: "tasks/in-place.md", ClosedAt: start.Add(7 * time.Hour), Outcome: taskOutcomeDone},
		"tasks/skipped.md":  {Path: "tasks/skipped.md", ClosedAt: start.Add(time.Hour), Outcome: "abandoned"},
		"tasks/today.md":    {Path: "tasks/today.md", ClosedAt: history.to, Outcome: taskOutcomeDone},
		"tasks/due.md":      {Path: "tasks/due.md", NextAt: plan.from.Add(time.Hour)},
	}
	sp.leaders.runs = map[string]leaderRun{
		"ok":      {Title: "验证结果", Card: "e90", State: "completed", FinishedAt: start.Add(2 * time.Hour)},
		"child":   {Parent: "ok", Title: "子会话完成", State: "completed", FinishedAt: start.Add(2 * time.Hour)},
		"skipped": {Title: "启动失败", State: "failed", FinishedAt: start.Add(2 * time.Hour)},
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []*Entry{
		{ID: "e1", Role: "collie", Text: "允许继续", Check: true, At: start.Add(-time.Hour)},
		{ID: "e2", Role: "user", Re: &Quote{Entry: "e1"}, At: start.Add(3 * time.Hour)},
		{ID: "e3", Role: "user", Re: &Quote{Entry: "e1"}, At: start.Add(4 * time.Hour)},
		{ID: "e4", Role: "event", Text: "确认设置", At: start.Add(-time.Hour),
			Ask: &DialogAsk{Done: &Answer{At: start.Add(5 * time.Hour)}}},
		{ID: "e5", Role: "event", Text: "普通事件", Tone: "done", At: start.Add(6 * time.Hour)},
		{ID: "e6", Role: "event", Text: "临近午夜的确认", At: start.Add(-time.Hour),
			Ask: &DialogAsk{Done: &Answer{At: history.to.Add(-100 * time.Microsecond)}}},
		{ID: "e7", Role: "event", Text: "次日零点的确认", At: start.Add(-time.Hour),
			Ask: &DialogAsk{Done: &Answer{At: history.to}}},
	} {
		if err := writeEntry(tx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rows, err := sp.wbAgendaHistory(t.Context(), history)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b wbAgendaRow) int { return a.At.Compare(b.At) })
	want := []string{"核对记录", "验证结果", "允许继续", "确认设置", "尚未归档的结案", "临近午夜的确认"}
	wantAt := []time.Time{start.Add(time.Hour), start.Add(2 * time.Hour), start.Add(3 * time.Hour),
		start.Add(5 * time.Hour), start.Add(7 * time.Hour), history.to.Add(-100 * time.Microsecond)}
	if len(rows) != len(want) {
		t.Fatalf("got %+v", rows)
	}
	for i, row := range rows {
		if row.Title != want[i] || row.Kind != "done" || !row.At.Equal(wantAt[i]) {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	if rows[1].Href != "#/collie?entry=e90" || rows[2].Key != "decision:e1" || rows[3].Href != "#/d/e4" {
		t.Fatalf("unexpected references: %+v", rows)
	}

	path := "/api/wb/agenda?mode=plan&from=" + plan.from.Format(time.RFC3339) + "&to=" + plan.to.Format(time.RFC3339)
	response := httptest.NewRecorder()
	sp.s.wbAgenda(response, httptest.NewRequest(http.MethodGet, path, nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "任务跟进") || !strings.Contains(response.Body.String(), "due.md") || !strings.Contains(response.Body.String(), "检查后续进展") {
		t.Fatalf("plan response: %d %s", response.Code, response.Body.String())
	}
}
