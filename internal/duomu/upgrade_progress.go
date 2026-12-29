package duomu

import (
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	upgradeStatusWaiting     = "waiting"
	upgradeStatusDownloading = "downloading"
	upgradeStatusRestarting  = "restarting"
	upgradeStatusDone        = "done"
	upgradeStatusFailed      = "failed"
	upgradeStatusSkipped     = "skipped"
	upgradeStatusUpToDate    = "up_to_date"
	upgradeStatusUnknown     = "unknown"

	upgradeErrTimeout          = "timeout"
	upgradeErrDownloadTimeout  = "download_timeout"
	upgradeErrVersionUnchanged = "version_unchanged"
	upgradeErrHubRestarted     = "hub_restarted"
	upgradeErrOffline          = "offline"

	upgradeWaveIdleTTL     = 15 * time.Minute
	upgradeDownloadTimeout = 6 * time.Minute
	upgradeProgressKVKey   = "fleet_upgrade_progress"
)

// MachineUpgradeItem represents a single machine's authoritative upgrade step
// in the active fleet upgrade wave, owned by the Hub and pushed via SSE state,
// /api/version, and /api/ha/status.
type MachineUpgradeItem struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Local        bool      `json:"local"`
	IsRouter     bool      `json:"is_router,omitempty"`
	Phase        int       `json:"phase"`
	FromVersion  string    `json:"from_version,omitempty"`
	Version      string    `json:"version,omitempty"`
	Status       string    `json:"status"`
	Error        string    `json:"error,omitempty"`
	ErrorCode    string    `json:"error_code,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
	Deadline     time.Time `json:"deadline,omitempty"`
	RestartEpoch uint64    `json:"-"`
}

// FleetUpgradeSnapshot is the Hub-computed upgrade progress consumed by all
// connected browsers (desktop, mobile, foldable) regardless of which entry
// point or script initiated POST /api/update.
type FleetUpgradeSnapshot struct {
	TargetVersion string               `json:"target_version,omitempty"`
	Active        bool                 `json:"active"`
	Running       bool                 `json:"running"`
	Done          int                  `json:"done"`
	Total         int                  `json:"total"`
	Failed        int                  `json:"failed"`
	Skipped       int                  `json:"skipped,omitempty"`
	Unknown       int                  `json:"unknown,omitempty"`
	ActivePhase   int                  `json:"active_phase,omitempty"`
	HubBlocked    bool                 `json:"hub_blocked,omitempty"`
	AllDone       bool                 `json:"all_done,omitempty"`
	StartedAt     time.Time            `json:"started_at,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
	Items         []MachineUpgradeItem `json:"items,omitempty"`
}

type persistedUpgradeState struct {
	TargetVersion string               `json:"target_version,omitempty"`
	StartedAt     time.Time            `json:"started_at,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
	Dismissed     bool                 `json:"dismissed,omitempty"`
	Items         []MachineUpgradeItem `json:"items,omitempty"`
}

type upgradeTracker struct {
	mu           sync.Mutex
	loaded       bool
	reconciledDB bool
	wave         *persistedUpgradeState
}

type upgradeLiveMachine struct {
	id       string
	name     string
	local    bool
	online   bool
	version  string
	isRouter bool
	epoch    uint64
	conn     string
}

type upgradeTimerReq struct {
	key      string
	deadline time.Time
}

func upgradePhaseOf(local, isRouter bool) int {
	if local {
		return 1
	}
	if isRouter {
		return 3
	}
	return 2
}

func reachedTargetVersion(have, target string) bool {
	have = strings.TrimSpace(have)
	target = strings.TrimSpace(target)
	if have == "" || target == "" {
		return false
	}
	if have == target {
		return true
	}
	if parseVersion(have) != nil && parseVersion(target) != nil && !outdated(have, target) {
		return true
	}
	return false
}

// initWaveLocked builds a fresh upgrade wave for targetTag.
// Denominator policy: every online machine outdated relative to targetTag (plus
// the explicitly requested machineID if online) joins as "waiting" (counted in
// Total); already-current/dev machines are "up_to_date", offline machines are
// "skipped", and online unknown-version machines are "unknown".
func initWaveLocked(live []upgradeLiveMachine, targetTag, reqMachineID string, now time.Time) *persistedUpgradeState {
	items := make([]MachineUpgradeItem, 0, len(live))
	for _, m := range live {
		status := upgradeStatusUpToDate
		if !m.online {
			status = upgradeStatusSkipped
		} else if m.id == reqMachineID {
			status = upgradeStatusWaiting
		} else if targetTag == "" || m.version == "" {
			status = upgradeStatusUnknown
		} else if outdated(m.version, targetTag) {
			status = upgradeStatusWaiting
		}
		items = append(items, MachineUpgradeItem{
			ID:          m.id,
			Name:        m.name,
			Local:       m.local,
			IsRouter:    m.isRouter,
			Phase:       upgradePhaseOf(m.local, m.isRouter),
			FromVersion: m.version,
			Version:     m.version,
			Status:      status,
			UpdatedAt:   now,
		})
	}
	sortUpgradeItems(items)
	return &persistedUpgradeState{
		TargetVersion: targetTag,
		StartedAt:     now,
		UpdatedAt:     now,
		Items:         items,
	}
}

func sortUpgradeItems(items []MachineUpgradeItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Phase != items[j].Phase {
			return items[i].Phase < items[j].Phase
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].ID < items[j].ID
	})
}

func findUpgradeItem(items []MachineUpgradeItem, machineID string) *MachineUpgradeItem {
	for i := range items {
		if items[i].ID == machineID {
			return &items[i]
		}
	}
	return nil
}

func reconcileWaveLocked(wave *persistedUpgradeState, live []upgradeLiveMachine, now time.Time) (changed bool, clearWave bool) {
	if wave == nil || len(wave.Items) == 0 {
		return false, false
	}
	byID := make(map[string]upgradeLiveMachine, len(live))
	for _, m := range live {
		byID[m.id] = m
	}
	target := strings.TrimSpace(wave.TargetVersion)
	hasRunning := false

	for i := range wave.Items {
		it := &wave.Items[i]
		m, ok := byID[it.ID]
		if ok {
			if m.name != "" {
				it.Name = m.name
			}
			it.IsRouter = m.isRouter
			it.Phase = upgradePhaseOf(it.Local, m.isRouter)
			if m.version != "" {
				it.Version = m.version
			}
		}

		// Live version confirmation always settles targeted or waiting items truthfully.
		if ok && m.online && reachedTargetVersion(m.version, target) {
			switch it.Status {
			case upgradeStatusWaiting, upgradeStatusDownloading, upgradeStatusRestarting, upgradeStatusFailed:
				it.Status = upgradeStatusDone
				it.Error = ""
				it.ErrorCode = ""
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
			case upgradeStatusSkipped, upgradeStatusUnknown:
				it.Status = upgradeStatusUpToDate
				it.UpdatedAt = now
				changed = true
			}
		}

		// Restarting node came back online on a newer tunnel epoch still running old version.
		if it.Status == upgradeStatusRestarting && !it.Local && ok && m.online &&
			it.RestartEpoch > 0 && m.epoch > it.RestartEpoch &&
			target != "" && m.version != "" && outdated(m.version, target) {
			it.Status = upgradeStatusFailed
			it.ErrorCode = upgradeErrVersionUnchanged
			it.Error = "重启后仍为旧版本"
			it.Deadline = time.Time{}
			it.UpdatedAt = now
			changed = true
		}

		// Deadline expiry for restarting items (45s Hub / 90s Node).
		if it.Status == upgradeStatusRestarting && !it.Deadline.IsZero() && !now.Before(it.Deadline) {
			it.Status = upgradeStatusFailed
			it.ErrorCode = upgradeErrTimeout
			it.Error = "等待重启超时"
			it.Deadline = time.Time{}
			it.UpdatedAt = now
			changed = true
		}

		// Safety bound for stuck downloading items.
		if it.Status == upgradeStatusDownloading && !it.UpdatedAt.IsZero() && now.Sub(it.UpdatedAt) >= upgradeDownloadTimeout {
			it.Status = upgradeStatusFailed
			it.ErrorCode = upgradeErrDownloadTimeout
			it.Error = "下载超时"
			it.Deadline = time.Time{}
			it.UpdatedAt = now
			changed = true
		}

		if it.Status == upgradeStatusDownloading || it.Status == upgradeStatusRestarting {
			hasRunning = true
		}
	}

	if changed {
		wave.UpdatedAt = now
	}
	if !hasRunning && (wave.Dismissed || (!wave.UpdatedAt.IsZero() && now.Sub(wave.UpdatedAt) >= upgradeWaveIdleTTL)) {
		return true, true
	}
	return changed, false
}

func buildUpgradeSnapshotLocked(wave *persistedUpgradeState) *FleetUpgradeSnapshot {
	if wave == nil || wave.Dismissed || len(wave.Items) == 0 {
		return nil
	}
	snap := &FleetUpgradeSnapshot{
		TargetVersion: wave.TargetVersion,
		StartedAt:     wave.StartedAt,
		UpdatedAt:     wave.UpdatedAt,
		Items:         make([]MachineUpgradeItem, len(wave.Items)),
	}
	copy(snap.Items, wave.Items)

	var downloading, restarting, waiting int
	for _, it := range snap.Items {
		switch it.Status {
		case upgradeStatusUpToDate:
			// Excluded from Total.
		case upgradeStatusSkipped:
			snap.Skipped++
		case upgradeStatusUnknown:
			snap.Unknown++
		case upgradeStatusDone:
			snap.Total++
			snap.Done++
		case upgradeStatusFailed:
			snap.Total++
			snap.Failed++
			if it.Phase == 1 {
				snap.HubBlocked = true
			}
		case upgradeStatusDownloading:
			snap.Total++
			downloading++
		case upgradeStatusRestarting:
			snap.Total++
			restarting++
		case upgradeStatusWaiting:
			snap.Total++
			waiting++
		}
	}
	if snap.Total == 0 {
		return nil
	}
	snap.Running = downloading > 0 || restarting > 0
	if snap.Running {
		for _, p := range []int{1, 2, 3} {
			for _, it := range snap.Items {
				if it.Phase == p && (it.Status == upgradeStatusDownloading || it.Status == upgradeStatusRestarting) {
					snap.ActivePhase = p
					break
				}
			}
			if snap.ActivePhase != 0 {
				break
			}
		}
	}
	snap.AllDone = !snap.Running && snap.Failed == 0 && snap.Done == snap.Total && waiting == 0
	snap.Active = snap.Running || snap.Failed > 0 || snap.AllDone || snap.Done > 0
	if !snap.Active {
		return nil
	}
	return snap
}
