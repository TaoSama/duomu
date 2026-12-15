package duomu

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

const sqliteBusyResultCode = 5 // SQLITE_BUSY in the modernc driver's result-code table.

func openTxlockProbePool(t *testing.T, path, txlock string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_txlock="+txlock)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func isSQLiteBusy(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteBusyResultCode {
		return true
	}
	return strings.Contains(err.Error(), "SQLITE_BUSY")
}

// The metrics and usage hubs each open their own *sql.DB pool on the same
// metrics.db, running SELECT-then-INSERT transactions. With default DEFERRED
// transactions, two pools holding read locks collide the instant both upgrade
// to writers: SQLite returns SQLITE_BUSY immediately instead of waiting.
func TestMetricsUsagePoolsImmediateTxlockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), metricsDBFilename)
	setup := openTxlockProbePool(t, path, "immediate")
	if _, err := setup.Exec(`CREATE TABLE tx_probe(id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT)`); err != nil {
		t.Fatal(err)
	}
	setup.Close()

	pools := make([]*sql.DB, 2)
	for i := range pools {
		pools[i] = openTxlockProbePool(t, path, "immediate")
	}

	const goroutines, iterations = 8, 25
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var failures []error
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			db := pools[g%len(pools)]
			ctx := context.Background()
			for i := 0; i < iterations; i++ {
				err := func() error {
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						return err
					}
					defer tx.Rollback()
					var n int
					if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tx_probe`).Scan(&n); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO tx_probe(note) VALUES (?)`, "probe"); err != nil {
						return err
					}
					return tx.Commit()
				}()
				if err != nil {
					errMu.Lock()
					failures = append(failures, err)
					errMu.Unlock()
					return
				}
			}
		}(g)
	}
	wg.Wait()
	if len(failures) != 0 {
		t.Fatalf("immediate transactions must wait instead of failing, first errors: %v", failures[:min(3, len(failures))])
	}

	var rows int
	if err := pools[0].QueryRow(`SELECT COUNT(*) FROM tx_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if want := goroutines * iterations; rows != want {
		t.Fatalf("committed rows = %d, want %d", rows, want)
	}
}

// Teeth for the fix: the same dual-pool workload with DEFERRED transactions
// deterministically loses the read-to-write lock upgrade. Both transactions
// acquire shared locks behind a barrier, then write together.
func TestDeferredTxlockReproducesBusyUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), metricsDBFilename)
	setup := openTxlockProbePool(t, path, "deferred")
	if _, err := setup.Exec(`CREATE TABLE tx_probe(id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT)`); err != nil {
		t.Fatal(err)
	}
	setup.Close()

	pools := make([]*sql.DB, 2)
	for i := range pools {
		pools[i] = openTxlockProbePool(t, path, "deferred")
	}

	const rounds = 10
	var busy atomic.Int64
	for r := 0; r < rounds; r++ {
		readBarrier := make(chan struct{}, 2)
		writeBarrier := make(chan struct{})
		var wg sync.WaitGroup
		for _, db := range pools {
			wg.Add(1)
			go func(db *sql.DB) {
				defer wg.Done()
				tx, err := db.BeginTx(context.Background(), nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer tx.Rollback()
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM tx_probe`).Scan(&n); err != nil {
					t.Error(err)
					return
				}
				readBarrier <- struct{}{}
				<-writeBarrier
				if _, err := tx.Exec(`INSERT INTO tx_probe(note) VALUES (?)`, "probe"); err != nil {
					if isSQLiteBusy(err) {
						busy.Add(1)
						return
					}
					t.Error(err)
					return
				}
				if err := tx.Commit(); err != nil && isSQLiteBusy(err) {
					busy.Add(1)
				}
			}(db)
		}
		<-readBarrier
		<-readBarrier
		close(writeBarrier)
		wg.Wait()
	}
	if busy.Load() == 0 {
		t.Fatal("deferred lock upgrades never reported SQLITE_BUSY; the regression test lost its teeth")
	}
}

// The production openers (metrics hub and usage hub) share one metrics.db and
// must themselves survive concurrent read-then-write traffic across pools.
func TestProductionMetricsUsagePoolsSurviveConcurrentUpgrades(t *testing.T) {
	path := filepath.Join(t.TempDir(), metricsDBFilename)
	mdb, err := openMetricsDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mdb.db.Close() })
	if _, err := mdb.db.Exec(`CREATE TABLE tx_probe(id INTEGER PRIMARY KEY AUTOINCREMENT, note TEXT)`); err != nil {
		t.Fatal(err)
	}
	udb, err := openUsageDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udb.db.Close() })

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var failures []error
	for g := 0; g < 6; g++ {
		wg.Add(1)
		db := mdb.db
		if g%2 == 0 {
			db = udb.db
		}
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if err := func() error {
					tx, err := db.BeginTx(context.Background(), nil)
					if err != nil {
						return err
					}
					defer tx.Rollback()
					var n int
					if err := tx.QueryRow(`SELECT COUNT(*) FROM tx_probe`).Scan(&n); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO tx_probe(note) VALUES (?)`, "probe"); err != nil {
						return err
					}
					return tx.Commit()
				}(); err != nil {
					errMu.Lock()
					failures = append(failures, err)
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(failures) != 0 {
		t.Fatalf("production pools must not hit lock-upgrade failures, got: %v", failures[:min(3, len(failures))])
	}
}
