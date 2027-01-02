package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"
)

var errRouterRecoveryUnavailable = errors.New("恢复选项已失效，请刷新后重试")

const routerFallbackAPI = "/api/super/router/fallback/"

func (s *Server) routerFallbackRoutes(api func(string, http.HandlerFunc)) {
	api("POST "+routerFallbackAPI+"probe-primary", s.superProbePrimaryRouter)
	api("POST "+routerFallbackAPI+"restore", s.superRestorePrimaryRouter)
	api("POST "+routerFallbackAPI+"dismiss", s.superDismissRouterFallback)
	api("POST "+routerFallbackAPI+"recover", s.superRecoverRouterFallback)
	api("POST "+routerFallbackAPI+"probe", s.superProbeRouterFallback)
}

func (s *Server) superProbePrimaryRouter(w http.ResponseWriter, r *http.Request) {
	s.respondRouterPrimaryProbe(w, r, routerProbeOnly, nil)
}

func (s *Server) superRestorePrimaryRouter(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SkipProbe bool                      `json:"skip_probe"`
		SwitchGen *uint64                   `json:"switch_gen"`
		Primary   *routerFallbackTargetView `json:"primary"`
	}
	if r.Body != nil && !decodeOptional(w, r, &req) {
		return
	}
	if req.SkipProbe {
		s.respondRouterPrimaryProbe(w, r, routerProbeRestoreSkip, &routerProbeBinding{
			SwitchGen: req.SwitchGen,
			Primary:   req.Primary,
		})
		return
	}
	s.respondRouterPrimaryProbe(w, r, routerProbeRestore, nil)
}

func (s *Server) respondRouterPrimaryProbe(w http.ResponseWriter, r *http.Request, purpose routerProbePurpose, binding *routerProbeBinding) {
	curSup := s.currentSuper()
	var result routerQuotaProbe
	var err error
	if purpose == routerProbeRestoreSkip {
		result, err = curSup.restoreRouterPrimaryDirect(r.Context(), binding)
	} else {
		result, err = curSup.runRouterPrimaryProbe(r.Context(), purpose)
	}
	if err != nil {
		status := http.StatusConflict
		if !errors.Is(err, errRouterProbeChanged) && !errors.Is(err, errRouterProbeBusy) {
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	status := http.StatusOK
	if (purpose == routerProbeRestore && result.Status == probeHealthy) ||
		purpose == routerProbeRestoreSkip {
		status = http.StatusAccepted
	}
	result.ResetAt, result.Source = time.Time{}, ""
	writeJSON(w, status, result)
}

func (s *Server) superDismissRouterFallback(w http.ResponseWriter, _ *http.Request) {
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	next := sp.routerFallback
	switch next.Phase {
	case fallbackRotated:
		next.SameAliasBannerDismiss = true
	case fallbackReady:
		next.ReadyDismissedAt = sp.now()
	default:
		writeJSON(w, http.StatusConflict, map[string]string{"error": errRouterRecoveryUnavailable.Error()})
		return
	}
	if err := sp.commitRouterFallbackLocked(next); err != nil {
		log.Printf("dismiss Router quota notice: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法保存通知状态"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) superRecoverRouterFallback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string  `json:"id"`
		EntryID   string  `json:"entry_id"`
		SwitchGen *uint64 `json:"switch_gen"`
	}
	if !decode(w, r, &req) {
		return
	}
	sp := s.currentSuper()
	if err := sp.refreshRouterProbeSource(r.Context()); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if req.SwitchGen != nil && *req.SwitchGen != sp.routerFallback.SwitchGen && req.EntryID == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": errRouterRecoveryUnavailable.Error()})
		return
	}
	var err error
	if req.EntryID != "" {
		err = sp.recoverRouterFromCardLocked(r.Context(), req.EntryID, req.ID)
	} else if sp.routerFallback.Phase == fallbackRotated {
		err = sp.recoverRouterTargetLocked(req.ID, nil)
	} else {
		err = errRouterRecoveryUnavailable
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	case errors.Is(err, errRouterRecoveryUnavailable):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		log.Printf("recover Router quota: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法安排通道切换"})
	}
}

func (sp *Super) recoverRouterFromCardLocked(ctx context.Context, entryID, optionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, _, err := sp.lookupEntryLocked(entryID)
	if err != nil {
		return err
	}
	if entry == nil || entry.Thread != mainThread || entry.Tone != toneQuotaSwitch || entry.Removed {
		return errRouterRecoveryUnavailable
	}
	if entry.SwitchChoice != "" {
		if entry.SwitchChoice == optionID {
			return nil
		}
		return errRouterRecoveryUnavailable
	}
	rt := sp.routerFallback
	if rt.Phase != fallbackExhausted || rt.RecoveryEntryID != entryID ||
		!slices.ContainsFunc(entry.SwitchOptions, func(o RouterSwitchOption) bool { return o.ID == optionID }) {
		return errRouterRecoveryUnavailable
	}
	resolved := *entry
	resolved.SwitchChoice = optionID
	return sp.recoverRouterTargetLocked(optionID, &resolved)
}

func (sp *Super) recoverRouterTargetLocked(id string, entry *Entry) error {
	rt := sp.routerFallback
	if !sp.st.Settings.RouterFailover.Enabled || sp.routerSwitch != nil || sp.handover != nil ||
		sp.dream != nil || sp.routerRestarting || sp.routerLaunching || sp.st.Settings.Paused ||
		sp.routerBusySendingLocked() || (rt.Intent != nil && rt.Intent.State != coldSwitchAwaitingReceipt) {
		return errRouterRecoveryUnavailable
	}
	target, ok := sp.routerRecoveryTargetLocked(id, sp.now())
	if !ok {
		return errRouterRecoveryUnavailable
	}
	snap, _, err := sp.routerProbeSnapshotLocked()
	if err != nil {
		return errRouterRecoveryUnavailable
	}
	next := rt.clone()
	next.clearSameAlias()
	var rows []*Entry
	if entry != nil {
		rows = append(rows, entry)
	}
	if !sp.routerStartupCancelled {
		return sp.planRouterColdSwitchLocked(next, target, false, time.Time{}, snap.ActivePane, snap.ActiveSession, rows...)
	}
	if err := sp.commitRouterColdSwitchSettingsLocked(next, target, false, time.Time{}, snap.ActivePane, snap.ActiveSession, nil, rows, nil, true); err != nil {
		return err
	}
	sp.clearRouterStartupCancelledLocked()
	return nil
}

func (s *Server) superProbeRouterFallback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Settings *Settings `json:"settings"`
	}
	if !decode(w, r, &req) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	st := cloneSettings(sp.st.Settings)
	sp.mu.Unlock()
	if req.Settings != nil {
		draft := *req.Settings
		// Drafts choose channels and models. Only reuse startup arguments that
		// were saved for the same launcher on the same computer.
		draft.RouterArgs = nil
		if draft.RouterKind == st.RouterKind && draft.RouterMachine == st.RouterMachine && draft.RouterAlias == st.RouterAlias {
			draft.RouterArgs = st.RouterArgs
		}
		for i := range draft.RouterFailover.Chain {
			slot := &draft.RouterFailover.Chain[i]
			slot.Args = nil
			for _, saved := range st.RouterFailover.Chain {
				if slot.ID == saved.ID && slot.Kind == saved.Kind && slot.Machine == saved.Machine && slot.Alias == saved.Alias {
					slot.Args = saved.Args
					break
				}
			}
		}
		st = draft
	}
	if err := st.RouterFailover.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	primary := primaryRouterTarget(st)
	if kinds[primary.Kind] == "" || !modelNameRe.MatchString(primary.Model) ||
		!modelNameRe.MatchString(primary.Effort) || (primary.Alias != "" && !aliasNameRe.MatchString(primary.Alias)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "主通道启动选项无效"})
		return
	}
	type slotProbeResult struct {
		ID string `json:"id"`
		routerQuotaProbe
	}
	out := struct {
		Primary routerQuotaProbe  `json:"primary"`
		Chain   []slotProbeResult `json:"chain"`
	}{Chain: make([]slotProbeResult, len(st.RouterFailover.Chain))}
	ctx := r.Context()
	var wg sync.WaitGroup
	wg.Go(func() { out.Primary = sp.probeRouterTarget(ctx, primary, nil) })
	for i, slot := range st.RouterFailover.Chain {
		out.Chain[i].ID = slot.ID
		if !slot.Enabled {
			out.Chain[i].Status = "disabled"
			continue
		}
		wg.Go(func() { out.Chain[i].routerQuotaProbe = sp.probeRouterTarget(ctx, slot.target(), nil) })
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}
