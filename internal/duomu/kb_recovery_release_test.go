package duomu

import (
	"encoding/json"
	"testing"
)

// A completed source interval may still have derived work waiting for model
// quota. Keep that work and the cursor across both sides of the handshake.
func TestKBRecoveryReleaseWithPendingAcrossRestart(t *testing.T) {
	p, node, _, req := kbAdoptFixture(t, false)
	ctx := t.Context()
	hub := p.host.currentSuper()
	const end = 18165
	req.End = end
	db := openTestKBRuntimeDB(t, node.livePath())
	if _, err := db.Exec("INSERT INTO kv(k,v) VALUES('kb_source_cursor',?)", end); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	run := func(in kbRecoveryRequest) string {
		t.Helper()
		out, err := p.recoverOwnership(ctx, in)
		if err != nil {
			t.Fatal(in.Action, err)
		}
		return out.(map[string]any)["revision"].(string)
	}
	syncOwner := func() {
		t.Helper()
		waitForKBTest(t, func() bool { stepKBPlacement(t, p); return p.view.Load().Status == kbStatusOn })
	}
	restart := func() {
		t.Helper()
		node.mu.Lock()
		err := node.closeLocked()
		node.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		p, err = newKBPlacement(hub.s, hub.dir)
		if err != nil {
			t.Fatal(err)
		}
		hub.s.kbPlacement = p
		p.verifyHAOwner = true
		syncOwner()
	}
	rev := run(kbPreviewAdoption(t, p, req))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	syncOwner()
	rev = run(kbRecoveryRequest{Action: "advance", Revision: rev, Through: end, Limit: 30})
	syncOwner()
	id := p.record.Recovery.ID
	for range 30 {
		if err := node.engine.recovery.reserve(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := node.engine.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,created_at,updated_at) VALUES
 ('waiting','topic','a','waiting','pending',1,1),('old','topic','a','old','failed',1,1)`); err != nil {
		t.Fatal(err)
	}
	ev := kbEvent{Source: "ext:larkx", Ref: "room", MsgID: "next1", Mine: true, ChatKind: "dm", Text: "next"}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	const queued = 685
	if _, err := hub.db.Exec(`WITH RECURSIVE incoming(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM incoming WHERE i<?)
 INSERT INTO kb_source_delivery(seq,source,ref,locator,event,payload_bytes,expires_at)
 SELECT ?+i,?,?,'next'||i,json_set(?, '$.MsgID', 'next'||i),?,unixepoch()+600 FROM incoming`,
		queued, end, ev.Source, ev.Ref, string(raw), len(raw)); err != nil {
		t.Fatal(err)
	}
	syncOwner()
	release := kbRecoveryRequest{Action: "release", Revision: rev, Confirmation: "resume-normal-processing"}
	if _, err := p.recoverOwnership(ctx, release); err == nil {
		t.Fatal("pending work requires explicit consent")
	}
	release.Confirmation = "resume-with-pending"
	rev = run(release)
	restart()
	if b := p.view.Load().Owner.Recovery; b == nil || b.ID != id || b.Used != 30 || !b.Release || p.record.Recovery.End != end {
		t.Fatalf("lost release: %+v", b)
	}
	if info, err := node.inspect(ctx, 2); err != nil || info.Cursor != end || info.Pending != 1 {
		t.Fatalf("premature ingress: %+v %v", info, err)
	}
	run(kbRecoveryRequest{Action: "finish", Revision: rev})
	// Node committed an incoming page just before a lost ACK. Re-send on restart.
	if _, err := node.engine.acceptIngress([]kbIngressDelivery{{Seq: end + 1, Event: ev}}); err != nil {
		t.Fatal(err)
	}
	restart()
	if p.record.Recovery != nil || node.engine.recovery.active() != nil {
		t.Fatal("still limited")
	}
	var n int
	for left := queued; left > 0; left = n {
		if err := hub.db.QueryRow("SELECT count(*) FROM kb_source_delivery").Scan(&n); err != nil || n >= left || left-n > kbIngressPagesPerTick*kbIngressBatchSize {
			t.Fatalf("unexpected delivery pace %d -> %d: %v", left, n, err)
		}
		if n > 0 {
			stepKBPlacement(t, p)
		}
	}
	if err := node.engine.db.QueryRow("SELECT count(*) FROM kb_outbox").Scan(&n); err != nil || n != queued {
		t.Fatalf("duplicate or lost input: %d %v", n, err)
	}
	if err := node.engine.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE (job_id='waiting' AND status='pending') OR (job_id='old' AND status='failed')").Scan(&n); err != nil || n != 2 {
		t.Fatalf("changed jobs: %d %v", n, err)
	}
	if b := node.engine.recovery.current.Load(); b == nil || b.ID != id || b.Used != 30 || !b.Release {
		t.Fatalf("lost historical ledger: %+v", b)
	}
}

func TestKBRecoveryRaiseLimitOnline(t *testing.T) {
	p, node, _, in := kbAdoptFixture(t, false)
	run := func(req kbRecoveryRequest) string {
		t.Helper()
		out, err := p.recoverOwnership(t.Context(), req)
		if err != nil {
			t.Fatal(req.Action, err)
		}
		return out.(map[string]any)["revision"].(string)
	}
	rev := run(kbPreviewAdoption(t, p, in))
	rev = run(kbRecoveryRequest{Action: "start", Revision: rev})
	waitForKBTest(t, func() bool { stepKBPlacement(t, p); return p.view.Load().Status == kbStatusOn })
	rev = run(kbRecoveryRequest{Action: "advance", Revision: rev, Limit: 1})
	stepKBPlacement(t, p)
	id := p.record.Recovery.ID
	if err := node.engine.recovery.reserve(t.Context(), id, nil); err != nil {
		t.Fatal(err)
	}
	req := kbRecoveryRequest{Action: "advance", Revision: rev, Limit: 60}
	if _, err := p.recoverOwnership(t.Context(), req); err == nil {
		t.Fatal("accepted unconfirmed raise")
	}
	req.Confirmation = "raise-recovery-limit"
	run(req)
	stepKBPlacement(t, p)
	if b := p.view.Load().Owner.Recovery; b == nil || b.ID != id || b.Used != 1 || b.Limit != 60 {
		t.Fatalf("invalid raised budget: %+v", b)
	}
	if _, err := p.recoverOwnership(t.Context(), req); err == nil {
		t.Fatal("accepted stale approval")
	}
	if err := node.engine.recovery.reserve(t.Context(), id, nil); err != nil {
		t.Fatal(err)
	}
	meter, err := openKBRecoveryMeter(node.engine.db)
	if err != nil || meter.active() == nil || meter.active().Used != 2 || meter.active().Limit != 60 || meter.active().ID != id {
		t.Fatalf("lost extension after reopen: %v", err)
	}
}
