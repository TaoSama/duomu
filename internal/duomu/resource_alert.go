package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const resourceAlertMuteDuration = 2 * time.Hour

type resourceAlertView struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	Machine     string    `json:"machine"`
	Kind        string    `json:"kind"`
	Severity    string    `json:"severity"`
	Summary     string    `json:"summary"`
	Reason      string    `json:"reason,omitempty"`
	Since       time.Time `json:"since"`
	MutedUntil  time.Time `json:"muted_until,omitzero"`
	DismissID   string    `json:"dismiss_id"`
	Dismissed   bool      `json:"dismissed,omitempty"`
	EntryID     string    `json:"entry_id,omitempty"`
	ExtensionID string    `json:"extension_id,omitempty"`
}

func (st *machineResourceState) criticalVisibleAt(now time.Time, staleTTL time.Duration) bool {
	return st != nil && st.valid && !st.fetchedAt.IsZero() && now.Sub(st.fetchedAt) <= staleTTL &&
		st.level == guardLevelCritical && st.alertVisible
}

func (sp *Super) resourceAlertViews(now time.Time) []resourceAlertView {
	return sp.resourceAlertViewsCtx(context.Background(), now)
}

func (sp *Super) resourceAlertViewsCtx(ctx context.Context, now time.Time) []resourceAlertView {
	if sp == nil {
		return []resourceAlertView{}
	}
	items := []resourceAlertView{}
	staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)
	sp.resGuard.mu.Lock()
	for machineID, st := range sp.resGuard.machines {
		if !st.criticalVisibleAt(now, staleTTL) {
			continue
		}
		label := st.machineLabel
		if label == "" {
			label = orStr(machineID, "hub")
		}
		item := resourceAlertView{
			ID: "resource:" + st.incidentID, MachineID: machineID, Machine: label,
			Kind: "resource_critical", Severity: "danger", Summary: label + " 资源危险（已暂停新派活）",
			Reason: st.reason, Since: st.criticalSince,
		}
		if machineID == "" {
			item.MachineID = "hub"
		}
		if now.Before(st.mutedUntil) {
			item.MutedUntil = st.mutedUntil
		}
		items = append(items, item)
	}
	sp.resGuard.mu.Unlock()
	items = append(items, sp.nodeAlertViews(now)...)
	items = append(items, sp.cacheAlertViews(now)...)
	items = append(items, sp.smallModelAlertViews(now)...)
	if a, ok := sp.kbGenerationAlert(); ok {
		items = append(items, a)
	}
	items = append(items, sp.runtimeAlertViews(now)...)
	if sp.s != nil && sp.extHost() != nil {
		if views := sp.extHost().alertViews.Load(); views != nil {
			items = append(items, (*views)...)
		}
	}
	sortResourceAlerts(items)
	sp.applyResourceAlertDismissalsCtx(ctx, items)
	return items
}

func (sp *Super) expireResourceAlerts(now time.Time) bool {
	if sp == nil {
		return false
	}
	staleTTL := guardDur(sp.resGuard.staleTTL, guardStaleTTL)
	expired := false
	sp.resGuard.mu.Lock()
	for _, st := range sp.resGuard.machines {
		if st == nil || !st.valid || !st.alertVisible || st.fetchedAt.IsZero() || now.Sub(st.fetchedAt) <= staleTTL {
			continue
		}
		st.resetExpired()
		expired = true
	}
	sp.resGuard.mu.Unlock()
	return expired
}

func (sp *Super) resourceAlertChanged() {
	sp.mu.Lock()
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
}

func (sp *Super) resourceAlertBecameVisible(text, tag string, muted bool) {
	sp.resourceAlertBecameVisibleWithHash(text, tag, "", muted)
}

func (sp *Super) resourceAlertBecameVisibleWithHash(text, tag, hash string, muted bool) {
	sp.mu.Lock()
	if !muted && (sp.st.Settings.NotifyWebhook != "" || sp.st.Settings.NotifyLark || sp.hasPushTargets()) {
		sp.notifyBuf = append(sp.notifyBuf, notice{tone: "error", text: text, alertTag: tag, alertHash: hash})
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
}

func (sp *Super) setActivityLogSurfaced(ctx context.Context, dedupKey, surfaced string) error {
	if sp == nil || sp.db == nil || dedupKey == "" {
		return nil
	}
	_, err := sp.db.ExecContext(ctx, `UPDATE activity_logs SET surfaced=? WHERE id=(
		SELECT id FROM activity_logs WHERE dedup_key=? ORDER BY at DESC,id DESC LIMIT 1)`, surfaced, dedupKey)
	if err == nil {
		sp.activityLogChanged()
	}
	return err
}

func (s *Server) superMuteResourceAlert(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body struct {
		MachineID string `json:"machine_id"`
		Kind      string `json:"kind"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid mute request"})
		return
	}
	if body.Kind == "" {
		body.Kind = "resource_critical"
	}
	if body.Kind != "resource_critical" && body.Kind != "node_offline" && body.Kind != "cache_low" && body.Kind != smallModelAlertKind && body.Kind != smallModelTunnelAlertKind {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported alert kind"})
		return
	}
	machineID := strings.TrimSpace(body.MachineID)
	if machineID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "machine_id is required"})
		return
	}
	if machineID == "hub" {
		machineID = ""
	}
	now := curSup.now()
	if body.Kind == "node_offline" {
		if !curSup.muteNodeAlert(machineID, now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
			return
		}
	} else if body.Kind == "cache_low" {
		if !curSup.muteCacheAlerts(machineID, now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
			return
		}
	} else if body.Kind == smallModelAlertKind {
		if !curSup.muteSmallModelAlerts(now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
			return
		}
	} else if body.Kind == smallModelTunnelAlertKind {
		if !curSup.muteSmallModelTunnelAlert(machineID, now) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
			return
		}
	} else {
		sup := s.currentSuper()
		sup.resGuard.mu.Lock()
		st := sup.resGuard.machines[machineID]
		staleTTL := guardDur(sup.resGuard.staleTTL, guardStaleTTL)
		if !st.criticalVisibleAt(now, staleTTL) {
			sup.resGuard.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
			return
		}
		st.mutedUntil = now.Add(resourceAlertMuteDuration)
		sup.resGuard.mu.Unlock()
	}
	curSup.resourceAlertChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "muted_until": now.Add(resourceAlertMuteDuration)})
}
