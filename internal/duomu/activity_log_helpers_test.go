package duomu

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// activityContains reports whether any stored activity row carries substr in
// its summary or any detail value.
func activityContains(t *testing.T, db *sql.DB, substr string) bool {
	t.Helper()
	for _, r := range activityRows(t, db) {
		if strings.Contains(r.Summary, substr) {
			return true
		}
		for _, v := range r.Detail {
			if strings.Contains(v, substr) {
				return true
			}
		}
	}
	return false
}

func countActivityKind(t *testing.T, db *sql.DB, kind string) int {
	t.Helper()
	n := 0
	for _, r := range activityRows(t, db) {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// newActivityTestSuper builds a Super with a real activity_logs table and an
// in-memory state, suitable for focused store/query tests.
func newActivityTestSuper(t *testing.T, now time.Time) *Super {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &Super{db: db, st: defaultState(), nowFn: func() time.Time { return now }}
}

// activityRows reads stored activity rows straight from SQLite in storage
// order (at ASC, id ASC), independent of the query projection.
func activityRows(t *testing.T, db *sql.DB) []ActivityLog {
	t.Helper()
	rows, err := db.Query(`SELECT id,at,first_at,category,kind,severity,machine,session,
		summary,detail_json,surfaced,dedup_key,merged_count,ref_id
		FROM activity_logs ORDER BY at ASC,id ASC`)
	if err != nil {
		t.Fatalf("query activity_logs: %v", err)
	}
	defer rows.Close()
	var out []ActivityLog
	for rows.Next() {
		var item ActivityLog
		var at, firstAt int64
		var detail string
		if err := rows.Scan(&item.ID, &at, &firstAt, &item.Category, &item.Kind, &item.Severity,
			&item.Machine, &item.Session, &item.Summary, &detail, &item.Surfaced, &item.DedupKey,
			&item.MergedCount, &item.RefID); err != nil {
			t.Fatalf("scan activity row: %v", err)
		}
		item.At = time.Unix(at, 0)
		item.FirstAt = time.Unix(firstAt, 0)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate activity rows: %v", err)
	}
	return out
}

func activityKinds(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows := activityRows(t, db)
	kinds := make([]string, 0, len(rows))
	for _, r := range rows {
		kinds = append(kinds, r.Kind)
	}
	return kinds
}

func insertRawActivityRow(t *testing.T, db *sql.DB, id string, at time.Time, category, kind, machine, summary string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO activity_logs
		(id,at,first_at,category,kind,severity,machine,session,summary,detail_json,surfaced,dedup_key,merged_count,ref_id)
		VALUES (?,?,?,?,?,'','','',?,'{}','','',1,'')`,
		id, at.Unix(), at.Unix(), category, kind, machine, summary); err != nil {
		t.Fatalf("insert raw activity row %s: %v", id, err)
	}
}
