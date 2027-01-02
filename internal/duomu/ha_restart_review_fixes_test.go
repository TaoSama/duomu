package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestHARestartManualOutageContactInvalidatesTicketAndReceipt covers P0-C
// (t122465, t122476): every path that reaches the primary MUST advance
// contactGen, void the manual ticket and outage receipt, restart the
// observation/quiet period, and persist it.
func TestHARestartManualOutageContactInvalidatesTicketAndReceipt(t *testing.T) {
	postOutage := func(t *testing.T, standby *testHAHub, outageTok, path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, err := http.NewRequest(http.MethodPost, standby.ts.URL+path, bytes.NewReader(raw))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Duomu-Outage-Token", outageTok)
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Subtest 1 & 2: Two-phase outage-promote where primary is seen between step 1
	// and step 2 (via phase 2 probe returning 409 primary_still_alive), then either
	// drops network again OR really stops. Resending step 2 MUST fail, and requesting
	// a new ticket MUST require a fresh quiet wait and new confirmation.
	for _, primaryReallyStopped := range []bool{false, true} {
		name := "phase2_primary_seen_then_network_drops"
		if primaryReallyStopped {
			name = "phase2_primary_seen_then_primary_really_stopped"
		}
		t.Run(name, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			outageTok := r.primary.ha.OutagePromoteToken(r.standby.ha.PeerToken())

			// Controllable primary reachability proxy.
			var primaryBlocked atomic.Bool
			primaryBlocked.Store(true)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if primaryBlocked.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				resp, err := http.Get(r.primary.ts.URL + req.URL.RequestURI())
				if err != nil {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				defer resp.Body.Close()
				for k, vs := range resp.Header {
					for _, v := range vs {
						w.Header().Add(k, v)
					}
				}
				w.WriteHeader(resp.StatusCode)
				_, _ = w.Write([]byte(`{"ok":true,"ready":true,"role":"primary"}`))
			}))
			defer proxy.Close()

			// Phase 1: primary unreachable, quiet window elapsed -> install & restart.
			r.standby.ha.opts.PrimaryURL = proxy.URL
			baseShift := haClaimQuiet + 2*time.Second
			r.standby.ha.clock = func() time.Duration { return sinceBoot() + baseShift }
			reexecCh := make(chan string, 1)
			r.standby.srv.haReexec = func(reason string) { reexecCh <- reason }

			code, t1 := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("ticket 1 = %d %v", code, t1)
			}
			code, res1 := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
				"action":             "promote",
				"ticket":             t1["ticket"],
				"out_of_band_fenced": true,
			})
			if code != http.StatusOK || res1["restarting"] != true {
				t.Fatalf("phase 1 = %d %v, want 200 restarting=true", code, res1)
			}
			opID, _ := res1["op_id"].(string)
			<-reexecCh

			// Simulate cold start after phase 1 install.
			r.standby.srv.haReexec = nil
			pinnedFI, err := verifyAndPinHandoverInstalledDB(r.standby.dir)
			must(t, err)
			spNew, err := openTestSuper(t, r.standby.srv, r.standby.dir)
			must(t, err)
			r.standby.srv.setSuper(spNew)
			r.standby.ha.db = spNew.db
			restartTestHub(r.standby)
			r.standby.ha.setVerifiedInstalledDBInfo(pinnedFI)
			r.standby.ha.opts.PrimaryURL = proxy.URL
			r.standby.ha.clock = func() time.Duration { return sinceBoot() + baseShift + time.Second }
			r.standby.ha.mu.Lock()
			if r.standby.ha.installed != nil {
				nb := r.standby.ha.clock()
				r.standby.ha.installed.InstalledBootNS = int64(nb - time.Second)
				r.standby.ha.installed.ExpiresBootNS = int64(nb + haReceiptTTL)
			}
			r.standby.ha.mu.Unlock()

			// Obtain phase 2 ticket while primary is still unreachable.
			code, t2 := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("ticket 2 = %d %v", code, t2)
			}
			ticket2, _ := t2["ticket"].(string)

			// Primary becomes briefly reachable right as phase 2 is submitted!
			primaryBlocked.Store(false)
			code, aliveRes := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
				"action":             "promote",
				"ticket":             ticket2,
				"op_id":              opID,
				"out_of_band_fenced": true,
			})
			if code != http.StatusConflict || aliveRes["code"] != "primary_still_alive" {
				t.Fatalf("phase 2 while primary reachable = %d %v, want 409 primary_still_alive", code, aliveRes)
			}

			// Now network drops again (or primary really stops!).
			if primaryReallyStopped {
				proxy.Close()
			} else {
				primaryBlocked.Store(true)
			}

			// Resending the exact same phase 2 request MUST be rejected!
			code, resendRes := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
				"action":             "promote",
				"ticket":             ticket2,
				"op_id":              opID,
				"out_of_band_fenced": true,
			})
			if code != http.StatusConflict {
				t.Fatalf("resent phase 2 after primary was seen = %d %v, want 409", code, resendRes)
			}
			if r.standby.ha.AcceptsBusinessWrites() {
				t.Fatal("SPLIT-BRAIN: standby accepted writes on resent phase 2 after seeing primary!")
			}

			// Requesting a new ticket immediately MUST be rejected with primary_was_there (fresh quiet wait!).
			code, earlyTok := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
			if code != http.StatusConflict || earlyTok["code"] != "primary_was_there" {
				t.Fatalf("ticket right after primary seen = %d %v, want 409 primary_was_there", code, earlyTok)
			}

			// Even after waiting the fresh quiet period, the old opID receipt was durably voided!
			r.standby.ha.clock = func() time.Duration { return sinceBoot() + 2*baseShift + 5*time.Second }
			code, t3 := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("ticket 3 after fresh quiet wait = %d %v", code, t3)
			}
			code, oldOpRes := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
				"action":             "promote",
				"ticket":             t3["ticket"],
				"op_id":              opID,
				"out_of_band_fenced": true,
			})
			if code != http.StatusConflict {
				t.Fatalf("reusing old opID after primary was seen = %d %v, want 409", code, oldOpRes)
			}
			if r.standby.ha.AcceptsBusinessWrites() {
				t.Fatal("standby promoted using voided receipt after primary was seen!")
			}
		})
	}

	// Subtest 3: Single-step live path (haReexec == nil) — old dialog ticket confirmed late
	// after primary was seen via health check or 409 primary_still_alive.
	t.Run("single_step_old_dialog_ticket_invalidated_on_primary_contact", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)
		outageTok := r.primary.ha.OutagePromoteToken(r.standby.ha.PeerToken())

		var primaryBlocked atomic.Bool
		primaryBlocked.Store(true)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if primaryBlocked.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"ready":true,"role":"primary"}`))
		}))
		defer proxy.Close()

		r.standby.srv.haReexec = nil
		r.standby.ha.opts.PrimaryURL = proxy.URL
		baseShift := haClaimQuiet + 2*time.Second
		r.standby.ha.clock = func() time.Duration { return sinceBoot() + baseShift }

		// Browser opened dialog and got a ticket while primary was unreachable.
		code, tOld := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("old dialog ticket = %d %v", code, tOld)
		}
		oldTicket, _ := tOld["ticket"].(string)

		// Primary briefly recovers and standby health tick observes it.
		primaryBlocked.Store(false)
		r.standby.ha.standbyHealthTickOnce(t.Context(), proxy.URL)

		// Network drops again; user confirms the old dialog late!
		primaryBlocked.Store(true)
		code, res := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
			"action":             "promote",
			"ticket":             oldTicket,
			"out_of_band_fenced": true,
		})
		if code != http.StatusConflict || res["code"] != "stale_ticket" {
			t.Fatalf("late confirmation on old dialog = %d %v, want 409 stale_ticket", code, res)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby promoted on stale ticket after primary contact!")
		}
		// Quiet period must also have restarted.
		code, early := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
		if code != http.StatusConflict || early["code"] != "primary_was_there" {
			t.Fatalf("ticket immediately after health contact = %d %v, want 409 primary_was_there", code, early)
		}
	})

	// Subtest 4: Restart between step 1 and step 2 after primary was seen persists
	// the voided receipt, advanced contactGen, and restarted quiet wait!
	t.Run("restart_after_primary_seen_keeps_receipt_voided_and_quiet_wait", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)
		outageTok := r.primary.ha.OutagePromoteToken(r.standby.ha.PeerToken())

		r.standby.ha.opts.PrimaryURL = "http://127.0.0.1:1"
		baseShift := haClaimQuiet + 2*time.Second
		r.standby.ha.clock = func() time.Duration { return sinceBoot() + baseShift }
		reexecCh := make(chan string, 1)
		r.standby.srv.haReexec = func(reason string) { reexecCh <- reason }

		code, t1 := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("ticket 1 = %d %v", code, t1)
		}
		code, res1 := postOutage(t, r.standby, outageTok, "/api/ha/outage-promote", map[string]any{
			"action":             "promote",
			"ticket":             t1["ticket"],
			"out_of_band_fenced": true,
		})
		if code != http.StatusOK || res1["restarting"] != true {
			t.Fatalf("phase 1 = %d %v", code, res1)
		}
		select {
		case <-reexecCh:
		case <-time.After(5 * time.Second):
			t.Fatal("haReexec did not fire")
		}
		// Clear restarting & simulate primary contact before a subsequent restart.
		r.standby.ha.mu.Lock()
		r.standby.ha.restarting = false
		beforeGen := r.standby.ha.contactGen
		r.standby.ha.mu.Unlock()
		must(t, r.standby.ha.observePrimaryContact())

		// Restart standby from disk!
		r.standby.srv.haReexec = nil
		spNew, err := openTestSuper(t, r.standby.srv, r.standby.dir)
		must(t, err)
		r.standby.srv.setSuper(spNew)
		r.standby.ha.db = spNew.db
		restartTestHub(r.standby)
		r.standby.ha.opts.PrimaryURL = "http://127.0.0.1:1"

		r.standby.ha.mu.RLock()
		gotInst := r.standby.ha.installed
		gotGen := r.standby.ha.contactGen
		r.standby.ha.mu.RUnlock()
		if gotInst != nil {
			t.Fatalf("installed receipt survived restart after primary contact: %+v", gotInst)
		}
		if gotGen <= beforeGen {
			t.Fatalf("contactGen did not persist across restart: got=%d before=%d", gotGen, beforeGen)
		}
		code, early := postOutage(t, r.standby, outageTok, haTicketPath, map[string]any{})
		if code != http.StatusConflict || early["code"] != "primary_was_there" {
			t.Fatalf("ticket after restart post-contact = %d %v, want 409 primary_was_there", code, early)
		}
	})

	// Subtest 5: Concurrent contact advancing contactGen rejects in-flight promote.
	t.Run("inflight_promote_rejected_on_concurrent_contact", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)
		r.standby.ha.mu.Lock()
		startGen := r.standby.ha.contactGen
		r.standby.ha.mu.Unlock()
		r.standby.srv.haReexec = nil
		r.standby.ha.syncCommitMu.Lock()
		resp, _, err := r.standby.ha.installUnaskedTakeoverLocked("outage-promote", "op-inflight", haReceiptTTL, startGen)
		r.standby.ha.syncCommitMu.Unlock()
		must(t, err)
		// Primary contact happens concurrently right before promote commits.
		must(t, r.standby.ha.observePrimaryContact())
		r.standby.ha.syncCommitMu.Lock()
		_, _, perr := r.standby.ha.promoteInstalledLocked(2, "outage-promote", resp.OpID, "s", r.standby.ts.URL, 0, resp.InstalledSHA, resp.InstalledSeq, "", true, startGen)
		r.standby.ha.syncCommitMu.Unlock()
		if !errors.Is(perr, errHAStaleTicket) {
			t.Fatalf("in-flight promote after concurrent contact = %v, want errHAStaleTicket", perr)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby promoted despite concurrent primary contact!")
		}
	})
}

// TestHARestartAutoPromoteArbitrationFailureStopsRetryingSameCopy covers P1-D:
// if lease arbitration fails during auto-promote, the standby MUST void the
// receipt, persist autoFailedSnapSHA + autoWaitReason, and NEVER retry the same
// snapshot copy when the arbiter later recovers (until a newer sync arrives).
func TestHARestartAutoPromoteArbitrationFailureStopsRetryingSameCopy(t *testing.T) {
	var arbiterDown atomic.Bool
	arbiterDown.Store(true)
	arbiterHandler := NewHALeaseArbiterHandler(t.TempDir(), nil, "")
	arbiter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if arbiterDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		arbiterHandler.ServeHTTP(w, r)
	}))
	defer arbiter.Close()

	r := newKeysRig(t)
	r.sync(t)

	// Configure standby with arbiter + auto-promote policy.
	r.standby.ha.opts.LeaseURL = arbiter.URL
	r.standby.ha.opts.PrimaryURL = "http://127.0.0.1:1"
	must(t, r.standby.ha.ApplyStandbyPolicy(1, true, 5))

	now := time.Now()
	r.standby.ha.nowFn = func() time.Time { return now }
	r.standby.srv.haReexec = nil // in-process two-phase install + promote

	// First tick starts primaryDownSince; advance past grace_min.
	r.standby.ha.standbyHealthTickOnce(t.Context(), "http://127.0.0.1:1")
	now = now.Add(6 * time.Minute)

	// Tick 2: arbiter is DOWN -> promote fails, MUST record failed SHA and stop!
	r.standby.ha.standbyHealthTickOnce(t.Context(), "http://127.0.0.1:1")
	if r.standby.ha.AcceptsBusinessWrites() {
		t.Fatal("standby promoted while arbiter was unavailable!")
	}
	st := r.standby.ha.Status()
	if st.AutoWaitReason == "" || st.Sys != "switching" {
		t.Fatalf("expected auto_wait_reason & sys=switching after failed auto-promote, got %+v", st)
	}

	// Arbiter recovers on the next tick, STILL the same snapshot -> MUST NOT promote!
	arbiterDown.Store(false)
	now = now.Add(6 * time.Minute)
	r.standby.ha.standbyHealthTickOnce(t.Context(), "http://127.0.0.1:1")
	if r.standby.ha.AcceptsBusinessWrites() || r.standby.ha.Role() == "primary" {
		t.Fatal("standby retried auto-promote on the SAME failed snapshot copy after arbiter recovered!")
	}
	// Public probe and peer health MUST report ready=false while waiting.
	resp, err := http.Get(r.standby.ts.URL + "/api/ha/probe")
	must(t, err)
	var probe map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&probe)
	_ = resp.Body.Close()
	if probe["ready"] != false {
		t.Fatalf("/api/ha/probe ready = %v, want false while auto_wait_reason is set", probe["ready"])
	}
}

// TestHARestartMidInstallCloseFailureNeverReusesClosedDB covers P1-E:
// if preserving the pre-swap DB fails AFTER closing the live SQLite connection,
// the Hub MUST keep State="installing", mark bootLoadErr + uncertain (NOT idle),
// and refuse any subsequent install attempt cleanly without running checkpoint
// on a closed database handle.
func TestHARestartMidInstallCloseFailureNeverReusesClosedDB(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)

	r.primary.ha.mu.RLock()
	ws := *r.primary.ha.activeWarmLocked()
	r.primary.ha.mu.RUnlock()
	claim1, err := r.primary.ha.claimStandby(t.Context(), ws)
	must(t, err)

	r.standby.ha.mu.RLock()
	snapEpoch, snapSeq, snapSHA := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySyncSeq, r.standby.ha.standbySnapSHA
	r.standby.ha.mu.RUnlock()

	// Make ha-prev-db read-only (0500) so pre-close checks pass and os.Link inside
	// preservePreSwapDBStaged fails AFTER commitSwapDB closes the live SQLite connection!
	prevPath := filepath.Join(r.standby.dir, haPrevDBDir)
	must(t, os.MkdirAll(prevPath, 0o700))
	must(t, os.Chmod(prevPath, 0o500))
	t.Cleanup(func() { _ = os.Chmod(prevPath, 0o700) })

	r.standby.srv.haReexec = nil // test explicit aborted state without exec
	err = r.standby.ha.forSwitch(claim1.ID, func() error {
		_, _, ierr := r.standby.ha.installForPromoteLocked(haInstallRequest{
			OpID:              "op-closed-db-1",
			Action:            "promote",
			ExpectedSnapEpoch: snapEpoch,
			ExpectedSnapSHA:   snapSHA,
			ExpectedSnapSeq:   snapSeq,
			SwitchID:          claim1.ID,
		})
		return ierr
	})
	if err == nil || !errors.Is(err, errHADBSwapClosed) {
		t.Fatalf("install with read-only ha-prev-db = %v, want errHADBSwapClosed", err)
	}

	// Verify state is NOT idle, Installed.State=="installing" is preserved, and boot_load_error is set!
	st := r.standby.ha.Status()
	if st.BootLoadError == "" || st.Failover.State != "uncertain" || st.Sys != "switching" {
		t.Fatalf("after closed-DB failure expected boot_load_error + uncertain + switching, got %+v", st)
	}
	r.standby.ha.mu.RLock()
	inst := r.standby.ha.installed
	r.standby.ha.mu.RUnlock()
	if inst == nil || inst.State != "installing" {
		t.Fatalf("expected Installed.State=\"installing\" preserved, got %+v", inst)
	}

	// Restore ha-prev-db permissions and retry install: MUST return errHABootLoadFailed (NOT sql: database is closed!).
	must(t, os.Chmod(prevPath, 0o700))
	err2 := r.standby.ha.forSwitch(claim1.ID, func() error {
		_, _, ierr := r.standby.ha.installForPromoteLocked(haInstallRequest{
			OpID:              "op-closed-db-2",
			Action:            "promote",
			ExpectedSnapEpoch: snapEpoch,
			ExpectedSnapSHA:   snapSHA,
			ExpectedSnapSeq:   snapSeq,
			SwitchID:          claim1.ID,
		})
		return ierr
	})
	if err2 == nil || !errors.Is(err2, errHABootLoadFailed) || strings.Contains(err2.Error(), "database is closed") {
		t.Fatalf("retry after closed-DB abort = %v, want errHABootLoadFailed (not sql: database is closed)", err2)
	}
}

// TestHARestartLostOrNullLocalStateStaysUnknown covers P1-F:
// deleting ha_local_state.json before exec (on failback OR promote) or writing
// null/{}/empty into it MUST NEVER inherit the peer's role from herd.db, MUST
// stay role="unknown", config_lost=true, ready=false, sys="switching", boot_wait="config".
func TestHARestartLostOrNullLocalStateStaysUnknown(t *testing.T) {
	t.Run("failback_missing_local_state_never_inherits_standby_idle", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		// Put a sealed failback DB (containing standby's PersistedRole="standby" in kv)
		// onto primary's directory, then DELETE ha_local_state.json!
		seal := haInstalledDBSeal{
			Seal:   randomToken(),
			OpID:   "op-lost-local-failback",
			Action: "failback",
			Epoch:  2,
			Seq:    1,
			SHA256: "abc",
		}
		// Write standby's ha_config_v1 (PersistedRole="standby") + install seal into primary's herd.db.
		standbyCfgRaw, err := json.Marshal(HAConfig{
			PersistedRole: "standby",
			Lease:         HALease{Epoch: 2, Holder: "standby", HolderID: "ws-1"},
		})
		must(t, err)
		_, err = r.primary.ha.db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, haConfigKVKey, string(standbyCfgRaw))
		must(t, err)
		sealRaw, err := json.Marshal(seal)
		must(t, err)
		_, err = r.primary.ha.db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, haInstalledSealKVKey, string(sealRaw))
		must(t, err)

		must(t, os.Remove(filepath.Join(r.primary.dir, haLocalStateFileName)))
		restartTestHub(r.primary)

		if r.primary.ha.Role() != "unknown" {
			t.Fatalf("primary with deleted ha_local_state.json role = %q, want unknown (must NOT inherit standby!)", r.primary.ha.Role())
		}
		if r.primary.ha.AcceptsBusinessWrites() {
			t.Fatal("primary accepted writes with missing ha_local_state.json!")
		}
		st := r.primary.ha.Status()
		if !st.ConfigLost || st.Sys != "switching" || st.BootWait == nil || st.BootWait.Reason != "config" {
			t.Fatalf("expected ConfigLost + sys=switching + boot_wait=config, got %+v", st)
		}
	})

	t.Run("promote_missing_local_state_never_inherits_fenced", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		// Standby DB has primary's PersistedRole="fenced" + install seal, and local state is deleted.
		fencedCfgRaw, err := json.Marshal(HAConfig{
			PersistedRole: "fenced",
			Lease:         HALease{Epoch: 2, Holder: "standby", HolderID: "ws-1", Fenced: true},
		})
		must(t, err)
		_, err = r.standby.ha.db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, haConfigKVKey, string(fencedCfgRaw))
		must(t, err)
		sealRaw, err := json.Marshal(haInstalledDBSeal{Seal: randomToken(), OpID: "op-lost-promote", Action: "promote", Epoch: 2, Seq: 1, SHA256: "abc"})
		must(t, err)
		_, err = r.standby.ha.db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, haInstalledSealKVKey, string(sealRaw))
		must(t, err)

		must(t, os.Remove(filepath.Join(r.standby.dir, haLocalStateFileName)))
		restartTestHub(r.standby)

		if r.standby.ha.Role() != "unknown" {
			t.Fatalf("standby with deleted ha_local_state.json role = %q, want unknown (must NOT inherit fenced!)", r.standby.ha.Role())
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("standby accepted writes with missing ha_local_state.json!")
		}
		st := r.standby.ha.Status()
		if !st.ConfigLost || st.Sys != "switching" {
			t.Fatalf("expected ConfigLost + sys=switching, got %+v", st)
		}
	})

	t.Run("null_empty_or_roleless_json_stays_unknown", func(t *testing.T) {
		for _, payload := range []string{"null", "{}", "   ", `{"version":2}`} {
			r := newKeysRig(t)
			r.sync(t)
			must(t, os.WriteFile(filepath.Join(r.primary.dir, haLocalStateFileName), []byte(payload), 0o600))
			restartTestHub(r.primary)
			if r.primary.ha.Role() != "unknown" || r.primary.ha.AcceptsBusinessWrites() {
				t.Fatalf("payload %q: role=%q writable=%v, want unknown & unwritable", payload, r.primary.ha.Role(), r.primary.ha.AcceptsBusinessWrites())
			}
			st := r.primary.ha.Status()
			if !st.ConfigLost || st.Sys != "switching" || st.BootWait == nil || st.BootWait.Reason != "config" {
				t.Fatalf("payload %q: expected ConfigLost + switching + boot_wait=config, got %+v", payload, st)
			}
		}
	})
}

// TestHARestartReceiptExactDeadlineAndPreSwapLinkCleanup covers P0-B deadline
// equality, P0-A failback undo verification, and P2-2 same-inode prev-db cleanup.
func TestHARestartReceiptExactDeadlineAndPreSwapLinkCleanup(t *testing.T) {
	t.Run("exact_deadline_equality_is_expired", func(t *testing.T) {
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		must(t, err)
		defer db.Close()
		m := newHAManager(nil, db, dir, HAOptions{Standby: true})
		nowWall := time.Unix(1700000000, 0)
		nowBoot := 100 * time.Second
		m.nowFn = func() time.Time { return nowWall }
		m.clock = func() time.Duration { return nowBoot }

		r := &HAInstalledReceipt{
			State:           "installed",
			InstalledAt:     nowWall.Add(-10 * time.Second),
			ExpiresAt:       nowWall, // EXACT equality -> MUST be expired!
			InstalledBootNS: int64(nowBoot - 10*time.Second),
			ExpiresBootNS:   int64(nowBoot + time.Second),
		}
		if !m.receiptExpiredLocked(r) {
			t.Fatal("receipt with nowWall == ExpiresAt was NOT treated as expired")
		}
		r.ExpiresAt = nowWall.Add(time.Second)
		r.ExpiresBootNS = int64(nowBoot) // EXACT monotonic equality -> MUST be expired!
		if !m.receiptExpiredLocked(r) {
			t.Fatal("receipt with nowBoot == ExpiresBootNS was NOT treated as expired")
		}
	})

	t.Run("clean_preswap_removes_pending_and_same_inode_leftovers", func(t *testing.T) {
		dir := t.TempDir()
		liveDB := filepath.Join(dir, "herd.db")
		must(t, os.WriteFile(liveDB, []byte("live-db-bytes"), 0o600))
		prevDir := filepath.Join(dir, haPrevDBDir)
		must(t, os.MkdirAll(prevDir, 0o700))

		// 1. Unpublished .pending link (crash before finalize)
		pendingPath := filepath.Join(prevDir, "herd-20270103T000000.000000000Z.db.pending")
		must(t, os.Link(liveDB, pendingPath))
		// 2. Legacy same-inode published link (crash before rename)
		sameInodePath := filepath.Join(prevDir, "herd-20270103T000001.000000000Z.db")
		must(t, os.Link(liveDB, sameInodePath))
		// 3. Genuine distinct-inode backup (MUST be preserved!)
		goodBackupPath := filepath.Join(prevDir, "herd-20270103T000002.000000000Z.db")
		must(t, os.WriteFile(goodBackupPath, []byte("distinct-old-db"), 0o600))

		cleanPreSwapDBDir(dir)

		if _, err := os.Lstat(pendingPath); !os.IsNotExist(err) {
			t.Fatalf("pending file was not cleaned: %v", err)
		}
		if _, err := os.Lstat(sameInodePath); !os.IsNotExist(err) {
			t.Fatalf("same-inode backup was not cleaned: %v", err)
		}
		if _, err := os.Lstat(goodBackupPath); err != nil {
			t.Fatalf("distinct-inode backup was wrongly removed: %v", err)
		}
	})

	t.Run("undo_failback_rejects_mismatched_epoch_or_op", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)
		r.primary.ha.mu.RLock()
		ws := *r.primary.ha.activeWarmLocked()
		r.primary.ha.mu.RUnlock()
		origPeer, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Put primary into fenced failback_installed expecting epoch=5 & op="op-fb-want",
		// while standby is at epoch=1 with latest=false and no matching op!
		r.primary.ha.mu.Lock()
		r.primary.ha.role = "fenced"
		r.primary.ha.cfg.PersistedRole = "fenced"
		r.primary.ha.cfg.Lease.Fenced = true
		r.primary.ha.cfg.Pending = &HATransition{
			Epoch:            5,
			Action:           "failback",
			OpID:             "op-fb-want",
			TargetID:         ws.ID,
			TargetURL:        ws.URL,
			TargetHubID:      origPeer.Hub,
			TargetInstanceID: origPeer.InstanceID,
			Holder:           r.primary.ha.primaryName(),
			Stage:            "failback_installed",
			StartedAt:        r.primary.ha.now(),
		}
		must(t, r.primary.ha.saveLocalStateLocked())
		r.primary.ha.mu.Unlock()

		uerr := r.primary.ha.undoFailback(t.Context(), ws, errors.New("test local err"))
		if !errors.Is(uerr, errHAUncertainState) {
			t.Fatalf("undoFailback with mismatched epoch/op = %v, want errHAUncertainState", uerr)
		}
		if r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("undoFailback promoted standby despite mismatched epoch/latest/op!")
		}
		st := r.primary.ha.Status()
		if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
			t.Fatalf("expected uncertain/unknown after rejected undo, got %+v", st.Failover)
		}
	})
}
