package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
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

func isConvAuthError(msg string) bool {
	s := strings.TrimSpace(msg)
	if s == "" {
		return false
	}
	if code, ok := extractExplicitHTTPStatus(s); ok && (code == 401 || code == 403 || code == 407) {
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
//  2. Otherwise, the first enabled, online, non-cooled slot in
//     Settings.RouterFailover.Chain that differs from failed.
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
		if cand.key() == failedNorm.key() || sp.sameRouterSinglePool(rt, failedNorm, cand) {
			continue
		}
		if !sp.convTargetAvailableLocked(cand, now) {
			continue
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
	dispatch := dispatchConvTarget(sp.st.Settings, sp.s.ext.convMachine(c.Ext))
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
		route := sp.s.ext.larkBotRoute(c, sp.s.ext.setting(larkBotID))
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
	if sp.s == nil || sp.s.ext == nil || request == nil {
		return nil, false
	}
	c, ok := sp.s.ext.store.conv(convID)
	if !ok || !sp.convAllowsAutoFallbackLocked(c, request) {
		return nil, false
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil || dup {
		return nil, false
	}
	target, ok := sp.pickDedicatedFallbackTargetLocked(failed, sp.now())
	if !ok {
		return nil, false
	}
	if !sp.requeueConvTriggerLocked(request, target, true) {
		return nil, false
	}
	if w != nil {
		w.ConvTrigger = ""
		w.ConvStartedAt, w.ConvProgressAt = time.Time{}, time.Time{}
		w.LastFailedTrigger = ""
		if !w.Ended {
			sp.retireBotAgentLocked(w)
		}
	}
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
	if sp == nil || w == nil || w.Conv == "" || request == nil || sp.s == nil || sp.s.ext == nil {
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
	if sp == nil || w == nil || w.Conv == "" || convTrigger == "" || sp.s == nil || sp.s.ext == nil {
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
	if sp == nil || t == nil || sp.s == nil || sp.s.ext == nil {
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

func (sp *Super) resolveConvChannelLocked(conv InboxConv, extMachine, channelID string) (convChannelTarget, string, int, string) {
	st := sp.st.Settings
	dispatch := dispatchConvTarget(st, extMachine)
	var target routerTargetRef
	switch channelID {
	case "active":
		target = normalizedConvTarget(sp.currentRouterTargetLocked())
	case "primary":
		target = normalizedConvTarget(primaryRouterTarget(st))
	case "default":
		target = dispatch
	default:
		found := false
		for _, slot := range st.RouterFailover.Chain {
			if slot.Enabled && slot.ID == channelID {
				target = normalizedConvTarget(slot.target())
				found = true
				break
			}
		}
		if !found {
			return convChannelTarget{}, "", http.StatusBadRequest, "未知通道，请刷新后重试"
		}
	}
	k := kinds[target.Kind]
	if k == "" {
		return convChannelTarget{}, "", http.StatusBadRequest, "目标通道未配置有效的 Agent"
	}
	if sp.s != nil && sp.s.herdr != nil {
		m, err := sp.s.herdr.machine(target.Machine)
		if err != nil {
			return convChannelTarget{}, "", http.StatusServiceUnavailable, fmt.Sprintf("目标电脑 %s 当前离线", orStr(target.Machine, "hub"))
		}
		if len(m.Agents) > 0 && !slices.Contains(m.Agents, k) {
			return convChannelTarget{}, "", http.StatusBadRequest, fmt.Sprintf("目标电脑未安装 %s", agentLabel(k))
		}
	}
	followed := target.key() != dispatch.key()
	var fallbackGen uint64
	if followed && sp.routerFallback.Active {
		fallbackGen = sp.routerFallback.SwitchGen
	}
	out := convChannelTarget{
		SlotID:      target.SlotID,
		Kind:        target.Kind,
		Machine:     target.Machine,
		Alias:       target.Alias,
		Model:       target.Model,
		Effort:      target.Effort,
		Manual:      true,
		Followed:    followed,
		FallbackGen: fallbackGen,
	}
	return out, routerFallbackLabel(target), http.StatusOK, ""
}

func writeConvRetryError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) superConvRetryChannel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TriggerID string `json:"trigger_id"`
		Worker    string `json:"worker,omitempty"`
		ChannelID string `json:"channel_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeConvRetryError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	body.TriggerID = strings.TrimSpace(body.TriggerID)
	body.Worker = strings.TrimSpace(body.Worker)
	body.ChannelID = strings.TrimSpace(body.ChannelID)
	if body.TriggerID == "" || body.ChannelID == "" {
		writeConvRetryError(w, http.StatusBadRequest, "trigger_id and channel_id are required")
		return
	}
	sp := s.sup
	if sp == nil || s.ext == nil {
		writeConvRetryError(w, http.StatusServiceUnavailable, "extension host unavailable")
		return
	}

	sp.mu.Lock()
	trig, err := sp.deliveryTriggerLocked(body.TriggerID)
	if err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trig == nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusNotFound, "找不到对应的失败请求")
		return
	}
	extID, convID, ok := channelOf(trig.Thread)
	if !ok {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusBadRequest, "仅支持外部专属会话的请求")
		return
	}
	topic := topicOf(trig.Thread)
	conv, ok := s.ext.store.conv(convID)
	if !ok {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusNotFound, "找不到对应的外部会话")
		return
	}
	if conv.Handler != handlerAgent && !trig.WaitForConvWorker && trig.LarkRequest == nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusBadRequest, "该会话未开启专属助手")
		return
	}
	if len(trig.Deliveries) > 0 {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求正在投递中，请稍候")
		return
	}
	if conv.Ext == larkxID {
		if _, allowed := sp.larkDeliveryLocked(trig); !allowed {
			sp.mu.Unlock()
			writeConvRetryError(w, http.StatusForbidden, "飞书会话授权已变更，无法重试")
			return
		}
	}
	if conv.Ext == larkBotID {
		route := s.ext.larkBotRoute(conv, s.ext.setting(larkBotID))
		if route.profile.Enabled && body.ChannelID != "default" {
			sp.mu.Unlock()
			writeConvRetryError(w, http.StatusBadRequest, "该飞书机器人已配置独立专属通道")
			return
		}
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if dup {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求已发出或正在发送答复，无法重复重试")
		return
	}
	extMachine := s.ext.convMachine(extID)
	target, label, status, errMsg := sp.resolveConvChannelLocked(conv, extMachine, body.ChannelID)
	if status != http.StatusOK {
		sp.mu.Unlock()
		writeConvRetryError(w, status, errMsg)
		return
	}

	key := conv.convKey(topic)
	old := sp.convWorkerLocked(conv, topic)
	if old == nil && body.Worker != "" {
		if cand := sp.st.Workers[body.Worker]; cand != nil && cand.Conv == key {
			old = cand
		}
	}
	var stopName string
	var stopCreatedAt time.Time
	if old != nil {
		old.ConvTrigger = ""
		old.ConvStartedAt, old.ConvProgressAt = time.Time{}, time.Time{}
		old.LastFailedTrigger = ""
		old.RuntimeError = false
		old.LastError = ""
		if !old.Ended {
			online := s.herdr == nil
			if s.herdr != nil {
				_, merr := s.herdr.machine(old.Machine)
				online = merr == nil
			}
			if online && old.PaneID != "" {
				stopName, stopCreatedAt = old.Name, old.CreatedAt
			}
			sp.retireBotAgentLocked(old)
		} else {
			sp.changed()
		}
	}
	sp.mu.Unlock()

	if stopName != "" {
		stopCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if err := s.stopWorkerGeneration(stopCtx, stopName, true, stopCreatedAt); err != nil {
			log.Printf("conv retry %s: stop old worker %s: %v", trig.ID, stopName, err)
		}
		cancel()
	}

	sp.mu.Lock()
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if dup {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求已发出或正在发送答复，无法重复重试")
		return
	}
	reloaded, err := sp.deliveryTriggerLocked(body.TriggerID)
	if err != nil || reloaded == nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, "无法加载待重放请求")
		return
	}
	if !sp.requeueConvTriggerLocked(reloaded, target, false) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, "重放队列保存失败")
		return
	}
	sp.mu.Unlock()

	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":         true,
		"trigger_id": reloaded.ID,
		"channel":    label,
		"channel_id": body.ChannelID,
	})
}
