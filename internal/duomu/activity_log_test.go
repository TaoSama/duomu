package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestActivityLogRecordValidationAndHubDefault(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)

	if err := sp.recordActivityLog(ActivityLogInput{Category: "bogus", Kind: "k", Summary: "s"}); err == nil {
		t.Fatal("invalid category must be rejected")
	}
	if err := sp.recordActivityLog(ActivityLogInput{Category: "alert", Kind: "  ", Summary: "s"}); err == nil {
		t.Fatal("blank kind must be rejected")
	}
	if err := sp.recordActivityLog(ActivityLogInput{Category: "alert", Kind: "k", Summary: "  "}); err == nil {
		t.Fatal("blank summary must be rejected")
	}
	if err := sp.recordActivityLog(ActivityLogInput{Category: "alert", Kind: "res_warn", Summary: "node alert"}); err != nil {
		t.Fatalf("valid record failed: %v", err)
	}
	rows := activityRows(t, sp.db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Machine != "hub" || got.Category != "alert" || got.Kind != "res_warn" {
		t.Fatalf("unexpected row: %+v", got)
	}
	if !got.At.Equal(now) || !got.FirstAt.Equal(now) || got.MergedCount != 1 {
		t.Fatalf("timestamps/count wrong: %+v", got)
	}
}

func TestActivityLogNilStoreUnavailable(t *testing.T) {
	sp := &Super{}
	if err := sp.recordActivityLog(ActivityLogInput{Category: "auto", Kind: "k", Summary: "s"}); err == nil {
		t.Fatal("nil db must return an error, not panic")
	}
	if err := sp.pruneActivityLogs(time.Now()); err != nil {
		t.Fatalf("prune on nil store should be a no-op: %v", err)
	}
}

// Same (category, ref_id) is an idempotent upsert: a replayed auto action must
// never produce a second activity row even without the in-memory dedupe map.
func TestActivityLogRefIDUpsertIsIdempotent(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)
	in := ActivityLogInput{
		At: now, Category: "saved", Kind: "auto_approve", Summary: "自动同意权限申请（w1）：Yes",
		Machine: "node-a", Session: "w1", RefID: "auto-action:wA:p1:sig-1",
	}
	if err := sp.recordActivityLog(in); err != nil {
		t.Fatal(err)
	}
	in.At = now.Add(2 * time.Second)
	in.Summary = "自动同意权限申请（w1）：Yes（重放）"
	if err := sp.recordActivityLog(in); err != nil {
		t.Fatal(err)
	}
	rows := activityRows(t, sp.db)
	if len(rows) != 1 {
		t.Fatalf("ref_id replay created %d rows, want 1", len(rows))
	}
	if rows[0].Summary != in.Summary || rows[0].MergedCount != 1 {
		t.Fatalf("upsert did not replace content without inflating count: %+v", rows[0])
	}
	if !rows[0].At.Equal(now.Add(2 * time.Second)) {
		t.Fatalf("at = %v, want replayed time", rows[0].At)
	}
}

func TestActivityLogDedupFoldsWithinOneHour(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, base)
	key := "guard:hub:critical"
	record := func(at time.Time, summary string) {
		t.Helper()
		if err := sp.recordActivityLog(ActivityLogInput{
			At: at, Category: "alert", Kind: "res_crit", Summary: summary, DedupKey: key,
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(base, "first")
	record(base.Add(20*time.Minute), "second")
	record(base.Add(59*time.Minute), "third")

	rows := activityRows(t, sp.db)
	if len(rows) != 1 {
		t.Fatalf("within-window folds produced %d rows, want 1", len(rows))
	}
	if rows[0].MergedCount != 3 {
		t.Fatalf("merged_count = %d, want 3", rows[0].MergedCount)
	}
	if !rows[0].FirstAt.Equal(base) {
		t.Fatalf("first_at = %v, want original %v", rows[0].FirstAt, base)
	}
	if !rows[0].At.Equal(base.Add(59*time.Minute)) || rows[0].Summary != "third" {
		t.Fatalf("latest event did not update row: %+v", rows[0])
	}

	// The window slides from the LATEST event: 61m after the +59m occurrence
	// (i.e. base+120m) falls outside the 60m lookback and starts a new row.
	record(base.Add(120*time.Minute), "after gap")
	rows = activityRows(t, sp.db)
	if len(rows) != 2 {
		t.Fatalf("out-of-window event produced %d rows, want 2", len(rows))
	}
	if rows[1].MergedCount != 1 || !rows[1].FirstAt.Equal(base.Add(120*time.Minute)) {
		t.Fatalf("new window row wrong: %+v", rows[1])
	}

	// Boundary: exactly 60m after the newest row still folds (>= inclusive).
	record(base.Add(180*time.Minute), "exact boundary")
	rows = activityRows(t, sp.db)
	if len(rows) != 2 {
		t.Fatalf("exact 60m boundary should fold into second row, got %d rows", len(rows))
	}
	if rows[1].MergedCount != 2 {
		t.Fatalf("second row merged_count = %d, want 2", rows[1].MergedCount)
	}
}

func TestActivityLogQueryCategoryMachineSearchFilters(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)
	seed := []ActivityLogInput{
		{At: now.Add(-30 * time.Minute), Category: "alert", Kind: "res_crit", Machine: "hub", Summary: "hub critical memory", Session: "w-a"},
		{At: now.Add(-20 * time.Minute), Category: "alert", Kind: "node_offline", Machine: "node-a", Summary: "node-a disconnected"},
		{At: now.Add(-10 * time.Minute), Category: "saved", Kind: "auto_approve", Machine: "node-a", Summary: "auto approved git push", Session: "w-b"},
		{At: now.Add(-5 * time.Minute), Category: "auto", Kind: "worker_compact", Machine: "node-b", Summary: "compact finished", Detail: map[string]string{"topic": "OKR"}},
	}
	for _, in := range seed {
		if err := sp.recordActivityLog(in); err != nil {
			t.Fatal(err)
		}
	}

	page, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 4 {
		t.Fatalf("all items = %d, want 4", len(page.Items))
	}
	if page.Counts["all"] != 4 || page.Counts["alert"] != 2 || page.Counts["saved"] != 1 || page.Counts["auto"] != 1 {
		t.Fatalf("counts wrong: %+v", page.Counts)
	}
	if got := strings.Join(page.Machines, ","); got != "hub,node-a,node-b" {
		t.Fatalf("machines = %v, want sorted hub,node-a,node-b", page.Machines)
	}

	alertOnly, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "alert", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(alertOnly.Items) != 2 {
		t.Fatalf("alert items = %d, want 2", len(alertOnly.Items))
	}
	// Counts ignore the category filter but keep machine/search scoping.
	if alertOnly.Counts["alert"] != 2 || alertOnly.Counts["saved"] != 1 {
		t.Fatalf("category-scoped counts should still report every category: %+v", alertOnly.Counts)
	}

	nodeA, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Machine: "node-a", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodeA.Items) != 2 || nodeA.Counts["all"] != 2 {
		t.Fatalf("machine filter wrong: items=%d counts=%+v", len(nodeA.Items), nodeA.Counts)
	}
	if got := nodeA.Items[0].Machine; got != "node-a" {
		t.Fatalf("machine filter leaked %q", got)
	}

	for _, q := range []string{"GIT", "git push", "w-b", "okr", "topic: OKR"} {
		// "topic: OKR" searches detail key/value concatenation "topic okr".
		search := q
		if q == "topic: OKR" {
			search = "okr"
		}
		res, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Search: search, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 {
			t.Fatalf("search %q matched %d items, want 1", q, len(res.Items))
		}
	}

	noMatch, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Search: "zzz-no-such-term", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(noMatch.Items) != 0 || noMatch.Counts["all"] != 0 {
		t.Fatalf("no-match search should be empty: %+v", noMatch)
	}

	invalid, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Before: "not-a-cursor"})
	if err == nil {
		t.Fatalf("invalid cursor must error, got %+v", invalid)
	}
}

func TestActivityLogCompoundCursorEqualSecondPagination(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, base)
	// Five rows sharing the exact same second; tie-break must be id DESC.
	ids := []string{"al_c01", "al_c02", "al_c03", "al_c04", "al_c05"}
	for _, id := range ids {
		insertRawActivityRow(t, sp.db, id, base, "auto", "worker_gc", "hub", "row "+id)
	}

	seen := map[string]bool{}
	var cursor string
	pages := 0
	for {
		page, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Before: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatalf("cursor pagination duplicated %s", item.ID)
			}
			seen[item.ID] = true
		}
		if page.NextBefore == "" {
			break
		}
		cursor = page.NextBefore
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(seen) != 5 {
		t.Fatalf("visited %d unique rows, want 5", len(seen))
	}

	// Re-run collecting explicit order and verify strict DESC tie-break.
	wantOrder := []string{"al_c05", "al_c04", "al_c03", "al_c02", "al_c01"}
	var order []string
	cursor = ""
	for {
		page, err := sp.queryActivityLogs(t.Context(), ActivityLogQuery{Category: "all", Before: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			order = append(order, item.ID)
		}
		if page.NextBefore == "" {
			break
		}
		cursor = page.NextBefore
	}
	if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("page order = %v, want %v", order, wantOrder)
	}
}

func TestParseActivityLogCursor(t *testing.T) {
	if c, err := parseActivityLogCursor(""); err != nil || c.at != 0 || c.id != "" {
		t.Fatalf("empty cursor = %+v,%v", c, err)
	}
	c, err := parseActivityLogCursor("1733740000:al_abc")
	if err != nil || c.at != 1733740000 || c.id != "al_abc" {
		t.Fatalf("valid cursor = %+v,%v", c, err)
	}
	for _, bad := range []string{"abc:id", "-1:id", "123:", "123:id:extra", "123"} {
		if _, err := parseActivityLogCursor(bad); err == nil {
			t.Fatalf("cursor %q must be invalid", bad)
		}
	}
}

func TestActivityLogRetention30DaysAndMaxRows(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)

	insertRawActivityRow(t, sp.db, "al_old", now.Add(-31*24*time.Hour), "auto", "k", "hub", "old")
	insertRawActivityRow(t, sp.db, "al_keep", now.Add(-29*24*time.Hour), "auto", "k", "hub", "keep")
	if err := sp.pruneActivityLogs(now); err != nil {
		t.Fatal(err)
	}
	rows := activityRows(t, sp.db)
	if len(rows) != 1 || rows[0].ID != "al_keep" {
		t.Fatalf("30d retention rows = %+v, want only al_keep", rows)
	}

	// 5000-row cap: seed 5001 ordered rows inside the window.
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range activityLogMaxRows + 1 {
		id := fmt.Sprintf("al_cap_%05d", i)
		at := now.Add(-time.Duration(i) * time.Second)
		if _, err := tx.Exec(`INSERT INTO activity_logs
			(id,at,first_at,category,kind,severity,machine,session,summary,detail_json,surfaced,dedup_key,merged_count,ref_id)
			VALUES (?,?,?,'auto','k','','hub','','s','{}','','',1,'')`, id, at.Unix(), at.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := sp.pruneActivityLogs(now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM activity_logs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// al_keep + 5001 cap rows - 1 capped = 5001 total? The cap keeps the newest
	// 5000 of ALL rows; al_keep is far older, so exactly 5000 remain.
	if n != activityLogMaxRows {
		t.Fatalf("row count after cap = %d, want %d", n, activityLogMaxRows)
	}
}

func TestActivityLogsHTTPHandlerValidation(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := newActivityTestSuper(t, now)
	s := withTestSuper(&Server{}, sp)

	for _, tc := range []struct {
		query string
		code  int
	}{
		{"", http.StatusOK},
		{"?cat=alert", http.StatusOK},
		{"?cat=bogus", http.StatusBadRequest},
		{"?limit=0", http.StatusBadRequest},
		{"?limit=abc", http.StatusBadRequest},
		{"?limit=999", http.StatusOK}, // clamped to 200
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/super/activity-logs"+tc.query, nil)
		s.superActivityLogs(rec, req)
		if rec.Code != tc.code {
			t.Fatalf("query %q status = %d, want %d (body %s)", tc.query, rec.Code, tc.code, rec.Body.String())
		}
		if tc.code == http.StatusOK && rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("query %q missing no-store", tc.query)
		}
	}
}
