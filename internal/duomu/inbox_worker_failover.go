package duomu

import "errors"

// convLaunchPlan captures the channel/failover decision for starting a
// dedicated conversation worker while keeping inbox_worker.go focused on the
// core worker lifecycle.
type convLaunchPlan struct {
	convCh     *convChannelTarget
	autoFollow *convChannelTarget
	chosen     *convChannelTarget
	dispatch   routerTargetRef
	botRoute   larkBotRoute
}

func (sp *Super) retireConvWorkerForChannelSwitchLocked(w *Worker, c InboxConv, t *Trigger, botRoute larkBotRoute) bool {
	if w == nil || w.Ended || w.BotAgentRetiring {
		return false
	}
	if t.ConvChannel != nil {
		sp.retireBotAgentLocked(w)
		return true
	}
	if t.Alias == "" && !botRoute.profile.Enabled && sp.shouldReturnConvWorkerToDispatchLocked(w, c) {
		sp.retireBotAgentLocked(w)
		return true
	}
	return false
}

// retireOfflineConvWorkerForFailoverLocked retires an existing dedicated worker
// whose machine is disconnected when failover is configured with an online
// fallback channel (main active or backup #1), so startConvWorker can fail over
// immediately instead of parking the request in queued.
func (sp *Super) retireOfflineConvWorkerForFailoverLocked(w *Worker, c InboxConv, t *Trigger, botRoute larkBotRoute) bool {
	if w == nil || t.ConvChannel != nil || t.Alias != "" || botRoute.profile.Enabled || sp.s.herdr == nil || !sp.dedicatedOfflineFallbackEnabledLocked() {
		return false
	}
	if _, merr := sp.s.herdr.machine(w.Machine); merr == nil || !sp.convAllowsAutoFallbackLocked(c, t) {
		return false
	}
	if _, ok := sp.pickDedicatedFallbackTargetLocked(workerTargetRef(w), sp.now()); !ok {
		return false
	}
	sp.retireBotAgentLocked(w)
	return true
}

func (h *extHost) planConvWorkerLaunch(conv InboxConv, old Worker, t *Trigger, botRoute larkBotRoute, sameAlias bool) convLaunchPlan {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()

	now := h.sp.now()
	convCh := cloneConvChannelTarget(t.ConvChannel)
	dispatch, resolvedBotRoute := h.sp.convDispatchTargetLocked(conv)
	if conv.Ext == larkBotID && !botRoute.profile.Enabled && resolvedBotRoute.profile.Enabled {
		botRoute = resolvedBotRoute
	}
	if conv.Ext == larkBotID && botRoute.profile.Enabled {
		p := botRoute.profile
		kind := p.WorkerKind
		if kind == "" {
			kind = h.sp.st.Settings.WorkerKind
		}
		dispatch = normalizedConvTarget(routerTargetRef{
			Kind:    kind,
			Machine: botRoute.machine,
			Alias:   p.WorkerAlias,
			Model:   p.WorkerModel,
			Effort:  p.WorkerEffort,
		})
	}
	intended := dispatch
	if convCh == nil && sameAlias && old.Session != "" && !botRoute.profile.Enabled {
		intended = workerTargetRef(&old)
	}
	var autoFollow *convChannelTarget
	if convCh == nil && t.Alias == "" && !botRoute.profile.Enabled {
		// Priority 1: follow the dispatch channel (or an existing resumable session).
		// Skip on fresh launch if already known hard-quota limited or (when
		// failover is configured) unavailable/offline; then follow main
		// session's active channel (or backup #1 if same/unavailable).
		needFallback := h.sp.targetKnownQuotaLimitedLocked(intended, now) ||
			(h.sp.dedicatedOfflineFallbackEnabledLocked() && !h.sp.convTargetAvailableLocked(intended, now))
		if needFallback && h.sp.convAllowsAutoFallbackLocked(conv, t) {
			if dup, err := hasActiveTriggerAnswerExec(h.sp.db, conv.ID, t.ID); err == nil && !dup {
				if picked, ok := h.sp.pickDedicatedFallbackTargetLocked(intended, now); ok {
					autoFollow = &picked
					if cur := h.sp.st.trigger(t.ID); cur != nil {
						h.sp.updateDeliveryLocked([]*Trigger{cur}, nil, func(tr *Trigger) {
							tr.ConvFallbackTried = true
						})
					} else {
						t.ConvFallbackTried = true
					}
				}
			}
		}
	}
	chosen := convCh
	if chosen == nil {
		chosen = autoFollow
	}
	return convLaunchPlan{
		convCh:     convCh,
		autoFollow: autoFollow,
		chosen:     chosen,
		dispatch:   dispatch,
		botRoute:   botRoute,
	}
}

func applyConvLaunchSpec(spec *SpawnSpec, conv InboxConv, plan *convLaunchPlan, old Worker, sameAlias bool, extMachine string) routerTargetRef {
	machineSet := false
	attempted := plan.dispatch
	if conv.Ext == larkBotID {
		spec.Machine, machineSet = plan.botRoute.machine, true
		if p := plan.botRoute.profile; p.Enabled {
			spec.BotAgentLaunch = plan.botRoute.launchKey()
			spec.Kind, spec.Cwd = p.WorkerKind, p.WorkerCwd
			spec.Model, spec.Effort = p.WorkerModel, p.WorkerEffort
			spec.Alias = &p.WorkerAlias
			plan.chosen = nil
		}
	}
	if plan.chosen != nil {
		spec.Resume = ""
		spec.Machine = plan.chosen.Machine
		spec.Kind = plan.chosen.Kind
		alias := plan.chosen.Alias
		spec.Alias = &alias
		spec.Model = plan.chosen.Model
		spec.Effort = plan.chosen.Effort
		spec.FollowedFallback = plan.chosen.Followed
		spec.FallbackGen = plan.chosen.FallbackGen
		machineSet = true
		attempted = plan.chosen.targetRef()
	} else if plan.convCh == nil && sameAlias && old.Session != "" {
		spec.Resume = old.Session
		if spec.BotAgentLaunch == "" {
			spec.Machine, spec.Kind, spec.Alias = old.Machine, old.Kind, old.Alias
			machineSet = true
			attempted = workerTargetRef(&old)
		}
	}
	if !machineSet {
		spec.Machine = extMachine
	}
	return attempted
}

func (h *extHost) handleConvStartError(conv InboxConv, t *Trigger, plan convLaunchPlan, attempted routerTargetRef, err error, disconnected bool) (handled, wake bool) {
	canFallback := plan.autoFollow == nil && (plan.convCh == nil || !plan.convCh.Manual) && t.Alias == "" && !plan.botRoute.profile.Enabled
	var offline *HerdrError
	isOffline := disconnected || (errors.As(err, &offline) && offline.Code == "machine_offline")
	if isOffline {
		if canFallback && h.sp.dedicatedOfflineFallbackEnabled() &&
			h.sp.tryAutoFallbackConvLaunch(conv, t, attempted, err.Error()) {
			return true, true
		}
		return true, false
	}
	if canFallback && isConvLaunchUnavailableErr(err) &&
		h.sp.tryAutoFallbackConvLaunch(conv, t, attempted, err.Error()) {
		return true, true
	}
	return false, false
}

func (h *extHost) clearConvLaunchFailureStateLocked(w *Worker, key string, t *Trigger) {
	if t.ConvChannel != nil {
		if cur := h.sp.st.trigger(t.ID); cur != nil {
			h.sp.updateDeliveryLocked([]*Trigger{cur}, nil, func(tr *Trigger) { tr.ConvChannel = nil })
		} else {
			t.ConvChannel = nil
		}
	}
	var clearTrigs []string
	if t != nil && t.ID != "" {
		clearTrigs = append(clearTrigs, t.ID)
	}
	changed := false
	for _, prev := range h.sp.st.Workers {
		if prev == nil || prev == w || prev.Conv != key {
			continue
		}
		sameTrigger := t != nil && t.ID != "" && prev.LastFailedTrigger == t.ID
		orphanedErr := prev.LastFailedTrigger == "" && (w == nil || prev.OwnerSession == w.OwnerSession) &&
			(prev.RuntimeError || prev.LastError != "" || !prev.ResumeAt.IsZero() || prev.Resumed != 0)
		if !sameTrigger && !orphanedErr {
			continue
		}
		if prev.RuntimeError || prev.LastFailedTrigger != "" || prev.LastError != "" || !prev.ResumeAt.IsZero() || prev.Resumed != 0 {
			prev.clearResume()
			changed = true
		}
	}
	if len(clearTrigs) > 0 && h.sp.clearConvRetryEntriesLocked(clearTrigs) {
		changed = true
	}
	if changed {
		h.sp.changed()
	}
}
