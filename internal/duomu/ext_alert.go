package duomu

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	extensionAlertCheck    = 5 * time.Second
	extensionAlertKey      = "extension_alerts"
	extensionAlertSettle   = 2 * time.Minute
	extensionAlertRecovery = 30 * time.Second
	extensionAlertCooldown = 15 * time.Minute
	extensionCrashWindow   = 10 * time.Minute
	extensionCrashLimit    = 3
	extensionPaused        = "反复崩溃，已被系统停用"
	extensionCrashing      = "10 分钟内崩溃了 3 次"
)

type extensionSample struct {
	name, machine, problem, reason string
	healthy, suppressed            bool
	crash                          time.Time
}

// Only emit known diagnostics. Connector errors may contain arbitrary secrets,
// request URLs, account identifiers and local paths.
func extensionReason(raw, fallback string) string {
	for _, issue := range kbOwnerIssues {
		if raw == issue.message {
			return raw
		}
	}
	if raw == errKBOwnerGeneration.Error() {
		return raw
	}
	lower := strings.ToLower(raw)
	for _, cause := range []string{"unknown flag: --slurp", "permission denied", "connection refused", "out of memory", "executable not found", "authentication failed"} {
		if strings.Contains(lower, cause) {
			return cause
		}
	}
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "timed out") || strings.Contains(lower, "deadline exceeded") {
		return "request timed out"
	}
	return fallback
}

func (r *extRun) alertSample() extensionSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, st := r.proc, r.status
	if p.State == extInstalling {
		return extensionSample{suppressed: true}
	}
	s := extensionSample{name: orStr(r.man.Name, r.man.ID), machine: r.set.Machine}
	if c := p.LastCrash; c != nil {
		if at, err := time.Parse(time.RFC3339Nano, c.At); err == nil {
			s.crash = at
		}
		if c.SuspectedOOM {
			s.reason = "out of memory"
		}
	}
	switch {
	case p.Paused:
		s.problem, s.reason = extensionPaused, orStr(s.reason, "process exited")
	case r.dialErr != "":
		s.problem, s.reason = "连接中断", extensionReason(r.dialErr, "host unreachable")
	case p.State == extFailed || p.State == extStopped:
		s.problem, s.reason = "启动失败", extensionReason(p.Error, orStr(s.reason, "process exited"))
	case p.State != extRunning || r.statusAt.Before(r.channelAttachedAt):
	// A restart or an unanswered status request is not evidence of recovery.
	case st.State == extproto.StateNotSignedIn:
		s.problem, s.reason = "需要重新登录", "authentication failed"
	case st.SyncState == extproto.SyncDisconnected:
		s.problem, s.reason = "连接中断", extensionReason(st.Error, "sync disconnected")
	case st.State == extproto.StateError || st.Error != "":
		s.problem, s.reason = "运行出错", extensionReason(st.Error, "status check failed")
	case st.State == extproto.StateOK && st.SyncState != extproto.SyncPending:
		s.healthy = true
	}
	// The inbox owns connection and login incidents for these channels.
	if inboxStatusChannel(r.man.ID) && !p.Paused && (r.dialErr != "" || p.State == extFailed ||
		st.State == extproto.StateNotSignedIn || st.SyncState == extproto.SyncDisconnected || st.State == extproto.StateError) {
		s.problem, s.reason = "", ""
	}
	return s
}

func (h *extHost) extensionSamples() map[string]extensionSample {
	out := map[string]extensionSample{}
	h.mu.Lock()
	for id, r := range h.runs {
		if h.cat[id] != nil && h.sets[id].Enabled {
			out[id] = r.alertSample()
		}
	}
	kb := h.cat[featureKB]
	h.mu.Unlock()
	if kb != nil && h.sp.kb != nil {
		var v extView
		h.projectKBView(&v)
		if v.Setting.Enabled && v.Status != nil {
			s := extensionSample{name: kb.Name, machine: v.Setting.Machine, healthy: v.Status.State == extproto.StateOK}
			if v.Status.State == extproto.StateError {
				s.problem, s.reason = "运行出错", extensionReason(v.Status.Error, "知识库暂不可用，可重试")
				if v.Status.Detail["phase"] == "offline" {
					s.problem, s.reason = "连接中断", "知识库所在电脑离线"
				}
			}
			out[featureKB] = s
		}
	}
	for _, job := range h.activeUpdateJobs() {
		out[job.ID] = extensionSample{suppressed: true}
	}
	return out
}

// One writer owns the timers. Snapshots only read the published slice, never
// acquiring host locks or querying a connector under the Super lock.
type extensionIncident struct {
	Started         time.Time
	Reported        map[string]time.Time
	Problem, Reason string
	Crashes         []time.Time
	Active          bool
	healthySince    time.Time
	confirmed       bool
}

type extensionMonitor struct {
	incidents map[string]*extensionIncident
	saved     string
}

func (h *extHost) loadExtensionAlerts() *extensionMonitor {
	m := &extensionMonitor{incidents: map[string]*extensionIncident{}}
	m.saved = h.store.kv(extensionAlertKey)
	if m.saved != "" {
		if err := json.Unmarshal([]byte(m.saved), &m.incidents); err != nil {
			log.Printf("ext: load alerts: %v", err)
			m.incidents = map[string]*extensionIncident{}
		}
	}
	return m
}

func (i *extensionIncident) observe(s extensionSample, now time.Time) bool {
	i.Crashes = slices.DeleteFunc(i.Crashes, func(at time.Time) bool { return now.Sub(at) > extensionCrashWindow })
	if !s.crash.IsZero() && now.Sub(s.crash) <= extensionCrashWindow && (len(i.Crashes) == 0 || s.crash.After(i.Crashes[len(i.Crashes)-1])) {
		i.Crashes = append(i.Crashes, s.crash)
		if len(i.Crashes) >= extensionCrashLimit {
			i.Crashes = i.Crashes[len(i.Crashes)-extensionCrashLimit:]
			if s.problem != extensionPaused {
				s.problem, s.reason = extensionCrashing, orStr(s.reason, "process exited")
			}
		}
	}
	if s.problem == "" {
		if !s.healthy {
			i.healthySince = time.Time{}
			return false
		}
		if i.healthySince.IsZero() {
			i.healthySince = now
		}
		if !i.Active || now.Sub(i.healthySince) >= extensionAlertRecovery {
			i.Active = false
			i.Started = time.Time{}
		}
		return false
	}
	i.healthySince = time.Time{}
	i.confirmed = true
	if i.Started.IsZero() {
		i.Started = now
	}
	urgent := s.problem == extensionPaused || s.problem == extensionCrashing
	if !urgent && now.Sub(i.Started) < extensionAlertSettle {
		return false
	}
	if i.Active && i.Problem == extensionCrashing && !urgent {
		return false
	}
	// Keep the dismissal identity for each fault even when the connector
	// alternates between a sync error and a failed status RPC.
	fresh := (!i.Active || s.problem != i.Problem) && now.Sub(i.Reported[s.problem]) >= extensionAlertCooldown
	i.Active, i.Problem, i.Reason = true, s.problem, s.reason
	if fresh {
		ensureMap(&i.Reported)
		i.Reported[s.problem] = now
	}
	return fresh
}

func (m *extensionMonitor) check(h *extHost, now time.Time) {
	samples := h.extensionSamples()
	for id := range m.incidents {
		if _, ok := samples[id]; !ok {
			delete(m.incidents, id)
		}
	}
	var views []resourceAlertView
	for id, s := range samples {
		i := m.incidents[id]
		if i == nil {
			i = &extensionIncident{}
		}
		// Every process retry briefly enters installing, even when the
		// package already exists. Hide it without losing the crash window.
		if s.suppressed {
			i.healthySince = time.Time{}
			i.confirmed = false
			continue
		}
		fresh := i.observe(s, now)

		for problem, at := range i.Reported {
			if (!i.Active || problem != i.Problem) && now.Sub(at) >= extensionAlertCooldown {
				delete(i.Reported, problem)
			}
		}
		if i.Started.IsZero() && len(i.Crashes) == 0 && len(i.Reported) == 0 {
			delete(m.incidents, id)
			continue
		}
		m.incidents[id] = i
		if !i.Active || !i.confirmed {
			continue
		}
		machine := orStr(s.machine, "hub")
		view := resourceAlertView{
			ID: "extension:" + id, ExtensionID: id, MachineID: machine, Machine: machine,
			Kind: "extension", Severity: "error", Since: i.Reported[i.Problem],
			Summary: s.name + " " + i.Problem + "，点击查看设置", Reason: i.Reason,
		}
		views = append(views, view)
		if fresh {
			err := h.sp.recordActivityLog(ActivityLogInput{
				At: now, Category: "alert", Kind: view.Kind, Severity: view.Severity,
				Machine: machine, Summary: view.Summary,
				Detail: map[string]string{"extension_id": id, "reason": view.Reason},
				RefID:  view.ID + ":" + now.UTC().Format(time.RFC3339Nano),
			})
			if err != nil {
				log.Printf("ext: record alert: %v", err)
			}
		}
	}
	if len(m.incidents) > 0 || m.saved != "" {
		data, err := json.Marshal(m.incidents)
		if err != nil {
			log.Printf("ext: encode alerts: %v", err)
		} else if raw := string(data); raw != m.saved {
			if err := h.store.writeKV(extensionAlertKey, raw); err != nil {
				log.Printf("ext: save alerts: %v", err)
			} else {
				m.saved = raw
			}
		}
	}
	sortResourceAlerts(views)
	old := h.alertViews.Load()
	if old == nil || !slices.EqualFunc(*old, views, func(a, b resourceAlertView) bool {
		return a.ID == b.ID && a.Summary == b.Summary && a.Reason == b.Reason && a.MachineID == b.MachineID && a.Since.Equal(b.Since)
	}) {
		h.alertViews.Store(&views)
		// Web only: the visible-notice helper also enqueues mobile pushes.
		if old != nil || len(views) > 0 {
			h.sp.resourceAlertChanged()
		}
	}
}

func (h *extHost) wakeExtensionAlerts() {
	if h == nil {
		return
	}
	select {
	case h.alertWake <- struct{}{}:
	default:
	}
}

func (h *extHost) watchExtensionAlerts(ctx context.Context) {
	m := h.loadExtensionAlerts()
	tick := time.NewTicker(extensionAlertCheck)
	defer tick.Stop()
	for {
		m.check(h, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-h.alertWake:
		case <-tick.C:
		}
	}
}
