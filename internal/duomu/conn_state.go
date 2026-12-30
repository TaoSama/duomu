package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	connStateOnline       = "online"
	connStateRestarting   = "restarting"
	connStateReconnecting = "reconnecting"
	connStateOffline      = "offline"

	// Brief unexpected disconnect grace before a dropped node transitions to
	// offline. Distinct from nodeUpgradeGrace (90s) and hubRestartClientGrace (45s).
	nodeReconnectGrace    = 15 * time.Second
	nodeRestartNotifyPath = "/api/node/restarting"
)

// MachineConnStatus is the single backend-computed connection state consumed
// by SSE state.machines[], /api/devices, /api/version, and /api/ha/status.
type MachineConnStatus struct {
	State  string
	Reason string
	Since  time.Time
	Until  time.Time
}

type connExpiryManager struct {
	mu        sync.Mutex
	stopped   bool
	timers    map[string]*time.Timer
	afterFunc func(time.Duration, func()) *time.Timer
}

func (m *connExpiryManager) schedule(key string, wait time.Duration, fn func()) {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	if m.timers == nil {
		m.timers = make(map[string]*time.Timer)
	}
	if prev := m.timers[key]; prev != nil {
		prev.Stop()
	}
	if wait <= 0 {
		delete(m.timers, key)
		m.mu.Unlock()
		fn()
		return
	}
	after := m.afterFunc
	if after == nil {
		after = time.AfterFunc
	}
	var t *time.Timer
	t = after(wait, func() {
		m.mu.Lock()
		if m.timers[key] == t {
			delete(m.timers, key)
		}
		stopped := m.stopped
		m.mu.Unlock()
		if !stopped {
			fn()
		}
	})
	m.timers[key] = t
	m.mu.Unlock()
}

func (m *connExpiryManager) cancel(key string) {
	m.mu.Lock()
	if prev := m.timers[key]; prev != nil {
		prev.Stop()
		delete(m.timers, key)
	}
	m.mu.Unlock()
}

func (m *connExpiryManager) stopAll() {
	m.mu.Lock()
	m.stopped = true
	for k, t := range m.timers {
		if t != nil {
			t.Stop()
		}
		delete(m.timers, k)
	}
	m.mu.Unlock()
}

func (s *Server) scheduleConnStateExpiry(machineID string, now, deadline time.Time) {
	if s == nil || deadline.IsZero() {
		return
	}
	if now.IsZero() {
		now = s.restartNow()
	}
	wait := deadline.Sub(now)
	s.connExpiry.schedule(machineID, wait, func() {
		s.onConnStateExpired(machineID)
	})
}

func (s *Server) onConnStateExpired(machineID string) {
	if s == nil {
		return
	}
	now := s.restartNow()
	if sup := s.currentSuper(); sup != nil && machineID != "" {
		sup.maybeSurfaceOfflineAlerts(now)
	}
	if s.herdr != nil {
		s.herdr.listsChanged()
	}
}

func isPlannedRestartReason(reason string) bool {
	return reason == "upgrade" || reason == "restart"
}

// machineConnStatus computes the unified connection state for either the
// primary Hub (machineID == "") or a paired remote node (machineID != "").
func (s *Server) machineConnStatus(machineID string, online bool, now time.Time) MachineConnStatus {
	if machineID == "" {
		if s != nil {
			s.restart.mu.Lock()
			closed, reason, startedAt := s.restart.closed, s.restart.reason, s.restart.startedAt
			s.restart.mu.Unlock()
			if closed {
				if isPlannedRestartReason(reason) && !startedAt.IsZero() {
					deadline := startedAt.Add(hubRestartClientGrace)
					if now.Before(deadline) {
						return MachineConnStatus{
							State:  connStateRestarting,
							Reason: reason,
							Since:  startedAt,
							Until:  deadline,
						}
					}
				}
				return MachineConnStatus{State: connStateOffline, Since: startedAt}
			}
		}
		if online {
			return MachineConnStatus{State: connStateOnline}
		}
		return MachineConnStatus{State: connStateOffline}
	}

	var sup *Super
	if s != nil {
		sup = s.currentSuper()
	}
	if sup == nil {
		if online {
			return MachineConnStatus{State: connStateOnline}
		}
		return MachineConnStatus{State: connStateOffline}
	}

	sup.nodes.mu.Lock()
	st := sup.nodes.machines[machineID]
	if st == nil {
		sup.nodes.mu.Unlock()
		if online {
			return MachineConnStatus{State: connStateOnline}
		}
		return s.unseenNodeConnStatus(machineID, now)
	}
	epoch := st.epoch
	offline := st.offline
	offlineAt := st.offlineAt
	plannedRestart := st.plannedRestart
	upgradingUntil := st.upgradingUntil
	plannedReason := st.plannedReason
	plannedAt := st.plannedAt
	plannedEpoch := st.plannedEpoch
	sup.nodes.mu.Unlock()

	if online {
		// Explicit planned restart armed on the current connection epoch right
		// before the node execs/drops the tunnel: show restarting immediately.
		if !upgradingUntil.IsZero() && now.Before(upgradingUntil) && plannedEpoch == epoch {
			reason := plannedReason
			if reason == "" {
				reason = "upgrade"
			}
			since := plannedAt
			if since.IsZero() {
				since = now
			}
			return MachineConnStatus{
				State:  connStateRestarting,
				Reason: reason,
				Since:  since,
				Until:  upgradingUntil,
			}
		}
		return MachineConnStatus{State: connStateOnline}
	}

	// Disconnected node.
	if offline && !offlineAt.IsZero() {
		if plannedRestart {
			deadline := offlineAt.Add(nodeUpgradeGrace)
			if now.Before(deadline) {
				reason := plannedReason
				if reason == "" {
					reason = "upgrade"
				}
				return MachineConnStatus{
					State:  connStateRestarting,
					Reason: reason,
					Since:  offlineAt,
					Until:  deadline,
				}
			}
			return MachineConnStatus{State: connStateOffline, Since: offlineAt}
		}
		// Unexpected disconnect (including SIGTERM / crash / network drop):
		// brief reconnecting window before turning offline.
		deadline := offlineAt.Add(nodeReconnectGrace)
		if now.Before(deadline) {
			return MachineConnStatus{
				State: connStateReconnecting,
				Since: offlineAt,
				Until: deadline,
			}
		}
		return MachineConnStatus{State: connStateOffline, Since: offlineAt}
	}

	// Disconnected right after an explicit planned-restart notice before
	// nodeDisconnected recorded offlineAt.
	if !upgradingUntil.IsZero() && now.Before(upgradingUntil) {
		reason := plannedReason
		if reason == "" {
			reason = "upgrade"
		}
		return MachineConnStatus{
			State:  connStateRestarting,
			Reason: reason,
			Since:  plannedAt,
			Until:  upgradingUntil,
		}
	}
	return MachineConnStatus{State: connStateOffline}
}

func (s *Server) enrichMachinesConnState(machines []Machine, now time.Time) {
	if s == nil {
		return
	}
	for i := range machines {
		id := machines[i].ID
		online := machines[i].Online
		if machines[i].Local {
			id = ""
			online = true
		}
		cs := s.machineConnStatus(id, online, now)
		machines[i].ConnState = cs.State
		machines[i].ConnReason = cs.Reason
		machines[i].ConnSince = cs.Since
	}
}

var errInvalidRestartReason = errors.New("reason must be upgrade or restart")

// reportNodePlannedRestart records an explicit upgrade/restart intent for
// machineID, deduplicating repeated notices within the same active episode so
// a caller cannot stretch the 90s grace window indefinitely.
func (s *Server) reportNodePlannedRestart(machineID, reason string, now time.Time) (time.Duration, bool, error) {
	if !isPlannedRestartReason(reason) {
		return 0, false, errInvalidRestartReason
	}
	if s == nil || machineID == "" {
		return nodeUpgradeGrace, false, nil
	}
	sup := s.currentSuper()
	if sup == nil {
		return nodeUpgradeGrace, false, nil
	}

	var deadline time.Time
	var remaining time.Duration
	deduplicated := false

	sup.nodes.mu.Lock()
	if sup.nodes.shuttingDown {
		sup.nodes.mu.Unlock()
		return 0, false, nil
	}
	st := sup.nodeIncidentLocked(machineID)
	if st.offline && st.plannedRestart && !st.offlineAt.IsZero() {
		exp := st.offlineAt.Add(nodeUpgradeGrace)
		if now.Before(exp) {
			remaining = exp.Sub(now)
			deduplicated = true
			sup.nodes.mu.Unlock()
			return remaining, true, nil
		}
	}
	if !st.offline && !st.upgradingUntil.IsZero() && now.Before(st.upgradingUntil) && st.plannedEpoch == st.epoch {
		remaining = st.upgradingUntil.Sub(now)
		deduplicated = true
		sup.nodes.mu.Unlock()
		return remaining, true, nil
	}

	deadline = now.Add(nodeUpgradeGrace)
	st.upgradingUntil = deadline
	st.plannedReason = reason
	st.plannedAt = now
	st.plannedEpoch = st.epoch
	if st.offline && !st.offlineAt.IsZero() && now.Sub(st.offlineAt) < nodeUpgradeGrace {
		st.plannedRestart = true
		st.deferredOfflineLog = false
		deadline = st.offlineAt.Add(nodeUpgradeGrace)
	}
	remaining = deadline.Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	sup.nodes.mu.Unlock()

	if !deduplicated {
		s.scheduleConnStateExpiry(machineID, now, deadline)
		if reason == "upgrade" {
			s.markMachineUpgradeRestarting(machineID, "")
		}
		if s.herdr != nil {
			s.herdr.listsChanged()
		}
	}
	return remaining, deduplicated, nil
}

// nodeRestarting receives an authenticated node->hub notification announcing
// an explicit upgrade or planned restart. Only machine tokens are accepted and
// a machine can only report for its own authenticated ID.
func (s *Server) nodeRestarting(w http.ResponseWriter, r *http.Request) {
	if s.ha != nil && !s.ha.AcceptsBusinessWrites() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "hub is standby or fenced; connect to the active primary",
			"code":  "ha_fenced",
		})
		return
	}
	_, d := s.identity(r)
	if d == nil || d.Kind != "machine" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var body struct {
		Reason    string `json:"reason"`
		MachineID string `json:"machine_id"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
			return
		}
	}
	if mid := strings.TrimSpace(body.MachineID); mid != "" && mid != d.ID {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "machine_id does not match authenticated node"})
		return
	}
	reason := strings.TrimSpace(body.Reason)
	rem, dedup, err := s.reportNodePlannedRestart(d.ID, reason, s.restartNow())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"machine":      d.ID,
		"state":        connStateRestarting,
		"reason":       reason,
		"grace_ms":     int(rem / time.Millisecond),
		"deduplicated": dedup,
	})
}

func (s *Server) setNodeRestartTarget(hubURL, token string) {
	if s == nil {
		return
	}
	s.nodeRestartTargetMu.Lock()
	s.nodeRestartHubURL = strings.TrimRight(strings.TrimSpace(hubURL), "/")
	s.nodeRestartToken = strings.TrimSpace(token)
	s.nodeRestartTargetMu.Unlock()
}

func (s *Server) notifyHubPlannedRestart(ctx context.Context, reason string) {
	if s == nil || !s.node || !isPlannedRestartReason(reason) {
		return
	}
	s.nodeRestartTargetMu.RLock()
	hubURL, tok := s.nodeRestartHubURL, s.nodeRestartToken
	s.nodeRestartTargetMu.RUnlock()
	if hubURL == "" || tok == "" {
		return
	}
	payload, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, hubURL+nodeRestartNotifyPath, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("node planned restart notify %s: %s", sanitizeHubLogURL(hubURL), sanitizeNodeErrForLog(err, tok))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}
