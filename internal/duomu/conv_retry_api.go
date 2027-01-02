package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func (sp *Super) convWorkerBusyLocked(w *Worker, retryingTriggerID, thread string) bool {
	if w != nil && !w.Ended && !w.Stopped {
		if w.stopping {
			return true
		}
		if w.ConvTrigger != "" && w.ConvTrigger != retryingTriggerID {
			return true
		}
		if w.DraftTrigger != "" && w.DraftTrigger != retryingTriggerID {
			return true
		}
		if w.Background.working() && !w.RuntimeError {
			return true
		}
		if !w.RuntimeError {
			switch workerDisplayStatus(w) {
			case "working", "starting", "compacting", "waiting":
				return true
			}
		}
	}
	for _, other := range sp.st.Triggers {
		if other == nil || other.ID == retryingTriggerID || len(other.Deliveries) == 0 {
			continue
		}
		if thread != "" && other.Thread == thread {
			return true
		}
		if w != nil && !w.Ended {
			if _, delivering := other.Deliveries[w.Name]; delivering {
				return true
			}
		}
	}
	return false
}

// convBusyForRetryLocked reports whether any active or draining worker on the
// conversation (including an explicitly requested retiring worker) is currently
// running or anchored to another turn, so manual retry never interrupts it.
func (sp *Super) convBusyForRetryLocked(key, retryingTriggerID, thread string, extra ...*Worker) bool {
	if sp.convWorkerBusyLocked(nil, retryingTriggerID, thread) {
		return true
	}
	for _, w := range extra {
		if w != nil && sp.convWorkerBusyLocked(w, retryingTriggerID, thread) {
			return true
		}
	}
	for _, cand := range sp.st.Workers {
		if cand == nil || cand.Conv != key {
			continue
		}
		if sp.convWorkerBusyLocked(cand, retryingTriggerID, thread) {
			return true
		}
	}
	return false
}

func (sp *Super) resolveConvChannelLocked(dispatch routerTargetRef, channelID string, botRoute larkBotRoute) (convChannelTarget, string, int, string) {
	st := sp.st.Settings
	dispatch = normalizedConvTarget(dispatch)
	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	var target routerTargetRef
	if dispatchConfigured {
		switch channelID {
		case "default":
			target = dispatch
		default:
			found := false
			for _, slot := range st.DispatchFailover.Chain {
				if slot.Enabled && slot.ID == channelID {
					target = normalizedConvTarget(slot.target())
					found = true
					break
				}
			}
			if !found {
				return convChannelTarget{}, "", http.StatusBadRequest, "未知通道，请刷新后重试"
			}
			if botRoute.profile.Enabled && botRoute.profile.LimitToCwd && target.Machine != botRoute.machine {
				return convChannelTarget{}, "", http.StatusBadRequest, "该飞书机器人已限制工作目录，不能切换至其他电脑"
			}
		}
	} else {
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
	}
	k := kinds[target.Kind]
	if k == "" {
		return convChannelTarget{}, "", http.StatusBadRequest, "目标通道未配置有效的 Agent"
	}
	if botRoute.profile.Enabled && botRoute.profile.LimitToCwd && target.Machine != botRoute.machine {
		return convChannelTarget{}, "", http.StatusBadRequest, "该飞书机器人已限制工作目录，不能切换至其他电脑"
	}
	if dispatchConfigured && sp.aliasKnownDisabledOrMissingLocked(target) {
		return convChannelTarget{}, "", http.StatusBadRequest, "目标通道的启动别名在目标电脑上不可用"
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
	if !dispatchConfigured && followed && sp.routerFallback.Active {
		fallbackGen = sp.routerFallback.SwitchGen
	}
	out := convChannelTarget{
		SlotID:       target.SlotID,
		Kind:         target.Kind,
		Machine:      target.Machine,
		Alias:        target.Alias,
		Model:        target.Model,
		Effort:       target.Effort,
		Manual:       true,
		Followed:     followed,
		FromDispatch: dispatchConfigured && channelID != "default",
		FallbackGen:  fallbackGen,
	}
	return out, routerFallbackLabel(target), http.StatusOK, ""
}

func writeConvRetryError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// sendUnsentConvAnswer sends the answer the request already has instead of
// running it again. The failure card stays until the answer is queued.
func (s *Server) sendUnsentConvAnswer(w http.ResponseWriter, r *http.Request, worker *Worker, trig *Trigger, answer string) {
	sp := s.currentSuper()
	snapshot := Worker{}
	if worker != nil {
		sp.mu.Lock()
		snapshot = *worker
		sp.mu.Unlock()
	}
	_, err := s.currentExt().sendOutMessage(trig.Thread, answer, extproto.KindAnswer, runInfo{}, trig.ID, nil, func() runInfo {
		return sp.workerRunInfo(r.Context(), &snapshot)
	})
	switch {
	case errors.Is(err, errDuplicateTriggerReply):
		writeConvRetryError(w, http.StatusConflict, convRetryAnsweredMsg)
		return
	case err != nil:
		log.Printf("conv retry %s: send the kept answer: %v", trig.ID, err)
		sp.keepUnsentConvAnswer(trig.ID, answer)
		writeConvRetryError(w, http.StatusBadGateway, convRetryAnswerUnsentMsg)
		return
	}
	sp.keepUnsentConvAnswer(trig.ID, "")
	sp.clearWorkerConvSuccess(worker, trig.ID)
	sp.mu.Lock()
	if _, conv, ok := channelOf(trig.Thread); ok {
		sp.clearConvTriggerFailureLocked(conv, trig.ID)
	}
	sp.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "trigger_id": trig.ID, "answer_sent": true})
}

func (s *Server) superConvRetryChannel(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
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
	sp := s.currentSuper()
	if sp == nil || extHost == nil {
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
	_ = extID
	topic := topicOf(trig.Thread)
	conv, ok := extHost.store.conv(convID)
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
	key, forOwner := conv.convKey(topic), servesOwner(conv, trig)
	_, convStarting := extHost.starting.Load(key)
	if sp.convRetryInFlight[trig.ID] || convStarting || (trig.Status == "queued" && trig.WaitForConvWorker && (trig.ConvChannel != nil || sp.convRetryBindingActiveLocked(trig))) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求正在换通道重试中，请稍候")
		return
	}
	if conv.Ext == larkxID {
		if _, allowed := sp.larkDeliveryLocked(trig); !allowed {
			sp.mu.Unlock()
			writeConvRetryError(w, http.StatusForbidden, "飞书会话授权已变更，无法重试")
			return
		}
	}
	dispatch, botRoute := sp.convDispatchTargetLocked(conv)
	if conv.Ext == larkBotID && botRoute.profile.Enabled && body.ChannelID != "default" && !sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusBadRequest, "该飞书机器人已配置独立专属通道")
		return
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if dup {
		sp.clearConvTriggerFailureLocked(key, trig.ID)
		_ = sp.flushLocked()
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, convRetryAnsweredMsg)
		return
	}
	if reason, err := sp.convReplayBlockLocked(trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if reason != "" {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, reason)
		return
	}
	if plan := sp.ownerConfirmRetryPlanLocked(conv, topic, trig); plan.allSucceeded() {
		sp.clearConvTriggerFailureLocked(key, trig.ID)
		_ = sp.flushLocked()
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         convRetryAlreadyExecutedMsg,
			"confirm_items": plan.Items,
		})
		return
	} else if plan.noPending() {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         formatOwnerConfirmNoPendingMsg(plan),
			"confirm_items": plan.Items,
		})
		return
	}
	if sp.convRetryBindingOwnedLocked(trig) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求正在换通道重试中，请稍候")
		return
	}
	old := sp.convWorkerForLocked(conv, topic, forOwner)
	var reqWorker *Worker
	if body.Worker != "" {
		if cand := sp.st.Workers[body.Worker]; cand != nil && cand.Conv == key && cand.OwnerSession == forOwner {
			reqWorker = cand
			if old == nil {
				old = cand
			}
		}
	}
	if sp.convBusyForRetryLocked(key, trig.ID, trig.Thread, old, reqWorker) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该会话正在处理其他请求，请等待当前回合完成后再试")
		return
	}
	target, label, status, errMsg := sp.resolveConvChannelLocked(dispatch, body.ChannelID, botRoute)
	if status != http.StatusOK {
		sp.mu.Unlock()
		writeConvRetryError(w, status, errMsg)
		return
	}
	origTarget, attempt := target, trig.ConvAttempt
	ensureMap(&sp.convRetryInFlight)
	sp.convRetryInFlight[trig.ID] = true
	inFlightHeld := true
	releaseInFlight := func() {
		if inFlightHeld {
			sp.mu.Lock()
			delete(sp.convRetryInFlight, trig.ID)
			inFlightHeld = false
			sp.mu.Unlock()
		}
	}
	defer releaseInFlight()

	dispatchConfigured := sp.dispatchFailoverConfiguredLocked()
	needStrictAliasCheck := dispatchConfigured && target.Alias != "" && s.herdr != nil
	if needStrictAliasCheck {
		checkMachine, checkAlias, checkKind := target.Machine, target.Alias, kinds[target.Kind]
		sp.mu.Unlock()
		aliasCtx, aliasCancel := context.WithTimeout(r.Context(), aliasAskTimeout)
		_, aliasErr := s.aliasOn(aliasCtx, checkMachine, checkAlias, checkKind)
		aliasCancel()
		if aliasErr != nil {
			releaseInFlight()
			writeConvRetryError(w, http.StatusBadRequest, fmt.Sprintf("目标通道的启动别名不可用：%v", aliasErr))
			return
		}
		sp.mu.Lock()
		// Re-check latest trigger/channel state after releasing lock for alias probe.
		curTrig, curErr := sp.deliveryTriggerLocked(body.TriggerID)
		if curErr != nil || curTrig == nil || len(curTrig.Deliveries) > 0 || (curTrig.Status == "queued" && curTrig.WaitForConvWorker && (curTrig.ConvChannel != nil || sp.convRetryBindingActiveLocked(curTrig))) || sp.convRetryBindingOwnedLocked(curTrig) {
			delete(sp.convRetryInFlight, trig.ID)
			inFlightHeld = false
			sp.mu.Unlock()
			writeConvRetryError(w, http.StatusConflict, "该请求正在换通道重试中，请稍候")
			return
		}
		dispatch, botRoute = sp.convDispatchTargetLocked(conv)
		target, label, status, errMsg = sp.resolveConvChannelLocked(dispatch, body.ChannelID, botRoute)
		if status != http.StatusOK {
			delete(sp.convRetryInFlight, trig.ID)
			inFlightHeld = false
			sp.mu.Unlock()
			writeConvRetryError(w, status, errMsg)
			return
		}
		if !convChannelTargetEqual(origTarget, target) {
			delete(sp.convRetryInFlight, trig.ID)
			inFlightHeld = false
			sp.mu.Unlock()
			writeConvRetryError(w, http.StatusConflict, "所选备用通道已变更，请重新选择")
			return
		}
	}

	priorWork := false
	if old != nil || trig.ConvUnsentAnswer != "" {
		sp.mu.Unlock()
		answer, worked := sp.convTurnLeftovers(r.Context(), old, trig)
		priorWork = worked
		if answer != "" && !trig.DraftToMain { // its draft is the answer, not these words
			s.sendUnsentConvAnswer(w, r, old, trig, answer)
			return
		}
		sp.mu.Lock()
	}

	type stoppedErrBackup struct {
		name              string
		w                 *Worker
		createdAt         time.Time
		runtimeErr        bool
		lastErr           string
		lastFailedTrigger string
	}
	var oldName string
	var oldCreatedAt time.Time
	var cleanupRef, cleanupMsgID string
	if old != nil {
		oldName, oldCreatedAt = old.Name, old.CreatedAt
		if old.ConvTrigger == trig.ID {
			cleanupRef, cleanupMsgID = old.ConvProgressRef, old.ConvProgressMsgID
		}
	}
	turn, bound := sp.bindConvTurnLocked(old, trig)
	var seen Worker
	if bound {
		seen = *old
	}
	liveBeforeStop := sp.convLiveWorkersForRetryLocked(conv, topic, forOwner, old, reqWorker)
	stopTargets := make([]convRetryStopTarget, 0, len(liveBeforeStop))
	var errBackups []stoppedErrBackup
	for _, lw := range liveBeforeStop {
		if lw.ConvTrigger == trig.ID && cleanupRef == "" {
			cleanupRef, cleanupMsgID = lw.ConvProgressRef, lw.ConvProgressMsgID
		}
		if lw.LastFailedTrigger != "" {
			errBackups = append(errBackups, stoppedErrBackup{
				name:              lw.Name,
				w:                 lw,
				createdAt:         lw.CreatedAt,
				runtimeErr:        lw.RuntimeError,
				lastErr:           lw.LastError,
				lastFailedTrigger: lw.LastFailedTrigger,
			})
		}
		stopTargets = append(stopTargets, convRetryStopTarget{
			Name:      lw.Name,
			CreatedAt: lw.CreatedAt,
			PaneID:    lw.PaneID,
			Machine:   lw.Machine,
		})
	}
	sp.mu.Unlock()

	stopRes := sp.stopConvWorkersForRetry(r.Context(), stopTargets, trig.ID)
	answer := ""
	if stopRes.Stopped && bound && len(stopTargets) > 0 {
		var last turnProof
		last, answer = sp.readStoppedConvTurn(r.Context(), turn, seen)
		priorWork = priorWork || last.Tools
	}

	sp.mu.Lock()
	delete(sp.convRetryInFlight, trig.ID)
	inFlightHeld = false
	if !stopRes.Stopped {
		paneID := stopRes.PaneID
		if paneID == "" && stopRes.Worker != "" {
			if cur := sp.st.Workers[stopRes.Worker]; cur != nil {
				paneID = cur.PaneID
			}
		}
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   convRetryOldSessionRunningMsg,
			"code":    convRetryOldSessionRunningCode,
			"worker":  stopRes.Worker,
			"pane_id": paneID,
		})
		return
	}
	// Worker stop clears resume errors. Restore the stopped generation's
	// marker so only an accepted replay can clear the matching trigger below.
	for _, b := range errBackups {
		if curOld, ok := sp.workerMatchesGenerationLocked(b.name, b.w, b.createdAt); ok &&
			curOld.Conv == key && curOld.Stopped && curOld.LastFailedTrigger == "" {
			curOld.RuntimeError = b.runtimeErr
			curOld.LastError = b.lastErr
			curOld.LastFailedTrigger = b.lastFailedTrigger
			sp.changed()
		}
	}
	if answer != "" && !trig.DraftToMain && sp.convTurnCurrentLocked(turn) {
		sp.mu.Unlock()
		s.sendUnsentConvAnswer(w, r, old, trig, answer)
		return
	}
	var curReqWorker *Worker
	if body.Worker != "" {
		if cand := sp.st.Workers[body.Worker]; cand != nil && cand.Conv == key && cand.OwnerSession == forOwner {
			curReqWorker = cand
		}
	}
	if sp.convBusyForRetryLocked(key, trig.ID, trig.Thread, sp.convWorkerForLocked(conv, topic, forOwner), curReqWorker) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该会话正在处理其他请求，请等待当前回合完成后再试")
		return
	}
	if stillLive := sp.convLiveWorkersForRetryLocked(conv, topic, forOwner, curReqWorker); len(stillLive) > 0 {
		lw := stillLive[0]
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   convRetryOldSessionRunningMsg,
			"code":    convRetryOldSessionRunningCode,
			"worker":  lw.Name,
			"pane_id": lw.PaneID,
		})
		return
	}
	if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if dup {
		sp.clearConvTriggerFailureLocked(key, trig.ID)
		_ = sp.flushLocked()
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, convRetryAnsweredMsg)
		return
	}
	dispatch, botRoute = sp.convDispatchTargetLocked(conv)
	curTarget, curLabel, curStatus, curErr := sp.resolveConvChannelLocked(dispatch, body.ChannelID, botRoute)
	if curStatus != http.StatusOK {
		sp.mu.Unlock()
		writeConvRetryError(w, curStatus, curErr)
		return
	}
	if !convChannelTargetEqual(origTarget, curTarget) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "所选备用通道已变更，请重新选择")
		return
	}
	target, label = curTarget, curLabel
	reloaded, err := sp.deliveryTriggerLocked(body.TriggerID)
	if err != nil || reloaded == nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, "无法加载待重放请求")
		return
	}
	if reloaded.ConvAttempt != attempt || reloaded.Status == "queued" || len(reloaded.Deliveries) > 0 {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, "该请求正在换通道重试中，请稍候")
		return
	}
	if reason, err := sp.convReplayBlockLocked(trig.ID); err != nil {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, err.Error())
		return
	} else if reason != "" {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusConflict, reason)
		return
	}
	if freshConv, ok := extHost.store.conv(convID); ok {
		conv = freshConv
	}
	confirmPlan := sp.ownerConfirmRetryPlanLocked(conv, topic, reloaded)
	if confirmPlan.allSucceeded() {
		sp.clearConvTriggerFailureLocked(key, trig.ID)
		_ = sp.flushLocked()
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         convRetryAlreadyExecutedMsg,
			"confirm_items": confirmPlan.Items,
		})
		return
	}
	if confirmPlan.noPending() {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":         formatOwnerConfirmNoPendingMsg(confirmPlan),
			"confirm_items": confirmPlan.Items,
		})
		return
	}
	confirmSummary := ""
	if confirmPlan.hasPartialHistory() {
		sp.trimTriggerOwnerApprovedLocked(reloaded, confirmPlan.Pending)
		confirmSummary = formatOwnerConfirmRetrySummary(confirmPlan, label)
	}
	if !sp.requeueConvTriggerLocked(reloaded, target, false, priorWork) {
		sp.mu.Unlock()
		writeConvRetryError(w, http.StatusInternalServerError, "重放队列保存失败")
		return
	}
	if confirmSummary != "" {
		sp.addEntryLocked("event", mainThread, confirmSummary, trig.ID, "info")
	}
	sp.clearConvTriggerFailureLocked(key, trig.ID)
	if old != nil {
		if curOld, ok := sp.workerMatchesGenerationLocked(oldName, old, oldCreatedAt); ok && curOld.Conv == key {
			if curOld.ConvTrigger == trig.ID {
				if cleanupRef == "" {
					cleanupRef, cleanupMsgID = curOld.ConvProgressRef, curOld.ConvProgressMsgID
				}
				curOld.ConvTrigger = ""
				curOld.clearConvProgressState()
			}
			sp.changed()
		}
	}
	sp.mu.Unlock()
	sp.cleanupConvProgressAsync(convID, trig.ID, cleanupRef, cleanupMsgID)

	resp := map[string]any{
		"ok":         true,
		"trigger_id": reloaded.ID,
		"channel":    label,
		"channel_id": body.ChannelID,
	}
	if len(confirmPlan.Items) > 0 {
		resp["confirm_items"] = confirmPlan.Items
	}
	if confirmSummary != "" {
		resp["confirm_summary"] = confirmSummary
	}
	writeJSON(w, http.StatusAccepted, resp)
}
