package duomu

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	haConfigKVKey          = "ha_config_v1"
	haDefaultGraceMin      = 10
	haLagThresholdSec      = 5
	haColdDailyOverdue     = 24 * time.Hour
	haColdWeeklyOverdue    = 7 * 24 * time.Hour
	haColdBackupDirName    = ".duomu-cold-backup"
	haStandbySubdir        = "ha-standby"
	haSanitizedTokenHolder = "<STANDBY_TOKEN>"
	nodePingPath           = "/api/node/ping"
	nodeHAColdSnapshotPath = "/api/node/ha/cold-snapshot"
)

// HAOptions holds CLI startup options for Hub high-availability roles.
type HAOptions struct {
	Standby      bool
	PrimaryURL   string
	AdvertiseURL string
}

// WarmStandby represents an independently addressed standby Hub VPS.
// Warm standbys are strictly isolated from paired working machines (duomu node).
type WarmStandby struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	Reachable   bool      `json:"reachable"`
	LatencyMS   int64     `json:"latency_ms"`
	SyncLagSec  int       `json:"sync_lag_sec"`
	LastSyncAt  time.Time `json:"last_sync_at,omitempty"`
	LastProbeAt time.Time `json:"last_probe_at,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
}

// ColdRecord persists the most recent successful cold snapshot for a working machine.
type ColdRecord struct {
	LastOKAt  time.Time `json:"last_ok_at,omitempty"`
	SizeBytes int64     `json:"size_bytes,omitempty"`
	Path      string    `json:"path,omitempty"`
	LastError string    `json:"last_error,omitempty"`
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

// HAFailoverState tracks an in-progress or completed failover transition.
type HAFailoverState struct {
	State            string    `json:"state"` // "idle" | "switching" | "standby" | "lagging"
	Action           string    `json:"action,omitempty"`
	FromName         string    `json:"from_name,omitempty"`
	ToName           string    `json:"to_name,omitempty"`
	TargetID         string    `json:"target_id,omitempty"`
	Step             int       `json:"step,omitempty"`
	ReconnectedNodes int       `json:"reconnected_nodes,omitempty"`
	TotalNodes       int       `json:"total_nodes,omitempty"`
	Error            string    `json:"error,omitempty"`
	StartedAt        time.Time `json:"started_at,omitempty"`
	UpdatedAt        time.Time `json:"updated_at,omitempty"`
}

// HAConfig is persisted in herd.db kv under ha_config_v1.
type HAConfig struct {
	WarmStandbys  []WarmStandby         `json:"warm_standbys"`
	ActiveWarmID  string                `json:"active_warm_id"`
	GraceMin      int                   `json:"grace_min"`
	ColdMachineID string                `json:"cold_machine_id"`
	ColdSchedule  string                `json:"cold_schedule"` // "daily" | "weekly"
	ColdHistory   map[string]ColdRecord `json:"cold_history,omitempty"`
	Lease         HALease               `json:"lease"`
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
	LatencyMS  int64     `json:"latency_ms"`
	SyncLagSec int       `json:"sync_lag_sec"`
	Epoch      uint64    `json:"epoch,omitempty"`
	LastSyncAt time.Time `json:"last_sync_at,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type HAMachineLatency struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	OS        string `json:"os,omitempty"`
	Online    bool   `json:"online"`
	LatencyMS int64  `json:"latency_ms"`
	FreeGB    int64  `json:"free_gb,omitempty"`
	Version   string `json:"version,omitempty"`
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
	Overdue     bool                  `json:"overdue"`
	BackupDir   string                `json:"backup_dir"`
	History     map[string]ColdRecord `json:"history,omitempty"`
}

type HAPrimaryStatus struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Host      string `json:"host"`
	Online    bool   `json:"online"`
	LatencyMS int64  `json:"latency_ms"`
	Version   string `json:"version"`
	Latest    string `json:"latest,omitempty"`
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
	Mode            string              `json:"mode"` // "single" | "ha"
	Sys             string              `json:"sys"`  // "single" | "healthy" | "lagging" | "switching" | "standby"
	Role            string              `json:"role"` // "primary" | "standby" | "fenced"
	Primary         HAPrimaryStatus     `json:"primary"`
	WarmStandbys    []WarmStandby       `json:"warm_standbys"`
	ActiveWarmID    string              `json:"active_warm_id"`
	GraceMin        int                 `json:"grace_min"`
	Lease           HALease             `json:"lease"`
	Failover        HAFailoverState     `json:"failover"`
	Cold            HAColdStatus        `json:"cold"`
	Machines        []HAMachineLatency  `json:"machines"`
	CommandTemplate string              `json:"command_template"`
	ColdRecovery    HAColdRecoveryGuide `json:"cold_recovery"`
}

type haManager struct {
	mu               sync.RWMutex
	srv              *Server
	db               *sql.DB
	dataDir          string
	opts             HAOptions
	cfg              HAConfig
	failover         HAFailoverState
	role             string // "primary" | "standby" | "fenced"
	standbySyncAt    time.Time
	standbySyncBytes int64
	standbySnapPath  string
	primaryLatencyMS int64
	nodeStats        map[string]nodeLatencyStat
	httpClient       *http.Client
	nowFn            func() time.Time
	stepDelay        time.Duration // optional delay for failover step pacing in tests (0 = immediate)
}

func newHAManager(srv *Server, db *sql.DB, dataDir string, opts HAOptions) *haManager {
	role := "primary"
	if opts.Standby {
		role = "standby"
	}
	m := &haManager{
		srv:        srv,
		db:         db,
		dataDir:    dataDir,
		opts:       opts,
		role:       role,
		failover:   HAFailoverState{State: "idle"},
		nodeStats:  map[string]nodeLatencyStat{},
		httpClient: &http.Client{Timeout: 8 * time.Second},
	}
	m.cfg = m.defaultConfig()
	m.loadConfig()
	return m
}

func (m *haManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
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
	return HAConfig{
		WarmStandbys: []WarmStandby{},
		GraceMin:     haDefaultGraceMin,
		ColdSchedule: "daily",
		ColdHistory:  map[string]ColdRecord{},
		Lease: HALease{
			Epoch:     1,
			Holder:    m.primaryName(),
			HolderID:  "primary",
			HolderURL: m.primaryURL(),
			UpdatedAt: m.now(),
		},
	}
}

func (m *haManager) loadConfig() {
	if m.db == nil {
		return
	}
	var raw string
	if err := m.db.QueryRow("SELECT v FROM kv WHERE k = ?", haConfigKVKey).Scan(&raw); err != nil || raw == "" {
		return
	}
	var cfg HAConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return
	}
	if cfg.WarmStandbys == nil {
		cfg.WarmStandbys = []WarmStandby{}
	}
	if !isValidGraceMin(cfg.GraceMin) {
		cfg.GraceMin = haDefaultGraceMin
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
	if m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary" && !m.opts.Standby {
		m.failover.State = "standby"
		m.role = "fenced"
	}
}

func (m *haManager) saveConfigLocked() error {
	if m.db == nil {
		return nil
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
	cleanPath := strings.TrimRight(u.Path, "/")
	u.Path = cleanPath
	return strings.TrimRight(u.String(), "/"), nil
}

func hostOfHAURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimSpace(raw)
	}
	return u.Host
}

// StandbyStartCommand builds the sanitized standby Hub startup command template.
// It never embeds the live master token.
func StandbyStartCommand(primaryURL, advertiseURL string) string {
	p := strings.TrimSpace(primaryURL)
	if p == "" {
		p = "https://hub.example.com"
	}
	a := strings.TrimSpace(advertiseURL)
	if a == "" {
		a = "https://standby.example.com"
	}
	return fmt.Sprintf("duomu --standby --primary %s --advertise %s --token %s", p, a, haSanitizedTokenHolder)
}

func newWarmStandbyID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ws-" + hex.EncodeToString(b[:])
}

func (m *haManager) isLeaseHeldByStandbyLocked() bool {
	return m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary"
}

func (m *haManager) isStandbyActiveRole() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.role == "standby" || m.role == "fenced"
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

func (m *haManager) findWarmLocked(id string) int {
	for i := range m.cfg.WarmStandbys {
		if m.cfg.WarmStandbys[i].ID == id {
			return i
		}
	}
	return -1
}

// isWarmStandbyIDLocked checks whether id belongs to a warm standby VPS.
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

	var out []HAMachineLatency
	for _, d := range m.srv.auths.list() {
		if d.Kind != "machine" || warmIDs[d.ID] {
			continue
		}
		item := HAMachineLatency{
			ID:   d.ID,
			Name: d.Name,
			OS:   d.OS,
		}
		if mc, ok := live[d.ID]; ok {
			item.Name = mc.Name
			if mc.OS != "" {
				item.OS = mc.OS
			}
			item.Online = mc.Online
			item.Version = mc.Version
		}
		if st, ok := stats[d.ID]; ok {
			if item.Online {
				item.LatencyMS = st.LatencyMS
			}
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

// resolveSafeSubpath validates that target stays within root after resolving symlinks.
// This handles environments where HOME is a symlink (e.g. /home/user -> /data00/home/user).
func resolveSafeSubpath(root, rel string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("empty root directory")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	cleanRel := filepath.Clean(rel)
	if cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid relative path")
	}
	target := filepath.Join(realRoot, cleanRel)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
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
	copy(warms, m.cfg.WarmStandbys)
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
			cold.Overdue = isColdRecordOverdue(rec, m.cfg.ColdSchedule, now)
		}
	}

	hasWarm := activeWarm != nil
	hasCold := cold.MachineID != ""
	mode := "single"
	if hasWarm || hasCold {
		mode = "ha"
	}
	sys := "single"
	if mode == "ha" {
		switch {
		case m.failover.State == "switching":
			sys = "switching"
		case m.isLeaseHeldByStandbyLocked():
			sys = "standby"
		case activeWarm != nil && (!activeWarm.Reachable || activeWarm.SyncLagSec > haLagThresholdSec):
			sys = "lagging"
		default:
			sys = "healthy"
		}
	}

	var standbyName, standbyHost string
	if activeWarm != nil {
		standbyName = activeWarm.Name
		standbyHost = hostOfHAURL(activeWarm.URL)
	}
	pLat := m.primaryLatencyMS
	if pLat <= 0 {
		pLat = 1
	}

	lease := m.cfg.Lease
	if lease.Epoch == 0 {
		lease.Epoch = 1
	}
	if lease.Holder == "" {
		lease.Holder = pName
		lease.HolderID = "primary"
	}

	return HAStatusResponse{
		Mode: mode,
		Sys:  sys,
		Role: m.role,
		Primary: HAPrimaryStatus{
			Name:      pName,
			URL:       pURL,
			Host:      pHost,
			Online:    m.role != "fenced",
			LatencyMS: pLat,
			Version:   version,
			Latest:    latestVersion(true),
		},
		WarmStandbys:    warms,
		ActiveWarmID:    m.cfg.ActiveWarmID,
		GraceMin:        m.cfg.GraceMin,
		Lease:           lease,
		Failover:        m.failover,
		Cold:            cold,
		Machines:        machines,
		CommandTemplate: StandbyStartCommand(pURL, ""),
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
