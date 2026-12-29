package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKBOwnerStatusMissingMarkerAndCatalog(t *testing.T) {
	sp, p, node, machine, mux := kbTestPlacement(t)
	sp.kb.mu.Lock()
	sp.kb.settings.Machine = machine.ID
	sp.kb.mu.Unlock()
	p.record = kbPlacementRecord{Epoch: 3, Stage: kbPlacementReady}
	check := func(issue string) {
		t.Helper()
		if _, err := p.refreshReady(t.Context()); err == nil {
			t.Fatal("missing owner accepted")
		}
		rec := callKBPlacement(mux, http.MethodGet, "/api/super/kb/settings", "test-tok", "")
		var result struct {
			Placement  kbPlacementStatus
			Generation map[string]any
			Ingestion  *kbIngestionStatus
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		got := result.Placement
		wantLegacy := ""
		if p.record.Machine == "" {
			wantLegacy = machine.ID
		}
		if rec.Code != http.StatusOK || got.Issue != issue || got.Epoch != 3 || got.Machine != p.record.Machine ||
			got.LegacyTarget != wantLegacy || p.record.LegacyTarget != "" || got.State != "error" || got.Error == "" ||
			result.Ingestion != nil || result.Generation["state"] != "unknown" || result.Generation["failed"] != nil {
			t.Fatalf("unexpected status %s", rec.Body)
		}
		if strings.Contains(rec.Body.String(), p.local.root) || strings.Contains(rec.Body.String(), node.root) {
			t.Fatal("owner filesystem path leaked")
		}
	}
	check("marker_missing")
	p.record.Machine, p.record.LegacyTarget = machine.ID, ""
	check("marker_missing")
	if err := os.MkdirAll(node.livePath(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		record kbOwnerRecord
		issue  string
	}{
		{kbOwnerRecord{Epoch: 2}, "epoch_mismatch"},
		{kbOwnerRecord{Epoch: 3, Frozen: true}, "frozen"},
		{kbOwnerRecord{Epoch: 3}, "catalog_missing"},
	} {
		if err := writeKBOwnerRecord(node.livePath(), tc.record); err != nil {
			t.Fatal(err)
		}
		check(tc.issue)
	}
	if _, err := os.Stat(filepath.Join(node.livePath(), kbRuntimeDBFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("activation must not create an empty database: %v", err)
	}
}

func TestKBOwnerStatusIngestionFailures(t *testing.T) {
	sp, p, _, _, mux := kbTestPlacement(t)
	sp.kb.stop()
	stepKBPlacement(t, p)
	db := p.local.engine.db
	if _, err := db.Exec(`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at) VALUES
	('a','test','ref','{}','failed',8,0,1),('b','test','ref','{}','failed',8,0,1),
	('c','test','ref','{}','pending',4,9999999999,1),('d','test','ref','{}','pending',0,9999999999,1),
	('e','test','ref','{}','stored',0,0,1)`); err != nil {
		t.Fatal(err)
	}
	before := p.view.Load().Rev
	stepKBPlacement(t, p)
	rec := callKBPlacement(mux, http.MethodGet, "/api/super/kb/settings", "test-tok", "")
	var result struct {
		Ingestion  kbIngestionStatus
		Generation kbGenerationStatus
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Ingestion != (kbIngestionStatus{Known: true, Failed: 2, Retrying: 1, Pending: 2}) || result.Generation.Failed != 0 || p.view.Load().Rev <= before {
		t.Fatalf("ingestion failures must be independent from model failures: %s", rec.Body)
	}
}

func TestKBOwnerStatusBeforeFirstEnable(t *testing.T) {
	_, call := newKBTestEnv(t)
	rec := call(http.MethodGet, "/api/super/kb/settings", nil)
	var body map[string]json.RawMessage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || string(body["ingestion"]) != "null" {
		t.Fatalf("unexpected status before schema creation: %d %s", rec.Code, rec.Body)
	}
}
