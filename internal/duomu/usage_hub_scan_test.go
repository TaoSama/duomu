package duomu

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// usageScanErrDriver is a minimal database/sql driver whose single row carries
// a value of an unsupported Go type, forcing rows.Scan to fail deterministically
// (real SQLite storage classes all convert into the scan targets).
type usageScanErrDriver struct{}

func init() { sql.Register("collie-usage-scan-err-test", usageScanErrDriver{}) }

func (usageScanErrDriver) Open(string) (driver.Conn, error) { return &usageScanErrConn{}, nil }

type usageScanErrConn struct{}

func (*usageScanErrConn) Prepare(string) (driver.Stmt, error) { return &usageScanErrStmt{}, nil }
func (*usageScanErrConn) Close() error                        { return nil }
func (*usageScanErrConn) Begin() (driver.Tx, error) {
	return nil, errors.New("usage scan-err driver: transactions unsupported")
}

type usageScanErrStmt struct{}

func (*usageScanErrStmt) Close() error  { return nil }
func (*usageScanErrStmt) NumInput() int { return -1 }
func (*usageScanErrStmt) Exec([]driver.Value) (driver.Result, error) {
	return usageScanErrResult{}, nil
}
func (*usageScanErrStmt) Query([]driver.Value) (driver.Rows, error) {
	return &usageScanErrRows{}, nil
}

type usageScanErrResult struct{}

func (usageScanErrResult) LastInsertId() (int64, error) { return 0, nil }
func (usageScanErrResult) RowsAffected() (int64, error) { return 0, nil }

type usageScanErrRows struct {
	returned bool
}

func (*usageScanErrRows) Columns() []string { return []string{"machine_id", "sum"} }
func (*usageScanErrRows) Close() error      { return nil }

func (r *usageScanErrRows) Next(dest []driver.Value) error {
	if r.returned {
		return io.EOF
	}
	r.returned = true
	dest[0] = "node-b"
	dest[1] = struct{ unsupported bool }{unsupported: true}
	return nil
}

func TestUsageQueryRecentPerMinuteScanErrorLogged(t *testing.T) {
	ctx := context.Background()
	clock := newUsageSilentClock()
	logBuf := captureUsageLogs(t)

	fakeDB, err := sql.Open("collie-usage-scan-err-test", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fakeDB.Close() })
	h := &usageHub{
		db:                &usageDB{db: fakeDB},
		now:               clock.Now,
		lastErrLog:        map[string]time.Time{},
		backfillNotBefore: map[string]time.Time{},
		backfillFails:     map[string]int{},
	}

	// The Scan conversion error must be logged (throttled key) and aggregation
	// must stop with the local total (0 here), never silently skip the row.
	if got := h.queryRecentPerMinute(ctx, clock.Now(), nil); got != 0 {
		t.Fatalf("queryRecentPerMinute on Scan error = %d, want 0", got)
	}
	lines := usageLogLines(logBuf)
	if len(lines) != 1 {
		t.Fatalf("Scan error log lines = %d, want 1: %q", len(lines), logBuf.String())
	}
	if !strings.Contains(lines[0], "scan recent per-minute row") {
		t.Fatalf("expected explicit Scan error log, got %q", lines[0])
	}

	// Same clock: the shared db:recent-per-minute throttle key suppresses the
	// repeat just like the Query-error path.
	if got := h.queryRecentPerMinute(ctx, clock.Now(), nil); got != 0 {
		t.Fatalf("repeat query after Scan error = %d, want 0", got)
	}
	if lines := usageLogLines(logBuf); len(lines) != 1 {
		t.Fatalf("throttled Scan error lines = %d, want 1", len(lines))
	}
}
