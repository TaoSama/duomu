package duomu

import (
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func (s *Server) haRoutes(mux *http.ServeMux) {
	read := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.haAdminAuth(h)) }
	peer := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.haPeerAuth(h)) }

	// Public credential-free probe & CORS-enabled direct outage promotion endpoint
	mux.HandleFunc("GET /api/ha/probe", s.haPublicProbe)
	mux.HandleFunc("OPTIONS /api/ha/probe", s.haCORSOptions)
	mux.HandleFunc("POST /api/ha/outage-promote", s.haOutagePromote)
	mux.HandleFunc("OPTIONS /api/ha/outage-promote", s.haCORSOptions)
	mux.HandleFunc("POST "+haTicketPath, s.haOutageTicket)
	mux.HandleFunc("OPTIONS "+haTicketPath, s.haCORSOptions)

	// User/UI HA control plane (read allowed for authenticated users; mutations
	// restricted to master or paired browser — rejects machine node tokens).
	read("GET /api/ha/status", s.getHAStatus)
	admin("POST /api/ha/router/verify", s.verifyHARouter)
	admin("POST /api/ha/warm/probe", s.probeHAWarm)
	admin("POST /api/ha/warm", s.addHAWarm)
	admin("PUT /api/ha/warm/active", s.setHAWarmActive)
	admin("PUT /api/ha/warm/{id}", s.updateHAWarm)
	admin("DELETE /api/ha/warm/{id}", s.deleteHAWarm)
	admin("PUT /api/ha/grace", s.setHAGrace)
	admin("PUT /api/ha/voter", s.setHAVoter)
	mux.HandleFunc("POST "+haVoterAskPath, s.haVoterAsks)
	admin("POST /api/ha/health-check", s.haHealthCheck)
	admin("POST /api/ha/failover", s.haFailover)
	admin("POST "+haDrillPath, s.haStartDrill)
	admin("PUT /api/ha/cold", s.setHACold)
	admin("POST /api/ha/cold/snapshot", s.triggerHAColdSnapshot)

	// Hub-to-Hub standby replication & control endpoints (dedicated scoped HA peer token ONLY)
	peer("GET "+haUploadsPath, s.haPeerUploads)
	peer("GET /api/ha/health", s.haPeerHealth)
	peer("GET /api/ha/sync/snapshot", s.haPeerSyncSnapshot)
	peer("GET "+haLivePath, s.haPeerLive)
	peer("POST "+haLiveLeasePath, s.haPeerLiveLease)
	peer("POST "+haLivePreparePath, s.haPeerLivePrepare)
	peer("POST "+haLiveFinishPath, s.haPeerLiveFinish)
	peer("GET "+haKeysPath, s.haPeerKeys)
	peer("POST "+haKeysPath, s.haPeerPullKeys)
	// A downgrade between the health probe and the command must fail closed.
	// DB-only peers implement only POST and would silently ignore a new header.
	peer("PUT /api/ha/sync/push", s.haPeerSyncPush)
	peer("PUT "+haInstallPath, s.haPeerInstall)
	peer("PUT /api/ha/promote", s.haPeerPromote)
	peer("PUT /api/ha/demote", s.haPeerDemote)
	peer("POST "+haSwitchPath, s.haPeerClaimSwitch)
	peer("PUT "+haUndoPath, s.haPeerUndoDemotion)
	peer("POST "+haReleasePath, s.haPeerRelease)
	peer("POST "+haVotePath, s.haPeerVote)
	peer("PUT /api/ha/policy", s.haPeerPolicy)
	// Rollouts must still be able to revoke a legacy authorization.
	peer("POST /api/ha/policy", s.haPeerPolicy)
}

// haAdminAuth restricts HA mutating control-plane routes to the Hub master or a
// paired browser session, explicitly rejecting worker machine node tokens.
func (s *Server) haAdminAuth(h http.HandlerFunc) http.Handler {
	return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		master, d := s.identity(r)
		if !master && (d == nil || d.Kind != "browser") {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "HA administration requires browser or hub master authorization"})
			return
		}
		h(w, r)
	}))
}

// haPeerAuth enforces strict dedicated HA peer token authentication on Hub-to-Hub
// replication and failover endpoints. Master tokens, browser cookies, and node
// tokens are NOT accepted here.
func (s *Server) haPeerAuth(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ha := s.ensureHA()
		tok := strings.TrimSpace(r.Header.Get(haPeerTokenHeader))
		if tok == "" {
			if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
				tok = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
			}
		}
		if !ha.VerifyPeerToken(tok) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid or missing HA peer token"})
			return
		}
		h(w, r)
	})
}

func setHACORS(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Duomu-Outage-Token")
	w.Header().Set("Access-Control-Max-Age", "600")
}

func (s *Server) haCORSOptions(w http.ResponseWriter, r *http.Request) {
	setHACORS(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ensureHA() *haManager {
	if s.ha != nil {
		return s.ha
	}
	dir := s.dataDir
	if dir == "" && s.sup != nil {
		dir = s.sup.dir
	}
	s.ha = newHAManager(s, s.supDB(), dir, HAOptions{})
	return s.ha
}

func writeHAError(w http.ResponseWriter, err error) {
	var peer haPeerStatusError
	var owned haOwnedError
	var there haStillThereError
	var prepare haPrepareError
	switch {
	case errors.As(err, &there):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "old_standby", "standby": there.standby})
	case errors.As(err, &owned):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "owner": owned.owner})
	case errors.Is(err, errHAVotesNotSet):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "no_votes"})
	case errors.Is(err, errHAStaleTicket):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "stale_ticket"})
	case errors.Is(err, errHAUnpaired):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "unpaired"})
	case errors.As(err, &peer) && peer.owner != "":
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "owner": peer.owner})
	case errors.As(err, &prepare):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "prepare_failed"})
	case errors.Is(err, errHAPeerTooOld):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "standby_old"})
	case errors.Is(err, errHARestarting):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
	case errors.Is(err, errHANotStandby), errors.Is(err, errHALeaseLocked), errors.Is(err, errHANeedCatchup), errors.Is(err, errHASwitchBusy),
		errors.Is(err, errHAStaleConfig), errors.Is(err, errHAUncertainState), errors.Is(err, errHANoVerifiedSnap),
		errors.Is(err, errHALeaseHeld), errors.Is(err, errHAOutOfBandReq), errors.Is(err, errHASnapMismatch), errors.Is(err, errHAStaleSwitch),
		errors.Is(err, errHAOwnerLost), errors.Is(err, errHAVoterInUse),
		errors.Is(err, errHABootLoadFailed), errors.Is(err, errHAConfigLost), errors.Is(err, errHAStateUnknown), errors.Is(err, errHADBSwapClosed), errors.Is(err, errHANoInstalledReceipt):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, errHAProbeFailed):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "reachable": false})
	case errors.Is(err, errHAColdOffline), errors.Is(err, errHALeaseUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
}

func (s *Server) getHAStatus(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	if r.URL.Query().Get("refresh") == "1" {
		ha.RefreshNodeLatencies(r.Context())
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ha.Status())
}

func (s *Server) probeHAWarm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	res, err := ha.ProbeStandby(r.Context(), body.URL)
	if err != nil {
		if r.Context().Err() != nil {
			writeJSON(w, 499, map[string]any{"error": "probe cancelled", "cancelled": true})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) addHAWarm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		URL       string `json:"url"`
		PeerToken string `json:"peer_token"`
		Enable    *bool  `json:"enable"`
		OldOff    bool   `json:"old_standby_off"` // see changeStandby
	}
	if !decode(w, r, &body) {
		return
	}
	enable := true
	if body.Enable != nil {
		enable = *body.Enable
	}
	ha := s.ensureHA()
	ws, err := ha.AddWarmStandby(r.Context(), body.Name, body.URL, body.PeerToken, enable, body.OldOff)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "standby": ws, "status": ha.Status()})
}

func (s *Server) updateHAWarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Name      string `json:"name"`
		URL       string `json:"url"`
		PeerToken string `json:"peer_token"`
		OldOff    bool   `json:"old_standby_off"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	ws, err := ha.UpdateWarmStandby(r.Context(), id, body.Name, body.URL, body.PeerToken, body.OldOff)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "standby": ws, "status": ha.Status()})
}

func (s *Server) deleteHAWarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ha := s.ensureHA()
	if err := ha.DeleteWarmStandby(id, r.URL.Query().Get("old_standby_off") == "1"); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) setHAWarmActive(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		OldOff bool   `json:"old_standby_off"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if err := ha.SetActiveWarmStandby(r.Context(), body.ID, body.OldOff); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) setHAGrace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GraceMin int `json:"grace_min"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if err := ha.SetGraceMin(body.GraceMin); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) haHealthCheck(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	st, err := ha.HealthCheck(r.Context())
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (s *Server) haFailover(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action    string `json:"action"`
		OpID      string `json:"op_id"`
		KeepAlive bool   `json:"keep_alive"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	// It goes on if the page is closed, or a proxy gives up on it.
	ctx := context.WithoutCancel(r.Context())
	// Only callers that understand errors in a streamed 200 response opt in.
	if body.KeepAlive {
		flushed := make(chan struct{})
		restartedCh := make(chan string, 1)
		onRestart := func(opID string) {
			select {
			case restartedCh <- opID:
			default:
			}
			select {
			case <-flushed:
			case <-time.After(time.Second):
			}
		}
		answerSwitch(w, func() any {
			done := make(chan any, 1)
			go func() {
				st, err := ha.TriggerFailoverWithOp(ctx, body.Action, body.OpID, onRestart)
				if err != nil {
					var prepare haPrepareError
					if errors.As(err, &prepare) {
						done <- map[string]any{"ok": false, "error": err.Error(), "prepare_error": prepare.cause.Error()}
						return
					}
					done <- map[string]any{"ok": false, "error": err.Error()}
					return
				}
				done <- map[string]any{"ok": true, "status": st}
			}()
			select {
			case opID := <-restartedCh:
				return map[string]any{"ok": true, "restarting": true, "op_id": opID}
			case res := <-done:
				return res
			}
		})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(flushed)
		return
	}
	flushed := make(chan struct{})
	restartedCh := make(chan string, 1)
	onRestart := func(opID string) {
		select {
		case restartedCh <- opID:
		default:
		}
		select {
		case <-flushed:
		case <-time.After(time.Second):
		}
	}
	type failRes struct {
		st  HAStatusResponse
		err error
	}
	done := make(chan failRes, 1)
	go func() {
		st, err := ha.TriggerFailoverWithOp(ctx, body.Action, body.OpID, onRestart)
		done <- failRes{st: st, err: err}
	}()
	select {
	case opID := <-restartedCh:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarting": true, "op_id": opID})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(flushed)
	case res := <-done:
		close(flushed)
		if res.err != nil {
			writeHAError(w, res.err)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if errors.Is(res.err, errHADBSwapClosed) && s.haReexec != nil {
				go s.haReexec("ha_install_abort")
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": res.st})
	}
}

func (s *Server) setHACold(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MachineID string `json:"machine_id"`
		Schedule  string `json:"schedule"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	st, err := ha.ConfigureColdBackup(body.MachineID, body.Schedule)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (s *Server) triggerHAColdSnapshot(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	st, err := ha.TriggerColdSnapshot(r.Context())
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

// ---------------------------------------------------------------- public probe & outage promote

// haPublicProbe returns minimal health metadata without requiring or accepting
// credentials, so primary reachability probing never leaks tokens.
func (s *Server) haPublicProbe(w http.ResponseWriter, r *http.Request) {
	setHACORS(w, r)
	ha := s.ensureHA()
	ha.mu.RLock()
	role, votes, writing, configLost, lostReason := ha.role, ha.votes.On, ha.writingForLocked(), ha.configLost, ha.configLostReason
	bootLoadErr, autoWaitReason := ha.bootLoadErr, ha.autoWaitReason
	if asked, err := normalizeHAURL(r.URL.Query().Get("instead_of")); err != nil || asked != ha.peerURLLocked() {
		writing = 0 // it may be this very hub under another address
	}
	ha.mu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	ready := !configLost && role != "unknown" && bootLoadErr == "" && autoWaitReason == ""
	out := map[string]any{
		"ok":          true,
		"ready":       ready,
		"role":        role,
		"version":     version,
		"protocol":    haProtocolVersion,
		"has_arbiter": strings.TrimSpace(ha.opts.LeaseURL) != "",
		"votes":       votes,
		"writing_ms":  writing.Milliseconds(),
	}
	if lostReason != "" {
		out["error"] = lostReason
		out["config_lost"] = true
	} else if bootLoadErr != "" {
		out["error"] = bootLoadErr
		out["boot_load_error"] = bootLoadErr
	} else if autoWaitReason != "" {
		out["error"] = autoWaitReason
		out["auto_wait_reason"] = autoWaitReason
	}
	writeJSON(w, http.StatusOK, out)
}

// haOutagePromote allows an authenticated browser (holding the scoped
// outage_promote_token from its last HA status snapshot, and a ticket from
// haOutageTicket) to request promotion
// directly on the standby Hub when the primary Hub is unreachable.
// Split-brain guard:
//   - Always rejects when the configured primary is still reachable as primary.
//   - When an exclusive lease arbiter (--lease-url) is configured, promotion
//     MUST acquire the exclusive lease (failing with 409 if primary still holds it).
//   - Without an exclusive lease arbiter, promotion REQUIRES explicit operator
//     out-of-band isolation attestation (out_of_band_fenced: true).
func (s *Server) haOutagePromote(w http.ResponseWriter, r *http.Request) {
	setHACORS(w, r)
	ha := s.ensureHA()
	tok := strings.TrimSpace(r.Header.Get("X-Duomu-Outage-Token"))
	if !ha.VerifyOutagePromoteToken(tok) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized outage promotion request"})
		return
	}
	var body struct {
		Action          string `json:"action"`
		OutOfBandFenced bool   `json:"out_of_band_fenced"`
		Ticket          string `json:"ticket"`
		OpID            string `json:"op_id"`
	}
	if !decodeOptional(w, r, &body) {
		return
	}

	ha.mu.RLock()
	lease := ha.cfg.Lease
	adv := ha.opts.AdvertiseURL
	standby := ha.role == "standby"
	writable := ha.acceptsBusinessWritesLocked()
	ha.mu.RUnlock()
	if !standby && !writable {
		writeHAError(w, errHANotStandby)
		return
	}
	var warnings []string
	if standby {
		// Confirm configured primary is actually unreachable before promoting to prevent split-brain.
		if primaryURL := strings.TrimSpace(ha.opts.PrimaryURL); primaryURL != "" {
			if probe, err := ha.ProbeStandby(r.Context(), primaryURL); err == nil && probe.Reachable && probe.Role == "primary" {
				// Primary was reached: advance contactGen, void any manual ticket
				// and outage receipt, restart observation window, and persist.
				_ = ha.observePrimaryContact()
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "primary hub is still reachable as primary; use normal failover from primary",
					"code":  "primary_still_alive",
				})
				return
			}
		}
		if strings.TrimSpace(ha.opts.LeaseURL) == "" && !body.OutOfBandFenced {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": errHAOutOfBandReq.Error(),
				"code":  "out_of_band_isolation_required",
			})
			return
		}
		opID := strings.TrimSpace(body.OpID)
		if opID != "" {
			// Call 2 (after restart): promote the already-installed copy with a fresh ticket.
			var err error
			lease, warnings, err = ha.takeOverPromoteInstalled(body.Ticket, opID)
			if err != nil {
				writeHAError(w, err)
				return
			}
		} else if s.haReexec != nil {
			// Call 1 (before restart): install & restart without acquiring lease or opening writes.
			resp, restarting, existingLease, alreadyPrimary, err := ha.takeOverInstall(body.Ticket, randomToken())
			if err != nil {
				writeHAError(w, err)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				if errors.Is(err, errHADBSwapClosed) {
					go s.haReexec("ha_install_abort")
				}
				return
			}
			if alreadyPrimary {
				lease = existingLease
			} else {
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":            true,
					"restarting":    restarting,
					"op_id":         resp.OpID,
					"installed_sha": resp.InstalledSHA,
					"installed_seq": resp.InstalledSeq,
					"warnings":      resp.Warnings,
					"standby_url":   adv,
				})
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				if restarting {
					go s.haReexec("ha_outage_install")
				}
				return
			}
		} else {
			var err error
			lease, err = ha.takeOver(body.Ticket)
			if err != nil {
				writeHAError(w, err)
				return
			}
		}
	}
	out := map[string]any{
		"ok":          true,
		"role":        "primary",
		"lease":       lease,
		"standby_url": adv,
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	if opID := strings.TrimSpace(body.OpID); opID != "" {
		out["op_id"] = opID
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- peer HA handlers

func (s *Server) haPeerHealth(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	ha.mu.RLock()
	role := ha.role
	epoch := ha.cfg.Lease.Epoch
	holder := ha.cfg.Lease.Holder
	lastSync := ha.standbySyncAt
	uploads := ha.uploadStatus
	router := ha.routerStatusLocked()
	syncBytes := ha.standbySyncBytes
	snapshotOwner := ha.kbSnapshotOwnerLocked()
	snapSHA := ha.standbySnapSHA
	snapSeq := ha.standbySyncSeq
	snapEpoch := ha.standbySnapEpoch
	autoEligible := ha.autoEligible
	graceMin := ha.cfg.GraceMin
	policyVer := ha.policyVersion
	bootLoadErr := ha.bootLoadErr
	autoWaitReason := ha.autoWaitReason
	warnings := append([]string(nil), ha.loadWarnings...)
	configLost := ha.configLost
	lostReason := ha.configLostReason
	instanceID := ha.instanceID
	ha.mu.RUnlock()

	synced := !lastSync.IsZero() && snapSHA != "" && (epoch == 0 || snapEpoch >= epoch) &&
		(role != "standby" || router.Verified)
	lagSec := -1
	if synced {
		lagSec = max(0, int(ha.now().Sub(lastSync).Seconds()))
	} else if role == "primary" {
		synced = true
		lagSec = 0
	}
	connectedNodes := 0
	if s.herdr != nil {
		connectedNodes = s.herdr.OnlineRemoteCount()
	}
	totalNodes := 0
	if s.auths != nil {
		totalNodes = s.auths.machineCount()
	}
	selfID := ""
	if id, err := ha.identity(); err == nil {
		selfID = id.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"name":            ha.primaryName(),
		"hub_id":          selfID,
		"instance_id":     instanceID,
		"role":            role,
		"version":         version,
		"epoch":           epoch,
		"lease_holder":    holder,
		"synced":          synced,
		"sync_lag_sec":    lagSec,
		"last_sync_at":    lastSync,
		"snap_sha256":     snapSHA,
		"kb_owner":        snapshotOwner,
		"snap_seq":        snapSeq,
		"uploads":         uploads,
		"router":          router,
		"db_bytes":        syncBytes,
		"connected_nodes": connectedNodes,
		"total_nodes":     totalNodes,
		"auto_eligible":   autoEligible,
		"grace_min":       graceMin,
		"policy_version":  policyVer,
		"boot_load_error":  bootLoadErr,
		"auto_wait_reason": autoWaitReason,
		"warnings":         warnings,
		"config_lost":      configLost,
		"state_reason":     lostReason,
		"ready":            !configLost && role != "unknown" && bootLoadErr == "" && autoWaitReason == "",
	})
}

func (s *Server) haPeerSyncSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(haRouterCapabilityHeader) != haRouterCapability {
		writeHAError(w, errHARouterUpgrade)
		return
	}
	w.Header().Set(haRouterCapabilityHeader, haRouterCapability)
	ha := s.ensureHA()
	haveEpoch, _ := strconv.ParseUint(strings.TrimSpace(r.Header.Get("X-Duomu-HA-Have-Epoch")), 10, 64)
	if ha.Role() == "standby" {
		ha.closeLive("") // a switch back that began with a copy goes on without
	}
	started := time.Now()
	snap, notModified, err := ha.buildVersionedDBSnapshotFile(r.Context(), r.Header.Get("If-None-Match"), haveEpoch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if snap.cleanup != nil {
		defer snap.cleanup()
	}
	// A periodic pull must not overtake a fenced primary's final push.
	// Failback still needs the DB from the demoted peer.
	if ha.Role() == "fenced" {
		w.Header().Set("X-Duomu-HA-Fenced", "1")
	}
	pVer, eligible, grace := ha.standbyPolicyForRequest(
		r.Header.Get("X-Duomu-HA-Standby-URL"),
		r.Header.Get("X-Duomu-HA-Standby-Name"),
	)
	if self, err := ha.identity(); err == nil {
		w.Header().Set(haPrimaryHeader, self.ID)
	} else {
		log.Printf("ha: %v", err) // a standby with an owner refuses the snapshot
	}
	w.Header().Set("ETag", `"`+snap.sha256+`"`)
	w.Header().Set("X-Duomu-HA-Epoch", strconv.FormatUint(snap.epoch, 10))
	w.Header().Set("X-Duomu-HA-Seq", strconv.FormatUint(snap.seq, 10))
	setOwnMS(w.Header(), started)
	w.Header().Set("X-Duomu-HA-SHA256", snap.sha256)
	w.Header().Set("X-Duomu-HA-Policy-Ver", strconv.FormatUint(pVer, 10))
	if eligible {
		w.Header().Set("X-Duomu-HA-Auto-Eligible", "1")
	} else {
		w.Header().Set("X-Duomu-HA-Auto-Eligible", "0")
	}
	w.Header().Set("X-Duomu-HA-Grace-Min", strconv.Itoa(grace))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	if notModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	f, err := os.Open(snap.path)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	if r.Header.Get(haDeltaHeader) == haDeltaFormat && ha.Role() == "primary" && ha.sendDelta(w, r, f, snap) {
		return
	}
	if acceptsGzipEncoding(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
		if err != nil {
			log.Printf("ha: init gzip snapshot writer: %v", err)
			return
		}
		if _, err := io.Copy(gz, f); err != nil {
			log.Printf("ha: stream gzip snapshot failed: %v", err)
			return
		}
		if err := gz.Close(); err != nil {
			log.Printf("ha: finalize gzip snapshot failed: %v", err)
		}
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(snap.size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, f); err != nil {
		log.Printf("ha: stream raw snapshot failed: %v", err)
	}
}

func (s *Server) haPeerSyncPush(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	w.Header().Set("Accept-Encoding", "gzip")
	if err := ha.takesDataFrom(r.Header.Get(haPrimaryHeader)); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	ep, _ := strconv.ParseUint(r.Header.Get("X-Duomu-HA-Epoch"), 10, 64)
	seq, _ := strconv.ParseUint(r.Header.Get("X-Duomu-HA-Seq"), 10, 64)
	wantSHA := r.Header.Get("X-Duomu-HA-SHA256")

	var (
		src       io.Reader = http.MaxBytesReader(w, r.Body, haMaxSnapshotBytes+1)
		closeSrc  func() error
		gzrClosed bool
	)
	ce := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding")))
	switch ce {
	case "", "identity":
	case "gzip":
		gzr, err := gzip.NewReader(src)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid gzip snapshot: %v", err)})
			return
		}
		defer func() {
			if !gzrClosed {
				_ = gzr.Close()
			}
		}()
		src = gzr
		closeSrc = func() error {
			gzrClosed = true
			return gzr.Close()
		}
	default:
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": fmt.Sprintf("unsupported Content-Encoding %q", ce)})
		return
	}

	body := &haReadClock{Reader: src, last: time.Now()}
	n, err := ha.receiveSyncSnapshotStream(r.Context(), r.Header.Get(haPrimaryHeader), ep, seq, wantSHA, body, closeSrc)
	if err != nil {
		status := http.StatusConflict
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	if r.Header.Get("X-Duomu-HA-Final") == "1" {
		primary, err := ha.normalizeRemoteHAURL(ha.opts.PrimaryURL)
		if err == nil {
			ha.mu.RLock()
			snap := ha.standbySnapPath
			ha.mu.RUnlock()
			err = ha.pullUploads(r.Context(), primary, ha.PeerToken(), snap)
		}
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		w.Header().Set("X-Duomu-HA-Uploads", "verified")
	}
	if rawVer := strings.TrimSpace(r.Header.Get("X-Duomu-HA-Policy-Ver")); rawVer != "" {
		pVer, _ := strconv.ParseUint(rawVer, 10, 64)
		elig := strings.TrimSpace(r.Header.Get("X-Duomu-HA-Auto-Eligible")) == "1"
		grace, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get("X-Duomu-HA-Grace-Min")))
		if err := ha.ApplyStandbyPolicy(pVer, elig, grace); err != nil {
			writeHAError(w, err)
			return
		}
	}
	setOwnMS(w.Header(), body.last)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size_bytes": n, "sync_lag_sec": 0})
}

func (s *Server) haPeerPromote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Epoch             uint64 `json:"epoch"`
		Action            string `json:"action"`
		OpID              string `json:"op_id"`
		Holder            string `json:"holder"`
		HolderURL         string `json:"holder_url"`
		ExpectedSnapEpoch uint64 `json:"expected_snap_epoch"`
		ExpectedSnapSHA   string `json:"expected_snap_sha"`
		ExpectedSnapSeq   uint64 `json:"expected_snap_seq"`
		KeysVersion       string `json:"keys_version"`
		SwitchID          string `json:"switch_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	var (
		lease    HALease
		warnings []string
	)
	err := ha.forSwitch(body.SwitchID, func() (err error) {
		lease, warnings, err = ha.promoteInstalledLocked(body.Epoch, body.Action, body.OpID, body.Holder, body.HolderURL, body.ExpectedSnapEpoch, body.ExpectedSnapSHA, body.ExpectedSnapSeq, body.KeysVersion, false, 0)
		return err
	})
	if err != nil {
		if errors.Is(err, errHARestarting) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{
		"ok":    true,
		"role":  "primary",
		"lease": lease,
		"steps": ha.lastSteps(cmp.Or(body.Action, "promote")),
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) haPeerPolicy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PolicyVersion uint64 `json:"policy_version"`
		AutoEligible  bool   `json:"auto_eligible"`
		GraceMin      int    `json:"grace_min"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if body.AutoEligible && r.Method != http.MethodPut {
		writeHAError(w, errHARouterUpgrade)
		return
	}
	if err := ha.ApplyStandbyPolicy(body.PolicyVersion, body.AutoEligible, body.GraceMin); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) haPeerDemote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Epoch       uint64 `json:"epoch"`
		Action      string `json:"action"`
		OpID        string `json:"op_id"`
		Holder      string `json:"holder"`
		KeysVersion string `json:"keys_version"`
		SwitchID    string `json:"switch_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	var lease HALease
	err := ha.forSwitch(body.SwitchID, func() (err error) {
		lease, err = ha.demoteLocalLocked(body.Epoch, body.Action, body.OpID, body.Holder, body.KeysVersion)
		return err
	})
	if err != nil {
		if errors.Is(err, errHARestarting) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "standby", "lease": lease})
}

// ---------------------------------------------------------------- node HA handlers

func (s *Server) nodePing(w http.ResponseWriter, r *http.Request) {
	home := s.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"free_gb": diskFreeGB(home),
	})
}

func (s *Server) nodeHAColdSnapshot(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<20))
	if err != nil || len(data) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid snapshot body"})
		return
	}
	home := s.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	format := strings.TrimSpace(r.Header.Get("X-Duomu-HA-Format"))
	wantSHA := strings.TrimSpace(r.Header.Get("X-Duomu-HA-SHA256"))
	primaryName := strings.TrimSpace(r.Header.Get("X-Duomu-HA-Primary"))
	manifest, dbPath, err := s.commitColdBackupOnNode(r.Context(), home, format, wantSHA, primaryName, data)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"generation":     manifest.Generation,
		"path":           dbPath,
		"size_bytes":     manifest.BundleBytes,
		"file_count":     len(manifest.Files),
		"files":          coldFileSummaryWithSizes(manifest.Files, manifest.fileSizes),
		"free_gb":        diskFreeGB(home),
		"mirror_warning": manifest.MirrorWarning,
	})
}
