package duomu

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

func (s *Server) collectUpgradeMachines(now time.Time) []upgradeLiveMachine {
	if s == nil {
		return nil
	}
	routerMachine := ""
	if s.sup != nil {
		routerMachine = s.sup.routerOn()
	}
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
	// Include paired offline working machines known to auths so they appear
	// as skipped rather than disappearing from the fleet list.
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
		_, _ = db.Exec(`DELETE FROM kv WHERE k = ?`, upgradeProgressKVKey)
		return
	}
	b, err := json.Marshal(wave)
	if err != nil {
		return
	}
	_, _ = db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, upgradeProgressKVKey, string(b))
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
	s.upgrade.wave = loaded
	s.upgrade.reconciledDB = true

	// Reconcile state across a Hub process restart (syscall.Exec).
	byID := make(map[string]upgradeLiveMachine, len(live))
	for _, m := range live {
		byID[m.id] = m
	}
	target := strings.TrimSpace(loaded.TargetVersion)
	for i := range loaded.Items {
		it := &loaded.Items[i]
		m, ok := byID[it.ID]
		if it.Local {
			it.Version = version
			if it.Status == upgradeStatusRestarting || it.Status == upgradeStatusDownloading {
				if reachedTargetVersion(version, target) {
					it.Status = upgradeStatusDone
					it.Error = ""
					it.ErrorCode = ""
					it.Deadline = time.Time{}
					it.UpdatedAt = now
					changed = true
				} else {
					it.Status = upgradeStatusFailed
					it.ErrorCode = upgradeErrVersionUnchanged
					it.Error = "重启后仍为旧版本"
					it.Deadline = time.Time{}
					it.UpdatedAt = now
					changed = true
				}
			}
			continue
		}
		if ok && m.version != "" {
			it.Version = m.version
		}
		if it.Status == upgradeStatusDownloading {
			// The Hub process restarted while proxying this node's download.
			if ok && m.online && reachedTargetVersion(m.version, target) {
				it.Status = upgradeStatusDone
				it.Error = ""
				it.ErrorCode = ""
				it.Deadline = time.Time{}
			} else if ok && m.conn == connStateRestarting {
				it.Status = upgradeStatusRestarting
				it.Deadline = now.Add(nodeUpgradeGrace)
				timers = append(timers, upgradeTimerReq{key: it.ID, deadline: it.Deadline})
			} else {
				it.Status = upgradeStatusFailed
				it.ErrorCode = upgradeErrHubRestarted
				it.Error = "主站重启导致下载中断"
				it.Deadline = time.Time{}
			}
			it.UpdatedAt = now
			changed = true
		} else if it.Status == upgradeStatusRestarting {
			if ok && m.online && reachedTargetVersion(m.version, target) {
				it.Status = upgradeStatusDone
				it.Error = ""
				it.ErrorCode = ""
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
			} else if !it.Deadline.IsZero() && !now.Before(it.Deadline) {
				it.Status = upgradeStatusFailed
				it.ErrorCode = upgradeErrTimeout
				it.Error = "等待重启超时"
				it.Deadline = time.Time{}
				it.UpdatedAt = now
				changed = true
			} else if !it.Deadline.IsZero() {
				timers = append(timers, upgradeTimerReq{key: it.ID, deadline: it.Deadline})
			}
		}
	}
	if changed {
		loaded.UpdatedAt = now
	}
	return changed, timers
}

// upgradeMachineBootHint peeks at the already-loaded upgrade wave without
// re-entering machine collection so machineConnStatus can distinguish
// previously-skipped offline nodes from nodes reconnecting after Hub boot.
func (s *Server) upgradeMachineBootHint(machineID string, now time.Time) (status string, since, deadline time.Time) {
	if s == nil || machineID == "" {
		return "", time.Time{}, time.Time{}
	}
	s.upgrade.mu.Lock()
	defer s.upgrade.mu.Unlock()
	if s.upgrade.wave == nil || s.upgrade.wave.Dismissed {
		return "", time.Time{}, time.Time{}
	}
	it := findUpgradeItem(s.upgrade.wave.Items, machineID)
	if it == nil {
		return "", time.Time{}, time.Time{}
	}
	return it.Status, it.UpdatedAt, it.Deadline
}

func (s *Server) unseenNodeConnStatus(machineID string, now time.Time) MachineConnStatus {
	if s == nil || machineID == "" {
		return MachineConnStatus{State: connStateOffline}
	}
	if st, since, deadline := s.upgradeMachineBootHint(machineID, now); st != "" {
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

// stateMachines returns the unified machine list (local Hub + connected nodes +
// paired working nodes awaiting reconnect after Hub startup), enriched with
// backend conn_state so SSE state, /api/version, and /api/ha/status keep a
// stable fleet total while nodes trickle back in after a Hub restart.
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
	if s.auths != nil {
		var extra []Machine
		for _, d := range s.auths.list() {
			if d.Kind != "machine" || d.ID == "" || warmIDs[d.ID] || seen[d.ID] {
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
		key := "upgrade:" + tr.key
		wait := tr.deadline.Sub(now)
		s.connExpiry.schedule(key, wait, func() {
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

func (s *Server) copyWaveLocked() *persistedUpgradeState {
	if s.upgrade.wave == nil {
		return nil
	}
	cp := *s.upgrade.wave
	cp.Items = make([]MachineUpgradeItem, len(s.upgrade.wave.Items))
	copy(cp.Items, s.upgrade.wave.Items)
	return &cp
}
