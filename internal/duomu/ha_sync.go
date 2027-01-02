package duomu

import (
	"bytes"
	"cmp"
	"compress/gzip"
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

	"github.com/TaoSama/duomu/internal/snapdelta"
	"golang.org/x/sys/unix"
)

var (
	errHALeaseLocked    = errors.New("standby holds active lease; fail back to primary first")
	errHAProbeFailed    = errors.New("standby probe unreachable")
	errHANeedCatchup    = errors.New("standby replication is not caught up; run sync and recheck first")
	errHASwitchBusy     = errors.New("a switch or a change of the standbys is in progress")
	errHANoWarmActive   = errors.New("no active warm standby configured")
	errHAColdNotWorker  = errors.New("cold backup target must be a connected working machine")
	errHAColdOffline    = errors.New("selected cold backup machine is offline")
	errHAStaleConfig    = errors.New("HA configuration changed concurrently; retry")
	errHAUncertainState = errors.New("failover outcome uncertain; primary remains fenced until peer state is confirmed")
	errHANotStandby     = errors.New("only a standby can be promoted")
	errHANoVerifiedSnap = errors.New("standby has no verified snapshot on disk")
	errHARouterUpgrade  = errors.New("HA peer lacks Router snapshot support; upgrade both hubs before failover")
)

const (
	haPeerTokenHeader = "X-Duomu-HA-Token"
	haPrimaryHeader   = "X-Duomu-HA-Primary" // which hub the snapshot is from, see haOwner
)

const (
	haRouterCapabilityHeader = "X-Duomu-HA-Router"
	haRouterCapability       = "1"
)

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
		Votes    bool   `json:"votes"`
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
		votes:      payload.Votes,
		LatencyMS:  elapsed,
		SyncLagSec: -1,
	}, nil
}

type peerHealthPayload struct {
	Router         HARouterStatus `json:"router"`
	KB             *kbHAOwner     `json:"kb_owner,omitempty"`
	Uploads        HAUploadStatus `json:"uploads"`
	OK             bool           `json:"ok"`
	Name           string         `json:"name"`
	HubID          string         `json:"hub_id,omitempty"`
	InstanceID     string         `json:"instance_id,omitempty"`
	Role           string         `json:"role"`
	ConfigLost     bool           `json:"config_lost,omitempty"`
	StateReason    string         `json:"state_reason,omitempty"`
	Version        string         `json:"version"`
	Epoch          uint64         `json:"epoch"`
	LeaseHolder    string         `json:"lease_holder"`
	Synced         bool           `json:"synced"`
	SyncLagSec     int            `json:"sync_lag_sec"`
	LastSyncAt     time.Time      `json:"last_sync_at"`
	SnapSHA        string         `json:"snap_sha256"`
	ConnectedNodes int            `json:"connected_nodes"`
	TotalNodes     int            `json:"total_nodes"`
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

func (m *haManager) effectiveTransferTimeout() time.Duration {
	m.mu.RLock()
	ov := m.transferTimeoutOverride
	m.mu.RUnlock()
	if ov > 0 {
		return ov
	}
	return haTransferTimeout
}

func (m *haManager) transferClient() *http.Client {
	c := *m.httpClient
	c.Timeout = m.effectiveTransferTimeout()
	return &c
}

func acceptsGzipEncoding(header string) bool {
	for _, part := range strings.Split(header, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		name, params, hasParams := strings.Cut(tok, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

func haETagMatches(ifNoneMatch, shaHex string) bool {
	if shaHex == "" || strings.TrimSpace(ifNoneMatch) == "" {
		return false
	}
	for _, part := range strings.Split(ifNoneMatch, ",") {
		tok := strings.TrimSpace(part)
		tok = strings.TrimPrefix(tok, "W/")
		tok = strings.TrimPrefix(tok, "w/")
		tok = strings.Trim(tok, `"`)
		if tok != "" && strings.EqualFold(tok, shaHex) {
			return true
		}
	}
	return false
}

// dbChangeFingerprint returns a monotonic fingerprint for the current herd.db
// instance, lease epoch, commit counter, and backing DB/WAL file metadata.
// Empty string disables 304 skipping (e.g. non-leaseDriver test DBs).
func (m *haManager) dbChangeFingerprint() (string, uint64) {
	m.mu.RLock()
	db := m.db
	dataDir := m.dataDir
	epoch := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	if db == nil {
		return "", epoch
	}
	d, ok := db.Driver().(*leaseDriver)
	if !ok {
		return "", epoch
	}
	var b strings.Builder
	fmt.Fprintf(&b, "db=%p;ep=%d;gen=%d", db, epoch, d.writeGen.Load())
	if dataDir != "" {
		dbPath := filepath.Join(dataDir, "herd.db")
		if fi, err := os.Stat(dbPath); err == nil {
			fmt.Fprintf(&b, ";db=%d:%d", fi.Size(), fi.ModTime().UnixNano())
		}
		if fi, err := os.Stat(dbPath + "-wal"); err == nil {
			fmt.Fprintf(&b, ";wal=%d:%d", fi.Size(), fi.ModTime().UnixNano())
		} else if os.IsNotExist(err) {
			b.WriteString(";wal=none")
		}
	}
	return b.String(), epoch
}

type versionedSnapshotFile struct {
	path    string
	size    int64
	sha256  string
	epoch   uint64
	seq     uint64
	cleanup func()
}

// buildConsistentDBSnapshotFile creates an integrity-checked SQLite snapshot of
// herd.db on disk and computes its uncompressed SHA-256 via streaming I/O.
func (m *haManager) buildConsistentDBSnapshotFile(ctx context.Context) (string, int64, string, func(), error) {
	return m.buildDBSnapshotFile(ctx, nil)
}

func (m *haManager) buildDBSnapshotFile(ctx context.Context, router *haRouterSnapshot) (_ string, _ int64, _ string, _ func(), err error) {
	m.mu.RLock()
	db := m.db
	m.mu.RUnlock()
	if db == nil {
		return "", 0, "", nil, errors.New("database unavailable")
	}
	parent := ""
	if m.dataDir != "" {
		// Where sendDelta can keep it without a copy, and a restart cleans up.
		if parent, err = ensureNoSymlinkSubdir(m.dataDir, haDeltaDir); err != nil {
			log.Printf("ha: make the snapshot in the temporary folder: %v", err)
			parent = ""
		}
	}
	tmpDir, err := os.MkdirTemp(parent, haSnapTempPrefix+"*")
	if err != nil {
		return "", 0, "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	snapPath := filepath.Join(tmpDir, "herd.db")
	escaped := strings.ReplaceAll(snapPath, "'", "''")
	m.snapshotBuilds.Add(1)
	if _, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		cleanup()
		return "", 0, "", nil, fmt.Errorf("snapshot herd.db: %w", err)
	}
	if router != nil {
		if err := router.seal(ctx, snapPath); err != nil {
			cleanup()
			return "", 0, "", nil, fmt.Errorf("seal router snapshot: %w", err)
		}
	}
	if err := verifySQLiteQuickCheck(ctx, snapPath); err != nil {
		cleanup()
		return "", 0, "", nil, err
	}
	f, err := os.Open(snapPath)
	if err != nil {
		cleanup()
		return "", 0, "", nil, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		cleanup()
		return "", 0, "", nil, err
	}
	return snapPath, n, hex.EncodeToString(h.Sum(nil)), cleanup, nil
}

// buildConsistentDBSnapshot creates an integrity-checked SQLite snapshot of
// herd.db for a cold backup. It takes turns with the syncs of the standby, so
// that the disk does not need room for one more copy.
func (m *haManager) buildConsistentDBSnapshot(ctx context.Context) ([]byte, error) {
	m.snapshotGenMu.Lock()
	defer m.snapshotGenMu.Unlock()
	m.tidyDeltaBases()
	snapPath, _, _, cleanup, err := m.buildConsistentDBSnapshotFile(ctx)
	if err != nil {
		return nil, err
	}
	defer cleanup()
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

// buildVersionedDBSnapshotFile serializes snapshot creation and sequence
// assignment so push and pull replication share one strictly monotonic source
// sequence per epoch. When ifNoneMatch matches an unchanged DB fingerprint for
// the same epoch, it returns notModified=true without running VACUUM INTO.
func (m *haManager) buildVersionedDBSnapshotFile(ctx context.Context, ifNoneMatch string, clientEpoch uint64) (versionedSnapshotFile, bool, error) {
	return m.buildVersioned(ctx, ifNoneMatch, clientEpoch, m.buildDBSnapshotFile)
}

// buildVersioned leaves it to build what of the database goes with the Router folder.
func (m *haManager) buildVersioned(ctx context.Context, ifNoneMatch string, clientEpoch uint64, build func(context.Context, *haRouterSnapshot) (string, int64, string, func(), error)) (_ versionedSnapshotFile, _ bool, resultErr error) {
	m.snapshotGenMu.Lock()
	defer m.snapshotGenMu.Unlock()
	defer func() {
		if resultErr != nil && ctx.Err() == nil {
			m.mu.Lock()
			if m.role == "primary" && !m.routerStatus.ReadOnly {
				m.routerStatus.Verified = false
				m.routerStatus.Error = resultErr.Error()
			}
			m.mu.Unlock()
		}
	}()

	m.tidyDeltaBases()
	unlock := m.lockRouterSnapshot()
	defer unlock()
	m.mu.RLock()
	blocked := m.role == "primary" && m.routerStatus.ReadOnly
	m.mu.RUnlock()
	if blocked {
		return versionedSnapshotFile{}, false, errors.New("unverified Router installation is read-only")
	}
	fpBefore, curEpoch := m.dbChangeFingerprint()
	m.mu.RLock()
	nextSeq := m.primarySyncSeq + 1
	handoff := m.role == "fenced" && m.failover.State == "switching" || m.role == "standby" && m.cfg.LastTransition != nil && m.cfg.LastTransition.Action == "failback"
	m.mu.RUnlock()
	if !handoff && ifNoneMatch != "" && fpBefore != "" {
		m.mu.RLock()
		prior := m.routerStatus
		sameFP := m.lastSnapFP == fpBefore && prior.Verified && prior.Seq == m.lastSnapSeq && prior.Epoch == curEpoch
		sameEpoch := m.lastSnapEpoch == curEpoch && (clientEpoch == 0 || clientEpoch == curEpoch)
		lastSHA := m.lastSnapSHA
		lastSeq := m.lastSnapSeq
		m.mu.RUnlock()
		if sameFP && sameEpoch && lastSHA != "" && haETagMatches(ifNoneMatch, lastSHA) &&
			prior.poll.check(ctx, filepath.Join(m.dataDir, "router"), true) == nil {
			return versionedSnapshotFile{
				sha256: lastSHA,
				epoch:  curEpoch,
				seq:    lastSeq,
			}, true, nil
		}
	}

	m.forgetDeltaBases(haHaveSnapshot(ifNoneMatch))
	tree, err := captureHARouterTree(ctx, m.dataDir)
	if err != nil {
		return versionedSnapshotFile{}, false, fmt.Errorf("capture router: %w", err)
	}
	digest := uploadDigest(tree)
	poll, err := newHARouterPoll(tree)
	if err != nil {
		return versionedSnapshotFile{}, false, err
	}
	router := haRouterSnapshot{data: tree, status: HARouterStatus{Supported: true, Verified: true, Epoch: curEpoch, Seq: nextSeq, Digest: digest, Files: len(poll.Files), poll: poll}}
	snapPath, size, shaHex, cleanup, err := build(ctx, &router)
	if err != nil {
		return versionedSnapshotFile{}, false, err
	}
	if err := recordHARouterPublication(m.dataDir, tree); err != nil {
		cleanup()
		return versionedSnapshotFile{}, false, fmt.Errorf("record Router publication: %w", err)
	}
	fpAfter, epochAfter := m.dbChangeFingerprint()

	m.mu.Lock()
	if curEpoch != m.cfg.Lease.Epoch || nextSeq != m.primarySyncSeq+1 {
		m.mu.Unlock()
		cleanup()
		return versionedSnapshotFile{}, false, errors.New("HA generation changed during router capture")
	}
	m.primarySyncSeq = nextSeq
	if m.role != "standby" {
		m.routerStatus = router.status
	}
	seq := m.primarySyncSeq
	epoch := m.cfg.Lease.Epoch
	if fpBefore != "" && fpBefore == fpAfter && epoch == curEpoch && epochAfter == curEpoch {
		m.lastSnapFP = fpBefore
		m.lastSnapSHA = shaHex
		m.lastSnapEpoch = epoch
		m.lastSnapSeq = seq
	} else {
		m.lastSnapFP = ""
		m.lastSnapSHA = ""
		m.lastSnapEpoch = 0
		m.lastSnapSeq = 0
	}
	saveErr := m.saveLocalStateLocked()
	m.mu.Unlock()
	if saveErr != nil {
		cleanup()
		return versionedSnapshotFile{}, false, saveErr
	}
	if handoff {
		if err := checkpointHARouterTree(m.dataDir, tree); err != nil {
			cleanup()
			return versionedSnapshotFile{}, false, fmt.Errorf("checkpoint router: %w", err)
		}
	}
	return versionedSnapshotFile{
		path:    snapPath,
		size:    size,
		sha256:  shaHex,
		epoch:   epoch,
		seq:     seq,
		cleanup: cleanup,
	}, false, nil
}

func (m *haManager) standbyPolicyForLocked(ws WarmStandby) (uint64, bool, int) {
	eligible := ws.Router.Supported && m.cfg.ActiveWarmID != "" && m.cfg.ActiveWarmID == ws.ID && m.cfg.GraceMin > 0
	grace := 0
	if eligible {
		grace = m.cfg.GraceMin
	}
	return m.policyVersion, eligible, grace
}

func (m *haManager) standbyPolicyForRequest(standbyURL, standbyName string) (uint64, bool, int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	active := m.activeWarmLocked()
	if active == nil || !active.Router.Supported || m.cfg.GraceMin <= 0 {
		return m.policyVersion, false, 0
	}
	matched := false
	if norm, err := normalizeHAURL(standbyURL); err == nil && norm != "" {
		matched = strings.EqualFold(norm, active.URL)
	} else if strings.TrimSpace(standbyName) != "" {
		matched = strings.EqualFold(strings.TrimSpace(standbyName), active.Name)
	}
	if !matched {
		return m.policyVersion, false, 0
	}
	return m.policyVersion, true, m.cfg.GraceMin
}

// ApplyStandbyPolicy applies a primary-propagated, versioned auto-failover
// policy (eligibility + grace_min) and persists it in ha_local_state.json.
func (m *haManager) ApplyStandbyPolicy(ver uint64, eligible bool, graceMin int) error {
	if !isValidGraceMin(graceMin) {
		return errors.New("invalid standby grace_min")
	}
	if !eligible {
		graceMin = 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ver > 0 && ver < m.policyVersion {
		return nil
	}
	if ver > m.policyVersion {
		m.policyVersion = ver
	}
	m.autoEligible = eligible
	m.cfg.GraceMin = graceMin
	if m.role == "standby" {
		m.notePrimaryContactLocked()
	}
	return m.saveLocalStateLocked()
}

func (m *haManager) bumpPolicyLocked() {
	m.policyVersion++
	m.arbiterPolicyPending = strings.TrimSpace(m.opts.LeaseURL) != ""
}

func (m *haManager) confirmArbiterPolicy(ctx context.Context, version uint64) error {
	if err := m.publishArbiterPolicy(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if version != m.policyVersion {
		return errHAStaleConfig
	}
	if m.arbiterPolicyPending {
		m.arbiterPolicyPending = false
		if err := m.saveLocalStateLocked(); err != nil {
			m.arbiterPolicyPending = true
			return err
		}
	}
	return nil
}

func (m *haManager) pushPolicyToStandbys(ctx context.Context) error {
	m.mu.RLock()
	if m.role != "primary" {
		m.mu.RUnlock()
		return errHALeaseLocked
	}
	type target struct {
		ws       WarmStandby
		ver      uint64
		eligible bool
		grace    int
	}
	version := m.policyVersion
	var targets []target
	for _, ws := range m.cfg.WarmStandbys {
		ver, elig, grace := m.standbyPolicyForLocked(ws)
		targets = append(targets, target{ws: ws, ver: ver, eligible: elig, grace: grace})
	}
	m.mu.RUnlock()

	arbErr := m.confirmArbiterPolicy(ctx, version)
	m.tellVoter(ctx)

	for _, t := range targets {
		pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		pushErr := m.sendStandbyPolicy(pctx, t.ws, t.ver, t.eligible, t.grace)
		cancel()

		m.mu.Lock()
		if m.policyVersion == t.ver {
			if idx := m.findWarmLocked(t.ws.ID); idx >= 0 && m.cfg.WarmStandbys[idx].URL == t.ws.URL {
				wantPending := pushErr != nil
				if m.cfg.WarmStandbys[idx].PolicySyncPending != wantPending {
					m.cfg.WarmStandbys[idx].PolicySyncPending = wantPending
					if err := m.saveConfigLocked(); err != nil {
						m.mu.Unlock()
						return err
					}
				}
			}
		}
		m.mu.Unlock()
	}
	return arbErr
}

// pushSnapshotToStandby streams a consistent, versioned herd.db snapshot and
// current auto-failover policy to a confirmed warm standby Hub using the
// dedicated long transfer timeout and streaming gzip compression (falling back
// cleanly to uncompressed for older peers that do not accept gzip pushes).
func (m *haManager) pushSnapshotToStandby(ctx context.Context, standby WarmStandby, epoch uint64) (int64, int64, uint64, string, error) {
	self, err := m.identity()
	if err != nil {
		return 0, 0, 0, "", err
	}
	snap, _, err := m.buildVersionedDBSnapshotFile(ctx, "", 0)
	if err != nil {
		return 0, 0, 0, "", err
	}
	defer snap.cleanup()
	if epoch == 0 {
		epoch = snap.epoch
	}

	m.mu.RLock()
	final := m.role == "fenced" && m.failover.State == "switching"
	pVer, eligible, grace := m.standbyPolicyForLocked(standby)
	m.mu.RUnlock()

	if final {
		m.watch.lap("build")
	}
	var check HASwitchStep
	client := m.transferClient()
	sendOnce := func(compress bool) (elapsed int64, status int, acceptEnc string, errMsg string, reqErr error) {
		var (
			body     io.Reader
			pr       *io.PipeReader
			pipeDone chan struct{}
			rawFile  *os.File
		)
		if compress {
			var pw *io.PipeWriter
			pr, pw = io.Pipe()
			pipeDone = make(chan struct{})
			go func() {
				defer close(pipeDone)
				f, err := os.Open(snap.path)
				if err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				defer f.Close()
				gz, err := gzip.NewWriterLevel(pw, gzip.BestSpeed)
				if err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				if _, err := io.Copy(gz, f); err != nil {
					_ = gz.Close()
					_ = pw.CloseWithError(err)
					return
				}
				_ = pw.CloseWithError(gz.Close())
			}()
			body = pr
		} else {
			var err error
			rawFile, err = os.Open(snap.path)
			if err != nil {
				return 0, 0, "", "", err
			}
			defer rawFile.Close()
			body = rawFile
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, standby.URL+"/api/ha/sync/push", body)
		if err != nil {
			if pr != nil {
				_ = pr.Close()
				<-pipeDone
			}
			return 0, 0, "", "", err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		if compress {
			req.Header.Set("Content-Encoding", "gzip")
		} else {
			req.ContentLength = snap.size
		}
		req.Header.Set(haPeerTokenHeader, m.peerTokenFor(standby))
		req.Header.Set(haPrimaryHeader, self.ID)
		req.Header.Set("X-Duomu-HA-Epoch", strconv.FormatUint(epoch, 10))
		if final {
			req.Header.Set("X-Duomu-HA-Final", "1")
		}
		req.Header.Set("X-Duomu-HA-Seq", strconv.FormatUint(snap.seq, 10))
		req.Header.Set("X-Duomu-HA-SHA256", snap.sha256)
		req.Header.Set("X-Duomu-HA-Policy-Ver", strconv.FormatUint(pVer, 10))
		if eligible {
			req.Header.Set("X-Duomu-HA-Auto-Eligible", "1")
		} else {
			req.Header.Set("X-Duomu-HA-Auto-Eligible", "0")
		}
		req.Header.Set("X-Duomu-HA-Grace-Min", strconv.Itoa(grace))

		started := time.Now()
		resp, err := client.Do(req)
		elapsed = max(int64(1), time.Since(started).Milliseconds())
		if pr != nil {
			_ = pr.Close()
			<-pipeDone
		}
		if err != nil {
			return elapsed, 0, "", "", err
		}
		defer resp.Body.Close()
		acceptEnc = resp.Header.Get("Accept-Encoding")
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusMethodNotAllowed {
			return elapsed, resp.StatusCode, acceptEnc, "", errHARouterUpgrade
		}
		if resp.StatusCode != http.StatusOK {
			var eb struct{ Error string }
			_ = json.Unmarshal(respBody, &eb)
			errMsg = eb.Error
			if errMsg == "" {
				errMsg = fmt.Sprintf("standby sync push returned HTTP %d", resp.StatusCode)
			}
			return elapsed, resp.StatusCode, acceptEnc, errMsg, errors.New(errMsg)
		}
		if final && resp.Header.Get("X-Duomu-HA-Uploads") != "verified" {
			return elapsed, resp.StatusCode, acceptEnc, "", errors.New("standby did not verify uploads")
		}
		check = ownStep("check", resp.Header)
		return elapsed, resp.StatusCode, acceptEnc, "", nil
	}

	elapsed, status, acceptEnc, errMsg, pushErr := sendOnce(true)
	if pushErr != nil && (status == http.StatusUnsupportedMediaType ||
		(status == http.StatusConflict && !acceptsGzipEncoding(acceptEnc) && strings.Contains(strings.ToLower(errMsg), "checksum"))) {
		elapsed, _, _, _, pushErr = sendOnce(false)
	}
	if pushErr != nil {
		return elapsed, 0, 0, "", pushErr
	}
	if final {
		m.watch.lap("transfer", check)
	}
	return elapsed, snap.size, snap.seq, snap.sha256, nil
}

type pulledSnapshot struct {
	Fenced       bool
	Data         []byte
	Epoch        uint64
	Seq          uint64
	SHA256       string
	HasPolicy    bool
	PolicyVer    uint64
	AutoEligible bool
	GraceMin     int
}

type pulledSnapshotFile struct {
	NotModified  bool
	Fenced       bool
	FilePath     string
	SizeBytes    int64
	Epoch        uint64
	Seq          uint64
	SHA256       string
	From         string // see haOwner
	Compressed   bool
	HasPolicy    bool
	PolicyVer    uint64
	AutoEligible bool
	GraceMin     int
	Build        HASwitchStep
}

// pullSnapshotToFile streams a consistent, versioned herd.db snapshot from a
// peer Hub directly into an exclusive temp file inside destDir using the
// dedicated long transfer timeout, Accept-Encoding: gzip negotiation, and
// optional If-None-Match 304 skipping.
//
// A standby may get only the changes to the snapshot it has. If they do not
// give the snapshot of the peer, it gets the whole one.
func (m *haManager) pullSnapshotToFile(ctx context.Context, peerURL, peerTok, ifNoneMatch string, haveEpoch uint64, destDir string) (pulledSnapshotFile, error) {
	base := m.openPullBase(ifNoneMatch)
	if base != nil {
		defer base.Close()
	}
	out, err := m.pullSnapshotOnce(ctx, peerURL, peerTok, ifNoneMatch, haveEpoch, destDir, base)
	if errors.Is(err, errHADelta) {
		log.Printf("ha standby: %v; getting the whole snapshot", err)
		return m.pullSnapshotOnce(ctx, peerURL, peerTok, "", 0, destDir, nil)
	}
	return out, err
}

func (m *haManager) pullSnapshotOnce(ctx context.Context, peerURL, peerTok, ifNoneMatch string, haveEpoch uint64, destDir string, base *os.File) (pulledSnapshotFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peerURL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		return pulledSnapshotFile{}, err
	}
	req.Header.Set(haPeerTokenHeader, peerTok)
	req.Header.Set(haRouterCapabilityHeader, haRouterCapability)
	req.Header.Set("Accept-Encoding", "gzip")
	if m.Role() == "standby" {
		req.Header.Set(haDeltaHeader, haDeltaFormat)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", `"`+ifNoneMatch+`"`)
		if haveEpoch > 0 {
			req.Header.Set("X-Duomu-HA-Have-Epoch", strconv.FormatUint(haveEpoch, 10))
		}
	}
	if adv := strings.TrimSpace(m.opts.AdvertiseURL); adv != "" {
		req.Header.Set("X-Duomu-HA-Standby-URL", adv)
	}
	if name := m.primaryName(); name != "" {
		req.Header.Set("X-Duomu-HA-Standby-Name", name)
	}
	resp, err := m.transferClient().Do(req)
	if err != nil {
		return pulledSnapshotFile{}, err
	}
	defer resp.Body.Close()

	if (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotModified) && resp.Header.Get(haRouterCapabilityHeader) != haRouterCapability {
		return pulledSnapshotFile{}, errHARouterUpgrade
	}
	ep, _ := strconv.ParseUint(resp.Header.Get("X-Duomu-HA-Epoch"), 10, 64)
	seq, _ := strconv.ParseUint(resp.Header.Get("X-Duomu-HA-Seq"), 10, 64)
	wantSHA := strings.TrimSpace(resp.Header.Get("X-Duomu-HA-SHA256"))
	out := pulledSnapshotFile{
		Fenced: resp.Header.Get("X-Duomu-HA-Fenced") == "1",
		Epoch:  ep,
		Seq:    seq,
		SHA256: wantSHA,
		From:   resp.Header.Get(haPrimaryHeader),
	}
	out.Build = ownStep("build", resp.Header)
	if rawVer := strings.TrimSpace(resp.Header.Get("X-Duomu-HA-Policy-Ver")); rawVer != "" {
		out.HasPolicy = true
		out.PolicyVer, _ = strconv.ParseUint(rawVer, 10, 64)
		out.AutoEligible = strings.TrimSpace(resp.Header.Get("X-Duomu-HA-Auto-Eligible")) == "1"
		out.GraceMin, _ = strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Duomu-HA-Grace-Min")))
	}

	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		out.NotModified = true
		return out, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return pulledSnapshotFile{}, errors.New(eb.Error)
		}
		return pulledSnapshotFile{}, fmt.Errorf("peer snapshot returned HTTP %d", resp.StatusCode)
	}
	if m.Role() == "standby" { // checked again when it is committed
		if err := m.takesDataFrom(out.From); err != nil {
			return pulledSnapshotFile{}, err
		}
	}

	var (
		src       io.Reader = resp.Body
		gzr       *gzip.Reader
		gzrClosed bool
	)
	delta := resp.Header.Get(haDeltaHeader) != ""
	if delta {
		if base == nil || wantSHA == "" {
			return pulledSnapshotFile{}, fmt.Errorf("%w: not asked for or without a checksum", errHADelta)
		}
		src = snapdelta.NewReader(resp.Body, base)
	}
	ce := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch ce {
	case "", "identity":
	case "gzip":
		gzr, err = gzip.NewReader(io.LimitReader(resp.Body, haMaxSnapshotBytes+1))
		if err != nil {
			return pulledSnapshotFile{}, fmt.Errorf("invalid gzip snapshot from peer: %w", err)
		}
		defer func() {
			if !gzrClosed {
				_ = gzr.Close()
			}
		}()
		src = gzr
		out.Compressed = true
	default:
		return pulledSnapshotFile{}, fmt.Errorf("unsupported snapshot Content-Encoding %q", ce)
	}

	f, err := os.CreateTemp(destDir, ".tmp-pull-*")
	if err != nil {
		return pulledSnapshotFile{}, err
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
		return pulledSnapshotFile{}, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, haMaxSnapshotBytes+1))
	if copyErr != nil {
		_ = f.Close()
		if errors.Is(copyErr, snapdelta.ErrCorrupt) {
			copyErr = fmt.Errorf("%w: %v", errHADelta, copyErr)
		}
		return pulledSnapshotFile{}, copyErr
	}
	if n > haMaxSnapshotBytes {
		_ = f.Close()
		return pulledSnapshotFile{}, errors.New("peer snapshot exceeds maximum allowed size")
	}
	if gzr != nil {
		gzrClosed = true
		if err := gzr.Close(); err != nil {
			_ = f.Close()
			return pulledSnapshotFile{}, fmt.Errorf("corrupt gzip snapshot from peer: %w", err)
		}
	}
	if n == 0 {
		_ = f.Close()
		return pulledSnapshotFile{}, errors.New("empty snapshot payload from peer")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return pulledSnapshotFile{}, err
	}
	if err := f.Close(); err != nil {
		return pulledSnapshotFile{}, err
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" && !strings.EqualFold(gotHex, wantSHA) {
		if delta {
			return pulledSnapshotFile{}, fmt.Errorf("%w: checksum mismatch", errHADelta)
		}
		return pulledSnapshotFile{}, errors.New("peer snapshot checksum mismatch")
	}
	m.logPullKind(delta)
	out.FilePath = tmpPath
	out.SizeBytes = n
	out.SHA256 = gotHex
	cleanup = false
	return out, nil
}

// pullSnapshotFromPeer pulls a consistent, versioned herd.db snapshot from a
// peer Hub into memory (convenience wrapper used by tests).
func (m *haManager) pullSnapshotFromPeer(ctx context.Context, peerURL, peerTok string) (pulledSnapshot, error) {
	tmpDir, err := os.MkdirTemp("", "duomu-ha-pull-*")
	if err != nil {
		return pulledSnapshot{}, err
	}
	defer os.RemoveAll(tmpDir)
	pulled, err := m.pullSnapshotToFile(ctx, peerURL, peerTok, "", 0, tmpDir)
	if err != nil {
		return pulledSnapshot{}, err
	}
	data, err := os.ReadFile(pulled.FilePath)
	if err != nil {
		return pulledSnapshot{}, err
	}
	return pulledSnapshot{
		Fenced:       pulled.Fenced,
		Data:         data,
		Epoch:        pulled.Epoch,
		Seq:          pulled.Seq,
		SHA256:       pulled.SHA256,
		HasPolicy:    pulled.HasPolicy,
		PolicyVer:    pulled.PolicyVer,
		AutoEligible: pulled.AutoEligible,
		GraceMin:     pulled.GraceMin,
	}, nil
}

// ReceiveSyncSnapshot commits an in-memory snapshot payload via the streaming
// staging & verification pipeline.
func (m *haManager) ReceiveSyncSnapshot(ctx context.Context, epoch, seq uint64, wantSHA string, data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, errors.New("empty snapshot payload")
	}
	return m.receiveSyncSnapshotStream(ctx, "", epoch, seq, wantSHA, bytes.NewReader(data), nil)
}

// receiveSyncSnapshotStream streams a snapshot into an exclusive temp file
// inside a verified non-symlink ha-standby directory, checks uncompressed
// checksum and SQLite integrity, and commits it under strict monotonic
// (epoch, seq) ordering.
func (m *haManager) receiveSyncSnapshotStream(ctx context.Context, from string, epoch, seq uint64, wantSHA string, r io.Reader, closeSrc func() error) (int64, error) {
	if seq == 0 {
		return 0, errors.New("snapshot sequence number is required")
	}
	standbyDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return 0, err
	}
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
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, haMaxSnapshotBytes+1))
	if copyErr != nil {
		_ = f.Close()
		return 0, copyErr
	}
	if n > haMaxSnapshotBytes {
		_ = f.Close()
		return 0, errors.New("snapshot exceeds maximum allowed size")
	}
	if closeSrc != nil {
		if err := closeSrc(); err != nil {
			_ = f.Close()
			return 0, fmt.Errorf("corrupt compressed snapshot: %w", err)
		}
	}
	if n == 0 {
		_ = f.Close()
		return 0, errors.New("empty snapshot payload")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" && !strings.EqualFold(gotHex, strings.TrimSpace(wantSHA)) {
		return 0, errors.New("snapshot checksum mismatch")
	}
	if err := m.commitStagedSyncSnapshot(ctx, from, standbyDir, tmpPath, epoch, seq, gotHex, n); err != nil {
		return 0, err
	}
	m.mu.Lock()
	m.notePrimaryContactLocked()
	m.mu.Unlock()
	cleanup = false
	return n, nil
}

func statLocalRegularFile(path string) (uploadStamp, error) {
	if strings.TrimSpace(path) == "" {
		return uploadStamp{}, errors.New("empty path")
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return uploadStamp{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size <= 0 {
		return uploadStamp{}, errors.New("snapshot is not a non-empty regular file")
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil || realPath != path {
		return uploadStamp{}, errors.New("snapshot path contains symlink")
	}
	return haFileStamp(&st), nil
}

func hashLocalRegularFile(path string) (string, uploadStamp, error) {
	stampBefore, err := statLocalRegularFile(path)
	if err != nil {
		return "", uploadStamp{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", uploadStamp{}, err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, io.LimitReader(f, haMaxSnapshotBytes+1))
	closeErr := f.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", uploadStamp{}, err
	}
	stampAfter, err := statLocalRegularFile(path)
	if err != nil {
		return "", uploadStamp{}, err
	}
	if stampAfter != stampBefore {
		return "", uploadStamp{}, errors.New("snapshot modified during verification")
	}
	return hex.EncodeToString(h.Sum(nil)), stampAfter, nil
}

// verifyLocalStandbySnapshot checks that snapPath is an uncorrupted regular
// file matching wantSHA. When forceHash is false and the cached (dev, ino,
// size, mtime, ctime) stamp matches with a settled ctime (>2s old), it avoids
// re-hashing the whole DB on every 30s tick; after restart or any file change,
// it re-hashes and runs SQLite quick_check.
func (m *haManager) verifyLocalStandbySnapshot(ctx context.Context, snapPath, wantSHA string, forceHash bool) (uploadStamp, bool) {
	if snapPath == "" || wantSHA == "" {
		return uploadStamp{}, false
	}
	standbyDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return uploadStamp{}, false
	}
	expectedPrefix := standbyDir + string(filepath.Separator)
	if !strings.HasPrefix(snapPath, expectedPrefix) {
		return uploadStamp{}, false
	}
	curStamp, err := statLocalRegularFile(snapPath)
	if err != nil {
		return uploadStamp{}, false
	}
	const ctimeStableWindow = 2 * time.Second
	stableBefore := time.Now().Add(-ctimeStableWindow).UnixNano()

	if !forceHash {
		m.mu.RLock()
		cached := m.verifiedSnap
		m.mu.RUnlock()
		if cached.path == snapPath && strings.EqualFold(cached.sha256, wantSHA) &&
			cached.stamp == curStamp && curStamp.ctime < stableBefore {
			return curStamp, true
		}
	}

	gotHex, hashedStamp, err := hashLocalRegularFile(snapPath)
	if err != nil || !strings.EqualFold(gotHex, wantSHA) {
		return uploadStamp{}, false
	}
	if err := verifySQLiteQuickCheck(ctx, snapPath); err != nil {
		return uploadStamp{}, false
	}
	afterStamp, err := statLocalRegularFile(snapPath)
	if err != nil || afterStamp != hashedStamp {
		return uploadStamp{}, false
	}
	m.mu.Lock()
	if m.standbySnapPath == snapPath && strings.EqualFold(m.standbySnapSHA, wantSHA) {
		m.verifiedSnap = verifiedSnapStamp{
			path:   snapPath,
			sha256: wantSHA,
			stamp:  afterStamp,
		}
	}
	m.mu.Unlock()
	return afterStamp, true
}

// commitStagedSyncSnapshot verifies SQLite integrity of an already-staged temp
// file inside standbyDir and atomically publishes it as herd.db.snap under
// strict monotonic (epoch, seq) ordering. from is the hub that it is from, see
// haOwner.
func (m *haManager) commitStagedSyncSnapshot(ctx context.Context, from, standbyDir, tmpPath string, epoch, seq uint64, gotHex string, sizeBytes int64) error {
	if seq == 0 {
		return errors.New("snapshot sequence number is required")
	}
	if _, checked := m.justChecked(tmpPath); !checked {
		if err := verifySQLiteQuickCheck(ctx, tmpPath); err != nil {
			return err
		}
	}

	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()

	router, err := m.stageRouterSnapshot(ctx, tmpPath, epoch, seq)
	if err != nil {
		return fmt.Errorf("stage Router generation: %w", err)
	}
	finalPath := filepath.Join(standbyDir, "herd.db.snap")
	if fi, err := os.Lstat(finalPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing symlink snapshot destination")
	}

	// Keep commit serialization but release the HA state lock before disk cleanup.
	var prune bool
	defer func() {
		if prune {
			if err := pruneHARouterReplicas(standbyDir, router.Digest); err != nil {
				log.Printf("ha: prune router replicas: %v", err)
			}
		}
	}()
	// Re-verify lease role, epoch, and strict monotonic sequence right at commit time.
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.role == "primary" {
		return errors.New("cannot apply standby snapshot while acting as active primary")
	}
	if err := m.takesDataFromLocked(from); err != nil { // it may have changed since the data came
		return err
	}
	if epoch < m.cfg.Lease.Epoch {
		return fmt.Errorf("stale epoch %d < %d", epoch, m.cfg.Lease.Epoch)
	}
	if epoch < m.standbySnapEpoch {
		return fmt.Errorf("stale snapshot epoch %d < %d", epoch, m.standbySnapEpoch)
	}
	if epoch == m.standbySnapEpoch && seq <= m.standbySyncSeq && (from == "" || from == m.standbySnapFrom) { // each hub counts for itself
		return fmt.Errorf("stale snapshot sequence %d <= %d for epoch %d", seq, m.standbySyncSeq, epoch)
	}
	snapshotOwner, err := m.checkKBSnapshotOwner(tmpPath, finalPath)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return err
	}

	m.standbySyncBytes = sizeBytes
	m.routerStatus = router
	m.kbSnapshotOwner = snapshotOwner
	m.standbySnapFrom = from
	m.standbySnapPath = finalPath
	m.standbySnapSHA = gotHex
	m.standbySnapEpoch = epoch
	m.standbySyncSeq = seq
	m.primaryDownSince = time.Time{}
	if m.role == "standby" {
		m.notePrimaryContactLocked()
	}
	// A newer snapshot supersedes any previously installed passive receipt
	// and clears any 1-strike auto-promote failure pause on the old copy.
	m.installed = nil
	m.autoFailedSnapSHA = ""
	m.autoWaitReason = ""
	if stamp, err := statLocalRegularFile(finalPath); err == nil {
		m.verifiedSnap = verifiedSnapStamp{
			path:   finalPath,
			sha256: gotHex,
			stamp:  stamp,
		}
	} else {
		m.verifiedSnap = verifiedSnapStamp{}
	}
	if epoch > m.cfg.Lease.Epoch {
		m.cfg.Lease.Epoch = epoch
	}
	if err := m.recordSyncLocked(m.saveConfigLocked); err != nil {
		return fmt.Errorf("persist standby snapshot metadata: %w", err)
	}
	prune = router.Verified
	return nil
}

// recordSyncLocked counts a sync only if it can be saved. Otherwise the lag
// goes on growing.
func (m *haManager) recordSyncLocked(save func() error) error {
	before := m.standbySyncAt
	m.standbySyncAt = m.now()
	if err := save(); err != nil {
		m.standbySyncAt = before
		return err
	}
	m.standbySyncs++
	return nil
}

// PromoteLocal transitions this standby Hub into an active primary.
func (m *haManager) PromoteLocal(epoch uint64, action, holderName, holderURL string) (HALease, error) {
	return m.PromoteLocalWithExpect(epoch, action, holderName, holderURL, "", 0)
}

// PromoteLocalWithExpect transitions this standby Hub into an active primary:
//  1. Enforces monotonic epoch + idempotent same-epoch replay only.
//  2. Requires a verified snapshot on disk matching expectedSnapSHA/expectedSnapSeq
//     when supplied, and atomically installs & reloads herd.db, Auth, Super, and ExtHost.
//  3. Persists Role="primary", Lease, and LastTransition into local journal + DB.
//  4. Starts active runtime loops.
func (m *haManager) PromoteLocalWithExpect(epoch uint64, action, holderName, holderURL, expectedSnapSHA string, expectedSnapSeq uint64) (HALease, error) {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	return m.promoteUnasked(epoch, action, holderName, holderURL, expectedSnapSHA, expectedSnapSeq)
}

// promoteUnasked is for a promotion that no switch of the primary asked for, so
// nothing that one still has on the way may follow. Needs syncCommitMu.
func (m *haManager) promoteUnasked(epoch uint64, action, holderName, holderURL, expectedSnapSHA string, expectedSnapSeq uint64) (HALease, error) {
	m.mu.RLock()
	free := m.unpairedLocked()
	m.mu.RUnlock()
	if free {
		return HALease{}, errHAUnpaired
	}
	lease, err := m.promoteLocalLocked(epoch, action, holderName, holderURL, expectedSnapSHA, expectedSnapSeq, "")
	if err == nil {
		m.mu.Lock()
		m.claim.id = randomToken()
		m.mu.Unlock()
	}
	return lease, err
}

// promoteLocalLocked needs syncCommitMu. With a keysVersion the hub that wrote
// until now can go on, so this fails if the API keys cannot be used here.
func (m *haManager) promoteLocalLocked(epoch uint64, action, holderName, holderURL, expectedSnapSHA string, expectedSnapSeq uint64, keysVersion string) (_ HALease, retErr error) {
	if action == "" {
		action = "promote"
	}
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

	if m.role != "standby" {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, errHANotStandby
	}
	if m.bootLoadErr != "" {
		msg := m.bootLoadErr
		m.mu.Unlock()
		return HALease{}, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}

	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	snapSeq := m.standbySyncSeq
	snapEpoch := m.standbySnapEpoch
	foreign := m.cfg.Owner != nil && m.cfg.Owner.ID != "" && snapSHA != "" && m.standbySnapFrom != m.cfg.Owner.ID
	curEpoch := m.cfg.Lease.Epoch
	if action == "auto-promote" && (!m.autoEligible || m.policyVersion == 0 || m.cfg.GraceMin <= 0 || strings.TrimSpace(m.opts.LeaseURL) == "" && !m.primaryVotes) {
		m.mu.Unlock()
		return HALease{}, errHAPolicyRevoked
	}
	graceMin := m.cfg.GraceMin
	policyVer := m.policyVersion
	m.mu.Unlock()

	m.watch.start()
	defer func() {
		if t, _ := m.watch.end(); retErr == nil { // a refused takeover is tried again soon
			m.keepTiming(action, t, false, nil)
		}
	}()
	var promotedDeadline time.Time
	var leaseLocked bool
	defer func() {
		if leaseLocked {
			m.unlockLeaseOp()
		}
	}()
	if foreign {
		return HALease{}, errHAForeignSnap
	}
	if snapPath == "" || snapSHA == "" || snapEpoch == 0 || snapEpoch < curEpoch {
		return HALease{}, errHANoVerifiedSnap
	}
	if expectedSnapSHA != "" && !strings.EqualFold(snapSHA, strings.TrimSpace(expectedSnapSHA)) {
		return HALease{}, fmt.Errorf("%w: have %s want %s", errHASnapMismatch, snapSHA, expectedSnapSHA)
	}
	if expectedSnapSeq > 0 && snapSeq != expectedSnapSeq {
		return HALease{}, fmt.Errorf("%w: have seq %d want %d", errHASnapMismatch, snapSeq, expectedSnapSeq)
	}
	if _, checked := m.justChecked(snapPath); !checked || expectedSnapSHA == "" {
		if _, ok := m.verifyLocalStandbySnapshot(context.Background(), snapPath, snapSHA, true); !ok {
			return HALease{}, fmt.Errorf("%w: local standby snapshot failed on-disk digest check", errHASnapMismatch)
		}
	}
	router, err := m.checkedRouterSnapshot(context.Background(), snapPath, snapEpoch, snapSeq)
	if err != nil {
		m.rejectRouterSnapshot(err)
		return HALease{}, err
	}
	if strings.TrimSpace(m.opts.LeaseURL) != "" {
		if err := m.lockLeaseOp(context.Background()); err != nil {
			return HALease{}, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		leaseLocked = true
		ttl := m.effectiveLeaseTTL(graceMin)
		reason := action
		if action == "auto-promote" {
			reason = "auto_failover"
		}
		grant, deadline, err := m.acquireArbiterLeaseBounded(context.Background(), epoch, ttl, reason, policyVer)
		if err != nil {
			return HALease{}, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		if grant.Epoch > epoch {
			epoch = grant.Epoch
		}
		promotedDeadline = deadline
	} else if action == "auto-promote" {
		if epoch, err = m.voteToTakeOver(context.Background(), epoch, policyVer); err != nil {
			return HALease{}, err
		}
	}
	// Re-verify role, epoch, snapshot freshness, and auto-promote eligibility
	// under syncCommitMu immediately before swapping herd.db.
	m.mu.RLock()
	stillEligible := m.role == "standby" && m.cfg.Lease.Epoch == curEpoch &&
		m.standbySnapPath == snapPath && m.standbySnapSHA == snapSHA &&
		m.standbySnapEpoch > 0 && m.standbySnapEpoch >= curEpoch
	autoStillOK := action != "auto-promote" || (m.autoEligible && m.policyVersion == policyVer && policyVer > 0 && m.cfg.GraceMin > 0)
	m.mu.RUnlock()
	if !stillEligible || !autoStillOK {
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		if !autoStillOK {
			return HALease{}, errHAPolicyRevoked
		}
		return HALease{}, errHANoVerifiedSnap
	}
	m.watch.lap("verify")
	if m.srv != nil {
		if err := m.srv.reloadWithRouterSnapshot(snapPath, snapSHA, router); err != nil {
			if !promotedDeadline.IsZero() {
				_ = m.releaseArbiterLease(context.Background(), epoch)
			}
			return HALease{}, fmt.Errorf("load standby snapshot for promotion: %w", err)
		}
		if expectedSnapSHA == "" && m.srv.sup != nil { // not the final copy of a hub that had stopped writing
			if err := m.srv.sup.doubtUnsentDrafts(); err != nil {
				log.Printf("ha: mark drafts of the lost hub: %v", err)
				if !promotedDeadline.IsZero() {
					_ = m.releaseArbiterLease(context.Background(), epoch)
				}
				return HALease{}, fmt.Errorf("mark drafts of the lost hub: %w", err)
			}
		}
	}
	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}

	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	m.mu.Lock()
	now := m.now()
	if err := m.useKeysLocked(); err != nil { // under m.mu too, or a sync could still put some aside
		if keysVersion != "" {
			m.mu.Unlock()
			if !promotedDeadline.IsZero() {
				_ = m.releaseArbiterLease(context.Background(), epoch)
			}
			return HALease{}, err
		}
		log.Printf("ha: taking over without all API keys, enter them again: %v", err)
	}
	m.cancelActiveStandbyPullLocked()
	cfg, routerStatus := m.cfg, m.routerStatus
	m.primaryDownSince = time.Time{}
	m.role = "primary"
	m.routerStatus = router.status
	m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
	m.cfg.PersistedRole = "primary"
	m.cfg.Pending = nil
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
		Holder:      holderName,
		Stage:       "committed",
		CommittedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.routerStatus = "standby", cfg, routerStatus
		err = errors.Join(err, m.saveLocalStateLocked())
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, fmt.Errorf("persist promoted primary lease: %w", err)
	}
	lease := m.cfg.Lease
	m.mu.Unlock()
	m.watch.lap("start")
	m.wakeLeaseLoop()

	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return lease, nil
}

// DemoteLocal fences this Hub into passive standby mode: acquires haWriteMu
// BEFORE flipping role and disconnecting remote node tunnels (closing the
// concurrent attach race), stops active runtime loops, releases any arbiter
// lease, and persists PersistedRole="standby" + epoch.
func (m *haManager) DemoteLocal(epoch uint64, action, newHolder string) (HALease, error) {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	return m.demoteLocalLocked(epoch, action, "", newHolder, "")
}

// demoteLocalLocked leaves this Hub active if its API keys are not those of
// keysVersion, which the new holder has. Needs syncCommitMu.
func (m *haManager) demoteLocalLocked(epoch uint64, action, opID, newHolder, keysVersion string) (HALease, error) {
	if action == "" {
		action = "demote"
	}
	opID = strings.TrimSpace(opID)

	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return HALease{}, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return HALease{}, errHAStateUnknown
	}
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
			(opID == "" || m.cfg.LastTransition.OpID == opID) &&
			m.role == "standby" {
			cur := m.cfg.Lease
			m.mu.Unlock()
			return cur, nil
		}
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, fmt.Errorf("conflicting transition for epoch %d", epoch)
	}
	prevEpoch := m.cfg.Lease.Epoch
	m.mu.Unlock()

	if err := m.syncRouterBeforeFence(context.Background()); err != nil {
		return HALease{}, err
	}
	// Drain in-flight HTTP writes & node attachments, flip role to standby, and
	// disconnect all remote tunnels INSIDE haWriteMu.Lock() so no concurrent
	// nodeConnect can attach after DisconnectAllRemotes().
	if m.srv != nil {
		m.srv.haWriteMu.Lock()
	}
	if err := m.checkKeys(keysVersion); err != nil {
		if m.srv != nil {
			m.srv.haWriteMu.Unlock()
		}
		return HALease{}, err
	}
	m.mu.Lock()
	now := m.now()
	m.stopLeaseTimerLocked()
	m.setCommitLeaseLocked(time.Time{})
	m.leaseRenewGen++
	// A repeated demotion can change the HA epoch without installing the
	// last standby snapshot into the local DB. Retain its owner in that case.
	if m.role == "primary" {
		m.kbSnapshotOwner = nil
	}
	last := m.cfg.LastTransition
	wasActive := m.role == "primary" || last != nil && last.WasActive && m.standbySnapSHA == "" // demoted again
	m.kbPeerOwner, m.kbPeerID = nil, ""
	m.role = "standby"
	m.cfg.PersistedRole = "standby"
	m.cfg.Pending = nil
	m.leaseExpiresAt = time.Time{}
	m.primaryDownSince = time.Time{}
	// Invalidate pre-demotion standby snapshot state so this node can NEVER
	// auto-promote using a pre-term snapshot before receiving a valid snapshot
	// from the new primary epoch.
	m.standbySyncAt = time.Time{}
	m.standbySyncBytes = 0
	m.standbySnapPath = ""
	m.standbySnapFrom = ""
	m.standbySnapSHA = ""
	m.standbySnapEpoch = 0
	m.standbySyncSeq = 0
	m.installed = nil
	m.autoFailedSnapSHA = ""
	m.autoWaitReason = ""
	m.routerStatus = HARouterStatus{Supported: true, LagSec: -1}
	m.verifiedSnap = verifiedSnapStamp{}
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
		OpID:        opID,
		Holder:      newHolder,
		Stage:       "committed",
		CommittedAt: now,
		WasActive:   wasActive,
	}
	persistErr := m.saveConfigLocked()
	lease := m.cfg.Lease
	m.mu.Unlock()
	if m.srv != nil {
		if m.srv.herdr != nil {
			m.srv.herdr.DisconnectAllRemotes()
		}
		m.srv.haWriteMu.Unlock()
		m.srv.stopActiveRuntime()
	}
	if persistErr != nil {
		return HALease{}, fmt.Errorf("persist demoted standby lease: %w", persistErr)
	}
	_ = m.releaseArbiterLease(context.Background(), prevEpoch)
	return lease, nil
}

// AddWarmStandby probes (credential-free) and adds a new warm standby entry.
// When enable=true, binds the dedicated HA peer token, runs an initial snapshot
// sync so the standby has verified data, and distributes updated Hub candidates
// to connected working nodes.
func (m *haManager) AddWarmStandby(ctx context.Context, name, rawURL, peerTok string, enable, oldOff bool) (WarmStandby, error) {
	if !m.switchMu.TryLock() {
		return WarmStandby{}, errHASwitchBusy
	}
	defer m.switchMu.Unlock()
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
	if m.switchOpenLocked() && enable {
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
		Version:     probe.Version,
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
		if err := m.claimToEnable(ctx, &ws); err != nil {
			return WarmStandby{}, err
		}
		pushMS, _, _, _, pushErr := m.pushSnapshotToStandby(ctx, ws, epoch)
		if errors.Is(pushErr, errHARouterUpgrade) {
			return WarmStandby{}, pushErr
		}
		ph, lat, herr := m.queryConfirmedPeerHealth(ctx, ws)
		if herr != nil {
			return WarmStandby{}, fmt.Errorf("standby peer authentication/sync failed: %w", errors.Join(pushErr, herr))
		}
		if !ph.Router.Supported {
			return WarmStandby{}, errHARouterUpgrade
		}
		ws.Router = ph.Router
		if pushErr == nil {
			ws.Synced = true
			ws.LatencyMS = pushMS
			ws.SyncLagSec = 0
			ws.LastSyncAt = now
			ws.LastError = ""
		} else {
			ws.LatencyMS = lat
			ws.Synced = ph.Synced
			ws.SyncLagSec = ph.SyncLagSec
			ws.LastSyncAt = ph.LastSyncAt
			ws.LastError = pushErr.Error()
		}
	}
	if enable {
		if err := m.changeStandby(ctx, &ws, oldOff); err != nil {
			return WarmStandby{}, err
		}
	}

	m.mu.Lock()
	if m.switchOpenLocked() && enable {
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
		if m.role == "primary" && m.cfg.Pending == nil {
			m.provenEpoch = m.cfg.Lease.Epoch
		}
	}
	m.configVersion++
	m.bumpPolicyLocked()
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return WarmStandby{}, err
	}
	m.mu.Unlock()

	if err := m.pushPolicyToStandbys(ctx); err != nil {
		return WarmStandby{}, err
	}
	if enable {
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return ws.redacted(), nil
}

// UpdateWarmStandby edits a warm standby entry with configVersion CAS guard.
func (m *haManager) UpdateWarmStandby(ctx context.Context, id, name, rawURL, peerTok string, oldOff bool) (WarmStandby, error) {
	if !m.switchMu.TryLock() {
		return WarmStandby{}, errHASwitchBusy
	}
	defer m.switchMu.Unlock()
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
	if m.switchOpenLocked() && m.cfg.ActiveWarmID == id {
		m.mu.RUnlock()
		return WarmStandby{}, errHALeaseLocked
	}
	for _, s := range m.cfg.WarmStandbys {
		if s.ID != id && strings.EqualFold(s.Name, name) {
			m.mu.RUnlock()
			return WarmStandby{}, fmt.Errorf("standby %q already exists", name)
		}
	}
	urlChanged, inUse := existing.URL != cleanURL, m.cfg.ActiveWarmID == id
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
		if inUse {
			if err := m.claimToEnable(ctx, &updated); err != nil {
				return WarmStandby{}, err
			}
		}
		updated.Reachable = true
		updated.Synced = false
		updated.LatencyMS = probe.LatencyMS
		updated.SyncLagSec = -1
		updated.LastSyncAt = time.Time{}
		updated.LastProbeAt = m.now()
		updated.LastError = ""
		updated.Router = HARouterStatus{}
		if ph, lat, herr := m.queryConfirmedPeerHealth(ctx, updated); herr == nil {
			updated.Router = ph.Router
			updated.LatencyMS = lat
			updated.Synced = ph.Synced
			updated.SyncLagSec = ph.SyncLagSec
			updated.LastSyncAt = ph.LastSyncAt
			if ph.Version != "" {
				updated.Version = ph.Version
			}
		}
	} else if !existing.Reachable {
		return WarmStandby{}, fmt.Errorf("%w: %s", errHAProbeFailed, existing.LastError)
	}
	if urlChanged && inUse {
		if err := m.changeStandby(ctx, &updated, oldOff); err != nil {
			return WarmStandby{}, err
		}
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
	if m.switchOpenLocked() && m.cfg.ActiveWarmID == id {
		m.mu.Unlock()
		return WarmStandby{}, errHALeaseLocked
	}
	if m.cfg.ActiveWarmID == id && urlChanged && !updated.Router.Supported {
		m.mu.Unlock()
		return WarmStandby{}, errHARouterUpgrade
	}
	m.cfg.WarmStandbys[idx] = updated
	m.configVersion++
	isActive := m.cfg.ActiveWarmID == id
	if isActive && urlChanged {
		m.bumpPolicyLocked()
	}
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return WarmStandby{}, err
	}
	m.mu.Unlock()

	if isActive && urlChanged {
		if err := m.pushPolicyToStandbys(ctx); err != nil {
			return WarmStandby{}, err
		}
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return updated.redacted(), nil
}

// DeleteWarmStandby deletes a standby entry unless it currently holds the active lease.
func (m *haManager) DeleteWarmStandby(id string, oldOff bool) error {
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	m.mu.Lock()
	idx := m.findWarmLocked(id)
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("warm standby not found")
	}
	wasActive := m.cfg.ActiveWarmID == id
	if m.switchOpenLocked() && wasActive {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	removed := m.cfg.WarmStandbys[idx]
	m.mu.Unlock()
	if wasActive {
		if err := m.changeStandby(context.Background(), nil, oldOff); err != nil {
			return err
		}
	} else if err := m.releaseStandby(context.Background(), removed); err != nil {
		log.Printf("ha: release the removed standby: %v", err) // nobody uses it
	}
	m.mu.Lock()
	if idx = m.findWarmLocked(id); idx < 0 {
		m.mu.Unlock()
		return errors.New("warm standby not found")
	}
	m.cfg.WarmStandbys = append(m.cfg.WarmStandbys[:idx], m.cfg.WarmStandbys[idx+1:]...)
	if wasActive {
		m.cfg.ActiveWarmID = ""
	}
	m.configVersion++
	m.bumpPolicyLocked()
	pVer := m.policyVersion
	err := m.saveConfigLocked()
	m.mu.Unlock()
	if err == nil {
		err = m.confirmArbiterPolicy(context.Background(), pVer)
		// Explicitly revoke auto-failover eligibility on the removed standby.
		pctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		peerErr := m.sendStandbyPolicy(pctx, removed, pVer, false, 0)
		cancel()
		if peerErr != nil {
			log.Printf("ha: removed standby policy push failed: %v", peerErr)
		}
		if wasActive {
			go m.PushHubCandidatesToNodes(context.Background())
		}
	}
	return err
}

// SetActiveWarmStandby selects an existing warm standby (or "" to disable),
// enforcing configVersion + URL CAS verification after probing outside lock.
func (m *haManager) SetActiveWarmStandby(ctx context.Context, id string, oldOff bool) error {
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	m.mu.Lock()
	if m.switchOpenLocked() {
		m.mu.Unlock()
		return errHALeaseLocked
	}
	if id == "" {
		m.mu.Unlock()
		if err := m.changeStandby(ctx, nil, oldOff); err != nil {
			return err
		}
		m.mu.Lock()
		m.cfg.ActiveWarmID = ""
		m.configVersion++
		m.bumpPolicyLocked()
		err := m.saveConfigLocked()
		m.mu.Unlock()
		if err == nil {
			err = m.pushPolicyToStandbys(ctx)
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
	if err := m.claimToEnable(ctx, &target); err != nil {
		return err
	}
	pushMS, _, _, _, pushErr := m.pushSnapshotToStandby(ctx, target, epoch)
	if pushErr != nil {
		return fmt.Errorf("standby sync failed: %w", pushErr)
	}
	ph, _, err := m.queryConfirmedPeerHealth(ctx, target)
	if err != nil {
		return err
	}
	if !ph.Router.Supported {
		return errHARouterUpgrade
	}
	if err := m.changeStandby(ctx, &target, oldOff); err != nil {
		return err
	}

	m.mu.Lock()
	if m.switchOpenLocked() {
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
	m.cfg.WarmStandbys[idx].HubID = target.HubID
	m.cfg.WarmStandbys[idx].InstanceID = target.InstanceID
	m.cfg.WarmStandbys[idx].Router = ph.Router
	m.cfg.WarmStandbys[idx].SyncLagSec = 0
	m.cfg.WarmStandbys[idx].LastProbeAt = now
	m.cfg.WarmStandbys[idx].LastSyncAt = now
	m.cfg.WarmStandbys[idx].LastError = ""
	m.cfg.ActiveWarmID = id
	if m.role == "primary" && m.cfg.Pending == nil {
		m.provenEpoch = m.cfg.Lease.Epoch
	}
	m.configVersion++
	m.bumpPolicyLocked()
	err = m.saveConfigLocked()
	m.mu.Unlock()

	if err == nil {
		err = m.pushPolicyToStandbys(ctx)
		go m.PushHubCandidatesToNodes(context.Background())
	}
	return err
}

// SetGraceMin configures the auto-failover grace period (0, 5, 10, 15 minutes)
// and immediately propagates the versioned policy to all warm standbys.
func (m *haManager) SetGraceMin(min int) error {
	if !isValidGraceMin(min) {
		return errors.New("grace_min must be 0, 5, 10, or 15")
	}
	if min > 0 {
		if err := m.startVotes(context.Background()); errors.Is(err, errHAVotesNotSet) {
			return errors.Join(err, m.setGrace(0)) // nor was it on before, whatever was chosen then
		} else if err != nil {
			return err
		}
	}
	return m.setGrace(min)
}

func (m *haManager) setGrace(min int) error {
	voting := m.votesOn()
	if voting { // a round that asks for a longer lease ends first
		if err := m.lockLeaseOp(context.Background()); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.cfg.GraceMin = min
	m.bumpPolicyLocked()
	if active := m.activeWarmLocked(); m.votes.On && active != nil {
		active.PolicySyncPending = true
		// A shorter grace period must not find a lease made for a longer one.
		if short := computeLocalLeaseDeadline(m.now(), m.effectiveLeaseTTLLocked(min), 0); min > 0 && short.Before(m.leaseExpiresAt) {
			m.setLeaseDeadlineLocked(short)
		}
	}
	err := m.saveConfigLocked()
	m.mu.Unlock()
	if voting {
		m.unlockLeaseOp()
	}
	if err == nil {
		err = m.pushPolicyToStandbys(context.Background())
		m.mu.Lock()
		m.settleVotesLocked()
		m.mu.Unlock()
		m.wakeLeaseLoop()
	}
	return err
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
	needCatchup := !onStandby && ph.Router.Supported && (!ph.Router.Verified || !synced || !standby.Synced || standby.SyncLagSec > haLagThresholdSec || lagSec < 0 || lagSec > haLagThresholdSec || !standby.Reachable)
	if needCatchup {
		pushMS, _, _, _, pushErr := m.pushSnapshotToStandby(ctx, standby, epoch)
		if pushErr != nil {
			return m.Status(), fmt.Errorf("catchup sync failed: %w", pushErr)
		}
		ph, _, probeErr = m.queryConfirmedPeerHealth(ctx, standby)
		if probeErr != nil {
			return m.Status(), probeErr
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
			m.recordRouterHealthLocked(&m.cfg.WarmStandbys[idx], ph.Router)
			if needCatchup {
				m.kbPeerOwner = nil
			} else {
				m.kbPeerOwner, m.kbPeerID = ph.KB, standby.ID
			}
			m.cfg.WarmStandbys[idx].LatencyMS = latMS
			m.cfg.WarmStandbys[idx].SyncLagSec = lagSec
			m.cfg.WarmStandbys[idx].LastSyncAt = syncAt
			m.cfg.WarmStandbys[idx].LastProbeAt = now
			m.cfg.WarmStandbys[idx].LastError = ""
			if err := m.saveConfigLocked(); err != nil {
				m.mu.Unlock()
				return m.Status(), err
			}
		}
		if !onStandby && m.failover.State == "lagging" && synced && lagSec >= 0 && lagSec <= haLagThresholdSec {
			m.failover.State = "idle"
		}
	}
	m.mu.Unlock()
	if !ph.Router.Supported {
		return m.Status(), errHARouterUpgrade
	}
	return m.Status(), nil
}

// A capability change affects the arbiter policy as well as the standby.
// Queue both through the existing policy retry loop.
func (m *haManager) recordRouterHealthLocked(ws *WarmStandby, status HARouterStatus) bool {
	changed := ws.Router.Supported != status.Supported
	ws.Router = status
	if changed && m.cfg.ActiveWarmID == ws.ID {
		m.configVersion++
		m.bumpPolicyLocked()
		ws.PolicySyncPending = true
		return true
	}
	return false
}

// TriggerFailover executes a persistent, idempotent, split-brain-safe failover:
//   - "drill"/"promote": fence old primary + stop runtime + disconnect node tunnels
//   - drain writes -> push final snapshot -> promote standby (loads snapshot &
//     starts runtime) -> read real standby connected_nodes. If promote response
//     is lost, primary NEVER un-fences; it reconciles against standby health.
//   - "failback": demote & freeze standby -> reverse-pull final snapshot from
//     standby & atomically install/reload into primary -> un-fence primary &
//     restart active runtime.
//
// One switch runs at a time, from before it looks at the state of the standby.
// It claims the standby first (claimStandby), which rules out what earlier
// switches may still have on the way.
func (m *haManager) TriggerFailover(ctx context.Context, action string) (HAStatusResponse, error) {
	return m.triggerFailoverWithOp(ctx, action, "", false, nil, nil)
}

func (m *haManager) TriggerFailoverWithOp(ctx context.Context, action, opID string, onRestart func(opID string)) (HAStatusResponse, error) {
	return m.triggerFailoverWithOp(ctx, action, opID, false, nil, onRestart)
}

// triggerFailoverWithOp gets ready, and with mayStop does not stop the writes before it is closed.
func (m *haManager) triggerFailoverWithOp(ctx context.Context, action, opID string, inDrill bool, mayStop <-chan struct{}, onRestart func(opID string)) (HAStatusResponse, error) {
	if !m.switchMu.TryLock() {
		return m.Status(), errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	// The drill also owns the intervals between switches and retries.
	if !inDrill {
		m.mu.RLock()
		running := m.drill.running()
		m.mu.RUnlock()
		if running {
			return m.Status(), errHASwitchBusy
		}
	}
	st, err := m.switchOnce(ctx, action, strings.TrimSpace(opID), mayStop, onRestart)
	if errors.Is(err, errHASwitchChanged) {
		st, err = m.switchOnce(ctx, action, strings.TrimSpace(opID), mayStop, onRestart)
	}
	return st, err
}

func (m *haManager) switchOnce(ctx context.Context, action, reqOpID string, mayStop <-chan struct{}, onRestart func(opID string)) (retStatus HAStatusResponse, retErr error) {
	action = strings.TrimSpace(strings.ToLower(action))
	if action != "drill" && action != "failback" && action != "promote" {
		return m.Status(), errors.New("action must be drill, failback, or promote")
	}

	m.mu.RLock()
	if m.configLost {
		m.mu.RUnlock()
		return m.Status(), errHAConfigLost
	}
	active := m.activeWarmLocked()
	if active == nil {
		m.mu.RUnlock()
		return m.Status(), errHANoWarmActive
	}
	standby := *active
	pName := m.primaryName()
	localEpoch := m.cfg.Lease.Epoch
	provenEpoch := m.provenEpoch
	primaryWrites := m.role == "primary"
	lease := m.cfg.Lease
	onStandby := m.isLeaseHeldByStandbyLocked()
	isFenced := m.role == "fenced" || m.cfg.Lease.Fenced
	pending := m.cfg.Pending
	if pending != nil {
		cp := *pending
		pending = &cp
	}
	hasValidFailbackReceipt := action == "failback" && pending != nil && pending.Stage == "failback_installed" &&
		m.installed != nil && m.installed.State == "installed" && !m.receiptExpiredLocked(m.installed)
	m.mu.RUnlock()

	if onStandby && (lease.HolderID != standby.ID || lease.HolderURL != "" && lease.HolderURL != standby.URL) {
		return m.Status(), fmt.Errorf("%s takes writes, but the selected standby is %s at %s", lease.Holder, standby.Name, standby.URL)
	}
	if pending != nil && (pending.TargetID != standby.ID || pending.TargetURL != standby.URL) {
		return m.Status(), fmt.Errorf("the unfinished switch is with another standby than the selected %s at %s", standby.Name, standby.URL)
	}
	if action == "failback" {
		if !onStandby && !isFenced && (pending == nil || pending.Action != "failback") {
			return m.Status(), errors.New("already running on primary")
		}
		// If we already installed and restarted with a valid receipt, resume
		// directly without re-pulling from standby.
		if hasValidFailbackReceipt {
			err := m.resumeInstalledFailbackLocked(ctx, standby)
			return m.Status(), err
		}
	} else {
		if !standby.Router.Supported {
			return m.Status(), errHARouterUpgrade
		}
		if onStandby && (pending == nil || pending.Action != action) || pending != nil && pending.Action == "failback" {
			return m.Status(), errors.New("already running on standby")
		}
		if action == "drill" && pending == nil && (!standby.Reachable || !standby.caughtUp()) {
			return m.Status(), errHANeedCatchup
		}
	}

	opID := reqOpID
	if action == "failback" && pending != nil && (pending.Stage == "failback_sync_pending" || pending.Stage == "failback_installing" || pending.Stage == "failback_installed") {
		// Preserve the opID that standby was demoted with (may be "" on legacy/manual DemoteLocal).
		opID = pending.OpID
	} else if opID == "" && pending != nil && pending.OpID != "" && pending.Action == action {
		opID = pending.OpID
	} else if opID == "" {
		opID = randomToken()
	}

	resumed := pending != nil
	m.watch.start()
	defer func() {
		if t, stopped := m.watch.end(); stopped {
			m.keepTiming(action, t, resumed, retErr)
		}
	}()

	m.forgetDrill()
	defer m.dropLiveCopy()
	savedHub := standby.HubID
	savedInst := standby.InstanceID
	if pending != nil {
		if pending.TargetHubID != "" {
			savedHub = pending.TargetHubID
		}
		if pending.TargetInstanceID != "" {
			savedInst = pending.TargetInstanceID
		}
	}
	standby.HubID = savedHub
	standby.InstanceID = savedInst
	peer, copied, err := m.prepareAndClaim(ctx, action, standby, primaryWrites, onStandby && pending == nil, mayStop)
	// A claim only reserves an ID, even when its response is lost. Until
	// we request finish, no peer can continue this copy on our behalf.
	// Release exactly the acknowledged source on every earlier return.
	defer func() {
		if copied.sourceID != "" {
			m.closeLive(copied.sourceID)
		}
	}()
	if err != nil {
		if errors.Is(err, errHAStateUnknown) && !primaryWrites {
			return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, "unknown", err)
		}
		return m.Status(), err
	}
	if savedHub != "" && peer.Hub != savedHub {
		mismatchErr := fmt.Errorf("%w: standby identity changed (%q != %q): cannot trust standby state", errHAStateUnknown, peer.Hub, savedHub)
		if !primaryWrites {
			return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, "unknown", mismatchErr)
		}
		return m.Status(), mismatchErr
	}
	if savedInst != "" && peer.InstanceID != savedInst {
		mismatchErr := fmt.Errorf("%w: standby instance changed (%q != %q): cannot trust standby state", errHAStateUnknown, peer.InstanceID, savedInst)
		if !primaryWrites {
			return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, "unknown", mismatchErr)
		}
		return m.Status(), mismatchErr
	}
	if pending != nil && pending.TargetInstanceID == "" && savedInst == "" {
		// Never add an identity afterwards to a pending handover that lacks one.
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, "unknown",
			fmt.Errorf("%w: pending handover lacks peer instance identity; verify isolation manually", errHAStateUnknown))
	}
	if savedHub == "" && peer.Hub != "" && primaryWrites && pending == nil {
		savedHub = peer.Hub
		standby.HubID = peer.Hub
		m.mu.Lock()
		m.recordVerifiedWarmHubLocked(standby.ID, standby.URL, peer.Hub, "")
		m.mu.Unlock()
	}
	if savedInst == "" {
		// Standbys without an InstanceID must be paired explicitly while primary
		// is clearly the sole writer and nothing is pending (never backfilled
		// implicitly during a switch or onto a pending handover).
		if !primaryWrites || pending != nil {
			return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, "unknown",
				fmt.Errorf("%w: standby lacks persistent instance identity (old pairing upgraded while standby is serving; keep serving on standby and follow the upgrade/recovery runbook)", errHAStateUnknown))
		}
		return m.Status(), errors.New("standby lacks persistent instance identity: re-pair standby while primary is the sole writer")
	}

	// For failback, inspect the authoritative arbiter state too BEFORE choosing
	// the transition epoch or replaying a persisted Pending transition so an
	// outage auto-failover (which bumped standby/arbiter epoch while primary was
	// fenced) never traps failback in a stale conflicting epoch.
	var (
		resumeStage      string
		nextEpoch        = max(localEpoch, peer.Epoch) + 1
		standbyIsPassive = peer.Role != "primary"
	)
	next := haNextPromote
	if !primaryWrites || pending != nil {
		next = nextOfSwitch(action, lease, pending, provenEpoch, peer)
	}
	if next == haNextNone {
		peerRole, rejectErr := nextOfSwitchReject(standby.Name, lease, pending, provenEpoch, peer)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, 1, peerRole, rejectErr)
	}
	if action != "failback" {
		switch {
		case next == haNextDone: // an earlier try got through
			matchedOp := opID
			if pending != nil && opID != "" && peer.Epoch >= pending.Epoch && peer.SettledOpID != opID {
				matchedOp = ""
			}
			st, ferr := m.finishPromotionWithWarnings(ctx, standby, action, matchedOp, peer.Epoch, 0, peer.Warnings)
			if ferr == nil && opID != "" && matchedOp == "" {
				m.mu.Lock()
				m.lastOp = &HALastOp{
					ID:         opID,
					Action:     action,
					State:      "failed",
					Error:      fmt.Sprintf("%s became primary at epoch %d under a different operation", standby.Name, peer.Epoch),
					FinishedAt: m.now(),
				}
				_ = m.saveLocalStateLocked()
				m.mu.Unlock()
				st = m.Status()
				ferr = fmt.Errorf("%s became primary at epoch %d under a different operation", standby.Name, peer.Epoch)
			}
			return st, ferr
		default:
			pending = nil
		}
	} else {
		var (
			arbGrant HALeaseGrant
			arbErr   error
		)
		if strings.TrimSpace(m.opts.LeaseURL) != "" {
			qctx, qcancel := context.WithTimeout(ctx, 4*time.Second)
			arbGrant, arbErr = m.queryArbiterStatus(qctx)
			qcancel()
			if arbErr == nil {
				nextEpoch = max(nextEpoch, arbGrant.Epoch+1)
			}
		}
		switch {
		case next == haNextDemote:
		case next == haNextWrite:
			// A drill or promotion broke off. This claim has ruled it out.
			if pending != nil {
				nextEpoch = max(nextEpoch, pending.Epoch)
			}
			return m.Status(), m.takeWritesAgain(ctx, peer.ID, standby, nextEpoch, nil)
		case next == haNextPull && (pending.Stage == "failback_installing" || pending.Stage == "failback_installed"):
			resumeStage = pending.Stage
			if arbErr != nil || arbGrant.Expired || arbGrant.HolderID == "" || arbGrant.HolderID == m.leaseHolderID() {
				nextEpoch = max(pending.Epoch, nextEpoch-1)
			}
		case next == haNextPull:
			resumeStage = "failback_sync_pending"
			nextEpoch = pending.Epoch
		}
	}

	fromName, toName := pName, standby.Name
	if action == "failback" {
		fromName, toName = standby.Name, pName
	}
	now := m.now()
	m.mu.Lock()
	before := m.failover
	m.failover = HAFailoverState{
		State:     "switching",
		Action:    action,
		OpID:      opID,
		FromName:  fromName,
		ToName:    toName,
		TargetID:  standby.ID,
		Step:      1,
		StartedAt: now,
		UpdatedAt: now,
	}
	stepDelay := m.stepDelay
	m.mu.Unlock()

	defer func() {
		if retErr == nil {
			return
		}
		updated := false
		m.mu.Lock()
		if m.failover.State == "switching" {
			m.failover.State = "uncertain"
			m.failover.Error = retErr.Error()
			m.failover.UpdatedAt = m.now()
			updated = true
		}
		m.mu.Unlock()
		if updated {
			retStatus = m.Status()
		}
	}()

	waitStep := func() {
		if stepDelay > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(stepDelay):
			}
		}
	}

	// Make sure of the API keys while one hub still takes writes, and leave it
	// at that if they cannot be had. With none left a switch is the way out, and
	// missing keys do not stop it.
	var (
		keysErr     error
		keysVersion string
	)
	notSwitched := func(err error) (HAStatusResponse, error) {
		before.Error, before.UpdatedAt = err.Error(), m.now()
		m.mu.Lock()
		m.failover = before
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("not switched: %w", err)
	}
	if action == "failback" {
		keysVersion, keysErr = m.pullKeys(ctx, standby.URL, m.peerTokenFor(standby))
	} else {
		keysVersion, keysErr = m.giveKeys(ctx, standby)
	}
	if standbyIsPassive && !primaryWrites {
		keysVersion = "" // nor does it matter if they changed
		if keysErr != nil {
			log.Printf("ha: switching without the API keys: %v", keysErr)
		}
	} else if keysErr != nil {
		return notSwitched(keysErr)
	}

	// ───────────────────────────── DRILL / PROMOTE (primary -> standby)
	if action == "drill" || action == "promote" {
		if err := m.syncRouterBeforeFence(ctx); err != nil {
			return notSwitched(err)
		}
		// Step 1: Acquire haWriteMu.Lock(), flip role to fenced + persist local
		// journal, and disconnect remote node tunnels INSIDE haWriteMu.Lock() so
		// no concurrent nodeConnect can attach after DisconnectAllRemotes().
		if m.srv != nil {
			m.srv.haWriteMu.Lock()
		}
		if primaryWrites {
			if err := m.checkKeys(keysVersion); err != nil {
				if m.srv != nil {
					m.srv.haWriteMu.Unlock()
				}
				return notSwitched(err)
			}
		}
		m.watch.writesStop("prepare")
		m.mu.Lock()
		prevEpoch := m.cfg.Lease.Epoch
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.role = "fenced"
		m.cfg.PersistedRole = "fenced"
		m.cfg.Lease.Fenced = true
		m.cfg.Lease.Epoch = max(m.cfg.Lease.Epoch, nextEpoch-1) // what the standby has is not from a later one
		m.leaseExpiresAt = time.Time{}
		m.cfg.Pending = &HATransition{
			Epoch:            nextEpoch,
			Action:           action,
			OpID:             opID,
			TargetID:         standby.ID,
			TargetURL:        standby.URL,
			TargetHubID:      savedHub,
			TargetInstanceID: savedInst,
			Holder:           standby.Name,
			Stage:            "fenced",
			StartedAt:        now,
		}
		persistErr := m.saveConfigLocked()
		m.failover.Step = 2
		m.failover.UpdatedAt = m.now()
		m.mu.Unlock()
		if m.srv != nil {
			if m.srv.herdr != nil {
				m.srv.herdr.DisconnectAllRemotes()
			}
			m.srv.haWriteMu.Unlock()
			m.srv.stopActiveRuntime()
		}
		// giveUp settles the fenced primary via reconcileUncertainPromote: verifies
		// savedHub + readable record, never trusts stepped-down standby, and
		// re-acquires writes only via normal claim + lease/vote when standby never wrote.
		giveUp := func(step int, cause error) (HAStatusResponse, error) {
			sb := standby
			sb.HubID = savedHub
			sb.InstanceID = savedInst
			return m.reconcileUncertainPromote(ctx, sb, action, opID, nextEpoch, step, cause)
		}
		if persistErr != nil {
			return giveUp(1, fmt.Errorf("step 1 persist fence: %w", persistErr))
		}
		_ = m.releaseArbiterLease(ctx, prevEpoch)
		waitStep()
		m.watch.lap("stop_tasks")

		// Step 2: Push final consistent snapshot of fenced primary DB at current epoch
		// (nextEpoch is reserved strictly for Step 3 Promote) and bind its SHA+seq.
		var pushMS int64
		var finalSeq uint64
		var finalSHA string
		snapEpoch := nextEpoch
		if snapEpoch > 1 {
			snapEpoch = nextEpoch - 1
		}
		if pending == nil || (pending.Stage != "promote_sent" && pending.Stage != "promote_uncertain") {
			var err error
			if copied.ready {
				// From here a lost response can hide ongoing work. The receiver
				// releases the source, or giveUp reconciles the roles first.
				copied.sourceID = ""
				finalSeq, finalSHA, err = m.finishLiveOnStandby(ctx, standby)
			} else {
				pushMS, _, finalSeq, finalSHA, err = m.pushSnapshotToStandby(ctx, standby, snapEpoch)
			}
			if err != nil {
				return giveUp(2, fmt.Errorf("step 2 snapshot push: %w", err))
			}
		}

		// Phase 1 (Install): ask standby to verify, preserve pre-swap DB, swap
		// files, persist passive Installed receipt, and exec-restart itself.
		m.mu.Lock()
		m.cfg.Pending.Stage = "install_sent"
		m.cfg.Pending.ExpectedSHA = finalSHA
		m.cfg.Pending.ExpectedSeq = finalSeq
		m.failover.Step = 2
		m.failover.UpdatedAt = m.now()
		persistErr = m.saveConfigLocked()
		m.mu.Unlock()
		if persistErr != nil {
			return giveUp(2, fmt.Errorf("step 2 persist install_sent: %w", persistErr))
		}
		installPayload := haInstallRequest{
			OpID:              opID,
			Action:            action,
			ExpectedSnapEpoch: snapEpoch,
			ExpectedSnapSHA:   finalSHA,
			ExpectedSnapSeq:   finalSeq,
			KeysVersion:       keysVersion,
			SwitchID:          peer.ID,
		}
		var installResp haInstallResponse
		if err := m.callPeer(ctx, m.transferClient(), standby, http.MethodPut, standby.URL+haInstallPath, installPayload, &installResp); err != nil {
			if isPeerTooOld(err) {
				return giveUp(2, errHAPeerTooOld)
			}
			var statusErr haPeerStatusError
			if errors.As(err, &statusErr) && statusErr.code >= 400 && statusErr.code < 500 {
				return giveUp(2, fmt.Errorf("step 2 install standby: %w", err))
			}
			// Transient disconnect/503 may mean standby started exec right as it answered.
		}

		// Wait for standby to return from its install restart and obtain fresh Claim #2.
		peer2, err := m.waitStandbyInstalledAfterExec(ctx, standby, savedHub, savedInst, opID, action, snapEpoch, finalSeq, finalSHA)
		if err != nil {
			return giveUp(2, fmt.Errorf("step 2 wait standby restart: %w", err))
		}

		// Step 3 (Point of No Return + Phase 2 Promote): persist promote_sent
		// BEFORE RPC so a crash or lost response NEVER silently resumes primary.
		m.mu.Lock()
		m.cfg.Pending.Stage = "promote_sent"
		m.failover.Step = 3
		m.failover.UpdatedAt = m.now()
		persistErr = m.saveConfigLocked()
		m.mu.Unlock()
		if persistErr != nil {
			return giveUp(3, fmt.Errorf("step 3 persist pending promote: %w", persistErr))
		}
		waitStep()

		promotePayload := map[string]any{
			"epoch":               nextEpoch,
			"action":              action,
			"op_id":               opID,
			"holder":              standby.Name,
			"holder_url":          standby.URL,
			"expected_snap_epoch": snapEpoch,
			"keys_version":        keysVersion,
			"switch_id":           peer2.ID,
		}
		if finalSHA != "" {
			promotePayload["expected_snap_sha"] = finalSHA
			promotePayload["expected_snap_seq"] = finalSeq
		}
		var promoted haPromoted
		if err := m.callPeer(ctx, m.transferClient(), standby, http.MethodPut, standby.URL+"/api/ha/promote", promotePayload, &promoted); err != nil {
			// The answer may be lost. It may even be promoted later.
			m.mu.Lock()
			m.cfg.Pending.Stage = "promote_uncertain"
			saveErr := m.saveConfigLocked()
			m.mu.Unlock()
			return giveUp(3, errors.Join(fmt.Errorf("step 3 promote standby: %w", err), saveErr))
		}
		m.watch.writesStart("take_over", promoted.Steps...)

		waitStep()
		warnings := promoted.Warnings
		if len(warnings) == 0 {
			warnings = installResp.Warnings
		}
		return m.finishPromotionWithWarnings(ctx, standby, action, opID, nextEpoch, pushMS, warnings)
	}

	// ───────────────────────────── FAILBACK (standby -> primary with crash-safe reverse sync + restart)
	needDemote := resumeStage == ""
	demoted := !needDemote
	needAbortReexec := false
	defer func() {
		if retErr != nil && demoted && m.Role() != "primary" {
			undoErr := m.undoFailback(ctx, standby, retErr)
			if errors.Is(retErr, errHADBSwapClosed) && !errors.Is(undoErr, errHADBSwapClosed) {
				retErr = fmt.Errorf("%w: %w", errHADBSwapClosed, undoErr)
			} else {
				retErr = undoErr
			}
			retStatus = m.Status()
		}
		// When the live DB was closed and onRestart == nil (non-HTTP caller such
		// as drill), trigger passive re-exec here so the process never keeps
		// serving on closed handles. For HTTP haFailover (onRestart != nil),
		// haFailover flushes the 409 response first and then calls haReexec.
		if needAbortReexec && onRestart == nil && m.srv != nil && m.srv.haReexec != nil {
			go m.srv.haReexec("ha_install_abort")
		}
	}()

	if needDemote {
		notDemoted := func(err error) (HAStatusResponse, error) {
			m.mu.Lock()
			m.cfg.Pending = nil
			saveErr := m.saveConfigLocked()
			m.mu.Unlock()
			return notSwitched(errors.Join(err, saveErr))
		}
		m.mu.Lock()
		prevPending := m.cfg.Pending
		prevProven := m.provenEpoch
		if peer.Role == "primary" {
			// Record the peer's already-proven serving epoch (not nextEpoch,
			// which is unproven until demotion succeeds) so retries/notDemoted
			// never lower the floor below what the peer already proved.
			m.raiseProvenEpochLocked(peer.Epoch)
		}
		m.cfg.Pending = &HATransition{
			Epoch:            nextEpoch,
			Action:           "failback",
			OpID:             opID,
			TargetID:         standby.ID,
			TargetURL:        standby.URL,
			TargetHubID:      savedHub,
			TargetInstanceID: savedInst,
			Holder:           pName,
			Stage:            "demoting_standby",
			StartedAt:        now,
		}
		if err := m.saveConfigLocked(); err != nil {
			m.cfg.Pending = prevPending
			m.provenEpoch = prevProven
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 1 persist failback pending: %w", err)
		}
		m.mu.Unlock()

		m.watch.writesStop("prepare")
		// Step 1: Demote & freeze standby so standby stops accepting writes and drains in-flight requests.
		if err := m.callPeerJSONWithClient(ctx, m.transferClient(), standby, http.MethodPut, standby.URL+"/api/ha/demote", map[string]any{
			"epoch":        nextEpoch,
			"action":       "failback",
			"op_id":        opID,
			"holder":       pName,
			"keys_version": keysVersion,
			"switch_id":    peer.ID,
		}); err != nil {
			if err.Error() == errHAKeysChanged.Error() {
				return notDemoted(err)
			}
			// The answer may be lost, or it may be demoted later.
			m.mu.Lock()
			m.cfg.Pending.Stage = "failback_uncertain"
			saveErr := m.saveConfigLocked()
			m.mu.Unlock()
			err = errors.Join(fmt.Errorf("step 1 demote standby: %w", err), saveErr)
			var claimErr error
			peer, claimErr = m.claimStandbyWithOpts(ctx, standby, haClaimOpts{ExpectedHub: savedHub, ExpectedInstance: savedInst})
			if claimErr != nil || peer.Role != "primary" && peer.Epoch < nextEpoch {
				peerRole := peer.Role
				if errors.Is(claimErr, errHAStateUnknown) || peer.Role == "unknown" {
					peerRole = "unknown"
				}
				return m.Status(), m.stayUncertainWithOp("failback", opID, standby, 1, peerRole, errors.Join(err, claimErr))
			}
			if peer.Role == "primary" {
				m.mu.RLock()
				floor := m.provenEpochLocked()
				m.mu.RUnlock()
				if peer.Epoch < floor {
					return m.Status(), m.stayUncertainWithOp("failback", opID, standby, 1, "unknown",
						errors.Join(err, fmt.Errorf("%w: %s is primary at stale epoch %d < confirmed epoch %d: check which hub has the latest data, see the runbook",
							errHAStateUnknown, standby.Name, peer.Epoch, floor)))
				}
				return notDemoted(err)
			}
		}
		demoted = true
		m.watch.lap("stop_standby")
	}

	m.mu.Lock()
	prevStage := m.cfg.Pending.Stage
	prevOp := m.cfg.Pending.OpID
	prevHub := m.cfg.Pending.TargetHubID
	prevProven := m.provenEpoch
	m.raiseProvenEpochLocked(nextEpoch)
	m.cfg.Pending.Stage = "failback_sync_pending"
	m.cfg.Pending.OpID = opID
	if m.cfg.Pending.TargetHubID == "" && savedHub != "" {
		m.cfg.Pending.TargetHubID = savedHub
	}
	m.failover.Step = 2
	m.failover.UpdatedAt = m.now()
	if err := m.saveConfigLocked(); err != nil {
		m.cfg.Pending.Stage = prevStage
		m.cfg.Pending.OpID = prevOp
		m.cfg.Pending.TargetHubID = prevHub
		m.provenEpoch = prevProven
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 2 persist failback sync pending: %w", err)
	}
	m.mu.Unlock()
	waitStep()

	// Step 2: Stream final consistent snapshot from demoted standby into an
	// exclusive temp file inside verified ha-standby dir, verify read-only,
	// preserve pre-swap DB, swap files, record failback_installed + passive
	// receipt, and restart primary cleanly before reclaiming writes.
	revDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return m.Status(), err
	}
	var (
		pulled  pulledSnapshotFile
		pullErr error
	)
	if copied.ready {
		pulled, pullErr = m.finishLive(ctx, &m.watch)
	} else {
		pulled, pullErr = m.pullSnapshotToFile(ctx, standby.URL, m.peerTokenFor(standby), "", 0, revDir)
		m.watch.lap("transfer", pulled.Build)
	}
	if pullErr != nil {
		// Standby is already demoted: keep primary FENCED (never drop standby writes!).
		m.mu.Lock()
		m.role = "fenced"
		m.cfg.PersistedRole = "fenced"
		m.cfg.Pending.Stage = "failback_sync_pending"
		if saveErr := m.saveConfigLocked(); saveErr != nil {
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 2 persist failback sync failure: %w", saveErr)
		}
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 2 reverse snapshot pull from standby: %w", pullErr)
	}
	revPath := pulled.FilePath
	defer os.Remove(revPath)
	if pulled.SHA256 == "" {
		if h, _, herr := hashLocalRegularFile(revPath); herr == nil {
			pulled.SHA256 = h
		}
	}
	router, routerErr := readHARouterSnapshot(ctx, revPath, pulled.Epoch, pulled.Seq)
	if routerErr == nil {
		routerErr = router.loadOrigin(ctx, revPath)
	}
	if routerErr != nil || pulled.Epoch != nextEpoch {
		if routerErr == nil {
			routerErr = fmt.Errorf("reverse router epoch %d, want %d", pulled.Epoch, nextEpoch)
		}
		m.rejectRouterSnapshot(routerErr)
		return m.Status(), routerErr
	}

	if err := m.pullUploads(ctx, standby.URL, m.peerTokenFor(standby), revPath); err != nil {
		return m.Status(), fmt.Errorf("reverse uploads: %w", err)
	}
	m.watch.lap("uploads")

	// Pre-verify candidate DB read-only and staged key targets BEFORE writing
	// failback_installing or touching live files.
	if _, err := verifyInstallableDB(ctx, revPath); err != nil {
		return m.Status(), fmt.Errorf("step 2 verify reverse herd.db before install: %w", err)
	}
	if keysVersion != "" {
		if err := m.checkStagedKeysWritable(); err != nil {
			return m.Status(), err
		}
	}

	// Persist failback_installing + "installing" receipt into local HA journal
	// (outside herd.db!) BEFORE touching router or herd.db.
	installOpID := cmp.Or(opID, randomToken())
	m.mu.Lock()
	m.role = "fenced"
	m.cfg.PersistedRole = "fenced"
	m.cfg.Pending.Stage = "failback_installing"
	m.cfg.Pending.OpID = opID
	m.cfg.Pending.ExpectedSHA = pulled.SHA256
	m.cfg.Pending.ExpectedSeq = pulled.Seq
	m.installed = &HAInstalledReceipt{
		State:       "installing",
		OpID:        installOpID,
		Action:      "failback",
		Source:      savedHub,
		Epoch:       nextEpoch,
		Seq:         pulled.Seq,
		SHA256:      pulled.SHA256,
		KeysVersion: keysVersion,
	}
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 2 persist failback installing: %w", err)
	}
	m.mu.Unlock()

	var (
		prevDBPath   string
		warnings     []string
		dbSeal       string
		fileSHA      string
		fileSize     int64
		fileVerified bool
	)
	if m.srv != nil {
		seal := &haInstalledDBSeal{
			Seal:   randomToken(),
			OpID:   installOpID,
			Action: "failback",
			Epoch:  nextEpoch,
			Seq:    pulled.Seq,
			SHA256: pulled.SHA256,
		}
		prevDBPath, warnings, err = m.srv.installHASnapshotForRestart(revPath, pulled.SHA256, router, false, m.now(), seal)
		if err != nil {
			m.mu.Lock()
			m.role = "fenced"
			m.cfg.PersistedRole = "fenced"
			if errors.Is(err, errHADBSwapClosed) {
				// Live DB was already closed: preserve failback_installing, clear
				// incomplete receipt, and enter passive restart / explicit abort.
				err = m.abortAfterDBClosedLocked("failback", opID, standby.ID, err)
				needAbortReexec = m.srv.haReexec != nil
				m.mu.Unlock()
				return m.Status(), fmt.Errorf("step 2 install reverse snapshot: %w", err)
			}
			m.installed = nil
			m.cfg.Pending.Stage = "failback_sync_pending"
			if saveErr := m.saveLocalStateLocked(); saveErr != nil {
				m.mu.Unlock()
				return m.Status(), fmt.Errorf("step 2 persist failback install failure: %w", saveErr)
			}
			m.mu.Unlock()
			return m.Status(), fmt.Errorf("step 2 install reverse snapshot: %w", err)
		}
		dbSeal = seal.Seal
		fileSHA = seal.InstalledFileSHA256
		fileSize = seal.InstalledFileSize
		fileVerified = seal.AlreadyOpenedInProcess
		if m.testAfterInstallSwap != nil {
			m.testAfterInstallSwap()
		}
	}
	dbClosed := m.srv != nil && !fileVerified
	m.keysMu.Lock()
	err = m.useKeysLocked()
	m.keysMu.Unlock()
	if err != nil && keysVersion != "" {
		if dbClosed {
			m.mu.Lock()
			m.role = "fenced"
			m.cfg.PersistedRole = "fenced"
			err = m.abortAfterDBClosedLocked("failback", opID, standby.ID, err)
			needAbortReexec = m.srv.haReexec != nil
			m.mu.Unlock()
		}
		return m.Status(), err
	} else if err != nil {
		log.Printf("ha: taking writes again without all API keys, enter them again: %v", err)
	}

	nowWall := m.now()
	nowBoot := m.clock()
	ttl := m.effectiveReceiptTTL()
	startedAt, stoppedAt, steps := m.watch.snapshot()

	// Persist failback_installed + passive Installed receipt into local HA journal
	// so post-exec startup (or crash recovery) verifies and opens writes cleanly.
	m.mu.Lock()
	m.routerStatus = router.status
	m.loadWarnings = append([]string(nil), warnings...)
	m.cfg.Pending.Stage = "failback_installed"
	m.cfg.Pending.OpID = opID
	m.cfg.Pending.ExpectedSHA = pulled.SHA256
	m.cfg.Pending.ExpectedSeq = pulled.Seq
	if !startedAt.IsZero() {
		m.cfg.Pending.StartedAt = startedAt
	}
	if !stoppedAt.IsZero() {
		m.cfg.Pending.StoppedAt = stoppedAt
	}
	m.cfg.Pending.Steps = steps
	m.installed = &HAInstalledReceipt{
		State:               "installed",
		OpID:                installOpID,
		Action:              "failback",
		Source:              savedHub,
		Epoch:               nextEpoch,
		Seq:                 pulled.Seq,
		SHA256:              pulled.SHA256,
		DBSeal:              dbSeal,
		InstalledFileSHA256: fileSHA,
		InstalledFileSize:   fileSize,
		BootVerified:        fileVerified,
		RouterDigest:        router.status.Digest,
		KeysVersion:     keysVersion,
		DoubtDrafts:     false,
		PrevDBPath:      prevDBPath,
		Warnings:        append([]string(nil), warnings...),
		InstalledAt:     nowWall,
		InstalledBootNS: int64(nowBoot),
		ExpiresAt:       nowWall.Add(ttl),
		ExpiresBootNS:   int64(nowBoot + ttl),
	}
	m.lastOp = &HALastOp{
		ID:       installOpID,
		Action:   "failback",
		State:    "restarting",
		Warnings: append([]string(nil), warnings...),
	}
	if err := m.saveLocalStateLocked(); err != nil {
		persistErr := fmt.Errorf("step 2 persist failback installed: %w", err)
		if dbClosed {
			m.role = "fenced"
			m.cfg.PersistedRole = "fenced"
			m.cfg.Pending.Stage = "failback_installing"
			persistErr = m.abortAfterDBClosedLocked("failback", opID, standby.ID, persistErr)
			needAbortReexec = m.srv.haReexec != nil
		} else {
			m.installed = nil
		}
		m.mu.Unlock()
		return m.Status(), persistErr
	}
	restarting := m.srv != nil && m.srv.haReexec != nil
	if restarting {
		m.restarting = true
	}
	m.mu.Unlock()

	if restarting {
		// Suppress defer undoFailback: primary is handing off cleanly to its
		// fresh post-exec process which resumes failback_installed on startup.
		demoted = false
		if onRestart != nil {
			onRestart(opID)
		}
		m.srv.haReexec("ha_failback")
		return m.Status(), nil
	}

	// In-process unit tests without real exec: run the exact same post-restart
	// verification + fresh claim + write-open path immediately.
	demoted = false
	m.mu.Lock()
	m.failover.Step = 3
	m.failover.UpdatedAt = m.now()
	m.mu.Unlock()
	waitStep()
	if err := m.resumeInstalledFailbackLocked(ctx, standby); err != nil {
		return m.Status(), err
	}
	waitStep()
	return m.Status(), nil
}

// finishPromotion records that the standby takes writes at epoch.
func (m *haManager) finishPromotion(ctx context.Context, standby WarmStandby, action string, nextEpoch uint64, pushMS int64) (HAStatusResponse, error) {
	return m.finishPromotionWithWarnings(ctx, standby, action, "", nextEpoch, pushMS, nil)
}

func (m *haManager) finishPromotionWithWarnings(ctx context.Context, standby WarmStandby, action, opID string, nextEpoch uint64, pushMS int64, warnings []string) (HAStatusResponse, error) {
	m.closeLive("")
	// Step 4: Observe REAL connected node count on the promoted standby Hub!
	reconnected, total := 0, 0
	if ph, lat, herr := m.queryConfirmedPeerHealth(ctx, standby); herr == nil {
		standby.Router = ph.Router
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
		OpID:        opID,
		TargetID:    standby.ID,
		Holder:      standby.Name,
		Stage:       "committed",
		CommittedAt: doneAt,
	}
	if opID != "" {
		m.lastOp = &HALastOp{
			ID:         opID,
			Action:     action,
			State:      "done",
			Warnings:   append([]string(nil), warnings...),
			FinishedAt: doneAt,
		}
	}
	if idx := m.findWarmLocked(standby.ID); idx >= 0 {
		m.cfg.WarmStandbys[idx].Router = standby.Router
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
		OpID:             opID,
		FromName:         m.primaryName(),
		ToName:           standby.Name,
		TargetID:         standby.ID,
		Step:             4,
		ReconnectedNodes: reconnected,
		TotalNodes:       total,
		Warnings:         append([]string(nil), warnings...),
		UpdatedAt:        doneAt,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.mu.Unlock()
		return m.Status(), fmt.Errorf("step 4 persist standby lease: %w", err)
	}
	m.mu.Unlock()
	return m.Status(), nil
}

func (m *haManager) sendStandbyPolicy(ctx context.Context, ws WarmStandby, version uint64, eligible bool, grace int) error {
	method := http.MethodPut
	if !eligible {
		// A legacy standby must still receive revocations during a rolling upgrade.
		method = http.MethodPost
	}
	return m.callPeerJSONWithClient(ctx, m.httpClient, ws, method, ws.URL+"/api/ha/policy", map[string]any{
		"policy_version": version,
		"auto_eligible":  eligible,
		"grace_min":      grace,
	})
}

// haPeerStatusError is a peer answering, but not with 200.
type haPeerStatusError struct {
	code  int
	msg   string
	owner string // of a standby that refused a claim
}

func (e haPeerStatusError) Error() string { return e.msg }

// isPeerTooOld tells an answer of a peer that does not know the request.
func isPeerTooOld(err error) bool {
	var status haPeerStatusError
	return errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusMethodNotAllowed)
}

func readPeerError(resp *http.Response, what string) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var eb struct{ Error, Owner string }
	msg := fmt.Sprintf("%s returned HTTP %d", what, resp.StatusCode)
	if json.Unmarshal(body, &eb) == nil && eb.Error != "" {
		msg = eb.Error
	}
	return haPeerStatusError{resp.StatusCode, msg, eb.Owner}
}

func (m *haManager) callPeerJSONWithClient(ctx context.Context, client *http.Client, ws WarmStandby, method, endpoint string, payload any) error {
	return m.callPeer(ctx, client, ws, method, endpoint, payload, nil)
}

// callPeer decodes the answer into out, if there is one.
func (m *haManager) callPeer(ctx context.Context, client *http.Client, ws WarmStandby, method, endpoint string, payload, out any) error {
	return m.callPeerFrom(ctx, client, ws, method, endpoint, "", payload, out)
}

// callPeerFrom also says which hub it is that sends data, see takesDataFrom.
func (m *haManager) callPeerFrom(ctx context.Context, client *http.Client, ws WarmStandby, method, endpoint, self string, payload, out any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(haPeerTokenHeader, m.peerTokenFor(ws))
	if self != "" {
		req.Header.Set(haPrimaryHeader, self)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return readPeerError(resp, "peer "+endpoint)
	}
	if out == nil {
		return nil
	}
	_, optional := out.(*haPromoted)
	if optional { // do not wait for it either
		defer time.AfterFunc(haStepsWait, cancel).Stop()
	}
	b, err = readBoundedHA(resp.Body, 64<<10)
	if err == nil {
		err = json.Unmarshal(b, out)
	}
	if optional && err != nil {
		log.Printf("ha: how long %s took is not known: %v", endpoint, err)
		return nil
	}
	return err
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
			sctx, cancel := context.WithTimeout(context.Background(), haTransferTimeout)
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
	if !m.coldRunning.CompareAndSwap(false, true) {
		return m.Status(), errors.New("cold snapshot already running")
	}
	defer m.coldRunning.Store(false)
	bundleBytes, files, err := m.buildColdBundle(ctx, client)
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
	body, readErr := readBoundedHA(resp.Body, haColdAckLimit)
	if readErr != nil {
		return m.Status(), fmt.Errorf("read cold snapshot acknowledgement: %w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		var eb struct{ Error string }
		_ = json.Unmarshal(body, &eb)
		if eb.Error != "" {
			return m.Status(), errors.New(eb.Error)
		}
		return m.Status(), fmt.Errorf("node cold snapshot returned HTTP %d", resp.StatusCode)
	}
	var out struct {
		OK            bool     `json:"ok"`
		Generation    string   `json:"generation"`
		Path          string   `json:"path"`
		SizeBytes     int64    `json:"size_bytes"`
		FileCount     int      `json:"file_count"`
		FreeGB        int64    `json:"free_gb"`
		Files         []string `json:"files"`
		MirrorWarning string   `json:"mirror_warning"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !out.OK {
		return m.Status(), errors.New("node cold snapshot returned invalid acknowledgement")
	}
	sizeBytes := out.SizeBytes
	if sizeBytes <= 0 {
		sizeBytes = int64(len(bundleBytes))
	}
	fileCount, summaryFiles := resolveColdAckSummary(files, out.FileCount, out.Files)

	now := m.now()
	m.mu.Lock()
	if m.cfg.ColdHistory == nil {
		m.cfg.ColdHistory = map[string]ColdRecord{}
	}
	m.cfg.ColdHistory[coldID] = ColdRecord{
		LastOKAt:      now,
		SizeBytes:     sizeBytes,
		FileCount:     fileCount,
		Path:          out.Path,
		Files:         summaryFiles,
		MirrorWarning: out.MirrorWarning,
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
		wg    sync.WaitGroup
		resMu sync.Mutex
		fresh = make(map[string]nodeLatencyStat)
		sem   = make(chan struct{}, 6)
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
	if role != "primary" || switching || active == nil || m.configLost {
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
	if err == nil && ph.OK {
		if ph.ConfigLost || ph.Role == "unknown" {
			err = fmt.Errorf("%w: %s", errHAStateUnknown, cmp.Or(ph.StateReason, errHAConfigLost.Error()))
		} else if target.HubID != "" && ph.HubID != "" && ph.HubID != target.HubID {
			err = fmt.Errorf("%w: standby identity changed (%q != %q)", errHAStateUnknown, ph.HubID, target.HubID)
		} else if target.InstanceID != "" && ph.InstanceID != "" && ph.InstanceID != target.InstanceID {
			err = fmt.Errorf("%w: standby instance changed (%q != %q)", errHAStateUnknown, ph.InstanceID, target.InstanceID)
		}
	}
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.configVersion != cfgVer || m.isLeaseHeldByStandbyLocked() || m.role != "primary" || m.configLost {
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
		m.kbPeerOwner, m.kbPeerID = ph.KB, target.ID
		m.cfg.WarmStandbys[idx].Uploads = ph.Uploads
		if m.recordRouterHealthLocked(&m.cfg.WarmStandbys[idx], ph.Router) {
			if err := m.saveLocalStateLocked(); err != nil {
				log.Printf("ha: persist peer capability change: %v", err)
			}
		}
		m.cfg.WarmStandbys[idx].Synced = ph.Synced
		m.cfg.WarmStandbys[idx].SyncLagSec = ph.SyncLagSec
		if ph.Version != "" {
			m.cfg.WarmStandbys[idx].Version = ph.Version
		}
		if !ph.LastSyncAt.IsZero() {
			m.cfg.WarmStandbys[idx].LastSyncAt = ph.LastSyncAt
		}
		m.cfg.WarmStandbys[idx].LastError = ""
	} else if err != nil {
		m.cfg.WarmStandbys[idx].LastError = err.Error()
	}
}

// Revoke before draining. A blocked handler cannot delay expiry or runtime shutdown.
func (m *haManager) fenceSelfLocked(epoch uint64, holderID, holderName, reason string) {
	now := m.now()
	m.setCommitLeaseLocked(time.Time{})
	m.stopLeaseTimerLocked()
	m.leaseRenewGen++
	m.role = "fenced"
	m.cfg.PersistedRole = "fenced"
	m.cfg.Lease.Fenced = true
	m.needsBootArbitration = false
	m.leaseExpiresAt = time.Time{}
	m.primaryDownSince = time.Time{}
	if epoch > m.cfg.Lease.Epoch {
		m.cfg.Lease.Epoch = epoch
	}
	if holderID != "" {
		if holderID != m.cfg.Lease.HolderID {
			m.cfg.Lease.HolderURL = ""
		}
		m.cfg.Lease.HolderID = holderID
	}
	if holderName != "" {
		m.cfg.Lease.Holder = holderName
	}
	m.cfg.Lease.UpdatedAt = now
	if holderID != "" && holderID != "primary" {
		m.failover.State = "standby"
		m.failover.TargetID = holderID
	}
	m.failover.Error = reason
	m.failover.UpdatedAt = now
	_ = m.saveLocalStateLocked()
}

func (m *haManager) stopRuntimeAndDisconnect() {
	if m.srv != nil {
		m.srv.stopActiveRuntime()
		m.srv.haAttachMu.Lock()
		if m.srv.herdr != nil {
			m.srv.herdr.DisconnectAllRemotes()
		}
		m.srv.haAttachMu.Unlock()
	}
}

func (m *haManager) fenceSelf(epoch uint64, holderID, holderName, reason string) {
	m.mu.Lock()
	m.fenceSelfLocked(epoch, holderID, holderName, reason)
	m.mu.Unlock()
	m.stopRuntimeAndDisconnect()
}

// fenceSelfIfCurrent atomically transitions primary -> fenced only if this
// manager is still acting as primary at (expectedEpoch, expectedGen). Stale
// 409/error replies from an earlier primary term arriving after DemoteLocal
// must be ignored so a demoted standby is never erroneously forced into fenced.
func (m *haManager) fenceSelfIfCurrent(expectedEpoch, expectedGen, grantEpoch uint64, holderID, holderName, reason string) bool {
	m.mu.Lock()
	if m.role != "primary" || m.cfg.Lease.Epoch != expectedEpoch || m.leaseRenewGen != expectedGen {
		m.mu.Unlock()
		return false
	}
	m.fenceSelfLocked(grantEpoch, holderID, holderName, reason)
	m.mu.Unlock()
	m.stopRuntimeAndDisconnect()
	return true
}

// ArbitrateLeaseOnce enforces exclusive lease startup arbitration, renewal,
// lost-lease self-fencing, and old-primary re-entry protection.
func (m *haManager) ArbitrateLeaseOnce(ctx context.Context) error {
	if err := m.lockLeaseOp(ctx); err != nil {
		return err
	}
	defer m.unlockLeaseOp()

	m.mu.RLock()
	role := m.role
	configLost := m.configLost
	lostReason := m.configLostReason
	hasPending := m.cfg.Pending != nil
	leaseURL := strings.TrimSpace(m.opts.LeaseURL)
	needBoot := m.needsBootArbitration
	epoch := m.cfg.Lease.Epoch
	graceMin := m.cfg.GraceMin
	leaseExp := m.leaseExpiresAt
	startGen := m.leaseRenewGen
	active := m.activeWarmLocked()
	var standbyCopy WarmStandby
	if active != nil {
		standbyCopy = *active
	}
	m.mu.RUnlock()

	if configLost {
		m.waitAtBoot(HABootWait{Reason: "config", Error: cmp.Or(lostReason, errHAConfigLost.Error())})
		return errHAConfigLost
	}
	if role != "primary" || hasPending {
		return nil
	}

	// Mode 1: Exclusive lease arbiter (--lease-url) configured.
	if leaseURL != "" {
		ttl := m.effectiveLeaseTTL(graceMin)
		if needBoot || leaseExp.IsZero() {
			sentAt := m.now()
			grant, deadline, err := m.acquireArbiterLeaseBounded(ctx, epoch, ttl, "boot", 0)
			if err != nil {
				if errors.Is(err, errHALeaseHeld) {
					m.fenceSelfIfCurrent(epoch, startGen, grant.Epoch, standbyCopy.ID, grant.HolderName, "superseded by active lease holder")
				} else if errors.Is(err, errHALeaseExpired) {
					_ = m.releaseArbiterLease(ctx, grant.Epoch)
				}
				return err
			}
			m.mu.Lock()
			if m.role != "primary" || m.leaseRenewGen != startGen {
				m.mu.Unlock()
				return nil
			}
			if curTTL := m.effectiveLeaseTTLLocked(m.cfg.GraceMin); curTTL < ttl {
				if capped := computeLocalLeaseDeadline(sentAt, curTTL, grant.TTLMS); capped.Before(deadline) {
					deadline = capped
				}
			}
			if !m.now().Before(deadline) {
				m.mu.Unlock()
				_ = m.releaseArbiterLease(ctx, grant.Epoch)
				return errHALeaseExpired
			}
			if grant.Epoch > m.cfg.Lease.Epoch {
				m.cfg.Lease.Epoch = grant.Epoch
			}
			m.startWritingLocked()
			m.setLeaseDeadlineLocked(deadline)
			_ = m.saveConfigLocked()
			m.mu.Unlock()
			if m.srv != nil {
				m.srv.startActiveRuntime()
			}
			return nil
		}
		sentAt := m.now()
		// Before sending a renewal whose TTL could shorten the arbiter's
		// existing lease, conservatively tighten local write gate, commit
		// lease, and fence timer to the new TTL. If the arbiter applies the
		// shorter TTL and the reply is lost (e.g. 502/timeout), local writes
		// still fence strictly before the arbiter expires (preventing split-brain).
		if tightened := computeLocalLeaseDeadline(sentAt, ttl, 0); tightened.Before(leaseExp) {
			m.mu.Lock()
			if m.role != "primary" || m.cfg.Lease.Epoch != epoch || m.leaseRenewGen != startGen || !m.now().Before(m.leaseExpiresAt) {
				m.mu.Unlock()
				return nil
			}
			if tightened.Before(m.leaseExpiresAt) {
				m.setLeaseDeadlineLocked(tightened)
				_ = m.saveLocalStateLocked()
				leaseExp = tightened
				startGen = m.leaseRenewGen
			}
			m.mu.Unlock()
		}
		grant, deadline, err := m.renewArbiterLeaseBounded(ctx, epoch, ttl)
		if err != nil {
			if errors.Is(err, errHALeaseHeld) || errors.Is(err, errHALeaseExpired) || !m.now().Before(leaseExp) {
				if !m.fenceSelfIfCurrent(epoch, startGen, grant.Epoch, standbyCopy.ID, grant.HolderName, "exclusive lease lost or expired") {
					return nil
				}
			}
			return err
		}
		m.mu.Lock()
		if m.role != "primary" || m.cfg.Lease.Epoch != epoch || m.leaseRenewGen != startGen || !m.now().Before(m.leaseExpiresAt) {
			m.mu.Unlock()
			m.fenceIfLeaseExpired()
			return errHALeaseExpired
		}
		if curTTL := m.effectiveLeaseTTLLocked(m.cfg.GraceMin); curTTL < ttl {
			if capped := computeLocalLeaseDeadline(sentAt, curTTL, grant.TTLMS); capped.Before(deadline) {
				deadline = capped
			}
		}
		if !m.now().Before(deadline) {
			m.mu.Unlock()
			m.fenceIfLeaseExpired()
			return errHALeaseExpired
		}
		m.setLeaseDeadlineLocked(deadline)
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return nil
	}

	// Mode 2: 2-node direct mode without external arbiter — on old-primary
	// reboot/re-entry with an active warm standby, arbitrate before opening writes.
	if needBoot {
		return m.startAfterClaim(ctx)
	}
	if m.votesOn() {
		return m.renewVotes(ctx)
	}
	return nil
}

// resolveColdAckSummary reconciles the Hub's packed file inventory with a
// node's cold-backup ACK. New nodes report an explicit file_count and already
// folded files. Legacy nodes pre-fold uploads/* into "uploads/" without
// file_count; we expand that directory using the Hub's packed upload inventory
// (or omit file_count when an unknown directory placeholder cannot be resolved).
func resolveColdAckSummary(packedFiles []string, ackFileCount int, ackFiles []string) (int, []string) {
	if ackFileCount > 0 {
		if len(ackFiles) > 0 {
			return ackFileCount, ackFiles
		}
		return ackFileCount, coldFileSummary(packedFiles)
	}
	if len(ackFiles) == 0 {
		return len(packedFiles), coldFileSummary(packedFiles)
	}

	var dirMarkers []string
	var rawNonDir []string
	for _, f := range ackFiles {
		if f == "" {
			continue
		}
		if strings.HasSuffix(f, "/") {
			dirMarkers = append(dirMarkers, f)
		} else {
			rawNonDir = append(rawNonDir, f)
		}
	}
	if len(dirMarkers) == 0 {
		return len(rawNonDir), coldFileSummary(rawNonDir)
	}

	packedDirCounts := map[string]int{}
	for _, f := range packedFiles {
		if dir, rest, ok := strings.Cut(f, "/"); ok && dir != "" && rest != "" {
			packedDirCounts[dir+"/"]++
		}
	}
	total := len(rawNonDir)
	resolvedAll := true
	expanded := append([]string(nil), rawNonDir...)
	for _, marker := range dirMarkers {
		cnt := packedDirCounts[marker]
		if cnt <= 0 {
			resolvedAll = false
			break
		}
		total += cnt
		for _, pf := range packedFiles {
			if strings.HasPrefix(pf, marker) && pf != marker {
				expanded = append(expanded, pf)
			}
		}
	}
	if resolvedAll {
		return total, coldFileSummary(expanded)
	}
	return 0, coldFileSummary(ackFiles)
}

// Run drives background HA lease arbitration/renewal, latency polling, standby
// health/sync, scheduled (and initial) cold snapshots, and standby auto-failover.
func (m *haManager) Run(ctx context.Context) {
	if m == nil {
		return
	}
	if m.opts.Standby {
		m.runStandbyLoop(ctx)
		return
	}
	if err := m.resumeInstalledFailback(ctx); err != nil {
		log.Printf("ha: resume installed failback: %v", err)
	}
	m.settleUncertainPromoteOnce(ctx)
	_ = m.ArbitrateLeaseOnce(ctx)
	m.resumeDrill(ctx)
	go m.runLeaseLoop(ctx)
	go m.RefreshNodeLatencies(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.mu.Lock()
			m.stopLeaseTimerLocked()
			m.mu.Unlock()
			return
		case <-ticker.C:
			m.settleUncertainPromoteOnce(ctx)
			m.RefreshNodeLatencies(ctx)
			m.pollActiveStandbyOnce(ctx)
			m.tidyDeltaBases()

			m.mu.RLock()
			role := m.role
			switching := m.failover.State == "switching"
			coldID := m.cfg.ColdMachineID
			coldSched := m.cfg.ColdSchedule
			coldRec := m.cfg.ColdHistory[coldID]
			needPolicySync := m.arbiterPolicyPending
			for _, w := range m.cfg.WarmStandbys {
				if w.PolicySyncPending {
					needPolicySync = true
					break
				}
			}
			m.mu.RUnlock()

			if role == "primary" && needPolicySync {
				if err := m.pushPolicyToStandbys(ctx); err != nil {
					log.Printf("ha: policy retry failed: %v", err)
				}
			}

			// Run initial backup when LastOKAt is zero, or periodic backup when overdue.
			if role == "primary" && m.AcceptsBusinessWrites() && !switching && !m.coldRunning.Load() && coldID != "" && (coldRec.LastOKAt.IsZero() || isColdRecordOverdue(coldRec, coldSched, m.now())) {
				go func() {
					sctx, cancel := context.WithTimeout(ctx, haTransferTimeout)
					defer cancel()
					if _, err := m.TriggerColdSnapshot(sctx); err != nil && !errors.Is(err, errHAColdOffline) {
						log.Printf("ha: scheduled cold snapshot failed: %v", err)
					}
				}()
			}
		}
	}
}

func (m *haManager) nextLeaseRenewWait() time.Duration {
	m.mu.RLock()
	role := m.role
	leased := m.leasedLocked()
	exp := m.leaseExpiresAt
	graceMin := m.cfg.GraceMin
	ttlOv := m.leaseTTLOverride
	m.mu.RUnlock()

	if !leased || role != "primary" {
		return haLeaseRenewMaxInterval
	}
	ttl := computeLeaseTTL(graceMin)
	if ttlOv > 0 {
		ttl = ttlOv
	}
	wait := ttl / 3
	if !exp.IsZero() {
		rem := exp.Sub(m.now())
		if rem <= 0 {
			return 50 * time.Millisecond
		}
		if rem/2 < wait {
			wait = rem / 2
		}
	}
	if wait > haLeaseRenewMaxInterval {
		wait = haLeaseRenewMaxInterval
	}
	if wait < 50*time.Millisecond {
		wait = 50 * time.Millisecond
	}
	return wait
}

// runLeaseLoop keeps primary lease renewal strictly decoupled from slow DB
// snapshot pulls so promoted standbys (including grace_min=0 with 30s TTL)
// always renew well ahead of the local self-fence deadline.
func (m *haManager) runLeaseLoop(ctx context.Context) {
	for {
		wait := m.nextLeaseRenewWait()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-m.leaseWakeCh:
			timer.Stop()
			// Recompute wait immediately after role/lease state transition.
			continue
		case <-timer.C:
		}
		if m.Role() == "primary" {
			_ = m.ArbitrateLeaseOnce(ctx)
			select {
			case <-m.leaseWakeCh:
			default:
			}
		}
	}
}

func (m *haManager) effectiveStandbySyncInterval() time.Duration {
	m.mu.RLock()
	ov := m.standbySyncIntervalOverride
	m.mu.RUnlock()
	if ov > 0 {
		return ov
	}
	return haStandbySyncInterval
}

func (m *haManager) effectiveStandbyHealthInterval() time.Duration {
	m.mu.RLock()
	ov := m.standbyHealthIntervalOverride
	m.mu.RUnlock()
	if ov > 0 {
		return ov
	}
	return haStandbyHealthInterval
}

// standbyPullOnce runs one single-flight DB snapshot pull from primaryURL.
// Returns true when primary responded cleanly (200 or verified 304).
func (m *haManager) standbyPullOnce(ctx context.Context, primaryURL string) bool {
	if !m.standbyPullRunning.CompareAndSwap(false, true) {
		return true
	}
	defer m.standbyPullRunning.Store(false)

	m.mu.RLock()
	role := m.role
	peerTok := m.peerTokenVal
	curEpoch := m.cfg.Lease.Epoch
	snapSHA := m.standbySnapSHA
	snapPath := m.standbySnapPath
	snapEpoch := m.standbySnapEpoch
	snapSeq := m.standbySyncSeq
	replica := m.routerStatus
	m.mu.RUnlock()

	if role != "standby" || m.sendingLive() || !m.liveReceiveMu.TryLock() { // the switch needs the line now
		return true
	}
	m.liveReceiveMu.Unlock()

	standbyDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		log.Printf("ha standby: prepare snapshot dir failed: %v", err)
		return false
	}

	var (
		ifNoneMatch string
		haveEpoch   uint64
		preStamp    uploadStamp
	)
	if snapSHA != "" && snapPath != "" && snapEpoch == curEpoch {
		if st, ok := m.verifyLocalStandbySnapshot(ctx, snapPath, snapSHA, false); ok {
			if err := replica.checkReplica(ctx, snapPath, snapEpoch, snapSeq); err == nil {
				ifNoneMatch = snapSHA
				haveEpoch = snapEpoch
				preStamp = st
			} else {
				m.mu.Lock()
				if m.role == "standby" && m.standbySnapSHA == snapSHA && ctx.Err() == nil {
					m.routerStatus = HARouterStatus{Supported: true, ReadOnly: true, Error: err.Error()}
				}
				m.mu.Unlock()
			}
		} else {
			// Local snapshot missing, tampered, or symlinked: drop verified
			// state so /api/ha/health does not claim synced while repair runs.
			m.mu.Lock()
			if m.role == "standby" && m.standbySnapPath == snapPath && m.standbySnapSHA == snapSHA && ctx.Err() == nil {
				m.verifiedSnap = verifiedSnapStamp{}
				m.standbySnapSHA = ""
				m.routerStatus = HARouterStatus{Supported: true, ReadOnly: true, Error: "standby snapshot failed verification"}
				m.standbySyncAt = time.Time{}
				_ = m.saveLocalStateLocked()
			}
			m.mu.Unlock()
		}
	}

	pctx, cancel := context.WithTimeout(ctx, m.effectiveTransferTimeout())
	m.mu.Lock()
	if m.role != "standby" {
		m.mu.Unlock()
		cancel()
		return true
	}
	m.standbyPullCancel = cancel
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.standbyPullCancel = nil
		m.mu.Unlock()
		cancel()
	}()

	pulled, err := m.pullSnapshotToFile(pctx, primaryURL, peerTok, ifNoneMatch, haveEpoch, standbyDir)
	if err != nil {
		return false
	}

	if pulled.HasPolicy {
		if err := m.ApplyStandbyPolicy(pulled.PolicyVer, pulled.AutoEligible, pulled.GraceMin); err != nil {
			log.Printf("ha standby: persist pulled policy: %v", err)
		}
	}
	if pulled.NotModified {
		if !pulled.Fenced {
			// Re-verify the exact same on-disk snapshot generation before refreshing lastSync.
			curStamp, statErr := statLocalRegularFile(snapPath)
			replicaErr := replica.checkReplica(ctx, snapPath, haveEpoch, snapSeq)
			m.mu.Lock()
			if err := m.takesDataFromLocked(pulled.From); err != nil {
				log.Printf("ha standby: %v", err)
			} else if replicaErr == nil && statErr == nil && curStamp == preStamp &&
				m.role == "standby" && m.standbySnapPath == snapPath &&
				m.standbySnapSHA == ifNoneMatch && m.standbySnapEpoch == haveEpoch &&
				ifNoneMatch != "" &&
				(pulled.SHA256 == "" || strings.EqualFold(pulled.SHA256, ifNoneMatch)) {
				m.routerStatus, m.standbySnapFrom = replica, pulled.From
				if err := m.recordSyncLocked(m.saveLocalStateLocked); err != nil {
					log.Printf("ha standby: persist snapshot metadata: %v", err)
				}
			} else if m.role == "standby" && m.standbySnapSHA == ifNoneMatch && ctx.Err() == nil {
				m.verifiedSnap = verifiedSnapStamp{}
				m.routerStatus = HARouterStatus{Supported: true, ReadOnly: true, Error: "standby generation changed during verification"}
			}
			m.mu.Unlock()
		}
	} else {
		if pulled.FilePath != "" {
			defer os.Remove(pulled.FilePath)
		}
		if !pulled.Fenced {
			if rerr := m.commitStagedSyncSnapshot(ctx, pulled.From, standbyDir, pulled.FilePath, pulled.Epoch, pulled.Seq, pulled.SHA256, pulled.SizeBytes); rerr != nil {
				log.Printf("ha standby: commit pulled snapshot failed: %v", rerr)
			}
		}
	}
	m.mu.RLock()
	synced := !pulled.Fenced && m.standbySnapEpoch == pulled.Epoch && strings.EqualFold(m.standbySnapSHA, pulled.SHA256)
	m.mu.RUnlock()
	if synced { // or the peer may not be the primary any more
		if _, err := m.pullKeys(pctx, primaryURL, peerTok); err != nil {
			log.Printf("ha standby: %v", err)
		}
	}
	if !pulled.Fenced {
		m.mu.Lock()
		if m.role == "standby" {
			m.notePrimaryContactLocked()
			if err := m.saveLocalStateLocked(); err != nil {
				log.Printf("ha standby: save primary contact state after pull: %v", err)
			}
		}
		m.mu.Unlock()
	}
	return true
}

// standbyHealthTickOnce probes primary reachability with a short control-plane
// timeout completely independent of any in-flight DB snapshot stream, tracks
// outage duration, and triggers exclusive-lease auto-failover once grace_min
// elapses.
func (m *haManager) standbyHealthTickOnce(ctx context.Context, primaryURL string) {
	if !m.standbyHealthRunning.CompareAndSwap(false, true) {
		return
	}
	defer m.standbyHealthRunning.Store(false)

	m.mu.RLock()
	role, claim := m.role, m.claim.id
	leaseURL := strings.TrimSpace(m.opts.LeaseURL)
	m.mu.RUnlock()
	if role != "standby" {
		return
	}

	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	probe, perr := m.ProbeStandby(pctx, primaryURL)
	cancel()
	if perr == nil && probe.Reachable && probe.Role == "primary" {
		m.mu.Lock()
		m.notePrimaryContactLocked()
		if m.primaryVotes != probe.votes && m.claim.id == claim { // a claim is newer
			m.primaryVotes = probe.votes
		}
		if err := m.saveLocalStateLocked(); err != nil {
			log.Printf("ha standby: save primary contact state: %v", err)
		}
		m.mu.Unlock()
		return
	}

	now := m.now()
	m.mu.Lock()
	if m.role != "standby" {
		m.mu.Unlock()
		return
	}
	hasSnap := m.standbySnapPath != "" && m.standbySnapSHA != "" &&
		m.standbySnapEpoch > 0 && m.standbySnapEpoch >= m.cfg.Lease.Epoch
	if !hasSnap {
		// Do not accumulate outage duration or attempt auto-promotion until a
		// verified snapshot from the current epoch has been received (for example,
		// while a failback demotion is reverse-syncing back to the fenced primary).
		m.primaryDownSince = time.Time{}
		m.mu.Unlock()
		return
	}
	snapSHA := m.standbySnapSHA
	snapEpoch := m.standbySnapEpoch
	snapSeq := m.standbySyncSeq
	autoFailedSHA := m.autoFailedSnapSHA
	contactGen := m.contactGen
	if m.primaryDownSince.IsZero() {
		m.primaryDownSince = now
	}
	downFor := now.Sub(m.primaryDownSince)
	nextEpoch := m.cfg.Lease.Epoch + 1
	graceMin := m.cfg.GraceMin
	autoEligible, votes := m.autoEligible, m.primaryVotes
	inst := m.cloneInstalledLocked()
	instExpired := inst != nil && m.receiptExpiredLocked(inst)
	m.mu.Unlock()

	if autoFailedSHA != "" && strings.EqualFold(autoFailedSHA, snapSHA) {
		// Rule 4: already failed or expired once on this snapshot copy; stay
		// visibly waiting until a newer snapshot arrives or manual takeover runs.
		return
	}
	graceDur := time.Duration(graceMin) * time.Minute
	if !autoEligible || graceMin <= 0 || downFor < graceDur {
		return
	}
	// Never unilaterally auto-promote on a 2-node network partition without an
	// exclusive lease arbiter; only promote after acquiring the arbiter lease.
	if leaseURL == "" && !votes {
		log.Printf("ha standby: primary unreachable for %s (>= %dm) without exclusive lease arbiter (--lease-url); refusing unilateral auto-promote to prevent split-brain", downFor.Round(time.Second), graceMin)
		return
	}

	markAutoFailed := func(reason string) {
		m.mu.Lock()
		m.installed = nil
		m.autoFailedSnapSHA = snapSHA
		m.autoWaitReason = reason
		m.failover = HAFailoverState{
			State:     "uncertain",
			Action:    "auto-promote",
			Error:     reason,
			UpdatedAt: m.now(),
		}
		if err := m.saveLocalStateLocked(); err != nil {
			log.Printf("ha standby: persist auto-promote stop state: %v", err)
		}
		m.mu.Unlock()
	}

	// Rule 4: if an auto-promote receipt for this snapshot already existed and
	// expired before promotion succeeded, stop in a visible waiting state rather
	// than looping install -> restart.
	if inst != nil && inst.Action == "auto-promote" && strings.EqualFold(inst.SHA256, snapSHA) && instExpired {
		reason := "auto-promote installed receipt expired; waiting for a newer snapshot or manual takeover"
		markAutoFailed(reason)
		log.Printf("ha standby: %s", reason)
		return
	}

	// Phase 1 (Install): if this snapshot is not yet installed for auto-promote,
	// install it and restart (keeping role="standby" and acquiring NO lease).
	// After exec, primaryDownSince starts fresh so the full grace_min is observed again.
	hasMatchingReceipt := inst != nil && inst.State == "installed" && inst.Action == "auto-promote" &&
		strings.EqualFold(inst.SHA256, snapSHA) && inst.Epoch == snapEpoch && inst.Seq == snapSeq &&
		inst.DoubtDrafts && !instExpired && inst.ContactGen == contactGen
	opID := ""
	if hasMatchingReceipt {
		opID = inst.OpID
	} else {
		m.syncCommitMu.Lock()
		resp, restarting, ierr := m.installUnaskedTakeoverLocked("auto-promote", randomToken(), graceDur+time.Minute, contactGen)
		m.syncCommitMu.Unlock()
		if ierr != nil {
			reason := fmt.Sprintf("auto-promote install failed: %v", ierr)
			markAutoFailed(reason)
			log.Printf("ha standby: %s", reason)
			if errors.Is(ierr, errHADBSwapClosed) && m.srv != nil && m.srv.haReexec != nil {
				m.srv.haReexec("ha_install_abort")
			}
			return
		}
		if restarting && m.srv != nil && m.srv.haReexec != nil {
			log.Printf("ha standby: installed snapshot %s for auto-promote (op %s); restarting to reload cleanly before grace window", snapSHA, resp.OpID)
			m.srv.haReexec("ha_auto_install")
			return
		}
		opID = resp.OpID
	}

	// Phase 2 (Promote): promote the already-installed copy after grace elapsed.
	// Any promote failure (arbiter, vote, policy, keys, receipt, DB) immediately
	// voids the receipt and records autoFailedSnapSHA so the same copy is NEVER
	// retried automatically until a newer snapshot arrives or a human takes over.
	m.syncCommitMu.Lock()
	_, _, perr = m.promoteInstalledLocked(nextEpoch, "auto-promote", opID, m.primaryName(), m.opts.AdvertiseURL, snapEpoch, snapSHA, snapSeq, "", true, contactGen)
	if perr == nil {
		m.mu.Lock()
		m.claim.id = randomToken()
		m.mu.Unlock()
	} else {
		reason := fmt.Sprintf("auto-promote failed: %v", perr)
		markAutoFailed(reason)
	}
	m.syncCommitMu.Unlock()
	if perr != nil {
		log.Printf("ha standby: auto-failover promote blocked (stopped for this snapshot): %v", perr)
	} else {
		log.Printf("ha standby: primary unreachable for %s (>= %dm); acquired exclusive lease and auto-promoted (epoch %d)", downFor.Round(time.Second), graceMin, nextEpoch)
	}
}

func (m *haManager) runStandbyHealthLoop(ctx context.Context, primaryURL string) {
	for {
		wait := m.effectiveStandbyHealthInterval()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if m.Role() == "standby" {
			m.standbyHealthTickOnce(ctx, primaryURL)
		}
	}
}

// standbyTickOnce performs one synchronous standby replication step (and falls
// back to an immediate health probe / outage evaluation when the pull fails,
// or lease renewal if already promoted).
func (m *haManager) standbyTickOnce(ctx context.Context, primaryURL string) {
	if m.Role() == "primary" {
		_ = m.ArbitrateLeaseOnce(ctx)
		return
	}
	if !m.standbyPullOnce(ctx, primaryURL) {
		m.standbyHealthTickOnce(ctx, primaryURL)
	}
}

// standbyPullPlan says when a standby pulls the database again.
type standbyPullPlan struct {
	next  time.Time
	epoch uint64
	retry time.Duration // the last wait after a failure
}

// due is also true after a switch, which starts a new epoch.
func (p *standbyPullPlan) due(now time.Time, epoch uint64) bool {
	return epoch != p.epoch || !now.Before(p.next)
}

// done plans the next pull. After failures it waits longer each time, up to
// interval, since a pull that breaks has cost as much as one that did not. A
// switch starts over.
func (p *standbyPullPlan) done(now time.Time, epoch uint64, synced bool, interval time.Duration) {
	if synced || epoch != p.epoch {
		p.retry = 0
	}
	wait := interval
	if !synced {
		p.retry = min(max(2*p.retry, haStandbyRetryInterval), interval)
		wait = p.retry
	}
	p.next, p.epoch = now.Add(wait), epoch
}

func (m *haManager) standbySyncState() (epoch, syncs uint64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Lease.Epoch, m.standbySyncs
}

func (m *haManager) standbyPullWhenDue(ctx context.Context, primaryURL string, plan *standbyPullPlan, now func() time.Time) {
	epoch, before := m.standbySyncState()
	if m.Role() != "standby" || !plan.due(now(), epoch) {
		return
	}
	m.standbyPullOnce(ctx, primaryURL)
	epoch, after := m.standbySyncState()
	plan.done(now(), epoch, after > before, m.effectiveStandbySyncInterval())
}

func (m *haManager) runStandbyLoop(ctx context.Context) {
	if strings.TrimSpace(m.opts.PrimaryURL) == "" {
		if m.Role() == "primary" {
			_ = m.ArbitrateLeaseOnce(ctx)
			m.runLeaseLoop(ctx)
		}
		return
	}
	primaryURL, err := m.normalizeRemoteHAURL(m.opts.PrimaryURL)
	if err != nil {
		log.Printf("ha standby: invalid primary URL %q: %v", m.opts.PrimaryURL, err)
		return
	}
	defer func() {
		m.mu.Lock()
		m.stopLeaseTimerLocked()
		m.cancelActiveStandbyPullLocked()
		m.mu.Unlock()
	}()
	if m.Role() == "primary" {
		_ = m.ArbitrateLeaseOnce(ctx)
	}
	go m.runLeaseLoop(ctx)
	go m.runStandbyHealthLoop(ctx, primaryURL)
	go m.runUploadLoop(ctx, primaryURL)
	var plan standbyPullPlan
	for {
		m.tidyDeltaBases()
		m.standbyPullWhenDue(ctx, primaryURL, &plan, time.Now)
		timer := time.NewTimer(min(m.effectiveStandbySyncInterval(), haStandbyRetryInterval))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
