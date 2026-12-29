package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

func (s *Server) beginMachineUpgrade(machineID, targetTag string) {
	if s == nil || s.node {
		return
	}
	now := s.restartNow()
	targetTag = strings.TrimSpace(targetTag)
	if targetTag == "" {
		targetTag = latestVersion(false)
	}
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	_, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	if s.upgrade.wave != nil {
		if _, clear := reconcileWaveLocked(s.upgrade.wave, live, now); clear {
			s.upgrade.wave = nil
		}
	}

	needNewWave := s.upgrade.wave == nil || s.upgrade.wave.Dismissed
	if !needNewWave && targetTag != "" && s.upgrade.wave.TargetVersion != "" && s.upgrade.wave.TargetVersion != targetTag {
		needNewWave = true
	}
	if !needNewWave {
		if snap := buildUpgradeSnapshotLocked(s.upgrade.wave); snap == nil || snap.AllDone {
			needNewWave = true
		}
	}
	if needNewWave {
		s.upgrade.wave = initWaveLocked(live, targetTag, machineID, now)
	} else {
		if s.upgrade.wave.TargetVersion == "" && targetTag != "" {
			s.upgrade.wave.TargetVersion = targetTag
		}
		// Ensure any newly connected outdated machines are represented.
		for _, m := range live {
			if findUpgradeItem(s.upgrade.wave.Items, m.id) != nil {
				continue
			}
			st := upgradeStatusUpToDate
			if !m.online {
				st = upgradeStatusSkipped
			} else if m.id == machineID {
				st = upgradeStatusWaiting
			} else if s.upgrade.wave.TargetVersion != "" && outdated(m.version, s.upgrade.wave.TargetVersion) {
				st = upgradeStatusWaiting
			}
			s.upgrade.wave.Items = append(s.upgrade.wave.Items, MachineUpgradeItem{
				ID:          m.id,
				Name:        m.name,
				Local:       m.local,
				IsRouter:    m.isRouter,
				Phase:       upgradePhaseOf(m.local, m.isRouter),
				FromVersion: m.version,
				Version:     m.version,
				Status:      st,
				UpdatedAt:   now,
			})
		}
		sortUpgradeItems(s.upgrade.wave.Items)
	}

	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil {
		it.Status = upgradeStatusDownloading
		it.Error = ""
		it.ErrorCode = ""
		it.Deadline = time.Time{}
		it.RestartEpoch = 0
		it.UpdatedAt = now
	}
	s.upgrade.wave.Dismissed = false
	s.upgrade.wave.UpdatedAt = now
	toSave := s.copyWaveLocked()
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.scheduleUpgradeTimers(now, loadTimers)
	savePersistedUpgradeState(db, toSave)
	s.notifyUpgradeChanged()
}

func (s *Server) markMachineUpgradeRestarting(machineID, targetTag string) {
	if s == nil || s.node {
		return
	}
	now := s.restartNow()
	targetTag = strings.TrimSpace(targetTag)
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	var curEpoch uint64
	for _, m := range live {
		if m.id == machineID {
			curEpoch = m.epoch
			break
		}
	}
	grace := nodeUpgradeGrace
	if machineID == "" {
		grace = hubRestartClientGrace
	}
	deadline := now.Add(grace)

	s.upgrade.mu.Lock()
	_, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	if s.upgrade.wave == nil {
		if targetTag == "" {
			s.upgrade.mu.Unlock()
			s.scheduleUpgradeTimers(now, loadTimers)
			return
		}
		s.upgrade.wave = initWaveLocked(live, targetTag, machineID, now)
	}
	if s.upgrade.wave.TargetVersion == "" && targetTag != "" {
		s.upgrade.wave.TargetVersion = targetTag
		// Backfill any previously unknown online machines that are outdated for targetTag.
		byID := make(map[string]upgradeLiveMachine, len(live))
		for _, m := range live {
			byID[m.id] = m
		}
		for i := range s.upgrade.wave.Items {
			it := &s.upgrade.wave.Items[i]
			if it.ID != machineID && it.Status == upgradeStatusUnknown {
				if m, ok := byID[it.ID]; ok && m.online && outdated(m.version, targetTag) {
					it.Status = upgradeStatusWaiting
				}
			}
		}
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil {
		// Don't regress a machine that already reconnected on target version.
		if it.Status == upgradeStatusDone {
			s.upgrade.mu.Unlock()
			s.scheduleUpgradeTimers(now, loadTimers)
			return
		}
		// Deduplicate repeated restarting signals within the same episode.
		if it.Status == upgradeStatusRestarting && !it.Deadline.IsZero() && now.Before(it.Deadline) {
			s.upgrade.mu.Unlock()
			s.scheduleUpgradeTimers(now, loadTimers)
			return
		}
		it.Status = upgradeStatusRestarting
		it.Error = ""
		it.ErrorCode = ""
		it.Deadline = deadline
		it.RestartEpoch = curEpoch
		it.UpdatedAt = now
		s.upgrade.wave.UpdatedAt = now
	}
	toSave := s.copyWaveLocked()
	s.upgrade.mu.Unlock()

	timers := append(loadTimers, upgradeTimerReq{key: machineID, deadline: deadline})
	s.scheduleUpgradeTimers(now, timers)
	savePersistedUpgradeState(db, toSave)
	s.notifyUpgradeChanged()
}

func (s *Server) markMachineUpgradeAlreadyLatest(machineID, curVer string) {
	if s == nil || s.node {
		return
	}
	now := s.restartNow()
	curVer = strings.TrimSpace(curVer)
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	_, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	if s.upgrade.wave == nil {
		s.upgrade.mu.Unlock()
		s.scheduleUpgradeTimers(now, loadTimers)
		return
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil {
		if curVer != "" {
			it.Version = curVer
		}
		target := strings.TrimSpace(s.upgrade.wave.TargetVersion)
		if reachedTargetVersion(it.Version, target) {
			it.Status = upgradeStatusDone
		} else {
			it.Status = upgradeStatusUpToDate
		}
		it.Error = ""
		it.ErrorCode = ""
		it.Deadline = time.Time{}
		it.UpdatedAt = now
		s.upgrade.wave.UpdatedAt = now
	}
	toSave := s.copyWaveLocked()
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.scheduleUpgradeTimers(now, loadTimers)
	savePersistedUpgradeState(db, toSave)
	s.notifyUpgradeChanged()
}

func (s *Server) failMachineUpgrade(machineID, errCode, errMsg string) {
	if s == nil || s.node {
		return
	}
	now := s.restartNow()
	errMsg = strings.TrimSpace(errMsg)
	if errMsg == "" {
		errMsg = "更新失败"
	}
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	_, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	if s.upgrade.wave == nil {
		s.upgrade.mu.Unlock()
		s.scheduleUpgradeTimers(now, loadTimers)
		return
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil && it.Status != upgradeStatusDone {
		it.Status = upgradeStatusFailed
		it.ErrorCode = errCode
		it.Error = errMsg
		it.Deadline = time.Time{}
		it.UpdatedAt = now
		s.upgrade.wave.UpdatedAt = now
	}
	toSave := s.copyWaveLocked()
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.scheduleUpgradeTimers(now, loadTimers)
	savePersistedUpgradeState(db, toSave)
	s.notifyUpgradeChanged()
}

func (s *Server) onMachineUpgradeReconcile(machineID string) {
	if s == nil || s.node {
		return
	}
	now := s.restartNow()
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	loadedChanged, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	if s.upgrade.wave == nil {
		s.upgrade.mu.Unlock()
		s.scheduleUpgradeTimers(now, loadTimers)
		return
	}
	changed, clear := reconcileWaveLocked(s.upgrade.wave, live, now)
	if clear {
		s.upgrade.wave = nil
	}
	var cancelDone bool
	if machineID != "" && s.upgrade.wave != nil {
		if it := findUpgradeItem(s.upgrade.wave.Items, machineID); it != nil &&
			(it.Status == upgradeStatusDone || it.Status == upgradeStatusFailed) {
			cancelDone = true
		}
	}
	var toSave *persistedUpgradeState
	if loadedChanged || changed {
		toSave = s.copyWaveLocked()
	}
	s.upgrade.mu.Unlock()

	if cancelDone {
		s.cancelUpgradeTimer(machineID)
	}
	s.scheduleUpgradeTimers(now, loadTimers)
	if loadedChanged || changed {
		savePersistedUpgradeState(db, toSave)
		s.notifyUpgradeChanged()
	}
}

// upgradeSnapshot returns the live, reconciled Hub upgrade snapshot (or nil
// when no upgrade wave is active).
func (s *Server) upgradeSnapshot() *FleetUpgradeSnapshot {
	if s == nil || s.node {
		return nil
	}
	now := s.restartNow()
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	loadedChanged, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	var changed, clear bool
	if s.upgrade.wave != nil {
		changed, clear = reconcileWaveLocked(s.upgrade.wave, live, now)
		if clear {
			s.upgrade.wave = nil
		}
	}
	snap := buildUpgradeSnapshotLocked(s.upgrade.wave)
	var toSave *persistedUpgradeState
	if loadedChanged || changed {
		toSave = s.copyWaveLocked()
	}
	s.upgrade.mu.Unlock()

	s.scheduleUpgradeTimers(now, loadTimers)
	if loadedChanged || changed {
		savePersistedUpgradeState(db, toSave)
	}
	return snap
}

func (s *Server) dismissUpgradeProgress(w http.ResponseWriter, r *http.Request) {
	if s.ha != nil && !s.ha.AcceptsBusinessWrites() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "hub is standby or fenced; connect to the active primary",
			"code":  "ha_fenced",
		})
		return
	}
	now := s.restartNow()
	db := s.supDB()

	s.upgrade.mu.Lock()
	if s.upgrade.wave != nil {
		snap := buildUpgradeSnapshotLocked(s.upgrade.wave)
		if snap != nil && snap.Running {
			s.upgrade.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]any{"error": "升级仍在进行中"})
			return
		}
		s.upgrade.wave.Dismissed = true
		s.upgrade.wave.UpdatedAt = now
		s.upgrade.wave = nil
	}
	s.upgrade.mu.Unlock()

	savePersistedUpgradeState(db, nil)
	s.notifyUpgradeChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func extractJSONError(b []byte, fallback string) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && strings.TrimSpace(e.Error) != "" {
		return strings.TrimSpace(e.Error)
	}
	return fallback
}

func isNodeConnRestarting(s *Server, machineID string, now time.Time) bool {
	if s == nil || machineID == "" {
		return false
	}
	return s.machineConnStatus(machineID, false, now).State == connStateRestarting
}
