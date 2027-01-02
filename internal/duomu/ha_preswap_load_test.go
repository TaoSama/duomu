package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHAPreswapDBPreservedAndPruned(t *testing.T) {
	hub := newTestHAHub(t, "standby", "tok", HAOptions{Standby: true, PeerToken: "peer"})
	if err := testKVSet(hub.ha.db, "marker", "v0"); err != nil {
		t.Fatal(err)
	}

	makeSnap := func(val string) string {
		p := filepath.Join(t.TempDir(), "snap-"+val+".db")
		db, err := openFreshTestDB(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := testKVSet(db, "marker", val); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if _, err := walCheckpoint(db, "TRUNCATE"); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	for _, v := range []string{"v1", "v2", "v3", "v4"} {
		if err := hub.srv.reloadFromHASnapshot(makeSnap(v)); err != nil {
			t.Fatalf("reload %s: %v", v, err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	if got := testKVGet(hub.ha.db, "marker"); got != "v4" {
		t.Fatalf("live marker=%q, want v4", got)
	}

	prevDir := filepath.Join(hub.dir, haPrevDBDir)
	entries, err := os.ReadDir(prevDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", prevDir, err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "herd-") && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}
	if len(names) != haPrevDBKeep {
		t.Fatalf("preserved backups=%d (%v), want %d", len(names), names, haPrevDBKeep)
	}
	slices.Sort(names)
	var markers []string
	for _, name := range names {
		p := filepath.Join(prevDir, name)
		if err := verifySQLiteQuickCheck(context.Background(), p); err != nil {
			t.Fatalf("backup %s quick_check failed: %v", name, err)
		}
		db, err := openDB(p)
		if err != nil {
			t.Fatalf("open backup %s: %v", name, err)
		}
		markers = append(markers, testKVGet(db, "marker"))
		_ = db.Close()
	}
	if !slices.Equal(markers, []string{"v1", "v2", "v3"}) {
		t.Fatalf("preserved markers=%v, want [v1 v2 v3]", markers)
	}

	// Missing live herd.db must abort the swap instead of silently overwriting.
	if err := os.Remove(filepath.Join(hub.dir, "herd.db")); err != nil {
		t.Fatal(err)
	}
	if err := hub.srv.reloadFromHASnapshot(makeSnap("v5")); err == nil || !strings.Contains(err.Error(), "pre-swap herd.db unavailable") {
		t.Fatalf("expected missing pre-swap DB error, got: %v", err)
	}
}

func TestHAPreRenameRejectsBrokenDBWithoutTouchingLiveDB(t *testing.T) {
	hub := newTestHAHub(t, "standby", "tok", HAOptions{Standby: true, PeerToken: "peer"})
	if err := testKVSet(hub.ha.db, "live_key", "good_live_value"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		corrupt func(*sql.DB) error
	}{
		{
			name: "broken_ext_convs_schema",
			corrupt: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE ext_convs; CREATE TABLE ext_convs (id TEXT PRIMARY KEY)`)
				return err
			},
		},
		{
			name: "broken_ext_action_echo_holds_schema",
			corrupt: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE ext_action_echo_holds; CREATE TABLE ext_action_echo_holds (id TEXT PRIMARY KEY)`)
				return err
			},
		},
		{
			name: "invalid_timer_json",
			corrupt: func(db *sql.DB) error {
				_, err := db.Exec(`INSERT INTO timers(id, data) VALUES('t1', '{"id":"t1","next_run":"not-a-time"}')`)
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			badPath := filepath.Join(t.TempDir(), tc.name+".db")
			db, err := openFreshTestDB(badPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.corrupt(db); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			_, _ = walCheckpoint(db, "TRUNCATE")
			_ = db.Close()

			err = hub.srv.reloadFromHASnapshot(badPath)
			if err == nil {
				t.Fatalf("expected reloadFromHASnapshot to reject %s", tc.name)
			}
			// Live DB must still be open, untouched, and serving the old value.
			if got := testKVGet(hub.ha.db, "live_key"); got != "good_live_value" {
				t.Fatalf("live_key after rejected install = %q, want good_live_value", got)
			}
		})
	}
}

func TestHABootLoadErrorBlocksWritesAndPromote(t *testing.T) {
	dir := t.TempDir()
	db, err := openFreshTestDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Reproduce r2/nil.log: broken ext_action_echo_holds missing data column.
	if _, err := db.Exec(`DROP TABLE ext_action_echo_holds; CREATE TABLE ext_action_echo_holds (id TEXT PRIMARY KEY, held_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	sup, err := newSuper(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sup.db.Close() })

	srv := &Server{herdr: newHAHerdr(t, "hub"), token: "tok", dataDir: dir, home: dir}
	srv.setSuper(sup)
	ext, _, loadErr := newExtHostChecked(srv, sup, dir)
	if loadErr == nil {
		t.Fatalf("expected newExtHostChecked to fail on broken ext_action_echo_holds")
	}
	if ext != nil {
		t.Fatalf("expected nil extHost on fatal load error")
	}

	ha := newHAManager(srv, sup.db, dir, HAOptions{PeerToken: "peer"})
	ha.setBootLoadError(loadErr)
	srv.ha = ha

	if ha.AcceptsBusinessWrites() {
		t.Fatalf("hub with boot load error must not accept business writes")
	}
	if st := ha.Status(); st.BootLoadError == "" {
		t.Fatalf("expected HAStatusResponse.BootLoadError to be populated")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/test/biz-write", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	w := httptest.NewRecorder()
	srv.haLeaseGate(mux).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/test/biz-write", strings.NewReader(`{}`)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("write status=%d, want 503", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["code"] != "ha_boot_load_failed" || resp["boot_load_error"] == "" {
		t.Fatalf("unexpected 503 body: %v", resp)
	}

	// Standby with boot load error must also refuse promotion and report error on claim.
	ha.mu.Lock()
	ha.role = "standby"
	ha.mu.Unlock()
	claim, err := ha.claimSwitch(haClaimRequest{haOwner: haOwner{ID: "p1", Name: "primary"}})
	if err != nil {
		t.Fatalf("claimSwitch failed: %v", err)
	}
	if claim.BootLoadError == "" {
		t.Fatalf("expected claimSwitch to expose BootLoadError")
	}
	if _, err := ha.PromoteLocal(2, "promote", "standby", ""); !errors.Is(err, errHABootLoadFailed) {
		t.Fatalf("expected errHABootLoadFailed on PromoteLocal, got: %v", err)
	}
}

func TestHAExtConvsSingleRowQuarantine(t *testing.T) {
	db, err := openFreshTestDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	good := InboxConv{
		ID:            "lark:good",
		Ext:           "larkx",
		Name:          "Good Chat",
		LastAt:        time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC),
		ReadBase:      3,
		Preview:       "hello",
		ConfirmStates: []ownerConfirmState{{ID: "c1", State: "succeeded"}},
	}
	if err := putInboxConv(db, &good); err != nil {
		t.Fatal(err)
	}
	const rawBad = `{"id":"lark:bad","last_at":"not-a-timestamp"}`
	if _, err := db.Exec(`INSERT INTO ext_convs(id, ext, last_at, data) VALUES('lark:bad', 'larkx', 100, ?)`, rawBad); err != nil {
		t.Fatal(err)
	}

	st, warnings, err := newExtStoreChecked(db)
	if err != nil {
		t.Fatalf("single corrupt row must not fail load: %v", err)
	}
	if !slices.Contains(warnings, "ext_convs:lark:bad") {
		t.Fatalf("expected warning for ext_convs:lark:bad, got %v", warnings)
	}
	gotGood, ok := st.conv("lark:good")
	if !ok || gotGood.Name != "Good Chat" || gotGood.ReadBase != 3 || len(gotGood.ConfirmStates) != 1 {
		t.Fatalf("valid conv/read/confirmations did not load cleanly: ok=%v conv=%+v", ok, gotGood)
	}

	// Attempting to overwrite the quarantined row must fail and preserve raw bytes on disk.
	st.mu.Lock()
	writeErr := st.putConvTxLocked(db, &InboxConv{ID: "lark:bad", Ext: "larkx", Name: "Clobbered"})
	st.mu.Unlock()
	if !errors.Is(writeErr, errUnreadableConv) {
		t.Fatalf("expected errUnreadableConv, got %v", writeErr)
	}
	st.ensureConv(InboxConv{ID: "lark:bad", Ext: "larkx", Name: "EnsureClobber"})

	var onDisk string
	if err := db.QueryRow(`SELECT data FROM ext_convs WHERE id='lark:bad'`).Scan(&onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk != rawBad {
		t.Fatalf("quarantined row on disk was altered: got %q, want %q", onDisk, rawBad)
	}

	// Valid rows still write normally.
	if _, ok, err := st.changeConv("lark:good", func(c *InboxConv) error {
		c.Preview = "updated"
		return nil
	}); err != nil || !ok {
		t.Fatalf("valid conv write failed: ok=%v err=%v", ok, err)
	}
}
