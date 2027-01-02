package duomu

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestKBHAInspectionAndColdActivationHaveSeparateBudgets(t *testing.T) {
	p, _, _, req := kbAdoptFixture(t, false)
	p.record = kbPlacementRecord{Machine: req.Machine, Epoch: req.Epoch, Stage: kbPlacementReady}
	p.verifyHAOwner = true
	p.publish(kbStatusStarting, kbOwnerView{})
	client, err := p.client(req.Machine)
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport
	var inspection, activation, renewal time.Time
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("missing owner RPC deadline")
		}
		switch r.URL.Path {
		case kbOwnerPath + "inspect":
			if !inspection.IsZero() {
				t.Fatal("repeated inspection during renewal")
			}
			inspection = deadline
		case kbOwnerPath + "activate":
			if activation.IsZero() {
				activation = deadline
			} else {
				renewal = deadline
			}
		}
		return transport.RoundTrip(r)
	})
	start := time.Now()
	stepKBPlacement(t, p)
	if inspection.Sub(start) < 30*time.Second || inspection.Sub(start) > time.Minute || !activation.After(inspection) || activation.Sub(start) > time.Minute {
		t.Fatalf("expected separate bounded startup budgets, inspect=%v activate=%v", inspection.Sub(start), activation.Sub(start))
	}
	start = time.Now()
	stepKBPlacement(t, p)
	if renewal.IsZero() || renewal.Sub(start) >= kbOwnerLease {
		t.Fatalf("renewal must still time out before lease expiry: %v", renewal.Sub(start))
	}
}

func TestKBAdoptionStartConsumesPendingHAInspection(t *testing.T) {
	p, _, _, req := kbAdoptFixture(t, false)
	p.verifyHAOwner = true
	adopted, err := p.recoverOwnership(t.Context(), kbPreviewAdoption(t, p, req))
	if err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, p)
	if !p.verifyHAOwner || !p.view.Load().HAUnverified {
		t.Fatal("held adoption cleared the HA check before start")
	}
	start := kbRecoveryRequest{Action: "start", Revision: adopted.(map[string]any)["revision"].(string)}
	if _, err := p.recoverOwnership(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	if p.verifyHAOwner || p.view.Load().HAUnverified {
		t.Fatal("successful audited start left the HA check pending")
	}
	if _, err := p.host.currentSuper().db.Exec("INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at) VALUES(1,'s','r','1','{}',2,0)"); err != nil {
		t.Fatal(err)
	}
	if err := p.checkRecoveryExpiry(t.Context(), 1); err == nil || strings.Contains(err.Error(), "重新预检") {
		t.Fatalf("expired input after start: %v", err)
	}
}

func TestKBHAInspectSchemaUpgradeOnActivate(t *testing.T) {
	setup := func(t *testing.T) (*kbPlacement, *kbOwnerRuntime, string) {
		t.Helper()
		p, node, _, req := kbAdoptFixture(t, false)
		p.record = kbPlacementRecord{Machine: req.Machine, Epoch: req.Epoch, Stage: kbPlacementReady}
		p.verifyHAOwner = true
		p.publish(kbStatusStarting, kbOwnerView{})
		return p, node, filepath.Join(node.livePath(), kbRuntimeDBFile)
	}

	t.Run("older schema passes precheck and migrates on activate", func(t *testing.T) {
		p, node, dbPath := setup(t)
		db, err := openTestRawSQLite(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`ALTER TABLE kb_entity_meta DROP COLUMN compress_partial`); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE kv SET v=? WHERE k=?`, strconv.Itoa(kbSchemaVersion-1), kbSchemaKey); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		p.mu.Lock()
		err = p.step(t.Context())
		p.mu.Unlock()
		if err != nil {
			t.Fatalf("step failed for older schema: %v (issue=%s)", err, p.view.Load().Owner.Issue)
		}
		if p.verifyHAOwner || p.view.Load().HAUnverified {
			t.Fatal("verifyHAOwner was not cleared after older schema precheck")
		}
		if node.engine == nil {
			t.Fatal("remote owner did not activate")
		}
		ver, err := kbKVString(node.engine.db, kbSchemaKey)
		if err != nil || ver != strconv.Itoa(kbSchemaVersion) {
			t.Fatalf("schema after activate = %q err=%v, want %d", ver, err, kbSchemaVersion)
		}
		hasCol, err := tableHasColumn(node.engine.db, "kb_entity_meta", "compress_partial")
		if err != nil || !hasCol {
			t.Fatalf("expected v10 column compress_partial after migration: hasCol=%v err=%v", hasCol, err)
		}
	})

	t.Run("same schema passes precheck and activates", func(t *testing.T) {
		p, node, _ := setup(t)
		stepKBPlacement(t, p)
		if p.verifyHAOwner || p.view.Load().HAUnverified || node.engine == nil {
			t.Fatalf("same schema did not activate cleanly: verify=%v engine=%v", p.verifyHAOwner, node.engine != nil)
		}
	})

	t.Run("newer schema fails ha precheck without activating", func(t *testing.T) {
		p, node, dbPath := setup(t)
		db, err := openTestRawSQLite(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE kv SET v=? WHERE k=?`, strconv.Itoa(kbSchemaVersion+1), kbSchemaKey); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		p.mu.Lock()
		err = p.step(t.Context())
		p.mu.Unlock()
		if err == nil {
			t.Fatal("expected newer schema to fail HA precheck")
		}
		if !p.verifyHAOwner || p.view.Load().Owner.Issue != "ha_check_failed" {
			t.Fatalf("expected ha_check_failed with verifyHAOwner=true, got verify=%v issue=%q", p.verifyHAOwner, p.view.Load().Owner.Issue)
		}
		if node.engine != nil {
			t.Fatal("remote owner activated despite newer schema")
		}
		if _, ok := node.liveLease(); ok {
			t.Fatal("remote owner received lease despite newer schema")
		}
	})

	t.Run("corrupted db fails ha precheck without activating", func(t *testing.T) {
		p, node, dbPath := setup(t)
		if err := os.WriteFile(dbPath, []byte("corrupted"), 0o600); err != nil {
			t.Fatal(err)
		}

		p.mu.Lock()
		err := p.step(t.Context())
		p.mu.Unlock()
		if err == nil {
			t.Fatal("expected corrupted db to fail HA precheck")
		}
		if !p.verifyHAOwner || p.view.Load().Owner.Issue != "ha_check_failed" {
			t.Fatalf("expected ha_check_failed with verifyHAOwner=true, got verify=%v issue=%q", p.verifyHAOwner, p.view.Load().Owner.Issue)
		}
		if node.engine != nil {
			t.Fatal("remote owner activated despite corrupted db")
		}
		if _, ok := node.liveLease(); ok {
			t.Fatal("remote owner received lease despite corrupted db")
		}
	})
}
