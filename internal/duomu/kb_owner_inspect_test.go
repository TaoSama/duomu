package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

func TestKBOwnerInspectTunnelReadsWALWithoutActivation(t *testing.T) {
	_, p, owner, machine, _ := kbTestPlacement(t)
	live := owner.livePath()
	db := openTestKBRuntimeDB(t, live)
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE);
		INSERT INTO kb_objects(object_id,kind,path,updated_at) VALUES('o','topic','t',1);
		INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts) VALUES('s','r','o','t','l','b',1);
		INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,created_at,updated_at) VALUES
			('one','topic','o','one','pending',1,1),
			('two','compress','o','two','running',1,1),
			('three','project','o','three','failed',1,1);
		INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,created_at) VALUES
			('four','s','r','{}','pending',1),('five','s','r','{}','failed',1);
		INSERT INTO kv(k,v) VALUES('kb_source_cursor','42');`); err != nil {
		t.Fatal(err)
	}
	if wal, err := os.Stat(filepath.Join(live, kbRuntimeDBFile+"-wal")); err != nil || wal.Size() == 0 {
		t.Fatalf("expected committed pages in WAL: %v", err)
	}
	before := kbInspectionHashes(t, live)
	var got kbOwnerInspection
	if err := p.nodeControl(t.Context(), machine.ID, "inspect", 2, nil, &got); err != nil {
		t.Fatal(err)
	}
	want := kbOwnerInspection{Epoch: 2, Objects: 1, Receipts: 1, Cursor: 42, Pending: 3}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if owner.engine != nil || owner.epoch != 0 || owner.expiry.Load() != nil {
		t.Fatal("inspection activated the owner")
	}
	if !reflect.DeepEqual(before, kbInspectionHashes(t, live)) {
		t.Fatal("inspection changed live files")
	}
	req, err := kbOwnerRequest(t.Context(), http.MethodPost, "inspect", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	owner.serveNode(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatal("inspection reachable outside node tunnel")
	}
}

func kbInspectionHashes(t *testing.T, dir string) map[string][sha256.Size]byte {
	t.Helper()
	stamps := make(map[string][sha256.Size]byte)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		stamps[entry.Name()] = sha256.Sum256(raw)
	}
	return stamps
}

func TestKBOwnerInspectClosedAndLeased(t *testing.T) {
	owner := &kbOwnerRuntime{root: t.TempDir()}
	live := owner.livePath()
	if err := createKBStageDB(t.Context(), live, ""); err != nil {
		t.Fatal(err)
	}
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	before := kbInspectionHashes(t, live)
	got, err := owner.inspect(t.Context(), 2)
	if err != nil || got != (kbOwnerInspection{Epoch: 2}) {
		t.Fatalf("inspect empty closed owner: %+v, %v", got, err)
	}
	if !reflect.DeepEqual(before, kbInspectionHashes(t, live)) {
		t.Fatal("inspection created sidecars or changed database")
	}
	if err := owner.openLocked(2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		owner.mu.Lock()
		defer owner.mu.Unlock()
		if err := owner.closeLocked(); err != nil {
			t.Error(err)
		}
	})
	owner.leaseMu.Lock()
	owner.renewLeaseLocked()
	deadline := owner.expiry.Load()
	owner.leaseMu.Unlock()
	got, err = owner.inspect(t.Context(), 2)
	if err != nil || !got.Leased || owner.expiry.Load() != deadline {
		t.Fatalf("inspect must report and preserve lease: %+v, %v", got, err)
	}
}

func TestKBOwnerInspectRejectsInvalidTarget(t *testing.T) {
	owner := &kbOwnerRuntime{root: t.TempDir()}
	live := owner.livePath()
	reject := func(epoch uint64, want error) {
		t.Helper()
		if _, err := owner.inspect(t.Context(), epoch); !errors.Is(err, want) {
			t.Fatalf("epoch %d: got %v want %v", epoch, err, want)
		}
	}
	reject(2, errKBMarkerMissing)
	if _, err := os.Stat(live); !os.IsNotExist(err) {
		t.Fatalf("inspection created missing live directory: %v", err)
	}
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	reject(2, errKBMarkerMissing)
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	reject(2, errKBCatalogMissing)
	path := filepath.Join(live, kbRuntimeDBFile)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("inspection created missing DB: %v", err)
	}
	if err := createKBStageDB(t.Context(), live, ""); err != nil {
		t.Fatal(err)
	}
	reject(0, errKBOwnerGeneration)
	reject(1, errKBOwnerGeneration)
	reject(3, errKBOwnerGeneration)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := owner.inspect(ctx, 2); err == nil {
		t.Fatal("canceled inspection succeeded")
	}
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2, Frozen: true}); err != nil {
		t.Fatal(err)
	}
	reject(2, errKBMarkerFrozen)
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	reject(2, errKBCatalogOpen)
}

func TestKBOwnerInspectSchemaVersions(t *testing.T) {
	newOwner := func(t *testing.T) (*kbOwnerRuntime, string) {
		t.Helper()
		owner := &kbOwnerRuntime{root: t.TempDir()}
		live := owner.livePath()
		db := openTestKBRuntimeDB(t, live)
		if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO kb_objects(object_id,kind,path,updated_at) VALUES('o1','topic','t1',1)`); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return owner, live
	}

	setSchema := func(t *testing.T, live string, value *string, dropV10Col bool) {
		t.Helper()
		db, err := openTestRawSQLite(filepath.Join(live, kbRuntimeDBFile))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if dropV10Col {
			if _, err := db.Exec(`ALTER TABLE kb_entity_meta DROP COLUMN compress_partial`); err != nil {
				t.Fatal(err)
			}
		}
		if value == nil {
			if _, err := db.Exec(`DELETE FROM kv WHERE k=?`, kbSchemaKey); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := db.Exec(`UPDATE kv SET v=? WHERE k=?`, *value, kbSchemaKey); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("older valid schema allowed read-only", func(t *testing.T) {
		owner, live := newOwner(t)
		older := strconv.Itoa(kbSchemaVersion - 1)
		setSchema(t, live, &older, true)
		before := kbInspectionHashes(t, live)
		got, err := owner.inspect(t.Context(), 2)
		if err != nil {
			t.Fatalf("inspect older schema %s failed: %v", older, err)
		}
		if got != (kbOwnerInspection{Epoch: 2, Objects: 1}) {
			t.Fatalf("got %+v, want epoch=2 objects=1", got)
		}
		if owner.engine != nil {
			t.Fatal("inspection activated the owner")
		}
		if !reflect.DeepEqual(before, kbInspectionHashes(t, live)) {
			t.Fatal("inspection modified live files")
		}
	})

	t.Run("same schema allowed", func(t *testing.T) {
		owner, _ := newOwner(t)
		got, err := owner.inspect(t.Context(), 2)
		if err != nil {
			t.Fatalf("inspect same schema failed: %v", err)
		}
		if got != (kbOwnerInspection{Epoch: 2, Objects: 1}) {
			t.Fatalf("got %+v, want epoch=2 objects=1", got)
		}
	})

	for _, tc := range []struct {
		name  string
		val   string
		unset bool
	}{
		{name: "newer schema rejected", val: strconv.Itoa(kbSchemaVersion + 1)},
		{name: "zero schema rejected", val: "0"},
		{name: "negative schema rejected", val: "-1"},
		{name: "non-numeric schema rejected", val: "invalid"},
		{name: "missing schema rejected", unset: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, live := newOwner(t)
			var v *string
			if !tc.unset {
				v = &tc.val
			}
			setSchema(t, live, v, false)
			if _, err := owner.inspect(t.Context(), 2); !errors.Is(err, errKBCatalogOpen) {
				t.Fatalf("got %v, want %v", err, errKBCatalogOpen)
			}
		})
	}

	t.Run("corrupted database rejected", func(t *testing.T) {
		owner, live := newOwner(t)
		path := filepath.Join(live, kbRuntimeDBFile)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// Corrupt payload pages after the SQLite header so quick_check/read fails.
		for i := len(raw) / 2; i < len(raw); i++ {
			raw[i] ^= 0xff
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.inspect(t.Context(), 2); !errors.Is(err, errKBCatalogOpen) {
			t.Fatalf("corrupted db: got %v, want %v", err, errKBCatalogOpen)
		}
	})
}

func openTestRawSQLite(path string) (*sql.DB, error) {
	dsn, err := kbSQLiteDSN(path, "rw")
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", dsn)
}
