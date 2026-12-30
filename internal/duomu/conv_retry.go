package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// convChannelTarget carries a single-launch channel override for a dedicated
// extension conversation (auto-fallback or manual "switch channel and retry").
type convChannelTarget struct {
	SlotID       string `json:"slot_id,omitempty"`
	Kind         string `json:"kind"`
	Machine      string `json:"machine,omitempty"`
	Alias        string `json:"alias,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Manual       bool   `json:"manual,omitempty"`
	Followed     bool   `json:"followed,omitempty"`
	FromDispatch bool   `json:"from_dispatch,omitempty"`
	FallbackGen  uint64 `json:"fallback_gen,omitempty"`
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

func (sp *Super) isConvAutoFallbackErrorLocked(msg string, kind agentStop, hardQuota bool) bool {
	if isConvAutoFallbackError(msg, kind, hardQuota) {
		return true
	}
	// When dispatch fallback is explicitly configured, any non-auth,
	// non-payload runtime error after transient retries may auto-switch.
	if sp != nil && sp.dispatchFailoverConfiguredLocked() &&
		strings.TrimSpace(msg) != "" && !isConvAuthError(msg) && kind != stopPayload {
		return true
	}
	return false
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
	if errors.Is(err, errAliasMissing) {
		return true
	}
	msg := err.Error()
	if isConvAuthError(msg) {
		return false
	}
	if strings.Contains(msg, "读不到这台电脑的 alias") || strings.Contains(msg, "太旧，读不了 alias") {
		return true
	}
	if classifyLaunch(err, "", "").Category == "unavailable" {
		return true
	}
	return routerNotInstalledErrRe.MatchString(msg) ||
		routerModelErrRe.MatchString(msg) ||
		hardQuotaLineMatches(msg)
}

func appendTriedChannel(existing []string, target routerTargetRef) []string {
	key := normalizedConvTarget(target).key()
	if key == "" {
		return slices.Clone(existing)
	}
	if slices.Contains(existing, key) {
		return slices.Clone(existing)
	}
	out := make([]string, len(existing)+1)
	copy(out, existing)
	out[len(existing)] = key
	return out
}

func (sp *Super) targetKnownQuotaLimitedLocked(target routerTargetRef, now time.Time) bool {
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.dispatchTargetCoolingLocked(target, now)
	}
	rt := sp.routerFallback
	if len(rt.Cooldowns) == 0 {
		return false
	}
	norm := normalizedConvTarget(target)
	c, ok := rt.Cooldowns[norm.key()]
	return ok && c.CooldownEnd.After(now)
}

func (sp *Super) dedicatedOfflineFallbackEnabledLocked() bool {
	if sp.dispatchFailoverConfiguredLocked() {
		return true
	}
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
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.dispatchTargetAvailableLocked(target, now)
	}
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

func (sp *Super) convRestrictMachineLocked(c InboxConv) *string {
	if c.Ext != larkBotID || sp.s == nil || sp.s.ext == nil {
		return nil
	}
	route := sp.s.ext.larkBotRoute(c, sp.s.ext.settingWithSuperLocked(larkBotID))
	if route.profile.Enabled && route.profile.LimitToCwd {
		m := route.machine
		return &m
	}
	return nil
}

// pickDedicatedFallbackTargetLocked picks a fallback target for a dedicated
// conversation. When DispatchFailover is configured it walks DispatchFailover.Chain
// (#1 -> #2 -> #3) without touching sp.routerFallback; otherwise it preserves
// the legacy read-only borrow from main active / RouterFailover slot #1.
func (sp *Super) pickDedicatedFallbackTargetLocked(failed routerTargetRef, now time.Time) (convChannelTarget, bool) {
	return sp.pickDedicatedFallbackTargetForConvLocked(failed, nil, nil, now)
}

func (sp *Super) pickDedicatedFallbackTargetForConvLocked(failed routerTargetRef, triedKeys []string, restrictMachine *string, now time.Time) (convChannelTarget, bool) {
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.pickDispatchFallbackTargetLocked(failed, triedKeys, restrictMachine, now)
	}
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
// worker running on a fallback channel should retire so the next turn returns
// to the default dispatch channel.
func (sp *Super) shouldReturnConvWorkerToDispatchLocked(w *Worker, c InboxConv) bool {
	if w == nil || w.Ended || w.BotAgentRetiring || !w.FollowedFallback || w.FallbackGen == 0 {
		return false
	}
	if w.ConvTrigger != "" || (w.Status != "idle" && w.Status != "done") {
		return false
	}
	if sp.s == nil || sp.s.ext == nil {
		return false
	}
	dispatch, _ := sp.convDispatchTargetLocked(c)
	if sp.dispatchFailoverConfiguredLocked() {
		return sp.dispatchTargetAvailableLocked(dispatch, sp.now())
	}
	if sp.routerFallback.Active {
		return false
	}
	return !sp.targetKnownQuotaLimitedLocked(dispatch, sp.now())
}

func (sp *Super) requeueConvTriggerLocked(t *Trigger, target convChannelTarget, markFallbackTried bool) bool {
	return sp.requeueConvTriggerWithOptionsLocked(t, target, markFallbackTried, nil, "", "", false)
}

func (sp *Super) requeueConvTriggerWithTriedLocked(t *Trigger, target convChannelTarget, markFallbackTried bool, triedKeys []string) bool {
	return sp.requeueConvTriggerWithOptionsLocked(t, target, markFallbackTried, triedKeys, "", "", false)
}

func (sp *Super) requeueConvTriggerWithOptionsLocked(t *Trigger, target convChannelTarget, markFallbackTried bool, triedKeys []string, autoReason, triedLabel string, sameChannelRetry bool) bool {
	return sp.requeueConvTriggerCheckedLocked(t, target, markFallbackTried, triedKeys, autoReason, triedLabel, sameChannelRetry, nil, nil)
}

func (sp *Super) requeueConvTriggerCheckedLocked(t *Trigger, target convChannelTarget, markFallbackTried bool, triedKeys []string, autoReason, triedLabel string, sameChannelRetry bool, worker *Worker, txCheck func(*sql.Tx) error) bool {
	if t == nil {
		return false
	}
	inMem := sp.st.trigger(t.ID)
	if inMem != nil {
		t = inMem
	} else {
		sp.st.Triggers = append(sp.st.Triggers, t)
	}
	var keptApproved []ownerConfirm
	hasApproved := len(t.OwnerApproved) > 0
	if hasApproved {
		if _, convID, ok := channelOf(t.Thread); ok {
			keptApproved, _ = sp.filterPendingOwnerApprovedLocked(convID, topicOf(t.Thread), t.OwnerApproved)
		}
	}
	ok := sp.updateDeliveryStateCheckedLocked([]*Trigger{t}, nil, worker, nil, nil, txCheck, func(tr *Trigger) {
		tr.Status = "queued"
		tr.Targets = nil
		tr.Deliveries = nil
		tr.WaitForConvWorker = true
		tr.PendingWorking = false
		tr.RetryCount = 0
		tr.RetryAt = time.Time{}
		tr.RetryHoldUntil = time.Time{}
		tr.ConvAttempt++
		if hasApproved {
			tr.OwnerApproved = keptApproved
		}
		if markFallbackTried {
			tr.ConvFallbackTried = true
		}
		if len(triedKeys) > 0 {
			tr.ConvTriedChannels = slices.Clone(triedKeys)
		}
		if sameChannelRetry {
			tr.ConvNoReplyRetries++
		} else {
			tr.ConvSameChannelKey = ""
			tr.ConvSameChannelRetries = 0
		}
		if target.Manual {
			tr.ConvAutoSwitchReason = ""
			tr.ConvAutoSwitchTarget = ""
			tr.ConvManualChannel = true
		} else if autoReason != "" {
			if tr.ConvAutoSwitchReason == "" {
				tr.ConvAutoSwitchReason = autoReason
			}
			if triedLabel != "" {
				tr.ConvAutoSwitchTarget = triedLabel
				if !slices.Contains(tr.ConvTriedLabels, triedLabel) {
					tr.ConvTriedLabels = append(slices.Clone(tr.ConvTriedLabels), triedLabel)
				}
			}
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

func (sp *Super) requeueConvSameChannelLocked(t *Trigger, target convChannelTarget, sameKey string, nextAttempt int) bool {
	return sp.requeueConvSameChannelCheckedLocked(t, target, sameKey, nextAttempt, nil, nil)
}

func (sp *Super) requeueConvSameChannelCheckedLocked(t *Trigger, target convChannelTarget, sameKey string, nextAttempt int, worker *Worker, txCheck func(*sql.Tx) error) bool {
	if t == nil {
		return false
	}
	inMem := sp.st.trigger(t.ID)
	if inMem != nil {
		t = inMem
	} else {
		sp.st.Triggers = append(sp.st.Triggers, t)
	}
	var keptApproved []ownerConfirm
	hasApproved := len(t.OwnerApproved) > 0
	if hasApproved {
		if _, convID, ok := channelOf(t.Thread); ok {
			keptApproved, _ = sp.filterPendingOwnerApprovedLocked(convID, topicOf(t.Thread), t.OwnerApproved)
		}
	}
	ok := sp.updateDeliveryStateCheckedLocked([]*Trigger{t}, nil, worker, nil, nil, txCheck, func(tr *Trigger) {
		tr.Status = "queued"
		tr.Targets = nil
		tr.Deliveries = nil
		tr.WaitForConvWorker = true
		tr.PendingWorking = false
		tr.RetryCount = 0
		tr.RetryAt = time.Time{}
		tr.RetryHoldUntil = time.Time{}
		tr.ConvAttempt++
		if hasApproved {
			tr.OwnerApproved = keptApproved
		}
		tr.ConvRetried = true
		tr.ConvSameChannelKey = sameKey
		tr.ConvSameChannelRetries = nextAttempt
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
	if t == nil || t.ID == "" || t.Alias != "" {
		return false
	}
	if t.ConvManualChannel || (t.ConvChannel != nil && t.ConvChannel.Manual) {
		return false
	}
	if sp.s == nil || sp.s.ext == nil {
		return false
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	if dispatchConfigured {
		if t.ConvFallbackTried && len(t.ConvTriedChannels) == 0 {
			return false
		}
		if len(t.ConvTriedChannels) >= 1+routerFallbackMaxSlots {
			return false
		}
	} else {
		if t.ConvFallbackTried {
			return false
		}
		if c.Ext == larkBotID {
			route := sp.s.ext.larkBotRoute(c, sp.s.ext.settingWithSuperLocked(larkBotID))
			if route.profile.Enabled {
				return false
			}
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
	act, switched, _, _ := sp.tryAutoFallbackConvDetailedLocked(w, convID, request, failed, convReasonError, msg)
	return act, switched
}

func (sp *Super) tryAutoFallbackConvDetailedLocked(w *Worker, convID string, request *Trigger, failed routerTargetRef, autoReason, msg string) (*ActivityLogInput, bool, string, time.Time) {
	if sp.s == nil || sp.s.ext == nil || request == nil || isConvAuthError(msg) {
		return nil, false, "", time.Time{}
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, request) {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		return nil, false, "", time.Time{}
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil || dup {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		if err == nil && dup {
			sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		}
		return nil, false, "", time.Time{}
	}
	if plan := sp.ownerConfirmRetryPlanLocked(c, topicOf(request.Thread), request); plan.allSucceeded() {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
		return nil, false, "", time.Time{}
	} else if plan.noPending() || plan.Uncertain > 0 {
		// Never auto-replay when no pending confirmed actions remain (e.g.
		// canceled/expired/mixed) or when any action has an uncertain outcome.
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		return nil, false, "", time.Time{}
	} else if plan.hasPartialHistory() {
		sp.trimTriggerOwnerApprovedLocked(request, plan.Pending)
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	if dispatchConfigured && sp.db != nil {
		if recs, err := lookupTriggerSideEffects(sp.db, request.ID); err != nil || len(recs) > 0 {
			sp.recordDispatchQuotaCooldownLocked(failed, msg)
			return nil, false, "", time.Time{}
		}
	}
	var txCheck func(*sql.Tx) error
	if w != nil {
		txCheck = convRequeueTxCheck(convID, request.ID, request.ConvAttempt, dispatchConfigured)
	}
	failedNorm := normalizedConvTarget(failed)
	// Multi-account pool same-channel retries: retry fresh sessions on the same
	// pool channel up to SameAliasMaxRetries before cooling down and switching.
	isQuotaErr := classifyRouterQuotaError(msg) != quotaNone || hardQuotaLineMatches(msg)
	if dispatchConfigured && isQuotaErr {
		maxSame := sp.dispatchSameAliasMaxRetriesLocked(failedNorm)
		capLimit := maxSame
		if maxSame == SameAliasRetriesUnlimited {
			capLimit = SameAliasStormCap
		}
		if capLimit > 0 {
			used := 0
			if request.ConvSameChannelKey == failedNorm.key() {
				used = request.ConvSameChannelRetries
			}
			if used < capLimit {
				sameTarget := convChannelTarget{
					SlotID:      failedNorm.SlotID,
					Kind:        failedNorm.Kind,
					Machine:     failedNorm.Machine,
					Alias:       failedNorm.Alias,
					Model:       failedNorm.Model,
					Effort:      failedNorm.Effort,
					Followed:    w != nil && w.FollowedFallback,
					FallbackGen: 0,
				}
				if w != nil {
					sameTarget.FallbackGen = w.FallbackGen
				}
				if !sp.requeueConvSameChannelCheckedLocked(request, sameTarget, failedNorm.key(), used+1, nil, txCheck) {
					sp.recordDispatchQuotaCooldownLocked(failed, msg)
					return nil, false, "", time.Time{}
				}
				var stopName string
				var stopCreatedAt time.Time
				if w != nil {
					progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
					trigID := w.ConvTrigger
					w.ConvTrigger = ""
					w.ConvAttempt = 0
					w.clearConvProgressState()
					w.clearResume()
					if !w.Ended {
						stopName, stopCreatedAt = w.Name, w.CreatedAt
						sp.retireBotAgentLocked(w)
					}
					sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
				}
				sp.clearConvTriggerFailureLocked(c.convKey(topicOf(request.Thread)), request.ID)
				label := sp.s.ext.convLabel(convID)
				toLabel := routerFallbackLabel(failedNorm)
				session := convID
				if w != nil && w.Name != "" {
					session = w.Name
				}
				return &ActivityLogInput{
					Category: "auto",
					Kind:     "conv_channel_fallback",
					Severity: "info",
					Machine:  orStr(failedNorm.Machine, "hub"),
					Session:  session,
					Summary:  fmt.Sprintf("专属会话「%s」在 %s 同通道新会话重试（%d/%d）", label, toLabel, used+1, capLimit),
					Surfaced: "仅留痕（无需 Duomu 处理）",
					RefID:    fmt.Sprintf("conv-same-retry:%s:%s:%d", convID, request.ID, used+1),
					Detail: map[string]string{
						"source":  "专属会话多账号池重试",
						"action":  "同通道新开会话并重放请求",
						"trigger": request.ID,
						"target":  toLabel,
						"raw":     clip(msg, 200),
					},
				}, true, stopName, stopCreatedAt
			}
		}
	}
	sp.recordDispatchQuotaCooldownLocked(failed, msg)
	var tried []string
	var restrictMachine *string
	if dispatchConfigured {
		tried = appendTriedChannel(request.ConvTriedChannels, failed)
		restrictMachine = sp.convRestrictMachineLocked(c)
	}
	target, ok := sp.pickDedicatedFallbackTargetForConvLocked(failed, tried, restrictMachine, sp.now())
	if !ok {
		return nil, false, "", time.Time{}
	}
	slotLabel := sp.convSlotDisplayLabelLocked(target.targetRef())
	if !sp.requeueConvTriggerCheckedLocked(request, target, true, tried, autoReason, slotLabel, false, nil, txCheck) {
		return nil, false, "", time.Time{}
	}
	var stopName string
	var stopCreatedAt time.Time
	if w != nil {
		progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
		trigID := w.ConvTrigger
		w.ConvTrigger = ""
		w.ConvAttempt = 0
		w.clearConvProgressState()
		w.clearResume()
		if !w.Ended {
			stopName, stopCreatedAt = w.Name, w.CreatedAt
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
	}, true, stopName, stopCreatedAt
}

func (sp *Super) tryAutoFallbackConv(w *Worker, request *Trigger, msg string) bool {
	return sp.tryAutoFallbackConvWithReason(w, request, convReasonError, msg)
}

func (sp *Super) tryAutoFallbackConvWithReason(w *Worker, request *Trigger, autoReason, msg string) bool {
	if w == nil || request == nil {
		return false
	}
	snap := *w
	// Preserve the trigger's attempt captured before any concurrent mutation.
	snap.ConvAttempt = request.ConvAttempt
	snap.ConvTrigger = request.ID
	checkFirstToken := autoReason == convReasonFirstToken
	switched, _ := sp.tryAutoFallbackConvChecked(w, snap, request, autoReason, msg, checkFirstToken, false)
	return switched
}

// tryAutoFallbackConvChecked atomically verifies worker generation, trigger
// attempt (including 0), first-token/working constraints, and DB answer/action
// ledgers, stops the old worker before requeuing, and commits the requeue with
// an in-transaction check so concurrent state transitions never race.
func (sp *Super) tryAutoFallbackConvChecked(w *Worker, snapshot Worker, request *Trigger, autoReason, msg string, checkFirstToken, requireWorking bool) (switched bool, stateChanged bool) {
	if sp == nil || w == nil || w.Conv == "" || request == nil || sp.s == nil || sp.s.ext == nil || isConvAuthError(msg) {
		return false, false
	}
	_, convID, ok := channelOf(snapshot.Thread)
	if !ok {
		_, convID, ok = channelOf(w.Thread)
		if !ok {
			return false, false
		}
	}
	sp.mu.Lock()
	if sp.convRetryInFlight[request.ID] {
		sp.mu.Unlock()
		return false, true
	}
	if !sp.isConvTurnAttemptCurrentLocked(snapshot, w, request.ID) {
		sp.mu.Unlock()
		return false, true
	}
	cur := sp.st.Workers[snapshot.Name]
	if checkFirstToken && cur.ConvFirstTokenSeen {
		sp.mu.Unlock()
		return false, true
	}
	if requireWorking && cur.Status != "working" {
		sp.mu.Unlock()
		return false, true
	}
	liveReq, err := sp.deliveryTriggerLocked(request.ID)
	if err != nil || liveReq == nil || liveReq.ConvAttempt != snapshot.ConvAttempt {
		sp.mu.Unlock()
		return false, true
	}
	if liveReq.ConvManualChannel || (liveReq.ConvChannel != nil && liveReq.ConvChannel.Manual) {
		sp.mu.Unlock()
		return false, true
	}
	if dup, derr := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); derr != nil || dup {
		sp.mu.Unlock()
		return false, true
	}
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	if dispatchConfigured && sp.db != nil {
		if recs, rerr := lookupTriggerSideEffects(sp.db, request.ID); rerr != nil || len(recs) > 0 {
			sp.mu.Unlock()
			return false, true
		}
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, liveReq) {
		sp.recordDispatchQuotaCooldownLocked(workerTargetRef(cur), msg)
		sp.mu.Unlock()
		return false, false
	}
	// Pre-check whether a backup target or same-channel pool retry exists
	// before stopping the old worker so we do not stop on exhaustion.
	failed := workerTargetRef(cur)
	failedNorm := normalizedConvTarget(failed)
	hasCandidate := false
	isQuotaErr := classifyRouterQuotaError(msg) != quotaNone || hardQuotaLineMatches(msg)
	if dispatchConfigured && isQuotaErr {
		maxSame := sp.dispatchSameAliasMaxRetriesLocked(failedNorm)
		capLimit := maxSame
		if maxSame == SameAliasRetriesUnlimited {
			capLimit = SameAliasStormCap
		}
		used := 0
		if liveReq.ConvSameChannelKey == failedNorm.key() {
			used = liveReq.ConvSameChannelRetries
		}
		if capLimit > 0 && used < capLimit {
			hasCandidate = true
		}
	}
	if !hasCandidate {
		var tried []string
		var restrictMachine *string
		if dispatchConfigured {
			tried = appendTriedChannel(liveReq.ConvTriedChannels, failed)
			restrictMachine = sp.convRestrictMachineLocked(c)
		}
		_, hasCandidate = sp.pickDedicatedFallbackTargetForConvLocked(failed, tried, restrictMachine, sp.now())
	}
	if !hasCandidate {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
		sp.mu.Unlock()
		return false, false
	}

	ensureMap(&sp.convRetryInFlight)
	sp.convRetryInFlight[request.ID] = true
	stopName, stopCreatedAt := "", time.Time{}
	if !cur.Ended && cur.PaneID != "" {
		stopName, stopCreatedAt = cur.Name, cur.CreatedAt
		sp.retireBotAgentLocked(cur)
	}
	sp.mu.Unlock()

	if stopName != "" {
		sp.stopRetiredConvWorkerSync(stopName, stopCreatedAt, request.ID)
	}

	sp.mu.Lock()
	delete(sp.convRetryInFlight, request.ID)
	liveReq, err = sp.deliveryTriggerLocked(request.ID)
	if err != nil || liveReq == nil || liveReq.ConvAttempt != snapshot.ConvAttempt ||
		(liveReq.Status == "queued" && liveReq.WaitForConvWorker && liveReq.ConvChannel != nil) {
		sp.mu.Unlock()
		return false, true
	}
	if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); ok {
		if checkFirstToken && cur.ConvFirstTokenSeen {
			sp.mu.Unlock()
			return false, true
		}
		if cur.ConvTrigger != "" && cur.ConvTrigger != request.ID {
			sp.mu.Unlock()
			return false, true
		}
	}
	act, didSwitch, _, _ := sp.tryAutoFallbackConvDetailedLocked(w, convID, liveReq, failed, autoReason, msg)
	sp.mu.Unlock()
	if didSwitch {
		sp.recordWorkerStopActivity(act)
		return true, false
	}
	return false, false
}

func (sp *Super) trySameChannelRetryConv(w *Worker, request *Trigger) bool {
	if sp == nil || w == nil || w.Conv == "" || request == nil || sp.s == nil || sp.s.ext == nil {
		return false
	}
	_, convID, ok := channelOf(w.Thread)
	if !ok {
		return false
	}
	snap := *w
	snap.ConvAttempt = request.ConvAttempt
	snap.ConvTrigger = request.ID
	sp.mu.Lock()
	if sp.convRetryInFlight[request.ID] {
		sp.mu.Unlock()
		return false
	}
	if !sp.isConvTurnAttemptCurrentLocked(snap, w, request.ID) {
		sp.mu.Unlock()
		return false
	}
	if !sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		return false
	}
	liveReq, err := sp.deliveryTriggerLocked(request.ID)
	if err != nil || liveReq == nil || liveReq.ConvAttempt != snap.ConvAttempt || liveReq.ConvNoReplyRetries >= 1 {
		sp.mu.Unlock()
		return false
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, liveReq) {
		sp.mu.Unlock()
		return false
	}
	if dup, derr := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); derr != nil || dup {
		sp.mu.Unlock()
		return false
	}
	if sp.db != nil {
		if recs, rerr := lookupTriggerSideEffects(sp.db, request.ID); rerr != nil || len(recs) > 0 {
			sp.mu.Unlock()
			return false
		}
	}
	curTarget := workerTargetRef(w)
	if !sp.dispatchTargetAvailableLocked(curTarget, sp.now()) {
		sp.mu.Unlock()
		return false
	}
	target := convChannelTarget{
		SlotID:      curTarget.SlotID,
		Kind:        curTarget.Kind,
		Machine:     curTarget.Machine,
		Alias:       curTarget.Alias,
		Model:       curTarget.Model,
		Effort:      curTarget.Effort,
		Followed:    w.FollowedFallback,
		FallbackGen: w.FallbackGen,
	}
	ensureMap(&sp.convRetryInFlight)
	sp.convRetryInFlight[request.ID] = true
	stopName, stopCreatedAt := "", time.Time{}
	if !w.Ended && w.PaneID != "" {
		stopName, stopCreatedAt = w.Name, w.CreatedAt
		sp.retireBotAgentLocked(w)
	}
	sp.mu.Unlock()

	if stopName != "" {
		sp.stopRetiredConvWorkerSync(stopName, stopCreatedAt, request.ID)
	}

	sp.mu.Lock()
	delete(sp.convRetryInFlight, request.ID)
	liveReq, err = sp.deliveryTriggerLocked(request.ID)
	if err != nil || liveReq == nil || liveReq.ConvAttempt != snap.ConvAttempt {
		sp.mu.Unlock()
		return false
	}
	txCheck := convRequeueTxCheck(convID, request.ID, snap.ConvAttempt, true)
	if !sp.requeueConvTriggerCheckedLocked(liveReq, target, false, liveReq.ConvTriedChannels, "", "", true, nil, txCheck) {
		sp.mu.Unlock()
		return false
	}
	progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
	trigID := w.ConvTrigger
	w.ConvTrigger = ""
	w.ConvAttempt = 0
	w.clearConvProgressState()
	w.LastFailedTrigger = ""
	if !w.Ended {
		sp.retireBotAgentLocked(w)
	}
	sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
	sp.mu.Unlock()
	return true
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
	act, switched, _, _ := sp.tryAutoFallbackConvDetailedLocked(w, convID, request, workerTargetRef(w), convReasonQuota, msg)
	return act, switched
}

func (sp *Super) tryAutoFallbackConvLaunch(conv InboxConv, t *Trigger, failed routerTargetRef, reason string) bool {
	if sp == nil || t == nil || sp.s == nil || sp.s.ext == nil || isConvAuthError(reason) {
		return false
	}
	sp.mu.Lock()
	act, switched, _, _ := sp.tryAutoFallbackConvDetailedLocked(nil, conv.ID, t, failed, convReasonLaunchFailed, reason)
	sp.mu.Unlock()
	if switched {
		sp.recordWorkerStopActivity(act)
	}
	return switched
}
