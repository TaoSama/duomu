package duomu

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxWorkersPerNodeEnv = "DUOMU_MAX_WORKERS_PER_NODE"

func machineLimitKey(m Machine) string {
	if m.ID != "" {
		return m.ID
	}
	return "hub"
}

func machineDisplayLabel(m Machine) string {
	if s := strings.TrimSpace(m.Name); s != "" {
		return s
	}
	if m.ID != "" {
		return m.ID
	}
	return "hub"
}

func (sp *Super) cachedMachineCores(machineID string) int {
	if sp == nil {
		return 0
	}
	sp.resGuard.mu.Lock()
	defer sp.resGuard.mu.Unlock()
	if st := sp.resGuard.machines[machineID]; st != nil && st.sample.Cores > 0 {
		return st.sample.Cores
	}
	return 0
}

func (sp *Super) cachedAllMachineCores() map[string]int {
	out := map[string]int{}
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return out
	}
	for _, mc := range sp.s.herdr.Machines() {
		if c := sp.cachedMachineCores(mc.ID); c > 0 {
			out[mc.ID] = c
		}
	}
	return out
}

func automaticWorkerLimit(cores int) int {
	if cores > math.MaxInt/2 {
		return math.MaxInt
	}
	return 2 * cores
}

// machineWorkerLimitLocked resolves the max active workers for m.
// Priority: Settings.MachineMaxWorkers[id|"hub"] > Settings.MaxWorkersPerNode >
// DUOMU_MAX_WORKERS_PER_NODE > 2 × node CPU cores.
func (sp *Super) machineWorkerLimitLocked(m Machine, cachedCores int) (limit int, custom bool) {
	if sp != nil && sp.st != nil {
		if overrides := sp.st.Settings.MachineMaxWorkers; len(overrides) > 0 {
			if v := overrides[m.ID]; v > 0 {
				return v, true
			}
			if v := overrides[machineLimitKey(m)]; v > 0 {
				return v, true
			}
		}
		if sp.st.Settings.MaxWorkersPerNode > 0 {
			return sp.st.Settings.MaxWorkersPerNode, true
		}
	}
	if raw := strings.TrimSpace(sp.resGuard.getenv(maxWorkersPerNodeEnv)); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			return v, true
		}
	}
	if m.Cores > 0 {
		return automaticWorkerLimit(m.Cores), false
	}
	if cachedCores > 0 {
		return automaticWorkerLimit(cachedCores), false
	}
	if m.Local {
		if n := sp.resGuard.numCPU(); n > 0 {
			return automaticWorkerLimit(n), false
		}
	}
	return 0, false
}

// activeWorkersOnMachineLocked counts active worker slots on machineID and
// returns idle/done worker names sorted oldest activity first.
func (sp *Super) activeWorkersOnMachineLocked(machineID string) (running int, idleCandidates []string) {
	type cand struct {
		name string
		at   time.Time
	}
	var cands []cand
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.Machine != machineID {
			continue
		}
		running++
		if w.Status == "idle" || w.Status == "done" {
			cands = append(cands, cand{name: w.Name, at: sp.workerLastActiveLocked(w)})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].at.Equal(cands[j].at) {
			return cands[i].at.Before(cands[j].at)
		}
		return cands[i].name < cands[j].name
	})
	for _, c := range cands {
		idleCandidates = append(idleCandidates, c.name)
	}
	return running, idleCandidates
}

// The resource circuit breaker also reports "capacity". Only a worker
// slot limit is recoverable by hibernating one session on this machine.
type machineWorkerLimitError struct {
	machine string
	error
}

// checkMachineCapacityLocked rejects a spawn when the target machine is at or
// above its concurrency limit. Must be called with sp.mu held.
func (sp *Super) checkMachineCapacityLocked(m Machine, cachedCores map[string]int) error {
	limit, _ := sp.machineWorkerLimitLocked(m, cachedCores[m.ID])
	if limit <= 0 {
		return nil
	}
	running, idle := sp.activeWorkersOnMachineLocked(m.ID)
	if running < limit {
		return nil
	}
	label := machineDisplayLabel(m)
	var hints []string
	if len(idle) > 0 {
		show := idle
		if len(show) > 3 {
			show = show[:3]
		}
		hints = append(hints, fmt.Sprintf("stop/hibernate idle workers (e.g. %s)", strings.Join(show, ", ")))
	}
	if sp.s != nil && sp.s.herdr != nil {
		var others []string
		for _, other := range sp.s.herdr.Machines() {
			if other.ID == m.ID || (!other.Local && !other.Online) {
				continue
			}
			oLim, _ := sp.machineWorkerLimitLocked(other, cachedCores[other.ID])
			oRun, _ := sp.activeWorkersOnMachineLocked(other.ID)
			if oLim == 0 || oRun < oLim {
				if oLim > 0 {
					others = append(others, fmt.Sprintf("%s: %d/%d", machineLimitKey(other), oRun, oLim))
				} else {
					others = append(others, fmt.Sprintf("%s: %d", machineLimitKey(other), oRun))
				}
			}
		}
		if len(others) > 0 {
			hints = append(hints, fmt.Sprintf("or pick another machine (%s)", strings.Join(others, ", ")))
		}
	}
	advice := "stop unused workers or wait for idle workers to hibernate"
	if len(hints) > 0 {
		advice = strings.Join(hints, " ")
	}
	return launchError("capacity", &machineWorkerLimitError{
		machine: m.ID,
		error:   fmt.Errorf("machine %s at worker limit (%d/%d); %s", label, running, limit, advice),
	})
}

// checkMachineCapacity pre-checks concurrency before any directory, session, or
// remote I/O; Spawn also re-checks atomically under sp.mu before registration.
func (sp *Super) checkMachineCapacity(m Machine, cachedCores map[string]int) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.checkMachineCapacityLocked(m, cachedCores)
}

// spawnErrorStatus maps Spawn errors to HTTP status codes.
func spawnErrorStatus(err error) int {
	var failure *workerLaunchError
	if errors.As(err, &failure) && failure.Category == "capacity" {
		if strings.Contains(err.Error(), "resource critical") {
			return http.StatusServiceUnavailable
		}
		return http.StatusTooManyRequests
	}
	return http.StatusBadRequest
}

// machineCapacityInfo is exposed to /api/devices and `duomu list`.
type machineCapacityInfo struct {
	Cores       int
	Running     int
	Limit       int
	LimitCustom bool
	GuardLevel  string
	GuardReason string
	Sample      HostResourceSample
	SampleValid bool
}

func (sp *Super) machineCapacitySnapshot(machines []Machine) map[string]machineCapacityInfo {
	out := make(map[string]machineCapacityInfo, len(machines))
	cachedCores := make(map[string]int, len(machines))
	now := sp.now()
	staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)

	sp.resGuard.mu.Lock()
	for _, m := range machines {
		info := machineCapacityInfo{Cores: m.Cores, GuardLevel: guardLevelNormal.String()}
		if st := sp.resGuard.machines[m.ID]; st != nil {
			if st.sample.Cores > 0 {
				cachedCores[m.ID] = st.sample.Cores
				if info.Cores == 0 {
					info.Cores = st.sample.Cores
				}
			}
			if st.valid && !st.fetchedAt.IsZero() && now.Sub(st.fetchedAt) <= staleTTL {
				info.Sample = st.sample
				info.SampleValid = true
				info.GuardLevel = st.level.String()
				info.GuardReason = st.reason
			}
		}
		if info.Cores == 0 && m.Local {
			info.Cores = sp.resGuard.numCPU()
		}
		out[m.ID] = info
	}
	sp.resGuard.mu.Unlock()

	sp.mu.Lock()
	for _, m := range machines {
		info := out[m.ID]
		info.Running, _ = sp.activeWorkersOnMachineLocked(m.ID)
		info.Limit, info.LimitCustom = sp.machineWorkerLimitLocked(m, cachedCores[m.ID])
		out[m.ID] = info
	}
	sp.mu.Unlock()
	return out
}
