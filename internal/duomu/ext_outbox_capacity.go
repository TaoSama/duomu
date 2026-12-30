package duomu

import (
	"errors"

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
	_, _, _, err := h.sendOutMessageInternal(thread, text, extproto.KindProgress, runInfo{}, trigger, nil, nil, nil, "", 0, mode)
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
