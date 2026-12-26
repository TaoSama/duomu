package duomu

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestIsolatedOutboxProbeReadsOpenedDBDuringPathSwap(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "live")
	moved := filepath.Join(base, "moved")
	store, err := openReportOutboxStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, _, err := store.enqueue(reportOutboxItem{InstanceID: uuid.NewString(), ReportID: newReportID(t), Payload: []byte("report"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.close(); err != nil {
		t.Fatal(err)
	}
	db, err := os.Open(filepath.Join(path, isolatedOutboxDB))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	info, err := db.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	decoy, err := openReportOutboxStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := decoy.close(); err != nil {
		t.Fatal(err)
	}
	state, _, err := probeAnchoredReportOutboxDB(db, info)
	if err != nil || state != reportOutboxProbeHasRows {
		t.Fatalf("probe inspected the replacement: state=%v err=%v", state, err)
	}
	if err := os.Rename(path, filepath.Join(base, "decoy")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedOutboxReclaimsLegacyOnlyWithConfirmedOfflineInstance(t *testing.T) {
	base := t.TempDir()
	db, err := openDB(filepath.Join(base, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().Add(2 * reportOutboxEndedCleanupGrace)
	endedAt := now.Add(-3 * reportOutboxEndedCleanupGrace)
	for _, tc := range []struct {
		name                           string
		known, ended, pending, removed bool
	}{
		{name: "ended", known: true, ended: true, removed: true},
		{name: "active", known: true},
		{name: "unknown"},
		{name: "ended with report", known: true, ended: true, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := uuid.NewString()
			dir := filepath.Join(base, "worker-homes", instance)
			outbox, err := openReportOutboxStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := outbox.db.Exec("PRAGMA user_version=0"); err != nil {
				t.Fatal(err)
			}
			if tc.pending {
				if _, _, err := outbox.enqueue(reportOutboxItem{InstanceID: instance, ReportID: newReportID(t), Payload: []byte("keep"), CreatedAt: endedAt}); err != nil {
					t.Fatal(err)
				}
			}
			if err := outbox.close(); err != nil {
				t.Fatal(err)
			}
			if tc.known {
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				worker := &Worker{Name: tc.name, InstanceID: instance, CreatedAt: endedAt, EndedAt: endedAt, Ended: tc.ended}
				if err := writeWorker(tx, worker); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			err = reclaimLegacyOutbox(base, instance, now)
			if (err == nil) != tc.removed {
				t.Fatalf("reclaimLegacyOutbox: %v, want removed=%v", err, tc.removed)
			}
			if _, err := os.Stat(filepath.Join(dir, isolatedOutboxDB)); tc.removed && !os.IsNotExist(err) || !tc.removed && err != nil {
				t.Fatalf("database after reclaim: %v, want removed=%v", err, tc.removed)
			}
		})
	}
}
