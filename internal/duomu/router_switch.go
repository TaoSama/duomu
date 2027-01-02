package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"
)

type routerSelection struct {
	Kind, Machine, Alias, Model, Effort      string
	Args                                     []string
	source                                   routerLaunch
	configured                               routerSelectionSettings
	effectiveBase                            routerSelectionSettings
	fallbackGen                              uint64
	restorePrimary                           bool
	requestedAt                              time.Time
	pane, session                            string
	awaitSource, sourceOffline, sourceClosed bool
	restart, useSavedSettings, skipHandover  bool
}

type routerSelectionSettings struct {
	kind, machine, alias, model, effort string
	args                                []string
}

func routerSettings(st Settings) routerSelectionSettings {
	return routerSettingsFor(primaryRouterTarget(st))
}

func routerSettingsFor(target routerTargetRef) routerSelectionSettings {
	return routerSelectionSettings{target.Kind, target.Machine, target.Alias, target.Model, target.Effort, slices.Clone(target.Args)}
}

func (a routerSelectionSettings) equal(b routerSelectionSettings) bool {
	return a.kind == b.kind && a.machine == b.machine && a.alias == b.alias &&
		a.model == b.model && a.effort == b.effort && slices.Equal(a.args, b.args)
}

const routerSwitchWait = 10 * time.Minute

type routerSwitchRequest struct {
	Kind    string  `json:"kind"`
	Machine *string `json:"machine"`
	Confirm bool    `json:"confirm"`
	Alias   string  `json:"alias"`
	Model   string  `json:"model"`
	Effort  string  `json:"effort"`
}

func (s *Server) superSwitchAgent(w http.ResponseWriter, r *http.Request) {
	var req routerSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	kind := kinds[req.Kind]
	if kind == "" || req.Machine == nil || !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择并确认新的 Agent"})
		return
	}
	if !modelNameRe.MatchString(req.Model) || !modelNameRe.MatchString(req.Effort) ||
		(req.Alias != "" && !aliasNameRe.MatchString(req.Alias)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "启动选项无效"})
		return
	}

	sp := s.currentSuper()
	sp.mu.Lock()
	target := sp.routerSelectionLocked(req)
	sp.mu.Unlock()
	s.requestRouterSwitch(w, r.Context(), target)
}

func (s *Server) superRestartWithHandover(w http.ResponseWriter, r *http.Request) {
	sp := s.currentSuper()
	sp.mu.Lock()
	target := sp.routerRestartSelectionLocked()
	sp.mu.Unlock()
	s.requestRouterSwitch(w, r.Context(), target)
}

func (sp *Super) routerRestartSelectionLocked() routerSelection {
	cfg := routerSettings(sp.st.Settings)
	effective := routerSettingsFor(sp.effectiveRouterSettingsLocked())
	return routerSelection{
		Kind: effective.kind, Machine: effective.machine, Alias: effective.alias,
		Model: effective.model, Effort: effective.effort, Args: effective.args,
		source: sp.routerLaunchLocked(), configured: cfg, effectiveBase: effective, fallbackGen: sp.routerFallback.SwitchGen,
		restart: true, useSavedSettings: true,
	}
}

func (s *Server) requestRouterSwitch(w http.ResponseWriter, ctx context.Context, target routerSelection) {
	fail := func(status int, message string) {
		writeJSON(w, status, map[string]string{"error": message})
	}
	sp := s.currentSuper()
	if err := s.validateRouterSelection(ctx, target); err != nil {
		fail(http.StatusBadRequest, err.Error())
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, tickListWait)
	list, answered, err := s.herdr.AgentsListed(listCtx, target.source.Machine, target.Machine)
	cancel()
	if err != nil || !answered[target.Machine] {
		fail(http.StatusServiceUnavailable, "目标电脑未响应，请检查设备连接")
		return
	}
	target.awaitSource = !answered[target.source.Machine]
	if !target.awaitSource && sp.routerCwd(target.source.Machine) == "" {
		fail(http.StatusServiceUnavailable, "暂时无法确认 Duomu 的运行状态，请先检查设备连接")
		return
	}
	a, alive := sp.byName(list)[routerName]
	sp.mu.Lock()
	defer sp.mu.Unlock()
	idle := a.Status == "idle" || a.Status == "done"
	target.skipHandover = alive && sp.skipRouterHandoverLocked(a)
	same := alive && !target.restart && kinds[a.Kind] == kinds[target.Kind] && sp.sameRouterSelectionLocked(target)
	if same && target.matchesSaved() && !sp.isFallbackExhaustedLocked() {
		target.restart, target.useSavedSettings = true, true
	}
	sourceAlive := alive
	recovering := sp.routerStartupCancelled || sp.routerRecoveryRetryableLocked()
	switch {
	case sp.routerBusySendingLocked() || sp.handover != nil || sp.routerRestarting || sp.routerLaunching || sp.dream != nil || sp.st.Settings.Paused:
		fail(http.StatusConflict, "Duomu 正在启动、交接或已暂停，请恢复或稍后再试")
		return
	case sp.closingRetiredRouters[target.Machine] != nil:
		fail(http.StatusConflict, "Duomu 正在清理目标电脑上的原会话，请稍后再试")
		return
	case !sp.routerSwitchSourceLocked(target):
		fail(http.StatusConflict, "启动设置已变更，请重试")
		return
	case !recovering && (sp.routerFallback.CascadeProbe || (sp.routerFallback.Intent != nil && sp.routerFallback.Intent.State != coldSwitchAwaitingReceipt)):
		fail(http.StatusConflict, "Duomu 正在切换通道，请稍后再试")
		return
	case recovering && (sp.routerFallback.PendingTail != nil || sp.routerFallback.CascadeProbe || (sp.routerFallback.Intent != nil && sp.routerFallback.Intent.State != coldSwitchAwaitingReceipt)):
		if sp.routerFallback.PendingTail != nil || alive || target.awaitSource {
			if err := sp.planRouterPrimaryRecoveryLocked(sp.routerSelectionSettingsLocked(target), a.Pane, a.Session); err != nil {
				fail(http.StatusInternalServerError, err.Error())
				return
			}
			sp.clearRouterStartupCancelledLocked()
			sp.wakeRouterLoop()
			writeJSON(w, http.StatusAccepted, map[string]bool{"handover": false, "waiting": false})
			return
		}
		if err := sp.commitRouterFallbackLocked(sp.routerFallback.cleared()); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		if err := sp.clearRouterRejectedLocked(); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		sp.routerSwitch = nil
		if err := sp.selectAgentLocked(target); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		sp.clearRouterStartupCancelledLocked()
		sp.routerLaunchAt = time.Time{}
		sp.ensureRouterLocked(true, false)
		writeJSON(w, http.StatusAccepted, map[string]bool{"handover": false, "waiting": false})
		return
	case sp.isFallbackExhaustedLocked():
		if target.restart && !recovering {
			fail(http.StatusConflict, "主会话所有可用通道已耗尽，请先切换或恢复通道")
			return
		}
		settings := sp.routerSelectionSettingsLocked(target)
		var planErr error
		if recovering {
			planErr = sp.planRouterPrimaryRecoveryLocked(settings, a.Pane, a.Session)
		} else {
			planErr = sp.planRouterPrimarySettingsLocked(settings, a.Pane, a.Session)
		}
		if planErr != nil {
			fail(http.StatusInternalServerError, planErr.Error())
			return
		}
		sp.clearRouterStartupCancelledLocked()
		sp.wakeRouterLoop()
		writeJSON(w, http.StatusAccepted, map[string]bool{"handover": false, "waiting": false})
		return
	case same && !target.useSavedSettings:
		fail(http.StatusConflict, "有已保存的启动设置尚未生效。请点「重启后生效」，或明确选择不同的启动配置。")
		return
	case target.awaitSource || alive || (target.source.Machine != "" && target.source.Machine != target.Machine):
		if cur := sp.routerSwitch; cur != nil && cur.sameRequest(target) && sp.routerSwitchSourceLocked(*cur) {
			switch {
			case cur.sourceClosed:
				sourceAlive = false
				target.awaitSource = false
				target.skipHandover = true
			case target.awaitSource:
				sourceOffline := sp.routerSourceOfflineLocked(cur.source.Machine)
				sourceAlive = !cur.awaitSource && cur.pane != "" && !sourceOffline
				target.awaitSource = cur.awaitSource || sourceOffline
				target.skipHandover = cur.skipHandover || sourceOffline
			case cur.awaitSource:
				cur.awaitSource = false
				cur.pane, cur.session = a.Pane, a.Session
				cur.skipHandover = cur.skipHandover || target.skipHandover
				target.skipHandover = cur.skipHandover
			case cur.pane == a.Pane && (cur.session == a.Session || cur.session == ""):
				if cur.session == "" && a.Session != "" {
					cur.session = a.Session
				}
				cur.skipHandover = cur.skipHandover || target.skipHandover
				target.skipHandover = cur.skipHandover
			case !alive:
				sourceAlive = false
			default:
				target.pane, target.session, target.requestedAt = a.Pane, a.Session, cur.requestedAt
				sp.routerSwitch = &target
				sp.clearRouterStartupCancelledLocked()
				sp.changed()
			}
		} else {
			if cur := sp.routerSwitch; cur != nil && cur.sourceClosed {
				target.sourceClosed = true
			}
			target.pane, target.session, target.requestedAt = a.Pane, a.Session, time.Now()
			sp.routerSwitch = &target
			sp.clearRouterStartupCancelledLocked()
			sp.changed()
		}
	default:
		if !target.useSavedSettings && sp.routerFallback.PendingTail != nil {
			if err := sp.planRouterPrimarySettingsLocked(sp.routerSelectionSettingsLocked(target), "", ""); err != nil {
				fail(http.StatusInternalServerError, err.Error())
				return
			}
			sp.clearRouterStartupCancelledLocked()
			sp.wakeRouterLoop()
			writeJSON(w, http.StatusAccepted, map[string]bool{"handover": false, "waiting": false})
			return
		}
		if err := sp.clearRouterRejectedLocked(); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		sp.routerSwitch = nil
		if err := sp.selectAgentLocked(target); err != nil {
			fail(http.StatusInternalServerError, err.Error())
			return
		}
		sp.clearRouterStartupCancelledLocked()
		sp.routerLaunchAt = time.Time{}
		sp.ensureRouterLocked(true, false)
	}
	handover := (sourceAlive && !target.skipHandover) || (target.awaitSource && !sp.routerSourceOfflineLocked(target.source.Machine))
	writeJSON(w, http.StatusAccepted, map[string]bool{
		"handover": handover,
		"waiting":  handover && sourceAlive && (!idle || sp.hasActiveRouterTurnLocked()),
	})
}

func (sp *Super) skipRouterHandoverLocked(a liveAgent) bool {
	return (sp.hasActiveRouterTurnLocked() && (sp.routerTurn.Failed || len(sp.routerTurn.Rejected) > 0)) || sp.routerProblem == routerStalledProblem ||
		((a.Status == "idle" || a.Status == "done" || a.Status == "blocked") && a.Session == "")
}

// A connected node gets the same grace as a missing worker. The hub's
// local herdr has no tunnel state, so it also uses the unanswered clock.
func (sp *Super) routerSourceOfflineLocked(machine string) bool {
	m, err := sp.s.herdr.machine(machine)
	if err != nil {
		return true
	}
	since, waiting := sp.unanswered[machine]
	return waiting && time.Since(since) >= awayGrace && time.Since(m.Since) >= awayGrace
}

func (s *Server) validateRouterSelection(ctx context.Context, target routerSelection) error {
	kind := kinds[target.Kind]
	if _, err := s.herdr.machine(target.Machine); err != nil {
		return fmt.Errorf("这台电脑离线，请检查设备连接")
	}
	if err := s.agentMissing(target.Machine, kind); err != nil {
		return err
	}
	if target.Alias != "" {
		_, err := s.aliasOn(ctx, target.Machine, target.Alias, kind)
		return err
	}
	return nil
}

// routerSwitchSourceLocked guards against a launch or a settings change while
// the destination was being checked.
func (sp *Super) routerSwitchSourceLocked(target routerSelection) bool {
	if target.restorePrimary && sp.routerFallback.Phase != fallbackActive && sp.routerFallback.Phase != fallbackReady {
		return false
	}
	effective := target.effectiveBase
	if effective.kind == "" {
		effective = target.configured
	}
	return target.source == sp.routerLaunchLocked() && target.fallbackGen == sp.routerFallback.SwitchGen &&
		target.configured.equal(routerSettings(sp.st.Settings)) && effective.equal(routerSettingsFor(sp.effectiveRouterSettingsLocked()))
}

func (sp *Super) routerSelectionLocked(req routerSwitchRequest) routerSelection {
	st := sp.st.Settings
	target := routerSelection{
		Kind: req.Kind, Machine: *req.Machine, Alias: req.Alias, Model: req.Model, Effort: req.Effort,
		source: sp.routerLaunchLocked(), configured: routerSettings(st),
		effectiveBase: routerSettingsFor(sp.effectiveRouterSettingsLocked()), fallbackGen: sp.routerFallback.SwitchGen,
	}
	if target.Alias != "" {
		target.Model = ""
	} else if kinds[st.RouterKind] == kinds[req.Kind] && st.RouterAlias == "" {
		target.Args = slices.Clone(st.RouterArgs)
	}
	return target
}

func (sp *Super) sameRouterSelectionLocked(target routerSelection) bool {
	run := sp.routerRunLocked()
	if run == nil {
		run = &[2]string{target.configured.model, target.configured.effort}
	}
	return target.source.Machine == target.Machine && target.source.Alias == target.Alias &&
		*run == [2]string{target.Model, target.Effort}
}

func (sp *Super) clearRouterRejectedLocked() error {
	turn := sp.routerTurn
	if turn == nil || len(turn.Rejected) == 0 {
		return nil
	}
	if !sp.saveRouterProgressLocked(turn.withoutRejected(), sp.routerFresh) {
		return errors.New("无法清理原会话的退避状态，请重试")
	}
	return nil
}

func (target routerSelection) sameRequest(other routerSelection) bool {
	if target.restart != other.restart || target.useSavedSettings != other.useSavedSettings || target.restorePrimary != other.restorePrimary {
		return false
	}
	if target.useSavedSettings {
		return true
	}
	return kinds[target.Kind] == kinds[other.Kind] &&
		target.Machine == other.Machine &&
		target.Alias == other.Alias &&
		target.Model == other.Model &&
		target.Effort == other.Effort &&
		slices.Equal(target.Args, other.Args)
}

func (target routerSelection) matchesSaved() bool {
	saved := target.configured
	return kinds[target.Kind] == kinds[saved.kind] && target.Machine == saved.machine &&
		target.Alias == saved.alias && target.Model == saved.model && target.Effort == saved.effort
}

func (sp *Super) routerSelectionSettingsLocked(target routerSelection) Settings {
	st := sp.st.Settings
	st.RouterKind, st.RouterMachine, st.RouterAlias = target.Kind, target.Machine, target.Alias
	st.RouterModel, st.RouterEffort, st.RouterArgs = target.Model, target.Effort, target.Args
	st.aliasesOwnModels()
	return st
}

func (sp *Super) selectAgentLocked(target routerSelection) error {
	switch {
	case target.restorePrimary:
		if err := sp.completeRouterPrimaryRestoreLocked(); err != nil {
			return err
		}
	case !target.useSavedSettings:
		if err := sp.commitRouterPrimarySettingsLocked(sp.routerSelectionSettingsLocked(target)); err != nil {
			return err
		}
	}
	sp.routerProblem = ""
	sp.changed()
	return nil
}

func (sp *Super) queueRouterPrimaryRestoreLocked(target routerTargetRef, pane, session string, now time.Time) error {
	if !sp.routerFallback.Active || sp.routerSwitch != nil || sp.handover != nil ||
		sp.routerLaunching || sp.routerRestarting || sp.dream != nil || sp.st.Settings.Paused {
		return errors.New("Duomu 正在启动、交接或已暂停，请恢复或稍后再试")
	}
	st := sp.st.Settings
	sp.routerSwitch = &routerSelection{
		Kind: target.Kind, Machine: target.Machine, Alias: target.Alias, Model: target.Model, Effort: target.Effort, Args: slices.Clone(target.Args),
		source: sp.routerLaunchLocked(), configured: routerSettings(st), effectiveBase: routerSettingsFor(sp.effectiveRouterSettingsLocked()),
		fallbackGen: sp.routerFallback.SwitchGen, pane: pane, session: session, requestedAt: now,
		useSavedSettings: true, restorePrimary: true,
	}
	sp.changed()
	sp.wakeRouterLoop()
	return nil
}

func (sp *Super) cancelAgentSwitchLocked(reason string) {
	action := "未切换 Agent。"
	if sp.routerSwitch != nil && sp.routerSwitch.restart {
		action = "未重启 Duomu。"
	}
	sp.handover = nil
	sp.routerSwitch = nil
	sp.addEntryLocked("event", mainThread, action+reason, "", "error")
}

// expireAgentSwitchLocked covers both the wait for a free session and the
// time spent writing memory, even when no computer answers the tick.
func (sp *Super) expireAgentSwitchLocked(now time.Time) {
	if sp.routerSwitch == nil {
		return
	}
	if sp.handover == nil {
		if sp.st.Settings.Paused {
			sp.cancelAgentSwitchLocked("已暂停投递，恢复后可重试。")
		} else if now.Sub(sp.routerSwitch.requestedAt) >= routerSwitchWait {
			sp.cancelAgentSwitchLocked("等待交接超时，可以稍后重试。")
		}
	} else if now.Sub(sp.handover.at) >= 5*time.Minute {
		sp.cancelAgentSwitchLocked("没有等到原会话完成记忆交接，请查看终端后重试。")
	}
}
