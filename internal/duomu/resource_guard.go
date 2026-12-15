package duomu

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- Guard execution & Spawn circuit breaker ----

func (sp *Super) fetchHostResources(ctx context.Context, machineID string) (HostResourceSample, bool) {
	if machineID == "" {
		var sm *sysMonitor
		if sp.s != nil {
			sm = sp.s.sysmon
		}
		return sp.resGuard.readHost(sm)
	}
	if sp.s == nil {
		return HostResourceSample{}, false
	}
	resp, ok := sp.s.fetchRemoteNodeResources(ctx, machineID, nil)
	return resp.HostResourceSample, ok
}

// checkMachineResourcesForSpawn enforces the Critical circuit breaker at Spawn
// entry using the latest tick-sampled guard state. Strictly fail-open and never
// performs network or process I/O on the Spawn hot path.
func (sp *Super) checkMachineResourcesForSpawn(m *Machine) error {
	if sp == nil || m == nil {
		return nil
	}
	now := sp.now()
	staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)

	sp.resGuard.mu.Lock()
	st := sp.resGuard.machines[m.ID]
	var critical bool
	var reason string
	if st != nil && st.valid && !st.fetchedAt.IsZero() {
		if now.Sub(st.fetchedAt) > staleTTL {
			st.resetExpired()
		} else if st.level == guardLevelCritical {
			critical, reason = true, st.reason
		}
	}
	sp.resGuard.mu.Unlock()

	if !critical {
		return nil
	}
	label := machineDisplayLabel(*m)
	return launchError("capacity", fmt.Errorf(
		"machine %s resource critical (%s): refusing to spawn new worker; stop unused workers (`collie stop <name>`), wait for idle workers to hibernate, or pick another machine",
		label, reason,
	))
}

func (sp *Super) resourceGuardWindowReadyLocked() bool {
	return !sp.st.Settings.Paused && sp.handover == nil && sp.dream == nil
}

// maybeRunResourceGuard schedules single-flight asynchronous resource checks
// every 15s per online machine without blocking tick() or holding locks over I/O.
func (sp *Super) maybeRunResourceGuard(parent context.Context, live map[string]liveAgent, answered map[string]bool, now time.Time) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || (parent != nil && parent.Err() != nil) {
		return
	}
	ttl := guardDur(sp.resGuard.cacheTTL, guardCacheTTL)
	for _, m := range sp.s.herdr.Machines() {
		if !m.Local && !m.Online {
			continue
		}
		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked(m.ID)
		if st.refreshing || (!st.lastAttemptAt.IsZero() && now.Sub(st.lastAttemptAt) < ttl) {
			sp.resGuard.mu.Unlock()
			continue
		}
		st.refreshing = true
		sp.resGuard.mu.Unlock()
		machine := m
		go sp.runMachineResourceGuard(parent, machine, live, answered, now)
	}
}

// Guard sampling and the serial per-pane RSS probes share one short budget;
// emergency GC gets its own larger budget so slow RSS probes cannot starve the
// reclamation that relieves memory pressure.
var (
	resourceGuardProbeTimeout       = 8 * time.Second
	resourceGuardEmergencyGCTimeout = 30 * time.Second
)

func (sp *Super) runMachineResourceGuard(parent context.Context, m Machine, live map[string]liveAgent, answered map[string]bool, now time.Time) {
	defer func() {
		sp.resGuard.mu.Lock()
		if st := sp.resGuard.machines[m.ID]; st != nil {
			st.refreshing = false
		}
		sp.resGuard.mu.Unlock()
	}()
	baseCtx := parent
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	probeCtx, cancelProbe := context.WithTimeout(baseCtx, resourceGuardProbeTimeout)
	defer cancelProbe()
	ctx := probeCtx

	warnPctEnv := sp.resGuard.getenv(memWarnPctEnv)
	staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)
	cooldown := guardDur(sp.resGuard.alertCooldown, guardAlertCooldown)
	rssInt := guardDur(sp.resGuard.rssNormalInt, guardRSSNormalInterval)

	sample, ok := sp.fetchHostResources(ctx, m.ID)
	recvAt := sp.now()
	if !ok {
		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked(m.ID)
		st.recordSampleFailure(recvAt, staleTTL)
		st.lastAttemptAt = now
		sp.resGuard.mu.Unlock()
		return
	}
	if sample.Cores == 0 && m.Cores > 0 {
		sample.Cores = m.Cores
	}

	label, machineKey := machineDisplayLabel(m), machineLimitKey(m)
	sp.resGuard.mu.Lock()
	st := sp.resGuard.entryLocked(m.ID)
	prevFresh := st.lastFreshLevel
	incidentID, incidentSince, wasVisible := st.incidentID, st.abnormalSince, st.alertVisible
	_, curLvl, _ := st.recordSample(sample, recvAt, warnPctEnv, staleTTL)
	st.lastAttemptAt = now
	st.machineLabel = label
	reason := st.reason
	freshValid := st.valid
	needRSS := curLvl >= guardLevelWarning || st.lastRSSCheck.IsZero() || now.Sub(st.lastRSSCheck) >= rssInt
	if needRSS {
		st.lastRSSCheck = now
	}
	shouldLog := false
	if freshValid && curLvl >= guardLevelWarning {
		freshChanged := curLvl != prevFresh
		if curLvl == guardLevelWarning && (freshChanged || st.lastWarnAlert.IsZero() || now.Sub(st.lastWarnAlert) >= cooldown) {
			shouldLog, st.lastWarnAlert = true, now
		} else if curLvl == guardLevelCritical && (freshChanged || st.lastCritAt.IsZero() || now.Sub(st.lastCritAt) >= cooldown) {
			shouldLog, st.lastCritAt = true, now
		}
	}
	surfaceNow, muted := false, false
	if freshValid && curLvl == guardLevelCritical && !st.criticalSince.IsZero() && now.Sub(st.criticalSince) >= guardCriticalSurfaceDelay {
		if !st.alertVisible {
			st.alertVisible = true
			surfaceNow = true
		}
		muted = now.Before(st.mutedUntil)
	}
	currentIncidentID := st.incidentID
	alertVisible := st.alertVisible
	becameHidden := wasVisible && curLvl != guardLevelCritical
	recovered := freshValid && curLvl == guardLevelNormal && prevFresh >= guardLevelWarning && !st.reentryPending()
	sp.resGuard.mu.Unlock()

	var stats []workerRSSStat
	if needRSS {
		stats = sp.collectMachineWorkerRSS(ctx, m, live, now)
	}
	topRSS := formatTopWorkerRSS(stats, 3)
	criticalDedup := "guard:" + machineKey + ":" + curLvl.String()
	if shouldLog {
		kind, severity, prefix := "res_warn", "warn", "资源预警"
		if curLvl == guardLevelCritical {
			kind, severity, prefix = "res_crit", "danger", "资源危险（已自动暂停新派活）"
		}
		msg := fmt.Sprintf("%s %s：%s", label, prefix, reason)
		if topRSS != "" {
			msg += "；内存占用 Top：" + topRSS
		}
		surfaced := "仅留痕（未打断主会话）"
		if curLvl == guardLevelCritical && alertVisible {
			surfaced = "已升级提示主会话状态条"
		}
		if err := sp.recordActivityLog(ActivityLogInput{
			At: now, Category: "alert", Kind: kind, Severity: severity, Machine: machineKey,
			Summary: msg, Surfaced: surfaced, DedupKey: criticalDedup,
			RefID: "resource:" + currentIncidentID + ":" + curLvl.String(),
			Detail: map[string]string{
				"source": "资源采样", "action": "已记录并检查空闲会话，未唤醒 Collie",
				"basis": "发生时采集的资源读数", "raw": msg,
			},
		}); err != nil {
			log.Printf("record resource alert: %v", err)
		}
	}
	if surfaceNow {
		text := label + " 资源危险（已暂停新派活）"
		if err := sp.setActivityLogSurfaced(ctx, criticalDedup, "已升级提示主会话状态条"); err != nil {
			log.Printf("update resource alert routing: %v", err)
		}
		sp.resourceAlertBecameVisible(text, "guard:"+machineKey, muted)
	} else if becameHidden {
		sp.resourceAlertChanged()
	}
	if recovered {
		normalReason := fmt.Sprintf("可用内存 %s / %s (%.1f%%)", formatBytesIEC(sample.AvailableBytes), formatBytesIEC(sample.TotalBytes), memAvailPct(sample))
		if sample.HasLoad && sample.Cores > 0 {
			normalReason += fmt.Sprintf("；1m 负载 %.2f / %d 核", sample.Load1, sample.Cores)
		}
		duration := "未知"
		if !incidentSince.IsZero() {
			duration = now.Sub(incidentSince).Round(time.Second).String()
		}
		surfaced := "仅留痕（未打断主会话）"
		if wasVisible {
			surfaced = "主会话状态条已自动收起"
		}
		if err := sp.recordActivityLog(ActivityLogInput{
			At: now, Category: "alert", Kind: "res_ok", Severity: "ok", Machine: machineKey,
			Summary: label + " 资源恢复正常：" + normalReason + "，已恢复新派活", Surfaced: surfaced,
			RefID: "resource-recovery:" + incidentID + ":" + strconv.FormatInt(now.Unix(), 10),
			Detail: map[string]string{
				"source": "资源采样", "action": "持续异常 " + duration + " 后由新鲜正常采样确认恢复",
				"basis": "恢复时的资源读数与异常持续时间", "raw": normalReason,
			},
		}); err != nil {
			log.Printf("record resource recovery: %v", err)
		}
	}

	if curLvl >= guardLevelWarning {
		// The probe/tick deadline may already be exhausted. Emergency cleanup
		// gets one fresh, bounded budget after the serial RSS probes finish.
		gcCtx, cancelGC := context.WithTimeout(context.WithoutCancel(baseCtx), resourceGuardEmergencyGCTimeout)
		defer cancelGC()
		opts := workerGCOpts{
			emergency: true, filterMachine: true, machine: m.ID,
			idleLimit: guardCritIdleLimit, reason: "resource-critical",
		}
		if curLvl == guardLevelWarning {
			opts.idleLimit, opts.reason = guardWarnIdleLimit, "resource-warning"
		}
		sp.runWorkerGC(gcCtx, live, answered, now, opts)
	}

	if len(stats) > 0 {
		sp.alertWorkerRSS(m, sample, stats, now, cooldown)
	}
}

func rssWorkerKey(name, paneID string, pid int) string {
	return name + "|" + paneID + "|" + strconv.Itoa(pid)
}

type rssTarget struct {
	name, paneID, wsID string
	worker             *Worker
	createdAt          time.Time
	managed            bool
}

func (sp *Super) collectMachineWorkerRSS(ctx context.Context, m Machine, live map[string]liveAgent, now time.Time) []workerRSSStat {
	if sp == nil || sp.s == nil || sp.s.herdr == nil {
		return nil
	}
	sp.mu.Lock()
	var targets []rssTarget
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.launching || w.stopping || w.Machine != m.ID || w.PaneID == "" {
			continue
		}
		if la, ok := live[w.Name]; ok && la.Pane != "" && la.Pane != w.PaneID {
			continue
		}
		targets = append(targets, rssTarget{
			name: w.Name, paneID: w.PaneID, wsID: w.WorkspaceID,
			worker: w, createdAt: w.CreatedAt, managed: isManagedWorker(w),
		})
	}
	sp.mu.Unlock()
	if len(targets) == 0 {
		return nil
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	if len(targets) > guardMaxNodeQueryPIDs {
		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked(m.ID)
		start := st.rssCursor % len(targets)
		st.rssCursor = (start + guardMaxNodeQueryPIDs) % len(targets)
		sp.resGuard.mu.Unlock()
		rotated := make([]rssTarget, 0, guardMaxNodeQueryPIDs)
		for i := 0; i < guardMaxNodeQueryPIDs; i++ {
			rotated = append(rotated, targets[(start+i)%len(targets)])
		}
		targets = rotated
	}

	isLinux := (m.Local && sp.resGuard.goos() == "linux") || (!m.Local && strings.HasPrefix(strings.ToLower(m.OS), "linux"))
	pidByWorker := make(map[string]int, len(targets))
	extraByWorker := make(map[string][]int, len(targets))
	var rootPIDs []int
	for _, t := range targets {
		pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		pi, err := sp.s.herdr.PaneProcessInfo(pctx, t.paneID)
		cancel()
		if err != nil || pi.ShellPID <= 0 {
			continue
		}
		if pi.PaneID != "" {
			wantLocal, _ := split(t.paneID)
			gotLocal, _ := split(pi.PaneID)
			if wantLocal != gotLocal {
				continue
			}
		}
		pidByWorker[t.name] = pi.ShellPID
		rootPIDs = append(rootPIDs, pi.ShellPID)
		if isLinux && t.managed && len(pi.ForegroundProcesses) > 0 {
			extras := make([]int, 0, len(pi.ForegroundProcesses))
			for _, fp := range pi.ForegroundProcesses {
				if fp.PID > 1 {
					extras = append(extras, fp.PID)
				}
			}
			extraByWorker[t.name] = extras
		}
	}
	if len(rootPIDs) == 0 {
		return nil
	}

	if isLinux {
		sp.syncLinuxWorkerOOMAdj(ctx, m, targets, pidByWorker, extraByWorker)
	}

	var rssByPID map[int]uint64
	if m.Local {
		rssByPID = sp.resGuard.readTreeRSS(rootPIDs)
	} else if resp, ok := sp.s.fetchRemoteNodeResources(ctx, m.ID, rootPIDs); ok {
		rssByPID = resp.TreeRSS
	}
	if len(rssByPID) == 0 {
		return nil
	}
	out := make([]workerRSSStat, 0, len(targets))
	for _, t := range targets {
		if pid := pidByWorker[t.name]; pid > 0 {
			out = append(out, workerRSSStat{
				Name: t.name, Machine: m.ID, PaneID: t.paneID, WorkspaceID: t.wsID,
				Worker: t.worker, CreatedAt: t.createdAt, SampledAt: now,
				Managed: t.managed, ShellPID: pid, RSSBytes: rssByPID[pid],
			})
		}
	}
	return out
}

// syncLinuxWorkerOOMAdj raises oom_score_adj=+500 for managed Linux workers and
// marks a worker root as synced ONLY after verified local write or remote ok_roots receipt.
func (sp *Super) syncLinuxWorkerOOMAdj(ctx context.Context, m Machine, targets []rssTarget, pidByWorker map[string]int, extraByWorker map[string][]int) {
	type pendingRoot struct {
		key  string
		root oomAdjRoot
	}
	var pending []pendingRoot
	sp.resGuard.mu.Lock()
	st := sp.resGuard.entryLocked(m.ID)
	for _, t := range targets {
		pid := pidByWorker[t.name]
		if !t.managed || pid <= 1 {
			continue
		}
		k := rssWorkerKey(t.name, t.paneID, pid)
		if st.oomAdjSynced != nil && st.oomAdjSynced[k] {
			continue
		}
		pending = append(pending, pendingRoot{
			key:  k,
			root: oomAdjRoot{PID: pid, Extra: extraByWorker[t.name]},
		})
	}
	sp.resGuard.mu.Unlock()
	if len(pending) == 0 {
		return
	}

	totalBumped := 0
	var confirmedKeys []string
	if m.Local {
		goos, procRoot, selfPID := sp.resGuard.goos(), sp.resGuard.procRoot(), sp.resGuard.selfPID()
		for _, p := range pending {
			b, ok := bumpProcessTreeOOMScoreAdjAt(goos, procRoot, selfPID, p.root.PID, p.root.Extra, workerOOMScoreAdj)
			totalBumped += b
			if ok {
				confirmedKeys = append(confirmedKeys, p.key)
			}
		}
	} else {
		roots := make([]oomAdjRoot, len(pending))
		for i, p := range pending {
			roots[i] = p.root
		}
		bumped, okRoots := sp.s.postRemoteNodeOOMAdjRoots(ctx, m.ID, roots)
		totalBumped += bumped
		for _, p := range pending {
			if okRoots[p.root.PID] {
				confirmedKeys = append(confirmedKeys, p.key)
			}
		}
	}

	if len(confirmedKeys) > 0 || totalBumped > 0 {
		var shouldLog bool
		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked(m.ID)
		if len(confirmedKeys) > 0 {
			if st.oomAdjSynced == nil {
				st.oomAdjSynced = map[string]bool{}
			}
			for _, k := range confirmedKeys {
				st.oomAdjSynced[k] = true
			}
		}
		if totalBumped > 0 && !st.oomAdjLogged {
			st.oomAdjLogged = true
			shouldLog = true
		}
		sp.resGuard.mu.Unlock()
		if shouldLog {
			log.Printf("resource guard: raised oom_score_adj=%d for %d process(es) on %s", workerOOMScoreAdj, totalBumped, machineDisplayLabel(m))
		}
	}
}

// alertWorkerRSS emits a cooldown-throttled human alert when a single worker's
// process-tree RSS exceeds the soft warning threshold. It never forcibly closes
// active or unresumable panes; automatic reclamation goes solely through lossless GC.
func (sp *Super) alertWorkerRSS(m Machine, sample HostResourceSample, stats []workerRSSStat, now time.Time, cooldown time.Duration) {
	softBytes := calcWorkerRSSSoftThreshold(sample.TotalBytes, sp.resGuard.getenv(workerRSSWarnEnv))
	if softBytes == 0 {
		return
	}
	label, machineKey := machineDisplayLabel(m), machineLimitKey(m)
	for _, ws := range stats {
		if ws.RSSBytes < softBytes {
			continue
		}
		k := rssWorkerKey(ws.Name, ws.PaneID, ws.ShellPID)
		var warnNow bool
		sp.resGuard.mu.Lock()
		st := sp.resGuard.entryLocked(m.ID)
		if st.lastRSSWarn == nil {
			st.lastRSSWarn = map[string]time.Time{}
		}
		if last := st.lastRSSWarn[k]; last.IsZero() || now.Sub(last) >= cooldown {
			st.lastRSSWarn[k] = now
			warnNow = true
		}
		sp.resGuard.mu.Unlock()

		if warnNow {
			msg := fmt.Sprintf("%s 上的会话 %s 内存占用过高（%s / 预警线 %s）", label, ws.Name, formatBytesIEC(ws.RSSBytes), formatBytesIEC(softBytes))
			if err := sp.recordActivityLog(ActivityLogInput{
				At: now, Category: "alert", Kind: "worker_rss", Severity: "warn", Machine: machineKey,
				Session: ws.Name, Summary: msg, Surfaced: "仅留痕（未打断主会话）",
				DedupKey: "guard-rss:" + machineKey + ":" + k,
				Detail: map[string]string{
					"source": "会话内存采样", "action": "仅记录，活跃会话不会被强制关闭",
					"basis": "发生时采集的进程树 RSS", "raw": msg,
				},
			}); err != nil {
				log.Printf("record worker RSS alert: %v", err)
			}
		}
	}
}
