package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// convFirstTokenTimeout is how long a worker may wait without producing its
// first token, thinking output, or tool call before auto-switching.
var convFirstTokenTimeout = 60 * time.Second

const (
	convReasonError            = "出错"
	convReasonQuota            = "额度用完了"
	convReasonNoReply          = "没有答上来"
	convReasonFirstToken       = "等首字超过 60 秒"
	convReasonLaunchFailed     = "启动失败"
	convReasonAutoResumeFailed = "自动续跑失败"
)

var (
	convErrContextLimitRe = regexp.MustCompile(`(?i)\b413\b|context[_ ]length|too large|prompt is too long|maximum context|token limit`)
	convErrNetworkRe      = regexp.MustCompile(`(?i)\b(?:502|503|504)\b|timeout|timed out|connection refused|connection reset|dial tcp|\beof\b|unreachable|offline|network|bad gateway|service unavailable`)
)

func convPlatformName(convID string) string {
	extID := extIDFromConv(convID)
	switch extID {
	case larkxID, larkBotID:
		return "飞书"
	case "wx":
		return "微信"
	default:
		return "外部会话"
	}
}

func (sp *Super) convSlotDisplayLabelLocked(target routerTargetRef) string {
	norm := normalizedConvTarget(target)
	for i, s := range sp.st.Settings.DispatchFailover.Chain {
		if s.Enabled && normalizedConvTarget(s.target()).key() == norm.key() {
			short := target.Alias
			if short == "" {
				short = routerFallbackLabel(norm)
			}
			return fmt.Sprintf("备用 #%d（%s）", i+1, short)
		}
	}
	return routerFallbackLabel(norm)
}

func convTriedBackupsClause(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	var backups []string
	for _, lb := range labels {
		lb = strings.TrimSpace(lb)
		if lb != "" {
			backups = append(backups, lb)
		}
	}
	if len(backups) == 0 {
		return ""
	}
	return strings.Join(backups, "、") + "也试过了，"
}

// plainConvErrorReason maps raw runtime error text to a closed set of
// predefined plain-language user reasons so tool names, commands, paths, and
// raw English diagnostics never leak into user-facing cards.
func plainConvErrorReason(detail string) string {
	s := strings.TrimSpace(detail)
	if s == "" {
		return ""
	}
	switch {
	case isConvAuthError(s):
		return "账号登录已失效"
	case convErrContextLimitRe.MatchString(s):
		return "内容太长超出了上限"
	case convErrNetworkRe.MatchString(s):
		return "网络或服务暂时不可用"
	default:
		return ""
	}
}

func formatConvNoReplyFailure(convLabel, convID string, triedBackups []string) string {
	platform := convPlatformName(convID)
	return fmt.Sprintf("「%s」这条没有答上来，%s没有发回%s", convLabel, convTriedBackupsClause(triedBackups), platform)
}

func formatConvErrorFailure(convLabel, convID string, triedBackups []string, detail string) string {
	platform := convPlatformName(convID)
	if reason := plainConvErrorReason(detail); reason != "" {
		return fmt.Sprintf("「%s」处理时出错（%s），%s没有发回%s", convLabel, reason, convTriedBackupsClause(triedBackups), platform)
	}
	return fmt.Sprintf("「%s」处理时出错，%s没有发回%s", convLabel, convTriedBackupsClause(triedBackups), platform)
}

func formatConvQuotaFailure(convLabel, convID string, triedBackups []string, _ string) string {
	platform := convPlatformName(convID)
	return fmt.Sprintf("「%s」额度用完了，%s没有发回%s", convLabel, convTriedBackupsClause(triedBackups), platform)
}

func formatConvFirstTokenFailure(convLabel, convID string, triedBackups []string) string {
	platform := convPlatformName(convID)
	return fmt.Sprintf("「%s」等第一个字超过 60 秒没有回应，%s没有发回%s", convLabel, convTriedBackupsClause(triedBackups), platform)
}

func plainStepOrDefault(safety convTurnSafety) string {
	switch safety.StepSummary {
	case "发过消息", "改过共享文档", "删过文件", "做过对外操作", "执行过无法确认后果的操作":
		return safety.StepSummary
	}
	switch safety.ReasonCode {
	case "deletion":
		return "删过文件"
	case "outbound_action", "consumed_confirm":
		return "做过对外操作"
	default:
		return "执行过无法确认后果的操作"
	}
}

func formatConvSideEffectBlockedMessage(convLabel, convID string, safety convTurnSafety) string {
	if safety.Level == convSideEffectUnknown {
		switch safety.ReasonCode {
		case "unreadable_transcript", "unmatched_turn", "stale_turn", "legacy_node", "ledger_read_error":
			return fmt.Sprintf("「%s」没读到这一轮的完整记录，不确定有没有发过消息或删过东西，所以没有自动重答；请打开原会话看一眼", convLabel)
		}
		step := plainStepOrDefault(safety)
		return fmt.Sprintf("「%s」这一轮%s，不确定有没有影响到外面，所以没有自动重答；请看一眼再决定要不要换通道重试", convLabel, step)
	}
	platform := convPlatformName(convID)
	step := plainStepOrDefault(safety)
	return fmt.Sprintf("「%s」这一轮%s，没有自动重答，避免重复执行，也没有发回%s；请看一眼再决定要不要换通道重试", convLabel, step, platform)
}

func formatConvAnswerNotSentMessage(convLabel, convID string) string {
	platform := convPlatformName(convID)
	return fmt.Sprintf("「%s」的回答已经写好，但没能发回%s；请打开原会话查看", convLabel, platform)
}

// formatConvAutoSwitchSuccessEvent puts the target channel and outcome first so
// mobile single-line rows (360px/390px) always preserve them before folding.
func formatConvAutoSwitchSuccessEvent(convLabel, reason, targetLabel string) string {
	if reason == "" {
		reason = convReasonError
	}
	return fmt.Sprintf("已自动换到%s答完 · 「%s」（原通道%s）", targetLabel, convLabel, reason)
}

func formatConvManualConfirmWarning(safety convTurnSafety) string {
	step := plainStepOrDefault(safety)
	switch safety.ReasonCode {
	case "outbound_action", "consumed_confirm":
		switch step {
		case "发过消息":
			return "这一轮已经发过消息，再试可能重发。确认继续换通道重试吗？"
		case "改过共享文档":
			return "这一轮已经改过共享文档，再试可能重复写入。确认继续换通道重试吗？"
		default:
			return "这一轮已经做过对外操作，再试可能重发或重复执行。确认继续换通道重试吗？"
		}
	case "deletion":
		return "这一轮已经删过文件，再试可能重复删除。确认继续换通道重试吗？"
	case "opaque_command", "unknown_tool":
		return "这一轮执行过无法确认后果的操作，再试可能重发或重复执行。确认继续换通道重试吗？"
	default:
		return "没法确认这一轮有没有发过消息或删过东西，再试可能重发。确认继续换通道重试吗？"
	}
}

func (sp *Super) emitConvAutoSwitchSuccessLocked(convID string, t *Trigger, targetLabel string) {
	if sp == nil || t == nil || sp.s == nil || sp.s.ext == nil {
		return
	}
	if t.ConvAutoSwitchReason == "" {
		return
	}
	chosenLabel := t.ConvAutoSwitchTarget
	if chosenLabel == "" {
		chosenLabel = targetLabel
	}
	if chosenLabel == "" && t.ConvChannel != nil {
		chosenLabel = sp.convSlotDisplayLabelLocked(t.ConvChannel.targetRef())
	}
	if chosenLabel == "" {
		return
	}
	label := sp.s.ext.convLabel(convID)
	text := formatConvAutoSwitchSuccessEvent(label, t.ConvAutoSwitchReason, chosenLabel)
	sp.addEntryLocked("event", mainThread, text, "", "info")
	t.ConvAutoSwitchReason = ""
	t.ConvAutoSwitchTarget = ""
}

func (sp *Super) emitOrdinaryAutoSwitchSuccessLocked(w *Worker) {
	if sp == nil || w == nil || w.DispatchAutoSwitchReason == "" || w.DispatchAutoSwitchTarget == "" {
		return
	}
	label := w.SummaryTitle
	if label == "" {
		label = w.Name
	}
	text := formatConvAutoSwitchSuccessEvent(label, w.DispatchAutoSwitchReason, w.DispatchAutoSwitchTarget)
	sp.addEntryLocked("event", mainThread, text, "", "info")
	w.DispatchAutoSwitchReason = ""
	w.DispatchAutoSwitchTarget = ""
	sp.changed()
}

var errConvAttemptStale = errors.New("conversation turn attempt is no longer current")

func convRequeueTxCheck(convID, triggerID string, expectedAttempt uint64, checkSideEffects bool) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		var raw []byte
		err := tx.QueryRow(`SELECT data FROM triggers WHERE id = ?`, triggerID).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load trigger %s: %w", triggerID, err)
		}
		if err == nil {
			var cur Trigger
			if err := json.Unmarshal(raw, &cur); err != nil {
				return fmt.Errorf("decode trigger %s: %w", triggerID, err)
			}
			if cur.ConvAttempt != expectedAttempt {
				return errConvAttemptStale
			}
		}
		if dup, err := hasActiveTriggerAnswerExec(tx, convID, triggerID); err != nil {
			return err
		} else if dup {
			return errDuplicateTriggerReply
		}
		if checkSideEffects {
			recs, err := lookupTriggerSideEffects(tx, triggerID)
			if err != nil {
				return err
			}
			if len(recs) > 0 {
				return errConvAttemptStale
			}
		}
		return nil
	}
}

// deliverRecoveredConvAnswer delivers a positively verified completed answer
// found by rereading the transcript without re-running the turn or duplicating
// any send. Before sending, it re-verifies that the attempt is still current.
func (sp *Super) deliverRecoveredConvAnswer(ctx context.Context, w *Worker, convID string, request *Trigger, text string) (bool, error) {
	if sp == nil || sp.s == nil || sp.s.ext == nil || request == nil || strings.TrimSpace(text) == "" {
		return false, nil
	}
	thread := request.Thread
	var snapshot Worker
	var targetLabel string
	sp.mu.Lock()
	if curTrig, err := sp.deliveryTriggerLocked(request.ID); err != nil || curTrig == nil {
		sp.mu.Unlock()
		return false, nil
	} else {
		if curTrig.ConvAttempt != request.ConvAttempt || (curTrig.Status == "queued" && curTrig.WaitForConvWorker && curTrig.ConvChannel != nil) {
			sp.mu.Unlock()
			return false, nil
		}
		if request.ConvAutoSwitchReason == "" && curTrig.ConvAutoSwitchReason != "" {
			request.ConvAutoSwitchReason = curTrig.ConvAutoSwitchReason
			request.ConvAutoSwitchTarget = curTrig.ConvAutoSwitchTarget
		}
	}
	if w != nil {
		snapshot = *w
		if snapshot.Thread != "" {
			thread = snapshot.Thread
		}
		if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); ok {
			if cur.BotAgentRetiring || (cur.ConvTrigger != "" && cur.ConvTrigger != request.ID) {
				sp.mu.Unlock()
				return false, nil
			}
			if cur.ConvTrigger == request.ID && cur.ConvAttempt != request.ConvAttempt {
				sp.mu.Unlock()
				return false, nil
			}
			targetLabel = sp.convSlotDisplayLabelLocked(workerTargetRef(cur))
		} else if snapshot.ConvTrigger == request.ID {
			sp.mu.Unlock()
			return false, nil
		}
	}
	if sp.db != nil {
		if dup, err := hasActiveTriggerAnswerExec(sp.db, convID, request.ID); err != nil {
			sp.mu.Unlock()
			return false, err
		} else if dup {
			sp.mu.Unlock()
			return false, errDuplicateTriggerReply
		}
	}
	sp.mu.Unlock()

	out, err := sp.s.ext.sendOutMessage(thread, text, extproto.KindAnswer, runInfo{}, request.ID, nil, func() runInfo {
		if w == nil {
			return runInfo{}
		}
		return sp.workerRunInfo(ctx, &snapshot)
	})
	if err != nil {
		if errors.Is(err, errDuplicateTriggerReply) {
			return false, err
		}
		if out == nil {
			sp.s.ext.failDocTurn(request, "回答已写好但未发回，请在 Duomu 查看会话")
		}
		return false, err
	}
	sp.mu.Lock()
	if w != nil {
		if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); ok {
			if cur.ConvTrigger == request.ID {
				cur.ConvTrigger = ""
				cur.ConvAttempt = 0
				cur.clearConvProgressState()
			}
			if cur.LastFailedTrigger == request.ID {
				cur.clearResume()
			}
			sp.changed()
		}
	}
	if c, ok := sp.s.ext.store.conv(convID); ok {
		sp.clearConvTriggerFailureLocked(c.convKey(topicOf(thread)), request.ID)
	} else {
		sp.clearConvTriggerFailureLocked(convID, request.ID)
	}
	if liveTrig := sp.st.trigger(request.ID); liveTrig != nil {
		sp.emitConvAutoSwitchSuccessLocked(convID, liveTrig, targetLabel)
	} else {
		sp.emitConvAutoSwitchSuccessLocked(convID, request, targetLabel)
	}
	sp.mu.Unlock()
	if w != nil {
		sp.settleTimerRunForWorker(snapshot.Name, request.ID, timerRunStatusOK, text, "")
		sp.clearWorkerRecovery(w)
	}
	return true, nil
}

// checkConvFirstTokenTimeouts inspects running dedicated conversation workers
// and non-manual ordinary workers whose confirmed turn has waited longer than
// convFirstTokenTimeout without emitting any first token, thinking output, or
// tool call, and auto-switches them to the next dispatch backup.
func (sp *Super) checkConvFirstTokenTimeouts(ctx context.Context) {
	if sp == nil || sp.s == nil {
		return
	}
	now := sp.now()
	type candidate struct {
		w         *Worker
		snapshot  Worker
		convID    string
		topic     string
		triggerID string
		ordinary  bool
	}
	var cands []candidate
	sp.mu.Lock()
	if !sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		return
	}
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.stopping || w.BotAgentRetiring {
			continue
		}
		// Never interrupt a worker waiting on a permission dialog or not
		// actively working.
		if w.Status != "working" {
			continue
		}
		if w.Conv != "" {
			if sp.s.ext == nil || w.ConvTrigger == "" || w.ConvFirstTokenSeen || w.ConvStartedAt.IsZero() {
				continue
			}
			if now.Sub(w.ConvStartedAt) < convFirstTokenTimeout {
				continue
			}
			req, err := sp.deliveryTriggerLocked(w.ConvTrigger)
			if err != nil || req == nil || req.Status != "delivered" || len(req.Deliveries) > 0 {
				continue
			}
			if req.ConvManualChannel || (req.ConvChannel != nil && req.ConvChannel.Manual) {
				continue
			}
			_, convID, ok := channelOf(w.Thread)
			if !ok {
				continue
			}
			cands = append(cands, candidate{
				w:         w,
				snapshot:  *w,
				convID:    convID,
				topic:     topicOf(w.Thread),
				triggerID: w.ConvTrigger,
			})
			continue
		}
		// Ordinary (non-conversation) worker: only non-manual workers with a
		// confirmed delivery timestamp and no report yet.
		if w.DispatchManualChannel || w.DispatchFirstTokenSeen || w.LastReport != "" || !w.ReportAt.IsZero() {
			continue
		}
		startAt := w.DispatchStartedAt
		if startAt.IsZero() && w.ConvTrigger != "" {
			startAt = w.ConvStartedAt
		}
		if startAt.IsZero() {
			startAt = w.TurnAt
		}
		if startAt.IsZero() || now.Sub(startAt) < convFirstTokenTimeout {
			continue
		}
		trigID := w.DispatchTrigger
		if trigID == "" {
			trigID = w.ConvTrigger
		}
		if trigID != "" {
			req, err := sp.deliveryTriggerLocked(trigID)
			if err == nil && req != nil {
				if len(req.Deliveries) > 0 || req.ConvManualChannel || (req.ConvChannel != nil && req.ConvChannel.Manual) {
					continue
				}
			}
		}
		cands = append(cands, candidate{
			w:         w,
			snapshot:  *w,
			triggerID: trigID,
			ordinary:  true,
		})
	}
	sp.mu.Unlock()

	for _, c := range cands {
		if c.ordinary {
			sp.handleOrdinaryFirstTokenTimeout(ctx, c.w, c.snapshot, c.triggerID)
			continue
		}
		sp.mu.Lock()
		cur, ok := sp.workerMatchesGenerationLocked(c.snapshot.Name, c.w, c.snapshot.CreatedAt)
		if !ok || cur.Ended || cur.Stopped || cur.stopping || cur.BotAgentRetiring ||
			cur.Status != "working" || cur.ConvTrigger != c.triggerID ||
			cur.ConvAttempt != c.snapshot.ConvAttempt || cur.ConvFirstTokenSeen {
			sp.mu.Unlock()
			continue
		}
		req, err := sp.deliveryTriggerLocked(c.triggerID)
		if err != nil || req == nil || req.Status != "delivered" || len(req.Deliveries) > 0 ||
			req.ConvAttempt != c.snapshot.ConvAttempt ||
			req.ConvManualChannel || (req.ConvChannel != nil && req.ConvChannel.Manual) {
			sp.mu.Unlock()
			continue
		}
		reqSnap := cloneTrigger(req)
		sp.mu.Unlock()

		safety := sp.inspectConvTriggerSafety(ctx, &c.snapshot, c.convID, c.topic, reqSnap, nil)
		if safety.AlreadySent {
			continue
		}
		// Any progress (thinking, assistant text, tool call, or open active turn)
		// exits the 60s timeout flow immediately without ever sending partial
		// progress as a final answer.
		if safety.Running || safety.FirstToken || safety.HasAssistantText || safety.HasAnswer {
			sp.mu.Lock()
			if cur, ok := sp.workerMatchesGenerationLocked(c.snapshot.Name, c.w, c.snapshot.CreatedAt); ok &&
				!cur.Ended && !cur.BotAgentRetiring && cur.ConvTrigger == c.triggerID && cur.ConvAttempt == c.snapshot.ConvAttempt {
				cur.ConvFirstTokenSeen = true
				sp.changed()
			}
			sp.mu.Unlock()
			continue
		}
		// Unknown/legacy/stale state or detected/unknown side effects: never
		// auto-switch and never kill; notify the human strictly once.
		if !safety.FirstTokenKnown || !safety.Level.safeToAutoSwitch() {
			sp.mu.Lock()
			cur, ok := sp.workerMatchesGenerationLocked(c.snapshot.Name, c.w, c.snapshot.CreatedAt)
			if ok && !cur.Ended && !cur.Stopped && !cur.stopping && !cur.BotAgentRetiring &&
				cur.Status == "working" && cur.ConvTrigger == c.triggerID &&
				cur.ConvAttempt == c.snapshot.ConvAttempt && !cur.ConvFirstTokenSeen &&
				cur.ConvTimeoutNotifiedTrigger != c.triggerID {
				answered := false
				if sp.db != nil {
					if dup, derr := hasActiveTriggerAnswerExec(sp.db, c.convID, c.triggerID); derr != nil || dup {
						answered = true
					}
				}
				if !answered {
					cur.ConvTimeoutNotifiedTrigger = c.triggerID
					convLabel := sp.s.ext.convLabel(c.convID)
					sp.notifyConvErrorLocked(cur, c.triggerID, formatConvSideEffectBlockedMessage(convLabel, c.convID, safety))
					sp.changed()
				}
			}
			sp.mu.Unlock()
			continue
		}

		switched, stateChanged := sp.tryAutoFallbackConvChecked(c.w, c.snapshot, reqSnap, convReasonFirstToken, "first_token_timeout", true, true)
		if switched || stateChanged {
			continue
		}
		// No more backups available: re-verify attempt and DB ledgers before
		// retiring and notifying.
		sp.mu.Lock()
		if !sp.isConvTurnAttemptCurrentLocked(c.snapshot, c.w, c.triggerID) {
			sp.mu.Unlock()
			continue
		}
		cur = sp.st.Workers[c.snapshot.Name]
		if cur == nil || cur.Status != "working" || cur.ConvFirstTokenSeen {
			sp.mu.Unlock()
			continue
		}
		liveReq, rerr := sp.deliveryTriggerLocked(c.triggerID)
		if rerr != nil || liveReq == nil || liveReq.ConvManualChannel || (liveReq.ConvChannel != nil && liveReq.ConvChannel.Manual) {
			sp.mu.Unlock()
			continue
		}
		triedLabels := append([]string(nil), liveReq.ConvTriedLabels...)
		convLabel := sp.s.ext.convLabel(c.convID)
		stopName, stopCreatedAt := cur.Name, cur.CreatedAt
		retired := *cur
		retired.ConvTrigger = ""
		retired.ConvAttempt = 0
		retired.clearConvProgressState()
		retired.BotAgentRetiring = true
		okCommit := sp.updateDeliveryStateCheckedLocked(
			[]*Trigger{liveReq}, nil, &retired, nil, nil,
			convRequeueTxCheck(c.convID, c.triggerID, c.snapshot.ConvAttempt, true),
			func(tr *Trigger) {
				tr.ConvAttempt++
			},
		)
		if !okCommit {
			sp.mu.Unlock()
			continue
		}
		sp.retireBotAgentLocked(cur)
		sp.mu.Unlock()

		sp.stopRetiredConvWorkerSync(stopName, stopCreatedAt, c.triggerID)
		sp.s.ext.failDocTurn(liveReq, "等第一个字超过 60 秒没有回应，请在 Duomu 查看会话")
		sp.markWorkerConvError(c.w, "等第一个字超过 60 秒没有回应", c.triggerID)
		sp.settleTimerRunForWorker(c.snapshot.Name, c.triggerID, timerRunStatusFailed, "等第一个字超时", "first token timeout > 60s")
		sp.notifyConvErrorForTrigger(c.w, c.triggerID, formatConvFirstTokenFailure(convLabel, c.convID, triedLabels))
	}
}

func (sp *Super) handleOrdinaryFirstTokenTimeout(ctx context.Context, w *Worker, snapshot Worker, triggerID string) {
	safety := sp.inspectOrdinaryWorkerSafety(ctx, &snapshot)
	if safety.Running || safety.FirstToken || safety.HasAssistantText {
		sp.mu.Lock()
		if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); ok &&
			!cur.Ended && !cur.BotAgentRetiring && cur.DispatchAttempt == snapshot.DispatchAttempt {
			cur.DispatchFirstTokenSeen = true
			sp.changed()
		}
		sp.mu.Unlock()
		return
	}
	if !safety.FirstTokenKnown || !safety.Level.safeToAutoSwitch() {
		sp.mu.Lock()
		if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); ok &&
			!cur.Ended && !cur.Stopped && !cur.stopping && !cur.BotAgentRetiring &&
			cur.Status == "working" && !cur.DispatchFirstTokenSeen && !cur.DispatchTimeoutNotified {
			cur.DispatchTimeoutNotified = true
			sp.addEntryLocked("event", cur.Thread, fmt.Sprintf("「%s」等首字超过 60 秒，因记录状态无法确认未自动换通道，请查看原会话", cur.Name), cur.Name, "info")
			sp.changed()
		}
		sp.mu.Unlock()
		return
	}
	switched, stateChanged := sp.tryAutoSwitchOrdinaryWorker(ctx, w, snapshot, convReasonFirstToken, "first_token_timeout", true)
	if switched || stateChanged {
		return
	}
	// No backup left for this ordinary worker: stop waiting and notify Router once.
	sp.mu.Lock()
	cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt)
	if !ok || cur.Ended || cur.Stopped || cur.stopping || cur.BotAgentRetiring ||
		cur.Status != "working" || cur.DispatchFirstTokenSeen || cur.DispatchAttempt != snapshot.DispatchAttempt {
		sp.mu.Unlock()
		return
	}
	stopName, stopCreatedAt := cur.Name, cur.CreatedAt
	thread := cur.Thread
	cur.DispatchAttempt++
	cur.BotAgentRetiring = true
	cur.DispatchTimeoutNotified = true
	sp.changed()
	sp.ingestWorkerEventLocked(thread, cur.Name,
		fmt.Sprintf("worker %s waited over 60s with no first token and no dispatch backup is available.", cur.Name),
		fmt.Sprintf("「%s」等第一个字超过 60 秒没有回应，没有可用备用通道", cur.Name), "error")
	sp.mu.Unlock()
	sp.stopRetiredConvWorkerSync(stopName, stopCreatedAt, triggerID)
}

// tryAutoSwitchOrdinaryWorker re-dispatches an implicit ordinary worker onto
// the next available dispatch backup slot when it hits 60s first-token timeout
// or hard quota with zero side effects.
func (sp *Super) tryAutoSwitchOrdinaryWorker(ctx context.Context, w *Worker, snapshot Worker, autoReason, msg string, requireWorking bool) (switched bool, stateChanged bool) {
	if sp == nil || w == nil || w.Conv != "" || isConvAuthError(msg) {
		return false, false
	}
	sp.mu.Lock()
	if !sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		return false, false
	}
	cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt)
	if !ok || cur.Stopped || cur.stopping || cur.BotAgentRetiring ||
		cur.PaneID != snapshot.PaneID || cur.Session != snapshot.Session ||
		cur.DispatchManualChannel || cur.DispatchAttempt != snapshot.DispatchAttempt ||
		cur.LastReport != "" || !cur.ReportAt.IsZero() {
		sp.mu.Unlock()
		return false, true
	}
	if requireWorking && (cur.Ended || cur.Status != "working" || cur.DispatchFirstTokenSeen) {
		sp.mu.Unlock()
		return false, true
	}
	failed := workerTargetRef(cur)
	if autoReason != convReasonFirstToken {
		sp.recordDispatchQuotaCooldownLocked(failed, msg)
	}
	tried := appendTriedChannel(cur.DispatchTriedChannels, failed)
	target, ok := sp.pickDispatchFallbackTargetLocked(failed, tried, nil, sp.now())
	if !ok {
		sp.mu.Unlock()
		return false, false
	}
	slotLabel := sp.convSlotDisplayLabelLocked(target.targetRef())
	stopName, stopCreatedAt := cur.Name, cur.CreatedAt
	needStop := !cur.Ended && cur.PaneID != ""
	cur.BotAgentRetiring = true
	cur.DispatchAttempt++
	cur.DispatchTriedChannels = tried
	nextAttempt := cur.DispatchAttempt
	// If this ordinary worker was attached to an explicit trigger (e.g. direct
	// trigger-backed run), keep the trigger's attempt and channel metadata in sync.
	trigID := cur.DispatchTrigger
	if trigID == "" {
		trigID = cur.ConvTrigger
	}
	if trigID != "" {
		if req, err := sp.deliveryTriggerLocked(trigID); err == nil && req != nil && req.ConvAttempt == snapshot.ConvAttempt {
			cp := target
			sp.updateDeliveryLocked([]*Trigger{req}, nil, func(tr *Trigger) {
				tr.Status = "queued"
				tr.ConvAttempt++
				tr.ConvTriedChannels = slices.Clone(tried)
				tr.ConvAutoSwitchReason = autoReason
				tr.ConvAutoSwitchTarget = slotLabel
				tr.ConvChannel = &cp
			})
		}
	}
	alias := target.Alias
	respawnSpec := SpawnSpec{
		Kind:                     target.Kind,
		Machine:                  target.Machine,
		Alias:                    &alias,
		Model:                    target.Model,
		Effort:                   target.Effort,
		Cwd:                      cur.Cwd,
		Task:                     cur.Task,
		Thread:                   cur.Thread,
		By:                       cur.CreatedBy,
		Topic:                    cur.Topic,
		SummaryTitle:             cur.SummaryTitle,
		LarkRequestTrigger:       cur.LarkRequestTrigger,
		FollowedFallback:         true,
		FallbackGen:              target.FallbackGen,
		StrictAlias:              alias != "",
		DispatchManualChannel:    false,
		DispatchAttempt:          nextAttempt,
		DispatchTriedChannels:    slices.Clone(tried),
		DispatchAutoSwitchReason: autoReason,
		DispatchAutoSwitchTarget: slotLabel,
	}
	if target.Machine != cur.Machine {
		respawnSpec.Cwd = ""
	}
	sp.changed()
	sp.mu.Unlock()

	if needStop {
		sp.stopRetiredConvWorkerSync(stopName, stopCreatedAt, trigID)
	}
	if respawnSpec.Task != "" && sp.s != nil && sp.s.herdr != nil {
		if _, _, err := sp.Spawn(respawnSpec); err != nil {
			log.Printf("ordinary auto-switch %s: respawn on %s failed: %v", snapshot.Name, slotLabel, err)
			return false, false
		}
	}
	return true, false
}

func (sp *Super) stopRetiredConvWorkerSync(name string, createdAt time.Time, triggerID string) {
	if sp == nil || sp.s == nil || name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sp.s.stopWorkerWithReason(ctx, name, true, createdAt, workerStopReasonRetry); err != nil {
		log.Printf("conv auto-switch %s: stop old worker %s: %v", triggerID, name, err)
	}
}

func (sp *Super) stopRetiredConvWorkerAsync(name string, createdAt time.Time, triggerID string) {
	if sp == nil || sp.s == nil || name == "" {
		return
	}
	go sp.stopRetiredConvWorkerSync(name, createdAt, triggerID)
}

// isConvTurnAttemptCurrentLocked reports whether a worker's settlement still
// owns the active attempt for triggerID. Stale late answers from switched-away,
// retired, or deleted workers — including initial attempt 0 — return false.
func (sp *Super) isConvTurnAttemptCurrentLocked(snapshot Worker, w *Worker, triggerID string) bool {
	if triggerID == "" {
		return true
	}
	cur := sp.st.Workers[snapshot.Name]
	if cur == nil || cur != w || !cur.CreatedAt.Equal(snapshot.CreatedAt) ||
		cur.Ended || cur.Stopped || cur.stopping || cur.BotAgentRetiring ||
		cur.PaneID != snapshot.PaneID || cur.Session != snapshot.Session {
		return false
	}
	if cur.ConvTrigger != triggerID || cur.ConvAttempt != snapshot.ConvAttempt {
		return false
	}
	trig, err := sp.deliveryTriggerLocked(triggerID)
	if err != nil || trig == nil {
		return false
	}
	if trig.ConvAttempt != snapshot.ConvAttempt {
		return false
	}
	if trig.Status == "queued" && trig.WaitForConvWorker && trig.ConvChannel != nil {
		return false
	}
	return true
}
