package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// paneTail includes the diagnostic above a CLI's usage text.
func (sp *Super) paneTail(ctx context.Context, pane string) string {
	res, err := sp.s.herdr.Read(ctx, pane, "recent_unwrapped", "text", 80)
	if err != nil {
		return ""
	}
	return strings.TrimRight(res.Text, "\n")
}

// closeWorkspace closes a herdr workspace, logging a failure.
func (sp *Super) closeWorkspace(ctx context.Context, ws string) bool {
	if err := sp.s.herdr.closeWorkspace(ctx, ws); err != nil {
		log.Printf("close workspace %s: %v", ws, err)
		return false
	}
	return true
}

func (h *Herdr) closeWorkspace(ctx context.Context, ws string) error {
	err := h.Call(ctx, "workspace.close", map[string]any{"workspace_id": ws}, nil)
	var he *HerdrError
	if errors.As(err, &he) && he.Code == "workspace_not_found" {
		return nil
	}
	return err
}

func (sp *Super) retireBotAgentLocked(w *Worker) {
	w.BotAgentRetiring = w.WorkspaceID != "" || w.PaneID != ""
	if !w.BotAgentRetiring {
		w.markEnded(time.Now())
		w.Status = "gone"
	}
	if th := sp.st.Threads[w.Thread]; th != nil {
		sp.removeSubscriberLocked(th, w.Name)
	}
	if sp.workerContentSearchExcludedLocked(w) {
		sp.markWorkerSearchExcludedLocked(w)
	}
	sp.changed()
}

// Retired workers accept no more requests. An in-flight turn keeps its pane
// until the reply has been collected. A disconnected node retries on reconnect.
func (sp *Super) finishBotAgentRetirements(ctx context.Context, answered map[string]bool) {
	sp.mu.Lock()
	var pending []*Worker
	for _, w := range sp.st.Workers {
		if w.BotAgentRetiring && answered[w.Machine] {
			pending = append(pending, w)
		}
	}
	sp.mu.Unlock()
	for _, w := range pending {
		sp.mu.Lock()
		createdAt := w.CreatedAt
		if _, ok := sp.workerMatchesGenerationLocked(w.Name, w, createdAt); !ok || !w.BotAgentRetiring || w.stopping || (!w.Ended &&
			(w.ConvTrigger != "" || w.DraftTrigger != "" || (w.Status != "idle" && w.Status != "done" && w.Status != "blocked"))) {
			sp.mu.Unlock()
			continue
		}
		w.stopping = true
		snapshot := *w
		sp.mu.Unlock()

		// Keep the last screen before the guarded stop closes the pane; a
		// failed capture never blocks the retirement.
		tailText, tailLines, tailErr := sp.s.captureTerminalTail(ctx, snapshot.PaneID)
		if tailErr != nil {
			log.Printf("retire worker %s: capture terminal tail: %v", w.Name, tailErr)
			tailText, tailLines = "", 0
		}
		session, err := sp.s.stopWorkerSessionGuarded(ctx, snapshot, func() bool {
			return sp.workerMatchesGeneration(snapshot.Name, w, createdAt)
		})
		sp.mu.Lock()
		w.stopping = false
		if err != nil {
			log.Printf("retire worker %s: %v", w.Name, err)
		} else if _, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, createdAt); ok && w.WorkspaceID == snapshot.WorkspaceID && w.PaneID == snapshot.PaneID {
			if w.Session == "" && session != "" {
				sp.setWorkerSessionLocked(w, session)
			}
			if tailText != "" {
				if key, ok := terminalTailKey(w.Machine, w.Kind, w.Session); ok {
					if saveErr := sp.s.saveTerminalTail(key, tailText, terminalTailReasonStopped, tailLines, sp.now()); saveErr != nil {
						log.Printf("retire worker %s: save terminal tail: %v", w.Name, saveErr)
					}
				}
			}
			w.WorkspaceID, w.PaneID = "", ""
			w.markEnded(time.Now())
			w.Status, w.BotAgentRetiring = "gone", false
			sp.changed()
		}
		sp.mu.Unlock()
	}
}

// workerDead records a vanished agent while its original terminal is still available.
func (sp *Super) workerDead(ctx context.Context, w *Worker) {
	sp.mu.Lock()
	name, pane, createdAt := w.Name, w.PaneID, w.CreatedAt
	sp.mu.Unlock()
	sp.settleExitedConvTurn(ctx, w)
	tail := sp.paneTail(ctx, pane)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if _, ok := sp.workerMatchesGenerationLocked(name, w, createdAt); !ok || w.Stopped || w.stopping {
		return
	}
	sp.failWorkerConvTurnLocked(w, docWorkerExited)
	sp.settleTimerRunForWorkerLocked(w.Name, "", timerRunStatusFailed, w.Name+" 的 CLI 已退出", orStr(tail, w.Kind+" is no longer running in its pane"), sp.now())
	if w.CompletionSeq > 0 || !w.ReportAt.IsZero() {
		t := sp.ingestWorkerEventLocked(w.Thread, w.Name, fmt.Sprintf(
			"worker %s: %s is no longer running in its pane. Inspect the terminal before resuming. Last lines:\n%s",
			w.Name, w.Kind, tail), w.Name+" 的 CLI 已退出，请查看原终端。", "error")
		if t != nil {
			for _, e := range sp.st.Entries {
				if e != nil && e.ID == t.Entry {
					e.PaneID = w.PaneID
					break
				}
			}
		}
		return
	}
	msg := sp.recordLaunchFailureLocked(w, classifyLaunch(fmt.Errorf("%s is no longer running in its pane", w.Kind), w.PaneID, tail), true)
	sp.ingestLocked("worker", w.Thread, w.Name, msg, "", "", w.Name)
}

func (sp *Super) workerSettled(ctx context.Context, w *Worker, blocked bool) {
	if blocked {
		sp.workerDialog(ctx, w)
		return
	}
	if sp.workerWaiting(ctx, w) {
		return
	}
	sp.mu.Lock()
	snapshot := *w
	if snapshot.Ended {
		sp.mu.Unlock()
		return
	}
	if snapshot.Conv != "" && sp.extHost() != nil {
		trigger := snapshot.ConvTrigger
		var request *Trigger
		var err error
		if trigger != "" {
			request, err = sp.deliveryTriggerLocked(trigger)
		}
		endWait := func() {
			if w.Background != nil {
				w.Background = nil
				sp.changed()
			}
		}
		if err != nil || trigger == "" || w.Background == nil || !w.Background.Open {
			// workerWaiting let this completion through: the background wait
			// is over, so drop it before the turn settles and persists. An open
			// turn's wait stays until its log has been read again.
			endWait()
		}
		sp.mu.Unlock()
		keepTrigger := false
		answerQueued := false
		if trigger != "" {
			defer func() {
				if !keepTrigger {
					sp.clearConvTriggerWithCleanup(w, trigger, !answerQueued)
				}
			}()
		}
		if err != nil {
			sp.notifyConvError(w, fmt.Sprintf("无法读取专属助手 %s 的回复请求：%v", w.Name, err))
			return
		}
		ext, _, _ := channelOf(snapshot.Thread)
		// No anchored turn means a repeated observation: Lark conversations park
		// here by design, and any channel whose last turn already failed has nothing
		// new to settle, so neither re-reads the screen nor re-notifies the owner.
		if trigger == "" && (isLarkExtension(ext) || snapshot.RuntimeError) {
			return
		}
		// A turn already failed and held in place (e.g. stop-blocked auto-fallback)
		// keeps its ConvTrigger ownership without re-settling or clearing it.
		if trigger != "" && snapshot.RuntimeError && snapshot.LastFailedTrigger == trigger && snapshot.ResumeAt.IsZero() {
			keepTrigger = true
			return
		}
		// An extension conversation's agent: its turn's last message is the
		// answer, sent back to that chat, not a report for the Router.
		// Only its own words go out: never the screen, and never Duomu's
		// internal errors (which stay in Duomu for the human).
		reply := sp.convLastReplyDetails(ctx, &snapshot, request.replyAnchor())
		text, _ := reply.finalAnswer()
		label := sp.extHost().convLabel(snapshot.Conv)
		msg := ""
		if !reply.past { // the screen belongs to the turn that followed
			msg = sp.workerAgentError(ctx, &snapshot, text)
		}
		// A structured refusal is final. A generic API error over an
		// empty Lark turn does not establish a transient failure.
		if (reply.turn == turnRefused || reply.noReply && larkChatRequest(request)) && noSpecificFailure(msg, classifyStop(msg)) {
			msg = ""
		}
		if reply.turn != turnOpen || msg != "" {
			sp.mu.Lock()
			endWait()
			sp.mu.Unlock()
		}
		if msg != "" {
			// A dedicated conversation turn is synchronous: its external chat is
			// waiting on this answer. Retry in place only what can clear by itself:
			// transient blips and a generic 429/rate bump carrying no deterministic
			// exhaustion marker. A hard quota (explicit exhaustion or known long
			// reset, excluding a short per-second/minute burst the watchdog also
			// treats as transient) is hours away, so carrying on then would answer a
			// stale chat; fail it visibly once and let the owner or Router re-dispatch.
			kind := classifyStop(msg)
			hardQuota := hardQuotaLineMatches(msg) && !transientRateBurstRe.MatchString(msg)
			fallbackEligible := isConvAutoFallbackError(msg, kind, hardQuota)
			toBackup := func(canStay bool) (settled bool) {
				switched, stopBlocked := sp.moveConvToBackup(ctx, w, request, msg, canStay)
				if stopBlocked {
					keepTrigger = true
					sp.extHost().failDocTurn(request, "专属助手运行失败，请在 Duomu 查看会话")
					sp.settleTimerRunForWorker(snapshot.Name, trigger, timerRunStatusFailed, msg, msg)
				}
				return switched || stopBlocked
			}
			inPlace := kind == stopBlip || (kind == stopQuota && !hardQuota)
			if inPlace && rateLimitSpent(msg) {
				own, fresh := sp.ownAITurn(&snapshot, request)
				if own {
					sp.restOwnAIChannel(workerTargetRef(&snapshot))
				}
				if fresh {
					// Its CLI has already waited this limit out: a backup takes the
					// request at once. When none can, this session carries on, unless
					// the switch had already stopped it.
					if toBackup(true) {
						return
					}
					sp.mu.Lock()
					inPlace = !w.Stopped
					sp.mu.Unlock()
				}
			}
			if inPlace {
				sp.mu.Lock()
				_, generation := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt)
				// Only a real generation change suppresses the retry plan. A
				// same-turn Status/CompletionSeq refresh (compaction, done ->
				// idle) is not a new turn, and Background is cleared above by
				// this very settlement once workerWaiting passes; comparing
				// either here would make current always false and silently drop
				// the retry (and its alert) for a parked turn's transient error.
				current := generation && !w.Ended && !w.Stopped && !w.stopping &&
					w.PaneID == snapshot.PaneID && w.Session == snapshot.Session &&
					w.ConvTrigger == trigger && w.Resumed == snapshot.Resumed && w.ResumeAt.Equal(snapshot.ResumeAt)
				if !current {
					keepTrigger = true // a newer observation owns the live turn
					sp.mu.Unlock()
					return
				}
				if !w.ResumeAt.IsZero() {
					keepTrigger = true // this diagnostic already has a retry plan
					sp.mu.Unlock()
					return
				}
				w.planStop(msg, sp.now())
				if !w.ResumeAt.IsZero() {
					keepTrigger = true
					sp.changed()
					sp.mu.Unlock()
					return
				}
				sp.mu.Unlock()
			}
			if fallbackEligible && toBackup(false) {
				return
			}
			sp.extHost().failDocTurn(request, "专属助手运行失败，请在 Duomu 查看会话")
			sp.markWorkerConvError(w, msg, trigger)
			if (hardQuota || kind == stopQuota) && fallbackEligible {
				sp.notifyLarkQuota(w, &snapshot)
			}
			sp.settleTimerRunForWorker(snapshot.Name, trigger, timerRunStatusFailed, msg, msg)
			sp.notifyConvErrorForTrigger(w, trigger, fmt.Sprintf("专属助手 %s（%s）出错，未发回外部会话：%s", w.Name, label, clip(msg, 200)))
			return
		}
		if reply.turn == turnOpen {
			keepTrigger = true
			sp.mu.Lock()
			sp.awaitOpenTurnLocked(w, &snapshot)
			sp.mu.Unlock()
			return
		}
		sp.mu.Lock()
		// Re-check the live generation after the transcript IO. Only a real
		// generation change (the worker was replaced, its pane/session moved)
		// means a newer turn owns the pane and this transcript read would
		// answer the wrong request. A same-turn settled refresh (done -> idle)
		// or a CompletionSeq advance does not supersede the read, so Status and
		// CompletionSeq are deliberately excluded. An unregistered worker
		// (transient harness call) keeps the branch's trust-the-caller behavior.
		cur := sp.st.Workers[snapshot.Name]
		staleness := cur != nil && (cur != w || !cur.CreatedAt.Equal(snapshot.CreatedAt) || cur.Ended ||
			cur.PaneID != snapshot.PaneID || cur.Session != snapshot.Session || cur.ConvTrigger != trigger)
		if !staleness {
			defer sp.convAnsweringLocked(trigger)()
		}
		sp.mu.Unlock()
		if staleness {
			// A newer turn already owns the pane: publishing this transcript
			// read would answer the wrong request. The new turn settles itself.
			return
		}
		if text == "" {
			if reply.noReply {
				if sp.draftSilences(request) || sp.extHost().draftAnswers(trigger) {
					sp.settleDraftedTurn(w, request, "")
					return
				}
				sp.notifyLarkNoAnswer(request)
				sp.extHost().failDocTurn(request, "本轮助手没有答复，请在 Duomu 查看会话")
				sp.markWorkerConvError(w, "本轮助手没有答复", trigger)
				sp.settleTimerRunForWorker(snapshot.Name, trigger, timerRunStatusFailed, "本轮助手没有答复", "no assistant reply produced")
				sp.notifyConvErrorForTrigger(w, trigger, fmt.Sprintf("专属助手 %s（%s）本轮没有答复，未发回外部会话。请在 Duomu 里查看 %s。", w.Name, label, w.Name))
				return
			}
			if reply.readErr != "" {
				sp.extHost().failDocTurn(request, "读取会话记录失败，请在 Duomu 查看会话")
				log.Printf("worker %s: read conversation transcript: %s", w.Name, reply.readErr)
				sp.markWorkerConvError(w, "读取会话记录失败："+reply.readErr, trigger)
				sp.settleTimerRunForWorker(snapshot.Name, trigger, timerRunStatusFailed, "读取会话记录失败", reply.readErr)
				sp.notifyConvErrorForTrigger(w, trigger, fmt.Sprintf("没取到专属助手 %s（%s）的回答（读取会话记录失败），未发回外部会话。请在 Duomu 里查看 %s。", w.Name, label, w.Name))
				return
			}
			sp.extHost().failDocTurn(request, "未能核对本轮助手答复，请在 Duomu 查看会话")
			sp.markWorkerConvError(w, "找不到会话记录", trigger)
			sp.settleTimerRunForWorker(snapshot.Name, trigger, timerRunStatusFailed, "找不到会话记录", "conversation transcript not found")
			sp.notifyConvErrorForTrigger(w, trigger, fmt.Sprintf("没取到专属助手 %s（%s）的回答（找不到会话记录），未发回外部会话。请在 Duomu 里查看 %s。", w.Name, label, w.Name))
			return
		}
		answerQueued = sp.sendConvAnswer(ctx, w, &snapshot, request, text)
		return
	}
	sp.mu.Unlock()
	reply := sp.lastAssistantForSettlement(ctx, &snapshot, snapshot.ReportAt)
	summary := reply.text
	assistantText := summary
	if reply.terminalFallback {
		assistantText = ""
	}
	stop, errorScreen, screenReadable := sp.workerAgentErrorAndScreen(ctx, &snapshot, assistantText)
	if !screenReadable {
		// The terminal cannot be read right now. Settling anyway would publish
		// a normal "finished a turn" even when the last screen holds a provider
		// error, so keep the background wait parked and retry on the next tick.
		return
	}
	var screenEvidence screenReportEvidence
	if !snapshot.ReportAt.IsZero() {
		screenEvidence.sawReport, screenEvidence.toolAfter, _ = inspectScreenPostReportTools(errorScreen)
	}
	var run *runInfo
	if snapshot.LarkRequestTrigger != "" {
		info := sp.workerRunInfo(ctx, &snapshot)
		run = &info
	}
	complete := stop == "" && sp.dispatchTurnComplete(ctx, &snapshot, "")
	sp.mu.Lock()
	var stopActivity *ActivityLogInput
	defer func() {
		sp.mu.Unlock()
		sp.recordWorkerStopActivity(stopActivity)
	}()
	if _, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, snapshot.CreatedAt); !ok || w.Ended || w.PaneID != snapshot.PaneID ||
		w.Session != snapshot.Session || w.Status != snapshot.Status ||
		w.CompletionSeq != snapshot.CompletionSeq || w.Background != snapshot.Background {
		return
	}
	if stop == "" && reply.turn == turnOpen {
		sp.awaitOpenTurnLocked(w, &snapshot)
		return
	}
	defer delete(sp.workerReportState, w.Name)
	var occurredAt time.Time
	if w.Background != nil {
		occurredAt = w.Background.StopAt
		// Save the cleared wait and wake browser views even when a closing
		// report suppresses the completion event.
		w.Background = nil
		sp.changed()
	}
	if stop != "" {
		// Its agent stopped it (out of quota, logged out, the API down):
		// the turn ended, the work did not.
		now := sp.now()
		stopActivity = sp.workerStoppedAtLocked(w, stop, summary, occurredAt, now)
		if w.ResumeAt.IsZero() {
			sp.settleTimerRunForWorkerLocked(w.Name, "", timerRunStatusFailed, orStr(summary, stop), stop, now)
		}
		return
	}
	if complete {
		sp.recordDispatchSuccessLocked(w)
	}
	sp.settleTimerRunForWorkerLocked(w.Name, "", timerRunStatusOK, orStr(summary, timerRunFallbackSummary), "", sp.now())
	if sp.shouldSuppressSettledByReportLocked(w, snapshot.ReportAt, reply, screenEvidence) {
		return
	}
	t, th := sp.prepareTriggerLocked("worker", w.Thread, w.Name,
		fmt.Sprintf("worker %s finished a turn.%s Last message:\n%s", w.Name, resumedNote(w.Resumed), summary), "", "", w.Name)
	t.LarkRequestTrigger, t.LarkReplyRun = snapshot.LarkRequestTrigger, run
	sp.publishTriggerLocked(t, th)
	w.clearResume()
	sp.addEntryLocked("event", w.Thread, w.Name+" 完成了一轮", w.Name, "done")
}

// settleDraftedTurn ends a turn whose answer is the draft it asked for. A retry
// that asked for none said only text, which goes to the owner in the main chat.
func (sp *Super) settleDraftedTurn(w *Worker, request *Trigger, text string) {
	sp.mu.Lock()
	noDraft := request.DraftToMain && request.DraftAttempt != request.ConvAttempt
	sp.mu.Unlock()
	if noDraft {
		sp.markWorkerConvError(w, assistantNoNewDraft, request.ID)
		sp.settleTimerRunForWorker(w.Name, request.ID, timerRunStatusFailed, assistantNoNewDraft, text)
		if text != "" {
			text = assistantSaid + text
		}
		sp.notifyConvErrorForTrigger(w, request.ID, assistantNoNewDraft+text)
		return
	}
	sp.settleTimerRunForWorker(w.Name, request.ID, timerRunStatusOK, "已交给 AI 起草", "")
	sp.recordConvSuccess(w, request.ID)
}

func (sp *Super) recordConvSuccess(w *Worker, trigger string) {
	sp.clearWorkerConvSuccess(w, trigger)
	sp.mu.Lock()
	seen := *w
	sp.mu.Unlock()
	if !sp.dispatchTurnComplete(context.Background(), &seen, trigger) {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.recordDispatchSuccessLocked(w)
}

// draftSilences is Trigger.draftSilences for the conversation request came from.
func (sp *Super) draftSilences(request *Trigger) bool {
	_, convID, _ := channelOf(request.effectiveExtThread())
	conv, _ := sp.extHost().store.conv(convID)
	return request.draftSilences(conv)
}

// sendConvAnswer queues text as the answer to the request seen holds, and
// reports whether it was queued.
func (sp *Super) sendConvAnswer(ctx context.Context, w, seen *Worker, request *Trigger, text string) bool {
	trigger := seen.ConvTrigger
	out, err := sp.extHost().sendOutMessage(seen.Thread, text, extproto.KindAnswer, runInfo{}, trigger, nil, func() runInfo {
		return sp.workerRunInfo(ctx, seen)
	})
	if errors.Is(err, errDraftToMain) {
		sp.settleDraftedTurn(w, request, text)
		return false
	}
	if err != nil {
		log.Printf("worker %s: send the answer back: %v", seen.Name, err)
		sp.settleTimerRunForWorker(seen.Name, trigger, timerRunStatusFailed, "发回外部会话失败", err.Error())
		if out == nil {
			if !errors.Is(err, errDuplicateTriggerReply) && !errors.Is(err, errLarkCredential) {
				sp.keepUnsentConvAnswer(trigger, text)
			}
			sp.extHost().failDocTurn(request, "答复未加入发送队列，请在 Duomu 查看会话")
		}
		if !errors.Is(err, errLarkCredential) && !errors.Is(err, errDuplicateTriggerReply) {
			sp.notifyConvErrorForTrigger(w, trigger, fmt.Sprintf("专属助手 %s 的回答未加入发送队列，请在 Duomu 中查看原会话。", seen.Name))
		}
		return false
	}
	sp.settleTimerRunForWorker(seen.Name, trigger, timerRunStatusOK, text, "")
	sp.recordConvSuccess(w, trigger)
	sp.noteConvAutoSwitched(seen.Conv, trigger)
	return true
}

// settleExitedConvTurn sends the answer an agent finished before it exited.
// Nothing else can confirm it any more, so the log must name the request.
// Anything short of that leaves the request to the caller.
func (sp *Super) settleExitedConvTurn(ctx context.Context, w *Worker) {
	sp.mu.Lock()
	seen := *w
	if sp.st.Workers[w.Name] != w || w.Stopped || w.stopping || w.Conv == "" || w.ConvTrigger == "" || w.Session == "" ||
		w.BackgroundLog == backgroundLogUnknown || sp.extHost() == nil {
		sp.mu.Unlock()
		return
	}
	request, err := sp.deliveryTriggerLocked(seen.ConvTrigger)
	sp.mu.Unlock()
	if err != nil {
		log.Printf("worker %s: read the request it exited on: %v", seen.Name, err)
		return
	}
	seen.Ended = true
	text, ok := sp.lastReplyDetails(ctx, &seen, 0, false, seen.ConvTrigger, time.Time{}).finalAnswer()
	if !ok {
		return
	}
	sp.mu.Lock()
	_, current := sp.workerMatchesGenerationLocked(seen.Name, w, seen.CreatedAt)
	current = current && w.ConvTrigger == seen.ConvTrigger && w.Session == seen.Session
	if current {
		defer sp.convAnsweringLocked(seen.ConvTrigger)()
	}
	sp.mu.Unlock()
	if current {
		queued := sp.sendConvAnswer(ctx, w, &seen, request, text)
		sp.clearConvTriggerWithCleanup(w, seen.ConvTrigger, !queued)
	}
}

// awaitOpenTurnLocked puts off settling a turn whose log is still open though
// its screen rests, as when a new session shows its prompt while starting up.
func (sp *Super) awaitOpenTurnLocked(w, seen *Worker) {
	if _, ok := sp.workerMatchesGenerationLocked(seen.Name, w, seen.CreatedAt); !ok || w.Ended ||
		w.Status == "working" || w.ConvTrigger != seen.ConvTrigger {
		return
	}
	now := sp.now()
	if w.Background != nil && w.Background.Open {
		w.Background.clearAt = now
		return
	}
	w.Background = newWorkerBackgroundWait(w, now)
	w.Background.Open = true
	sp.changed()
}

const docWorkerExited = "专属助手已退出，请在 Duomu 查看会话"

func (sp *Super) failWorkerConvTurnLocked(w *Worker, reason string) {
	if w.ConvTrigger == "" {
		return
	}
	trigID := w.ConvTrigger
	if isDocWorker(w) {
		request, err := sp.deliveryTriggerLocked(trigID)
		if err != nil {
			log.Printf("worker %s: read interrupted document turn: %v", w.Name, err)
		} else if sp.extHost() != nil {
			sp.extHost().failDocTurn(request, reason)
		}
	}
	_, convID, _ := channelOf(w.Thread)
	progressRef, progressMsgID := w.ConvProgressRef, w.ConvProgressMsgID
	w.ConvTrigger = ""
	w.clearConvProgressState()
	sp.changed()
	sp.cleanupConvProgressAsync(convID, trigID, progressRef, progressMsgID)
}

func (sp *Super) failWorkerDocTurnLocked(w *Worker, reason string) {
	if isDocWorker(w) {
		sp.failWorkerConvTurnLocked(w, reason)
	}
}

func isDocWorker(w *Worker) bool {
	return w.Conv != "" && strings.HasPrefix(w.Thread, larkSource+":doc:")
}

const workerDialogReadAttempts = 3

// workerDialog runs for each blocked observation. The live menu, not the
// herdr status edge, tells us whether there is a new decision to handle.
func (sp *Super) workerDialog(ctx context.Context, w *Worker) {
	sp.mu.Lock()
	pane, dir, kind := w.PaneID, w.Cwd, w.Kind
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var dialog *Approval
	var sig, summary string
	var idleBelow bool
	var leftStatus string
	var leftDialog bool
	screen, err := sp.s.herdr.ReadAsk(ctx, pane)
	if err == nil {
		a, visible := visibleApproval(screen)
		summary, idleBelow = clip(a.Screen, 1200), a.idleBelow
		if visible {
			dialog, sig = &a, askSig(a)
		} else {
			leftStatus, leftDialog = screenLeftDialog(kind, screen)
		}
	}
	if dialog != nil && dialog.foldedScreen == "" && sp.handleWorkerAutoApprove(ctx, w, pane, *dialog, sig) {
		return
	}

	sp.mu.Lock()
	if !sp.workerDialogCurrentLocked(w, pane) {
		sp.mu.Unlock()
		return
	}
	if err == nil {
		w.dialogReadFailures = 0
		if dialog != nil || !leftDialog {
			w.dialogGoneChecks = 0
		}
	} else if w.dialogReadFailures < workerDialogReadAttempts {
		w.dialogReadFailures++
		if w.dialogReadFailures < workerDialogReadAttempts {
			sp.mu.Unlock()
			return // the next blocked tick can read the menu again
		}
		log.Printf("worker %s: reading blocked pane %s after %d attempts: %v", w.Name, pane, workerDialogReadAttempts, err)
	}
	if err == nil && dialog == nil && leftDialog {
		w.dialogGoneChecks++
		if w.dialogGoneChecks >= blockedClearSamples {
			w.dialogGoneChecks = 0
			settled := false
			if last := sp.lastAskLocked(pane); last != nil && last.Ask.Done == nil {
				sp.settleAskLocked(pane, "", "")
				settled = true
			}
			if w.Status == "blocked" {
				now := sp.now()
				w.Status = leftStatus
				if leftStatus == "working" {
					w.BusySince = now
					w.TurnAt = now
					w.workingSeenAt = now
				} else {
					w.BusySince = time.Time{}
				}
				w.busyPhase = busyPhaseNone
				sp.touchWorkerActivityLocked(w.Name, now)
				sp.changed()
			} else if settled {
				sp.changed()
			}
		}
		sp.mu.Unlock()
		return
	}
	if last := sp.lastAskLocked(pane); last != nil && last.Ask.Done == nil {
		if sig == "" || last.Ask.Sig == sig {
			if !idleBelow {
				sp.surfaceWorkerAskLocked(w, last, time.Now())
			}
			sp.mu.Unlock()
			return // same decision, or the next frame is still drawing
		}
		sp.settleAskLocked(pane, "", "")
	}
	auto := sp.workerBypassesLocked(w) && !sp.st.Settings.Paused
	autoApprove := sp.st.Settings.AutoApproveCommand
	sp.mu.Unlock()
	routine := auto && routineWorkerDialog(dialog)
	if auto && dialog != nil && dialog.foldedScreen == "" && !autoApprove {
		if sp.answerTrust(ctx, pane, dir, *dialog) {
			return
		}
		if cands := trustDialogDirs(*dialog); routine && len(cands) > 0 {
			_, routine = sp.s.matchTrustDialogDir(ctx, machineOf(pane), dir, cands)
		}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.workerDialogCurrentLocked(w, pane) {
		return
	}
	var grace time.Duration
	if routine && sp.workerCanDeferAskLocked(w) {
		grace = bypassDialogGrace
	}
	last := sp.lastAskLocked(pane)
	entry := sp.addAskLocked(w, dialog, grace)
	if !entry.quietAsk() {
		changed := !w.BusySince.IsZero()
		w.BusySince = time.Time{}
		w.busyPhase = busyPhaseHumanPaused
		if changed {
			sp.changed()
		}
	}
	decision := entry.ID
	if last == entry {
		sp.restoreWorkerDecisionLocked(w, decision)
		sp.surfaceWorkerAskLocked(w, entry, time.Now())
		return // a redraw reopened the existing decision
	}
	if dialog != nil && dialog.TerminalOnly {
		sp.ingestWorkerDecisionLocked(w, decision,
			fmt.Sprintf("worker %s is BLOCKED on Antigravity %s in pane %s (decision entry %s). Ask the human to review the terms and any data-use options in that terminal, then select [Done] to continue the queued task or run `duomu stop %s` to stop the worker.",
				w.Name, dialog.Title, pane, decision, w.Name))
		return
	}
	if sp.larkBotDMWorkerLocked(w) {
		if sp.extHost() != nil && w.ConvTrigger != "" {
			go func(thread, trigger string) {
				if err := sp.extHost().queueLarkDecision(thread, trigger, decision); err != nil {
					log.Printf("lark-bot: queue decision %s: %v", decision, err)
				}
			}(w.Thread, w.ConvTrigger)
		}
		return
	}
	bin := shellQuote(sp.promptBin(sp.routerOnLocked()))
	audience := "the human also sees it as a card in chat"
	if entry.quietAsk() {
		audience = fmt.Sprintf("you have %ds to handle this quietly before it is shown to the human", int(bypassDialogGrace.Seconds()))
	}
	if entry.Ask.Folded {
		sp.ingestWorkerDecisionLocked(w, decision, fmt.Sprintf(
			"worker %s is BLOCKED on a dialog in its terminal (decision entry %s; %s). %s\nScreen:\n%s\nTo reject, run %s answer %s esc or choose No.",
			w.Name, decision, audience, dialogTruncatedTextEN, summary, bin, w.Name))
		return
	}
	sp.ingestWorkerDecisionLocked(w, decision,
		fmt.Sprintf("worker %s is BLOCKED on a dialog in its terminal (decision entry %s; %s). Screen:\n%s%s\nIf the answer follows from what the human asked, or is routine, answer it yourself: `%s answer %s <choice>`. Leave it to the human only when it is theirs to decide (see ROUTER.md).", w.Name, decision, audience, summary, choicesText(dialog), bin, w.Name))
}

func (sp *Super) workerDialogCurrentLocked(w *Worker, pane string) bool {
	return sp.st.Workers[w.Name] == w && !w.Ended && w.PaneID == pane && w.Status == "blocked" &&
		!sp.answering[pane] && time.Since(sp.lastAnswer[pane]) >= dialogRedraw
}

func (sp *Super) clearConvTrigger(w *Worker, trigger string) {
	sp.clearConvTriggerWithCleanup(w, trigger, true)
}

func (sp *Super) clearConvTriggerWithCleanup(w *Worker, trigger string, recallProgress bool) {
	var convID, progressRef, progressMsgID string
	sp.mu.Lock()
	if sp.st.Workers[w.Name] != w || w.ConvTrigger != trigger {
		sp.mu.Unlock()
		return
	}
	if recallProgress {
		_, convID, _ = channelOf(w.Thread)
		progressRef, progressMsgID = w.ConvProgressRef, w.ConvProgressMsgID
	}
	w.ConvTrigger = ""
	w.clearConvProgressState()
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		log.Printf("worker %s: save completed conversation turn: %v", w.Name, err)
	}
	sp.mu.Unlock()
	if recallProgress {
		sp.cleanupConvProgressAsync(convID, trigger, progressRef, progressMsgID)
	}
}

// workerAgentError reads the bottom of a worker's terminal after a turn and
// returns only the stop message, treating an unreadable terminal as no stop.
// Callers that must distinguish a read failure from a clean screen use
// workerAgentErrorAndScreen directly.
func (sp *Super) workerAgentError(ctx context.Context, w *Worker, summary string) string {
	msg, _, _ := sp.workerAgentErrorAndScreen(ctx, w, summary)
	return msg
}

// workerAgentErrorAndScreen reads the bottom of a worker's terminal after a
// turn: what its agent printed when it gave up, or "". The third result reports
// whether the terminal was actually read; a failed read must never look like a
// clean screen. A line that is also in its last message is the work talking
// about such things, not the agent.
// screenReadFailLogInterval bounds how often one worker's unreadable-terminal
// warning is emitted while a node stays unreachable across ticks.
const screenReadFailLogInterval = time.Minute

func (sp *Super) workerAgentErrorAndScreen(ctx context.Context, w *Worker, summary string) (msg string, screen string, readable bool) {
	if w.PaneID == "" {
		return "", "", false
	}
	rr, err := sp.s.herdr.Read(ctx, w.PaneID, "recent_unwrapped", "text", 40)
	if err != nil {
		// Settlement still parks on an unreadable pane (see workerSettled); the
		// log only diagnoses it, so throttle per worker instead of emitting on
		// every tick. A later successful read clears the marker so a fresh
		// outage logs again immediately.
		shouldLog := false
		sp.mu.Lock()
		now := sp.now()
		last := sp.screenReadFailAt[w.Name]
		if last.IsZero() || now.Sub(last) >= screenReadFailLogInterval {
			ensureMap(&sp.screenReadFailAt)
			sp.screenReadFailAt[w.Name] = now
			shouldLog = true
		}
		sp.mu.Unlock()
		if shouldLog {
			log.Printf("worker %s: terminal unreadable while settling turn, keep waiting: %v", w.Name, err)
		}
		return "", "", false
	}
	sp.mu.Lock()
	delete(sp.screenReadFailAt, w.Name)
	sp.mu.Unlock()
	return agentStopLine(rr.Text, summary), rr.Text, true
}
