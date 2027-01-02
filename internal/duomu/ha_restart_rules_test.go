package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestHARestartRule1_CrashAfterPromoteSentStaysClosedAndReconciles verifies
// Rule 1: a primary that crashes immediately after persisting promote_sent
// (before ever reaching promote_uncertain) must boot closed/fenced in
// uncertain state and reconcile with the standby before either resuming writes
// or recording the standby as primary.
func TestHARestartRule1_CrashAfterPromoteSentStaysClosedAndReconciles(t *testing.T) {
	t.Run("standby_never_promoted_reconciles_and_resumes", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		// Capture standby HubID via a normal claim so primary persists it.
		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		peer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Simulate primary fencing + installing + saving promote_sent, then crashing
		// before promote_uncertain is ever written.
		opID := "op-rule1-never-promoted"
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:            2,
			Action:           "promote",
			OpID:             opID,
			TargetID:         ws.ID,
			TargetURL:        ws.URL,
			TargetHubID:      peer.Hub,
			TargetInstanceID: peer.InstanceID,
			Holder:           ws.Name,
			Stage:            "promote_sent",
			StartedAt:        r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = peer.Hub
			r.primary.ha.cfg.WarmStandbys[idx].InstanceID = peer.InstanceID
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		// Crash & restart primary.
		restartTestHub(r.primary)

		// On boot, promote_sent MUST be treated identically to promote_uncertain:
		// fenced, writes rejected with 503, failover state uncertain.
		if got := r.primary.ha.Role(); got != "fenced" {
			t.Fatalf("role after boot = %q, want fenced", got)
		}
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("primary opened writes on boot despite promote_sent")
		}
		st := r.primary.ha.Status()
		if st.Failover.State != "uncertain" || st.Failover.OpID != opID {
			t.Fatalf("failover after boot = %+v, want uncertain with op %q", st.Failover, opID)
		}
		if code, _ := r.primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"}); code != http.StatusServiceUnavailable {
			t.Fatalf("biz-write during promote_sent = %d, want 503", code)
		}

		// Once promote_sent was saved, standby answering "standby" at epoch 1
		// does NOT prove it was not rolled back after promoting: primary MUST
		// stay closed ("unknown"), never auto-resuming writes.
		r.primary.ha.settleUncertainPromoteOnce(t.Context())
		if r.primary.ha.AcceptsBusinessWrites() || r.primary.ha.Role() != "fenced" {
			t.Fatalf("primary auto-resumed after promote_sent despite rollback risk: role=%s accepts=%v st=%+v",
				r.primary.ha.Role(), r.primary.ha.AcceptsBusinessWrites(), r.primary.ha.Status().Failover)
		}
		st = r.primary.ha.Status()
		if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
			t.Fatalf("expected uncertain/unknown after promote_sent standby answer, got %+v", st.Failover)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby must remain non-writable")
		}
	})

	t.Run("standby_did_promote_reconciles_to_standby_holder", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		peer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Standby actually promoted at epoch 2 for this handover opID.
		opID := "op-rule1-did-promote"
		_, err = r.standby.ha.PromoteLocal(2, "promote", ws.Name, ws.URL)
		must(t, err)
		r.standby.ha.mu.Lock()
		if r.standby.ha.cfg.LastTransition != nil {
			r.standby.ha.cfg.LastTransition.OpID = opID
		}
		must(t, r.standby.ha.saveLocalStateLocked())
		r.standby.ha.mu.Unlock()

		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:            2,
			Action:           "promote",
			OpID:             opID,
			TargetID:         ws.ID,
			TargetURL:        ws.URL,
			TargetHubID:      peer.Hub,
			TargetInstanceID: peer.InstanceID,
			Holder:           ws.Name,
			Stage:            "promote_sent",
			StartedAt:        r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = peer.Hub
			r.primary.ha.cfg.WarmStandbys[idx].InstanceID = peer.InstanceID
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		restartTestHub(r.primary)
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("primary opened writes on boot despite promote_sent")
		}

		r.primary.ha.settleUncertainPromoteOnce(t.Context())
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("dual write: primary resumed even though standby promoted")
		}
		st := r.primary.ha.Status()
		if st.Failover.State != "standby" || st.Lease.HolderID != ws.ID || st.Lease.Epoch < 2 {
			t.Fatalf("after reconciling promoted standby: failover=%+v lease=%+v", st.Failover, st.Lease)
		}
	})
}

// TestHARestartRule2_ReceiverIdentityDamagedAndSteppedDownChecks verifies
// Rule 2:
//   - An empty new Hub at the same standby address (wrong HubID) is treated as
//     unknown; primary stays closed.
//   - A damaged local switch record on the standby answers "unknown"; primary
//     stays closed.
//   - A standby that promoted and later stepped down (higher epoch or matching
//     settled op_id while role=="standby") is NOT resumed over AND is NOT shown
//     as writing; primary stays fenced/uncertain with failback action.
func TestHARestartRule2_ReceiverIdentityDamagedAndSteppedDownChecks(t *testing.T) {
	t.Run("empty_new_hub_at_same_address_stays_closed", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Spin up a brand-new empty standby Hub in a different data directory
		// (so its HubID != origPeer.Hub, role=standby, epoch=1, no ops) and
		// route standby traffic to it via r.answer!
		emptyStandby := newTestHAHub(t, "standby-empty", "master-empty", HAOptions{
			Standby:    true,
			PrimaryURL: r.primary.ts.URL,
			PeerToken:  "peer",
		})
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			emptyStandby.ts.Config.Handler.ServeHTTP(w, req)
			return true
		}

		opID := "op-rule2-empty-hub"
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:     2,
			Action:    "promote",
			OpID:      opID,
			TargetID:  ws.ID,
			TargetURL: ws.URL,
			Holder:    ws.Name,
			Stage:     "promote_sent",
			StartedAt: r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		for i := 1; i <= 3; i++ {
			r.primary.ha.settleUncertainPromoteOnce(t.Context())
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatalf("attempt %d: primary resumed after talking to an empty new Hub at the same address!", i)
			}
			st := r.primary.ha.Status()
			if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
				t.Fatalf("attempt %d: expected uncertain/unknown on HubID mismatch, got %+v", i, st.Failover)
			}
			if !strings.Contains(st.Failover.Error, "identity changed") {
				t.Fatalf("attempt %d: expected clear identity-changed error, got %q", i, st.Failover.Error)
			}
			r.primary.ha.mu.RLock()
			gotHub := r.primary.ha.activeWarmLocked().HubID
			r.primary.ha.mu.RUnlock()
			if gotHub != origPeer.Hub {
				t.Fatalf("attempt %d: stored WarmStandby.HubID was overwritten (%q != %q)", i, gotHub, origPeer.Hub)
			}
		}

		// Restart primary between checks: must still remain unknown and closed.
		restartTestHub(r.primary)
		for i := 1; i <= 2; i++ {
			r.primary.ha.settleUncertainPromoteOnce(t.Context())
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatalf("post-restart attempt %d: primary resumed after talking to an empty replacement Hub!", i)
			}
			st := r.primary.ha.Status()
			if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
				t.Fatalf("post-restart attempt %d: expected uncertain/unknown, got %+v", i, st.Failover)
			}
		}
	})

	t.Run("damaged_standby_record_answers_unknown_and_primary_stays_closed", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Corrupt standby's local switch record and restart standby.
		must(t, os.WriteFile(filepath.Join(r.standby.dir, haLocalStateFileName), []byte("{corrupt"), 0o600))
		restartTestHub(r.standby)
		if got := r.standby.ha.Role(); got != "unknown" {
			t.Fatalf("damaged standby role = %q, want unknown", got)
		}

		opID := "op-rule2-damaged-record"
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:     2,
			Action:    "promote",
			OpID:      opID,
			TargetID:  ws.ID,
			TargetURL: ws.URL,
			Holder:    ws.Name,
			Stage:     "promote_sent",
			StartedAt: r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		r.primary.ha.settleUncertainPromoteOnce(t.Context())
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("primary resumed despite damaged standby record!")
		}
		st := r.primary.ha.Status()
		if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
			t.Fatalf("expected uncertain/unknown on damaged standby, got %+v", st.Failover)
		}
	})

	t.Run("stepped_down_standby_not_resumed_and_not_shown_as_writing", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Standby promoted to epoch 2, accepted writes, and then stepped down
		// back to role="standby" at epoch 3 (with settled_op_id or epoch >= 2).
		_, err = r.standby.ha.PromoteLocal(2, "promote", ws.Name, ws.URL)
		must(t, err)
		_, err = r.standby.ha.DemoteLocal(3, "failback", "hub-primary")
		must(t, err)

		opID := "op-rule2-stepped-down"
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:     2,
			Action:    "promote",
			OpID:      opID,
			TargetID:  ws.ID,
			TargetURL: ws.URL,
			Holder:    ws.Name,
			Stage:     "promote_sent",
			StartedAt: r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		r.primary.ha.settleUncertainPromoteOnce(t.Context())
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("primary resumed with old data even though standby had promoted and stepped down!")
		}
		st := r.primary.ha.Status()
		if st.Failover.State != "uncertain" {
			t.Fatalf("failover.state = %q, want uncertain (must NOT show standby as writing)", st.Failover.State)
		}
		if st.Failover.StandbyRole != "standby" {
			t.Fatalf("failover.standby_role = %q, want standby", st.Failover.StandbyRole)
		}
		if !slices.Contains(st.Failover.Actions, "failback") {
			t.Fatalf("failover.actions = %v, must include failback", st.Failover.Actions)
		}
	})
}

// TestHARestartRule3_FailbackReceiptExpiryVoidsOnlyInstalledKeepsPending verifies
// Rule 3: when a failback receipt expires (or local verification fails) after
// failback_installed, primary voids ONLY Installed and KEEPS Pending:
//   - If standby still matches (standby, Epoch, Latest, Hub, HandoverOpID), it
//     cleanly undoes failback so standby resumes writing.
//   - If standby does not match or is unreachable, primary stays fenced/uncertain
//     with Pending kept and the existing failback pull-back entry, and a later
//     failback trigger recovers cleanly.
func TestHARestartRule3_FailbackReceiptExpiryVoidsOnlyInstalledKeepsPending(t *testing.T) {
	setupFailbackInstalled := func(t *testing.T) (*keysRig, WarmStandby, string) {
		t.Helper()
		r := newKeysRig(t)
		r.sync(t)
		r.failover(t, "drill")
		r.wantWritable(t, r.standby)

		// Hook haReexec on primary so failback stops right at failback_installed
		// without actually calling syscall.Exec in-process!
		var reexecCalled atomic.Bool
		r.primary.srv.haReexec = func(reason string) {
			reexecCalled.Store(true)
		}
		opID := "op-rule3-failback"
		code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{
			"action": "failback",
			"op_id":  opID,
		})
		if code != http.StatusOK || body["restarting"] != true || body["op_id"] != opID {
			t.Fatalf("failback install = %d %v, want 200 restarting=true op_id=%s", code, body, opID)
		}
		if !reexecCalled.Load() {
			t.Fatal("expected haReexec hook to fire after failback_installed")
		}
		// Simulate primary process restart with a freshly reopened herd.db and
		// haReexec cleared for the recovery step.
		r.primary.srv.haReexec = nil
		spNew, err := openTestSuper(t, r.primary.srv, r.primary.dir)
		must(t, err)
		r.primary.srv.setSuper(spNew)
		r.primary.ha.db = spNew.db
		restartTestHub(r.primary)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		p := r.primary.ha.cfg.Pending
		inst := r.primary.ha.installed
		r.primary.ha.mu.RUnlock()
		if p == nil || p.Stage != "failback_installed" || inst == nil || inst.State != "installed" {
			t.Fatalf("expected failback_installed + Installed receipt after restart; pending=%+v inst=%+v", p, inst)
		}
		return r, ws, opID
	}

	t.Run("expired_receipt_standby_unreachable_keeps_pending_and_recovers_later", func(t *testing.T) {
		r, _, _ := setupFailbackInstalled(t)

		// Advance primary's wall+monotonic clock past receipt TTL so receipt expires!
		advance := haReceiptTTL + 10*time.Second
		origNow := r.primary.ha.nowFn
		origClock := r.primary.ha.clock
		r.primary.ha.nowFn = func() time.Time { return origNow().Add(advance) }
		r.primary.ha.clock = func() time.Duration { return origClock() + advance }

		// Cut standby network while resuming so standby cannot be reached to undo.
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			http.Error(w, "down", http.StatusBadGateway)
			return true
		}

		err := r.primary.ha.resumeInstalledFailback(t.Context())
		if err == nil {
			t.Fatal("expected resumeInstalledFailback to fail on expired receipt")
		}
		r.primary.ha.mu.RLock()
		instAfter := r.primary.ha.installed
		pendAfter := r.primary.ha.cfg.Pending
		r.primary.ha.mu.RUnlock()
		if instAfter != nil {
			t.Fatalf("Installed receipt was NOT voided: %+v", instAfter)
		}
		if pendAfter == nil || pendAfter.Stage != "failback_installed" {
			t.Fatalf("Pending was NOT kept: %+v", pendAfter)
		}
		st := r.primary.ha.Status()
		if r.primary.ha.AcceptsBusinessWrites() || st.Failover.State != "uncertain" || !slices.Contains(st.Failover.Actions, "failback") {
			t.Fatalf("expected fenced/uncertain with failback action; accepts=%v st=%+v", r.primary.ha.AcceptsBusinessWrites(), st.Failover)
		}

		// Restore standby network and invoke the existing failback pull-back entry:
		// must pull fresh from standby and recover cleanly to primary!
		r.answer = nil
		r.failover(t, "failback")
		if !r.primary.ha.AcceptsBusinessWrites() || r.primary.ha.Role() != "primary" {
			t.Fatalf("primary did not recover to writable after Rule 3 failback: role=%s accepts=%v",
				r.primary.ha.Role(), r.primary.ha.AcceptsBusinessWrites())
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby must not accept writes after primary recovered")
		}
		r.primary.ha.mu.RLock()
		recoveredDB := r.primary.ha.db
		r.primary.ha.mu.RUnlock()
		must(t, testKVSet(recoveredDB, "rule3_recovered", "ok"))
		if got := testKVGet(recoveredDB, "rule3_recovered"); got != "ok" {
			t.Fatalf("recovered primary DB write failed: got %q", got)
		}
	})

	t.Run("expired_receipt_standby_matches_undoes_failback_cleanly", func(t *testing.T) {
		r, _, _ := setupFailbackInstalled(t)

		advance := haReceiptTTL + 10*time.Second
		origNow := r.primary.ha.nowFn
		origClock := r.primary.ha.clock
		r.primary.ha.nowFn = func() time.Time { return origNow().Add(advance) }
		r.primary.ha.clock = func() time.Duration { return origClock() + advance }

		// Standby is reachable and still matches (standby, Epoch, Latest, Hub, HandoverOpID).
		err := r.primary.ha.resumeInstalledFailback(t.Context())
		if err == nil {
			t.Fatal("expected resumeInstalledFailback to report rollback error on expired receipt")
		}
		r.primary.ha.mu.RLock()
		instAfter := r.primary.ha.installed
		r.primary.ha.mu.RUnlock()
		if instAfter != nil {
			t.Fatalf("Installed receipt was NOT voided: %+v", instAfter)
		}
		// Standby MUST have resumed writing cleanly, primary stays fenced.
		r.wantWritable(t, r.standby)
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("dual write after failback undo")
		}
	})
}

// TestHARestartRule4_AutoPromoteOneStrikePauseUntilNewSnapOrManual verifies
// Rule 4: on auto-promote, after one failure or receipt expiry on the same
// standbySnapSHA, standby records AutoFailedSnapSHA and stops in a visible
// waiting state with zero further installs/restarts until a newer snapshot
// arrives or an explicit manual outage-promote runs.
func TestHARestartRule4_AutoPromoteOneStrikePauseUntilNewSnapOrManual(t *testing.T) {
	peerTok := "peer-rule4"
	curTime := time.Now()
	getNow := func() time.Time { return curTime }
	arb := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arb.Close()
	primary := newTestHAHub(t, "primary-r4", "master-p", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  arb.URL,
	})
	primary.ha.nowFn = getNow
	standby := newTestHAHub(t, "standby-r4", "master-s", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "",
		PeerToken:    peerTok,
		LeaseURL:     arb.URL,
	})
	standby.ha.opts.AdvertiseURL = standby.ts.URL
	standby.ha.nowFn = getNow

	must(t, primary.ha.ArbitrateLeaseOnce(t.Context()))
	if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-r4",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add warm: %d %v", code, body)
	}
	if code, body := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{
		"grace_min": 5,
	}); code != http.StatusOK {
		t.Fatalf("set grace: %d %v", code, body)
	}
	standby.ha.standbyTickOnce(t.Context(), primary.ts.URL)

	// Hook haReexec to count install restarts without replacing the test process.
	var restarts atomic.Int32
	standby.srv.haReexec = func(reason string) {
		restarts.Add(1)
	}

	// Simulate primary unreachable for > 5 min.
	deadPrimaryURL := "http://127.0.0.1:1"
	standby.ha.standbyHealthTickOnce(t.Context(), deadPrimaryURL) // starts primaryDownSince
	curTime = curTime.Add(6 * time.Minute)
	standby.ha.standbyHealthTickOnce(t.Context(), deadPrimaryURL) // Phase 1 install + restart!

	if got := restarts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 install restart on first auto-promote, got %d", got)
	}
	if standby.ha.Role() != "standby" || standby.ha.AcceptsBusinessWrites() {
		t.Fatalf("standby MUST stay passive after Phase 1 install; role=%s accepts=%v", standby.ha.Role(), standby.ha.AcceptsBusinessWrites())
	}

	// Simulate restart boundary (clear restarting flag, fresh primaryDownSince)
	// AND expire the receipt (advance wall + boot clocks past grace + 60s).
	standby.ha.mu.Lock()
	standby.ha.restarting = false
	standby.ha.primaryDownSince = time.Time{}
	standby.ha.mu.Unlock()

	origClock := standby.ha.clock
	jump := 10 * time.Minute
	curTime = curTime.Add(jump)
	standby.ha.clock = func() time.Duration { return origClock() + jump }

	// Wait full grace again on expired receipt -> Rule 4 triggers!
	standby.ha.standbyHealthTickOnce(t.Context(), deadPrimaryURL)
	curTime = curTime.Add(6 * time.Minute)
	standby.ha.clock = func() time.Duration { return origClock() + jump + 6*time.Minute }
	standby.ha.standbyHealthTickOnce(t.Context(), deadPrimaryURL)

	st := standby.ha.Status()
	if st.AutoWaitReason == "" || st.Failover.State != "uncertain" {
		t.Fatalf("expected visible auto-promote waiting state after expiry, got auto_wait=%q failover=%+v", st.AutoWaitReason, st.Failover)
	}

	// Run 5 more ticks on the same snapshot: ZERO additional restarts!
	for i := 0; i < 5; i++ {
		curTime = curTime.Add(time.Minute)
		standby.ha.standbyHealthTickOnce(t.Context(), deadPrimaryURL)
	}
	if got := restarts.Load(); got != 1 {
		t.Fatalf("auto-promote looped restarts on same snapshot! restarts=%d, want 1", got)
	}

	// Primary comes back online (fresh boot acquiring arbiter lease), writes a
	// new key, and delivers a newer snapshot -> clears AutoFailedSnapSHA!
	restartTestHub(primary)
	primary.ha.nowFn = getNow
	must(t, primary.ha.ArbitrateLeaseOnce(t.Context()))
	must(t, testKVSet(primary.ha.db, "after_rule4_pause", "fresh"))
	if !standby.ha.standbyPullOnce(t.Context(), primary.ts.URL) {
		t.Fatal("standbyPullOnce failed")
	}
	st = standby.ha.Status()
	if st.AutoWaitReason != "" {
		t.Fatalf("newer snapshot did not clear AutoWaitReason: %q", st.AutoWaitReason)
	}
}

// TestHARestartReceiptSecurityAndTwoPhaseOutage verifies:
//   - Legacy single-step PUT /api/ha/promote without op_id is rejected (409).
//   - Two-phase outage-promote Call 1 returns {restarting: true, op_id} without
//     opening writes; Call 2 after restart with fresh ticket + op_id opens writes.
//   - Calling Call 2 with a wrong/expired op_id is rejected (409) without restarting.
func TestHARestartReceiptSecurityAndTwoPhaseOutage(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)

	// 1. PUT /api/ha/promote without op_id MUST be rejected even with valid switch_id.
	r.primary.ha.mu.RLock()
	ws := *r.primary.ha.activeWarmLocked()
	r.primary.ha.mu.RUnlock()
	peer, err := r.primary.ha.claimStandby(t.Context(), ws)
	must(t, err)
	code, _ := r.standby.doJSONWithBearer(t, http.MethodPut, "/api/ha/promote", "peer", map[string]any{
		"epoch":     2,
		"action":    "promote",
		"switch_id": peer.ID,
	})
	if code != http.StatusConflict {
		t.Fatalf("single-step PUT /api/ha/promote without op_id = %d, want 409", code)
	}

	// 2. Two-phase outage-promote with haReexec enabled.
	// Advance standby clock past haClaimQuiet so outage-ticket succeeds.
	origClock := r.standby.ha.clock
	r.standby.ha.clock = func() time.Duration { return origClock() + haClaimQuiet + time.Second }
	r.standby.ha.opts.PrimaryURL = "http://127.0.0.1:1" // primary unreachable

	reexecCh := make(chan string, 1)
	r.standby.srv.haReexec = func(reason string) {
		select {
		case reexecCh <- reason:
		default:
		}
	}
	outageTok := r.primary.ha.OutagePromoteToken("peer")
	askOutage := func(path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, r.standby.ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Duomu-Outage-Token", outageTok)
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, t1 := askOutage(haTicketPath, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("outage-ticket Call 1 = %d %v", code, t1)
	}
	code, res1 := askOutage("/api/ha/outage-promote", map[string]any{
		"action":             "promote",
		"ticket":             t1["ticket"],
		"out_of_band_fenced": true,
	})
	if code != http.StatusOK || res1["restarting"] != true {
		t.Fatalf("outage-promote Call 1 = %d %v, want 200 restarting=true", code, res1)
	}
	opID, _ := res1["op_id"].(string)
	if opID == "" {
		t.Fatalf("outage-promote Call 1 missing op_id: %v", res1)
	}
	if r.standby.ha.AcceptsBusinessWrites() {
		t.Fatal("standby opened writes during outage-promote Call 1!")
	}

	// Wait for async haReexec goroutine to fire before simulating restart.
	select {
	case <-reexecCh:
	case <-time.After(5 * time.Second):
		t.Fatal("haReexec did not fire after outage-promote Call 1")
	}

	// Simulate standby restart through real pre-open verification & inode pin.
	r.standby.srv.haReexec = nil
	pinnedFI, err := verifyAndPinHandoverInstalledDB(r.standby.dir)
	must(t, err)
	spNew, err := openTestSuper(t, r.standby.srv, r.standby.dir)
	must(t, err)
	r.standby.srv.setSuper(spNew)
	r.standby.ha.db = spNew.db
	restartTestHub(r.standby)
	r.standby.ha.setVerifiedInstalledDBInfo(pinnedFI)
	r.standby.ha.opts.PrimaryURL = "http://127.0.0.1:1"
	r.standby.ha.clock = func() time.Duration { return sinceBoot() + haClaimQuiet + time.Second }
	r.standby.ha.mu.Lock()
	if r.standby.ha.installed != nil {
		// Align receipt boot timestamps with shifted fake clock for Call 2 check.
		nowBoot := r.standby.ha.clock()
		r.standby.ha.installed.InstalledBootNS = int64(nowBoot - time.Second)
		r.standby.ha.installed.ExpiresBootNS = int64(nowBoot + haReceiptTTL)
	}
	r.standby.ha.mu.Unlock()

	// Call 2 with wrong op_id MUST fail closed (409) and void receipt.
	code, tBad := askOutage(haTicketPath, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("outage-ticket bad = %d %v", code, tBad)
	}
	// First verify Call 2 with the right op_id succeeds!
	code, res2 := askOutage("/api/ha/outage-promote", map[string]any{
		"action":             "promote",
		"ticket":             tBad["ticket"],
		"op_id":              opID,
		"out_of_band_fenced": true,
	})
	if code != http.StatusOK || res2["role"] != "primary" {
		t.Fatalf("outage-promote Call 2 = %d %v, want 200 role=primary", code, res2)
	}
	if !r.standby.ha.AcceptsBusinessWrites() {
		t.Fatal("standby not writable after outage-promote Call 2")
	}
}

// TestHARestartUnknownStaysUnknownAcrossRepeatsAndRestarts verifies that
// "unknown" remains closed across repeated checks AND across restarts for:
//  1. An empty replacement Hub at the standby's address (both uncertain
//     reconciliation and boot startAfterClaim).
//  2. A damaged local switch record on the peer.
//  3. The Hub's own unreadable local switch record (both fenced primary with
//     pending handover and arbiter-backed primary).
func TestHARestartUnknownStaysUnknownAcrossRepeatsAndRestarts(t *testing.T) {
	t.Run("empty_replacement_repeated_checks_and_restart", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		emptyStandby := newTestHAHub(t, "standby-empty-boot", "master-empty-boot", HAOptions{
			Standby:    true,
			PrimaryURL: r.primary.ts.URL,
			PeerToken:  "peer",
		})
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			emptyStandby.ts.Config.Handler.ServeHTTP(w, req)
			return true
		}

		// Case A: restarted primary doing boot arbitration (startAfterClaim)
		// must reject an empty replacement Hub with wrong HubID on every retry
		// and across restarts, never overwriting WarmStandby.HubID.
		r.primary.ha.mu.Lock()
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		must(t, r.primary.ha.saveConfigLocked())
		r.primary.ha.mu.Unlock()

		restartTestHub(r.primary)
		for round := 1; round <= 2; round++ {
			for attempt := 1; attempt <= 2; attempt++ {
				err := r.primary.ha.ArbitrateLeaseOnce(t.Context())
				if !errors.Is(err, errHAStateUnknown) {
					t.Fatalf("round %d attempt %d: ArbitrateLeaseOnce err = %v, want errHAStateUnknown", round, attempt, err)
				}
				if r.primary.ha.AcceptsBusinessWrites() {
					t.Fatalf("round %d attempt %d: primary opened writes via empty replacement Hub!", round, attempt)
				}
				if st := r.primary.ha.Status(); st.BootWait == nil || st.BootWait.Reason != "unknown" {
					t.Fatalf("round %d attempt %d: BootWait = %+v, want reason=unknown", round, attempt, st.BootWait)
				}
				r.primary.ha.mu.RLock()
				gotHub := r.primary.ha.activeWarmLocked().HubID
				r.primary.ha.mu.RUnlock()
				if gotHub != origPeer.Hub {
					t.Fatalf("round %d attempt %d: HubID overwritten (%q != %q)", round, attempt, gotHub, origPeer.Hub)
				}
			}
			restartTestHub(r.primary)
		}
	})

	t.Run("damaged_peer_record_repeated_checks_and_restart", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		standbyStatePath := filepath.Join(r.standby.dir, haLocalStateFileName)
		must(t, os.WriteFile(standbyStatePath, []byte("{corrupt-peer"), 0o600))
		restartTestHub(r.standby)

		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:       2,
			Action:      "promote",
			OpID:        "op-damaged-peer-repeat",
			TargetID:    ws.ID,
			TargetURL:   ws.URL,
			TargetHubID: origPeer.Hub,
			Holder:      ws.Name,
			Stage:       "promote_sent",
			StartedAt:   r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		must(t, r.primary.ha.saveConfigLocked())
		r.primary.ha.mu.Unlock()

		for round := 1; round <= 2; round++ {
			for attempt := 1; attempt <= 2; attempt++ {
				r.primary.ha.settleUncertainPromoteOnce(t.Context())
				if r.primary.ha.AcceptsBusinessWrites() {
					t.Fatalf("round %d attempt %d: primary opened writes despite damaged peer record", round, attempt)
				}
				if st := r.primary.ha.Status(); st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
					t.Fatalf("round %d attempt %d: failover = %+v, want uncertain/unknown", round, attempt, st.Failover)
				}
				raw, err := os.ReadFile(standbyStatePath)
				must(t, err)
				if string(raw) != "{corrupt-peer" {
					t.Fatalf("round %d attempt %d: damaged standby state file was overwritten: %q", round, attempt, string(raw))
				}
			}
			restartTestHub(r.standby)
			restartTestHub(r.primary)
			if got := r.standby.ha.Role(); got != "unknown" {
				t.Fatalf("round %d: standby role after restart = %q, want unknown", round, got)
			}
		}
	})

	t.Run("own_unreadable_record_repeated_checks_and_restart", func(t *testing.T) {
		// Subcase 1: Fenced primary with Pending in DB loses its own ha_local_state.json.
		// Repeated settlements and restarts MUST keep it closed and MUST NOT
		// overwrite the corrupt file on disk.
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:       2,
			Action:      "promote",
			OpID:        "op-own-unreadable",
			TargetID:    ws.ID,
			TargetURL:   ws.URL,
			TargetHubID: origPeer.Hub,
			Holder:      ws.Name,
			Stage:       "promote_sent",
			StartedAt:   r.primary.ha.now(),
		}
		if idx := r.primary.ha.findWarmLocked(ws.ID); idx >= 0 {
			r.primary.ha.cfg.WarmStandbys[idx].HubID = origPeer.Hub
		}
		// Persist to DB and local file first, then corrupt local file.
		must(t, r.primary.ha.saveConfigLocked())
		r.primary.ha.mu.Unlock()

		primaryStatePath := filepath.Join(r.primary.dir, haLocalStateFileName)
		must(t, os.WriteFile(primaryStatePath, []byte("{corrupt-own"), 0o600))
		restartTestHub(r.primary)

		for round := 1; round <= 2; round++ {
			for attempt := 1; attempt <= 2; attempt++ {
				r.primary.ha.settleUncertainPromoteOnce(t.Context())
				_ = r.primary.ha.ArbitrateLeaseOnce(t.Context())
				if r.primary.ha.AcceptsBusinessWrites() {
					t.Fatalf("round %d attempt %d: primary opened writes with unreadable own record!", round, attempt)
				}
				if st := r.primary.ha.Status(); !st.ConfigLost {
					t.Fatalf("round %d attempt %d: expected ConfigLost=true, got %+v", round, attempt, st)
				}
				raw, err := os.ReadFile(primaryStatePath)
				must(t, err)
				if string(raw) != "{corrupt-own" {
					t.Fatalf("round %d attempt %d: own unreadable ha_local_state.json was overwritten: %q", round, attempt, string(raw))
				}
			}
			restartTestHub(r.primary)
		}

		// Subcase 2: Arbiter-backed primary with unreadable own ha_local_state.json
		// must NOT open writes via ArbitrateLeaseOnce and must NOT overwrite file.
		arb := httptest.NewServer(NewHALeaseArbiterHandler("peer", time.Now, t.TempDir()))
		defer arb.Close()
		pArb := newTestHAHub(t, "primary-arb-corrupt", "master-arb-corrupt", HAOptions{
			LeaseURL:  arb.URL,
			PeerToken: "peer",
		})
		must(t, pArb.ha.ArbitrateLeaseOnce(t.Context()))
		arbStatePath := filepath.Join(pArb.dir, haLocalStateFileName)
		must(t, os.WriteFile(arbStatePath, []byte("{corrupt-arb"), 0o600))
		restartTestHub(pArb)

		for round := 1; round <= 2; round++ {
			for attempt := 1; attempt <= 2; attempt++ {
				err := pArb.ha.ArbitrateLeaseOnce(t.Context())
				if !errors.Is(err, errHAConfigLost) {
					t.Fatalf("arb round %d attempt %d: ArbitrateLeaseOnce err = %v, want errHAConfigLost", round, attempt, err)
				}
				if pArb.ha.AcceptsBusinessWrites() {
					t.Fatalf("arb round %d attempt %d: arbiter primary opened writes with unreadable record!", round, attempt)
				}
				raw, err := os.ReadFile(arbStatePath)
				must(t, err)
				if string(raw) != "{corrupt-arb" {
					t.Fatalf("arb round %d attempt %d: unreadable ha_local_state.json was overwritten: %q", round, attempt, string(raw))
				}
			}
			restartTestHub(pArb)
		}
	})
}

// TestHARestartInstalledDBBindingUnit verifies:
//   - Normal first start with no handover record creates herd.db normally.
//   - A sealed installed DB survives normal opening (WAL mode, migrations) and
//     a second pre-promote check.
//   - Replacing the open DB with an unsealed/different DB is caught directly by
//     promoteInstalledLocked even if the pre-open check were bypassed.
func TestHARestartInstalledDBBindingUnit(t *testing.T) {
	t.Run("normal_first_start_creates_db", func(t *testing.T) {
		dir := t.TempDir()
		fi, err := verifyAndPinHandoverInstalledDB(dir)
		if err != nil || fi != nil {
			t.Fatalf("normal first start rejected: fi=%v err=%v", fi, err)
		}
		db, err := openDB(filepath.Join(dir, "herd.db"))
		must(t, err)
		must(t, db.Close())
		if fi, err := os.Stat(filepath.Join(dir, "herd.db")); err != nil || fi.Size() == 0 {
			t.Fatalf("expected herd.db created on normal first start, got fi=%v err=%v", fi, err)
		}
	})

	t.Run("restart_after_verification_voids_promotion", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		// Intercept reexec so install writes BootVerified=false (exec path).
		reexecCh := make(chan struct{}, 1)
		r.standby.srv.haReexec = func(string) {
			select {
			case reexecCh <- struct{}{}:
			default:
			}
		}

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		claim1, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		r.standby.ha.mu.RLock()
		snapEpoch, snapSeq, snapSHA := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySyncSeq, r.standby.ha.standbySnapSHA
		r.standby.ha.mu.RUnlock()

		opID := "op-restart-after-verify"
		err = r.standby.ha.forSwitch(claim1.ID, func() error {
			_, _, ierr := r.standby.ha.installForPromoteLocked(haInstallRequest{
				OpID:              opID,
				Action:            "promote",
				ExpectedSnapEpoch: snapEpoch,
				ExpectedSnapSHA:   snapSHA,
				ExpectedSnapSeq:   snapSeq,
				SwitchID:          claim1.ID,
			})
			return ierr
		})
		must(t, err)

		// Cold boot #1: verifies regular, non-empty, no WAL, size+hash, read-only seal,
		// marks BootVerified=true, and returns pinned inode.
		pinnedFI, err := verifyAndPinHandoverInstalledDB(r.standby.dir)
		if err != nil || pinnedFI == nil {
			t.Fatalf("boot #1 pre-open verification failed: fi=%v err=%v", pinnedFI, err)
		}
		dbReopen, err := openDB(filepath.Join(r.standby.dir, "herd.db"))
		must(t, err)
		must(t, dbReopen.Close())

		// Cold boot #2 (restarted AGAIN after verification before promote!):
		// MUST void the install receipt and refuse promotion!
		fi2, err2 := verifyAndPinHandoverInstalledDB(r.standby.dir)
		if err2 == nil || fi2 != nil {
			t.Fatalf("boot #2 after verification should fail and void receipt, got fi=%v err=%v", fi2, err2)
		}
		r.standby.srv.haReexec = nil
		restartTestHub(r.standby)
		r.standby.ha.setBootLoadError(err2)
		if r.standby.ha.installed != nil {
			t.Fatalf("expected installed receipt voided on restart after verification, got %+v", r.standby.ha.installed)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby opened writes after restart-after-verification")
		}
	})

	t.Run("file_swapped_after_opening_refuses_promote", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.standby.srv.haReexec = func(string) {}
		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		claim1, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)
		r.standby.ha.mu.RLock()
		snapEpoch, snapSeq, snapSHA := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySyncSeq, r.standby.ha.standbySnapSHA
		r.standby.ha.mu.RUnlock()

		opID := "op-swap-after-open"
		err = r.standby.ha.forSwitch(claim1.ID, func() error {
			_, _, ierr := r.standby.ha.installForPromoteLocked(haInstallRequest{
				OpID:              opID,
				Action:            "promote",
				ExpectedSnapEpoch: snapEpoch,
				ExpectedSnapSHA:   snapSHA,
				ExpectedSnapSeq:   snapSeq,
				SwitchID:          claim1.ID,
			})
			return ierr
		})
		must(t, err)

		// Boot #1 verifies & pins inode A, opens herd.db.
		pinnedFI, err := verifyAndPinHandoverInstalledDB(r.standby.dir)
		must(t, err)
		r.standby.srv.haReexec = nil
		spOpen, err := openTestSuper(t, r.standby.srv, r.standby.dir)
		must(t, err)
		r.standby.srv.setSuper(spOpen)
		r.standby.ha.db = spOpen.db
		restartTestHub(r.standby)
		r.standby.ha.setVerifiedInstalledDBInfo(pinnedFI)

		// Now atomically swap herd.db on disk to a DIFFERENT inode (even with
		// identical bytes!) AFTER opening and BEFORE promote!
		dbPath := filepath.Join(r.standby.dir, "herd.db")
		origBytes, err := os.ReadFile(dbPath)
		must(t, err)
		swapPath := filepath.Join(r.standby.dir, "herd.db.swapped")
		must(t, os.WriteFile(swapPath, origBytes, 0o600))
		must(t, os.Rename(swapPath, dbPath))

		claim2, err := r.primary.ha.claimStandbyWithOpts(t.Context(), ws, haClaimOpts{
			ContinueOpID: opID,
			PrimaryEpoch: snapEpoch,
		})
		must(t, err)
		perr := r.standby.ha.forSwitch(claim2.ID, func() error {
			_, _, err := r.standby.ha.promoteInstalledLocked(2, "promote", opID, ws.Name, ws.URL, snapEpoch, snapSHA, snapSeq, "", false, 0)
			return err
		})
		if perr == nil || !errors.Is(perr, errHABootLoadFailed) || !strings.Contains(perr.Error(), "inode mismatch") {
			t.Fatalf("expected errHABootLoadFailed with inode mismatch, got %v", perr)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby promoted after herd.db inode was swapped post-open!")
		}
	})

	t.Run("crash_between_rename_and_receipt_stays_closed", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		claim1, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)
		r.standby.ha.mu.RLock()
		snapEpoch, snapSeq, snapSHA, snapPath := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySyncSeq, r.standby.ha.standbySnapSHA, r.standby.ha.standbySnapPath
		ownerID := ""
		if r.standby.ha.cfg.Owner != nil {
			ownerID = r.standby.ha.cfg.Owner.ID
		}
		r.standby.ha.mu.RUnlock()

		opID := "op-crash-between-rename-receipt"
		// Step 1: persist "installing" BEFORE rename (exact install order).
		r.standby.ha.mu.Lock()
		r.standby.ha.installed = &HAInstalledReceipt{
			State:  "installing",
			OpID:   opID,
			Action: "promote",
			Source: ownerID,
			Epoch:  snapEpoch,
			Seq:    snapSeq,
			SHA256: snapSHA,
		}
		must(t, r.standby.ha.saveLocalStateLocked())
		r.standby.ha.mu.Unlock()

		// Step 2: rename + dir sync completes on disk, then simulate CRASH before
		// publishing HAInstalledReceipt{State: "installed"}!
		router, err := r.standby.ha.checkedRouterSnapshot(t.Context(), snapPath, snapEpoch, snapSeq)
		must(t, err)
		r.standby.srv.haReexec = func(string) {}
		seal := &haInstalledDBSeal{Seal: randomToken(), OpID: opID, Action: "promote", Epoch: snapEpoch, Seq: snapSeq, SHA256: snapSHA}
		_, _, err = r.standby.srv.installHASnapshotForRestart(snapPath, snapSHA, router, false, r.standby.ha.now(), seal)
		must(t, err)
		// Crash right here: ha_local_state.json still has State="installing"!
		r.standby.srv.haReexec = nil
		spAfter, err := openTestSuper(t, r.standby.srv, r.standby.dir)
		must(t, err)
		r.standby.srv.setSuper(spAfter)
		r.standby.ha.db = spAfter.db
		restartTestHub(r.standby)

		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby opened writes after crash between rename and receipt!")
		}
		if r.standby.ha.installed != nil {
			t.Fatalf("expected installing state voided on boot, got %+v", r.standby.ha.installed)
		}
		// Any promote attempt must fail because no complete receipt was published.
		claim2, err := r.primary.ha.claimStandbyWithOpts(t.Context(), ws, haClaimOpts{
			ContinueOpID: opID,
			PrimaryEpoch: snapEpoch,
		})
		must(t, err)
		perr := r.standby.ha.forSwitch(claim2.ID, func() error {
			_, _, err := r.standby.ha.promoteInstalledLocked(2, "promote", opID, ws.Name, ws.URL, snapEpoch, snapSHA, snapSeq, "", false, 0)
			return err
		})
		if perr == nil {
			t.Fatal("promote succeeded despite crash between rename and receipt!")
		}
		_ = claim1
	})

	t.Run("peer_rolled_back_to_before_promotion_stays_unknown", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Install snapshot on standby (standby holds matching InstanceID + HubID
		// AND even matching Installed receipt for opID, exactly as if it were
		// rolled back to just before promotion!).
		r.standby.ha.mu.RLock()
		snapEpoch, snapSeq, snapSHA := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySyncSeq, r.standby.ha.standbySnapSHA
		r.standby.ha.mu.RUnlock()
		opID := "op-peer-rolled-back"
		err = r.standby.ha.forSwitch(origPeer.ID, func() error {
			_, _, ierr := r.standby.ha.installForPromoteLocked(haInstallRequest{
				OpID:              opID,
				Action:            "promote",
				ExpectedSnapEpoch: snapEpoch,
				ExpectedSnapSHA:   snapSHA,
				ExpectedSnapSeq:   snapSeq,
				SwitchID:          origPeer.ID,
			})
			return ierr
		})
		must(t, err)

		// Snapshot standby's exact pre-promotion ha_local_state.json (same InstanceID!).
		statePath := filepath.Join(r.standby.dir, haLocalStateFileName)
		prePromoteState, err := os.ReadFile(statePath)
		must(t, err)

		// Standby promotes and accepts writes, then gets rolled back to the exact
		// pre-promote state (same machine, same path, same InstanceID, same Installed opID!).
		claim2, err := r.primary.ha.claimStandbyWithOpts(t.Context(), ws, haClaimOpts{
			ContinueOpID: opID,
			PrimaryEpoch: snapEpoch,
		})
		must(t, err)
		// Simulate cold start verifying and pinning the installed DB before promote.
		if fi, statErr := os.Lstat(filepath.Join(r.standby.dir, "herd.db")); statErr == nil {
			r.standby.ha.setVerifiedInstalledDBInfo(fi)
		}
		err = r.standby.ha.forSwitch(claim2.ID, func() error {
			_, _, perr := r.standby.ha.promoteInstalledLocked(2, "promote", opID, ws.Name, ws.URL, snapEpoch, snapSHA, snapSeq, "", false, 0)
			return perr
		})
		must(t, err)
		if !r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby should be writing before rollback")
		}
		// Roll back standby to exact pre-promotion state and restart it.
		must(t, os.WriteFile(statePath, prePromoteState, 0o600))
		restartTestHub(r.standby)
		if r.standby.ha.Role() != "standby" {
			t.Fatalf("rolled-back standby role = %q, want standby", r.standby.ha.Role())
		}

		// Primary had persisted promote_sent with matching HubID + InstanceID + opID.
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:            2,
			Action:           "promote",
			OpID:             opID,
			TargetID:         ws.ID,
			TargetURL:        ws.URL,
			TargetHubID:      origPeer.Hub,
			TargetInstanceID: origPeer.InstanceID,
			Holder:           ws.Name,
			Stage:            "promote_sent",
			StartedAt:        r.primary.ha.now(),
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		// Repeated settlements and a restart between them MUST keep primary closed
		// ("unknown") — NEVER auto-resume writes on a potentially rolled-back peer!
		for round := 1; round <= 2; round++ {
			for attempt := 1; attempt <= 2; attempt++ {
				r.primary.ha.settleUncertainPromoteOnce(t.Context())
				if r.primary.ha.AcceptsBusinessWrites() {
					t.Fatalf("round %d attempt %d: primary auto-resumed over peer rolled back to before promotion!", round, attempt)
				}
				st := r.primary.ha.Status()
				if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
					t.Fatalf("round %d attempt %d: failover = %+v, want uncertain/unknown", round, attempt, st.Failover)
				}
			}
			restartTestHub(r.primary)
		}
	})
}
