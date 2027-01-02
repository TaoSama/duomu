package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	haConfigKVKey           = "ha_config_v1"
	haDefaultGraceMin       = 10
	haLagThresholdSec       = int(2 * haStandbySyncInterval / time.Second) // one missed pull is no alarm
	haStandbySyncInterval   = 5 * time.Minute                              // every pull is the whole database
	haStandbyRetryInterval  = 30 * time.Second
	haStandbyHealthInterval = 5 * time.Second
	haLeaseRenewMaxInterval = 5 * time.Second
	haMaxSnapshotBytes      = 1 << 30
	haColdAckLimit          = 256 << 10
	haColdDailyOverdue      = 24 * time.Hour
	haColdWeeklyOverdue     = 7 * 24 * time.Hour
	haColdBackupDirName     = ".duomu-cold-backup"
	haStandbySubdir         = "ha-standby"
	haSanitizedTokenHolder  = "<HA_PEER_TOKEN>"
	haProtocolVersion       = "duomu-ha-v1"
	nodePingPath            = "/api/node/ping"
	nodeHAColdSnapshotPath  = "/api/node/ha/cold-snapshot"

	haReceiptTTL             = 30 * time.Second
	haRestartWaitDeadline    = 15 * time.Second
	haFailbackResumeDeadline = 20 * time.Second
)

// HAOptions holds CLI startup options for Hub high-availability roles.
type HAOptions struct {
	Standby           bool
	PrimaryURL        string
	AdvertiseURL      string
	PeerToken         string
	LeaseURL          string
	AllowInsecureHTTP bool
}

// WarmStandby represents an independently addressed standby Hub VPS.
// Warm standbys are strictly isolated from paired working machines (duomu node).
type WarmStandby struct {
	Router            HARouterStatus `json:"router"`
	Uploads           HAUploadStatus `json:"uploads"`
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	URL               string         `json:"url"`
	Version           string         `json:"version,omitempty"`
	PeerToken         string         `json:"peer_token,omitempty"`
	Reachable         bool           `json:"reachable"`
	Synced            bool           `json:"synced"`
	LatencyMS         int64          `json:"latency_ms"`
	SyncLagSec        int            `json:"sync_lag_sec"`
	LastSyncAt        time.Time      `json:"last_sync_at,omitempty"`
	LastProbeAt       time.Time      `json:"last_probe_at,omitempty"`
	LastError         string         `json:"last_error,omitempty"`
	PolicySyncPending bool           `json:"policy_sync_pending,omitempty"`
	HubID             string         `json:"hub_id,omitempty"`      // which hub answers there, see identity
	InstanceID        string         `json:"instance_id,omitempty"` // persistent random ID stored only in peer's ha_local_state.json
}

// caughtUp is what a planned switch asks for.
func (w WarmStandby) caughtUp() bool {
	return w.Synced && w.SyncLagSec >= 0 && w.SyncLagSec <= haLagThresholdSec
}

// redacted returns a copy safe for UI/API responses (strips PeerToken).
func (w WarmStandby) redacted() WarmStandby {
	w.PeerToken = ""
	return w
}

// ColdRecord persists the most recent successful cold snapshot for a working machine.
type ColdRecord struct {
	LastOKAt      time.Time `json:"last_ok_at,omitempty"`
	SizeBytes     int64     `json:"size_bytes,omitempty"`
	FileCount     int       `json:"file_count,omitempty"`
	Path          string    `json:"path,omitempty"`
	Files         []string  `json:"files,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	MirrorWarning string    `json:"mirror_warning,omitempty"`
}

// HALease tracks the monotonic split-brain lease lock epoch and active holder.
type HALease struct {
	Epoch     uint64    `json:"epoch"`
	Holder    string    `json:"holder"`
	HolderID  string    `json:"holder_id"` // "primary" or warm standby ID
	HolderURL string    `json:"holder_url,omitempty"`
	Fenced    bool      `json:"fenced,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// HATransition persists in-flight or committed failover transitions so retries
// are idempotent and lost responses never un-fence an old primary.
type HATransition struct {
	Epoch            uint64         `json:"epoch"`
	Action           string         `json:"action"` // "drill" | "promote" | "failback" | "demote"
	OpID             string         `json:"op_id,omitempty"`
	TargetID         string         `json:"target_id,omitempty"`
	TargetURL        string         `json:"target_url,omitempty"`
	TargetHubID      string         `json:"target_hub_id,omitempty"`
	TargetInstanceID string         `json:"target_instance_id,omitempty"`
	Holder           string         `json:"holder,omitempty"`
	Stage       string         `json:"stage,omitempty"` // "fenced" | "install_sent" | "promote_sent" | "promote_uncertain" | "demoting_standby" | "failback_sync_pending" | "failback_installing" | "failback_installed" | "failback_uncertain" | "committed"
	ExpectedSHA string         `json:"expected_sha,omitempty"`
	ExpectedSeq uint64         `json:"expected_seq,omitempty"`
	StoppedAt   time.Time      `json:"stopped_at,omitzero"`
	Steps       []HASwitchStep `json:"steps,omitempty"`
	StartedAt   time.Time      `json:"started_at,omitempty"`
	CommittedAt time.Time      `json:"committed_at,omitempty"`
	WasActive   bool           `json:"was_active,omitempty"` // the demoted hub has all writes
}

// HAInstalledReceipt records a passive, single-use receipt for a swapped
// herd.db copy before the process restarts. It NEVER authorizes writing by
// itself: promotion always requires a fresh post-restart claim/ticket/lease.
type HAInstalledReceipt struct {
	State               string    `json:"state"` // "installing" | "installed"
	OpID                string    `json:"op_id"`
	Action              string    `json:"action"` // "promote" | "drill" | "failback" | "outage-promote" | "auto-promote"
	Source              string    `json:"source,omitempty"`
	Epoch               uint64    `json:"epoch"`
	Seq                 uint64    `json:"seq"`
	SHA256              string    `json:"sha256"`
	DBSeal              string    `json:"db_seal,omitempty"`
	InstalledFileSHA256 string    `json:"installed_file_sha256,omitempty"`
	InstalledFileSize   int64     `json:"installed_file_size,omitempty"`
	BootVerified        bool      `json:"boot_verified,omitempty"`
	ContactGen          uint64    `json:"contact_gen,omitempty"` // true once a process verified & opened herd.db; a later restart voids promotion
	RouterDigest        string    `json:"router_digest,omitempty"`
	KeysVersion     string    `json:"keys_version,omitempty"`
	DoubtDrafts     bool      `json:"doubt_drafts,omitempty"`
	PrevDBPath      string    `json:"prev_db_path,omitempty"`
	Warnings        []string  `json:"warnings,omitempty"`
	InstalledAt     time.Time `json:"installed_at,omitzero"`
	InstalledBootNS int64     `json:"installed_boot_ns,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	ExpiresBootNS   int64     `json:"expires_boot_ns,omitempty"`
}

// HALastOp persists the outcome of the latest HA switch operation so an
// interrupted HTTP request can poll /api/ha/status by op_id.
type HALastOp struct {
	ID         string    `json:"id"`
	Action     string    `json:"action,omitempty"`
	State      string    `json:"state"` // "restarting" | "done" | "failed" | "uncertain"
	Error      string    `json:"error,omitempty"`
	Warnings   []string  `json:"warnings,omitempty"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// HAFailoverState tracks an in-progress or completed failover transition.
type HAFailoverState struct {
	State            string    `json:"state"` // "idle" | "preparing" | "switching" | "standby" | "lagging" | "uncertain"
	Action           string    `json:"action,omitempty"`
	OpID             string    `json:"op_id,omitempty"`
	FromName         string    `json:"from_name,omitempty"`
	ToName           string    `json:"to_name,omitempty"`
	TargetID         string    `json:"target_id,omitempty"`
	Step             int       `json:"step,omitempty"`
	ReconnectedNodes int       `json:"reconnected_nodes,omitempty"`
	TotalNodes       int       `json:"total_nodes,omitempty"`
	Error            string    `json:"error,omitempty"`
	StandbyRole      string    `json:"standby_role,omitempty"` // when uncertain: "standby", "primary", "unknown" or "" for no answer
	Actions          []string  `json:"actions,omitempty"`
	Warnings         []string  `json:"warnings,omitempty"`
	StartedAt        time.Time `json:"started_at,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// HAConfig is persisted in herd.db kv under ha_config_v1.
type HAConfig struct {
	WarmStandbys   []WarmStandby         `json:"warm_standbys"`
	ActiveWarmID   string                `json:"active_warm_id"`
	GraceMin       int                   `json:"grace_min"`
	ColdMachineID  string                `json:"cold_machine_id"`
	ColdSchedule   string                `json:"cold_schedule"` // "daily" | "weekly"
	ColdHistory    map[string]ColdRecord `json:"cold_history,omitempty"`
	Lease          HALease               `json:"lease"`
	PersistedRole  string                `json:"persisted_role,omitempty"` // "primary" | "standby" | "fenced"
	LastTransition *HATransition         `json:"last_transition,omitempty"`
	Pending        *HATransition         `json:"pending,omitempty"`
	Owner          *haOwner              `json:"owner,omitempty"` // of a standby
}

type nodeLatencyStat struct {
	LatencyMS int64
	FreeGB    int64
	CheckedAt time.Time
}

type HAProbeResult struct {
	OK         bool      `json:"ok"`
	Reachable  bool      `json:"reachable"`
	URL        string    `json:"url"`
	Name       string    `json:"name,omitempty"`
	Role       string    `json:"role,omitempty"`
	Version    string    `json:"version,omitempty"`
	Protocol   string    `json:"protocol,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	Synced     bool      `json:"synced"`
	SyncLagSec int       `json:"sync_lag_sec"`
	Epoch      uint64    `json:"epoch,omitempty"`
	LastSyncAt time.Time `json:"last_sync_at,omitempty"`
	Error      string    `json:"error,omitempty"`
	votes      bool      // it writes only while it has votes
}

type HAMachineLatency struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	OS         string    `json:"os,omitempty"`
	Online     bool      `json:"online"`
	ConnState  string    `json:"conn_state,omitempty"`
	ConnReason string    `json:"conn_reason,omitempty"`
	ConnSince  time.Time `json:"conn_since,omitempty"`
	IsRouter   bool      `json:"is_router,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	FreeGB     int64     `json:"free_gb,omitempty"`
	Version    string    `json:"version,omitempty"`
}

type HAColdStatus struct {
	MachineID   string                `json:"machine_id"`
	MachineName string                `json:"machine_name,omitempty"`
	Schedule    string                `json:"schedule"`
	Online      bool                  `json:"online"`
	LatencyMS   int64                 `json:"latency_ms"`
	FreeGB      int64                 `json:"free_gb,omitempty"`
	LastOKAt    *time.Time            `json:"last_ok_at,omitempty"`
	SizeBytes   int64                 `json:"size_bytes,omitempty"`
	Path        string                `json:"path,omitempty"`
	Files       []string              `json:"files,omitempty"`
	Overdue     bool                  `json:"overdue"`
	BackupDir   string                `json:"backup_dir"`
	History     map[string]ColdRecord `json:"history,omitempty"`
}

type HAPrimaryStatus struct {
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Host       string    `json:"host"`
	Online     bool      `json:"online"`
	ConnState  string    `json:"conn_state,omitempty"`
	ConnReason string    `json:"conn_reason,omitempty"`
	ConnSince  time.Time `json:"conn_since,omitempty"`
	IsRouter   bool      `json:"is_router,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	Version    string    `json:"version"`
	Latest     string    `json:"latest,omitempty"`
}

type HAColdRecoveryGuide struct {
	PrimaryName string     `json:"primary_name"`
	PrimaryHost string     `json:"primary_host"`
	StandbyName string     `json:"standby_name,omitempty"`
	StandbyHost string     `json:"standby_host,omitempty"`
	ColdMachine string     `json:"cold_machine,omitempty"`
	BackupDir   string     `json:"backup_dir"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	Overdue     bool       `json:"overdue"`
}

type HAStatusResponse struct {
	Router             HARouterStatus            `json:"router"`
	KBSnapshotOwner    *kbHAOwner                `json:"kb_snapshot_owner,omitempty"`
	Uploads            HAUploadStatus            `json:"uploads"`
	Mode               string                    `json:"mode"` // "single" | "ha"
	Sys                string                    `json:"sys"`  // "single" | "healthy" | "lagging" | "switching" | "standby"
	Role               string                    `json:"role"` // "primary" | "standby" | "fenced"
	Primary            HAPrimaryStatus           `json:"primary"`
	WarmStandbys       []WarmStandby             `json:"warm_standbys"`
	ActiveWarmID       string                    `json:"active_warm_id"`
	GraceMin           int                       `json:"grace_min"`
	Lease              HALease                   `json:"lease"`
	Failover           HAFailoverState           `json:"failover"`
	BootWait           *HABootWait               `json:"boot_wait,omitempty"`
	Cold               HAColdStatus              `json:"cold"`
	Machines           []HAMachineLatency        `json:"machines"`
	CommandTemplate    string                    `json:"command_template"`
	ColdRecovery       HAColdRecoveryGuide       `json:"cold_recovery"`
	OutagePromoteToken string                    `json:"outage_promote_token,omitempty"`
	StandbyURL         string                    `json:"standby_url,omitempty"`
	HasArbiter         bool                      `json:"has_arbiter"`
	Votes              *HAVoteStatus             `json:"votes,omitempty"`
	SwitchTimings      map[string]HASwitchTiming `json:"switch_timings,omitempty"`
	Drill              *HADrill                  `json:"drill,omitempty"`
	PolicySyncPending  bool                      `json:"policy_sync_pending,omitempty"`
	LagThresholdSec    int                       `json:"lag_threshold_sec,omitempty"`
	BootLoadError      string                    `json:"boot_load_error,omitempty"`
	LoadWarnings       []string                  `json:"load_warnings,omitempty"`
	ConfigLost         bool                      `json:"config_lost,omitempty"`
	StateReason        string                    `json:"state_reason,omitempty"`
	LastOp             *HALastOp                 `json:"last_op,omitempty"`
	AutoWaitReason     string                    `json:"auto_wait_reason,omitempty"`
}

type verifiedSnapStamp struct {
	path   string
	sha256 string
	stamp  uploadStamp
}

type haManager struct {
	routerStatus                  HARouterStatus
	kbSnapshotOwner               *kbHAOwner
	kbPeerOwner                   *kbHAOwner
	kbPeerID                      string
	uploadMu                      sync.Mutex
	keysMu                        sync.Mutex // the files in haKeysDir and those they are for
	keysPullMu                    sync.Mutex // held while asking for them, unlike keysMu
	uploadCache                   haUploadCache
	uploadStatus                  HAUploadStatus
	coldRunning                   atomic.Bool
	standbyPullRunning            atomic.Bool
	standbyHealthRunning          atomic.Bool
	snapshotBuilds                atomic.Int64
	mu                            sync.RWMutex
	syncCommitMu                  sync.Mutex
	snapshotGenMu                 sync.Mutex
	srv                           *Server
	db                            *sql.DB
	dataDir                       string
	opts                          HAOptions
	cfg                           HAConfig
	configVersion                 uint64
	switchMu                      sync.Mutex // held for a whole switch, see TriggerFailover, or change of the standbys
	standbyClaim                  haClaim    // on the primary
	claim                         haClaim    // on the standby
	clock                         func() time.Duration
	takeover                      haTakeover    // on the standby
	writingSince                  time.Duration // on clock, see writingForLocked
	bootWait                      *HABootWait
	configLost                    bool
	configLostReason              string
	instanceID                    string
	verifiedDBInfo                os.FileInfo // in-memory only; pinned inode from this process's pre-open verification
	contactGen                    uint64
	watch                         haStopwatch
	checked                       haChecked
	liveReceiveMu                 sync.Mutex // one prepare or finish at a time
	liveSendMu                    sync.Mutex // serialize source streams, never hold liveMu over network I/O
	liveMu                        sync.Mutex // for the ones below, after mu
	live                          *haLiveSource
	liveFile                      *os.File // the open database, see releaseLiveFile
	liveCopy                      *haLiveCopy
	drill                         *HADrill
	drillStay, drillNodesWait     time.Duration
	timings                       map[string]HASwitchTiming // of the last switches, by action
	preparing                     *HAFailoverState          // status only, leaves the lease and recovery state unchanged
	failover                      HAFailoverState
	role                          string // "primary" | "standby" | "fenced"
	peerTokenVal                  string
	standbySyncAt                 time.Time
	standbySyncs                  uint64 // syncs that are saved for good
	standbySyncBytes              int64
	standbySnapPath               string
	standbySnapFrom               string
	standbySnapSHA                string
	standbySnapEpoch              uint64
	standbySyncSeq                uint64
	verifiedSnap                  verifiedSnapStamp
	primarySyncSeq                uint64
	lastSnapFP                    string
	lastSnapSHA                   string
	lastSnapEpoch                 uint64
	lastSnapSeq                   uint64
	primaryDownSince              time.Time
	primaryLatencyMS              int64
	leaseExpiresAt                time.Time
	leaseFenceTimer               *time.Timer
	leaseWakeCh                   chan struct{}
	leaseOpSem                    chan struct{}
	leaseRenewGen                 uint64
	standbyPullCancel             context.CancelFunc
	deltaMu                       sync.Mutex // the files in haDeltaDir
	pullKind                      string     // how the last snapshot came, for the log
	leaseTTLOverride              time.Duration
	transferTimeoutOverride       time.Duration
	standbySyncIntervalOverride   time.Duration
	standbyHealthIntervalOverride time.Duration
	needsBootArbitration          bool
	policyVersion                 uint64
	arbiterPolicyPending          bool
	autoEligible                  bool
	nodeStats                     map[string]nodeLatencyStat
	httpClient                    *http.Client
	nowFn                         func() time.Time
	votes                         HAVoteStatus  // see ha_votes.go
	voterEpoch                    uint64        // the last term of the voter
	voterPolicy                   uint64        // the last policy it has
	voterLine                     haVoterLine   // on the standby, to the voter
	promised                      time.Duration // on the standby, until when on m.clock
	primaryVotes                  bool          // on the standby: its primary writes only with votes
	stepDelay                     time.Duration
	allowInsecureHTTP             bool
	bootLoadErr                   string
	loadWarnings                  []string
	installed                     *HAInstalledReceipt
	provenEpoch                   uint64 // monotonic highest generation proven locally or from a verified peer
	lastOp                        *HALastOp
	lastClaimAt                   time.Time
	lastClaimBoot                 time.Duration
	autoFailedSnapSHA             string
	autoWaitReason                string
	restarting                    bool
	restartWaitDeadlineOverride   time.Duration
	receiptTTLOverride            time.Duration
	failbackOpNotify              func(opID string)
	testAfterInstallSwap          func()
}

func newHAManager(srv *Server, db *sql.DB, dataDir string, opts HAOptions) *haManager {
	role := "primary"
	if opts.Standby {
		role = "standby"
	}
	allowHTTP := opts.AllowInsecureHTTP || duomuEnv("HA_ALLOW_HTTP") == "1"
	peerTok := strings.TrimSpace(opts.PeerToken)
	if peerTok == "" && dataDir != "" {
		if b, err := os.ReadFile(filepath.Join(dataDir, "ha_token")); err == nil {
			peerTok = strings.TrimSpace(string(b))
		}
	}
	if peerTok == "" {
		peerTok = randomToken()
		if dataDir != "" {
			if realDir, err := evalExistingOrCreateDir(dataDir); err == nil {
				_ = writeAtomicVerifiedFile(realDir, "ha_token", []byte(peerTok+"\n"), 0o600, nil)
			}
		}
	}
	m := &haManager{
		srv:               srv,
		db:                db,
		dataDir:           dataDir,
		opts:              opts,
		role:              role,
		peerTokenVal:      peerTok,
		failover:          HAFailoverState{State: "idle"},
		leaseWakeCh:       make(chan struct{}, 1),
		leaseOpSem:        make(chan struct{}, 1),
		nodeStats:         map[string]nodeLatencyStat{},
		httpClient:        &http.Client{Timeout: 8 * time.Second},
		allowInsecureHTTP: allowHTTP,
		clock:             sinceBoot,
		drillStay:         haDrillStay,
		drillNodesWait:    haDrillNodesWait,
	}
	m.writingSince = m.clock()
	m.claim.at = m.clock() // one from before the restart may be under way
	m.cfg = m.defaultConfig()
	hadDB := m.loadConfig()
	hadLocal := m.loadLocalState()
	if m.instanceID == "" && !m.configLost {
		m.instanceID = randomToken()
	}
	// Restore conservative quiet-window anchor from persisted claim timestamps
	// so planned outage-promote restarts do not force a false 60s wait while
	// preserving full haClaimQuiet protection whenever clocks skew or are absent.
	if !m.lastClaimAt.IsZero() && m.lastClaimBoot > 0 {
		nowBoot := m.clock()
		nowWall := m.now()
		if nowBoot >= m.lastClaimBoot && !nowWall.Before(m.lastClaimAt) {
			elapsed := min(nowBoot-m.lastClaimBoot, nowWall.Sub(m.lastClaimAt))
			if elapsed >= 0 {
				m.claim.at = nowBoot - elapsed
			}
		}
	}
	m.cleanKeyTemps()
	m.cleanDeltaDir()
	m.tidyDeltaBases()
	cleanPreSwapDBDir(dataDir)
	if last := m.cfg.LastTransition; m.role == "primary" && m.cfg.Pending == nil && last != nil && last.Action == haTransitionByHand {
		if err := m.routerAfterRelease(); err != nil {
			log.Printf("ha: restore the Router checkpoint: %v", err) // memory stays read-only until it is verified
		}
	}
	m.restoreRouterStatus()
	// On startup/re-entry, require exclusive lease / peer arbitration before
	// opening business writes whenever an external lease arbiter is configured
	// OR a restarted primary has an active warm standby that may have promoted.
	if m.role == "primary" {
		if strings.TrimSpace(m.opts.LeaseURL) != "" {
			m.needsBootArbitration = true
		} else if (hadLocal || hadDB) && m.cfg.ActiveWarmID != "" || m.configLost {
			m.needsBootArbitration = true
		}
	}
	return m
}

func (m *haManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// PeerToken returns the dedicated scoped HA peer token (never the master token).
func (m *haManager) PeerToken() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.peerTokenVal
}

// VerifyPeerToken verifies an incoming HA peer token in constant time.
func (m *haManager) VerifyPeerToken(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	m.mu.RLock()
	want := m.peerTokenVal
	m.mu.RUnlock()
	if want == "" {
		return false
	}
	x, y := sha256.Sum256([]byte(candidate)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// OutagePromoteToken derives a scoped HMAC token from the peer HA token so
// authenticated browsers can request direct standby promotion during primary outage
// without ever exposing the master token or raw peer token.
func (m *haManager) OutagePromoteToken(peerTok string) string {
	if strings.TrimSpace(peerTok) == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(peerTok))
	mac.Write([]byte("duomu-ha-outage-promote-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *haManager) VerifyOutagePromoteToken(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	want := m.OutagePromoteToken(m.PeerToken())
	if want == "" {
		return false
	}
	x, y := sha256.Sum256([]byte(candidate)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// Role returns the current HA role ("primary", "standby", or "fenced").
func (m *haManager) Role() string {
	if m == nil {
		return "primary"
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.role
}

func (m *haManager) leaseEpoch() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Lease.Epoch
}

// AcceptsBusinessWrites reports whether this Hub currently holds an unfenced,
// arbitrated, unexpired primary lease and may accept mutating business requests
// or node tunnels.
func (m *haManager) AcceptsBusinessWrites() bool {
	if m == nil {
		return true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.acceptsBusinessWritesLocked()
}

// startWritingLocked goes with every change that has this hub take writes.
func (m *haManager) startWritingLocked() {
	m.needsBootArbitration = false
	m.writingSince = m.clock()
}

// writingForLocked is for how long this hub has taken writes without a break, as
// far as it knows since it was started. Before that another one may have.
func (m *haManager) writingForLocked() time.Duration {
	if !m.acceptsBusinessWritesLocked() {
		return 0
	}
	return m.clock() - m.writingSince
}

// peerURLLocked is the address of the other hub, if there is one.
func (m *haManager) peerURLLocked() string {
	if m.opts.Standby {
		u, err := normalizeHAURL(m.opts.PrimaryURL) // primaryURL may be of this hub
		if err != nil {
			return ""
		}
		return u
	}
	if w := m.activeWarmLocked(); w != nil {
		return w.URL
	}
	return ""
}

var (
	errHABootLoadFailed     = errors.New("database failed to load cleanly at startup; writes are disabled")
	errHANoInstalledReceipt = errors.New("no installed snapshot receipt")
)

func (m *haManager) setBootLoadError(err error) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if err != nil {
		m.bootLoadErr = err.Error()
		if m.failover.State == "" || m.failover.State == "idle" {
			m.failover = HAFailoverState{
				State:     "uncertain",
				Error:     err.Error(),
				UpdatedAt: m.now(),
			}
		} else if m.failover.Error == "" {
			m.failover.Error = err.Error()
			m.failover.UpdatedAt = m.now()
		}
	} else {
		m.bootLoadErr = ""
	}
	m.mu.Unlock()
}

func (m *haManager) setVerifiedInstalledDBInfo(fi os.FileInfo) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.verifiedDBInfo = fi
	m.mu.Unlock()
}

func (m *haManager) bootLoadError() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.bootLoadErr
}

func (m *haManager) setLoadWarnings(warnings []string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.loadWarnings = append([]string(nil), warnings...)
	m.mu.Unlock()
}

// notePrimaryContactLocked records verified contact with the primary hub.
// It advances contactGen (so any in-flight manual takeover or outage
// confirmation issued before this moment is rejected), voids any outstanding
// manual ticket and outage/auto-promote installed receipt, and restarts the
// outage and quiet observation periods.
func (m *haManager) notePrimaryContactLocked() {
	m.contactGen++
	m.takeover = haTakeover{}
	m.primaryDownSince = time.Time{}
	nowWall := m.now()
	nowBoot := m.clock()
	m.claim.at = nowBoot
	m.lastClaimAt = nowWall
	m.lastClaimBoot = nowBoot
	if m.installed != nil && (m.installed.Action == "outage-promote" || m.installed.Action == "auto-promote") {
		m.installed = nil
	}
}

// observePrimaryContact records verified contact with the primary under lock
// and persists the voided ticket/receipt and restarted observation window.
func (m *haManager) observePrimaryContact() error {
	m.mu.Lock()
	m.notePrimaryContactLocked()
	err := m.saveLocalStateLocked()
	m.mu.Unlock()
	if err != nil {
		log.Printf("ha standby: persist primary contact state: %v", err)
	}
	return err
}

func (m *haManager) effectiveRestartWaitDeadline() time.Duration {
	m.mu.RLock()
	ov := m.restartWaitDeadlineOverride
	m.mu.RUnlock()
	if ov > 0 {
		return ov
	}
	return haRestartWaitDeadline
}

func (m *haManager) effectiveReceiptTTL() time.Duration {
	if m.receiptTTLOverride > 0 {
		return m.receiptTTLOverride
	}
	return haReceiptTTL
}

func (m *haManager) receiptExpiredLocked(r *HAInstalledReceipt) bool {
	if r == nil || r.State != "installed" {
		return true
	}
	nowWall := m.now()
	nowBoot := m.clock()
	if r.ExpiresAt.IsZero() || !nowWall.Before(r.ExpiresAt) {
		return true
	}
	if r.InstalledAt.IsZero() || nowWall.Before(r.InstalledAt.Add(-time.Second)) {
		return true
	}
	if r.ExpiresBootNS <= 0 || r.InstalledBootNS <= 0 {
		return true
	}
	bootNS := int64(nowBoot)
	// Rebooted or monotonic clock went backwards, or deadline reached/elapsed.
	if bootNS < r.InstalledBootNS || bootNS >= r.ExpiresBootNS {
		return true
	}
	return false
}

func (m *haManager) receiptMatchesLocked(r *HAInstalledReceipt, action, opID, source string, epoch, seq uint64, sha string, doubtDrafts bool) error {
	if r == nil {
		return errHANoInstalledReceipt
	}
	if r.State != "installed" {
		return fmt.Errorf("installed receipt is incomplete (%s)", r.State)
	}
	if m.receiptExpiredLocked(r) {
		return errors.New("installed snapshot receipt expired")
	}
	if opID != "" && r.OpID != opID {
		return fmt.Errorf("installed receipt op %q != want %q", r.OpID, opID)
	}
	if action != "" && r.Action != action {
		return fmt.Errorf("installed receipt action %q != want %q", r.Action, action)
	}
	if source != "" && r.Source != source {
		return fmt.Errorf("installed receipt source %q != want %q", r.Source, source)
	}
	if epoch > 0 && r.Epoch != epoch {
		return fmt.Errorf("installed receipt epoch %d != want %d", r.Epoch, epoch)
	}
	if seq > 0 && r.Seq != seq {
		return fmt.Errorf("installed receipt seq %d != want %d", r.Seq, seq)
	}
	if sha != "" && !strings.EqualFold(r.SHA256, strings.TrimSpace(sha)) {
		return fmt.Errorf("%w: installed %s != want %s", errHASnapMismatch, r.SHA256, sha)
	}
	if r.DoubtDrafts != doubtDrafts {
		return fmt.Errorf("installed receipt draft mode mismatch (got %v, want %v)", r.DoubtDrafts, doubtDrafts)
	}
	return nil
}

func (m *haManager) cloneInstalledLocked() *HAInstalledReceipt {
	if m.installed == nil {
		return nil
	}
	cp := *m.installed
	cp.Warnings = append([]string(nil), m.installed.Warnings...)
	return &cp
}

func (m *haManager) acceptsBusinessWritesLocked() bool {
	if m.restarting || m.bootLoadErr != "" || m.configLost || m.role == "unknown" {
		return false
	}
	if m.role != "primary" || m.cfg.Lease.Fenced || m.needsBootArbitration {
		return false
	}
	if m.cfg.Pending != nil && m.cfg.Pending.Stage != "" && m.cfg.Pending.Stage != "committed" {
		return false
	}
	if m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary" {
		return false
	}
	if m.leasedLocked() {
		if m.leaseExpiresAt.IsZero() || leaseOver(m.now(), m.leaseExpiresAt) {
			return false
		}
	}
	return true
}

// ShouldRunActiveRuntime reports whether active schedulers/extensions should run.
func (m *haManager) ShouldRunActiveRuntime() bool {
	return m.AcceptsBusinessWrites()
}

// HubCandidates returns the ordered list of Hub URLs working nodes should dial
// (primary first, followed by active warm standby if configured).
func (m *haManager) HubCandidates() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if u, err := normalizeHAURL(raw); err == nil && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	if m.role == "primary" {
		if m.opts.AdvertiseURL != "" {
			add(m.opts.AdvertiseURL)
		}
		add(m.primaryURL())
	} else {
		add(m.primaryURL())
	}
	if w := m.activeWarmLocked(); w != nil {
		add(w.URL)
	}
	return out
}

func (m *haManager) primaryName() string {
	if m.srv != nil && m.srv.herdr != nil && m.srv.herdr.local != nil && strings.TrimSpace(m.srv.herdr.local.Name) != "" {
		return strings.TrimSpace(m.srv.herdr.local.Name)
	}
	h, _ := os.Hostname()
	h = strings.TrimSuffix(strings.TrimSpace(h), ".local")
	if h == "" {
		return "hub"
	}
	return h
}

func (m *haManager) selfURL() string {
	if m.opts.Standby {
		if u, err := normalizeHAURL(m.opts.AdvertiseURL); err == nil {
			return u
		}
		return strings.TrimSpace(m.opts.AdvertiseURL)
	}
	if u, err := normalizeHAURL(m.opts.AdvertiseURL); err == nil {
		return u
	}
	return m.primaryURL()
}

func (m *haManager) primaryURL() string {
	if m.opts.Standby && strings.TrimSpace(m.opts.PrimaryURL) != "" {
		if u, err := normalizeHAURL(m.opts.PrimaryURL); err == nil {
			return u
		}
	}
	if m.srv != nil {
		for _, raw := range m.srv.publicURLs {
			if u, err := normalizeHAURL(raw); err == nil {
				return u
			}
		}
		addrs := m.srv.addresses(nil)
		for _, raw := range addrs {
			if u, err := normalizeHAURL(raw); err == nil {
				return u
			}
		}
	}
	return "https://hub.example.com"
}

func (m *haManager) defaultConfig() HAConfig {
	initRole := "primary"
	grace := haDefaultGraceMin
	if m.opts.Standby {
		initRole = "standby"
		// Standbys NEVER self-authorize automatic failover; grace_min &
		// auto_eligible must be explicitly propagated from the active primary.
		grace = 0
	}
	return HAConfig{
		WarmStandbys:  []WarmStandby{},
		GraceMin:      grace,
		ColdSchedule:  "daily",
		ColdHistory:   map[string]ColdRecord{},
		PersistedRole: initRole,
		Lease: HALease{
			Epoch:     1,
			Holder:    m.primaryName(),
			HolderID:  "primary",
			HolderURL: m.primaryURL(),
			UpdatedAt: m.now(),
		},
	}
}

func (m *haManager) loadConfig() bool {
	if m.db == nil {
		return false
	}
	var raw string
	if err := m.db.QueryRow("SELECT v FROM kv WHERE k = ?", haConfigKVKey).Scan(&raw); err != nil || raw == "" {
		return false
	}
	var cfg HAConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return false
	}
	if cfg.WarmStandbys == nil {
		cfg.WarmStandbys = []WarmStandby{}
	}
	if !isValidGraceMin(cfg.GraceMin) {
		if m.opts.Standby {
			cfg.GraceMin = 0
		} else {
			cfg.GraceMin = haDefaultGraceMin
		}
	}
	if cfg.ColdSchedule != "daily" && cfg.ColdSchedule != "weekly" {
		cfg.ColdSchedule = "daily"
	}
	if cfg.ColdHistory == nil {
		cfg.ColdHistory = map[string]ColdRecord{}
	}
	if cfg.Lease.Epoch == 0 {
		cfg.Lease.Epoch = 1
	}
	if cfg.Lease.Holder == "" {
		cfg.Lease.Holder = m.primaryName()
		cfg.Lease.HolderID = "primary"
	}
	m.cfg = cfg

	// Never infer local role from an incoming peer database when the role in
	// herd.db conflicts with this Hub's startup mode. Local role after any
	// switch is authoritative in ha_local_state.json (loaded next).
	switch cfg.PersistedRole {
	case "primary":
		if !m.opts.Standby {
			m.role = "primary"
			if cfg.Lease.HolderID != "" && cfg.Lease.HolderID != "primary" {
				m.role = "fenced"
				m.failover.State = "standby"
			}
		}
	case "fenced":
		if !m.opts.Standby {
			m.role = "fenced"
			if cfg.Pending != nil && cfg.Pending.Stage != "" {
				m.failover = HAFailoverState{
					State:    "uncertain",
					Action:   cfg.Pending.Action,
					TargetID: cfg.Pending.TargetID,
					Error:    "unfinished failover transition: " + cfg.Pending.Stage,
				}
			} else {
				m.failover.State = "standby"
			}
		}
	case "standby":
		if m.opts.Standby {
			m.role = "standby"
		}
	default:
		if cfg.Lease.HolderID != "" && cfg.Lease.HolderID != "primary" && !m.opts.Standby {
			m.role = "fenced"
			m.failover.State = "standby"
		}
	}
	return true
}

func (m *haManager) saveConfigLocked() error {
	// Always persist the local HA journal OUTSIDE herd.db first so a reverse
	// snapshot install or crash can never lose this Hub's role or pending journal.
	if err := m.saveLocalStateLocked(); err != nil {
		return err
	}
	if m.db == nil {
		return nil
	}
	// A fenced pool must stay unwritable, even for the config mirror. The
	// local journal above owns failback progress until snapshot replacement.
	if d, ok := m.db.Driver().(*leaseDriver); ok {
		if l := d.lease.Load(); l != nil && l.ctx.Err() != nil {
			return nil
		}
	}
	b, err := json.Marshal(m.cfg)
	if err != nil {
		return err
	}
	_, err = m.db.Exec("INSERT INTO kv(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", haConfigKVKey, string(b))
	return err
}

func isValidGraceMin(v int) bool {
	return v == 0 || v == 5 || v == 10 || v == 15
}

func isHALoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func normalizeHAURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("empty standby URL")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("URL must start with http:// or https://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("URL must include a hostname")
	}
	if u.User != nil {
		return "", errors.New("URL must not embed credentials")
	}
	u.Scheme = scheme
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// normalizeRemoteHAURL validates standby URLs and enforces HTTPS for non-loopback
// destinations unless insecure HTTP is explicitly opted in for local testing.
func (m *haManager) normalizeRemoteHAURL(raw string) (string, error) {
	clean, err := normalizeHAURL(raw)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(clean)
	if u.Scheme == "http" && !isHALoopbackHost(u.Hostname()) && !m.allowInsecureHTTP {
		return "", errors.New("remote standby URL must use https:// (plaintext http:// is only allowed on loopback)")
	}
	return clean, nil
}

func hostOfHAURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimSpace(raw)
	}
	return u.Host
}

// StandbyStartCommand builds the sanitized standby Hub startup command template.
// It uses the dedicated HA peer token placeholder and never embeds any live secret.
func StandbyStartCommand(primaryURL, advertiseURL string) string {
	p := strings.TrimSpace(primaryURL)
	if p == "" {
		p = "https://hub.example.com"
	}
	a := strings.TrimSpace(advertiseURL)
	if a == "" {
		a = "https://standby.example.com"
	}
	return fmt.Sprintf("duomu --standby --primary %s --advertise %s --ha-token %s", p, a, haSanitizedTokenHolder)
}

func newWarmStandbyID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ws-" + hex.EncodeToString(b[:])
}

func (m *haManager) isLeaseHeldByStandbyLocked() bool {
	return m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary"
}

func (m *haManager) activeWarmLocked() *WarmStandby {
	if m.cfg.ActiveWarmID == "" {
		return nil
	}
	for i := range m.cfg.WarmStandbys {
		if m.cfg.WarmStandbys[i].ID == m.cfg.ActiveWarmID {
			return &m.cfg.WarmStandbys[i]
		}
	}
	return nil
}

// activeWarm is a copy of the standby in use, if there is one.
func (m *haManager) activeWarm() (standby WarmStandby, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if active := m.activeWarmLocked(); active != nil {
		return *active, true
	}
	return standby, false
}

func (m *haManager) findWarmLocked(id string) int {
	for i := range m.cfg.WarmStandbys {
		if m.cfg.WarmStandbys[i].ID == id {
			return i
		}
	}
	return -1
}

func (m *haManager) isWarmStandbyIDLocked(id string) bool {
	if id == "" {
		return false
	}
	return m.findWarmLocked(id) >= 0
}

func isColdRecordOverdue(rec ColdRecord, schedule string, now time.Time) bool {
	if rec.LastOKAt.IsZero() {
		return false
	}
	window := haColdDailyOverdue
	if schedule == "weekly" {
		window = haColdWeeklyOverdue
	}
	return now.Sub(rec.LastOKAt) > window
}

// workingMachinesSnapshot returns ONLY paired working computers (duomu node),
// strictly excluding any warm standby VPS entries.
func (m *haManager) workingMachinesSnapshot() []HAMachineLatency {
	if m.srv == nil || m.srv.auths == nil {
		return []HAMachineLatency{}
	}
	live := map[string]Machine{}
	if m.srv.herdr != nil {
		for _, mc := range m.srv.herdr.Machines() {
			if mc.Local || mc.ID == "" {
				continue
			}
			live[mc.ID] = mc
		}
	}
	m.mu.RLock()
	stats := make(map[string]nodeLatencyStat, len(m.nodeStats))
	for k, v := range m.nodeStats {
		stats[k] = v
	}
	warmIDs := make(map[string]bool, len(m.cfg.WarmStandbys))
	for _, w := range m.cfg.WarmStandbys {
		warmIDs[w.ID] = true
	}
	m.mu.RUnlock()

	now := m.srv.restartNow()
	routerMachine := ""
	if m.srv.sup != nil {
		routerMachine = m.srv.sup.routerOn()
	}
	var out []HAMachineLatency
	for _, d := range m.srv.auths.list() {
		if d.Kind != "machine" || warmIDs[d.ID] {
			continue
		}
		item := HAMachineLatency{
			ID:       d.ID,
			Name:     d.Name,
			OS:       d.OS,
			IsRouter: d.ID == routerMachine,
		}
		if mc, ok := live[d.ID]; ok {
			item.Name = mc.Name
			if mc.OS != "" {
				item.OS = mc.OS
			}
			item.Online = mc.Online
			item.Version = mc.Version
		}
		cs := m.srv.machineConnStatus(d.ID, item.Online, now)
		item.ConnState = cs.State
		item.ConnReason = cs.Reason
		item.ConnSince = cs.Since
		if st, ok := stats[d.ID]; ok && item.Online {
			item.LatencyMS = st.LatencyMS
			item.FreeGB = st.FreeGB
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if out == nil {
		out = []HAMachineLatency{}
	}
	return out
}

func (m *haManager) isWorkingMachineID(id string) bool {
	if id == "" || m.srv == nil || m.srv.auths == nil {
		return false
	}
	m.mu.RLock()
	if m.isWarmStandbyIDLocked(id) {
		m.mu.RUnlock()
		return false
	}
	m.mu.RUnlock()
	d := m.srv.auths.find(id)
	return d != nil && d.Kind == "machine"
}

// resolveSafeSubpath validates that target stays within root after resolving
// root symlinks and rejects symlinks on any target component.
func resolveSafeSubpath(root, rel string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("empty root directory")
	}
	realRoot, err := evalExistingOrCreateDir(root)
	if err != nil {
		return "", err
	}
	cleanRel := filepath.Clean(rel)
	if cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid relative path")
	}
	target := filepath.Join(realRoot, cleanRel)
	parent := filepath.Dir(target)
	if err := ensureRealDirChain(realRoot, parent); err != nil {
		return "", err
	}
	if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("target path is a symlink")
	}
	realParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	realTarget := filepath.Join(realParent, filepath.Base(target))
	prefix := realRoot
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if realTarget != realRoot && !strings.HasPrefix(realTarget, prefix) {
		return "", errors.New("path escapes root directory")
	}
	return realTarget, nil
}

// Status returns the full aggregated HA state for the Web UI and CLI.
func (m *haManager) Status() HAStatusResponse {
	machines := m.workingMachinesSnapshot()
	m.mu.RLock()
	defer m.mu.RUnlock()

	now := m.now()
	pName := m.primaryName()
	pURL := m.primaryURL()
	pHost := hostOfHAURL(pURL)

	warms := make([]WarmStandby, len(m.cfg.WarmStandbys))
	policySyncPending := m.arbiterPolicyPending
	for i, w := range m.cfg.WarmStandbys {
		warms[i] = w.redacted()
		if w.PolicySyncPending {
			policySyncPending = true
		}
	}
	activeWarm := m.activeWarmLocked()

	coldHistory := make(map[string]ColdRecord, len(m.cfg.ColdHistory))
	for k, v := range m.cfg.ColdHistory {
		coldHistory[k] = v
	}

	cold := HAColdStatus{
		MachineID: m.cfg.ColdMachineID,
		Schedule:  m.cfg.ColdSchedule,
		BackupDir: "~/" + haColdBackupDirName,
		History:   coldHistory,
	}
	if cold.MachineID != "" {
		for _, mc := range machines {
			if mc.ID == cold.MachineID {
				cold.MachineName = mc.Name
				cold.Online = mc.Online
				cold.LatencyMS = mc.LatencyMS
				cold.FreeGB = mc.FreeGB
				break
			}
		}
		if rec, ok := m.cfg.ColdHistory[cold.MachineID]; ok {
			if !rec.LastOKAt.IsZero() {
				t := rec.LastOKAt
				cold.LastOKAt = &t
			}
			cold.SizeBytes = rec.SizeBytes
			cold.Path = rec.Path
			cold.Files = rec.Files
			cold.Overdue = isColdRecordOverdue(rec, m.cfg.ColdSchedule, now)
		}
	}

	var votes *HAVoteStatus
	if m.votes.MachineID != "" {
		v := m.votes
		votes = &v
	}
	hasWarm := activeWarm != nil
	hasCold := cold.MachineID != ""
	mode := "single"
	if hasWarm || hasCold {
		mode = "ha"
	}
	hasAlert := m.bootLoadErr != "" || m.configLost || m.role == "unknown" || m.autoWaitReason != "" || m.failover.State == "uncertain"
	sys := "single"
	if hasAlert {
		sys = "switching"
	} else if mode == "ha" {
		switch {
		case m.failover.State == "switching" || m.failover.State == "uncertain":
			sys = "switching"
		case m.isLeaseHeldByStandbyLocked():
			sys = "standby"
		case activeWarm != nil && (!activeWarm.Reachable || !activeWarm.Synced || activeWarm.SyncLagSec > haLagThresholdSec):
			sys = "lagging"
		default:
			sys = "healthy"
		}
	}

	var standbyName, standbyHost, standbyURL, outageTok string
	if activeWarm != nil {
		standbyName = activeWarm.Name
		standbyHost = hostOfHAURL(activeWarm.URL)
		standbyURL = activeWarm.URL
		pt := activeWarm.PeerToken
		if pt == "" {
			pt = m.peerTokenVal
		}
		if activeWarm.Router.Supported {
			outageTok = m.OutagePromoteToken(pt)
		}
	}

	lease := m.cfg.Lease
	if lease.Epoch == 0 {
		lease.Epoch = 1
	}
	if lease.Holder == "" {
		lease.Holder = pName
		lease.HolderID = "primary"
	}

	primaryOnline := m.role != "fenced" && m.role != "unknown" && !m.configLost && m.bootLoadErr == ""
	primaryConn := m.srv.machineConnStatus("", primaryOnline, m.srv.restartNow())
	var sup *Super
	if m.srv != nil {
		sup = m.srv.currentSuper()
	}
	primaryIsRouter := sup == nil || sup.routerOn() == ""

	return HAStatusResponse{
		KBSnapshotOwner: m.kbSnapshotOwnerLocked(),
		Router:          m.routerStatusLocked(),
		Mode:            mode,
		Uploads:         m.uploadStatus,
		Sys:             sys,
		Role:            m.role,
		Primary: HAPrimaryStatus{
			Name:       pName,
			URL:        pURL,
			Host:       pHost,
			Online:     primaryOnline,
			ConnState:  primaryConn.State,
			ConnReason: primaryConn.Reason,
			ConnSince:  primaryConn.Since,
			IsRouter:   primaryIsRouter,
			LatencyMS:  m.primaryLatencyMS,
			Version:    version,
			Latest:     latestVersion(true),
		},
		WarmStandbys:       warms,
		SwitchTimings:      m.timings,
		Drill:              m.drillStatusLocked(),
		ActiveWarmID:       m.cfg.ActiveWarmID,
		GraceMin:           m.cfg.GraceMin,
		Lease:              lease,
		Failover:           m.failoverLocked(),
		BootWait:           m.bootWaitLocked(),
		Cold:               cold,
		Machines:           machines,
		CommandTemplate:    StandbyStartCommand(pURL, ""),
		OutagePromoteToken: outageTok,
		StandbyURL:         standbyURL,
		HasArbiter:         strings.TrimSpace(m.opts.LeaseURL) != "",
		Votes:              votes,
		PolicySyncPending:  policySyncPending,
		LagThresholdSec:    haLagThresholdSec,
		BootLoadError:      m.bootLoadErr,
		LoadWarnings:       append([]string(nil), m.loadWarnings...),
		ConfigLost:         m.configLost,
		StateReason:        m.configLostReason,
		LastOp:             func() *HALastOp { if m.lastOp == nil { return nil }; cp := *m.lastOp; return &cp }(),
		AutoWaitReason:     m.autoWaitReason,
		ColdRecovery: HAColdRecoveryGuide{
			PrimaryName: pName,
			PrimaryHost: pHost,
			StandbyName: standbyName,
			StandbyHost: standbyHost,
			ColdMachine: cold.MachineName,
			BackupDir:   cold.BackupDir,
			LastOKAt:    cold.LastOKAt,
			Overdue:     cold.Overdue,
		},
	}
}
