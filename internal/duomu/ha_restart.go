package duomu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

type haInstallRequest struct {
	OpID              string `json:"op_id"`
	Action            string `json:"action"`
	ExpectedSnapEpoch uint64 `json:"expected_snap_epoch"`
	ExpectedSnapSHA   string `json:"expected_snap_sha"`
	ExpectedSnapSeq   uint64 `json:"expected_snap_seq"`
	KeysVersion       string `json:"keys_version,omitempty"`
	SwitchID          string `json:"switch_id"`
}

type haInstallResponse struct {
	OK           bool     `json:"ok"`
	Restarting   bool     `json:"restarting,omitempty"`
	Installed    bool     `json:"installed,omitempty"`
	OpID         string   `json:"op_id,omitempty"`
	InstalledSHA string   `json:"installed_sha,omitempty"`
	InstalledSeq uint64   `json:"installed_seq,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

func (s *Server) haPeerInstall(w http.ResponseWriter, r *http.Request) {
	var body haInstallRequest
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	var (
		resp       haInstallResponse
		restarting bool
	)
	err := ha.forSwitch(body.SwitchID, func() error {
		var ierr error
		resp, restarting, ierr = ha.installForPromoteLocked(body)
		return ierr
	})
	if err != nil {
		if errors.Is(err, errHARestarting) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if restarting && s.haReexec != nil {
		go s.haReexec("ha_install")
	}
}

// installForPromoteLocked implements Phase 1 (Install) of planned promotion:
// verifies the candidate snapshot before touching live files, records
// State="installing" on disk (voiding any prior receipt), preserves the
// pre-swap DB, installs router + herd.db, publishes passive State="installed"
// (keeping role="standby" — never promoting!), and prepares for in-place exec.
// Needs syncCommitMu.
func (m *haManager) installForPromoteLocked(req haInstallRequest) (haInstallResponse, bool, error) {
	action := cmp.Or(strings.TrimSpace(req.Action), "promote")
	opID := strings.TrimSpace(req.OpID)
	if opID == "" {
		return haInstallResponse{}, false, errors.New("install requires an operation id")
	}
	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAStateUnknown
	}
	if m.role != "standby" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHANotStandby
	}
	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	snapSeq := m.standbySyncSeq
	snapEpoch := m.standbySnapEpoch
	curEpoch := m.cfg.Lease.Epoch
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	foreign := ownerID != "" && snapSHA != "" && m.standbySnapFrom != ownerID
	m.mu.Unlock()

	if foreign {
		return haInstallResponse{}, false, errHAForeignSnap
	}
	if snapPath == "" || snapSHA == "" || snapEpoch == 0 || snapEpoch < curEpoch {
		return haInstallResponse{}, false, errHANoVerifiedSnap
	}
	if req.ExpectedSnapEpoch > 0 && snapEpoch != req.ExpectedSnapEpoch {
		return haInstallResponse{}, false, fmt.Errorf("%w: have epoch %d want %d", errHASnapMismatch, snapEpoch, req.ExpectedSnapEpoch)
	}
	if req.ExpectedSnapSHA != "" && !strings.EqualFold(snapSHA, strings.TrimSpace(req.ExpectedSnapSHA)) {
		return haInstallResponse{}, false, fmt.Errorf("%w: have %s want %s", errHASnapMismatch, snapSHA, req.ExpectedSnapSHA)
	}
	if req.ExpectedSnapSeq > 0 && snapSeq != req.ExpectedSnapSeq {
		return haInstallResponse{}, false, fmt.Errorf("%w: have seq %d want %d", errHASnapMismatch, snapSeq, req.ExpectedSnapSeq)
	}
	if _, checked := m.justChecked(snapPath); !checked || req.ExpectedSnapSHA == "" {
		if _, ok := m.verifyLocalStandbySnapshot(context.Background(), snapPath, snapSHA, true); !ok {
			return haInstallResponse{}, false, fmt.Errorf("%w: local standby snapshot failed on-disk digest check", errHASnapMismatch)
		}
	}
	router, err := m.checkedRouterSnapshot(context.Background(), snapPath, snapEpoch, snapSeq)
	if err != nil {
		m.rejectRouterSnapshot(err)
		return haInstallResponse{}, false, err
	}

	m.watch.start()
	m.watch.lap("verify")

	// Pre-verify candidate DB read-only BEFORE writing "installing" or touching
	// any live file so a broken copy leaves the existing DB and state untouched.
	if _, err := verifyInstallableDB(context.Background(), snapPath); err != nil {
		return haInstallResponse{}, false, fmt.Errorf("verify candidate herd.db before install: %w", err)
	}

	// Write "installing" BEFORE touching router files or herd.db, durably
	// voiding any previous receipt so a crash mid-swap cannot let an older
	// receipt vouch for the newly renamed database.
	m.mu.Lock()
	m.cancelActiveStandbyPullLocked()
	m.installed = &HAInstalledReceipt{
		State:       "installing",
		OpID:        opID,
		Action:      action,
		Source:      ownerID,
		Epoch:       snapEpoch,
		Seq:         snapSeq,
		SHA256:      snapSHA,
		KeysVersion: req.KeysVersion,
	}
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installing state: %w", err)
	}
	m.mu.Unlock()

	var (
		prevDBPath string
		warnings   []string
	)
	if m.srv != nil {
		prevDBPath, warnings, err = m.srv.installHASnapshotForRestart(snapPath, snapSHA, router, false, m.now())
		if err != nil {
			m.mu.Lock()
			m.installed = nil
			_ = m.saveLocalStateLocked()
			m.mu.Unlock()
			return haInstallResponse{}, false, fmt.Errorf("install standby snapshot: %w", err)
		}
	}

	nowWall := m.now()
	nowBoot := m.clock()
	ttl := m.effectiveReceiptTTL()
	receipt := &HAInstalledReceipt{
		State:           "installed",
		OpID:            opID,
		Action:          action,
		Source:          ownerID,
		Epoch:           snapEpoch,
		Seq:             snapSeq,
		SHA256:          snapSHA,
		RouterDigest:    router.status.Digest,
		KeysVersion:     req.KeysVersion,
		DoubtDrafts:     false,
		PrevDBPath:      prevDBPath,
		Warnings:        append([]string(nil), warnings...),
		InstalledAt:     nowWall,
		InstalledBootNS: int64(nowBoot),
		ExpiresAt:       nowWall.Add(ttl),
		ExpiresBootNS:   int64(nowBoot + ttl),
	}

	m.mu.Lock()
	m.installed = receipt
	m.routerStatus = router.status
	m.loadWarnings = append([]string(nil), warnings...)
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installed receipt: %w", err)
	}
	restarting := m.srv != nil && m.srv.haReexec != nil
	if restarting {
		m.restarting = true
	} else {
		// In-process tests without real exec still observe the exact restart
		// boundary: pre-restart claim/ticket/outage state is voided immediately.
		m.claim = haClaim{}
		m.takeover = haTakeover{}
		m.primaryDownSince = time.Time{}
		m.promised = 0
	}
	m.mu.Unlock()

	return haInstallResponse{
		OK:           true,
		Restarting:   restarting,
		Installed:    true,
		OpID:         opID,
		InstalledSHA: snapSHA,
		InstalledSeq: snapSeq,
		Warnings:     warnings,
	}, restarting, nil
}

// promoteInstalledLocked implements Phase 2 (Promote) on a standby that has
// already installed the target copy and restarted cleanly. It NEVER swaps the
// database and NEVER restarts: it re-verifies the single-use, op-bound,
// unexpired receipt immediately before commit, acquires any arbiter lease,
// activates keys, consumes Installed=nil, and opens writes. Needs syncCommitMu.
func (m *haManager) promoteInstalledLocked(epoch uint64, action, opID, holderName, holderURL string, expectedSnapEpoch uint64, expectedSnapSHA string, expectedSnapSeq uint64, keysVersion string, doubtDrafts bool) (_ HALease, _ []string, retErr error) {
	if action == "" {
		action = "promote"
	}
	opID = strings.TrimSpace(opID)
	if opID == "" {
		return HALease{}, nil, errors.New("two-phase install required: missing operation id")
	}

	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return HALease{}, nil, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return HALease{}, nil, errHAStateUnknown
	}
	if m.bootLoadErr != "" {
		msg := m.bootLoadErr
		m.mu.Unlock()
		return HALease{}, nil, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}
	if epoch == 0 {
		epoch = m.cfg.Lease.Epoch + 1
	}
	if holderName == "" {
		holderName = m.primaryName()
	}
	if holderURL == "" {
		holderURL = m.opts.AdvertiseURL
	}
	if epoch < m.cfg.Lease.Epoch {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, fmt.Errorf("stale promote epoch %d < %d", epoch, cur.Epoch)
	}
	if epoch == m.cfg.Lease.Epoch {
		if m.cfg.LastTransition != nil &&
			m.cfg.LastTransition.Epoch == epoch &&
			m.cfg.LastTransition.Action == action &&
			m.cfg.LastTransition.Holder == holderName &&
			m.cfg.LastTransition.OpID == opID &&
			m.role == "primary" {
			cur := m.cfg.Lease
			warns := append([]string(nil), m.loadWarnings...)
			m.mu.Unlock()
			return cur, warns, nil
		}
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, fmt.Errorf("conflicting transition for epoch %d", epoch)
	}
	if m.role != "standby" {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, errHANotStandby
	}
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	if action == "auto-promote" && (!m.autoEligible || m.policyVersion == 0 || m.cfg.GraceMin <= 0 || strings.TrimSpace(m.opts.LeaseURL) == "" && !m.primaryVotes) {
		m.mu.Unlock()
		return HALease{}, nil, errHAPolicyRevoked
	}
	if err := m.receiptMatchesLocked(m.installed, action, opID, ownerID, expectedSnapEpoch, expectedSnapSeq, expectedSnapSHA, doubtDrafts); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return HALease{}, nil, err
	}
	if keysVersion != "" && m.installed.KeysVersion != "" && m.installed.KeysVersion != keysVersion {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return HALease{}, nil, errHAKeysChanged
	}
	curEpoch := m.cfg.Lease.Epoch
	graceMin := m.cfg.GraceMin
	policyVer := m.policyVersion
	instWarnings := append([]string(nil), m.loadWarnings...)
	if len(instWarnings) == 0 && m.installed != nil {
		instWarnings = append([]string(nil), m.installed.Warnings...)
	}
	m.mu.Unlock()

	var promotedDeadline time.Time
	var leaseLocked bool
	defer func() {
		if leaseLocked {
			m.unlockLeaseOp()
		}
	}()
	if strings.TrimSpace(m.opts.LeaseURL) != "" {
		if err := m.lockLeaseOp(context.Background()); err != nil {
			return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		leaseLocked = true
		ttl := m.effectiveLeaseTTL(graceMin)
		reason := action
		if action == "auto-promote" {
			reason = "auto_failover"
		}
		grant, deadline, err := m.acquireArbiterLeaseBounded(context.Background(), epoch, ttl, reason, policyVer)
		if err != nil {
			return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		if grant.Epoch > epoch {
			epoch = grant.Epoch
		}
		promotedDeadline = deadline
	} else if action == "auto-promote" {
		var err error
		if epoch, err = m.voteToTakeOver(context.Background(), epoch, policyVer); err != nil {
			return HALease{}, nil, err
		}
	}

	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}

	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	if m.srv != nil {
		m.srv.haWriteMu.Lock()
		defer m.srv.haWriteMu.Unlock()
	}
	m.mu.Lock()
	// Re-check receipt, role, epoch, load gate, and policy immediately before commit.
	if m.restarting || m.configLost || m.role != "standby" || m.cfg.Lease.Epoch != curEpoch || m.bootLoadErr != "" {
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errHASwitchChanged
	}
	if action == "auto-promote" && (!m.autoEligible || m.policyVersion != policyVer || policyVer == 0 || m.cfg.GraceMin <= 0) {
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errHAPolicyRevoked
	}
	if err := m.receiptMatchesLocked(m.installed, action, opID, ownerID, expectedSnapEpoch, expectedSnapSeq, expectedSnapSHA, doubtDrafts); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, err
	}
	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		m.mu.Unlock()
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}
	if err := m.useKeysLocked(); err != nil {
		if keysVersion != "" {
			m.mu.Unlock()
			if !promotedDeadline.IsZero() {
				_ = m.releaseArbiterLease(context.Background(), epoch)
			}
			return HALease{}, nil, err
		}
		log.Printf("ha: taking over without all API keys, enter them again: %v", err)
	}

	now := m.now()
	m.cancelActiveStandbyPullLocked()
	cfg, prevInstalled := m.cfg, m.installed
	m.primaryDownSince = time.Time{}
	m.role = "primary"
	m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
	m.cfg.PersistedRole = "primary"
	m.cfg.Pending = nil
	m.installed = nil // single-use receipt consumed atomically with commit
	m.autoFailedSnapSHA = ""
	m.autoWaitReason = ""
	m.startWritingLocked()
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    holderName,
		HolderID:  "primary",
		HolderURL: holderURL,
		Fenced:    false,
		UpdatedAt: now,
	}
	if !promotedDeadline.IsZero() {
		m.setLeaseDeadlineLocked(promotedDeadline)
	}
	m.cfg.LastTransition = &HATransition{
		Epoch:       epoch,
		Action:      action,
		OpID:        opID,
		Holder:      holderName,
		Stage:       "committed",
		CommittedAt: now,
	}
	m.lastOp = &HALastOp{
		ID:         opID,
		Action:     action,
		State:      "done",
		Warnings:   append([]string(nil), instWarnings...),
		FinishedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.installed = "standby", cfg, prevInstalled
		err = errors.Join(err, m.saveLocalStateLocked())
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, fmt.Errorf("persist promoted primary lease: %w", err)
	}
	lease := m.cfg.Lease
	m.mu.Unlock()
	m.watch.lap("start")
	if t, _ := m.watch.end(); len(t.Steps) > 0 {
		m.keepTiming(action, t, false, nil)
	}
	m.wakeLeaseLoop()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return lease, instWarnings, nil
}

// waitStandbyInstalledAfterExec polls the standby with a fresh claim
// (continue_op_id=opID) until it returns from its install restart and reports
// a matching, unexpired receipt, or until the fixed restart deadline elapses.
func (m *haManager) waitStandbyInstalledAfterExec(ctx context.Context, standby WarmStandby, savedHub, opID, action string, snapEpoch, snapSeq uint64, snapSHA string) (haSwitchState, error) {
	deadline := time.Now().Add(m.effectiveRestartWaitDeadline())
	var lastErr error
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			if lastErr != nil {
				return haSwitchState{}, fmt.Errorf("standby did not return within restart deadline: %w", lastErr)
			}
			return haSwitchState{}, errors.New("standby did not return within restart deadline")
		}
		pctx, cancel := context.WithTimeout(ctx, min(2*time.Second, rem))
		peer, err := m.claimStandbyWithOpts(pctx, standby, haClaimOpts{
			ContinueOpID: opID,
			PrimaryEpoch: snapEpoch,
		})
		cancel()
		if err != nil {
			if errors.Is(err, errHAStateUnknown) || errors.Is(err, errHAPeerTooOld) {
				return peer, err
			}
			var statusErr haPeerStatusError
			if errors.As(err, &statusErr) && statusErr.code != http.StatusServiceUnavailable && statusErr.code < 500 {
				return peer, err
			}
			lastErr = err
			if sleepErr := sleepCtx(ctx, min(100*time.Millisecond, time.Until(deadline))); sleepErr != nil {
				return haSwitchState{}, sleepErr
			}
			continue
		}
		if savedHub != "" && peer.Hub != savedHub {
			return peer, fmt.Errorf("%w: standby identity changed (%q != %q)", errHAStateUnknown, peer.Hub, savedHub)
		}
		if peer.Role != "standby" {
			return peer, fmt.Errorf("standby returned in role %q instead of standby", peer.Role)
		}
		if peer.BootLoadError != "" {
			return peer, fmt.Errorf("standby failed to load installed database: %s", peer.BootLoadError)
		}
		if peer.Installed == nil {
			return peer, errors.New("standby returned without an installed snapshot receipt")
		}
		if peer.Installed.State != "installed" || peer.Installed.OpID != opID || peer.Installed.Action != action ||
			peer.Installed.Epoch != snapEpoch || peer.Installed.Seq != snapSeq ||
			!strings.EqualFold(peer.Installed.SHA256, strings.TrimSpace(snapSHA)) || peer.Installed.DoubtDrafts {
			return peer, fmt.Errorf("standby installed receipt mismatch (op=%q sha=%s seq=%d epoch=%d)",
				peer.Installed.OpID, peer.Installed.SHA256, peer.Installed.Seq, peer.Installed.Epoch)
		}
		return peer, nil
	}
}

// reconcileUncertainPromote settles a fenced primary whose promote outcome is
// unknown (Pending.Stage == "promote_sent" or "promote_uncertain", or after a
// cancelled/failed install). It verifies peer.Hub == savedHub and readable
// state before trusting "never wrote", never marks a stepped-down standby as
// writing, and never resumes on a timer or arbiter/votes alone.
func (m *haManager) reconcileUncertainPromote(ctx context.Context, standby WarmStandby, action, opID string, pendingEpoch uint64, step int, cause error) (HAStatusResponse, error) {
	savedHub := standby.HubID
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), haUndoTimeout)
	defer cancel()
	peer, err := m.claimStandbyWithOpts(uctx, standby, haClaimOpts{
		SettleOpID: opID,
	})
	if err != nil {
		peerRole := ""
		if peer.Role == "unknown" || errors.Is(err, errHAStateUnknown) {
			peerRole = "unknown"
		}
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, peerRole, errors.Join(cause, err))
	}
	if savedHub != "" && peer.Hub != savedHub {
		mismatchErr := fmt.Errorf("standby identity changed (%q != %q): cannot verify whether the previous standby promoted", peer.Hub, savedHub)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "unknown", errors.Join(cause, mismatchErr))
	}
	if peer.Role == "primary" {
		st, ferr := m.finishPromotionWithWarnings(uctx, standby, action, opID, max(pendingEpoch, peer.Epoch), 0, peer.Warnings)
		if ferr == nil && step < 3 && cause != nil {
			ferr = fmt.Errorf("%s has taken over without the last changes: %w", standby.Name, cause)
		}
		return st, ferr
	}
	// Rule 2: A higher epoch or matching committed opID on a standby means it
	// may have accepted writes and later stepped down — do NOT show it as
	// writing, and do NOT resume primary with old data.
	if peer.Epoch >= pendingEpoch || (opID != "" && peer.SettledOpID == opID) {
		steppedDownErr := fmt.Errorf("%s may have promoted (epoch=%d settled_op=%q) and later stepped down: pull back from standby before writing", standby.Name, peer.Epoch, peer.SettledOpID)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "standby", errors.Join(cause, steppedDownErr))
	}
	// Standby provably never promoted and claimSwitch durably voided Installed.
	// Re-acquire writes only through the normal claim + lease/vote path.
	if err := m.takeWritesAgain(uctx, peer.ID, standby, pendingEpoch, cause); err != nil {
		return m.Status(), err
	}
	return m.Status(), cause
}

func (m *haManager) stayUncertainWithOp(action, opID string, standby WarmStandby, step int, peer string, cause error) error {
	m.mu.Lock()
	m.failover.State, m.failover.Action, m.failover.OpID, m.failover.TargetID, m.failover.Step = "uncertain", action, opID, standby.ID, step
	m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = peer, cause.Error(), m.now()
	if opID != "" {
		m.lastOp = &HALastOp{ID: opID, Action: action, State: "uncertain", Error: cause.Error(), FinishedAt: m.now()}
		_ = m.saveLocalStateLocked()
	}
	m.mu.Unlock()
	return fmt.Errorf("%w: %w", errHAUncertainState, cause)
}

// settleUncertainPromoteOnce reconciles a fenced primary stuck in promote_sent
// or promote_uncertain once the standby becomes reachable again.
func (m *haManager) settleUncertainPromoteOnce(ctx context.Context) {
	if m == nil || m.opts.Standby {
		return
	}
	m.mu.RLock()
	role := m.role
	pending := m.cfg.Pending
	active := m.activeWarmLocked()
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()
	if role != "fenced" || pending == nil || active == nil {
		return
	}
	if pending.Stage != "promote_sent" && pending.Stage != "promote_uncertain" {
		return
	}
	if !m.switchMu.TryLock() {
		return
	}
	defer m.switchMu.Unlock()

	// Re-check under switchMu.
	m.mu.RLock()
	if m.role != "fenced" || m.cfg.Pending == nil || (m.cfg.Pending.Stage != "promote_sent" && m.cfg.Pending.Stage != "promote_uncertain") {
		m.mu.RUnlock()
		return
	}
	pCopy := *m.cfg.Pending
	if cur := m.activeWarmLocked(); cur != nil {
		standby = *cur
	}
	m.mu.RUnlock()

	_, err := m.reconcileUncertainPromote(ctx, standby, pCopy.Action, pCopy.OpID, pCopy.Epoch, 3, nil)
	if err != nil {
		log.Printf("ha: settle uncertain promotion (%s): %v", pCopy.OpID, err)
	}
}

// resumeInstalledFailback runs on primary startup (or immediately after
// in-process install in unit tests) when Pending.Stage == "failback_installed".
// It verifies local state + router (no re-pull loop!), claims the standby fresh,
// checks Role=="standby", Epoch, Latest, Hub, and HandoverOpID, and opens writes
// only when all match. On receipt expiry or local failure, it voids ONLY
// Installed and KEEPS Pending, undoing if standby still matches or staying
// fenced/uncertain with existing pull-back entries.
func (m *haManager) resumeInstalledFailback(ctx context.Context) error {
	if m == nil || m.opts.Standby {
		return nil
	}
	m.mu.RLock()
	role := m.role
	pending := m.cfg.Pending
	active := m.activeWarmLocked()
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()
	if role != "fenced" || pending == nil || pending.Stage != "failback_installed" || active == nil {
		return nil
	}
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	return m.resumeInstalledFailbackLocked(ctx, standby)
}

func (m *haManager) resumeInstalledFailbackLocked(ctx context.Context, standby WarmStandby) error {
	m.mu.RLock()
	if m.role != "fenced" || m.cfg.Pending == nil || m.cfg.Pending.Stage != "failback_installed" {
		m.mu.RUnlock()
		return nil
	}
	pCopy := *m.cfg.Pending
	inst := m.cloneInstalledLocked()
	bootErr := m.bootLoadErr
	configLost := m.configLost
	savedHub := standby.HubID
	if inst != nil && inst.Source != "" {
		savedHub = inst.Source
	}
	m.mu.RUnlock()

	var localErr error
	switch {
	case configLost:
		localErr = errHAConfigLost
	case bootErr != "":
		localErr = fmt.Errorf("%w: %s", errHABootLoadFailed, bootErr)
	default:
		m.mu.RLock()
		localErr = m.receiptMatchesLocked(m.installed, "failback", pCopy.OpID, savedHub, pCopy.Epoch, pCopy.ExpectedSeq, pCopy.ExpectedSHA, false)
		m.mu.RUnlock()
	}

	var installedRouter HARouterStatus
	if localErr == nil {
		if rerr := m.restoreActiveRouter(&installedRouter, true); rerr != nil {
			m.rejectRouterSnapshot(rerr)
			localErr = fmt.Errorf("verify installed router after restart: %w", rerr)
		}
	}

	cctx, cancel := context.WithTimeout(ctx, haFailbackResumeDeadline)
	peer, claimErr := m.claimStandbyWithOpts(cctx, standby, haClaimOpts{SettleOpID: pCopy.OpID})
	cancel()

	standbyMatches := claimErr == nil &&
		peer.Role == "standby" &&
		peer.Epoch == pCopy.Epoch &&
		peer.Latest &&
		(savedHub == "" || peer.Hub == savedHub) &&
		(pCopy.OpID == "" || peer.HandoverOpID == pCopy.OpID)

	if localErr != nil {
		// Rule 3: void ONLY Installed and KEEP Pending.
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if standbyMatches {
			return m.undoFailback(ctx, standby, localErr)
		}
		peerRole := ""
		if claimErr == nil {
			peerRole = peer.Role
		} else if errors.Is(claimErr, errHAStateUnknown) || peer.Role == "unknown" {
			peerRole = "unknown"
		}
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, peerRole, errors.Join(localErr, claimErr))
	}

	if claimErr != nil {
		if errors.Is(claimErr, errHAStateUnknown) || peer.Role == "unknown" {
			return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown", claimErr)
		}
		return m.undoFailback(ctx, standby, claimErr)
	}

	if savedHub != "" && peer.Hub != savedHub {
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown",
			fmt.Errorf("standby identity changed (%q != %q) during failback", peer.Hub, savedHub))
	}

	if peer.Role == "primary" {
		// Standby is already writing on the verified machine: void receipt & clear pending.
		err := fmt.Errorf("%s is already primary at epoch %d", standby.Name, peer.Epoch)
		m.mu.Lock()
		now := m.now()
		m.installed = nil
		m.cfg.Pending = nil
		m.cfg.Lease = HALease{Epoch: peer.Epoch, Holder: standby.Name, HolderID: standby.ID, HolderURL: standby.URL, Fenced: true, UpdatedAt: now}
		m.failover = HAFailoverState{State: "standby", Action: "failback", OpID: pCopy.OpID, TargetID: standby.ID, Error: err.Error(), UpdatedAt: now}
		m.lastOp = &HALastOp{ID: pCopy.OpID, Action: "failback", State: "failed", Error: err.Error(), FinishedAt: now}
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return err
	}

	if !standbyMatches {
		// Rule 3: void ONLY Installed and KEEP Pending; show reason with existing pull-back entry.
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, peer.Role,
			fmt.Errorf("%s does not match failback handover (epoch=%d want=%d latest=%v op=%q want=%q)",
				standby.Name, peer.Epoch, pCopy.Epoch, peer.Latest, peer.HandoverOpID, pCopy.OpID))
	}

	// All checks passed: open writes via startWriting (acquiring arbiter/votes within claimUntil).
	pName := m.primaryName()
	var warnings []string
	if inst != nil {
		warnings = append([]string(nil), inst.Warnings...)
	}
	if _, err := m.startWriting(ctx, pCopy.Epoch, "failback", m.claimUntil(), func() error {
		if err := m.switchUnchanged(peer.ID, standby, "failback_installed")(); err != nil {
			return err
		}
		return m.receiptMatchesLocked(m.installed, "failback", pCopy.OpID, savedHub, pCopy.Epoch, pCopy.ExpectedSeq, pCopy.ExpectedSHA, false)
	}, func(epoch uint64) {
		now := m.now()
		m.routerStatus = installedRouter
		m.cfg.LastTransition = &HATransition{
			Epoch:       epoch,
			Action:      "failback",
			OpID:        pCopy.OpID,
			TargetID:    "primary",
			Holder:      pName,
			Stage:       "committed",
			CommittedAt: now,
		}
		m.lastOp = &HALastOp{
			ID:         pCopy.OpID,
			Action:     "failback",
			State:      "done",
			Warnings:   warnings,
			FinishedAt: now,
		}
		if !pCopy.StoppedAt.IsZero() {
			stoppedMS := max(1, now.Sub(pCopy.StoppedAt).Milliseconds())
			totalMS := max(stoppedMS, now.Sub(pCopy.StartedAt).Milliseconds())
			steps := append([]HASwitchStep(nil), pCopy.Steps...)
			steps = append(steps, HASwitchStep{Name: "restart_and_claim", MS: max(0, now.Sub(pCopy.StoppedAt).Milliseconds())})
			if m.timings == nil {
				m.timings = map[string]HASwitchTiming{}
			}
			m.timings["failback"] = HASwitchTiming{
				StartedAt: pCopy.StartedAt,
				TotalMS:   totalMS,
				StoppedMS: stoppedMS,
				Steps:     steps,
			}
		}
	}); err != nil {
		// Void ONLY Installed and KEEP Pending, then undo to standby.
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.undoFailback(ctx, standby, fmt.Errorf("step 3: %w", err))
	}

	reconnected, total := 0, 0
	if m.srv != nil {
		if m.srv.herdr != nil {
			reconnected = m.srv.herdr.OnlineRemoteCount()
		}
		if m.srv.auths != nil {
			total = m.srv.auths.machineCount()
		}
	}
	m.mu.Lock()
	m.failover = HAFailoverState{
		State:            "idle",
		Action:           "failback",
		OpID:             pCopy.OpID,
		FromName:         standby.Name,
		ToName:           pName,
		TargetID:         "primary",
		Step:             4,
		ReconnectedNodes: reconnected,
		TotalNodes:       total,
		Warnings:         warnings,
		UpdatedAt:        m.now(),
	}
	m.mu.Unlock()

	go m.PushHubCandidatesToNodes(context.Background())
	return nil
}

// installUnaskedTakeoverLocked runs Phase 1 (Install) for outage-promote or
// auto-promote: verifies candidate DB + doubts unsent drafts before rename,
// records State="installing", preserves pre-swap DB, swaps router + herd.db,
// publishes passive State="installed" (keeping role="standby", acquiring NO
// lease or vote!), and signals restart. Needs syncCommitMu.
func (m *haManager) installUnaskedTakeoverLocked(action, opID string, ttl time.Duration) (haInstallResponse, bool, error) {
	if opID == "" {
		opID = randomToken()
	}
	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAStateUnknown
	}
	if m.unpairedLocked() {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAUnpaired
	}
	if m.role != "standby" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHANotStandby
	}
	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	snapSeq := m.standbySyncSeq
	snapEpoch := m.standbySnapEpoch
	curEpoch := m.cfg.Lease.Epoch
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	foreign := ownerID != "" && snapSHA != "" && m.standbySnapFrom != ownerID
	m.mu.Unlock()

	if foreign {
		return haInstallResponse{}, false, errHAForeignSnap
	}
	if snapPath == "" || snapSHA == "" || snapEpoch == 0 || snapEpoch < curEpoch {
		return haInstallResponse{}, false, errHANoVerifiedSnap
	}
	if _, ok := m.verifyLocalStandbySnapshot(context.Background(), snapPath, snapSHA, true); !ok {
		return haInstallResponse{}, false, fmt.Errorf("%w: local standby snapshot failed on-disk digest check", errHASnapMismatch)
	}
	router, err := m.checkedRouterSnapshot(context.Background(), snapPath, snapEpoch, snapSeq)
	if err != nil {
		m.rejectRouterSnapshot(err)
		return haInstallResponse{}, false, err
	}
	if _, err := verifyInstallableDB(context.Background(), snapPath); err != nil {
		return haInstallResponse{}, false, fmt.Errorf("verify candidate herd.db before install: %w", err)
	}

	m.mu.Lock()
	m.cancelActiveStandbyPullLocked()
	m.installed = &HAInstalledReceipt{
		State:       "installing",
		OpID:        opID,
		Action:      action,
		Source:      ownerID,
		Epoch:       snapEpoch,
		Seq:         snapSeq,
		SHA256:      snapSHA,
		DoubtDrafts: true,
	}
	if action == "outage-promote" {
		m.autoFailedSnapSHA = ""
		m.autoWaitReason = ""
	}
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installing state: %w", err)
	}
	m.mu.Unlock()

	var (
		prevDBPath string
		warnings   []string
	)
	if m.srv != nil {
		prevDBPath, warnings, err = m.srv.installHASnapshotForRestart(snapPath, snapSHA, router, true, m.now())
		if err != nil {
			m.mu.Lock()
			m.installed = nil
			_ = m.saveLocalStateLocked()
			m.mu.Unlock()
			return haInstallResponse{}, false, fmt.Errorf("install standby snapshot: %w", err)
		}
	}

	nowWall := m.now()
	nowBoot := m.clock()
	if ttl <= 0 {
		ttl = m.effectiveReceiptTTL()
	}
	receipt := &HAInstalledReceipt{
		State:           "installed",
		OpID:            opID,
		Action:          action,
		Source:          ownerID,
		Epoch:           snapEpoch,
		Seq:             snapSeq,
		SHA256:          snapSHA,
		RouterDigest:    router.status.Digest,
		DoubtDrafts:     true,
		PrevDBPath:      prevDBPath,
		Warnings:        append([]string(nil), warnings...),
		InstalledAt:     nowWall,
		InstalledBootNS: int64(nowBoot),
		ExpiresAt:       nowWall.Add(ttl),
		ExpiresBootNS:   int64(nowBoot + ttl),
	}
	m.mu.Lock()
	m.installed = receipt
	m.routerStatus = router.status
	m.loadWarnings = append([]string(nil), warnings...)
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installed receipt: %w", err)
	}
	restarting := m.srv != nil && m.srv.haReexec != nil
	if restarting {
		m.restarting = true
	}
	m.mu.Unlock()

	return haInstallResponse{
		OK:           true,
		Restarting:   restarting,
		Installed:    true,
		OpID:         opID,
		InstalledSHA: snapSHA,
		InstalledSeq: snapSeq,
		Warnings:     warnings,
	}, restarting, nil
}
