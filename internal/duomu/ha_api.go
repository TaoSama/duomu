package duomu

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (s *Server) haRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	peer := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.haPeerAuth(h)) }

	// User/UI HA control plane
	api("GET /api/ha/status", s.getHAStatus)
	api("POST /api/ha/warm/probe", s.probeHAWarm)
	api("POST /api/ha/warm", s.addHAWarm)
	api("PUT /api/ha/warm/active", s.setHAWarmActive)
	api("PUT /api/ha/warm/{id}", s.updateHAWarm)
	api("DELETE /api/ha/warm/{id}", s.deleteHAWarm)
	api("PUT /api/ha/grace", s.setHAGrace)
	api("POST /api/ha/health-check", s.haHealthCheck)
	api("POST /api/ha/failover", s.haFailover)
	api("PUT /api/ha/cold", s.setHACold)
	api("POST /api/ha/cold/snapshot", s.triggerHAColdSnapshot)

	// Hub-to-Hub standby replication & control endpoints (shared master token)
	peer("GET /api/ha/health", s.haPeerHealth)
	peer("GET /api/ha/sync/snapshot", s.haPeerSyncSnapshot)
	peer("POST /api/ha/sync/push", s.haPeerSyncPush)
	peer("POST /api/ha/promote", s.haPeerPromote)
	peer("POST /api/ha/demote", s.haPeerDemote)
}

func (s *Server) haPeerAuth(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		master, _ := s.identity(r)
		if !master {
			// Also allow direct Bearer check against s.token when auths is nil in tests.
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			x, y := sha256.Sum256([]byte(tok)), sha256.Sum256([]byte(s.token))
			if tok == "" || s.token == "" || subtle.ConstantTimeCompare(x[:], y[:]) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
				return
			}
		}
		h(w, r)
	})
}

func (s *Server) ensureHA() *haManager {
	if s.ha != nil {
		return s.ha
	}
	dir := s.dataDir
	if dir == "" && s.sup != nil {
		dir = s.sup.dir
	}
	s.ha = newHAManager(s, s.supDB(), dir, HAOptions{})
	return s.ha
}

func writeHAError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errHALeaseLocked), errors.Is(err, errHANeedCatchup), errors.Is(err, errHASwitchBusy):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, errHAProbeFailed):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "reachable": false})
	case errors.Is(err, errHAColdOffline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
}

func (s *Server) getHAStatus(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	if r.URL.Query().Get("refresh") == "1" {
		ha.RefreshNodeLatencies(r.Context())
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ha.Status())
}

func (s *Server) probeHAWarm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	res, err := ha.ProbeStandby(r.Context(), body.URL)
	if err != nil {
		if r.Context().Err() != nil {
			writeJSON(w, 499, map[string]any{"error": "probe cancelled", "cancelled": true})
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) addHAWarm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		Enable *bool  `json:"enable"`
	}
	if !decode(w, r, &body) {
		return
	}
	enable := true
	if body.Enable != nil {
		enable = *body.Enable
	}
	ha := s.ensureHA()
	ws, err := ha.AddWarmStandby(r.Context(), body.Name, body.URL, enable)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "standby": ws, "status": ha.Status()})
}

func (s *Server) updateHAWarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	ws, err := ha.UpdateWarmStandby(r.Context(), id, body.Name, body.URL)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "standby": ws, "status": ha.Status()})
}

func (s *Server) deleteHAWarm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ha := s.ensureHA()
	if err := ha.DeleteWarmStandby(id); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) setHAWarmActive(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if err := ha.SetActiveWarmStandby(r.Context(), body.ID); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) setHAGrace(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GraceMin int `json:"grace_min"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if err := ha.SetGraceMin(body.GraceMin); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

func (s *Server) haHealthCheck(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	st, err := ha.HealthCheck(r.Context())
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (s *Server) haFailover(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	st, err := ha.TriggerFailover(r.Context(), body.Action)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (s *Server) setHACold(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MachineID string `json:"machine_id"`
		Schedule  string `json:"schedule"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	st, err := ha.ConfigureColdBackup(body.MachineID, body.Schedule)
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (s *Server) triggerHAColdSnapshot(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	st, err := ha.TriggerColdSnapshot(r.Context())
	if err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

// ---------------------------------------------------------------- peer HA handlers

func (s *Server) haPeerHealth(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	ha.mu.RLock()
	role := ha.role
	epoch := ha.cfg.Lease.Epoch
	holder := ha.cfg.Lease.Holder
	lastSync := ha.standbySyncAt
	syncBytes := ha.standbySyncBytes
	ha.mu.RUnlock()

	lagSec := 0
	if role == "standby" && !lastSync.IsZero() {
		lagSec = max(0, int(ha.now().Sub(lastSync).Seconds()))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"name":         ha.primaryName(),
		"role":         role,
		"version":      version,
		"epoch":        epoch,
		"lease_holder": holder,
		"sync_lag_sec": lagSec,
		"last_sync_at": lastSync,
		"db_bytes":     syncBytes,
		"ready":        true,
	})
}

func (s *Server) haPeerSyncSnapshot(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	data, err := ha.buildConsistentDBSnapshot(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	ha.mu.RLock()
	epoch := ha.cfg.Lease.Epoch
	ha.mu.RUnlock()
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Duomu-HA-Epoch", strconv.FormatUint(epoch, 10))
	w.Header().Set("X-Duomu-HA-SHA256", hex.EncodeToString(sum[:]))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) haPeerSyncPush(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ep, _ := strconv.ParseUint(r.Header.Get("X-Duomu-HA-Epoch"), 10, 64)
	wantSHA := r.Header.Get("X-Duomu-HA-SHA256")
	n, err := ha.ReceiveSyncSnapshot(r.Context(), ep, wantSHA, data)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size_bytes": n, "sync_lag_sec": 0})
}

func (s *Server) haPeerPromote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Epoch     uint64 `json:"epoch"`
		Holder    string `json:"holder"`
		HolderURL string `json:"holder_url"`
	}
	_ = decode(w, r, &body)
	ha := s.ensureHA()
	lease, err := ha.PromoteLocal(body.Epoch, body.Holder, body.HolderURL)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "primary", "lease": lease})
}

func (s *Server) haPeerDemote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Epoch  uint64 `json:"epoch"`
		Holder string `json:"holder"`
	}
	_ = decode(w, r, &body)
	ha := s.ensureHA()
	lease, err := ha.DemoteLocal(body.Epoch, body.Holder)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "standby", "lease": lease})
}

// ---------------------------------------------------------------- node HA handlers

func (s *Server) nodePing(w http.ResponseWriter, r *http.Request) {
	home := s.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"free_gb": diskFreeGB(home),
	})
}

func (s *Server) nodeHAColdSnapshot(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<20))
	if err != nil || len(data) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid snapshot body"})
		return
	}
	wantSHA := strings.TrimSpace(r.Header.Get("X-Duomu-HA-SHA256"))
	if wantSHA != "" {
		got := sha256.Sum256(data)
		if !strings.EqualFold(hex.EncodeToString(got[:]), wantSHA) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "snapshot checksum mismatch"})
			return
		}
	}
	home := s.home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	backupRoot := filepath.Join(home, haColdBackupDirName)
	target, err := resolveSafeSubpath(backupRoot, "herd.db")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if err := verifySQLiteQuickCheck(r.Context(), tmp); err != nil {
		_ = os.Remove(tmp)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	metaPath, err := resolveSafeSubpath(backupRoot, "manifest.json")
	if err == nil {
		meta, _ := json.MarshalIndent(map[string]any{
			"primary":    r.Header.Get("X-Duomu-HA-Primary"),
			"size_bytes": len(data),
			"sha256":     wantSHA,
		}, "", "  ")
		_ = os.WriteFile(metaPath, meta, 0o600)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"path":       target,
		"size_bytes": int64(len(data)),
		"free_gb":    diskFreeGB(home),
	})
}
