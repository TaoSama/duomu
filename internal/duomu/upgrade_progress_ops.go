package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

func (s *Server) isStandbyHubRole() bool {
	return s != nil && s.ha != nil && s.ha.Role() == "standby"
}

func (s *Server) beginMachineUpgrade(machineID, targetTag string) {
	s.beginMachineUpgradeForRun(machineID, targetTag, "")
}

func (s *Server) beginMachineUpgradeForRun(machineID, targetTag, run string) {
	if s == nil || s.node || s.isStandbyHubRole() {
		return
	}
	run = strings.TrimSpace(run)
	now := s.restartNow()
	live := s.collectUpgradeMachines(now)
	var curVer string
	for _, m := range live {
		if m.id == machineID {
			curVer = strings.TrimSpace(m.version)
			break
		}
	}
	// P1-5: Only adopt a tag (or cached latest) when it is strictly newer than
	// this machine's installed version; otherwise keep target unknown until the
	// node reports the real target version on 200 OK.
	targetTag = strings.TrimSpace(targetTag)
	if targetTag == "" {
		targetTag = strings.TrimSpace(latestVersion(false))
	}
	if targetTag != "" && curVer != "" && !outdated(curVer, targetTag) {
		targetTag = ""
	}
	db := s.supDB()

	s.upgrade.mu.Lock()
	_, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	var recTimers []upgradeTimerReq
	if s.upgrade.wave != nil {
		var clear bool
		_, clear, recTimers = reconcileWaveLocked(s.upgrade.wave, live, s.bootAt, now, cachedLatestVersion())
		if clear {
			s.upgrade.wave = nil
		}
	}

	needNewWave := s.upgrade.wave == nil
	var prevSnap *FleetUpgradeSnapshot
	if !needNewWave {
		prevSnap = buildUpgradeSnapshotLocked(s.upgrade.wave, now)
		if prevSnap == nil || prevSnap.AllDone {
			needNewWave = true
		}
	}
	if needNewWave {
		s.upgrade.wave = initWaveLocked(live, targetTag, machineID, run, now)
	} else {
		if run != "" && prevSnap != nil && !prevSnap.Running && prevSnap.Failed > 0 {
			s.upgrade.wave.Run = run
		}
		// P2-1 / P2-2: If targetTag bumps higher mid-wave, reset done/up_to_date
		// online working machines below the new target back to waiting so Done
		// never regresses; keep in-flight downloading/restarting items' own target.
		if targetTag != "" && s.upgrade.wave.TargetVersion != targetTag {
			prevTarget := s.upgrade.wave.TargetVersion
			bumpingUp := prevTarget != "" && outdated(prevTarget, targetTag)
			byID := make(map[string]upgradeLiveMachine, len(live))
			for _, m := range live {
				byID[m.id] = m
			}
			s.upgrade.wave.TargetVersion = targetTag
			if bumpingUp {
				s.upgrade.wave.StartedAt = now
				if run != "" {
					s.upgrade.wave.Run = run
				}
			}
			for i := range s.upgrade.wave.Items {
				it := &s.upgrade.wave.Items[i]
				m, ok := byID[it.ID]
				if !it.Standby && (bumpingUp || prevTarget == "") {
					ver := it.Version
					if ok && m.version != "" {
						ver = m.version
					}
					if ok && m.online && ver != "" && outdated(ver, targetTag) {
						switch it.Status {
						case upgradeStatusDone, upgradeStatusUpToDate, upgradeStatusUnknown:
							it.Status = upgradeStatusWaiting
							it.FromVersion = ver
							it.Version = ver
							it.TargetVersion = targetTag
							it.Error = ""
							it.ErrorCode = ""
							it.Deadline = time.Time{}
							it.UpdatedAt = now
							continue
						case upgradeStatusWaiting:
							it.TargetVersion = targetTag
							continue
						}
					}
				}
				if (it.Status == upgradeStatusDownloading || it.Status == upgradeStatusRestarting || it.Status == upgradeStatusDone) &&
					it.TargetVersion == "" && prevTarget != "" {
					it.TargetVersion = prevTarget
				}
			}
		}
		for _, m := range live {
			if findUpgradeItem(s.upgrade.wave.Items, m.id) != nil {
				continue
			}
			st := upgradeStatusUpToDate
			if !m.online {
				st = upgradeStatusSkipped
			} else if !m.standby && m.id == machineID {
				st = upgradeStatusWaiting
			} else if s.upgrade.wave.TargetVersion != "" && m.version != "" && outdated(m.version, s.upgrade.wave.TargetVersion) {
				st = upgradeStatusWaiting
			}
			s.upgrade.wave.Items = append(s.upgrade.wave.Items, MachineUpgradeItem{
				ID:            m.id,
				Name:          m.name,
				Local:         m.local,
				Standby:       m.standby,
				IsRouter:      m.isRouter,
				Phase:         upgradePhaseOf(m.local, m.isRouter),
				FromVersion:   m.version,
				Version:       m.version,
				TargetVersion: s.upgrade.wave.TargetVersion,
				Status:        st,
				UpdatedAt:     now,
			})
		}
		sortUpgradeItems(s.upgrade.wave.Items)
	}

	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil {
		it.Status = upgradeStatusDownloading
		it.TargetVersion = targetTag
		it.Error = ""
		it.ErrorCode = ""
		it.Deadline = time.Time{}
		it.RestartEpoch = 0
		it.UpdatedAt = now
	}
	s.upgrade.wave.UpdatedAt = now
	maxDeadline := s.upgrade.wave.StartedAt.Add(upgradeWaveMaxTTL)
	savePersistedUpgradeState(db, s.upgrade.wave)
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.cancelUpgradeTimer("__wave_gap__")
	timers := append(loadTimers, recTimers...)
	if !maxDeadline.IsZero() {
		timers = append(timers, upgradeTimerReq{key: "__wave_max__", deadline: maxDeadline})
	}
	s.scheduleUpgradeTimers(now, timers)
	s.notifyUpgradeChanged()
}

func (s *Server) markMachineUpgradeRestarting(machineID, targetTag string) {
	if s == nil || s.node || s.isStandbyHubRole() {
		return
	}
	now := s.restartNow()
	targetTag = strings.TrimSpace(targetTag)
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	var curEpoch uint64
	var curVer string
	for _, m := range live {
		if m.id == machineID {
			curEpoch = m.epoch
			curVer = strings.TrimSpace(m.version)
			break
		}
	}
	if targetTag != "" && curVer != "" && !outdated(curVer, targetTag) {
		targetTag = ""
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
		s.upgrade.wave = initWaveLocked(live, targetTag, machineID, "", now)
	}
	if s.upgrade.wave.TargetVersion == "" && targetTag != "" {
		s.upgrade.wave.TargetVersion = targetTag
		byID := make(map[string]upgradeLiveMachine, len(live))
		for _, m := range live {
			byID[m.id] = m
		}
		for i := range s.upgrade.wave.Items {
			it := &s.upgrade.wave.Items[i]
			if it.ID != machineID && it.Status == upgradeStatusUnknown {
				if m, ok := byID[it.ID]; ok && m.online && m.version != "" && outdated(m.version, targetTag) {
					it.Status = upgradeStatusWaiting
					it.TargetVersion = targetTag
				}
			}
		}
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it != nil {
		if it.Status == upgradeStatusDone {
			s.upgrade.mu.Unlock()
			s.scheduleUpgradeTimers(now, loadTimers)
			return
		}
		if it.Status == upgradeStatusRestarting && !it.Deadline.IsZero() && now.Before(it.Deadline) {
			if targetTag != "" && it.TargetVersion == "" {
				it.TargetVersion = targetTag
				savePersistedUpgradeState(db, s.upgrade.wave)
			}
			s.upgrade.mu.Unlock()
			s.scheduleUpgradeTimers(now, loadTimers)
			return
		}
		it.Status = upgradeStatusRestarting
		if targetTag != "" {
			it.TargetVersion = targetTag
		}
		it.Error = ""
		it.ErrorCode = ""
		it.Deadline = deadline
		it.RestartEpoch = curEpoch
		it.UpdatedAt = now
		s.upgrade.wave.UpdatedAt = now
	}
	savePersistedUpgradeState(db, s.upgrade.wave)
	s.upgrade.mu.Unlock()

	timers := append(loadTimers, upgradeTimerReq{key: machineID, deadline: deadline})
	s.scheduleUpgradeTimers(now, timers)
	s.notifyUpgradeChanged()
}

func (s *Server) markMachineUpgradeAlreadyLatest(machineID, curVer string) {
	if s == nil || s.node || s.isStandbyHubRole() {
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
		target := itemTargetVersion(it, s.upgrade.wave.TargetVersion)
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
	savePersistedUpgradeState(db, s.upgrade.wave)
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.scheduleUpgradeTimers(now, loadTimers)
	s.notifyUpgradeChanged()
}

func (s *Server) failMachineUpgrade(machineID, errCode, errMsg string) {
	if s == nil || s.node || s.isStandbyHubRole() {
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
	savePersistedUpgradeState(db, s.upgrade.wave)
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer(machineID)
	s.scheduleUpgradeTimers(now, loadTimers)
	s.notifyUpgradeChanged()
}

func (s *Server) onMachineUpgradeReconcile(machineID string) {
	if s == nil || s.node || s.isStandbyHubRole() {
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
	changed, clear, recTimers := reconcileWaveLocked(s.upgrade.wave, live, s.bootAt, now, cachedLatestVersion())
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
	if loadedChanged || changed {
		savePersistedUpgradeState(db, s.upgrade.wave)
	}
	s.upgrade.mu.Unlock()

	if clear {
		s.cancelUpgradeTimer("__wave_gap__")
		s.cancelUpgradeTimer("__wave_max__")
		s.cancelUpgradeTimer("__wave_boot__")
	}
	if cancelDone {
		s.cancelUpgradeTimer(machineID)
	}
	s.scheduleUpgradeTimers(now, append(loadTimers, recTimers...))
	if loadedChanged || changed {
		s.notifyUpgradeChanged()
	}
}

// upgradeSnapshot returns the live, reconciled Hub upgrade snapshot (or nil
// when no upgrade wave is active).
func (s *Server) upgradeSnapshot() *FleetUpgradeSnapshot {
	if s == nil || s.node || s.isStandbyHubRole() {
		return nil
	}
	now := s.restartNow()
	live := s.collectUpgradeMachines(now)
	db := s.supDB()

	s.upgrade.mu.Lock()
	loadedChanged, loadTimers := s.ensureUpgradeLoadedLocked(db, live, now)
	var changed, clear bool
	var recTimers []upgradeTimerReq
	if s.upgrade.wave != nil {
		changed, clear, recTimers = reconcileWaveLocked(s.upgrade.wave, live, s.bootAt, now, cachedLatestVersion())
		if clear {
			s.upgrade.wave = nil
		}
	}
	snap := buildUpgradeSnapshotLocked(s.upgrade.wave, now)
	if loadedChanged || changed {
		savePersistedUpgradeState(db, s.upgrade.wave)
	}
	s.upgrade.mu.Unlock()

	if clear {
		s.cancelUpgradeTimer("__wave_gap__")
		s.cancelUpgradeTimer("__wave_max__")
		s.cancelUpgradeTimer("__wave_boot__")
	}
	s.scheduleUpgradeTimers(now, append(loadTimers, recTimers...))
	return snap
}

func (s *Server) dismissUpgradeProgress(w http.ResponseWriter, r *http.Request) {
	now := s.restartNow()
	db := s.supDB()

	s.upgrade.mu.Lock()
	if s.upgrade.wave != nil {
		snap := buildUpgradeSnapshotLocked(s.upgrade.wave, now)
		if snap != nil && snap.Running && !snap.BetweenSteps {
			s.upgrade.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]any{"error": "升级仍在进行中"})
			return
		}
		s.upgrade.wave = nil
		savePersistedUpgradeState(db, nil)
	}
	s.upgrade.mu.Unlock()

	s.cancelUpgradeTimer("__wave_gap__")
	s.cancelUpgradeTimer("__wave_max__")
	s.cancelUpgradeTimer("__wave_boot__")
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
