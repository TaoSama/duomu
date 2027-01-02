package duomu

import (
	"log"

	"github.com/TaoSama/duomu/internal/extproto"
)

func larkChatRequest(t *Trigger) bool {
	return larkReplyRequested(t) && t.Source == larkSource
}

func larkReplyRequested(t *Trigger) bool {
	return t != nil && t.Action == "respond" && isLarkSource(t.Source) && t.LarkRequest != nil && !t.LarkRequest.OtherTrigger && !isLarkDocTrigger(t) && t.WatchReplyMode == ""
}

// A failure notice is progress, not a final answer. It has no model footer
// and leaves the owner free to retry the original request from Duomu.
func (sp *Super) notifyLarkNoAnswer(request *Trigger) {
	if !larkChatRequest(request) || sp.extHost() == nil {
		return
	}
	if err := sp.extHost().sendLarkNoAnswer(request.Thread, request.ID); err != nil {
		log.Printf("lark: queue no-answer notice for %s: %v", request.ID, err)
	}
}

func (h *extHost) sendLarkNoAnswer(thread, trigger string) error {
	_, _, _, err := h.sendOutMessageInternal(thread, "这次模型没有回答，可以换个说法再试。", extproto.KindProgress, runInfo{}, trigger, nil, nil, nil, "", 0, progressMode{kind: progressNoAnswer})
	return err
}

const larkQuotaText = "助手额度暂时用完了，请稍后重试。"

func larkQuotaRequest(t *Trigger) bool {
	return larkReplyRequested(t) && capacityQueueEligible(t) && !t.DraftToMain && t.DraftAuthScope == nil &&
		(t.Status == "delivered" || t.Status == "failed" && t.ConvQuotaFallback) &&
		t.Ref != "" && t.CancelReason == "" && len(t.Deliveries) == 0 && t.ConvUnsentAnswer == ""
}

func (sp *Super) notifyLarkQuota(w, seen *Worker) {
	if sp.s == nil || sp.extHost() == nil || seen.ConvTrigger == "" || seen.DraftTrigger != "" {
		return
	}
	turn := convTurnBinding{
		w: w, createdAt: seen.CreatedAt, instance: seen.InstanceID, pane: seen.PaneID,
		session: seen.Session, trigger: seen.ConvTrigger, attempt: seen.ConvAttempt,
	}
	sp.mu.Lock()
	current := !w.stopping && w.ResumeAt.IsZero() && sp.convTurnCurrentLocked(turn) &&
		sp.isPendingExternalConvReplyLocked(w, turn.trigger)
	sp.mu.Unlock()
	if !current {
		return
	}
	sp.extHost().sendLarkQuota(seen.Thread, turn.trigger, turn.attempt)
}

func (h *extHost) sendLarkQuota(thread, trigger string, attempt uint64) {
	mode := progressMode{kind: progressCapacityTerminal, quotaAttempt: &attempt}
	_, _, _, err := h.sendOutMessageInternal(thread, larkQuotaText, extproto.KindProgress, runInfo{}, trigger, nil, nil, nil, "", 0, mode)
	if err != nil {
		log.Printf("lark: queue quota notice for %s: %v", trigger, err)
	}
}

// Check the original attempt again on reconnect. A draft continuation can
// belong to the request even when the request itself is a regular chat turn.
func (h *extHost) quotaNoticeCurrentLocked(o *OutboxItem, t *Trigger) (bool, error) {
	if !larkQuotaRequest(t) || t.ConvAttempt != *o.QuotaAttempt || h.sp.convRetryInFlight[t.ID] {
		return false, nil
	}
	// A direct action stays recorded unless it definitely did not run.
	// The hub moves successful or uncertain confirmations to OwnerDone.
	if reason, err := h.sp.convReplayBlockLocked(t.ID); err != nil || reason != "" {
		return false, err
	}
	if len(t.OwnerDone) != 0 {
		return false, nil
	}
	if len(t.OwnerApproved) != 0 {
		conv, ok := h.store.conv(o.Conv)
		if !ok {
			return false, nil
		}
		plan := h.sp.ownerConfirmRetryPlanLocked(conv, topicOf(t.Thread), t)
		if plan.Succeeded > 0 || plan.Uncertain > 0 {
			return false, nil
		}
	}
	for _, other := range h.sp.st.Workers {
		if other != nil && other.ConvTrigger == t.ID && !other.Ended && !other.Stopped && other.LastFailedTrigger != t.ID {
			return false, nil
		}
	}
	var drafted bool
	err := h.sp.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM inbox_drafts
		WHERE json_extract(data, '$.continuation.request.id') = ?)
		OR EXISTS(SELECT 1 FROM entries WHERE thread = ? AND n > ?
		AND json_extract(data, '$.inbox_reminder.draft_for') = ?)`, t.ID, mainThread, idNum(t.ID), t.ID).Scan(&drafted)
	return !drafted, err
}
