package duomu

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const nodeOfflineSurfaceDelay = 2 * time.Minute

type nodeActivityIncident struct {
	machineID, machineLabel, incidentID string
	epoch                               uint64
	offline                             bool
	offlineAt                           time.Time
	hadWork                             bool
	alertVisible                        bool
	mutedUntil                          time.Time
}

type nodeActivityState struct {
	mu       sync.Mutex
	machines map[string]*nodeActivityIncident
}

func (sp *Super) nodeIncidentLocked(machineID string) *nodeActivityIncident {
	if sp.nodes.machines == nil {
		sp.nodes.machines = map[string]*nodeActivityIncident{}
	}
	if sp.nodes.machines[machineID] == nil {
		sp.nodes.machines[machineID] = &nodeActivityIncident{machineID: machineID}
	}
	return sp.nodes.machines[machineID]
}

func (sp *Super) machineHasActiveWork(machineID string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.Machine != machineID {
			continue
		}
		if w.Status == "working" || w.Status == "starting" || w.Status == compacting || w.Background != nil {
			return true
		}
	}
	return false
}

func (sp *Super) nodeConnected(machineID, label string, epoch uint64, now time.Time) {
	if sp == nil || machineID == "" {
		return
	}
	if label == "" {
		label = machineID
	}
	sp.nodes.mu.Lock()
	st := sp.nodeIncidentLocked(machineID)
	if st.epoch > epoch {
		sp.nodes.mu.Unlock()
		return
	}
	wasOffline, offlineAt, hadWork, wasVisible := st.offline, st.offlineAt, st.hadWork, st.alertVisible
	incidentID := st.incidentID
	st.epoch, st.machineLabel, st.offline = epoch, label, false
	st.offlineAt = time.Time{}
	st.alertVisible = false
	sp.nodes.mu.Unlock()
	if !wasOffline {
		return
	}
	duration := now.Sub(offlineAt).Round(time.Second)
	summary := fmt.Sprintf("%s 短暂断连 %s 后已自动重连", label, duration)
	if hadWork && duration >= nodeOfflineSurfaceDelay {
		summary = fmt.Sprintf("%s 已重新连接，离线 %s", label, duration)
	}
	surfaced := "仅留痕（短断连未打断主会话）"
	if wasVisible {
		surfaced = "主会话状态条已自动收起"
	}
	if err := sp.recordActivityLog(ActivityLogInput{
		At: now, Category: "alert", Kind: "node_reconnect", Severity: "ok", Machine: machineID,
		Summary: summary, Surfaced: surfaced, RefID: "node-reconnect:" + incidentID,
		Detail: map[string]string{
			"source": "节点连接监测", "action": "连接恢复并同步会话状态",
			"basis": "隧道断开与重连时间", "raw": "离线时长 " + duration.String(),
		},
	}); err != nil {
		log.Printf("record node reconnect: %v", err)
	}
	if wasVisible {
		sp.resourceAlertChanged()
	}
}

func (sp *Super) nodeDisconnected(machineID string, epoch uint64, now time.Time) {
	sp.nodeDisconnectedSession(machineID, epoch, now, nil)
}

// nodeDisconnectedSession validates a tunnel handle while holding nodes.mu so
// unpair cleanup and a stale CloseChan tail cannot recreate a forgotten alert.
func (sp *Super) nodeDisconnectedSession(machineID string, epoch uint64, now time.Time, current func() bool) {
	if sp == nil || machineID == "" {
		return
	}
	hadWork := sp.machineHasActiveWork(machineID)
	sp.nodes.mu.Lock()
	if current != nil && !current() {
		sp.nodes.mu.Unlock()
		return
	}
	st := sp.nodeIncidentLocked(machineID)
	if st.epoch != epoch || st.offline {
		sp.nodes.mu.Unlock()
		return
	}
	st.offline, st.offlineAt, st.hadWork = true, now, hadWork
	st.incidentID = uuid4()
	st.alertVisible = false
	label := st.machineLabel
	if label == "" {
		label = machineID
	}
	incidentID := st.incidentID
	sp.nodes.mu.Unlock()
	if err := sp.recordActivityLog(ActivityLogInput{
		At: now, Category: "alert", Kind: "node_offline", Severity: "warn", Machine: machineID,
		Summary: label + " 节点已断开，等待自动重连", Surfaced: "仅留痕（未打断主会话）",
		DedupKey: "node-offline:" + machineID, RefID: "node-offline:" + incidentID,
		Detail: map[string]string{
			"source": "节点连接监测", "action": "等待自动重连",
			"basis": "真实隧道断开事件", "raw": fmt.Sprintf("断开时有运行中任务：%t", hadWork),
		},
	}); err != nil {
		log.Printf("record node disconnect: %v", err)
	}
}

func (sp *Super) maybeSurfaceOfflineAlerts(now time.Time) {
	if sp == nil {
		return
	}
	type surfaced struct {
		machineID, label, incidentID string
		muted                        bool
	}
	var pending []surfaced
	sp.nodes.mu.Lock()
	for id, st := range sp.nodes.machines {
		if !st.offline || !st.hadWork || now.Sub(st.offlineAt) < nodeOfflineSurfaceDelay {
			continue
		}
		if !st.alertVisible {
			st.alertVisible = true
			label := st.machineLabel
			if label == "" {
				label = id
			}
			pending = append(pending, surfaced{machineID: id, label: label, incidentID: st.incidentID, muted: now.Before(st.mutedUntil)})
		}
	}
	sp.nodes.mu.Unlock()
	for _, item := range pending {
		if err := sp.setActivityLogSurfaced(context.Background(), "node-offline:"+item.machineID, "已升级提示主会话状态条"); err != nil {
			log.Printf("update offline alert routing: %v", err)
		}
		sp.resourceAlertBecameVisible(item.label+" 离线（有正在运行的任务）", "node-offline:"+item.machineID, item.muted)
	}
}

func (sp *Super) nodeAlertViews(now time.Time) []resourceAlertView {
	sp.nodes.mu.Lock()
	defer sp.nodes.mu.Unlock()
	items := []resourceAlertView{}
	for id, st := range sp.nodes.machines {
		if !st.offline || !st.alertVisible {
			continue
		}
		label := st.machineLabel
		if label == "" {
			label = id
		}
		item := resourceAlertView{
			ID: "node:" + st.incidentID, MachineID: id, Machine: label, Kind: "node_offline",
			Severity: "danger", Summary: label + " 离线（有正在运行的任务）",
			Reason: "已离线 " + now.Sub(st.offlineAt).Round(time.Minute).String(), Since: st.offlineAt,
		}
		if now.Before(st.mutedUntil) {
			item.MutedUntil = st.mutedUntil
		}
		items = append(items, item)
	}
	return items
}

func (sp *Super) muteNodeAlert(machineID string, now time.Time) bool {
	sp.nodes.mu.Lock()
	defer sp.nodes.mu.Unlock()
	st := sp.nodes.machines[machineID]
	if st == nil || !st.offline || !st.alertVisible {
		return false
	}
	st.mutedUntil = now.Add(resourceAlertMuteDuration)
	return true
}

// forgetMachineAlerts drops every incident/alert state for an unpaired machine.
// Without this the deleted machine keeps a red offline/resource bar forever and
// its delayed surface can still fire a notification.
func (sp *Super) forgetMachineAlerts(machineID string) {
	if sp == nil || machineID == "" {
		return
	}
	sp.nodes.mu.Lock()
	delete(sp.nodes.machines, machineID)
	sp.nodes.mu.Unlock()
	sp.resGuard.mu.Lock()
	delete(sp.resGuard.machines, machineID)
	sp.resGuard.mu.Unlock()
	sp.cacheGuard.forgetMachine(machineID)
	sp.resourceAlertChanged()
}

// alertTagStillLive reports whether a paced alert notice tagged with
// "guard:<machineKey>", "node-offline:<machineID>" or
// "cache-low:<machineID>:<session>" still identifies a visible, unmuted alert.
func (sp *Super) alertTagStillLive(tag string, now time.Time) bool {
	if tag == "" {
		return true
	}
	switch {
	case strings.HasPrefix(tag, "guard:"):
		id := strings.TrimPrefix(tag, "guard:")
		if id == "hub" {
			id = ""
		}
		staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)
		sp.resGuard.mu.Lock()
		st := sp.resGuard.machines[id]
		live := st.criticalVisibleAt(now, staleTTL) && !now.Before(st.mutedUntil)
		sp.resGuard.mu.Unlock()
		return live
	case strings.HasPrefix(tag, "node-offline:"):
		id := strings.TrimPrefix(tag, "node-offline:")
		sp.nodes.mu.Lock()
		st := sp.nodes.machines[id]
		live := st != nil && st.offline && st.alertVisible && !now.Before(st.mutedUntil)
		sp.nodes.mu.Unlock()
		return live
	case strings.HasPrefix(tag, "cache-low:"):
		key, ok := parseCacheAlertTag(tag)
		if !ok {
			return false
		}
		g := &sp.cacheGuard
		g.mu.Lock()
		st := g.sessions[key]
		live := st != nil && st.alertLive() && !now.Before(st.mutedUntil)
		g.mu.Unlock()
		return live
	default:
		if live, matched := sp.smallModelAlertTagLive(tag, now); matched {
			return live
		}
		return true
	}
}

func sortResourceAlerts(items []resourceAlertView) {
	slices.SortFunc(items, func(a, b resourceAlertView) int {
		if c := strings.Compare(a.Machine, b.Machine); c != 0 {
			return c
		}
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if c := strings.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return strings.Compare(a.Summary, b.Summary)
	})
}
