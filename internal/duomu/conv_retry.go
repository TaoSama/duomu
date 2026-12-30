package duomu

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// convChannelTarget carries a single-launch channel override for a dedicated
// extension conversation (auto-fallback or manual "switch channel and retry").
type convChannelTarget struct {
	SlotID      string `json:"slot_id,omitempty"`
	Kind        string `json:"kind"`
	Machine     string `json:"machine,omitempty"`
	Alias       string `json:"alias,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Manual      bool   `json:"manual,omitempty"`
	Followed    bool   `json:"followed,omitempty"`
	FallbackGen uint64 `json:"fallback_gen,omitempty"`
}

func cloneConvChannelTarget(in *convChannelTarget) *convChannelTarget {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func (c convChannelTarget) targetRef() routerTargetRef {
	return normalizedConvTarget(routerTargetRef{
		SlotID:  c.SlotID,
		Kind:    c.Kind,
		Machine: c.Machine,
		Alias:   c.Alias,
		Model:   c.Model,
		Effort:  c.Effort,
	})
}

func normalizedConvTarget(t routerTargetRef) routerTargetRef {
	if k := kinds[t.Kind]; k != "" {
		t.Kind = k
	}
	t.Alias = strings.TrimSpace(t.Alias)
	if t.Alias != "" {
		t.Model = ""
	}
	return t
}

func dispatchConvTarget(st Settings, extMachine string) routerTargetRef {
	return normalizedConvTarget(routerTargetRef{
		Kind:    st.WorkerKind,
		Machine: extMachine,
		Alias:   st.WorkerAlias,
		Model:   st.WorkerModel,
		Effort:  st.WorkerEffort,
	})
}

// convDispatchTargetLocked is the single authoritative dispatch target resolver
// shared by snapshot display, manual channel retry API, and worker launch.
// For lark-bot conversations with an enabled bot profile, the profile's
// machine/kind/alias/model/effort win over ExtSetting.Machine and Settings.Worker*.
func (sp *Super) convDispatchTargetLocked(conv InboxConv) (routerTargetRef, larkBotRoute) {
	st := sp.st.Settings
	if sp.s == nil || sp.s.ext == nil {
		return dispatchConvTarget(st, ""), larkBotRoute{}
	}
	if conv.Ext == larkBotID {
		set := sp.s.ext.settingWithSuperLocked(larkBotID)
		route := sp.s.ext.larkBotRoute(conv, set)
		if route.profile.Enabled {
			p := route.profile
			kind := p.WorkerKind
			if kind == "" {
				kind = st.WorkerKind
			}
			return normalizedConvTarget(routerTargetRef{
				Kind:    kind,
				Machine: route.machine,
				Alias:   p.WorkerAlias,
				Model:   p.WorkerModel,
				Effort:  p.WorkerEffort,
			}), route
		}
		return dispatchConvTarget(st, route.machine), route
	}
	return dispatchConvTarget(st, sp.s.ext.convMachineWithSuperLocked(conv.Ext)), larkBotRoute{}
}

func workerTargetRef(w *Worker) routerTargetRef {
	if w == nil {
		return routerTargetRef{}
	}
	var model, effort string
	if w.Run != nil {
		model, effort = w.Run[0], w.Run[1]
	}
	if model == "" {
		model = w.Model
	}
	if effort == "" {
		effort = w.Effort
	}
	return normalizedConvTarget(routerTargetRef{
		Kind:    w.Kind,
		Machine: w.Machine,
		Alias:   workerAlias(w),
		Model:   model,
		Effort:  effort,
	})
}

// convAuthOnlyErrRe matches login/credential/permission failures (401/403)
// without matching credit/billing exhaustion so auth failures stay manual while
// hard-quota / credit exhaustion can use automatic single-shot fallback.
var convAuthOnlyErrRe = regexp.MustCompile(`(?i)(` +
	`invalid api key|no api key|missing api key|api key is invalid|credentials or api key are invalid|` +
	`(?:please\s+)?(?:run|type|use)\s+/login\b|log ?in again\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired|failed|required)\b|` +
	`not logged in|not signed in|not authenticated|authentication(?:_error| (?:required|failed|timed?\s*out))|` +
	accountVerificationPat + `|` +
	`\bunauthori[sz]ed\b|\bunauthenticated\b|\bforbidden\b|\bpermission[_\s]+denied\b|` +
	`token(?:\s+has)?\s+expired|auth_unavailable|\breauth\b|` +
	`登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|未登录|请重新登录|凭[据证]失效|鉴权失败|认证失败` +
	`)`)

var convExplicitAuthCodeRe = regexp.MustCompile(`(?i)\b(?:http(?:/\d(?:\.\d)?)?(?:\s+error)?|status(?:\s+code)?|error(?:\s+code)?|code)[\s:=]+(?:(401|403|407)\b|\((401|403|407)\))`)

// hasExplicitAuthHTTPStatus scans every HTTP status occurrence across all lines
// (not just the first code on a line) so a combined 429 + 401/403 diagnostic is
// always treated as an auth failure rather than automatic quota failover.
func hasExplicitAuthHTTPStatus(s string) bool {
	isAuthCode := func(code string) bool {
		return code == "401" || code == "403" || code == "407"
	}
	checkAll := func(text string, re *regexp.Regexp) bool {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			for i := 1; i < len(m); i++ {
				if isAuthCode(m[i]) {
					return true
				}
			}
		}
		return false
	}
	if checkAll(s, routerLabeledHTTPStatusRe) ||
		checkAll(s, routerPrefixHTTPStatusRe) ||
		checkAll(s, routerParenHTTPStatusRe) ||
		checkAll(s, convExplicitAuthCodeRe) {
		return true
	}
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if checkAll(t, routerLabeledHTTPStatusRe) || checkAll(t, routerPrefixHTTPStatusRe) {
			return true
		}
	}
	for _, entry := range routerHTTPStatusPhrases {
		if (entry.code == 401 || entry.code == 403 || entry.code == 407) && entry.re.MatchString(s) {
			return true
		}
	}
	return false
}

func isConvAuthError(msg string) bool {
	s := strings.TrimSpace(msg)
	if s == "" {
		return false
	}
	if hasExplicitAuthHTTPStatus(s) {
		return true
	}
	return convAuthOnlyErrRe.MatchString(s)
}

func isConvAutoFallbackError(msg string, kind agentStop, hardQuota bool) bool {
	if strings.TrimSpace(msg) == "" || isConvAuthError(msg) || kind == stopPayload {
		return false
	}
	class, _ := classifyRouterFailure(msg)
	return hardQuota ||
		classifyRouterQuotaError(msg) != quotaNone ||
		kind == stopQuota ||
		class == routerErrRegion ||
		routerNotInstalledErrRe.MatchString(msg) ||
		routerModelErrRe.MatchString(msg)
}

func isConvLaunchUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if isConvAuthError(msg) {
		return false
	}
	if classifyLaunch(err, "", "").Category == "unavailable" {
		return true
	}
	return routerNotInstalledErrRe.MatchString(msg) ||
		routerModelErrRe.MatchString(msg) ||
		hardQuotaLineMatches(msg)
}

func (sp *Super) targetKnownQuotaLimitedLocked(target routerTargetRef, now time.Time) bool {
	rt := sp.routerFallback
	if len(rt.Cooldowns) == 0 {
		return false
	}
	norm := normalizedConvTarget(target)
	c, ok := rt.Cooldowns[norm.key()]
	return ok && c.CooldownEnd.After(now)
}

func (sp *Super) dedicatedOfflineFallbackEnabledLocked() bool {
	return sp.st.Settings.RouterFailover.Enabled ||
		sp.routerFallback.Active ||
		len(sp.st.Settings.RouterFailover.Chain) > 0
}

func (sp *Super) dedicatedOfflineFallbackEnabled() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.dedicatedOfflineFallbackEnabledLocked()
}

func (sp *Super) convTargetAvailableLocked(target routerTargetRef, now time.Time) bool {
	norm := normalizedConvTarget(target)
	k := kinds[norm.Kind]
	if k == "" || sp.targetKnownQuotaLimitedLocked(norm, now) {
		return false
	}
	if sp.s != nil && sp.s.herdr != nil {
		m, err := sp.s.herdr.machine(norm.Machine)
		if err != nil {
			return false
		}
		if len(m.Agents) > 0 && !slices.Contains(m.Agents, k) {
			return false
		}
	}
	return true
}

// pickDedicatedFallbackTargetLocked picks a single-shot fallback target for a
// dedicated conversation without mutating sp.routerFallback:
//  1. Main session's current active channel (currentRouterTargetLocked), if it
//     differs from failed, is online, and is not in cooldown.
//  2. Otherwise, read-only borrow backup chain slot #1 (the first enabled slot).
//     If slot #1 is offline, cooled down, or same as failed, do NOT skip to #2.
func (sp *Super) pickDedicatedFallbackTargetLocked(failed routerTargetRef, now time.Time) (convChannelTarget, bool) {
	rt := sp.routerFallback
	failedNorm := normalizedConvTarget(failed)
	var activeGen uint64
	if rt.Active {
		activeGen = rt.SwitchGen
	}
	toTarget := func(t routerTargetRef) convChannelTarget {
		n := normalizedConvTarget(t)
		return convChannelTarget{
			SlotID:      n.SlotID,
			Kind:        n.Kind,
			Machine:     n.Machine,
			Alias:       n.Alias,
			Model:       n.Model,
			Effort:      n.Effort,
			Followed:    true,
			FallbackGen: activeGen,
		}
	}
	if !sp.isFallbackExhaustedLocked() {
		active := normalizedConvTarget(sp.currentRouterTargetLocked())
		if active.key() != failedNorm.key() &&
			!sp.sameRouterSinglePool(rt, failedNorm, active) &&
			sp.convTargetAvailableLocked(active, now) {
			return toTarget(active), true
		}
	}
	for _, s := range sp.st.Settings.RouterFailover.Chain {
		if !s.Enabled {
			continue
		}
		cand := normalizedConvTarget(s.target())
		if cand.key() == failedNorm.key() ||
			sp.sameRouterSinglePool(rt, failedNorm, cand) ||
			!sp.convTargetAvailableLocked(cand, now) {
			return convChannelTarget{}, false
		}
		return toTarget(cand), true
	}
	return convChannelTarget{}, false
}

// shouldReturnConvWorkerToDispatchLocked reports whether an idle dedicated
// worker spawned during an active main-session fallback should now retire so
// the conversation naturally returns to the default dispatch channel.
func (sp *Super) shouldReturnConvWorkerToDispatchLocked(w *Worker, c InboxConv) bool {
	if w == nil || w.Ended || w.BotAgentRetiring || !w.FollowedFallback || w.FallbackGen == 0 {
		return false
	}
	if sp.routerFallback.Active {
		return false
	}
	if w.ConvTrigger != "" || (w.Status != "idle" && w.Status != "done") {
		return false
	}
	if sp.s == nil || sp.s.ext == nil {
		return false
	}
	dispatch, _ := sp.convDispatchTargetLocked(c)
	return !sp.targetKnownQuotaLimitedLocked(dispatch, sp.now())
}

func (sp *Super) requeueConvTriggerLocked(t *Trigger, target convChannelTarget, markFallbackTried bool) bool {
	if t == nil {
		return false
	}
	inMem := sp.st.trigger(t.ID)
	if inMem != nil {
		t = inMem
	} else {
		sp.st.Triggers = append(sp.st.Triggers, t)
	}
	ok := sp.updateDeliveryLocked([]*Trigger{t}, nil, func(tr *Trigger) {
		tr.Status = "queued"
		tr.Targets = nil
		tr.Deliveries = nil
		tr.WaitForConvWorker = true
		tr.PendingWorking = false
		tr.RetryCount = 0
		tr.RetryAt = time.Time{}
		tr.RetryHoldUntil = time.Time{}
		if markFallbackTried {
			tr.ConvFallbackTried = true
		}
		tr.ConvRetried = true
		cp := target
		tr.ConvChannel = &cp
	})
	if !ok {
		if inMem == nil && len(sp.st.Triggers) > 0 && sp.st.Triggers[len(sp.st.Triggers)-1] == t {
			sp.st.Triggers = sp.st.Triggers[:len(sp.st.Triggers)-1]
		}
		return false
	}
	sp.changed()
	sp.wakeRouterLoop()
	return true
}

func (sp *Super) convAllowsAutoFallbackLocked(c InboxConv, t *Trigger) bool {
	if t == nil || t.ID == "" || t.Alias != "" || t.ConvFallbackTried {
		return false
	}
	if sp.s == nil || sp.s.ext == nil {
		return false
	}
	if c.Ext == larkBotID {
		route := sp.s.ext.larkBotRoute(c, sp.s.ext.settingWithSuperLocked(larkBotID))
		if route.profile.Enabled {
			return false
		}
	}
	if c.Ext == larkxID {
		if _, allowed := sp.larkDeliveryLocked(t); !allowed {
			return false
		}
	}
	return true
}

func (sp *Super) tryAutoFallbackConvLocked(w *Worker, convID string, request *Trigger, failed routerTargetRef, msg string) (*ActivityLogInput, bool) {
	if sp.s == nil || sp.s.ext == nil || request == nil || isConvAuthError(msg) {
		return nil, false
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, request) {
		return nil, false
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil || dup {
		if err == nil && dup {
			sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		}
		return nil, false
	}
	if plan := sp.ownerConfirmRetryPlanLocked(c, topicOf(request.Thread), request); plan.allSucceeded() {
		sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		return nil, false
	} else if plan.noPending() || plan.Uncertain > 0 {
		// Never auto-replay when no pending confirmed actions remain (e.g.
		// canceled/expired/mixed) or when any action has an uncertain outcome.
		return nil, false
	} else if plan.hasPartialHistory() {
		sp.trimTriggerOwnerApprovedLocked(request, plan.Pending)
	}
	target, ok := sp.pickDedicatedFallbackTargetLocked(failed, sp.now())
	if !ok {
		return nil, false
	}
	if !sp.requeueConvTriggerLocked(request, target, true) {
		return nil, false
	}
	if w != nil {
		progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
		trigID := w.ConvTrigger
		w.ConvTrigger = ""
		w.clearConvProgressState()
		w.clearResume()
		if !w.Ended {
			sp.retireBotAgentLocked(w)
		}
		sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
	}
	sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
	label := sp.s.ext.convLabel(convID)
	toLabel := routerFallbackLabel(target.targetRef())
	session := convID
	if w != nil && w.Name != "" {
		session = w.Name
	}
	return &ActivityLogInput{
		Category: "auto",
		Kind:     "conv_channel_fallback",
		Severity: "info",
		Machine:  orStr(target.Machine, "hub"),
		Session:  session,
		Summary:  fmt.Sprintf("专属会话「%s」切至 %s 重试一次", label, toLabel),
		Surfaced: "仅留痕（无需 Duomu 处理）",
		RefID:    fmt.Sprintf("conv-fallback:%s:%s", convID, request.ID),
		Detail: map[string]string{
			"source":  "专属会话自动兜底",
			"action":  "换通道新开会话并重放请求",
			"trigger": request.ID,
			"target":  toLabel,
			"raw":     clip(msg, 200),
		},
	}, true
}

func (sp *Super) tryAutoFallbackConv(w *Worker, request *Trigger, msg string) bool {
	if sp == nil || w == nil || w.Conv == "" || request == nil || sp.s == nil || sp.s.ext == nil || isConvAuthError(msg) {
		return false
	}
	_, convID, ok := channelOf(w.Thread)
	if !ok {
		return false
	}
	sp.mu.Lock()
	if cur := sp.st.Workers[w.Name]; cur != w || w.Ended || w.Stopped || w.stopping {
		sp.mu.Unlock()
		return false
	}
	act, switched := sp.tryAutoFallbackConvLocked(w, convID, request, workerTargetRef(w), msg)
	sp.mu.Unlock()
	if switched {
		sp.recordWorkerStopActivity(act)
	}
	return switched
}

func (sp *Super) tryAutoFallbackConvHardQuotaLocked(w *Worker, convTrigger, msg string) (*ActivityLogInput, bool) {
	if sp == nil || w == nil || w.Conv == "" || convTrigger == "" || sp.s == nil || sp.s.ext == nil || isConvAuthError(msg) {
		return nil, false
	}
	_, convID, ok := channelOf(w.Thread)
	if !ok {
		return nil, false
	}
	request, err := sp.deliveryTriggerLocked(convTrigger)
	if err != nil || request == nil {
		return nil, false
	}
	return sp.tryAutoFallbackConvLocked(w, convID, request, workerTargetRef(w), msg)
}

func (sp *Super) tryAutoFallbackConvLaunch(conv InboxConv, t *Trigger, failed routerTargetRef, reason string) bool {
	if sp == nil || t == nil || sp.s == nil || sp.s.ext == nil || isConvAuthError(reason) {
		return false
	}
	sp.mu.Lock()
	act, switched := sp.tryAutoFallbackConvLocked(nil, conv.ID, t, failed, reason)
	sp.mu.Unlock()
	if switched {
		sp.recordWorkerStopActivity(act)
	}
	return switched
}
