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

	// Wave lifecycle bounds (single unified termination rule):
	// 1. upgradeWaveMaxTTL (30m): hard cap from StartedAt (immutable within a
	//    target; reset only when bumping to a newer target version).
	// 2. upgradeWaveGapTTL (3m): idle-gap auto-end when zero working machines are
	//    downloading/restarting (2-3x headroom over tonight's 1m gap / 1.5m wait).
	// 3. upgradeWaveIdleTTL (15m): settled (all-done / failed) display TTL.
	upgradeWaveMaxTTL      = 30 * time.Minute
	upgradeWaveGapTTL      = 3 * time.Minute
	upgradeWaveIdleTTL     = 15 * time.Minute
	upgradeDownloadTimeout = 6 * time.Minute
	upgradeProgressKVKey   = "fleet_upgrade_progress"
)

// MachineUpgradeItem represents a single machine's authoritative upgrade step
// in the active fleet upgrade wave, owned by the Hub and pushed via SSE state
// and /api/version.
type MachineUpgradeItem struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Local         bool      `json:"local"`
	Standby       bool      `json:"standby,omitempty"`
	IsRouter      bool      `json:"is_router,omitempty"`
	Phase         int       `json:"phase"`
	FromVersion   string    `json:"from_version,omitempty"`
	Version       string    `json:"version,omitempty"`
	TargetVersion string    `json:"target_version,omitempty"`
	Status        string    `json:"status"`
	Error         string    `json:"error,omitempty"`
	ErrorCode     string    `json:"error_code,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
	Deadline      time.Time `json:"deadline,omitempty"`
	RestartEpoch  uint64    `json:"-"`
}

// FleetUpgradeSnapshot is the Hub-computed upgrade progress consumed by all
// connected browsers (desktop, mobile, foldable) regardless of which entry
// point or script initiated POST /api/update.
type FleetUpgradeSnapshot struct {
	Run           string               `json:"run,omitempty"`
	TargetVersion string               `json:"target_version,omitempty"`
	Active        bool                 `json:"active"`
	Running       bool                 `json:"running"`
	BetweenSteps  bool                 `json:"between_steps,omitempty"`
	Done          int                  `json:"done"`
	Total         int                  `json:"total"`
	Failed        int                  `json:"failed"`
	Skipped       int                  `json:"skipped,omitempty"`
	Unknown       int                  `json:"unknown,omitempty"`
	HubBlocked    bool                 `json:"hub_blocked,omitempty"`
	AllDone       bool                 `json:"all_done,omitempty"`
	StartedAt     time.Time            `json:"started_at,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
	Items         []MachineUpgradeItem `json:"items,omitempty"`
}

type persistedUpgradeState struct {
	Run           string               `json:"run,omitempty"`
	TargetVersion string               `json:"target_version,omitempty"`
	StartedAt     time.Time            `json:"started_at,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
	CompletedAt   time.Time            `json:"completed_at,omitempty"`
	Items         []MachineUpgradeItem `json:"items,omitempty"`
}

type upgradeTracker struct {
	mu     sync.Mutex
	loaded bool
	wave   *persistedUpgradeState
}

type upgradeLiveMachine struct {
	id       string
	name     string
	local    bool
	standby  bool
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
// Denominator policy: every online working machine outdated relative to
// targetTag (plus reqMachineID if online) joins as "waiting" (counted in
// Total); warm standbys are tracked for visibility with Standby=true and
// never counted in Total; offline machines are "skipped"; already-current or
// dev machines are "up_to_date"; unknown-version machines are "unknown".
func initWaveLocked(live []upgradeLiveMachine, targetTag, reqMachineID, run string, now time.Time) *persistedUpgradeState {
	items := make([]MachineUpgradeItem, 0, len(live))
	for _, m := range live {
		status := upgradeStatusUpToDate
		if !m.online {
			status = upgradeStatusSkipped
		} else if !m.standby && m.id == reqMachineID {
			status = upgradeStatusWaiting
		} else if targetTag == "" || m.version == "" {
			status = upgradeStatusUnknown
		} else if outdated(m.version, targetTag) {
			status = upgradeStatusWaiting
		}
		itemTarget := targetTag
		if m.standby && status == upgradeStatusUpToDate {
			itemTarget = ""
		}
		items = append(items, MachineUpgradeItem{
			ID:            m.id,
			Name:          m.name,
			Local:         m.local,
			Standby:       m.standby,
			IsRouter:      m.isRouter,
			Phase:         upgradePhaseOf(m.local, m.isRouter),
			FromVersion:   m.version,
			Version:       m.version,
			TargetVersion: itemTarget,
			Status:        status,
			UpdatedAt:     now,
		})
	}
	sortUpgradeItems(items)
	return &persistedUpgradeState{
		Run:           strings.TrimSpace(run),
		TargetVersion: targetTag,
		StartedAt:     now,
		UpdatedAt:     now,
		Items:         items,
	}
}

func sortUpgradeItems(items []MachineUpgradeItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Standby != items[j].Standby {
			return !items[i].Standby
		}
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

func itemTargetVersion(it *MachineUpgradeItem, waveTarget string) string {
	if t := strings.TrimSpace(it.TargetVersion); t != "" {
		return t
	}
	return strings.TrimSpace(waveTarget)
}

func reconcileWaveLocked(wave *persistedUpgradeState, live []upgradeLiveMachine, bootAt, now time.Time, latestTag string) (changed bool, clearWave bool, timers []upgradeTimerReq) {
	if wave == nil || len(wave.Items) == 0 {
		return false, false, nil
	}
	if !wave.StartedAt.IsZero() {
		maxExp := wave.StartedAt.Add(upgradeWaveMaxTTL)
		if !now.Before(maxExp) {
			return true, true, nil
		}
		timers = append(timers, upgradeTimerReq{key: "__wave_max__", deadline: maxExp})
	}
	inHubBootHold := !bootAt.IsZero() && now.Before(bootAt.Add(nodeUpgradeGrace))
	byID := make(map[string]upgradeLiveMachine, len(live))
	for _, m := range live {
		byID[m.id] = m
	}
	waveTarget := strings.TrimSpace(wave.TargetVersion)
	latestTag = strings.TrimSpace(latestTag)
	waveCompleted := !wave.CompletedAt.IsZero()
	if waveCompleted {
		if waveTarget != "" && latestTag != "" && outdated(waveTarget, latestTag) {
			return true, true, nil
		}
		if waveTarget != "" {
			for _, m := range live {
				if !m.standby && m.online && m.version != "" && outdated(m.version, waveTarget) {
					return true, true, nil
				}
			}
		}
	}
	var workChanged, hasActive, hasWaiting, hasFailed bool
	var doneCount int

	for i := range wave.Items {
		it := &wave.Items[i]
		m, ok := byID[it.ID]
		if ok {
			if m.name != "" {
				it.Name = m.name
			}
			it.Standby = m.standby
			it.IsRouter = m.isRouter
			it.Phase = upgradePhaseOf(it.Local, m.isRouter)
			if m.version != "" {
				it.Version = m.version
			}
		}
		target := itemTargetVersion(it, waveTarget)

		// Previously offline (skipped) machine reconnecting on an outdated version:
		// - While the wave is still open, promote to waiting (R1 P2-4).
		// - Once the wave is completed (Rule 2), NEVER reopen into "upgrading":
		//   clear the finished wave so UI returns to normal "update available".
		if it.Status == upgradeStatusSkipped && ok && m.online && target != "" && m.version != "" && outdated(m.version, target) {
			if waveCompleted {
				if !it.Standby {
					return true, true, nil
				}
			} else {
				it.Status = upgradeStatusWaiting
				if it.FromVersion == "" {
					it.FromVersion = m.version
				}
				if it.TargetVersion == "" {
					it.TargetVersion = target
				}
				it.UpdatedAt = now
				changed = true
				if !it.Standby {
					workChanged = true
				}
			}
		}

		// Waiting working machine went truly offline before its turn: hold during
		// post-Hub-reboot reconnect window (90s) so slow-reconnecting nodes do not
		// trigger a false "1/1 done"; otherwise mark skipped immediately.
		if !waveCompleted && !it.Standby && it.Status == upgradeStatusWaiting &&
			(!ok || (!m.online && m.conn != connStateReconnecting && m.conn != connStateRestarting)) {
			if inHubBootHold {
				timers = append(timers, upgradeTimerReq{key: "__wave_boot__", deadline: bootAt.Add(nodeUpgradeGrace)})
			} else {
				it.Status = upgradeStatusSkipped
				it.UpdatedAt = now
				changed = true
				workChanged = true
			}
		}

		// Warm standby goes briefly unreachable during an open wave -> show restarting
		// ONCE (never refreshes wave.UpdatedAt; settles to skipped at 90s).
		if !waveCompleted && it.Standby && it.Status == upgradeStatusWaiting && ok && !m.online {
			it.Status = upgradeStatusRestarting
			it.Deadline = now.Add(nodeUpgradeGrace)
			it.UpdatedAt = now
			changed = true
		}

		// Live version confirmation settles targeted/waiting items truthfully.
		// Never mark a downloading item done while still reporting its old FromVersion.
		canConfirm := ok && m.online && target != "" && reachedTargetVersion(m.version, target) &&
			(it.Status != upgradeStatusDownloading || it.FromVersion == "" || m.version != it.FromVersion)
		if canConfirm {
			switch it.Status {
			case upgradeStatusWaiting, upgradeStatusDownloading, upgradeStatusRestarting, upgradeStatusFailed:
				// P2-1: If an in-flight machine finished an older target while the wave
				// already moved to a higher target, re-queue it to waiting without
				// counting it as done toward the newer target.
				if !it.Standby && waveTarget != "" && outdated(m.version, waveTarget) {
					it.Status = upgradeStatusWaiting
					it.FromVersion = m.version
					it.TargetVersion = waveTarget
				} else {
					it.Status = upgradeStatusDone
				}
				it.Error = ""
				it.ErrorCode = ""
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
				if !it.Standby {
					workChanged = true
				}
			case upgradeStatusSkipped, upgradeStatusUnknown:
				it.Status = upgradeStatusUpToDate
				it.UpdatedAt = now
				changed = true
			}
		}

		// Restarting node came back online on a newer tunnel epoch still running old version.
		if it.Status == upgradeStatusRestarting && !it.Local && !it.Standby && ok && m.online &&
			it.RestartEpoch > 0 && m.epoch > it.RestartEpoch &&
			target != "" && m.version != "" && outdated(m.version, target) {
			it.Status = upgradeStatusFailed
			it.ErrorCode = upgradeErrVersionUnchanged
			it.Error = "重启后仍为旧版本"
			it.Deadline = time.Time{}
			it.UpdatedAt = now
			changed = true
			workChanged = true
		}

		// Deadline expiry for restarting items (45s Hub / 90s Node/Standby).
		if it.Status == upgradeStatusRestarting && !it.Deadline.IsZero() {
			if !now.Before(it.Deadline) {
				if it.Standby {
					// Settle standby to skipped (offline) so it never loops waiting <-> restarting.
					it.Status = upgradeStatusSkipped
				} else {
					it.Status = upgradeStatusFailed
					it.ErrorCode = upgradeErrTimeout
					it.Error = "等待重启超时"
					workChanged = true
				}
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
			} else {
				timers = append(timers, upgradeTimerReq{key: it.ID, deadline: it.Deadline})
			}
		}

		// Safety bound for stuck downloading items.
		if it.Status == upgradeStatusDownloading && !it.UpdatedAt.IsZero() {
			dl := it.UpdatedAt.Add(upgradeDownloadTimeout)
			if !now.Before(dl) {
				it.Status = upgradeStatusFailed
				it.ErrorCode = upgradeErrDownloadTimeout
				it.Error = "下载超时"
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
				if !it.Standby {
					workChanged = true
				}
			} else {
				timers = append(timers, upgradeTimerReq{key: it.ID, deadline: dl})
			}
		}

		if !it.Standby {
			switch it.Status {
			case upgradeStatusDownloading, upgradeStatusRestarting:
				hasActive = true
			case upgradeStatusWaiting:
				hasWaiting = true
			case upgradeStatusFailed:
				hasFailed = true
			case upgradeStatusDone:
				doneCount++
			}
		}
	}

	if workChanged {
		wave.UpdatedAt = now
	}

	// Rule 2: All online working machines + primary Hub reached target -> seal wave
	// immediately and clear any idle "waiting" label on warm standbys (P2-2).
	if wave.CompletedAt.IsZero() && !hasActive && !hasWaiting && !hasFailed && doneCount > 0 {
		wave.CompletedAt = now
		wave.UpdatedAt = now
		changed = true
		for i := range wave.Items {
			it := &wave.Items[i]
			if !it.Standby || it.Status != upgradeStatusWaiting {
				continue
			}
			if m, ok := byID[it.ID]; ok && !m.online {
				it.Status = upgradeStatusSkipped
			} else {
				it.Status = upgradeStatusUpToDate
			}
			it.UpdatedAt = now
		}
	}

	// Rule 3: When no working machine is downloading or restarting, auto-clear
	// after 3m of no progress during an open gap (or 15m idle once settled).
	if !hasActive {
		gapOpen := wave.CompletedAt.IsZero() && hasWaiting && !hasFailed
		ttl := upgradeWaveIdleTTL
		if gapOpen {
			ttl = upgradeWaveGapTTL
		}
		if !wave.UpdatedAt.IsZero() {
			exp := wave.UpdatedAt.Add(ttl)
			if !now.Before(exp) {
				return true, true, nil
			}
			timers = append(timers, upgradeTimerReq{key: "__wave_gap__", deadline: exp})
		}
	}
	return changed, false, timers
}

func buildUpgradeSnapshotLocked(wave *persistedUpgradeState, now time.Time) *FleetUpgradeSnapshot {
	if wave == nil || len(wave.Items) == 0 {
		return nil
	}
	if !wave.StartedAt.IsZero() && !now.Before(wave.StartedAt.Add(upgradeWaveMaxTTL)) {
		return nil
	}
	snap := &FleetUpgradeSnapshot{
		Run:           wave.Run,
		TargetVersion: wave.TargetVersion,
		StartedAt:     wave.StartedAt,
		UpdatedAt:     wave.UpdatedAt,
		Items:         make([]MachineUpgradeItem, len(wave.Items)),
	}
	copy(snap.Items, wave.Items)

	var downloading, restarting, waiting int
	for _, it := range snap.Items {
		if it.Standby {
			continue // Warm standby is rendered in UI but excluded from fleet Total.
		}
		switch it.Status {
		case upgradeStatusUpToDate:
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
	gapOpen := wave.CompletedAt.IsZero() && waiting > 0 && snap.Failed == 0 && (wave.UpdatedAt.IsZero() || now.Sub(wave.UpdatedAt) < upgradeWaveGapTTL)
	if downloading == 0 && restarting == 0 && waiting > 0 && snap.Failed == 0 && !gapOpen {
		return nil
	}
	snap.Running = downloading > 0 || restarting > 0 || gapOpen
	snap.BetweenSteps = gapOpen && downloading == 0 && restarting == 0
	snap.AllDone = !snap.Running && snap.Failed == 0 && snap.Done == snap.Total && waiting == 0
	snap.Active = snap.Running || snap.Failed > 0 || snap.AllDone || snap.Done > 0
	if !snap.Active {
		return nil
	}
	return snap
}
