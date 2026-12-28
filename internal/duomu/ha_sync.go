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
	errHALeaseLocked    = errors.New("standby holds active lease; fail back to primary first")
	errHAProbeFailed    = errors.New("standby probe unreachable")
	errHANeedCatchup    = errors.New("standby replication is not caught up; run sync and recheck first")
	errHASwitchBusy     = errors.New("failover already in progress")
	errHANoWarmActive   = errors.New("no active warm standby configured")
	errHAColdNotWorker  = errors.New("cold backup target must be a connected working machine")
	errHAColdOffline    = errors.New("selected cold backup machine is offline")
	errHAStaleConfig    = errors.New("HA configuration changed concurrently; retry")
	errHAUncertainState = errors.New("failover outcome uncertain; primary remains fenced until peer state is confirmed")
	errHANoVerifiedSnap = errors.New("standby has no verified snapshot on disk")
)

const haPeerTokenHeader = "X-Duomu-HA-Token"

func (m *haManager) peerTokenFor(ws WarmStandby) string {
	if strings.TrimSpace(ws.PeerToken) != "" {
		return strings.TrimSpace(ws.PeerToken)
	}
	return m.PeerToken()
}

// ProbeStandby performs a direct primary-to-standby reachability probe against
// rawURL/api/ha/probe. It NEVER sends the primary's master token or any HA peer
// credential to unconfirmed URLs, and enforces HTTPS for non-loopback hosts.
func (m *haManager) ProbeStandby(ctx context.Context, rawURL string) (HAProbeResult, error) {
	cleanURL, err := m.normalizeRemoteHAURL(rawURL)
	if err != nil {
		return HAProbeResult{URL: rawURL, Error: err.Error()}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanURL+"/api/ha/probe", nil)
	if err != nil {
		return HAProbeResult{URL: cleanURL, Error: err.Error()}, err
	}
	started := time.Now()
	resp, err := m.httpClient.Do(req)
	elapsed := max(int64(1), time.Since(started).Milliseconds())
	if err != nil {
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: err.Error()}, fmt.Errorf("%w: %v", errHAProbeFailed, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("standby returned HTTP %d", resp.StatusCode)
		var eb struct{ Error string }
		if json.Unmarshal(body, &eb) == nil && eb.Error != "" {
			msg = eb.Error
		}
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: msg}, fmt.Errorf("%w: %s", errHAProbeFailed, msg)
	}
	var payload struct {
		OK       bool   `json:"ok"`
		Ready    bool   `json:"ready"`
		Role     string `json:"role"`
		Version  string `json:"version"`
		Protocol string `json:"protocol"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || !payload.OK || !payload.Ready {
		return HAProbeResult{URL: cleanURL, Reachable: false, LatencyMS: elapsed, Error: "invalid standby probe payload"}, fmt.Errorf("%w: invalid standby probe payload", errHAProbeFailed)
	}
	return HAProbeResult{
		OK:         true,
		Reachable:  true,
		URL:        cleanURL,
		Role:       payload.Role,
		Version:    payload.Version,
		Protocol:   payload.Protocol,
		LatencyMS:  elapsed,
		SyncLagSec: -1,
	}, nil
}

type peerHealthPayload struct {
	OK             bool      `json:"ok"`
	Name           string    `json:"name"`
	Role           string    `json:"role"`
	Version        string    `json:"version"`
	Epoch          uint64    `json:"epoch"`
	LeaseHolder    string    `json:"lease_holder"`
	Synced         bool      `json:"synced"`
	SyncLagSec     int       `json:"sync_lag_sec"`
	LastSyncAt     time.Time `json:"last_sync_at"`
	SnapSHA        string    `json:"snap_sha256"`
	ConnectedNodes int       `json:"connected_nodes"`
	TotalNodes     int       `json:"total_nodes"`
}

// queryConfirmedPeerHealth queries /api/ha/health on an already-confirmed standby
// using ONLY that peer's bound dedicated HA token (never the master token).
func (m *haManager) queryConfirmedPeerHealth(ctx context.Context, ws WarmStandby) (peerHealthPayload, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ws.URL+"/api/ha/health", nil)
	if err != nil {
		return peerHealthPayload{}, 0, err
	}
	req.Header.Set(haPeerTokenHeader, m.peerTokenFor(ws))
	started := time.Now()
	resp, err := m.httpClient.Do(req)
	elapsed := max(int64(1), time.Since(started).Milliseconds())
	if err != nil {
		return peerHealthPayload{}, elapsed, fmt.Errorf("%w: %v", errHAProbeFailed, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("standby health returned HTTP %d", resp.StatusCode)
		var eb struct{ Error string }
		if json.Unmarshal(body, &eb) == nil && eb.Error != "" {
			msg = eb.Error
		}
		return peerHealthPayload{}, elapsed, fmt.Errorf("%w: %s", errHAProbeFailed, msg)
	}
	var out peerHealthPayload
	if err := json.Unmarshal(body, &out); err != nil || !out.OK {
		return peerHealthPayload{}, elapsed, fmt.Errorf("%w: invalid standby health payload", errHAProbeFailed)
	}
	return out, elapsed, nil
}

// buildConsistentDBSnapshot creates an integrity-checked SQLite snapshot of herd.db.
func (m *haManager) buildConsistentDBSnapshot(ctx context.Context) ([]byte, error) {
	m.mu.RLock()
	db := m.db
	m.mu.RUnlock()
	if db == nil {
		return nil, errors.New("database unavailable")
	}
	tmpDir, err := os.MkdirTemp("", "duomu-ha-snap-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	snapPath := filepath.Join(tmpDir, "herd.db")
	escaped := strings.ReplaceAll(snapPath, "'", "''")
	if _, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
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

// pushSnapshotToStandby pushes a consistent herd.db snapshot to a confirmed warm standby Hub.
func (m *haManager) pushSnapshotToStandby(ctx context.Context, standby WarmStandby, epoch uint64) (int64, int64, string, error) {
	data, err := m.buildConsistentDBSnapshot(ctx)
	if err != nil {
		return 0, 0, "", err
	}
	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])

	m.mu.Lock()
	m.primarySyncSeq++
	seq := m.primarySyncSeq
	m.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, standby.URL+"/api/ha/sync/push", bytes.NewReader(data))
	if err != nil {
		return 0, 0, "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(haPeerTokenHeader, m.peerTokenFor(standby))
	req.Header.Set("X-Duomu-HA-Epoch", strconv.FormatUint(epoch, 10))
	req.Header.Set("X-Duomu-HA-Seq", strconv.FormatUint(seq, 10))
	req.Header.Set("X-Duomu-HA-SHA256", shaHex)
	started := time.Now()
	resp, err := m.httpClient.Do(req)
	elapsed := max(int64(1), time.Since(started).Milliseconds())
	if err != nil {
		return elapsed, 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return elapsed, 0, "", errors.New(eb.Error)
		}
		return elapsed, 0, "", fmt.Errorf("standby sync push returned HTTP %d", resp.StatusCode)
	}
	return elapsed, int64(len(data)), shaHex, nil
}

// pullSnapshotFromPeer pulls a consistent verified herd.db snapshot from a peer Hub
// (used by standby pull replication AND by primary failback reverse-sync).
func (m *haManager) pullSnapshotFromPeer(ctx context.Context, peerURL, peerTok string) ([]byte, uint64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peerURL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set(haPeerTokenHeader, peerTok)
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return nil, 0, "", errors.New(eb.Error)
		}
		return nil, 0, "", fmt.Errorf("peer snapshot returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil || len(data) == 0 {
		return nil, 0, "", errors.New("empty snapshot payload from peer")
	}
	wantSHA := strings.TrimSpace(resp.Header.Get("X-Duomu-HA-SHA256"))
	got := sha256.Sum256(data)
	gotHex := hex.EncodeToString(got[:])
	if wantSHA != "" && !strings.EqualFold(gotHex, wantSHA) {
		return nil, 0, "", errors.New("peer snapshot checksum mismatch")
	}
	ep, _ := strconv.ParseUint(resp.Header.Get("X-Duomu-HA-Epoch"), 10, 64)
	return data, ep, gotHex, nil
}

// ReceiveSyncSnapshot serializes concurrent snapshot receipts, verifies checksum
// and SQLite integrity on an exclusive temp file inside a verified non-symlink
// ha-standby directory, and re-verifies epoch + sequence at atomic commit time.
func (m *haManager) ReceiveSyncSnapshot(ctx context.Context, epoch, seq uint64, wantSHA string, data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, errors.New("empty snapshot payload")
	}
	got := sha256.Sum256(data)
	gotHex := hex.EncodeToString(got[:])
	if wantSHA != "" && !strings.EqualFold(gotHex, strings.TrimSpace(wantSHA)) {
		return 0, errors.New("snapshot checksum mismatch")
	}

	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()

	standbyDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return 0, err
	}

	// Stage and verify integrity on an exclusive temp file before acquiring state lock.
	f, err := os.CreateTemp(standbyDir, ".tmp-snap-*")
	if err != nil {
		return 0, err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return 0, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := verifySQLiteQuickCheck(ctx, tmpPath); err != nil {
		return 0, err
	}

	finalPath := filepath.Join(standbyDir, "herd.db.snap")
	if fi, err := os.Lstat(finalPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return 0, errors.New("refusing symlink snapshot destination")
	}

	// Re-verify lease role, epoch, and monotonic sequence right at commit time.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.role == "primary" {
		return 0, errors.New("cannot apply standby snapshot while acting as active primary")
	}
	if epoch > 0 && epoch < m.cfg.Lease.Epoch {
		return 0, fmt.Errorf("stale epoch %d < %d", epoch, m.cfg.Lease.Epoch)
	}
	if seq > 0 && epoch == m.cfg.Lease.Epoch && seq < m.standbySyncSeq {
		return 0, fmt.Errorf("stale snapshot sequence %d < %d", seq, m.standbySyncSeq)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return 0, err
	}
	cleanup = false

	m.standbySyncAt = m.now()
	m.standbySyncBytes = int64(len(data))
	m.standbySnapPath = finalPath
	m.standbySnapSHA = gotHex
	if seq > 0 {
		m.standbySyncSeq = seq
	}
	if epoch > m.cfg.Lease.Epoch {
		m.cfg.Lease.Epoch = epoch
		if err := m.saveConfigLocked(); err != nil {
			return 0, fmt.Errorf("persist standby epoch: %w", err)
		}
	}
	return int64(len(data)), nil
}

// PromoteLocal transitions this standby Hub into an active primary:
//  1. Enforces monotonic epoch + idempotent same-epoch replay only.
//  2. Requires a verified snapshot on disk and atomically installs & reloads
//     herd.db, Auth devices, and Super before claiming active primary.
//  3. Persists PersistedRole="primary", Lease, and LastTransition.
//  4. Starts active runtime loops (Super, ExtHost, KB, watchers).
func (m *haManager) PromoteLocal(epoch uint64, action, holderName, holderURL string) (HALease, error) {
	if action == "" {
		action = "promote"
	}
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()

	m.mu.Lock()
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
		return cur, fmt.Errorf("stale promote epoch %d < %d", epoch, cur.Epoch)
	}
	if epoch == m.cfg.Lease.Epoch {
		if m.cfg.LastTransition != nil &&
			m.cfg.LastTransition.Epoch == epoch &&
			m.cfg.LastTransition.Action == action &&
			m.cfg.LastTransition.Holder == holderName &&
			m.role == "primary" {
			cur := m.cfg.Lease
			m.mu.Unlock()
			return cur, nil
		}
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, fmt.Errorf("conflicting transition for epoch %d", epoch)
	}

	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	wasStandby := m.role == "standby"
	m.mu.Unlock()

	if wasStandby {
		if snapPath == "" || snapSHA == "" {
			return HALease{}, errHANoVerifiedSnap
		}
		if m.srv != nil {
			if err := m.srv.reloadFromHASnapshot(snapPath); err != nil {
				return HALease{}, fmt.Errorf("load standby snapshot for promotion: %w", err)
			}
		}
	}

	m.mu.Lock()
	now := m.now()
	m.role = "primary"
	m.cfg.PersistedRole = "primary"
	m.cfg.Pending = nil
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    holderName,
		HolderID:  "primary",
		HolderURL: holderURL,
		Fenced:    false,
		UpdatedAt: now,
	}
	m.cfg.LastTransition = &HATransition{
		Epoch:       epoch,
		Action:      action,
		Holder:      holderName,
		Stage:       "committed",
		CommittedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return HALease{}, fmt.Errorf("persist promoted primary lease: %w", err)
	}
	lease := m.cfg.Lease
	m.mu.Unlock()

	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return lease, nil
}

// DemoteLocal fences this Hub into passive standby mode, stopping active runtime
// loops, closing remote node tunnels, draining in-flight business writes, and
// persisting PersistedRole="standby" + epoch.
func (m *haManager) DemoteLocal(epoch uint64, action, newHolder string) (HALease, error) {
	if action == "" {
		action = "demote"
	}
	m.mu.Lock()
	if epoch == 0 {
		epoch = m.cfg.Lease.Epoch + 1
	}
	if epoch < m.cfg.Lease.Epoch {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, fmt.Errorf("stale demote epoch %d < %d", epoch, cur.Epoch)
	}
	if epoch == m.cfg.Lease.Epoch {
		if m.cfg.LastTransition != nil &&
			m.cfg.LastTransition.Epoch == epoch &&
			m.cfg.LastTransition.Action == action &&
			m.cfg.LastTransition.Holder == newHolder &&
			m.role == "standby" {
			cur := m.cfg.Lease
			m.mu.Unlock()
			return cur, nil
		}
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, fmt.Errorf("conflicting transition for epoch %d", epoch)
	}
	m.mu.Unlock()

	// Stop runtime, close node tunnels, and drain in-flight HTTP business writes.
	if m.srv != nil {
		m.srv.stopActiveRuntime()
		if m.srv.herdr != nil {
			m.srv.herdr.DisconnectAllRemotes()
		}
		m.srv.haWriteMu.Lock()
		defer m.srv.haWriteMu.Unlock()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.role = "standby"
	m.cfg.PersistedRole = "standby"
	m.cfg.Pending = nil
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    newHolder,
		HolderID:  "primary",
		Fenced:    true,
		UpdatedAt: now,
	}
	m.cfg.LastTransition = &HATransition{
		Epoch:       epoch,
		Action:      action,
		Holder:      newHolder,
		Stage:       "committed",
		CommittedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		return HALease{}, fmt.Errorf("persist demoted standby lease: %w", err)
	}
	return m.cfg.Lease, nil
}

// AddWarmStandby probes (credential-free) and adds a new warm standby entry.
// When enable=true, binds the dedicated HA peer token, runs an initial snapshot
// sync so the standby has verified data, and distributes updated Hub candidates
// to connected working nodes.
func (m *haManager) AddWarmStandby(ctx context.Context, name, rawURL, peerTok string, enable bool) (WarmStandby, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return WarmStandby{}, errors.New("standby name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	cleanURL, err := m.normalizeRemoteHAURL(rawURL)
	if err != nil {
		return WarmStandby{}, err
	}
	peerTok = strings.TrimSpace(peerTok)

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
	epoch := m.cfg.Lease.Epoch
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
		PeerToken:   peerTok,
		Reachable:   probe.Reachable,
		Synced:      false,
		LatencyMS:   probe.LatencyMS,
		SyncLagSec:  -1,
		LastProbeAt: now,
		LastError:   probe.Error,
	}

	// After the user confirms saving/enabling, verify peer HA auth & push an initial snapshot.
	if enable && ws.Reachable {
		if pushMS, _, _, pushErr := m.pushSnapshotToStandby(ctx, ws, epoch); pushErr == nil {
			ws.Synced = true
			ws.LatencyMS = pushMS
			ws.SyncLagSec = 0
			ws.LastSyncAt = now
			ws.LastError = ""
		} else {
			// If peer HA token matches health, record real lag; otherwise surface auth/sync error.
			if ph, lat, herr := m.queryConfirmedPeerHealth(ctx, ws); herr == nil {
				ws.LatencyMS = lat
				ws.Synced = ph.Synced
				ws.SyncLagSec = ph.SyncLagSec
				ws.LastSyncAt = ph.LastSyncAt
			} else {
				return WarmStandby{}, fmt.Errorf("standby peer authentication/sync failed: %w", pushErr)
			}
		}
	}

	m.mu.Lock()
	if m.isLeaseHeldByStandbyLocked() && enable {
		m.mu.Unlock()
		return WarmStandby{}, errHALeaseLocked
	}
	for _, s := range m.cfg.WarmStandbys {
		if strings.EqualFold(s.Name, name) {
			m.mu.Unlock()
			return WarmStandby{}, fmt.Errorf("standby %q already exists", name)
		}
	}
	m.cfg.WarmStandbys = append(m.cfg.WarmStandbys, ws)
	if enable {
		m.cfg.ActiveWarmID = ws.ID
	}
	m.configVersion++
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return WarmStandby{}, err
	}
	m.mu.Unlock()

	if enable {
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return ws.redacted(), nil
}

// UpdateWarmStandby edits a warm standby entry with configVersion CAS guard.
func (m *haManager) UpdateWarmStandby(ctx context.Context, id, name, rawURL, peerTok string) (WarmStandby, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return WarmStandby{}, errors.New("standby name is required")
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	cleanURL, err := m.normalizeRemoteHAURL(rawURL)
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
	cfgVer := m.configVersion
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
	if strings.TrimSpace(peerTok) != "" {
		updated.PeerToken = strings.TrimSpace(peerTok)
	}
	if urlChanged {
		probe, probeErr := m.ProbeStandby(ctx, cleanURL)
		if probeErr != nil || !probe.Reachable {
			return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
		}
		updated.Reachable = true
		updated.Synced = false
		updated.LatencyMS = probe.LatencyMS
		updated.SyncLagSec = -1
		updated.LastSyncAt = time.Time{}
		updated.LastProbeAt = m.now()
		updated.LastError = ""
		if ph, lat, herr := m.queryConfirmedPeerHealth(ctx, updated); herr == nil {
			updated.LatencyMS = lat
			updated.Synced = ph.Synced
			updated.SyncLagSec = ph.SyncLagSec
			updated.LastSyncAt = ph.LastSyncAt
		}
	} else if !existing.Reachable {
		return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, existing.LastError)
	}

	m.mu.Lock()
	if m.configVersion != cfgVer {
		m.mu.Unlock()
		return WarmStandby{}, errHAStaleConfig
	}
	idx = m.findWarmLocked(id)
	if idx < 0 {
		m.mu.Unlock()
		return WarmStandby{}, errors.New("warm standby not found")
	}
	if m.isLeaseHeldByStandbyLocked() && m.cfg.ActiveWarmID == id {
		m.mu.Unlock()
		return WarmStandby{}, errHALeaseLocked
	}
	m.cfg.WarmStandbys[idx] = updated
	m.configVersion++
	isActive := m.cfg.ActiveWarmID == id
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return WarmStandby{}, err
	}
	m.mu.Unlock()

	if isActive && urlChanged {
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return updated.redacted(), nil
}

// DeleteWarmStandby deletes a standby entry unless it currently holds the active lease.
func (m *haManager) DeleteWarmStandby(id string) error {
	m.mu.Lock()
	idx := m.findWarmLocked(id)
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("warm standby not found")
	}
	if m.isLeaseHeldByStandbyLocked() && m.cfg.ActiveWarmID == id {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	wasActive := m.cfg.ActiveWarmID == id
	m.cfg.WarmStandbys = append(m.cfg.WarmStandbys[:idx], m.cfg.WarmStandbys[idx+1:]...)
	if wasActive {
		m.cfg.ActiveWarmID = ""
	}
	m.configVersion++
	err := m.saveConfigLocked()
	m.mu.Unlock()
	if err == nil && wasActive {
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return err
}

// SetActiveWarmStandby selects an existing warm standby (or "" to disable),
// enforcing configVersion + URL CAS verification after probing outside lock.
func (m *haManager) SetActiveWarmStandby(ctx context.Context, id string) error {
	m.mu.Lock()
	if m.isLeaseHeldByStandbyLocked() {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	if id == "" {
		m.cfg.ActiveWarmID = ""
		m.configVersion++
		err := m.saveConfigLocked()
		m.mu.Unlock()
		if err == nil {
			go m.PushHubCandidatesToNodes(context.Background())
		}
		return err
	}
	idx := m.findWarmLocked(id)
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("warm standby not found")
	}
	target := m.cfg.WarmStandbys[idx]
	cfgVer := m.configVersion
	epoch := m.cfg.Lease.Epoch
	m.mu.Unlock()

	probe, err := m.ProbeStandby(ctx, target.URL)
	if err != nil || !probe.Reachable {
		return fmt.Errorf("%w: %s", errHAProbeFailed, probe.Error)
	}
	pushMS, _, _, pushErr := m.pushSnapshotToStandby(ctx, target, epoch)
	if pushErr != nil {
		return fmt.Errorf("standby sync failed: %w", pushErr)
	}

	m.mu.Lock()
	if m.isLeaseHeldByStandbyLocked() {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	if m.configVersion != cfgVer {
		m.mu.Unlock()
		return errHAStaleConfig
	}
	idx = m.findWarmLocked(id)
	if idx < 0 || m.cfg.WarmStandbys[idx].URL != target.URL {
		m.mu.Unlock()
		return errHAStaleConfig
	}
	now := m.now()
	m.cfg.WarmStandbys[idx].Reachable = true
	m.cfg.WarmStandbys[idx].Synced = true
	m.cfg.WarmStandbys[idx].LatencyMS = pushMS
	m.cfg.WarmStandbys[idx].SyncLagSec = 0
	m.cfg.WarmStandbys[idx].LastProbeAt = now
	m.cfg.WarmStandbys[idx].LastSyncAt = now
	m.cfg.WarmStandbys[idx].LastError = ""
	m.cfg.ActiveWarmID = id
	m.configVersion++
	err = m.saveConfigLocked()
	m.mu.Unlock()

	if err == nil {
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return err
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

// HealthCheck probes the active warm standby and pushes a fresh verified snapshot
// if the standby is unsynced or lagging, committing only if configVersion & URL match.
func (m *haManager) HealthCheck(ctx context.Context) (HAStatusResponse, error) {
	m.mu.RLock()
	active := m.activeWarmLocked()
	if active == nil {
		m.mu.RUnlock()
		return m.Status(), errHANoWarmActive
	}
	standby := *active
	cfgVer := m.configVersion
	epoch := m.cfg.Lease.Epoch
	onStandby := m.isLeaseHeldByStandbyLocked()
	m.mu.RUnlock()

	ph, latMS, probeErr := m.queryConfirmedPeerHealth(ctx, standby)
	now := m.now()
	if probeErr != nil {
		m.mu.Lock()
		if m.configVersion == cfgVer {
			if idx := m.findWarmLocked(standby.ID); idx >= 0 && m.cfg.WarmStandbys[idx].URL == standby.URL {
				m.cfg.WarmStandbys[idx].Reachable = false
				m.cfg.WarmStandbys[idx].LastProbeAt = now
				m.cfg.WarmStandbys[idx].LastError = probeErr.Error()
				_ = m.saveConfigLocked()
			}
		}
		m.mu.Unlock()
		return m.Status(), probeErr
	}

	synced := ph.Synced
	lagSec := ph.SyncLagSec
	syncAt := ph.LastSyncAt
	needCatchup := !onStandby && (!synced || !standby.Synced || standby.SyncLagSec > haLagThresholdSec || lagSec < 0 || lagSec > haLagThresholdSec || !standby.Reachable)
	if needCatchup {
		pushMS, _, _, pushErr := m.pushSnapshotToStandby(ctx, standby, epoch)
		if pushErr != nil {
			return m.Status(), fmt.Errorf("catchup sync failed: %w", pushErr)
		}
		latMS = pushMS
		synced = true
		lagSec = 0
		syncAt = now
	}

	m.mu.Lock()
	if m.configVersion == cfgVer {
		if idx := m.findWarmLocked(standby.ID); idx >= 0 && m.cfg.WarmStandbys[idx].URL == standby.URL {
			m.cfg.WarmStandbys[idx].Reachable = true
			m.cfg.WarmStandbys[idx].Synced = synced
			m.cfg.WarmStandbys[idx].LatencyMS = latMS
			m.cfg.WarmStandbys[idx].SyncLagSec = lagSec
			m.cfg.WarmStandbys[idx].LastSyncAt = syncAt
			m.cfg.WarmStandbys[idx].LastProbeAt = now
			m.cfg.WarmStandbys[idx].LastError = ""
			_ = m.saveConfigLocked()
		}
		if !onStandby && m.failover.State == "lagging" && synced && lagSec >= 0 && lagSec <= haLagThresholdSec {
			m.failover.State = "idle"
		}
	}
	m.mu.Unlock()
	return m.Status(), nil
}

// TriggerFailover executes a persistent, idempotent, split-brain-safe failover:
//   - "drill"/"promote": fence old primary + stop runtime + disconnect node tunnels
//     + drain writes -> push final snapshot -> promote standby (loads snapshot &
//     starts runtime) -> read real standby connected_nodes. If promote response
//     is lost, primary NEVER un-fences; it reconciles against standby health.
//   - "failback": demote & freeze standby -> reverse-pull final snapshot from
//     standby & atomically install/reload into primary -> un-fence primary &
//     restart active runtime.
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
	pending := m.cfg.Pending

	var nextEpoch uint64
	if action == "drill" || action == "promote" {
		if onStandby && (pending == nil || pending.Action != action) {
			m.mu.Unlock()
			return m.Status(), errors.New("already running on standby")
		}
		if action == "drill" && pending == nil && (!standby.Reachable || !standby.Synced || standby.SyncLagSec < 0 || standby.SyncLagSec > haLagThresholdSec) {
			m.mu.Unlock()
			return m.Status(), errHANeedCatchup
		}
		if pending != nil && (pending.Action == "drill" || pending.Action == "promote") {
			nextEpoch = pending.Epoch
		} else {
			nextEpoch = m.cfg.Lease.Epoch + 1
		}
	} else { // failback
		if !onStandby && (pending == nil || pending.Action != "failback") {
			m.mu.Unlock()
			return m.Status(), errors.New("already running on primary")
		}
		if pending != nil && pending.Action == "failback" {
			nextEpoch = pending.Epoch
		} else {
			nextEpoch = m.cfg.Lease.Epoch + 1
		}
	}

	fromName, toName := pName, standby.Name
	if action == "failback" {
		fromName, toName = standby.Name, pName
	}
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

	// ───────────────────────────── DRILL / PROMOTE (primary -> standby)
	if action == "drill" || action == "promote" {
		// Step 1: Stop primary runtime, disconnect remote node tunnels, drain in-flight
		// business writes, and persist fenced state BEFORE touching standby.
		if m.srv != nil {
			m.srv.stopActiveRuntime()
			if m.srv.herdr != nil {
				m.srv.herdr.DisconnectAllRemotes()
			}
		}
		waitStep()

		if m.srv != nil {
			m.srv.haWriteMu.Lock()
		}
		m.mu.Lock()
		m.role = "fenced"
		m.cfg.PersistedRole = "fenced"
		m.cfg.Lease.Fenced = true
		m.cfg.Pending = &HATransition{
			Epoch:     nextEpoch,
			Action:    action,
			TargetID:  standby.ID,
			TargetURL: standby.URL,
			Holder:    standby.Name,
			Stage:     "fenced",
			StartedAt: now,
		}
		persistErr := m.saveConfigLocked()
		m.failover.Step = 2
		m.failover.UpdatedAt = m.now()
		m.mu.Unlock()
		if m.srv != nil {
			m.srv.haWriteMu.Unlock()
		}
		if persistErr != nil {
			return m.Status(), fmt.Errorf("step 1 persist fence: %w", persistErr)
		}

		// Step 2: Push final consistent snapshot of fenced primary DB at current epoch
		// (nextEpoch is reserved strictly for Step 3 PromoteLocal).
		waitStep()
		var pushMS int64
		needPush := pending == nil || pending.Stage != "promote_uncertain"
		if needPush {
			snapEpoch := nextEpoch
			if snapEpoch > 1 {
				snapEpoch = nextEpoch - 1
			}
			var err error
			pushMS, _, _, err = m.pushSnapshotToStandby(ctx, standby, snapEpoch)
			if err != nil {
				// Standby has NOT been promoted yet; check standby health to verify before deciding.
				ph, _, herr := m.queryConfirmedPeerHealth(ctx, standby)
				if herr == nil && ph.Role == "standby" && ph.Epoch < nextEpoch {
					// Safe rollback: standby confirmed still passive at older epoch.
					m.mu.Lock()
					m.role = "primary"
					m.cfg.PersistedRole = "primary"
					m.cfg.Lease.Fenced = false
					m.cfg.Pending = nil
					m.failover = HAFailoverState{State: "idle", Error: err.Error(), UpdatedAt: m.now()}
					_ = m.saveConfigLocked()
					m.mu.Unlock()
					if m.srv != nil {
						m.srv.startActiveRuntime()
					}
					return m.Status(), fmt.Errorf("step 2 snapshot push: %w", err)
				}
				// Uncertain standby state: stay fenced!
				m.mu.Lock()
				m.cfg.Pending.Stage = "promote_uncertain"
				m.failover = HAFailoverState{State: "uncertain", Action: action, TargetID: standby.ID, Error: err.Error(), UpdatedAt: m.now()}
				_ = m.saveConfigLocked()
				m.mu.Unlock()
				return m.Status(), fmt.Errorf("%w: %v", errHAUncertainState, err)
			}
		}

		// Step 3: Promote standby with epoch + 1. Persist stage BEFORE RPC so lost
		// responses NEVER un-fence old primary.
		m.mu.Lock()
		m.cfg.Pending.Stage = "promote_sent"
		m.failover.Step = 3
		m.failover.UpdatedAt = m.now()
		if err := m.saveConfigLocked(); err != nil {
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 3 persist pending promote: %w", err)
		}
		m.mu.Unlock()
		waitStep()

		promoteErr := m.callPeerJSON(ctx, standby, standby.URL+"/api/ha/promote", map[string]any{
			"epoch":      nextEpoch,
			"action":     action,
			"holder":     standby.Name,
			"holder_url": standby.URL,
		})
		if promoteErr != nil {
			// Response lost or error: reconcile by checking standby health. NEVER un-fence primary blindly!
			ph, _, herr := m.queryConfirmedPeerHealth(ctx, standby)
			if herr == nil && ph.Role == "primary" && ph.Epoch >= nextEpoch {
				// Standby DID commit promotion before response was lost! Proceed to finalize.
				promoteErr = nil
			} else {
				m.mu.Lock()
				m.cfg.Pending.Stage = "promote_uncertain"
				m.failover = HAFailoverState{
					State:     "uncertain",
					Action:    action,
					FromName:  fromName,
					ToName:    toName,
					TargetID:  standby.ID,
					Step:      3,
					Error:     promoteErr.Error(),
					UpdatedAt: m.now(),
				}
				_ = m.saveConfigLocked()
				m.mu.Unlock()
				return m.Status(), fmt.Errorf("%w: %v", errHAUncertainState, promoteErr)
			}
		}

		// Step 4: Observe REAL connected node count on the promoted standby Hub!
		waitStep()
		reconnected, total := 0, 0
		if ph, lat, herr := m.queryConfirmedPeerHealth(ctx, standby); herr == nil {
			reconnected = ph.ConnectedNodes
			total = ph.TotalNodes
			if pushMS == 0 {
				pushMS = lat
			}
		} else if m.srv != nil && m.srv.auths != nil {
			total = m.srv.auths.machineCount()
		}

		m.mu.Lock()
		doneAt := m.now()
		m.role = "fenced"
		m.cfg.PersistedRole = "fenced"
		m.cfg.Pending = nil
		m.cfg.Lease = HALease{
			Epoch:     nextEpoch,
			Holder:    standby.Name,
			HolderID:  standby.ID,
			HolderURL: standby.URL,
			Fenced:    true,
			UpdatedAt: doneAt,
		}
		m.cfg.LastTransition = &HATransition{
			Epoch:       nextEpoch,
			Action:      action,
			TargetID:    standby.ID,
			Holder:      standby.Name,
			Stage:       "committed",
			CommittedAt: doneAt,
		}
		if idx := m.findWarmLocked(standby.ID); idx >= 0 {
			m.cfg.WarmStandbys[idx].Reachable = true
			m.cfg.WarmStandbys[idx].Synced = true
			if pushMS > 0 {
				m.cfg.WarmStandbys[idx].LatencyMS = pushMS
			}
			m.cfg.WarmStandbys[idx].SyncLagSec = 0
			m.cfg.WarmStandbys[idx].LastSyncAt = doneAt
		}
		m.failover = HAFailoverState{
			State:            "standby",
			Action:           action,
			FromName:         fromName,
			ToName:           toName,
			TargetID:         standby.ID,
			Step:             4,
			ReconnectedNodes: reconnected,
			TotalNodes:       total,
			UpdatedAt:        doneAt,
		}
		if err := m.saveConfigLocked(); err != nil {
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 4 persist standby lease: %w", err)
		}
		m.mu.Unlock()
		return m.Status(), nil
	}

	// ───────────────────────────── FAILBACK (standby -> primary with reverse snapshot sync)
	m.mu.Lock()
	m.cfg.Pending = &HATransition{
		Epoch:     nextEpoch,
		Action:    "failback",
		TargetID:  standby.ID,
		TargetURL: standby.URL,
		Holder:    pName,
		Stage:     "demoting_standby",
		StartedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 1 persist failback pending: %w", err)
	}
	m.mu.Unlock()

	// Step 1: Demote & freeze standby so standby stops accepting writes and drains in-flight requests.
	if err := m.callPeerJSON(ctx, standby, standby.URL+"/api/ha/demote", map[string]any{
		"epoch":  nextEpoch,
		"action": "failback",
		"holder": pName,
	}); err != nil {
		// Reconcile whether standby actually demoted before response was lost.
		ph, _, herr := m.queryConfirmedPeerHealth(ctx, standby)
		if herr != nil || ph.Role != "standby" || ph.Epoch < nextEpoch {
			m.mu.Lock()
			m.cfg.Pending.Stage = "failback_uncertain"
			m.failover = HAFailoverState{State: "uncertain", Action: "failback", Error: err.Error(), UpdatedAt: m.now()}
			_ = m.saveConfigLocked()
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 1 demote standby: %w", err)
		}
	}

	m.mu.Lock()
	m.cfg.Pending.Stage = "failback_sync_pending"
	m.failover.Step = 2
	m.failover.UpdatedAt = m.now()
	_ = m.saveConfigLocked()
	m.mu.Unlock()
	waitStep()

	// Step 2: Pull final consistent snapshot from demoted standby and atomically install
	// & reload into primary so ALL writes made during standby operation are preserved!
	snapData, _, _, pullErr := m.pullSnapshotFromPeer(ctx, standby.URL, m.peerTokenFor(standby))
	if pullErr != nil {
		// Standby is already demoted: keep primary FENCED (never drop standby writes!).
		m.mu.Lock()
		m.role = "fenced"
		m.cfg.PersistedRole = "fenced"
		m.cfg.Pending.Stage = "failback_sync_pending"
		m.failover = HAFailoverState{State: "uncertain", Action: "failback", Step: 2, Error: pullErr.Error(), UpdatedAt: m.now()}
		_ = m.saveConfigLocked()
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 2 reverse snapshot pull from standby: %w", pullErr)
	}

	// Stage reverse snapshot to exclusive temp file inside verified ha-standby dir, then reload.
	revDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return m.Status(), err
	}
	revFile, err := os.CreateTemp(revDir, ".tmp-failback-*")
	if err != nil {
		return m.Status(), err
	}
	revPath := revFile.Name()
	defer os.Remove(revPath)
	if _, err := revFile.Write(snapData); err != nil {
		_ = revFile.Close()
		return m.Status(), err
	}
	_ = revFile.Sync()
	_ = revFile.Close()

	if m.srv != nil {
		if err := m.srv.reloadFromHASnapshot(revPath); err != nil {
			m.mu.Lock()
			m.role = "fenced"
			m.cfg.PersistedRole = "fenced"
			m.cfg.Pending.Stage = "failback_sync_pending"
			m.failover = HAFailoverState{State: "uncertain", Action: "failback", Step: 2, Error: err.Error(), UpdatedAt: m.now()}
			_ = m.saveConfigLocked()
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 2 install reverse snapshot: %w", err)
		}
	}

	m.mu.Lock()
	m.failover.Step = 3
	m.failover.UpdatedAt = m.now()
	m.mu.Unlock()
	waitStep()

	// Step 3 & 4: Reclaim primary lease on the newly restored DB and restart active runtime.
	m.mu.Lock()
	doneAt := m.now()
	m.role = "primary"
	m.cfg.PersistedRole = "primary"
	m.cfg.Pending = nil
	m.cfg.Lease = HALease{
		Epoch:     nextEpoch,
		Holder:    pName,
		HolderID:  "primary",
		HolderURL: m.primaryURL(),
		Fenced:    false,
		UpdatedAt: doneAt,
	}
	m.cfg.LastTransition = &HATransition{
		Epoch:       nextEpoch,
		Action:      "failback",
		TargetID:    "primary",
		Holder:      pName,
		Stage:       "committed",
		CommittedAt: doneAt,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 3 persist reclaimed primary lease: %w", err)
	}
	m.mu.Unlock()

	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	waitStep()

	reconnected := 0
	total := 0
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
		FromName:         fromName,
		ToName:           toName,
		TargetID:         "primary",
		Step:             4,
		ReconnectedNodes: reconnected,
		TotalNodes:       total,
		UpdatedAt:        m.now(),
	}
	m.mu.Unlock()

	go m.PushHubCandidatesToNodes(context.Background())
	return m.Status(), nil
}

func (m *haManager) callPeerJSON(ctx context.Context, ws WarmStandby, endpoint string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(haPeerTokenHeader, m.peerTokenFor(ws))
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

// PushHubCandidatesToNodes distributes the current [primary, standby] Hub list
// to every online paired working node so nodes can fail over automatically.
func (m *haManager) PushHubCandidatesToNodes(ctx context.Context) {
	if m == nil || m.srv == nil || m.srv.herdr == nil {
		return
	}
	hubs := m.HubCandidates()
	if len(hubs) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{"hubs": hubs})
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, mc := range m.srv.herdr.Machines() {
		if mc.Local || mc.ID == "" || !mc.Online || mc.client == nil {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		wg.Add(1)
		go func(mc Machine) {
			defer wg.Done()
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(pctx, http.MethodPost, "http://node"+nodeHAHubsPath, bytes.NewReader(payload))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := mc.client.Do(req)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}(mc)
	}
	wg.Wait()
}

// ConfigureColdBackup sets the cold backup target working machine and schedule ("daily"|"weekly").
// Historical ColdHistory[machineID].LastOKAt is preserved across schedule changes.
// When a machine is enabled without a prior backup, an initial snapshot is scheduled immediately.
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
	needInitial := machineID != "" && m.cfg.ColdHistory[machineID].LastOKAt.IsZero()
	err := m.saveConfigLocked()
	m.mu.Unlock()

	if err == nil && needInitial {
		go func() {
			sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, serr := m.TriggerColdSnapshot(sctx); serr != nil && !errors.Is(serr, errHAColdOffline) {
				log.Printf("ha: initial cold snapshot failed (will retry on schedule): %v", serr)
			}
		}()
	}
	return m.Status(), err
}

// TriggerColdSnapshot creates a complete restorable cold backup bundle (herd.db,
// token, ha_token, router/**, ext/*/config-secrets.json) and pushes it over the
// node tunnel to the selected cold backup working machine (~/.duomu-cold-backup/).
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
	bundleBytes, files, err := m.buildColdBackupBundle(ctx)
	if err != nil {
		return m.Status(), err
	}
	sum := sha256.Sum256(bundleBytes)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+nodeHAColdSnapshotPath, bytes.NewReader(bundleBytes))
	if err != nil {
		return m.Status(), err
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("X-Duomu-HA-Format", haColdBundleFormat)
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
		OK        bool     `json:"ok"`
		Path      string   `json:"path"`
		SizeBytes int64    `json:"size_bytes"`
		FreeGB    int64    `json:"free_gb"`
		Files     []string `json:"files"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !out.OK {
		return m.Status(), errors.New("node cold snapshot returned invalid acknowledgement")
	}
	sizeBytes := out.SizeBytes
	if sizeBytes <= 0 {
		sizeBytes = int64(len(bundleBytes))
	}
	if len(out.Files) > 0 {
		files = out.Files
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
		Files:     files,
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

// RefreshNodeLatencies pings every currently online paired working node in
// parallel (bounded, ctx-cancellable), rejects non-2xx/invalid responses, and
// replaces m.nodeStats with a fresh snapshot so offline/revoked nodes are evicted.
func (m *haManager) RefreshNodeLatencies(ctx context.Context) {
	if m.srv == nil || m.srv.herdr == nil {
		return
	}
	paired := map[string]bool{}
	if m.srv.auths != nil {
		for _, d := range m.srv.auths.list() {
			if d.Kind == "machine" {
				paired[d.ID] = true
			}
		}
	}
	machines := m.srv.herdr.Machines()
	var (
		wg      sync.WaitGroup
		resMu   sync.Mutex
		fresh   = make(map[string]nodeLatencyStat)
		sem     = make(chan struct{}, 6)
	)
	for _, mc := range machines {
		if mc.Local || mc.ID == "" || !mc.Online || mc.client == nil {
			continue
		}
		if len(paired) > 0 && !paired[mc.ID] {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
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
			if resp.StatusCode != http.StatusOK {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				return
			}
			var out struct {
				OK     bool  `json:"ok"`
				FreeGB int64 `json:"free_gb"`
			}
			if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil || !out.OK {
				return
			}
			elapsed := max(int64(1), time.Since(started).Milliseconds())
			resMu.Lock()
			fresh[mc.ID] = nodeLatencyStat{
				LatencyMS: elapsed,
				FreeGB:    out.FreeGB,
				CheckedAt: m.now(),
			}
			resMu.Unlock()
		}(mc)
	}
	wg.Wait()

	m.mu.Lock()
	m.nodeStats = fresh
	m.mu.Unlock()
}

// pollActiveStandbyOnce runs one lock-safe, configVersion-checked standby health
// check cycle (exposed as a method so race tests can hammer it concurrently).
func (m *haManager) pollActiveStandbyOnce(ctx context.Context) {
	m.mu.RLock()
	active := m.activeWarmLocked()
	role := m.role
	switching := m.failover.State == "switching"
	if role != "primary" || switching || active == nil {
		m.mu.RUnlock()
		return
	}
	// Copy by value under lock (never retain slice element pointer across unlock!)
	target := *active
	cfgVer := m.configVersion
	m.mu.RUnlock()

	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ph, latMS, err := m.queryConfirmedPeerHealth(pctx, target)
	cancel()
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.configVersion != cfgVer || m.isLeaseHeldByStandbyLocked() || m.role != "primary" {
		return
	}
	idx := m.findWarmLocked(target.ID)
	if idx < 0 || m.cfg.WarmStandbys[idx].URL != target.URL {
		return
	}
	m.cfg.WarmStandbys[idx].Reachable = err == nil && ph.OK
	m.cfg.WarmStandbys[idx].LatencyMS = latMS
	m.cfg.WarmStandbys[idx].LastProbeAt = now
	if err == nil && ph.OK {
		m.cfg.WarmStandbys[idx].Synced = ph.Synced
		m.cfg.WarmStandbys[idx].SyncLagSec = ph.SyncLagSec
		if !ph.LastSyncAt.IsZero() {
			m.cfg.WarmStandbys[idx].LastSyncAt = ph.LastSyncAt
		}
		m.cfg.WarmStandbys[idx].LastError = ""
	} else if err != nil {
		m.cfg.WarmStandbys[idx].LastError = err.Error()
	}
}

// Run drives background HA latency polling, standby health/sync, scheduled
// (and initial) cold snapshots, and standby auto-failover lease acquisition.
func (m *haManager) Run(ctx context.Context) {
	if m == nil {
		return
	}
	if m.opts.Standby {
		m.runStandbyLoop(ctx)
		return
	}
	go m.RefreshNodeLatencies(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.RefreshNodeLatencies(ctx)
			m.pollActiveStandbyOnce(ctx)

			m.mu.RLock()
			role := m.role
			switching := m.failover.State == "switching"
			coldID := m.cfg.ColdMachineID
			coldSched := m.cfg.ColdSchedule
			coldRec := m.cfg.ColdHistory[coldID]
			m.mu.RUnlock()

			// Run initial backup when LastOKAt is zero, or periodic backup when overdue.
			if role == "primary" && !switching && coldID != "" && (coldRec.LastOKAt.IsZero() || isColdRecordOverdue(coldRec, coldSched, m.now())) {
				sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				if _, err := m.TriggerColdSnapshot(sctx); err != nil && !errors.Is(err, errHAColdOffline) {
					log.Printf("ha: scheduled cold snapshot failed: %v", err)
				}
				cancel()
			}
		}
	}
}

// standbyTickOnce performs one standby replication pull and evaluates auto-failover
// when the primary has been continuously unreachable past grace_min.
func (m *haManager) standbyTickOnce(ctx context.Context, primaryURL string) {
	m.mu.RLock()
	role := m.role
	graceMin := m.cfg.GraceMin
	peerTok := m.peerTokenVal
	m.mu.RUnlock()
	if role != "standby" {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	data, ep, sha, err := m.pullSnapshotFromPeer(pctx, primaryURL, peerTok)
	cancel()
	if err == nil {
		if _, rerr := m.ReceiveSyncSnapshot(ctx, ep, 0, sha, data); rerr != nil {
			log.Printf("ha standby: commit pulled snapshot failed: %v", rerr)
		}
		m.mu.Lock()
		m.primaryDownSince = time.Time{}
		m.mu.Unlock()
		return
	}

	// Primary pull failed: check public probe to distinguish transient sync error vs full primary outage.
	pctx2, cancel2 := context.WithTimeout(ctx, 4*time.Second)
	probe, perr := m.ProbeStandby(pctx2, primaryURL)
	cancel2()
	if perr == nil && probe.Reachable {
		m.mu.Lock()
		m.primaryDownSince = time.Time{}
		m.mu.Unlock()
		return
	}

	now := m.now()
	m.mu.Lock()
	if m.primaryDownSince.IsZero() {
		m.primaryDownSince = now
	}
	downFor := now.Sub(m.primaryDownSince)
	hasSnap := m.standbySnapPath != "" && m.standbySnapSHA != ""
	nextEpoch := m.cfg.Lease.Epoch + 1
	m.mu.Unlock()

	if graceMin > 0 && hasSnap && downFor >= time.Duration(graceMin)*time.Minute {
		if _, perr := m.PromoteLocal(nextEpoch, "auto-promote", m.primaryName(), m.opts.AdvertiseURL); perr != nil {
			log.Printf("ha standby: auto-failover promote failed: %v", perr)
		} else {
			log.Printf("ha standby: primary unreachable for %s (>= %dm); auto-promoted to primary (epoch %d)", downFor.Round(time.Second), graceMin, nextEpoch)
		}
	}
}

func (m *haManager) runStandbyLoop(ctx context.Context) {
	if strings.TrimSpace(m.opts.PrimaryURL) == "" {
		return
	}
	primaryURL, err := m.normalizeRemoteHAURL(m.opts.PrimaryURL)
	if err != nil {
		log.Printf("ha standby: invalid primary URL %q: %v", m.opts.PrimaryURL, err)
		return
	}
	m.standbyTickOnce(ctx, primaryURL)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.standbyTickOnce(ctx, primaryURL)
		}
	}
}
