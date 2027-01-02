package duomu

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
)

type kbModelSelection struct {
	Version    int64   `json:"version"`
	ProviderID string  `json:"provider_id"`
	Model      string  `json:"model"`
	Machine    *string `json:"machine,omitempty"`
}

func (s *Server) saveKBModel(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var in kbModelSelection
	if !decode(w, r, &in) {
		return
	}
	kb := s.currentSuper().kb
	if kb == nil {
		fail(w, errors.New("知识库尚未就绪"))
		return
	}
	in.ProviderID, in.Model = strings.TrimSpace(in.ProviderID), strings.TrimSpace(in.Model)
	if (in.ProviderID != "" || in.Model != "") && !kbModelAvailable(s.kbModelHost(), in.ProviderID, in.Model) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择仍在提供方列表中的模型"})
		return
	}
	if s.kbPlacement != nil {
		in.Machine = nil
	}
	if in.Machine != nil && *in.Machine != "" && *in.Machine != kb.currentSettings().Machine &&
		(s.herdr == nil || !slices.ContainsFunc(s.extMachineViews(), func(m extMachineView) bool { return m.ID == *in.Machine })) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择已配对的电脑"})
		return
	}
	if err := kb.saveModel(in); errors.Is(err, errKBSettingsConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "知识库设置已更新，请重新保存"})
		return
	} else if err != nil {
		fail(w, err)
		return
	}
	if s.kbPlacement != nil {
		s.kbPlacement.syncConfiguration(r.Context())
	}
	s.getKBSettings(w, r)
}

func (e *kbEngine) saveModel(in kbModelSelection) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.settings
	if in.Version != next.Version {
		return errKBSettingsConflict
	}
	next.Version++
	next.ProviderID, next.Model = in.ProviderID, in.Model
	if in.Machine != nil {
		next.Machine = *in.Machine
	}
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := kbPutKV(tx, kbSettingsKey, next); err != nil {
		return err
	}
	if e.status == kbStatusOn && next.ProviderID != "" {
		if _, err := tx.Exec(`UPDATE kb_jobs SET next_run_at=0
			WHERE status='pending' AND attempt=0 AND last_error=''`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	e.settings = next
	if e.cancelModel != nil {
		e.cancelModel()
	}
	return nil
}

type kbGenerationStatus struct {
	State   string `json:"state"`
	Pending int    `json:"pending"`
	Failed  int    `json:"failed"`
	LastRun int64  `json:"last_run_at"`
	kbJobDiagnostic
	WarningSince int64 `json:"warning_since,omitempty"`
}

func (e *kbEngine) generationStatus(ctx context.Context, settings kbSettings, engineStatus string) (kbGenerationStatus, error) {
	view := kbGenerationStatus{State: "paused"}
	switch {
	case engineStatus != kbStatusOn:
		return view, nil
	case settings.ProviderID == "" || settings.Model == "":
		view.State = "unbound"
		return view, nil
	case !e.hasModel(settings):
		view.State = "invalid"
		return view, nil
	}
	var running, retrying int
	var lastError string
	err := e.db.QueryRowContext(ctx, `WITH jobs AS (
		SELECT j.status, j.last_error, j.updated_at, j.rowid
		FROM kb_jobs j JOIN kb_objects o ON o.object_id=j.object_id
		WHERE o.status IN ('active','fading') AND o.sensitive=0
		AND ((o.kind IN ('chat','doc') AND o.input_hash=j.input_hash) OR (
			o.kind NOT IN ('chat','doc') AND (o.expire_at=0 OR o.expire_at>unixepoch())
			AND `+kbLatestDerivedJob+`
		))
	)
	SELECT
		COALESCE(SUM(status='pending'),0),
		COALESCE(SUM(status='running'),0),
		COALESCE(SUM(status='failed'),0),
		COALESCE(SUM(status='pending' AND last_error<>''),0),
		COALESCE(MAX(CASE WHEN status='done' THEN updated_at END),0),
		COALESCE((
			SELECT last_error FROM jobs
			WHERE status IN ('pending','running','failed') AND last_error<>''
			ORDER BY CASE WHEN substr(last_error, 1, length(?1)) = ?1
				THEN CAST(substr(last_error, length(?1)+1) AS INTEGER) ELSE 0 END DESC,
				updated_at DESC, rowid DESC
			LIMIT 1
		),'')
	FROM jobs`, kbJobDiagnosticPrefix).
		Scan(&view.Pending, &running, &view.Failed, &retrying, &view.LastRun, &lastError)
	view.kbJobDiagnostic = decodeKBJobDiagnostic(lastError)
	switch {
	case running > 0:
		view.State = "running"
	case view.Failed > 0 || retrying > 0 || err != nil:
		view.State = "error"
	case view.Pending > 0:
		view.State = "pending"
	default:
		view.State = "ready"
	}
	return view, err
}

func (s *Server) retryKBGeneration(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	kb := s.currentSuper().kb
	if s.kbPlacement != nil {
		if !kb.currentSettings().Enabled {
			writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
			return
		}
		cfg := kb.currentSettings()
		if !kbModelAvailable(s.kbModelHost(), cfg.ProviderID, cfg.Model) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "请先保存一个可用的整理模型"})
			return
		}
		if err := s.kbPlacement.retryCurrent(r.Context()); err != nil {
			kbRuntimeError(w, err)
			return
		}
		s.getKBSettings(w, r)
		return
	}
	if !kb.isOn() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
		return
	}
	cfg := kb.currentSettings()
	if !kbModelAvailable(s.kbModelHost(), cfg.ProviderID, cfg.Model) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "请先保存一个可用的整理模型"})
		return
	}
	if err := kb.ingest.retryGeneration(); err != nil {
		fail(w, err)
		return
	}
	s.getKBSettings(w, r)
}

func (s *Server) kbModelHost() *smallModelHost {
	ext := s.currentExt()
	if ext == nil {
		return nil
	}
	return ext.smallModel
}
