package duomu

import (
	"encoding/json"
	"log"
	"sort"
	"sync"
	"time"
)

const (
	extUpdateTriggerAuto   = "auto"
	extUpdateTriggerManual = "manual"

	extUpdatePhaseDownload    = "downloading"
	extUpdatePhaseRestart     = "restarting"
	extUpdatePhaseHealth      = "checking"
	extUpdatePhaseDeferred    = "deferred"
	extUpdateStatusOK         = "ok"
	extUpdateStatusRolledBack = "rolled_back"
	extUpdateStatusDeferred   = "deferred"
	extUpdateStatusFailed     = "failed"

	extUpdateLogKey       = "ext_update_log"
	extUpdateBlockedKey   = "ext_auto_update_blocked"
	extAutoUpdateKey      = "ext_auto_update"
	extUpdateLogLimit     = 20
	extAutoUpdateInterval = 30
)

// ExtUpdateJob is the live, hub-local state of one update attempt.
type ExtUpdateJob struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Repo      string    `json:"repo"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to"`
	Trigger   string    `json:"trigger"`
	Phase     string    `json:"phase"`
	Reason    string    `json:"reason,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// ExtUpdateRecord is one completed install, update, deferral, or rollback.
type ExtUpdateRecord struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Repo       string    `json:"repo"`
	From       string    `json:"from,omitempty"`
	To         string    `json:"to"`
	Trigger    string    `json:"trigger"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"at"`
	RolledBack bool      `json:"rolled_back,omitempty"`
	Error      string    `json:"error,omitempty"`
}

type extAutoUpdateSettings struct {
	Enabled         bool      `json:"enabled"`
	IntervalMinutes int       `json:"interval_minutes"`
	LastCheckAt     time.Time `json:"last_check_at,omitzero"`
	LastCheckError  string    `json:"last_check_error,omitempty"`
}

type extBlockedUpdate struct {
	Version string    `json:"version"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

type extDeferredUpdate struct {
	first time.Time
	next  time.Time
}

func defaultExtAutoUpdateSettings() extAutoUpdateSettings {
	return extAutoUpdateSettings{Enabled: true, IntervalMinutes: extAutoUpdateInterval}
}

func (h *extHost) autoUpdateSettings() extAutoUpdateSettings {
	out := defaultExtAutoUpdateSettings()
	raw, err := h.store.readKV(extAutoUpdateKey)
	if err != nil {
		log.Printf("ext: read auto-update settings: %v", err)
		out.LastCheckError = err.Error()
		return out
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			log.Printf("ext: decode auto-update settings: %v", err)
			out.LastCheckError = err.Error()
		}
	}
	if out.IntervalMinutes <= 0 {
		out.IntervalMinutes = extAutoUpdateInterval
	}
	return out
}

func (h *extHost) saveAutoUpdateSettings(set extAutoUpdateSettings) error {
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	return h.store.writeKV(extAutoUpdateKey, string(b))
}

func (h *extHost) setAutoUpdateEnabled(enabled bool) error {
	set := h.autoUpdateSettings()
	set.Enabled = enabled
	if err := h.saveAutoUpdateSettings(set); err != nil {
		return err
	}
	if enabled {
		select {
		case h.autoWake <- struct{}{}:
		default:
		}
	}
	return nil
}

func (h *extHost) updateLock(id string) *sync.Mutex {
	lock, _ := h.updateLocks.LoadOrStore(id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (h *extHost) setUpdateJob(job ExtUpdateJob) {
	h.updateMu.Lock()
	if h.updateJobs == nil {
		h.updateJobs = map[string]ExtUpdateJob{}
	}
	h.updateJobs[job.ID] = job
	h.updateMu.Unlock()
}

func (h *extHost) setUpdateJobPhase(id, phase, reason string) {
	h.updateMu.Lock()
	if job, ok := h.updateJobs[id]; ok {
		job.Phase, job.Reason = phase, reason
		h.updateJobs[id] = job
	}
	h.updateMu.Unlock()
}

func (h *extHost) beginUpdateJob(id string, resetDeferral bool) {
	h.updateMu.Lock()
	delete(h.updateJobs, id)
	if resetDeferral {
		delete(h.deferredUpdates, id)
	}
	h.updateMu.Unlock()
}

func (h *extHost) finishUpdateJob(id string) {
	h.updateMu.Lock()
	delete(h.updateJobs, id)
	delete(h.deferredUpdates, id)
	h.updateMu.Unlock()
}

func (h *extHost) activeUpdateJobs() []ExtUpdateJob {
	h.updateMu.Lock()
	out := make([]ExtUpdateJob, 0, len(h.updateJobs))
	for _, job := range h.updateJobs {
		out = append(out, job)
	}
	h.updateMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

func (h *extHost) resetUpdateJobs() {
	h.updateMu.Lock()
	h.updateJobs = map[string]ExtUpdateJob{}
	h.deferredUpdates = map[string]extDeferredUpdate{}
	h.updateMu.Unlock()
}

func (h *extHost) recentUpdateRecords() []ExtUpdateRecord {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	return h.recentUpdateRecordsLocked()
}

func (h *extHost) recentUpdateRecordsLocked() []ExtUpdateRecord {
	raw, err := h.store.readKV(extUpdateLogKey)
	if err != nil {
		log.Printf("ext: read update log: %v", err)
		return []ExtUpdateRecord{}
	}
	out := []ExtUpdateRecord{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			log.Printf("ext: decode update log: %v", err)
			return []ExtUpdateRecord{}
		}
	}
	return out
}

func (h *extHost) appendUpdateRecord(rec ExtUpdateRecord) {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	items := append([]ExtUpdateRecord{rec}, h.recentUpdateRecordsLocked()...)
	if len(items) > extUpdateLogLimit {
		items = items[:extUpdateLogLimit]
	}
	b, err := json.Marshal(items)
	if err == nil {
		err = h.store.writeKV(extUpdateLogKey, string(b))
	}
	if err != nil {
		log.Printf("ext: save update log: %v", err)
	}
}

func (h *extHost) blockedUpdates() map[string]extBlockedUpdate {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	return h.blockedUpdatesLocked()
}

func (h *extHost) blockedUpdatesLocked() map[string]extBlockedUpdate {
	out := map[string]extBlockedUpdate{}
	raw, err := h.store.readKV(extUpdateBlockedKey)
	if err != nil {
		log.Printf("ext: read blocked updates: %v", err)
		return out
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			log.Printf("ext: decode blocked updates: %v", err)
		}
	}
	return out
}

func (h *extHost) updateBlocked(id, version string) bool {
	blocked, ok := h.blockedUpdates()[id]
	return ok && blocked.Version == version
}

func (h *extHost) blockUpdate(id, version, reason string) {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	items := h.blockedUpdatesLocked()
	items[id] = extBlockedUpdate{Version: version, Reason: reason, At: time.Now()}
	b, err := json.Marshal(items)
	if err == nil {
		err = h.store.writeKV(extUpdateBlockedKey, string(b))
	}
	if err != nil {
		log.Printf("ext: save blocked update: %v", err)
	}
}

func (h *extHost) clearBlockedUpdate(id string) {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	items := h.blockedUpdatesLocked()
	if _, ok := items[id]; !ok {
		return
	}
	delete(items, id)
	b, err := json.Marshal(items)
	if err == nil {
		err = h.store.writeKV(extUpdateBlockedKey, string(b))
	}
	if err != nil {
		log.Printf("ext: clear blocked update: %v", err)
	}
}

func (h *extHost) deferUpdate(id string, now time.Time) bool {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	if h.deferredUpdates == nil {
		h.deferredUpdates = map[string]extDeferredUpdate{}
	}
	d, ok := h.deferredUpdates[id]
	if !ok {
		d = extDeferredUpdate{first: now}
	}
	d.next = now.Add(extUpdateDeferRetry)
	h.deferredUpdates[id] = d
	return !ok
}

func (h *extHost) hasDeferredUpdates() bool {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	return len(h.deferredUpdates) > 0
}

func (h *extHost) updateDue(id string, now time.Time, fullSweep bool) bool {
	h.updateMu.Lock()
	defer h.updateMu.Unlock()
	d, ok := h.deferredUpdates[id]
	if !ok {
		return fullSweep
	}
	if now.Sub(d.first) >= extUpdateDeferLimit {
		delete(h.deferredUpdates, id)
		delete(h.updateJobs, id)
		return false
	}
	return !now.Before(d.next)
}

func (h *extHost) rememberActivity(id string) {
	h.lastActivity.Store(id, time.Now())
}
