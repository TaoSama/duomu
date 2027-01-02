package duomu

import (
	"database/sql"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"time"
)

func (s *Server) collectUpgradeMachines(now time.Time) []upgradeLiveMachine {
	curSup := s.currentSuper()
	if s == nil {
		return nil
	}
	routerMachine := ""
	if curSup != nil {
		routerMachine = curSup.routerOn()
	}
	warmIDs := map[string]bool{}
	var warmList []WarmStandby
	if s.ha != nil {
		s.ha.mu.RLock()
		for _, w := range s.ha.cfg.WarmStandbys {
			if w.ID != "" {
				warmIDs[w.ID] = true
				warmList = append(warmList, w)
			}
		}
		s.ha.mu.RUnlock()
	}

	var out []upgradeLiveMachine
	seen := map[string]bool{}
	if s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			if !m.Local && warmIDs[m.ID] {
				continue
			}
			id := m.ID
			ver := m.Version
			online := m.Online
			if m.Local {
				id = ""
				ver = version
				online = true
			}
			cs := s.machineConnStatus(id, online, now)
			if m.Local && cs.State == connStateOffline {
				online = false
			}
			out = append(out, upgradeLiveMachine{
				id:       id,
				name:     m.Name,
				local:    m.Local,
				online:   online,
				version:  ver,
				isRouter: id == routerMachine,
				epoch:    m.epoch,
				conn:     cs.State,
			})
			seen[id] = true
		}
	}
	if !seen[""] {
		cs := s.machineConnStatus("", true, now)
		out = append(out, upgradeLiveMachine{
			id:       "",
			name:     "hub",
			local:    true,
			online:   cs.State != connStateOffline,
			version:  version,
			isRouter: routerMachine == "",
			conn:     cs.State,
		})
		seen[""] = true
	}
	if s.auths != nil {
		for _, d := range s.auths.list() {
			if d.Kind != "machine" || warmIDs[d.ID] || seen[d.ID] {
				continue
			}
			cs := s.machineConnStatus(d.ID, false, now)
			out = append(out, upgradeLiveMachine{
				id:       d.ID,
				name:     d.Name,
				local:    false,
				online:   false,
				isRouter: d.ID == routerMachine,
				conn:     cs.State,
			})
			seen[d.ID] = true
		}
	}
	// Include configured warm standbys for status visibility (excluded from Total).
	for _, w := range warmList {
		if seen[w.ID] {
			continue
		}
		out = append(out, upgradeLiveMachine{
			id:      w.ID,
			name:    w.Name,
			standby: true,
			online:  w.Reachable,
			version: w.Version,
		})
		seen[w.ID] = true
	}
	return out
}

func loadPersistedUpgradeState(db *sql.DB) *persistedUpgradeState {
	if db == nil {
		return nil
	}
	var raw string
	err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, upgradeProgressKVKey).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var st persistedUpgradeState
	if json.Unmarshal([]byte(raw), &st) != nil || len(st.Items) == 0 {
		return nil
	}
	return &st
}

func savePersistedUpgradeState(db *sql.DB, wave *persistedUpgradeState) {
	if db == nil {
		return
	}
	if wave == nil || len(wave.Items) == 0 {
		if _, err := db.Exec(`DELETE FROM kv WHERE k = ?`, upgradeProgressKVKey); err != nil {
			log.Printf("clear upgrade progress: %v", err)
		}
		return
	}
	b, err := json.Marshal(wave)
	if err != nil {
		log.Printf("marshal upgrade progress: %v", err)
		return
	}
	if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, upgradeProgressKVKey, string(b)); err != nil {
		log.Printf("save upgrade progress: %v", err)
	}
}

func (s *Server) resetUpgradeTracker() {
	if s == nil {
		return
	}
	s.upgrade.mu.Lock()
	s.upgrade.loaded = false
	s.upgrade.wave = nil
	s.upgrade.mu.Unlock()
	s.upgradeRun.mu.Lock()
	s.upgradeRun.loaded = false
	s.upgradeRun.cur = upgradeRun{}
	s.upgradeRun.mu.Unlock()
}

func (s *Server) ensureUpgradeLoadedLocked(db *sql.DB, live []upgradeLiveMachine, now time.Time) (changed bool, timers []upgradeTimerReq) {
	if s.upgrade.loaded {
		return false, nil
	}
	s.upgrade.loaded = true
	if db == nil {
		return false, nil
	}
	loaded := loadPersistedUpgradeState(db)
	if loaded == nil {
		return false, nil
	}
	// P2-1: Discard stale persisted waves exceeding the hard max duration
	// (e.g. replicated to a standby days ago).
	if !loaded.StartedAt.IsZero() && !now.Before(loaded.StartedAt.Add(upgradeWaveMaxTTL)) {
		savePersistedUpgradeState(db, nil)
		return false, nil
	}

	// Boot-only reconciliation across Hub process restart (syscall.Exec):
	// settle local Hub status and any in-flight node downloads interrupted by reboot.
	byID := make(map[string]upgradeLiveMachine, len(live))
	for _, m := range live {
		byID[m.id] = m
	}
	waveTarget := strings.TrimSpace(loaded.TargetVersion)
	for i := range loaded.Items {
		it := &loaded.Items[i]
		m, ok := byID[it.ID]
		target := itemTargetVersion(it, waveTarget)
		if it.Local {
			it.Version = version
			if it.Status == upgradeStatusRestarting || it.Status == upgradeStatusDownloading {
				if reachedTargetVersion(version, target) {
					it.Status = upgradeStatusDone
					it.Error = ""
					it.ErrorCode = ""
				} else {
					it.Status = upgradeStatusFailed
					it.ErrorCode = upgradeErrVersionUnchanged
					it.Error = "重启后仍为旧版本"
				}
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
			}
			continue
		}
		if it.Status == upgradeStatusDownloading {
			if ok && m.online && reachedTargetVersion(m.version, target) {
				it.Status = upgradeStatusDone
				it.Error = ""
				it.ErrorCode = ""
				it.Deadline = time.Time{}
			} else if ok && m.conn == connStateRestarting {
				it.Status = upgradeStatusRestarting
				it.Deadline = now.Add(nodeUpgradeGrace)
			} else {
				it.Status = upgradeStatusFailed
				it.ErrorCode = upgradeErrHubRestarted
				it.Error = "主服重启导致下载中断"
				it.Deadline = time.Time{}
			}
			it.UpdatedAt = now
			changed = true
		}
	}

	if changed {
		loaded.UpdatedAt = now
	}
	// Delegate restarting/timeout/TTL reconciliation to the single shared pass.
	recChanged, clearWave, recTimers := reconcileWaveLocked(loaded, live, s.bootAt, now, cachedLatestVersion())
	if clearWave {
		savePersistedUpgradeState(db, nil)
		return true, nil
	}
	s.upgrade.wave = loaded
	if changed || recChanged {
		savePersistedUpgradeState(db, loaded)
		return true, recTimers
	}
	return false, recTimers
}

func (s *Server) upgradeMachineBootHint(machineID string) (status string, since, deadline time.Time) {
	if s == nil || machineID == "" {
		return "", time.Time{}, time.Time{}
	}
	s.upgrade.mu.Lock()
	defer s.upgrade.mu.Unlock()
	if s.upgrade.wave == nil {
		return "", time.Time{}, time.Time{}
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it == nil {
		return "", time.Time{}, time.Time{}
	}
	return it.Status, it.UpdatedAt, it.Deadline
}

func (s *Server) isMachineUpgradeRestarting(machineID string) bool {
	st, _, dl := s.upgradeMachineBootHint(machineID)
	return st == upgradeStatusRestarting && (dl.IsZero() || s.restartNow().Before(dl))
}

func (s *Server) unseenNodeConnStatus(machineID string, now time.Time) MachineConnStatus {
	if s == nil || machineID == "" {
		return MachineConnStatus{State: connStateOffline}
	}
	if st, since, deadline := s.upgradeMachineBootHint(machineID); st != "" {
		if st == upgradeStatusRestarting && !deadline.IsZero() && now.Before(deadline) {
			return MachineConnStatus{
				State:  connStateRestarting,
				Reason: "upgrade",
				Since:  since,
				Until:  deadline,
			}
		}
		if st == upgradeStatusSkipped {
			return MachineConnStatus{State: connStateOffline}
		}
	}
	if !s.bootAt.IsZero() {
		deadline := s.bootAt.Add(nodeReconnectGrace)
		if now.Before(deadline) {
			if s.bootGraceScheduled.CompareAndSwap(false, true) {
				s.scheduleConnStateExpiry("__hub_boot__", now, deadline)
			}
			return MachineConnStatus{
				State:  connStateReconnecting,
				Reason: "hub_restart",
				Since:  s.bootAt,
				Until:  deadline,
			}
		}
	}
	return MachineConnStatus{State: connStateOffline}
}

// stateMachines returns local Hub + attached remote machines, plus unattached
// paired working machines during the 15s Hub boot grace window (or while they
// are in restarting/reconnecting), keeping fleet totals stable across Hub
// restart without breaking deploy scripts on long-offline machines.
func (s *Server) stateMachines(now time.Time) []Machine {
	if s == nil || s.herdr == nil {
		return nil
	}
	raw := s.herdr.Machines()
	warmIDs := map[string]bool{}
	if s.ha != nil {
		s.ha.mu.RLock()
		for _, w := range s.ha.cfg.WarmStandbys {
			if w.ID != "" {
				warmIDs[w.ID] = true
			}
		}
		s.ha.mu.RUnlock()
	}
	machines := make([]Machine, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, m := range raw {
		if !m.Local && warmIDs[m.ID] {
			continue
		}
		machines = append(machines, m)
		if m.Local {
			seen[""] = true
		} else if m.ID != "" {
			seen[m.ID] = true
		}
	}
	inBootGrace := !s.bootAt.IsZero() && now.Before(s.bootAt.Add(nodeReconnectGrace))
	if s.auths != nil {
		var extra []Machine
		for _, d := range s.auths.list() {
			if d.Kind != "machine" || d.ID == "" || warmIDs[d.ID] || seen[d.ID] {
				continue
			}
			cs := s.machineConnStatus(d.ID, false, now)
			if !inBootGrace && cs.State != connStateRestarting && cs.State != connStateReconnecting {
				continue
			}
			extra = append(extra, Machine{
				ID:     d.ID,
				Name:   d.Name,
				OS:     d.OS,
				Online: false,
			})
			seen[d.ID] = true
		}
		sort.Slice(extra, func(i, j int) bool {
			if extra[i].Name != extra[j].Name {
				return extra[i].Name < extra[j].Name
			}
			return extra[i].ID < extra[j].ID
		})
		machines = append(machines, extra...)
	}
	s.enrichMachinesConnState(machines, now)
	return machines
}

func (s *Server) scheduleUpgradeTimers(now time.Time, timers []upgradeTimerReq) {
	if s == nil {
		return
	}
	for _, tr := range timers {
		if tr.deadline.IsZero() {
			continue
		}
		s.connExpiry.schedule("upgrade:"+tr.key, tr.deadline.Sub(now), func() {
			s.onUpgradeTimerExpired()
		})
	}
}

func (s *Server) cancelUpgradeTimer(machineID string) {
	if s == nil {
		return
	}
	s.connExpiry.cancel("upgrade:" + machineID)
}

func (s *Server) onUpgradeTimerExpired() {
	if s == nil || s.node {
		return
	}
	s.onMachineUpgradeReconcile("")
}

func (s *Server) notifyUpgradeChanged() {
	if s != nil && s.herdr != nil {
		s.herdr.listsChanged()
	}
}
