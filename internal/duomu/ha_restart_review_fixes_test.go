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

	// Verify state is NOT idle, incomplete receipt is cleared, and boot_load_error is set!
	st := r.standby.ha.Status()
	if st.BootLoadError == "" || st.Failover.State != "uncertain" || st.Sys != "switching" {
		t.Fatalf("after closed-DB failure expected boot_load_error + uncertain + switching, got %+v", st)
	}
	r.standby.ha.mu.RLock()
	inst := r.standby.ha.installed
	r.standby.ha.mu.RUnlock()
	if inst != nil {
		t.Fatalf("expected incomplete Installed receipt cleared after closed-DB abort, got %+v", inst)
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

// TestHARestartPromoteSentBlocksEveryWriteCaller runs EVERY write-reopening
// caller on both primary and standby against a "promote_sent" / "promote_uncertain"
// state where the verified standby answers lower-epoch standby (as after a
// directory rollback). Every caller goes through the shared nextOfSwitch
// decision (or standby receipt/isolation gate) and MUST refuse to open writes.
func TestHARestartPromoteSentBlocksEveryWriteCaller(t *testing.T) {
	for _, stage := range []string{"promote_sent", "promote_uncertain"} {
		t.Run(stage, func(t *testing.T) {
			setup := func(t *testing.T) (*keysRig, WarmStandby, haSwitchState, string) {
				t.Helper()
				r := newKeysRig(t)
				r.sync(t)
				r.primary.ha.mu.RLock()
				ws := *r.primary.ha.activeWarmLocked()
				r.primary.ha.mu.RUnlock()
				peer, err := r.primary.ha.claimStandby(t.Context(), ws)
				must(t, err)
				opID := "op-unproven-" + stage
				r.primary.ha.mu.Lock()
				r.primary.ha.role = "fenced"
				r.primary.ha.cfg.PersistedRole = "fenced"
				r.primary.ha.cfg.Lease.Fenced = true
				r.primary.ha.cfg.Pending = &HATransition{
					Epoch:            2,
					Action:           "drill",
					OpID:             opID,
					TargetID:         ws.ID,
					TargetURL:        ws.URL,
					TargetHubID:      peer.Hub,
					TargetInstanceID: peer.InstanceID,
					Holder:           ws.Name,
					Stage:            stage,
					StartedAt:        r.primary.ha.now(),
				}
				r.primary.ha.failover = HAFailoverState{
					State:     "uncertain",
					Action:    "drill",
					OpID:      opID,
					TargetID:  ws.ID,
					Step:      3,
					UpdatedAt: r.primary.ha.now(),
				}
				must(t, r.primary.ha.saveLocalStateLocked())
				r.primary.ha.mu.Unlock()
				return r, ws, peer, opID
			}

			callers := []struct {
				name string
				run  func(t *testing.T, r *keysRig, ws WarmStandby, peer haSwitchState, opID string)
			}{
				{
					name: "switch_back_failback",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						code, body := r.tryFailover(t, "failback")
						if code != http.StatusConflict {
							t.Fatalf("failback on %s = %d %s, want 409", stage, code, body)
						}
					},
				},
				{
					name: "switch_drill_again",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						code, body := r.tryFailover(t, "drill")
						if code != http.StatusConflict {
							t.Fatalf("drill on %s = %d %s, want 409", stage, code, body)
						}
					},
				},
				{
					name: "switch_promote_again",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						code, body := r.tryFailover(t, "promote")
						if code != http.StatusConflict {
							t.Fatalf("promote on %s = %d %s, want 409", stage, code, body)
						}
					},
				},
				{
					name: "one_click_drill_back",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						r.primary.ha.mu.Lock()
						r.primary.ha.drill = &HADrill{Stage: haDrillBack, StartedAt: r.primary.ha.now()}
						must(t, r.primary.ha.saveLocalStateLocked())
						r.primary.ha.mu.Unlock()
						d := r.primary.ha.drillBack(t.Context())
						if d.Stage != haDrillStopped || d.Reason != haDrillUnclear {
							t.Fatalf("drillBack on %s = %+v, want stopped/unclear immediately", stage, d)
						}
					},
				},
				{
					name: "reconcile_startup_and_timer",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						r.primary.ha.settleUncertainPromoteOnce(t.Context())
						st := r.primary.ha.Status()
						if st.Failover.State != "uncertain" || st.Failover.StandbyRole != "unknown" {
							t.Fatalf("settleUncertainPromoteOnce = %+v, want uncertain/unknown", st.Failover)
						}
					},
				},
				{
					name: "undo_failback",
					run: func(t *testing.T, r *keysRig, ws WarmStandby, _ haSwitchState, _ string) {
						err := r.primary.ha.undoFailback(t.Context(), ws, errors.New("forced"))
						if !errors.Is(err, errHAUncertainState) {
							t.Fatalf("undoFailback on %s = %v, want errHAUncertainState", stage, err)
						}
					},
				},
				{
					name: "boot_arbitration_startAfterClaim",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						// Even if role were forced primary with needsBootArbitration,
						// startAfterClaim MUST refuse because pending is promote_sent/uncertain.
						r.primary.ha.mu.Lock()
						r.primary.ha.role = "primary"
						r.primary.ha.cfg.Lease.Fenced = false
						r.primary.ha.needsBootArbitration = true
						r.primary.ha.mu.Unlock()
						if err := r.primary.ha.startAfterClaim(t.Context()); !errors.Is(err, errHAStateUnknown) {
							t.Fatalf("startAfterClaim on %s = %v, want errHAStateUnknown", stage, err)
						}
					},
				},
				{
					name: "lease_arbitration_loop",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
							t.Fatalf("ArbitrateLeaseOnce returned unexpected err: %v", err)
						}
					},
				},
				{
					name: "commit_writing_defense_in_depth",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, _ haSwitchState, _ string) {
						_, err := r.primary.ha.startWriting(t.Context(), 2, haLeaseRollback, 0, func() error { return nil }, func(uint64) {})
						if !errors.Is(err, errHAStateUnknown) {
							t.Fatalf("startWriting on %s = %v, want errHAStateUnknown", stage, err)
						}
					},
				},
				{
					name: "standby_undo_demotion",
					run: func(t *testing.T, r *keysRig, _ WarmStandby, peer haSwitchState, _ string) {
						_, err := r.standby.ha.undoDemotionLocked(t.Context(), haSwitchState{ID: peer.ID, Epoch: 1})
						if err == nil {
							t.Fatal("standby undoDemotionLocked unexpectedly succeeded on non-failback standby")
						}
					},
				},
			}

			for _, tc := range callers {
				t.Run(tc.name, func(t *testing.T) {
					r, ws, peer, opID := setup(t)
					tc.run(t, r, ws, peer, opID)
					if r.primary.ha.AcceptsBusinessWrites() {
						t.Fatalf("caller %s reopened primary writes on %s!", tc.name, stage)
					}
					if r.standby.ha.AcceptsBusinessWrites() {
						t.Fatalf("caller %s opened standby writes on %s!", tc.name, stage)
					}
				})
			}
		})
	}
}

// TestHARestartLateReceiptSaveFailureAbortsClosedDB covers P1-E:
// if saving the installed receipt (or checking concurrent primary contact) fails
// AFTER installHASnapshotForRestart closed the live SQLite handles, the hub MUST
// NOT return 400/idle on a closed DB handle; it must wrap errHADBSwapClosed,
// set bootLoadErr + uncertain, arm passive haReexec("ha_install_abort"), and
// reject retries cleanly with errHABootLoadFailed (409).
func TestHARestartLateReceiptSaveFailureAbortsClosedDB(t *testing.T) {
	t.Run("planned_install_receipt_save_failure_triggers_passive_reexec", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)

		reexecCh := make(chan string, 1)
		r.standby.srv.haReexec = func(reason string) {
			select {
			case reexecCh <- reason:
			default:
			}
		}
		r.standby.ha.mu.RLock()
		snapEpoch, snapSHA, snapSeq := r.standby.ha.standbySnapEpoch, r.standby.ha.standbySnapSHA, r.standby.ha.standbySyncSeq
		ws := *r.primary.ha.activeWarmLocked()
		r.standby.ha.mu.RUnlock()

		claim1, err := r.primary.ha.claimStandby(t.Context(), ws)
		must(t, err)

		// Reproduce lateclose.log: AFTER installHASnapshotForRestart swaps herd.db
		// and closes live SQLite handles, make ha_local_state.json temporarily
		// unwritable (directory at target path) so saving the receipt fails!
		statePath := r.standby.ha.localStatePath()
		aside := filepath.Join(t.TempDir(), "state.bak")
		r.standby.ha.testAfterInstallSwap = func() {
			must(t, os.Rename(statePath, aside))
			must(t, os.Mkdir(statePath, 0o700))
		}
		defer func() { r.standby.ha.testAfterInstallSwap = nil }()

		// Call real PUT /api/ha/install HTTP handler!
		reqBody, _ := json.Marshal(haInstallRequest{
			OpID:              "op-late-close",
			Action:            "promote",
			ExpectedSnapEpoch: snapEpoch,
			ExpectedSnapSHA:   snapSHA,
			ExpectedSnapSeq:   snapSeq,
			SwitchID:          claim1.ID,
		})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, r.standby.ts.URL+haInstallPath, bytes.NewReader(reqBody))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(haPeerTokenHeader, "peer")
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("PUT /api/ha/install on post-swap receipt save failure = %d, want 409", resp.StatusCode)
		}
		select {
		case reason := <-reexecCh:
			if reason != "ha_install_abort" {
				t.Fatalf("haReexec reason = %q, want ha_install_abort", reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("REPRODUCED P1-E: haReexec(ha_install_abort) was NOT triggered after post-swap receipt save failure!")
		}
		st := r.standby.ha.Status()
		if st.BootLoadError == "" || st.Failover.State != "uncertain" || st.Sys != "switching" {
			t.Fatalf("expected boot_load_error + uncertain + switching, got %+v", st)
		}
		// Restore state file and simulate passive exec restart (fresh openDB +
		// fresh haManager on the same dataDir, just like main.go after syscall.Exec):
		// reads and next switch must succeed!
		r.standby.ha.testAfterInstallSwap = nil
		must(t, os.Remove(statePath))
		must(t, os.Rename(aside, statePath))
		r.standby.srv.haReexec = nil
		freshDB, err := openDB(filepath.Join(r.standby.dir, "herd.db"))
		must(t, err)
		t.Cleanup(func() { _ = freshDB.Close() })
		r.standby.ha.db = freshDB
		if r.standby.srv.sup != nil {
			r.standby.srv.sup.db = freshDB
		}
		restartTestHub(r.standby)
		if r.standby.ha.Role() != "standby" || r.standby.ha.AcceptsBusinessWrites() {
			t.Fatalf("restarted standby should be passive standby, got role=%s writable=%v", r.standby.ha.Role(), r.standby.ha.AcceptsBusinessWrites())
		}
		if _, err := r.standby.ha.db.Exec("SELECT 1"); err != nil {
			t.Fatalf("DB read after passive restart failed: %v", err)
		}
		r.sync(t)
		r.failover(t, "drill")
		if !r.standby.ha.AcceptsBusinessWrites() {
			t.Fatal("subsequent switch after passive restart did not succeed")
		}
	})

	t.Run("unasked_install_concurrent_contact_after_close_wraps_closed_and_arms_reexec", func(t *testing.T) {
		r := newKeysRig(t)
		r.sync(t)
		r.standby.srv.haReexec = func(string) {}
		r.standby.ha.mu.RLock()
		contactGen := r.standby.ha.contactGen
		r.standby.ha.mu.RUnlock()

		// Simulate primary becoming reachable CONCURRENTLY during/after DB swap
		// (after installHASnapshotForRestart closed the live SQLite handles!).
		r.standby.ha.testAfterInstallSwap = func() {
			r.standby.ha.mu.Lock()
			r.standby.ha.contactGen++
			r.standby.ha.mu.Unlock()
		}
		defer func() { r.standby.ha.testAfterInstallSwap = nil }()

		r.standby.ha.syncCommitMu.Lock()
		_, _, err := r.standby.ha.installUnaskedTakeoverLocked("outage-promote", "op-contact-late", time.Minute, contactGen)
		r.standby.ha.syncCommitMu.Unlock()
		if !errors.Is(err, errHAStaleTicket) || !errors.Is(err, errHADBSwapClosed) {
			t.Fatalf("concurrent contact after DB close = %v, want both errHAStaleTicket and errHADBSwapClosed", err)
		}
		st := r.standby.ha.Status()
		if st.BootLoadError == "" || st.Failover.State != "uncertain" || !r.standby.ha.restarting {
			t.Fatalf("expected bootLoadErr + uncertain + restarting after post-close contact abort, got st=%+v restarting=%v", st, r.standby.ha.restarting)
		}
	})
}

// TestHARestartPreSwapPendingPublishedAfterPostRenameCrash covers the new P1:
// if the Hub crashes between os.Rename(new, herd.db) and publishing
// ha-prev-db/herd-*.db.pending, the next startup MUST publish (not delete!) the
// distinct-inode .pending file so the sole copy of the old DB is preserved.
// Conversely, a .pending file sharing the exact inode of live herd.db (crash
// before os.Rename) IS removed, and when live herd.db is missing nothing is deleted.
func TestHARestartPreSwapPendingPublishedAfterPostRenameCrash(t *testing.T) {
	t.Run("distinct_inode_pending_is_published_not_deleted", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "herd.db")
		must(t, os.WriteFile(livePath, []byte("new-swapped-db"), 0o600))
		prevDir := filepath.Join(dir, haPrevDBDir)
		must(t, os.MkdirAll(prevDir, 0o700))

		// Old DB staged as .pending with a DISTINCT inode (post-rename crash!).
		pendingName := "herd-20270102T180000.000000000Z.db.pending"
		pendingPath := filepath.Join(prevDir, pendingName)
		must(t, os.WriteFile(pendingPath, []byte("sole-old-db-copy"), 0o600))

		cleanPreSwapDBDir(dir)

		if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
			t.Fatalf("expected .pending to be renamed/published, still exists: %v", err)
		}
		pubs, err := filepath.Glob(filepath.Join(prevDir, "herd-*.db"))
		must(t, err)
		if len(pubs) != 1 {
			t.Fatalf("published pre-swap DB missing (WAS DELETED!): got %v", pubs)
		}
		got, err := os.ReadFile(pubs[0])
		if err != nil {
			t.Fatalf("read published pre-swap DB: %v", err)
		}
		if string(got) != "sole-old-db-copy" {
			t.Fatalf("published pre-swap DB content = %q, want %q", got, "sole-old-db-copy")
		}
	})

	t.Run("clock_skew_future_backups_never_prune_just_published_copy", func(t *testing.T) {
		for _, mode := range []string{"legacy_future_names", "sequenced_future_names"} {
			t.Run(mode, func(t *testing.T) {
				dir := t.TempDir()
				livePath := filepath.Join(dir, "herd.db")
				must(t, os.WriteFile(livePath, []byte("new-swapped-db-v4"), 0o600))
				prevDir := filepath.Join(dir, haPrevDBDir)
				must(t, os.MkdirAll(prevDir, 0o700))

				// Seed 3 existing backups with far-future timestamps (simulating wall clock set back).
				if mode == "legacy_future_names" {
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-20990101T000000.000000000Z.db"), []byte("old-1"), 0o600))
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-20990102T000000.000000000Z.db"), []byte("old-2"), 0o600))
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-20990103T000000.000000000Z.db"), []byte("old-3"), 0o600))
				} else {
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-s000001-20990101T000000.000000000Z.db"), []byte("old-1"), 0o600))
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-s000002-20990102T000000.000000000Z.db"), []byte("old-2"), 0o600))
					must(t, os.WriteFile(filepath.Join(prevDir, "herd-s000003-20990103T000000.000000000Z.db"), []byte("old-3"), 0o600))
				}

				// 4th swap created a .pending with an earlier wall-clock timestamp and crashed after os.Rename.
				pendingPath := filepath.Join(prevDir, "herd-20260101T000000.000000000Z.db.pending")
				must(t, os.WriteFile(pendingPath, []byte("just-published-pre-swap-db-v4"), 0o600))

				cleanPreSwapDBDir(dir)

				pubs, err := filepath.Glob(filepath.Join(prevDir, "herd-*.db"))
				must(t, err)
				if len(pubs) != haPrevDBKeep {
					t.Fatalf("kept count = %d (%v), want %d", len(pubs), pubs, haPrevDBKeep)
				}
				found := false
				for _, p := range pubs {
					b, err := os.ReadFile(p)
					must(t, err)
					if string(b) == "just-published-pre-swap-db-v4" {
						found = true
					}
				}
				if !found {
					t.Fatalf("REPRODUCED P1 (clock skew): just-published pre-swap backup was immediately pruned! remaining=%v", pubs)
				}

				// A subsequent direct prune with wall clock still behind 2099 MUST keep the newly published copy too.
				must(t, os.WriteFile(filepath.Join(prevDir, "herd-20260102T000000.000000000Z.db"), []byte("just-published-direct-v5"), 0o600))
				prunePreSwapDBs(prevDir, haPrevDBKeep, "herd-20260102T000000.000000000Z.db")
				if _, err := os.Stat(filepath.Join(prevDir, "herd-20260102T000000.000000000Z.db")); err != nil {
					t.Fatalf("protected just-published backup was pruned: %v", err)
				}
			})
		}
	})

	t.Run("same_inode_pending_before_rename_is_removed", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "herd.db")
		must(t, os.WriteFile(livePath, []byte("active-unswapped-db"), 0o600))
		prevDir := filepath.Join(dir, haPrevDBDir)
		must(t, os.MkdirAll(prevDir, 0o700))

		pendingPath := filepath.Join(prevDir, "herd-20270102T180001.000000000Z.db.pending")
		must(t, os.Link(livePath, pendingPath))

		cleanPreSwapDBDir(dir)

		if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
			t.Fatalf("same-inode pre-rename .pending was not cleaned: %v", err)
		}
		entries, err := os.ReadDir(prevDir)
		must(t, err)
		if len(entries) != 0 {
			t.Fatalf("expected empty prevDir after cleaning same-inode .pending, got %v", entries)
		}
	})

	t.Run("missing_live_db_preserves_pending", func(t *testing.T) {
		dir := t.TempDir()
		prevDir := filepath.Join(dir, haPrevDBDir)
		must(t, os.MkdirAll(prevDir, 0o700))
		pendingPath := filepath.Join(prevDir, "herd-20270102T180002.000000000Z.db.pending")
		must(t, os.WriteFile(pendingPath, []byte("old-db-when-live-missing"), 0o600))

		cleanPreSwapDBDir(dir)

		got, err := os.ReadFile(pendingPath)
		if err != nil || string(got) != "old-db-when-live-missing" {
			t.Fatalf("pending file was removed when live herd.db was missing: err=%v data=%q", err, got)
		}
	})
}

// TestHARestartLostRecordHumanRecoveryEndToEnd verifies the complete human
// recovery workflow from docs/runbook/ha-router.md after ha_local_state.json
// is lost/deleted on a paired primary — both when primary holds the newest data
// and when standby holds the newest data — ending with a writable primary that
// re-pairs a clean standby and completes a round-trip switch.
func TestHARestartLostRecordHumanRecoveryEndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name           string
		standbyNewer   bool
		wantKey        string
		wantVal        string
	}{
		{"primary_data_newer", false, "marker", "from-primary-before-loss"},
		{"standby_data_newer", true, "marker", "from-standby-newer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKeysRig(t)
			must(t, testKVSet(r.primary.ha.db, "marker", "from-primary-before-loss"))
			r.sync(t)

			if tc.standbyNewer {
				r.failover(t, "drill")
				must(t, testKVSet(r.standby.ha.db, "marker", "from-standby-newer"))
			} else {
				// Complete one round trip so primary is a switched hub holding the
				// newest data when its ha_local_state.json is lost.
				r.failover(t, "drill")
				r.failover(t, "failback")
				must(t, testKVSet(r.primary.ha.db, "marker", "from-primary-before-loss"))
			}

			// 1. Delete primary's ha_local_state.json and restart: MUST fail closed!
			statePath := r.primary.ha.localStatePath()
			must(t, os.Remove(statePath))
			restartTestHub(r.primary)

			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatal("primary accepted writes with missing ha_local_state.json!")
			}
			st := r.primary.ha.Status()
			if st.Role != "unknown" || !st.ConfigLost || st.Sys != "switching" {
				t.Fatalf("expected unknown/config_lost/switching after record loss, got %+v", st)
			}

			// 2. Human follows docs/runbook/ha-router.md:
			//    - Stop both hubs (close DBs before swapping herd.db if standbyNewer).
			//    - If standby was newer, copy standby's herd.db into primary and reopen.
			//    - Write explicit released-by-hand ha_local_state.json (role=primary,
			//      epoch=max+1, active_warm_id="", warm_standbys=[], no pending/installed).
			if tc.standbyNewer {
				_, _ = walCheckpointCtx(t.Context(), r.standby.ha.db, "TRUNCATE")
				rawDB, err := os.ReadFile(filepath.Join(r.standby.dir, "herd.db"))
				must(t, err)
				_ = r.primary.ha.db.Close()
				must(t, os.WriteFile(filepath.Join(r.primary.dir, "herd.db"), rawDB, 0o600))
				_ = os.Remove(filepath.Join(r.primary.dir, "herd.db-wal"))
				_ = os.Remove(filepath.Join(r.primary.dir, "herd.db-shm"))
				reopened, err := openDB(filepath.Join(r.primary.dir, "herd.db"))
				must(t, err)
				t.Cleanup(func() { _ = reopened.Close() })
				r.primary.ha.db = reopened
				if r.primary.srv.sup != nil {
					r.primary.srv.sup.db = reopened
				}
			}
			recoveryState := HALocalState{
				Version:      haLocalStateVersion,
				Role:         "primary",
				WarmStandbys: []WarmStandby{},
				ActiveWarmID: "",
				Lease: HALease{
					Epoch:    10,
					Holder:   "hub-primary",
					HolderID: "primary",
				},
				LastTransition: &HATransition{
					Epoch:  10,
					Action: haTransitionByHand,
					Holder: "hub-primary",
					Stage:  "committed",
				},
			}
			rawState, err := json.Marshal(recoveryState)
			must(t, err)
			must(t, os.WriteFile(statePath, rawState, 0o600))

			// 3. Restart primary: MUST boot cleanly as writable primary with the chosen data!
			restartTestHub(r.primary)
			if !r.primary.ha.AcceptsBusinessWrites() || r.primary.ha.Role() != "primary" {
				t.Fatalf("after runbook recovery expected writable primary, got role=%s writable=%v st=%+v",
					r.primary.ha.Role(), r.primary.ha.AcceptsBusinessWrites(), r.primary.ha.Status())
			}
			if got := testKVGet(r.primary.ha.db, tc.wantKey); got != tc.wantVal {
				t.Fatalf("recovered primary data %q = %q, want %q", tc.wantKey, got, tc.wantVal)
			}
			// Must also accept new writes and be able to pair a fresh standby!
			must(t, testKVSet(r.primary.ha.db, "post-recovery", "ok"))
			freshStandby := newTestHAHub(t, "standby-fresh", "tok-fresh", HAOptions{
				Standby:    true,
				PrimaryURL: r.primary.ts.URL,
				PeerToken:  "peer",
			})
			if _, err := r.primary.ha.AddWarmStandby(t.Context(), "standby-fresh", freshStandby.ts.URL, "peer", true, false); err != nil {
				t.Fatalf("re-pair fresh standby after recovery: %v", err)
			}
		})
	}
}

// TestHARestartFailbackInstalledNeverAcceptsOlderPeerPrimaryAcrossRestarts
// verifies the shared minProvenPeerEpoch rule across all post-demote failback
// stages (failback_sync_pending, failback_installing, failback_installed):
// when the peer answers primary at an older generation (< confirmed epoch 3),
// primary MUST keep Pending across restarts, refuse failback with 409
// errHAStateUnknown, and point to the runbook.
func TestHARestartFailbackInstalledNeverAcceptsOlderPeerPrimaryAcrossRestarts(t *testing.T) {
	for _, stage := range []string{"failback_sync_pending", "failback_installing", "failback_installed"} {
		t.Run(stage, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)

			// Promote S to epoch 2 so S is a writable primary at epoch 2.
			r.failover(t, "drill")
			r.wantWritable(t, r.standby)

			if stage == "failback_installed" {
				// Save S's writable epoch-2 local state before failback demotes S.
				sStateRaw, err := os.ReadFile(r.standby.ha.localStatePath())
				must(t, err)

				// Run a real failback install up to failback_installed (stopping at haReexec).
				var reexecCalled atomic.Bool
				r.primary.srv.haReexec = func(string) { reexecCalled.Store(true) }
				code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{
					"action": "failback",
					"op_id":  "op-fb-floor-failback_installed",
				})
				if code != http.StatusOK || body["restarting"] != true || !reexecCalled.Load() {
					t.Fatalf("real failback install = %d %v reexec=%v", code, body, reexecCalled.Load())
				}
				r.primary.srv.haReexec = nil

				// Roll S back to its writable epoch-2 primary state before P resumes.
				must(t, os.WriteFile(r.standby.ha.localStatePath(), sStateRaw, 0o600))
				restartTestHub(r.standby)
				r.wantWritable(t, r.standby)

				// Simulate P's post-exec boot (pre-open DB verification + openDB) and run resumeInstalledFailback.
				pinnedFI, err := verifyAndPinHandoverInstalledDB(r.primary.dir)
				must(t, err)
				spNew, err := openTestSuper(t, r.primary.srv, r.primary.dir)
				must(t, err)
				r.primary.srv.setSuper(spNew)
				r.primary.ha.db = spNew.db
				restartTestHub(r.primary)
				r.primary.ha.setVerifiedInstalledDBInfo(pinnedFI)
				err = r.primary.ha.resumeInstalledFailback(t.Context())
				if !errors.Is(err, errHAStateUnknown) {
					t.Fatalf("resumeInstalledFailback against stale epoch-2 primary = %v, want errHAStateUnknown", err)
				}
				r.primary.ha.mu.RLock()
				pendAfter := r.primary.ha.cfg.Pending
				r.primary.ha.mu.RUnlock()
				if pendAfter == nil || pendAfter.Epoch != 3 {
					t.Fatalf("REPRODUCED P0: resumeInstalledFailback cleared Pending! got %+v", pendAfter)
				}
			} else {
				// Put P into a post-demote failback stage at epoch 3 (simulating S
				// rolled back to writable epoch-2 primary after confirming demote at 3).
				p := r.primary.ha
				p.mu.Lock()
				ws := p.activeWarmLocked()
				p.role = "fenced"
				p.cfg.PersistedRole = "fenced"
				p.cfg.Lease = HALease{Epoch: 1, Holder: "hub-primary", HolderID: "primary", Fenced: true, UpdatedAt: p.now()}
				p.cfg.Pending = &HATransition{
					Epoch:            3,
					Action:           "failback",
					OpID:             "op-fb-floor-" + stage,
					TargetID:         ws.ID,
					TargetURL:        ws.URL,
					TargetHubID:      ws.HubID,
					TargetInstanceID: ws.InstanceID,
					Holder:           p.primaryName(),
					Stage:            stage,
					StartedAt:        p.now(),
				}
				p.failover = HAFailoverState{
					State:     "uncertain",
					Action:    "failback",
					OpID:      "op-fb-floor-" + stage,
					TargetID:  ws.ID,
					Step:      3,
					UpdatedAt: p.now(),
				}
				must(t, p.saveLocalStateLocked())
				p.mu.Unlock()
			}

			// Restart P: Pending epoch floor MUST survive the restart!
			restartTestHub(r.primary)
			r.primary.ha.mu.RLock()
			pendReload := r.primary.ha.cfg.Pending
			r.primary.ha.mu.RUnlock()
			if pendReload == nil || pendReload.Epoch != 3 || !isFailbackDemotedPending(pendReload) {
				t.Fatalf("Pending did not survive restart: %+v", pendReload)
			}

			// Calling failback again MUST return 409 and point to the runbook.
			code, body := r.tryFailover(t, "failback")
			if code != http.StatusConflict {
				t.Fatalf("failback against stale epoch-2 primary (%s) = %d %s, want 409", stage, code, body)
			}
			if !strings.Contains(body, "runbook") {
				t.Fatalf("failback refusal should point to runbook, got: %s", body)
			}
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatalf("primary opened writes on %s against stale epoch-2 primary", stage)
			}
		})
	}
}

// TestHARestartProvenEpochPromoteSentUnarrivedResolvesManually verifies that
// promote_sent (sent, not proven) does not inflate persisted proven_epoch,
// stays closed automatically while pending, and resolves cleanly via the
// documented runbook manual recovery + fresh pairing without refusing forever.
func TestHARestartProvenEpochPromoteSentUnarrivedResolvesManually(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)

	// Put P in promote_sent (epoch 2) while S never received /api/ha/promote
	// and remains standby at epoch 1.
	p := r.primary.ha
	p.mu.Lock()
	ws := p.activeWarmLocked()
	p.role = "fenced"
	p.cfg.PersistedRole = "fenced"
	p.cfg.Lease = HALease{Epoch: 1, Holder: "hub-primary", HolderID: "primary", Fenced: true, UpdatedAt: p.now()}
	p.cfg.Pending = &HATransition{
		Epoch:            2,
		Action:           "drill",
		OpID:             "op-unarrived-promote",
		TargetID:         ws.ID,
		TargetURL:        ws.URL,
		TargetHubID:      ws.HubID,
		TargetInstanceID: ws.InstanceID,
		Holder:           ws.Name,
		Stage:            "promote_sent",
		StartedAt:        p.now(),
	}
	must(t, p.saveLocalStateLocked())
	p.mu.Unlock()

	raw, err := os.ReadFile(p.localStatePath())
	must(t, err)
	var ls HALocalState
	must(t, json.Unmarshal(raw, &ls))
	if ls.ProvenEpoch != 1 {
		t.Fatalf("promote_sent inflated persisted proven_epoch = %d, want 1", ls.ProvenEpoch)
	}

	// Automatic failback MUST stay closed while promote_sent is unresolved.
	code, _ := r.tryFailover(t, "failback")
	if code != http.StatusConflict {
		t.Fatalf("failback during unarrived promote_sent = %d, want 409", code)
	}
	if p.AcceptsBusinessWrites() {
		t.Fatal("P opened writes while promote_sent unresolved")
	}

	// Documented runbook manual recovery (released-by-hand at epoch = max+1) +
	// fresh standby pairing MUST succeed cleanly and allow drill + failback.
	rec := HALocalState{
		Version: haLocalStateVersion,
		Role:    "primary",
		Lease: HALease{
			Epoch:     3,
			Holder:    "hub-primary",
			HolderID:  "primary",
			UpdatedAt: time.Now().UTC(),
		},
		LastTransition: &HATransition{
			Epoch:       3,
			Action:      haTransitionByHand,
			Holder:      "hub-primary",
			Stage:       "committed",
			CommittedAt: time.Now().UTC(),
		},
		GraceSet: true,
	}
	recRaw, err := json.MarshalIndent(rec, "", "  ")
	must(t, err)
	must(t, os.WriteFile(p.localStatePath(), recRaw, 0o600))
	restartTestHub(r.primary)
	r.wantWritable(t, r.primary)

	// Pair a brand-new standby S2 and verify sync + drill + failback all succeed.
	s2 := newTestHAHub(t, "standby-fresh", "s2-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer", AllowInsecureHTTP: true})
	if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":       "hub-standby-fresh",
		"url":        s2.ts.URL,
		"peer_token": "peer",
		"enable":     true,
		"old_off":    true,
	}); code != http.StatusOK {
		t.Fatalf("re-pair fresh standby after manual recovery = %d %v", code, body)
	}
	r.standby = s2
	r.sync(t)
	r.failover(t, "drill")
	r.wantWritable(t, r.standby)
	r.failover(t, "failback")
	r.wantWritable(t, r.primary)
}

// TestHARestartProvenEpochLegacyStateUpgradeAndDowngrade verifies:
//  1. A v2027.0103.x ha_local_state.json without proven_epoch derives a safe
//     floor on load, persists it through undoFailback -> failback_uncertain,
//     and refuses a rolled-back older primary across restarts.
//  2. A state file written by this branch (with proven_epoch) unmarshals
//     cleanly on v2027.0103.x (without ProvenEpoch field).
func TestHARestartProvenEpochLegacyStateUpgradeAndDowngrade(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	r.wantWritable(t, r.standby)

	// Save S's writable epoch-2 state before failback demotes S.
	sEpoch2Raw, err := os.ReadFile(r.standby.ha.localStatePath())
	must(t, err)

	// Run real failback install up to failback_installed.
	var reexecCalled atomic.Bool
	r.primary.srv.haReexec = func(string) { reexecCalled.Store(true) }
	code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{
		"action": "failback",
		"op_id":  "op-legacy-upgrade",
	})
	if code != http.StatusOK || body["restarting"] != true || !reexecCalled.Load() {
		t.Fatalf("failback install = %d %v reexec=%v", code, body, reexecCalled.Load())
	}
	r.primary.srv.haReexec = nil

	// Strip "proven_epoch" from P's ha_local_state.json to simulate a state file
	// written by v2027.0103.x before upgrading.
	pRaw, err := os.ReadFile(r.primary.ha.localStatePath())
	must(t, err)
	var m map[string]any
	must(t, json.Unmarshal(pRaw, &m))
	delete(m, "proven_epoch")
	legacyRaw, err := json.MarshalIndent(m, "", "  ")
	must(t, err)
	must(t, os.WriteFile(r.primary.ha.localStatePath(), legacyRaw, 0o600))

	// Restart P on the legacy file: loadLocalState MUST derive provenEpoch = 3.
	restartTestHub(r.primary)
	r.primary.ha.mu.RLock()
	derived := r.primary.ha.provenEpoch
	r.primary.ha.mu.RUnlock()
	if derived != 3 {
		t.Fatalf("derived provenEpoch from legacy v2027.0103.x state = %d, want 3", derived)
	}

	// Simulate undoFailback whose /api/ha/undo reply is dropped by replacing S's
	// URL with a unreachable endpoint only after failback_uncertain is saved:
	// first run undoFailback with S genuinely at standby epoch 3 -> S undoes to 4,
	// or inject failback_uncertain via saveLocalStateLocked and confirm downgrade.
	r.primary.ha.mu.Lock()
	r.primary.ha.installed = nil
	r.primary.ha.cfg.Pending.Stage = "failback_uncertain"
	must(t, r.primary.ha.saveLocalStateLocked())
	r.primary.ha.mu.Unlock()

	// Verify written JSON has proven_epoch=3 AND unmarshals cleanly into a
	// v2027.0103.x schema struct without ProvenEpoch.
	newRaw, err := os.ReadFile(r.primary.ha.localStatePath())
	must(t, err)
	var newState HALocalState
	must(t, json.Unmarshal(newRaw, &newState))
	if newState.Version != haLocalStateVersion || newState.ProvenEpoch != 3 {
		t.Fatalf("unexpected written state: version=%d proven_epoch=%d", newState.Version, newState.ProvenEpoch)
	}
	type v20270103LocalState struct {
		Version int           `json:"version"`
		Role    string        `json:"role"`
		Lease   HALease       `json:"lease"`
		Pending *HATransition `json:"pending,omitempty"`
	}
	var oldParsed v20270103LocalState
	if err := json.Unmarshal(newRaw, &oldParsed); err != nil {
		t.Fatalf("older v2027.0103.x failed to unmarshal new state file: %v", err)
	}
	if oldParsed.Role != "fenced" || oldParsed.Pending == nil || oldParsed.Pending.Epoch != 3 {
		t.Fatalf("older v2027.0103.x parsed unexpected fields: %+v", oldParsed)
	}

	// Roll S back to writable epoch-2 snapshot and restart P: failback MUST be 409!
	must(t, os.WriteFile(r.standby.ha.localStatePath(), sEpoch2Raw, 0o600))
	restartTestHub(r.standby)
	r.wantWritable(t, r.standby)
	restartTestHub(r.primary)

	code, failBody := r.tryFailover(t, "failback")
	if code != http.StatusConflict {
		t.Fatalf("failback after legacy upgrade against rolled-back epoch-2 S = %d %s, want 409", code, failBody)
	}
}

// TestHARestartProvenEpochFreshPairingAndManualRecoveryNotBlocked verifies
// that after runbook released-by-hand recovery (even if an older higher
// proven_epoch was left in JSON) or a fresh pairing, the floor anchors to the
// new pairing and never blocks sync, drill, or failback.
func TestHARestartProvenEpochFreshPairingAndManualRecoveryNotBlocked(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)

	// Simulate an operator editing ha_local_state.json for released-by-hand
	// recovery at epoch 4 while an older abandoned proven_epoch=9 remained.
	rec := HALocalState{
		Version:     haLocalStateVersion,
		Role:        "primary",
		ProvenEpoch: 9,
		Lease: HALease{
			Epoch:     4,
			Holder:    "hub-primary",
			HolderID:  "primary",
			UpdatedAt: time.Now().UTC(),
		},
		LastTransition: &HATransition{
			Epoch:       4,
			Action:      haTransitionByHand,
			Holder:      "hub-primary",
			Stage:       "committed",
			CommittedAt: time.Now().UTC(),
		},
		GraceSet: true,
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	must(t, err)
	must(t, os.WriteFile(r.primary.ha.localStatePath(), raw, 0o600))
	restartTestHub(r.primary)
	r.wantWritable(t, r.primary)

	r.primary.ha.mu.RLock()
	gotFloor := r.primary.ha.provenEpoch
	r.primary.ha.mu.RUnlock()
	if gotFloor != 4 {
		t.Fatalf("released-by-hand floor = %d, want 4 (not stale 9)", gotFloor)
	}

	// Pair a brand-new standby (starting at epoch 1) and run full round trip.
	sFresh := newTestHAHub(t, "standby-new", "snew-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer", AllowInsecureHTTP: true})
	if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":       "hub-standby-new",
		"url":        sFresh.ts.URL,
		"peer_token": "peer",
		"enable":     true,
		"old_off":    true,
	}); code != http.StatusOK {
		t.Fatalf("pair fresh standby = %d %v", code, body)
	}
	r.standby = sFresh
	r.sync(t)
	r.failover(t, "drill")
	r.wantWritable(t, r.standby)
	r.failover(t, "failback")
	r.wantWritable(t, r.primary)
}

// TestHARestartProvenEpochSaveFailureRefusesStep verifies that if persisting
// ProvenEpoch (and failback_uncertain / demoting_standby) fails before the
// dependent RPC, the step is refused and /api/ha/undo or /api/ha/demote is
// never sent.
func TestHARestartProvenEpochSaveFailureRefusesStep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod read-only does not block root")
	}
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	r.wantWritable(t, r.standby)

	// Part 1: save failure before step 1 (/api/ha/demote) refuses demotion.
	must(t, os.Chmod(r.primary.dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(r.primary.dir, 0o700) })
	code, _ := r.tryFailover(t, "failback")
	must(t, os.Chmod(r.primary.dir, 0o700))
	if code == http.StatusOK {
		t.Fatal("failback succeeded despite read-only state dir before demote")
	}
	r.wantWritable(t, r.standby)

	// Part 2: install epoch 3 (demoting S to standby epoch 3), then make P's
	// dir read-only right before undoFailback saves proven_epoch + failback_uncertain.
	// undoFailback MUST fail and MUST NOT send /api/ha/undo (S stays standby epoch 3).
	var reexecCalled atomic.Bool
	r.primary.srv.haReexec = func(string) { reexecCalled.Store(true) }
	code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{
		"action": "failback",
		"op_id":  "op-save-fail-undo",
	})
	if code != http.StatusOK || body["restarting"] != true || !reexecCalled.Load() {
		t.Fatalf("failback install = %d %v reexec=%v", code, body, reexecCalled.Load())
	}
	r.primary.srv.haReexec = nil
	if r.standby.ha.Role() != "standby" || r.standby.ha.AcceptsBusinessWrites() {
		t.Fatalf("expected S demoted standby before undo test, got role=%s writes=%v", r.standby.ha.Role(), r.standby.ha.AcceptsBusinessWrites())
	}

	r.primary.ha.mu.RLock()
	ws := *r.primary.ha.activeWarmLocked()
	r.primary.ha.mu.RUnlock()

	must(t, os.Chmod(r.primary.dir, 0o500))
	err := r.primary.ha.undoFailback(t.Context(), ws, errors.New("simulated claim failure"))
	must(t, os.Chmod(r.primary.dir, 0o700))
	if err == nil {
		t.Fatal("expected undoFailback to fail when saveLocalStateLocked fails")
	}
	if r.standby.ha.Role() != "standby" || r.standby.ha.AcceptsBusinessWrites() {
		t.Fatalf("undoFailback sent /api/ha/undo despite saveLocalStateLocked failure! S role=%s writes=%v",
			r.standby.ha.Role(), r.standby.ha.AcceptsBusinessWrites())
	}
}
