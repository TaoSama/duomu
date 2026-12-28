package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errHALeaseLocked   = errors.New("standby holds active lease; fail back to primary first")
	errHAProbeFailed   = errors.New("standby probe unreachable")
	errHANeedCatchup   = errors.New("standby replication is lagging; run sync and recheck first")
	errHASwitchBusy    = errors.New("failover already in progress")
	errHANoWarmActive  = errors.New("no active warm standby configured")
	errHAColdNotWorker = errors.New("cold backup target must be a connected working machine")
	errHAColdOffline   = errors.New("selected cold backup machine is offline")
)

func (m *haManager) peerToken() string {
	if m.srv != nil {
		return m.srv.token
	}
	return ""
}

// ProbeStandby performs a direct primary-to-standby health probe against rawURL/api/ha/health.
// Cancellation of ctx immediately aborts the in-flight HTTP request.
func (m *haManager) ProbeStandby(ctx context.Context, rawURL string) (HAProbeResult, error) {
	cleanURL, err := normalizeHAURL(rawURL)
	if err != nil {
		return HAProbeResult{URL: rawURL, Error: err.Error()}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanURL+"/api/ha/health", nil)
	if err != nil {
		return HAProbeResult{URL: cleanURL, Error: err.Error()}, err
	}
	if tok := m.peerToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	started := time.Now()
	resp, err := m.httpClient.Do(req)
	elapsed := max(int64(1), time.Since(started).Milliseconds())
	if err != nil {
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: err.Error()}, fmt.Errorf("%w: %v", errHAProbeFailed, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("standby returned HTTP %d", resp.StatusCode)
		var eb struct{ Error string }
		if json.Unmarshal(body, &eb) == nil && eb.Error != "" {
			msg = eb.Error
		}
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: msg}, fmt.Errorf("%w: %s", errHAProbeFailed, msg)
	}
	var payload struct {
		OK         bool      `json:"ok"`
		Name       string    `json:"name"`
		Role       string    `json:"role"`
		Version    string    `json:"version"`
		SyncLagSec int       `json:"sync_lag_sec"`
		Epoch      uint64    `json:"epoch"`
		LastSyncAt time.Time `json:"last_sync_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || !payload.OK {
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: "invalid standby health payload"}, fmt.Errorf("%w: invalid standby health payload", errHAProbeFailed)
	}
	return HAProbeResult{
		OK:         true,
		Reachable:  true,
		URL:        cleanURL,
		Name:       payload.Name,
		Role:       payload.Role,
		Version:    payload.Version,
		LatencyMS:  elapsed,
		SyncLagSec: payload.SyncLagSec,
		Epoch:      payload.Epoch,
		LastSyncAt: payload.LastSyncAt,
	}, nil
}

// buildConsistentDBSnapshot creates an integrity-checked SQLite snapshot of herd.db.
func (m *haManager) buildConsistentDBSnapshot(ctx context.Context) ([]byte, error) {
	if m.db == nil {
		return nil, errors.New("database unavailable")
	}
	tmpDir, err := os.MkdirTemp("", "duomu-ha-snap-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	snapPath := filepath.Join(tmpDir, "herd.db")
	escaped := strings.ReplaceAll(snapPath, "'", "''")
	if _, err := m.db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return nil, fmt.Errorf("snapshot herd.db: %w", err)
	}
	if err := verifySQLiteQuickCheck(ctx, snapPath); err != nil {
		return nil, err
	}
	return os.ReadFile(snapPath)
}

func verifySQLiteQuickCheck(ctx context.Context, path string) error {
	sdb, err := sql.Open("sqlite", path)
	if err != nil {
		return fmt.Errorf("open snapshot: %w", err)
	}
	defer sdb.Close()
	var res string
	if err := sdb.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&res); err != nil {
		return fmt.Errorf("quick_check: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(res)) != "ok" {
		return fmt.Errorf("snapshot integrity check failed: %s", res)
	}
	return nil
}

// pushSnapshotToStandby pushes a consistent herd.db snapshot to a warm standby Hub.
func (m *haManager) pushSnapshotToStandby(ctx context.Context, standby WarmStandby, epoch uint64) (int64, int64, error) {
	data, err := m.buildConsistentDBSnapshot(ctx)
	if err != nil {
		return 0, 0, err
	}
	sum := sha256.Sum256(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, standby.URL+"/api/ha/sync/push", bytes.NewReader(data))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if tok := m.peerToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("X-Duomu-HA-Epoch", strconv.FormatUint(epoch, 10))
	req.Header.Set("X-Duomu-HA-SHA256", hex.EncodeToString(sum[:]))
	started := time.Now()
	resp, err := m.httpClient.Do(req)
	elapsed := max(int64(1), time.Since(started).Milliseconds())
	if err != nil {
		return elapsed, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return elapsed, 0, errors.New(eb.Error)
		}
		return elapsed, 0, fmt.Errorf("standby sync push returned HTTP %d", resp.StatusCode)
	}
	return elapsed, int64(len(data)), nil
}

// ReceiveSyncSnapshot persists an incoming snapshot on a standby Hub and verifies integrity.
func (m *haManager) ReceiveSyncSnapshot(ctx context.Context, epoch uint64, wantSHA string, data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, errors.New("empty snapshot payload")
	}
	if wantSHA != "" {
		got := sha256.Sum256(data)
		if !strings.EqualFold(hex.EncodeToString(got[:]), strings.TrimSpace(wantSHA)) {
			return 0, errors.New("snapshot checksum mismatch")
		}
	}
	m.mu.RLock()
	curEpoch := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	if epoch > 0 && epoch < curEpoch {
		return 0, fmt.Errorf("stale epoch %d < %d", epoch, curEpoch)
	}
	root := filepath.Join(m.dataDir, haStandbySubdir)
	target, err := resolveSafeSubpath(root, "herd.db.snap")
	if err != nil {
		return 0, err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return 0, err
	}
	if err := verifySQLiteQuickCheck(ctx, tmp); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	m.mu.Lock()
	m.standbySyncAt = m.now()
	m.standbySyncBytes = int64(len(data))
	m.standbySnapPath = target
	if epoch > m.cfg.Lease.Epoch {
		m.cfg.Lease.Epoch = epoch
		_ = m.saveConfigLocked()
	}
	m.mu.Unlock()
	return int64(len(data)), nil
}

// PromoteLocal transitions this standby instance into active primary holding the given epoch.
func (m *haManager) PromoteLocal(epoch uint64, holderName, holderURL string) (HALease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if epoch == 0 {
		epoch = m.cfg.Lease.Epoch + 1
	}
	if epoch < m.cfg.Lease.Epoch {
		return m.cfg.Lease, fmt.Errorf("stale promote epoch %d < %d", epoch, m.cfg.Lease.Epoch)
	}
	if holderName == "" {
		holderName = m.primaryName()
	}
	if holderURL == "" {
		holderURL = m.opts.AdvertiseURL
	}
	m.role = "primary"
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    holderName,
		HolderID:  "primary",
		HolderURL: holderURL,
		Fenced:    false,
		UpdatedAt: m.now(),
	}
	_ = m.saveConfigLocked()
	return m.cfg.Lease, nil
}

// DemoteLocal fences this Hub instance back into standby mode with the given epoch.
func (m *haManager) DemoteLocal(epoch uint64, newHolder string) (HALease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if epoch == 0 {
		epoch = m.cfg.Lease.Epoch + 1
	}
	if epoch < m.cfg.Lease.Epoch {
		return m.cfg.Lease, fmt.Errorf("stale demote epoch %d < %d", epoch, m.cfg.Lease.Epoch)
	}
	m.role = "standby"
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    newHolder,
		HolderID:  "primary",
		Fenced:    true,
		UpdatedAt: m.now(),
	}
	_ = m.saveConfigLocked()
	return m.cfg.Lease, nil
}

// AddWarmStandby probes (when enable=true) and adds a new warm standby entry.
func (m *haManager) AddWarmStandby(ctx context.Context, name, rawURL string, enable bool) (WarmStandby, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return WarmStandby{}, errors.New("standby name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	cleanURL, err := normalizeHAURL(rawURL)
	if err != nil {
		return WarmStandby{}, err
	}
	m.mu.RLock()
	if m.isLeaseHeldByStandbyLocked() && enable {
		m.mu.RUnlock()
		return WarmStandby{}, errHALeaseLocked
	}
	for _, s := range m.cfg.WarmStandbys {
		if strings.EqualFold(s.Name, name) {
			m.mu.RUnlock()
			return WarmStandby{}, fmt.Errorf("standby %q already exists", name)
		}
	}
	m.mu.RUnlock()

	probe, probeErr := m.ProbeStandby(ctx, cleanURL)
	if enable && (probeErr != nil || !probe.Reachable) {
		return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
	}

	now := m.now()
	ws := WarmStandby{
		ID:          newWarmStandbyID(),
		Name:        name,
		URL:         cleanURL,
		Reachable:   probe.Reachable,
		LatencyMS:   probe.LatencyMS,
		SyncLagSec:  probe.SyncLagSec,
		LastSyncAt:  probe.LastSyncAt,
		LastProbeAt: now,
		LastError:   probe.Error,
	}
	if ws.Reachable && ws.LastSyncAt.IsZero() {
		ws.LastSyncAt = now
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.isLeaseHeldByStandbyLocked() && enable {
		return WarmStandby{}, errHALeaseLocked
	}
	for _, s := range m.cfg.WarmStandbys {
		if strings.EqualFold(s.Name, name) {
			return WarmStandby{}, fmt.Errorf("standby %q already exists", name)
		}
	}
	m.cfg.WarmStandbys = append(m.cfg.WarmStandbys, ws)
	if enable {
		m.cfg.ActiveWarmID = ws.ID
	}
	if err := m.saveConfigLocked(); err != nil {
		return WarmStandby{}, err
	}
	return ws, nil
}

// UpdateWarmStandby edits a warm standby entry. Changing URL requires a passing live probe;
// leaving URL unchanged preserves its real reachability status.
func (m *haManager) UpdateWarmStandby(ctx context.Context, id, name, rawURL string) (WarmStandby, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return WarmStandby{}, errors.New("standby name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	cleanURL, err := normalizeHAURL(rawURL)
	if err != nil {
		return WarmStandby{}, err
	}

	m.mu.RLock()
	idx := m.findWarmLocked(id)
	if idx < 0 {
		m.mu.RUnlock()
		return WarmStandby{}, errors.New("warm standby not found")
	}
	existing := m.cfg.WarmStandbys[idx]
	if m.isLeaseHeldByStandbyLocked() && m.cfg.ActiveWarmID == id {
		m.mu.RUnlock()
		return WarmStandby{}, errHALeaseLocked
	}
	for _, s := range m.cfg.WarmStandbys {
		if s.ID != id && strings.EqualFold(s.Name, name) {
			m.mu.RUnlock()
			return WarmStandby{}, fmt.Errorf("standby %q already exists", name)
		}
	}
	urlChanged := existing.URL != cleanURL
	m.mu.RUnlock()

	updated := existing
	updated.Name = name
	updated.URL = cleanURL
	if urlChanged {
		probe, probeErr := m.ProbeStandby(ctx, cleanURL)
		if probeErr != nil || !probe.Reachable {
			return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
		}
		updated.Reachable = true
		updated.LatencyMS = probe.LatencyMS
		updated.SyncLagSec = probe.SyncLagSec
		updated.LastSyncAt = probe.LastSyncAt
		updated.LastProbeAt = m.now()
		updated.LastError = ""
	} else if !existing.Reachable {
		return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, existing.LastError)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	idx = m.findWarmLocked(id)
	if idx < 0 {
		return WarmStandby{}, errors.New("warm standby not found")
	}
	if m.isLeaseHeldByStandbyLocked() && m.cfg.ActiveWarmID == id {
		return WarmStandby{}, errHALeaseLocked
	}
	m.cfg.WarmStandbys[idx] = updated
	if err := m.saveConfigLocked(); err != nil {
		return WarmStandby{}, err
	}
	return updated, nil
}

// DeleteWarmStandby deletes a standby entry unless it currently holds the active lease.
func (m *haManager) DeleteWarmStandby(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.findWarmLocked(id)
	if idx < 0 {
		return errors.New("warm standby not found")
	}
	if m.isLeaseHeldByStandbyLocked() && m.cfg.ActiveWarmID == id {
		return errHALeaseLocked
	}
	m.cfg.WarmStandbys = append(m.cfg.WarmStandbys[:idx], m.cfg.WarmStandbys[idx+1:]...)
	if m.cfg.ActiveWarmID == id {
		m.cfg.ActiveWarmID = ""
	}
	return m.saveConfigLocked()
}

// SetActiveWarmStandby selects an existing warm standby (or "" to disable warm standby).
func (m *haManager) SetActiveWarmStandby(ctx context.Context, id string) error {
	m.mu.Lock()
	if m.isLeaseHeldByStandbyLocked() {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	if id == "" {
		m.cfg.ActiveWarmID = ""
		err := m.saveConfigLocked()
		m.mu.Unlock()
		return err
	}
	idx := m.findWarmLocked(id)
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("warm standby not found")
	}
	target := m.cfg.WarmStandbys[idx]
	m.mu.Unlock()

	probe, err := m.ProbeStandby(ctx, target.URL)
	if err != nil || !probe.Reachable {
		return fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.isLeaseHeldByStandbyLocked() {
		return errHALeaseLocked
	}
	idx = m.findWarmLocked(id)
	if idx < 0 {
		return errors.New("warm standby not found")
	}
	now := m.now()
	m.cfg.WarmStandbys[idx].Reachable = true
	m.cfg.WarmStandbys[idx].LatencyMS = probe.LatencyMS
	m.cfg.WarmStandbys[idx].SyncLagSec = probe.SyncLagSec
	m.cfg.WarmStandbys[idx].LastProbeAt = now
	m.cfg.WarmStandbys[idx].LastError = ""
	if !probe.LastSyncAt.IsZero() {
		m.cfg.WarmStandbys[idx].LastSyncAt = probe.LastSyncAt
	} else {
		m.cfg.WarmStandbys[idx].LastSyncAt = now
	}
	m.cfg.ActiveWarmID = id
	return m.saveConfigLocked()
}

// SetGraceMin configures the auto-failover grace period (0, 5, 10, 15 minutes).
func (m *haManager) SetGraceMin(min int) error {
	if !isValidGraceMin(min) {
		return errors.New("grace_min must be 0, 5, 10, or 15")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.GraceMin = min
	return m.saveConfigLocked()
}

// HealthCheck probes the active warm standby and triggers immediate snapshot catchup if lagging.
func (m *haManager) HealthCheck(ctx context.Context) (HAStatusResponse, error) {
	m.mu.RLock()
	active := m.activeWarmLocked()
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	epoch := m.cfg.Lease.Epoch
	onStandby := m.isLeaseHeldByStandbyLocked()
	m.mu.RUnlock()

	if active == nil {
		return m.Status(), errHANoWarmActive
	}

	probe, probeErr := m.ProbeStandby(ctx, standby.URL)
	now := m.now()
	if probeErr != nil || !probe.Reachable {
		m.mu.Lock()
		if idx := m.findWarmLocked(standby.ID); idx >= 0 {
			m.cfg.WarmStandbys[idx].Reachable = false
			m.cfg.WarmStandbys[idx].LastProbeAt = now
			m.cfg.WarmStandbys[idx].LastError = probe.Error
			_ = m.saveConfigLocked()
		}
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
	}

	needCatchup := !onStandby && (standby.SyncLagSec > haLagThresholdSec || probe.SyncLagSec > haLagThresholdSec || !standby.Reachable)
	latMS := probe.LatencyMS
	lagSec := probe.SyncLagSec
	syncAt := probe.LastSyncAt
	if needCatchup {
		pushMS, _, pushErr := m.pushSnapshotToStandby(ctx, standby, epoch)
		if pushErr != nil {
			return m.Status(), fmt.Errorf("catchup sync failed: %w", pushErr)
		}
		latMS = pushMS
		lagSec = 1
		syncAt = now
	} else if syncAt.IsZero() {
		syncAt = now
	}

	m.mu.Lock()
	if idx := m.findWarmLocked(standby.ID); idx >= 0 {
		m.cfg.WarmStandbys[idx].Reachable = true
		m.cfg.WarmStandbys[idx].LatencyMS = latMS
		m.cfg.WarmStandbys[idx].SyncLagSec = lagSec
		m.cfg.WarmStandbys[idx].LastSyncAt = syncAt
		m.cfg.WarmStandbys[idx].LastProbeAt = now
		m.cfg.WarmStandbys[idx].LastError = ""
		_ = m.saveConfigLocked()
	}
	if !onStandby && m.failover.State == "lagging" && lagSec <= haLagThresholdSec {
		m.failover.State = "idle"
	}
	m.mu.Unlock()
	return m.Status(), nil
}

// TriggerFailover executes a 4-step split-brain-safe failover ("drill", "failback", or "promote").
func (m *haManager) TriggerFailover(ctx context.Context, action string) (HAStatusResponse, error) {
	action = strings.TrimSpace(strings.ToLower(action))
	if action != "drill" && action != "failback" && action != "promote" {
		return m.Status(), errors.New("action must be drill, failback, or promote")
	}

	m.mu.Lock()
	if m.failover.State == "switching" {
		m.mu.Unlock()
		return m.Status(), errHASwitchBusy
	}
	active := m.activeWarmLocked()
	if active == nil {
		m.mu.Unlock()
		return m.Status(), errHANoWarmActive
	}
	standby := *active
	pName := m.primaryName()
	onStandby := m.isLeaseHeldByStandbyLocked()

	if action == "drill" {
		if onStandby {
			m.mu.Unlock()
			return m.Status(), errors.New("already running on standby")
		}
		if !standby.Reachable || standby.SyncLagSec > haLagThresholdSec {
			m.mu.Unlock()
			return m.Status(), errHANeedCatchup
		}
	}
	if action == "failback" && !onStandby {
		m.mu.Unlock()
		return m.Status(), errors.New("already running on primary")
	}

	fromName, toName := pName, standby.Name
	if action == "failback" {
		fromName, toName = standby.Name, pName
	}
	nextEpoch := m.cfg.Lease.Epoch + 1
	now := m.now()
	m.failover = HAFailoverState{
		State:     "switching",
		Action:    action,
		FromName:  fromName,
		ToName:    toName,
		TargetID:  standby.ID,
		Step:      1,
		StartedAt: now,
		UpdatedAt: now,
	}
	stepDelay := m.stepDelay
	m.mu.Unlock()

	waitStep := func() {
		if stepDelay > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(stepDelay):
			}
		}
	}

	failReset := func(err error) (HAStatusResponse, error) {
		m.mu.Lock()
		if onStandby {
			m.failover = HAFailoverState{State: "standby", Error: err.Error(), UpdatedAt: m.now()}
		} else {
			m.failover = HAFailoverState{State: "idle", Error: err.Error(), UpdatedAt: m.now()}
		}
		m.mu.Unlock()
		return m.Status(), err
	}

	// Step 1: Fence old active hub & prepare lease handover
	waitStep()
	if action == "drill" || action == "promote" {
		m.mu.Lock()
		m.role = "fenced"
		m.cfg.Lease.Fenced = true
		m.failover.Step = 2
		m.failover.UpdatedAt = m.now()
		m.mu.Unlock()

		// Step 2: Push latest consistent snapshot to standby
		waitStep()
		pushMS, _, err := m.pushSnapshotToStandby(ctx, standby, nextEpoch)
		if err != nil {
			m.mu.Lock()
			m.role = "primary"
			m.cfg.Lease.Fenced = false
			m.mu.Unlock()
			return failReset(fmt.Errorf("step 2 snapshot push: %w", err))
		}

		// Step 3: Promote standby with epoch + 1
		m.mu.Lock()
		m.failover.Step = 3
		m.failover.UpdatedAt = m.now()
		m.mu.Unlock()
		waitStep()
		if err := m.callPeerJSON(ctx, standby.URL+"/api/ha/promote", map[string]any{
			"epoch":      nextEpoch,
			"holder":     standby.Name,
			"holder_url": standby.URL,
		}); err != nil {
			m.mu.Lock()
			m.role = "primary"
			m.cfg.Lease.Fenced = false
			m.mu.Unlock()
			return failReset(fmt.Errorf("step 3 promote standby: %w", err))
		}

		// Step 4: Count connected working nodes and finalize lease on standby
		onlineNodes := m.countOnlineWorkingMachines()
		m.mu.Lock()
		m.failover.Step = 4
		m.failover.TotalNodes = onlineNodes
		m.failover.ReconnectedNodes = onlineNodes
		m.failover.UpdatedAt = m.now()
		m.mu.Unlock()
		waitStep()

		m.mu.Lock()
		m.role = "fenced"
		m.cfg.Lease = HALease{
			Epoch:     nextEpoch,
			Holder:    standby.Name,
			HolderID:  standby.ID,
			HolderURL: standby.URL,
			Fenced:    false,
			UpdatedAt: m.now(),
		}
		if idx := m.findWarmLocked(standby.ID); idx >= 0 {
			m.cfg.WarmStandbys[idx].Reachable = true
			m.cfg.WarmStandbys[idx].LatencyMS = pushMS
			m.cfg.WarmStandbys[idx].SyncLagSec = 0
			m.cfg.WarmStandbys[idx].LastSyncAt = m.now()
		}
		m.failover = HAFailoverState{
			State:            "standby",
			Action:           action,
			FromName:         fromName,
			ToName:           toName,
			TargetID:         standby.ID,
			Step:             4,
			ReconnectedNodes: onlineNodes,
			TotalNodes:       onlineNodes,
			UpdatedAt:        m.now(),
		}
		_ = m.saveConfigLocked()
		m.mu.Unlock()
		return m.Status(), nil
	}

	// action == "failback" (standby -> primary)
	// Step 1: Demote & fence standby
	if err := m.callPeerJSON(ctx, standby.URL+"/api/ha/demote", map[string]any{
		"epoch":  nextEpoch,
		"holder": pName,
	}); err != nil {
		return failReset(fmt.Errorf("step 1 demote standby: %w", err))
	}
	m.mu.Lock()
	m.failover.Step = 2
	m.failover.UpdatedAt = m.now()
	m.mu.Unlock()
	waitStep()

	// Step 2: Verify local DB integrity & re-sync baseline
	if _, err := m.buildConsistentDBSnapshot(ctx); err != nil {
		return failReset(fmt.Errorf("step 2 verify primary db: %w", err))
	}
	m.mu.Lock()
	m.failover.Step = 3
	m.failover.UpdatedAt = m.now()
	m.mu.Unlock()
	waitStep()

	// Step 3 & 4: Reclaim primary lease & count nodes
	onlineNodes := m.countOnlineWorkingMachines()
	m.mu.Lock()
	m.failover.Step = 4
	m.failover.TotalNodes = onlineNodes
	m.failover.ReconnectedNodes = onlineNodes
	m.failover.UpdatedAt = m.now()
	m.mu.Unlock()
	waitStep()

	m.mu.Lock()
	m.role = "primary"
	m.cfg.Lease = HALease{
		Epoch:     nextEpoch,
		Holder:    pName,
		HolderID:  "primary",
		HolderURL: m.primaryURL(),
		Fenced:    false,
		UpdatedAt: m.now(),
	}
	m.failover = HAFailoverState{
		State:            "idle",
		Action:           action,
		FromName:         fromName,
		ToName:           toName,
		TargetID:         "primary",
		Step:             4,
		ReconnectedNodes: onlineNodes,
		TotalNodes:       onlineNodes,
		UpdatedAt:        m.now(),
	}
	_ = m.saveConfigLocked()
	m.mu.Unlock()
	return m.Status(), nil
}

func (m *haManager) callPeerJSON(ctx context.Context, endpoint string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := m.peerToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var eb struct{ Error string }
		if json.Unmarshal(body, &eb) == nil && eb.Error != "" {
			return errors.New(eb.Error)
		}
		return fmt.Errorf("peer %s returned HTTP %d", endpoint, resp.StatusCode)
	}
	return nil
}

func (m *haManager) countOnlineWorkingMachines() int {
	n := 0
	for _, mc := range m.workingMachinesSnapshot() {
		if mc.Online {
			n++
		}
	}
	return n
}

// ConfigureColdBackup sets the cold backup target working machine and schedule ("daily"|"weekly").
// Historical ColdHistory[machineID].LastOKAt is preserved across schedule changes.
func (m *haManager) ConfigureColdBackup(machineID, schedule string) (HAStatusResponse, error) {
	machineID = strings.TrimSpace(machineID)
	schedule = strings.TrimSpace(strings.ToLower(schedule))
	if schedule == "" {
		m.mu.RLock()
		schedule = m.cfg.ColdSchedule
		m.mu.RUnlock()
		if schedule == "" {
			schedule = "daily"
		}
	}
	if schedule != "daily" && schedule != "weekly" {
		return m.Status(), errors.New("cold schedule must be daily or weekly")
	}
	if machineID != "" && !m.isWorkingMachineID(machineID) {
		return m.Status(), errHAColdNotWorker
	}

	m.mu.Lock()
	if machineID != "" && m.isWarmStandbyIDLocked(machineID) {
		m.mu.Unlock()
		return m.Status(), errHAColdNotWorker
	}
	m.cfg.ColdMachineID = machineID
	m.cfg.ColdSchedule = schedule
	if m.cfg.ColdHistory == nil {
		m.cfg.ColdHistory = map[string]ColdRecord{}
	}
	err := m.saveConfigLocked()
	m.mu.Unlock()
	return m.Status(), err
}

// TriggerColdSnapshot creates a consistent herd.db snapshot and pushes it over the node tunnel
// to the selected cold backup working machine (~/.duomu-cold-backup/).
func (m *haManager) TriggerColdSnapshot(ctx context.Context) (HAStatusResponse, error) {
	m.mu.RLock()
	coldID := m.cfg.ColdMachineID
	m.mu.RUnlock()
	if coldID == "" {
		return m.Status(), errors.New("cold backup is disabled")
	}
	if !m.isWorkingMachineID(coldID) {
		return m.Status(), errHAColdNotWorker
	}
	if m.srv == nil || m.srv.herdr == nil {
		return m.Status(), errHAColdOffline
	}
	client, err := m.srv.herdr.Client(coldID)
	if err != nil {
		return m.Status(), errHAColdOffline
	}
	snapBytes, err := m.buildConsistentDBSnapshot(ctx)
	if err != nil {
		return m.Status(), err
	}
	sum := sha256.Sum256(snapBytes)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+nodeHAColdSnapshotPath, bytes.NewReader(snapBytes))
	if err != nil {
		return m.Status(), err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Duomu-HA-SHA256", hex.EncodeToString(sum[:]))
	req.Header.Set("X-Duomu-HA-Primary", m.primaryName())
	resp, err := client.Do(req)
	if err != nil {
		return m.Status(), fmt.Errorf("push cold snapshot: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if resp.StatusCode != http.StatusOK {
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return m.Status(), errors.New(eb.Error)
		}
		return m.Status(), fmt.Errorf("node cold snapshot returned HTTP %d", resp.StatusCode)
	}
	var out struct {
		OK        bool   `json:"ok"`
		Path      string `json:"path"`
		SizeBytes int64  `json:"size_bytes"`
		FreeGB    int64  `json:"free_gb"`
	}
	_ = json.Unmarshal(body, &out)
	sizeBytes := out.SizeBytes
	if sizeBytes <= 0 {
		sizeBytes = int64(len(snapBytes))
	}

	now := m.now()
	m.mu.Lock()
	if m.cfg.ColdHistory == nil {
		m.cfg.ColdHistory = map[string]ColdRecord{}
	}
	m.cfg.ColdHistory[coldID] = ColdRecord{
		LastOKAt:  now,
		SizeBytes: sizeBytes,
		Path:      out.Path,
	}
	if out.FreeGB > 0 {
		st := m.nodeStats[coldID]
		st.FreeGB = out.FreeGB
		st.CheckedAt = now
		m.nodeStats[coldID] = st
	}
	err = m.saveConfigLocked()
	m.mu.Unlock()
	return m.Status(), err
}

// RefreshNodeLatencies pings every currently online working node in parallel (bounded)
// to record live RTT in milliseconds and available disk space in GB.
func (m *haManager) RefreshNodeLatencies(ctx context.Context) {
	if m.srv == nil || m.srv.herdr == nil {
		return
	}
	machines := m.srv.herdr.Machines()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, mc := range machines {
		if mc.Local || mc.ID == "" || !mc.Online || mc.client == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(mc Machine) {
			defer wg.Done()
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(pctx, http.MethodGet, "http://node"+nodePingPath, nil)
			if err != nil {
				return
			}
			started := time.Now()
			resp, err := mc.client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			elapsed := max(int64(1), time.Since(started).Milliseconds())
			var out struct {
				FreeGB int64 `json:"free_gb"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
			m.mu.Lock()
			m.nodeStats[mc.ID] = nodeLatencyStat{
				LatencyMS: elapsed,
				FreeGB:    out.FreeGB,
				CheckedAt: m.now(),
			}
			m.mu.Unlock()
		}(mc)
	}
	wg.Wait()
}

// Run drives background HA latency polling, standby sync, and scheduled cold snapshots.
func (m *haManager) Run(ctx context.Context) {
	if m == nil {
		return
	}
	if m.opts.Standby {
		m.runStandbyLoop(ctx)
		return
	}
	// Initial lightweight node latency pass
	go m.RefreshNodeLatencies(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RefreshNodeLatencies(ctx)
			m.mu.RLock()
			active := m.activeWarmLocked()
			role := m.role
			switching := m.failover.State == "switching"
			coldID := m.cfg.ColdMachineID
			coldSched := m.cfg.ColdSchedule
			coldRec := m.cfg.ColdHistory[coldID]
			m.mu.RUnlock()

			if role == "primary" && !switching && active != nil {
				pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				probe, err := m.ProbeStandby(pctx, active.URL)
				cancel()
				now := m.now()
				m.mu.Lock()
				if idx := m.findWarmLocked(active.ID); idx >= 0 {
					m.cfg.WarmStandbys[idx].Reachable = err == nil && probe.Reachable
					m.cfg.WarmStandbys[idx].LatencyMS = probe.LatencyMS
					m.cfg.WarmStandbys[idx].LastProbeAt = now
					if err == nil && probe.Reachable {
						m.cfg.WarmStandbys[idx].SyncLagSec = probe.SyncLagSec
						if !probe.LastSyncAt.IsZero() {
							m.cfg.WarmStandbys[idx].LastSyncAt = probe.LastSyncAt
						}
						m.cfg.WarmStandbys[idx].LastError = ""
					} else {
						m.cfg.WarmStandbys[idx].LastError = probe.Error
					}
				}
				m.mu.Unlock()
			}

			if role == "primary" && !switching && coldID != "" && !coldRec.LastOKAt.IsZero() && isColdRecordOverdue(coldRec, coldSched, m.now()) {
				sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				if _, err := m.TriggerColdSnapshot(sctx); err != nil && !errors.Is(err, errHAColdOffline) {
					log.Printf("ha: scheduled cold snapshot failed: %v", err)
				}
				cancel()
			}
		}
	}
}

func (m *haManager) runStandbyLoop(ctx context.Context) {
	if strings.TrimSpace(m.opts.PrimaryURL) == "" {
		return
	}
	primaryURL, err := normalizeHAURL(m.opts.PrimaryURL)
	if err != nil {
		log.Printf("ha standby: invalid primary URL %q: %v", m.opts.PrimaryURL, err)
		return
	}
	pullOnce := func() {
		m.mu.RLock()
		role := m.role
		m.mu.RUnlock()
		if role != "standby" {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(pctx, http.MethodGet, primaryURL+"/api/ha/sync/snapshot", nil)
		if err != nil {
			return
		}
		if tok := m.peerToken(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := m.httpClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
		if err != nil || len(data) == 0 {
			return
		}
		ep, _ := strconv.ParseUint(resp.Header.Get("X-Duomu-HA-Epoch"), 10, 64)
		sha := resp.Header.Get("X-Duomu-HA-SHA256")
		if _, err := m.ReceiveSyncSnapshot(pctx, ep, sha, data); err != nil {
			log.Printf("ha standby: pull snapshot failed: %v", err)
		}
	}
	pullOnce()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pullOnce()
		}
	}
}
