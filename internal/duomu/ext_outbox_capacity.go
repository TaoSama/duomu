package duomu

import (
	"errors"
	"log"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Capacity notices use the original request's reply route, but never count
// as an answer. Terminal notices share the existing no-answer deduplication.
func (h *extHost) sendCapacityNotice(thread, trigger, text string, terminal bool) error {
	if trigger == "" {
		return errors.New("capacity notice requires an original request")
	}
	mode := progressCapacityWait
	if terminal {
		mode = progressCapacityTerminal
	}
	_, _, _, err := h.sendOutMessageInternal(thread, text, extproto.KindProgress, runInfo{}, trigger, nil, nil, nil, "", 0, progressMode{kind: mode})
	return err
}

// Check both at enqueue and on every attempt, including after a reconnect.
// A timeout is persisted after the notification is enqueued, so its final
// state is valid when the connector becomes available again.
func (h *extHost) checkCapacitySendLocked(o *OutboxItem, t *Trigger) (bool, error) {
	if (o.Kind == extproto.KindAnswer || o.NoAnswer) && t != nil && t.hasWaitedForCapacity() {
		o.CapacityRequest = true
	}
	if !o.CapacityRequest {
		return true, nil
	}
	ok, err := h.capacitySendCurrentLocked(o, t)
	if err == nil && !ok && o.Kind == extproto.KindAnswer {
		return false, errors.New("原请求已撤回或过期，无法发送答复")
	}
	return ok, err
}

func (h *extHost) capacitySendCurrentLocked(o *OutboxItem, t *Trigger) (bool, error) {
	if t == nil || t.Ref == "" || t.Ref != o.ReplyTo {
		return false, nil
	}
	if (t.Status == "ignored" || t.CancelReason != "") && !(o.NoAnswer && t.CancelReason == "capacity-timeout") {
		return false, nil
	}
	if o.Kind == extproto.KindProgress && !o.NoAnswer && (t.ConvCapacitySince.IsZero() || t.Status != "queued" || len(t.Deliveries) != 0) {
		return false, nil
	}
	if o.QuotaAttempt != nil {
		if ok, err := h.quotaNoticeCurrentLocked(o, t); err != nil || !ok {
			return false, err
		}
	}
	recalled, err := h.store.isMsgRecalledLocked(o.Conv, t.Ref)
	return !recalled, err
}

func (h *extHost) capacitySendCurrent(o *OutboxItem) (bool, error) {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	t, err := h.sp.deliveryTriggerLocked(o.Trigger)
	if err != nil {
		return false, err
	}
	if ok, err := h.capacitySendCurrentLocked(o, t); err != nil || !ok || o.Kind == extproto.KindAnswer {
		return ok, err
	}
	answered, err := hasActiveTriggerAnswerExec(h.sp.db, o.Conv, o.Trigger)
	return !answered, err
}

// Count only failed connector calls. An offline connector has not attempted
// delivery, and a normal answer must never inherit the notice retry budget.
func (h *extHost) retryCapacityNotice(o *OutboxItem, cause error) trySendOutcome {
	current, err := h.store.readOut(o.Ref)
	if err != nil {
		log.Printf("ext: read capacity notice %s: %v", o.Ref, err)
		return trySendItemDeferred
	}
	if current == nil || current.State != outPending {
		return trySendSettled
	}
	current.Tries++
	if current.Tries >= convNoticeMaxFailures {
		current.State, current.DoneAt, current.Reason = extproto.DeliveryFailed, time.Now(), cause.Error()
		if unreachable(cause) {
			current.State = extproto.DeliveryUncertain
		}
		_, err = h.settleOutboxTransition(current, outPending)
	} else {
		err = h.store.putOutIf(current, outPending)
	}
	if err != nil {
		log.Printf("ext: save capacity notice attempt %s: %v", o.Ref, err)
		return trySendItemDeferred
	}
	if current.State == outPending {
		return trySendItemDeferred
	}
	return trySendSettled
}
