package duomu

import (
	"errors"
	"slices"
)

// convLaunchPlan captures the channel/failover decision for starting a
// dedicated conversation worker while keeping inbox_worker.go focused on the
// core worker lifecycle.
type convLaunchPlan struct {
	convCh             *convChannelTarget
	autoFollow         *convChannelTarget
	chosen             *convChannelTarget
	dispatch           routerTargetRef
	botRoute           larkBotRoute
	dispatchConfigured bool
	blockedErr         string
}

func (sp *Super) retireConvWorkerForChannelSwitchLocked(w *Worker, c InboxConv, t *Trigger, botRoute larkBotRoute) bool {
	if w == nil || w.Ended || w.BotAgentRetiring {
		return false
	}
	if t.ConvChannel != nil {
		if convWorkerHasLiveSessionLocked(w) {
			return false
		}
		sp.retireBotAgentLocked(w)
		return true
	}
	if t.ConvManualChannel {
		return false
	}
	if t.Alias == "" && (!botRoute.profile.Enabled || sp.dispatchFailoverConfiguredLocked()) && sp.shouldReturnConvWorkerToDispatchLocked(w, c) {
		sp.retireBotAgentLocked(w)
		return true
	}
	return false
}

// retireOfflineConvWorkerForFailoverLocked retires an existing dedicated worker
// whose machine is disconnected when failover is configured with an online
// fallback channel, so startConvWorker can fail over immediately instead of
// parking the request in queued.
func (sp *Super) retireOfflineConvWorkerForFailoverLocked(w *Worker, c InboxConv, t *Trigger, botRoute larkBotRoute) bool {
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	if w == nil || t.ConvChannel != nil || t.ConvRetried || t.ConvManualChannel || t.Alias != "" || (botRoute.profile.Enabled && !dispatchConfigured) || sp.s.herdr == nil || !sp.dedicatedOfflineFallbackEnabledLocked() {
		return false
	}
	// If the offline worker still has a live pane/workspace or active turn,
	// we cannot confirm it stopped on the disconnected machine.
	if w.PaneID != "" || w.WorkspaceID != "" || w.ConvTrigger != "" {
		return false
	}
	if _, merr := sp.s.herdr.machine(w.Machine); merr == nil || !sp.convAllowsAutoFallbackLocked(c, t) {
		return false
	}
	var tried []string
	var restrictMachine *string
	if dispatchConfigured {
		tried = appendTriedChannel(t.ConvTriedChannels, workerTargetRef(w))
		if botRoute.profile.Enabled && botRoute.profile.LimitToCwd {
			m := botRoute.machine
			restrictMachine = &m
		}
	}
	if _, ok := sp.pickDedicatedFallbackTargetForConvLocked(workerTargetRef(w), tried, restrictMachine, sp.now()); !ok {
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
	if conv.Ext == larkBotID {
		// Always refresh botRoute against the latest saved profile so tightening
		// LimitToCwd / machine / cwd while a trigger is queued is enforced before Spawn.
		if resolvedBotRoute.profile.Enabled || resolvedBotRoute.agent || !botRoute.profile.Enabled {
			botRoute = resolvedBotRoute
		}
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
	dispatchConfigured := h.sp.dispatchFailoverConfiguredLocked()
	ownAI := isOwnAIRequest(conv, t)
	var extraTried []string
	if convCh != nil {
		// Re-validate any queued ConvChannel against the latest LimitToCwd,
		// slot enabled state, full target tuple (kind/machine/alias/model/effort),
		// and (for automatic selections) cooldown/availability.
		violatesLimit := conv.Ext == larkBotID && botRoute.profile.Enabled && botRoute.profile.LimitToCwd && convCh.Machine != botRoute.machine
		slotInvalid := false
		if convCh.SlotID != "" {
			wantRef := convCh.targetRef()
			matchesChain := func(chain []RouterFallbackTarget) bool {
				for _, s := range chain {
					if !s.Enabled || s.ID != convCh.SlotID {
						continue
					}
					if normalizedConvTarget(s.target()).key() == wantRef.key() && s.Effort == wantRef.Effort {
						return true
					}
				}
				return false
			}
			if convCh.FromDispatch {
				slotInvalid = !h.sp.st.Settings.DispatchFailover.Enabled || !matchesChain(h.sp.st.Settings.DispatchFailover.Chain)
			} else {
				// An automatic pick from the main chain needs its switch still on,
				// unless the main channel is on that row itself.
				mainAllowed := convCh.Manual || h.sp.st.Settings.RouterFailover.Enabled ||
					wantRef.key() == normalizedConvTarget(h.sp.currentRouterTargetLocked()).key()
				matched := (h.sp.st.Settings.DispatchFailover.Enabled && matchesChain(h.sp.st.Settings.DispatchFailover.Chain)) ||
					(!dispatchConfigured && mainAllowed && matchesChain(h.sp.st.Settings.RouterFailover.Chain))
				slotInvalid = !matched
			}
		}
		autoUnavailable := !convCh.Manual && (h.sp.targetKnownQuotaLimitedLocked(convCh.targetRef(), now) ||
			(dispatchConfigured && !h.sp.dispatchTargetAvailableLocked(convCh.targetRef(), now)))
		if violatesLimit || slotInvalid || autoUnavailable {
			if autoUnavailable && !slotInvalid {
				extraTried = appendTriedChannel(extraTried, convCh.targetRef())
			}
			clearUpdate := func(tr *Trigger) {
				tr.ConvChannel = nil
				tr.ConvRetryWorker = nil
				tr.ConvAutoSwitched = "" // the switch it announces no longer happens
				if !convCh.Manual && slotInvalid && len(tr.ConvTriedChannels) == 0 {
					tr.ConvFallbackTried = false
				}
			}
			if cur := h.sp.st.trigger(t.ID); cur != nil {
				h.sp.updateDeliveryLocked([]*Trigger{cur}, nil, clearUpdate)
				t.ConvChannel = nil
				t.ConvRetryWorker = nil
				if !convCh.Manual && slotInvalid && len(t.ConvTriedChannels) == 0 {
					t.ConvFallbackTried = false
				}
			} else {
				clearUpdate(t)
			}
			if convCh.Manual {
				errText := "所选备用通道已停用、修改或删除，请重新选择"
				if violatesLimit {
					errText = "该飞书机器人已限制工作目录，不能切换至其他电脑"
				}
				return convLaunchPlan{
					convCh:             convCh,
					dispatch:           dispatch,
					botRoute:           botRoute,
					dispatchConfigured: dispatchConfigured,
					blockedErr:         errText,
				}
			}
			convCh = nil
		}
	}
	if ownAI && convCh != nil && !convCh.Manual && convCh.FromDispatch &&
		(h.sp.machineFullLocked(convCh.Machine) || h.sp.ownAIRestingLocked(convCh.targetRef(), now)) {
		// Since it was picked, this backup filled up or met a rate limit too.
		// Another one may do; if none does, it is still the way to go.
		if other, ok := h.sp.pickBackupForRequestLocked(conv, t, dispatch, t.ConvTriedChannels, nil, true, now); ok && !convChannelTargetEqual(other, *convCh) {
			h.sp.updateDeliveryLocked([]*Trigger{t}, nil, func(tr *Trigger) {
				tr.ConvChannel = &other
				tr.ConvAutoSwitched = routerFallbackLabel(other.targetRef())
			})
			convCh = cloneConvChannelTarget(&other)
		}
	}
	intended := dispatch
	if convCh == nil && sameAlias && old.Session != "" && !botRoute.profile.Enabled {
		intended = workerTargetRef(&old)
	}
	var autoFollow *convChannelTarget
	if convCh == nil && !t.ConvManualChannel && t.Alias == "" && (!botRoute.profile.Enabled || dispatchConfigured) {
		// Priority 1: follow the dispatch channel (or an existing resumable session).
		// Skip on fresh launch if already known hard-quota limited or (when
		// failover is configured) unavailable/offline; then fall back via
		// DispatchFailover.Chain (or legacy active/backup #1 when unconfigured).
		unusable := h.sp.targetKnownQuotaLimitedLocked(intended, now) ||
			(h.sp.dedicatedOfflineFallbackEnabledLocked() && !h.sp.convTargetAvailableLocked(intended, now))
		// A channel that only rests is left for a rested backup, not for another
		// resting one.
		needFallback := unusable || ownAI && h.sp.ownAIRestingLocked(intended, now)
		if needFallback && h.sp.convAllowsAutoFallbackLocked(conv, t) {
			if dup, err := hasActiveTriggerAnswerExec(h.sp.db, conv.ID, t.ID); err == nil && !dup {
				var tried []string
				var restrictMachine *string
				if dispatchConfigured {
					tried = appendTriedChannel(t.ConvTriedChannels, intended)
					for _, k := range extraTried {
						if k != "" && !slices.Contains(tried, k) {
							tried = append(tried, k)
						}
					}
					if conv.Ext == larkBotID && botRoute.profile.Enabled && botRoute.profile.LimitToCwd {
						m := botRoute.machine
						restrictMachine = &m
					}
				}
				if picked, ok := h.sp.pickBackupForRequestLocked(conv, t, intended, tried, restrictMachine, !unusable, now); ok {
					autoFollow = &picked
					if cur := h.sp.st.trigger(t.ID); cur != nil {
						h.sp.updateDeliveryLocked([]*Trigger{cur}, nil, func(tr *Trigger) {
							tr.ConvFallbackTried = true
							if len(tried) > 0 {
								tr.ConvTriedChannels = tried
							}
						})
					} else {
						t.ConvFallbackTried = true
						if len(tried) > 0 {
							t.ConvTriedChannels = tried
						}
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
		convCh:             convCh,
		autoFollow:         autoFollow,
		chosen:             chosen,
		dispatch:           dispatch,
		botRoute:           botRoute,
		dispatchConfigured: dispatchConfigured,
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
		spec.StrictAlias = plan.dispatchConfigured && alias != ""
		if conv.Ext == larkBotID && plan.botRoute.profile.Enabled && !plan.botRoute.profile.LimitToCwd && plan.chosen.Machine != plan.botRoute.machine {
			// Cross-machine fallback (allowed only when !LimitToCwd) cannot assume
			// the primary computer's local directory exists on the backup computer.
			spec.Cwd = ""
		}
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
	dispatchConfigured := h.sp.dispatchFailoverConfigured()
	canFallback := !t.ConvManualChannel && (plan.convCh == nil || !plan.convCh.Manual) && t.Alias == ""
	if !dispatchConfigured {
		canFallback = canFallback && plan.autoFollow == nil && !plan.botRoute.profile.Enabled
	}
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
	var retryBind *convRetryWorkerBinding
	if t != nil && (t.ConvRetried || t.ConvChannel != nil) {
		retryBind = newConvRetryWorkerBinding(w)
	}
	if t != nil && (t.ConvChannel != nil || retryBind != nil) {
		var saveWorker *Worker
		if w != nil && h.sp.st.Workers[w.Name] == w {
			saveWorker = w
		}
		if cur := h.sp.st.trigger(t.ID); cur != nil {
			if h.sp.updateDeliveryStateLocked([]*Trigger{cur}, nil, saveWorker, nil, func(tr *Trigger) {
				tr.ConvChannel = nil
				if retryBind != nil {
					tr.ConvRetryWorker = cloneConvRetryWorkerBinding(retryBind)
				}
			}) {
				t.ConvChannel = nil
				if retryBind != nil {
					t.ConvRetryWorker = cloneConvRetryWorkerBinding(retryBind)
				}
			}
		} else {
			t.ConvChannel = nil
			if retryBind != nil {
				t.ConvRetryWorker = cloneConvRetryWorkerBinding(retryBind)
			}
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
