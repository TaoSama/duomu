package duomu

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

var errKBToggleMoving = errors.New("正在迁移知识库，请等待迁移完成后再切换开关")

func (s *Server) configureKBExtension(w http.ResponseWriter, r *http.Request, enabled *bool) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	if enabled != nil && !s.updateKBSettings(w, r, *enabled, nil) {
		return
	}
	view := s.currentExt().view(featureKB)
	writeJSON(w, http.StatusOK, map[string]any{"setting": view.Setting, "view": view})
}

// updateKBSettings is shared by the extension switch and legacy settings API.
func (s *Server) updateKBSettings(w http.ResponseWriter, r *http.Request, enabled bool, in *kbSettingsUpdate) bool {
	extHost := s.currentExt()
	sp := s.currentSuper()
	if sp.kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return false
	}
	var toggleBlocked error
	p := s.kbPlacement
	if p != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		toggleBlocked = p.lockReady(ctx)
		cancel()
		if toggleBlocked == nil && p.record.Stage != kbPlacementReady && p.record.Stage != kbPlacementInit {
			p.mu.Unlock()
			toggleBlocked = errKBOwnerMoving
		}
		if errors.Is(toggleBlocked, errKBOwnerMoving) {
			toggleBlocked = errKBToggleMoving
		} else if toggleBlocked != nil {
			kbRuntimeError(w, toggleBlocked)
			return false
		}
	}

	var persist func(kbSettings) error
	if extHost != nil && s.currentExt().manifest(featureKB) != nil {
		persist = extHost.commitKBSettings
	}
	next, turningOn, turningOff, err := sp.kb.saveSettingsUpdate(enabled, in, toggleBlocked, persist)
	if p != nil && toggleBlocked == nil {
		p.mu.Unlock()
	}
	switch {
	case errors.Is(err, errKBSettingsConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "知识库设置已更新，请重试", "kb_settings": next})
		return false
	case errors.Is(err, errKBToggleMoving):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return false
	case err != nil:
		queuedWriteError(w, err)
		return false
	}

	if p != nil {
		p.syncConfiguration(r.Context())
	}
	if turningOn || turningOff {
		if p == nil {
			sp.kb.applyEnabled()
		}
		sp.refreshKBRouterFiles()
	}
	return true
}

// Persist both documents in one transaction while the host lock serializes
// writes to ext_settings by other extensions.
func (h *extHost) commitKBSettings(next kbSettings) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.settingLocked(featureKB)
	set.Enabled = next.Enabled
	sets := h.settingsListLocked()
	found := false
	for i := range sets {
		if sets[i].ID == featureKB {
			sets[i], found = set, true
			break
		}
	}
	if !found {
		sets = append(sets, set)
	}
	tx, err := h.sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := kbPutKV(tx, kbSettingsKey, next); err != nil {
		return err
	}
	if err := kbPutKV(tx, "ext_settings", sets); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	h.sets[featureKB] = set
	return nil
}

func (h *extHost) projectKBView(v *extView) {
	if h.sp.kb == nil {
		return
	}
	settings := h.sp.kb.currentSettings()
	phase, problem, _, _ := h.sp.kb.snapshot()
	v.Setting.Enabled, v.Setting.Machine = settings.Enabled, settings.Machine
	detail := map[string]any{}
	if h.s != nil && h.s.kbPlacement != nil {
		view := h.s.kbPlacement.view.Load()
		phase, problem = view.Status, view.Owner.Error
		v.Setting.Machine = view.Machine
		if view.Stage == kbPlacementActivate && view.Previous != nil {
			v.Setting.Machine = view.Previous.Machine
		}
		if view.Target != nil {
			detail["target"] = *view.Target
		}
		if view.Error != "" {
			problem = view.Error
		}
	}
	detail["phase"] = phase
	st := &extproto.Status{Detail: detail}
	switch phase {
	case kbStatusOn:
		st.State = "ok"
	case kbStatusError, "offline":
		st.State, st.Error = "error", problem
	case kbStatusStarting, kbStatusStopping, "moving":
		st.State = "starting"
	default:
		st.State = "off"
	}
	v.Status = st
}
