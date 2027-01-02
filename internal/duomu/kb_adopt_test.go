package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func kbAdoptFixture(t *testing.T, empty bool) (*kbPlacement, *kbOwnerRuntime, http.Handler, kbRecoveryRequest) {
	t.Helper()
	sp, p, node, m, mux := kbTestPlacement(t)
	sp.kb.stop()
	old := kbPlacementRecord{Stage: kbPlacementReady, Epoch: 1, LegacyTarget: m.ID}
	if err := p.save(old); err != nil {
		t.Fatal(err)
	}
	p.publish(kbStatusError, kbOwnerView{})
	dir := node.livePath()
	db := openTestKBRuntimeDB(t, dir)
	if err := writeKBOwnerRecord(dir, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	if !empty {
		if _, err := db.Exec("INSERT INTO kb_objects(object_id,kind,path,updated_at) VALUES('a','topic','topic',1)"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return p, node, mux, kbRecoveryRequest{Action: "preview", Machine: m.ID, Epoch: 2}
}

func kbPreviewAdoption(t *testing.T, p *kbPlacement, req kbRecoveryRequest) kbRecoveryRequest {
	t.Helper()
	result, err := p.recoverOwnership(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Action = "adopt"
	req.Confirmation = result.(map[string]any)["confirmation"].(string)
	return req
}

func TestKBAdoptionRejectsConflict(t *testing.T) {
	for _, tc := range []string{"offline", "lower", "empty", "wrong epoch", "local live", "gap", "changed after preview", "invalid proof"} {
		t.Run(tc, func(t *testing.T) {
			p, node, _, req := kbAdoptFixture(t, tc == "empty")
			old := p.record
			switch tc {
			case "offline":
				req.Machine = "unknown"
			case "lower":
				req.Epoch = 0
			case "wrong epoch":
				req.Epoch++
			case "local live":
				if err := os.MkdirAll(p.local.livePath(), 0700); err != nil {
					t.Fatal(err)
				}
			case "gap":
				req.End = 2
			case "changed after preview":
				req = kbPreviewAdoption(t, p, req)
				if err := writeKBOwnerRecord(node.livePath(), kbOwnerRecord{Epoch: 3}); err != nil {
					t.Fatal(err)
				}
			case "invalid proof":
				req.Action = "adopt"
			}
			if _, err := p.recoverOwnership(t.Context(), req); err == nil {
				t.Fatal("accepted unsafe recovery")
			}
			if !reflect.DeepEqual(old, p.record) || node.engine != nil {
				t.Fatal("unexpected mutation")
			}
		})
	}
}

func TestKBAdoptionAuthAndConcurrentCommit(t *testing.T) {
	p, node, mux, req := kbAdoptFixture(t, false)
	path := "/api/super/kb/recovery"
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if res := callKBPlacement(mux, http.MethodPost, path, "wrong", string(body)); res.Code != http.StatusUnauthorized && res.Code != http.StatusForbidden {
		t.Fatalf("unauthorized: %d", res.Code)
	}
	if res := callKBPlacement(mux, http.MethodPost, path, "test-tok", string(body)); res.Code != http.StatusOK {
		t.Fatalf("authorized: %d %s", res.Code, res.Body)
	}
	before := kbInspectionHashes(t, node.livePath())
	req = kbPreviewAdoption(t, p, req)
	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := p.recoverOwnership(t.Context(), req); done <- err }()
	}
	if a, b := <-done, <-done; (a == nil) == (b == nil) {
		t.Fatalf("expected exactly one commit, got %v / %v", a, b)
	}
	// A lost response or restart cannot resume delivery before explicit start.
	restarted, err := newKBPlacement(p.host, p.host.currentSuper().dir)
	if err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, restarted)
	if node.engine != nil || !reflect.DeepEqual(before, kbInspectionHashes(t, node.livePath())) {
		t.Fatal("adoption changed target")
	}
	status, err := restarted.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	report := status.(kbRecoveryReport)
	if report.Placement.Epoch != 2 || report.Revision == "" || report.Placement.Recovery.Started {
		t.Fatal(report)
	}
	if _, err := restarted.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "rollback", Revision: report.Revision}); err != nil {
		t.Fatal(err)
	}
	if restarted.record.Epoch != 1 || restarted.record.Machine != "" {
		t.Fatal(restarted.record)
	}
	if _, err := restarted.recoverOwnership(t.Context(), req); err == nil {
		t.Fatal("reused preview after rollback")
	}
	var audits int
	if err := p.host.currentSuper().db.QueryRow("SELECT count(*) FROM kv WHERE k GLOB 'kb_recovery_audit_*'").Scan(&audits); err != nil || audits != 2 {
		t.Fatal(audits, err)
	}
}

func TestKBAdoptionInterruptedAudit(t *testing.T) {
	p, node, _, in := kbAdoptFixture(t, false)
	req := kbPreviewAdoption(t, p, in)
	db := p.host.currentSuper().db
	if _, err := db.Exec(`CREATE TRIGGER fault BEFORE INSERT ON kv WHEN NEW.k GLOB 'kb_recovery_audit_*' BEGIN SELECT RAISE(ABORT,'audit interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.recoverOwnership(t.Context(), req); err == nil {
		t.Fatal("expected commit failure")
	}
	stored, err := readKBPlacement(db)
	if err != nil || stored.Epoch != 1 || !reflect.DeepEqual(stored, p.record) || node.engine != nil {
		t.Fatal(stored, err)
	}
	if _, err := os.Stat(filepath.Join(node.livePath(), kbRuntimeDBFile)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.recoverOwnership(ctx, req); err == nil {
		t.Fatal("canceled commit succeeded")
	}
}

func TestKBAdoptionBoundedIngress(t *testing.T) {
	p, _, _, in := kbAdoptFixture(t, false)
	db := p.host.currentSuper().db
	if _, err := db.Exec(`INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at)
 VALUES(1,'s','r','1','{}',2,unixepoch()+600),(2,'s','r','2','{}',2,unixepoch()+600),(3,'s','r','3','{}',2,unixepoch()+600)`); err != nil {
		t.Fatal(err)
	}
	in.End = 2
	run := func(req kbRecoveryRequest) string {
		t.Helper()
		result, err := p.recoverOwnership(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return result.(map[string]any)["revision"].(string)
	}
	rev := run(kbPreviewAdoption(t, p, in))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	if err := p.requestMove(t.Context(), ""); err != errKBRecoveryActive {
		t.Fatal(err)
	}
	if err := p.retryCurrent(t.Context()); err != errKBRecoveryActive {
		t.Fatal(err)
	}
	if batch, err := p.ingressPage(t.Context()); err != nil || len(batch) != 0 {
		t.Fatal(batch, err)
	}
	p.publish(kbStatusOn, kbOwnerView{Recovery: &kbRecoveryBudget{ID: p.record.Recovery.ID}})
	for _, req := range []kbRecoveryRequest{{Action: "advance", Through: 1, Limit: 31}, {Action: "advance", Through: 3, Limit: 2}, {Action: "rollback"}} {
		req.Revision = rev
		if _, err := p.recoverOwnership(t.Context(), req); err == nil {
			t.Fatal("accepted", req.Action)
		}
	}
	run(kbRecoveryRequest{Action: "advance", Revision: rev, Through: 1, Limit: 3})
	if batch, err := p.ingressPage(t.Context()); err != nil || len(batch) != 1 || batch[0].Seq != 1 {
		t.Fatal(batch, err)
	}
	if cfg := p.configuration(2); cfg.Recovery == nil || cfg.Recovery.Limit != 3 {
		t.Fatal("owner budget missing")
	}
}

func TestKBAdoptionLiveBudgetHandshake(t *testing.T) {
	p, _, _, in := kbAdoptFixture(t, false)
	run := func(in kbRecoveryRequest) string {
		t.Helper()
		response, err := p.recoverOwnership(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return response.(map[string]any)["revision"].(string)
	}
	rev := run(kbPreviewAdoption(t, p, in))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	waitForKBTest(t, func() bool {
		stepKBPlacement(t, p)
		view := p.view.Load()
		return view.Status == kbStatusOn && view.Owner.Recovery != nil && view.Owner.Recovery.Limit == 0
	})
	if _, err := p.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "verify"}); err != nil {
		t.Fatal(err)
	}
	rev = run(kbRecoveryRequest{Action: "advance", Revision: rev, Limit: 2})
	stepKBPlacement(t, p)
	if meter := p.view.Load().Owner.Recovery; meter == nil || meter.Limit != 2 || meter.Used != 0 {
		t.Fatal(meter)
	}
	rev = run(kbRecoveryRequest{Action: "release", Revision: rev, Confirmation: "resume-normal-processing"})
	if _, err := p.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "finish", Revision: rev}); err == nil {
		t.Fatal("finish without owner acknowledgement")
	}
	stepKBPlacement(t, p)
	run(kbRecoveryRequest{Action: "finish", Revision: rev})
	if p.record.Recovery != nil || p.record.Epoch != 2 || p.configuration(2).Recovery != nil {
		t.Fatal("did not resume normal processing")
	}
}

func TestKBAdoptionExpiryWhileHeldAndAfterStart(t *testing.T) {
	p, _, _, in := kbAdoptFixture(t, false)
	db := p.host.currentSuper().db
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at) VALUES(1,'s','r','1','{}',2,0)`)
	in.End = 1
	if _, err := p.recoverOwnership(t.Context(), in); err == nil {
		t.Fatal("preview accepted expired input")
	}
	run := func(req kbRecoveryRequest) string {
		t.Helper()
		response, err := p.recoverOwnership(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return response.(map[string]any)["revision"].(string)
	}
	exec("UPDATE kb_source_delivery SET expires_at=unixepoch()+600")
	rev := run(kbPreviewAdoption(t, p, in))
	exec("UPDATE kb_source_delivery SET expires_at=0")
	stepKBPlacement(t, p)
	if _, err := p.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "start", Revision: rev}); err == nil {
		t.Fatal("expired held item started")
	}
	run(kbRecoveryRequest{Action: "rollback", Revision: rev})
	exec("UPDATE kb_source_delivery SET expires_at=unixepoch()+600")
	rev = run(kbPreviewAdoption(t, p, in))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	exec("UPDATE kb_source_delivery SET expires_at=0")
	waitForKBTest(t, func() bool {
		stepKBPlacement(t, p)
		return p.view.Load().Status == kbStatusOn && p.view.Load().Owner.Recovery != nil
	})
	if p.sourceGaps() != 1 {
		t.Fatal("expired input not accounted for")
	}
	move := kbRecoveryRequest{Action: "advance", Revision: rev, Through: 1}
	if _, err := p.recoverOwnership(t.Context(), move); err == nil {
		t.Fatal("advanced without acknowledging lost source")
	}
	move.Revision = run(kbRecoveryRequest{Action: "confirm-gaps", Revision: rev, Gaps: 1, Confirmation: "acknowledge-source-gaps"})
	stepKBPlacement(t, p)
	rev = run(move)
	stepKBPlacement(t, p)
	finish := kbRecoveryRequest{Action: "release", Revision: rev, Confirmation: "resume-normal-processing"}
	if _, err := p.recoverOwnership(t.Context(), finish); err == nil {
		t.Fatal("released an unconfirmed gap")
	}
	finish.Confirmation = "resume-after-source-gaps"
	rev = run(finish)
	stepKBPlacement(t, p)
	run(kbRecoveryRequest{Action: "finish", Revision: rev})
	if p.record.Recovery != nil || p.record.Epoch != 2 {
		t.Fatal("verified gap permanently blocked recovery")
	}
}

func TestKBAdoptionMiddleExpiryStopsNextPage(t *testing.T) {
	p, node, _, in := kbAdoptFixture(t, false)
	db := p.host.currentSuper().db
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at)
 VALUES(1,'s','r','1','{}',2,unixepoch()+600),(2,'s','r','2','{}',2,unixepoch()+600),(3,'s','r','3','{}',2,unixepoch()+600)`)
	in.End = 3
	run := func(req kbRecoveryRequest) string {
		t.Helper()
		response, err := p.recoverOwnership(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return response.(map[string]any)["revision"].(string)
	}
	rev := run(kbPreviewAdoption(t, p, in))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	waitForKBTest(t, func() bool {
		stepKBPlacement(t, p)
		return p.view.Load().Status == kbStatusOn && p.view.Load().Owner.Recovery != nil
	})
	advance := kbRecoveryRequest{Action: "advance", Revision: rev, Through: 3}
	exec("UPDATE kb_source_delivery SET expires_at=0 WHERE seq=2")
	if _, err := p.recoverOwnership(t.Context(), advance); err == nil {
		t.Fatal("advanced across unpruned expiry")
	}
	exec("UPDATE kb_source_delivery SET expires_at=unixepoch()+600 WHERE seq=2")
	rev = run(advance)
	exec("UPDATE kb_source_delivery SET expires_at=0 WHERE seq=2")
	assertHeld := func() {
		t.Helper()
		batch, err := p.ingressPage(t.Context())
		if err != nil || len(batch) != 0 {
			t.Fatalf("delivered across gap: %d, %v", len(batch), err)
		}
	}
	assertHeld()
	if err := p.pruneIngress(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertHeld()
	confirm := kbRecoveryRequest{Action: "confirm-gaps", Revision: rev, Confirmation: "acknowledge-source-gaps"}
	if _, err := p.recoverOwnership(t.Context(), confirm); err == nil {
		t.Fatal("stale gap confirmation")
	}
	confirm.Gaps = 1
	rev = run(confirm)
	batch, err := p.ingressPage(t.Context())
	if err != nil || len(batch) != 2 || batch[0].Seq != 1 || batch[1].Seq != 3 {
		t.Fatal("lost eligible events after confirmation", err)
	}
	// ACK both surviving items. Simulate a completed ingest, so only the
	// recorded gap (not pending work or a low cursor) prevents release.
	if err := p.deliverIngressBatch(t.Context(), batch); err != nil {
		t.Fatal(err)
	}
	node.mu.RLock()
	_, err = node.engine.db.Exec("UPDATE kb_outbox SET status='skipped' WHERE status='pending'")
	node.mu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	check, err := node.inspect(t.Context(), 2)
	if err != nil || check.Pending != 0 || check.Cursor != 3 {
		t.Fatalf("unexpected final inspection: %+v %v", check, err)
	}
	stepKBPlacement(t, p)
	if _, err := p.recoverOwnership(t.Context(), kbRecoveryRequest{Action: "release", Revision: rev, Confirmation: "resume-normal-processing"}); err == nil {
		t.Fatal("release silently ignored earlier gap")
	}
}
