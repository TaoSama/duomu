package duomu

import (
	"context"
	"errors"
	"log"
	"time"
)

const (
	convNoticeMaxFailures   = 3
	convCapacityRetry       = 5 * time.Second
	convCapacityTimeout     = 30 * time.Minute
	convCapacityNoticeDelay = 10 * time.Second
	convCapacityWaitingText = "正在排队，有空位后会自动处理，无需重发。"
	convCapacityExpiredText = "排队已超时，这次请求没有执行。如仍需要，请重新发送。"
)

// Keep the original durable trigger. Retrying through the router rechecks
// permissions, existing workers and the launch plan after the unlocked probe.
func (sp *Super) waitForConvCapacity(t *Trigger, err error) (handled, wake bool) {
	var full *machineWorkerLimitError
	if !errors.As(err, &full) {
		return false, false
	}
	sp.mu.Lock()
	if sp.st.trigger(t.ID) != t || t.Status != "queued" || !t.WaitForConvWorker || len(t.Deliveries) != 0 {
		sp.mu.Unlock()
		return true, false
	}
	if !sp.recordCapacityWaitLocked(t, full.machine) {
		sp.mu.Unlock()
		return true, false
	}
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), workerGCCloseTimeout)
	defer cancel()
	if !sp.hibernateForCapacity(ctx, full.machine) {
		return true, false
	}
	sp.mu.Lock()
	t.convCapacityRetryAt = time.Time{}
	sp.mu.Unlock()
	return true, true
}

func (sp *Super) recordCapacityWaitLocked(t *Trigger, machine string) bool {
	now := sp.now()
	t.convCapacityRetryAt = now.Add(convCapacityRetry)
	if !t.ConvCapacityNotified && !t.ConvCapacitySince.IsZero() {
		due := t.ConvCapacitySince.Add(convCapacityNoticeDelay)
		if now.Before(due) && t.convCapacityRetryAt.After(due) {
			t.convCapacityRetryAt = due
		}
	}
	if t.ConvCapacitySince.IsZero() || t.ConvCapacityMachine != machine {
		if !sp.updateDeliveryLocked([]*Trigger{t}, nil, func(cur *Trigger) {
			if cur.ConvCapacitySince.IsZero() {
				cur.ConvCapacitySince = now
			}
			cur.ConvCapacityMachine = machine
		}) {
			return false
		}
		log.Printf("ext: trigger %s waiting for worker slot on %q", t.ID, machine)
	}
	return true
}

// A new launch must not take a slot while an older request on this machine
// is backing off. Reusing an existing worker never needs a slot.
func (sp *Super) yieldToCapacityWaiter(t *Trigger, machine string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	// A replay keeps its position in the thread but starts waiting again.
	// Give every request in a thread the same priority across threads.
	now := sp.now()
	waiting := func(q *Trigger) bool {
		return !q.ConvCapacitySince.IsZero() && q.ConvCapacityMachine == machine && q.Status == "queued" &&
			q.WaitForConvWorker && len(q.Deliveries) == 0 && now.Sub(q.ConvCapacitySince) < convCapacityTimeout
	}
	earliest := make(map[string]time.Time)
	for _, q := range sp.st.Triggers {
		if waiting(q) {
			if since := earliest[q.Thread]; since.IsZero() || q.ConvCapacitySince.Before(since) {
				earliest[q.Thread] = q.ConvCapacitySince
			}
		}
	}
	mine := earliest[t.Thread]
	before := true
	for _, prior := range sp.st.Triggers {
		if prior == t {
			before = false
			continue
		}
		if !waiting(prior) {
			continue
		}
		if since := earliest[prior.Thread]; !mine.IsZero() && (since.After(mine) || since.Equal(mine) && !before) {
			continue
		}
		_, id, _ := channelOf(prior.Thread)
		c, ok := sp.extHost().store.conv(id)
		if !ok {
			continue
		}
		w := sp.convWorkerForLocked(c, topicOf(prior.Thread), servesOwner(c, prior))
		if w != nil && !w.Ended && !w.BotAgentRetiring && workerMatchesAlias(w, prior.Alias) {
			continue
		}
		if t.Status == "queued" && t.WaitForConvWorker && sp.st.trigger(t.ID) == t {
			if !sp.recordCapacityWaitLocked(t, machine) {
				return true
			}
			prior.convCapacityRetryAt = time.Time{}
			sp.wakeRouterLoop()
		}
		return true
	}
	return false
}

// A follow-up can launch on another node while a retry waits. Only a
// session created after queueing can be that follow-up, never the old one.
// Keep the channel override until the new session has finished and stopped.
func (sp *Super) holdCapacityFollowUpLocked(t *Trigger, live []*Worker) bool {
	if t.ConvChannel == nil || t.ConvCapacitySince.IsZero() || len(live) != 1 {
		return false
	}
	w := live[0]
	if !w.CreatedAt.After(t.ConvCapacitySince) || w.Ended || w.ConvTrigger == t.ID {
		return false
	}
	if w.BotAgentRetiring || sp.convWorkerBusyLocked(w, t.ID, t.Thread) {
		return true
	}
	if w.TurnAt.IsZero() {
		// The new worker may be live one tick before its first delivery.
		for _, other := range sp.st.Triggers {
			if other != t && other.Thread == t.Thread && other.Status == "queued" && other.WaitForConvWorker && other.ConvChannel == nil {
				return true
			}
		}
		return false
	}
	sp.retireBotAgentLocked(w)
	return true
}

// A failed queued retry needs a terminal notice even if a slot opened
// before the waiting notice was due. The tick clears the flag after enqueue.
func (t *Trigger) failConvLaunch() {
	t.Status = "failed"
	t.ConvChannel = nil
	t.ConvRetryWorker = nil
	if t.ConvRetried && !t.ConvCapacitySince.IsZero() {
		t.ConvCapacityNotified = true
	}
}

func (t *Trigger) resetCapacityWait() {
	t.ConvCapacityMachine = ""
	t.ConvCapacityReplayed = t.hasWaitedForCapacity()
	t.ConvCapacitySince, t.ConvCapacityNotified = time.Time{}, false
	t.convCapacityRetryAt, t.convCapacityNoticeRetryAt = time.Time{}, time.Time{}
}

func (t *Trigger) hasWaitedForCapacity() bool {
	return t.ConvCapacityReplayed || !t.ConvCapacitySince.IsZero()
}

// A recalled request must not launch a worker or produce a timeout notice.
func (sp *Super) holdCapacityWaitLocked(t *Trigger, conv, key string, paused, hasWorker bool) bool {
	h := sp.extHost()
	recalled, err := h.store.isMsgRecalledLocked(conv, t.Ref)
	if err != nil {
		log.Printf("ext: check recall for queued trigger %s: %v", t.ID, err)
		t.convCapacityRetryAt = sp.now().Add(convCapacityRetry)
		return true
	}
	if recalled {
		sp.cancelCapacityWaitLocked(t, "recalled")
		return true
	}
	if hasWorker || t.ConvCapacitySince.IsZero() || sp.now().Sub(t.ConvCapacitySince) < convCapacityTimeout {
		return false
	}
	if !paused {
		sp.startCapacityNoticeLocked(t, key, true)
	}
	return true
}

func capacityQueueEligible(t *Trigger) bool {
	return !isLarkDocTrigger(t) && t.WatchRuleID == "" && t.DraftRequest == nil && isLarkSource(t.Source)
}

// Serialize notifications with launch. The outbox deduplicates by trigger
// even after a crash between enqueueing a notice and saving the trigger.
func (sp *Super) startCapacityNoticeLocked(t *Trigger, key string, expired bool) bool {
	if t.ConvCapacitySince.IsZero() {
		return false
	}
	if expired && t.ConvTerminalFailures >= convNoticeMaxFailures {
		sp.cancelCapacityWaitLocked(t, "capacity-timeout")
		return true
	}
	if !expired && t.ConvNoticeFailures >= convNoticeMaxFailures {
		return false
	}
	if sp.now().Before(t.convCapacityNoticeRetryAt) {
		return expired
	}
	if !expired && (t.ConvCapacityNotified || sp.now().Sub(t.ConvCapacitySince) < convCapacityNoticeDelay) {
		return false
	}
	h := sp.extHost()
	tok := h.startingSeq.Add(1)
	if _, busy := h.starting.LoadOrStore(key, tok); busy {
		return true
	}
	text := convCapacityWaitingText
	if expired {
		text = convCapacityExpiredText
	}
	go func(id, thread string, since time.Time) {
		err := h.sendCapacityNotice(thread, id, text, expired)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		h.starting.CompareAndDelete(key, tok)
		if sp.st.trigger(id) != t || t.Status != "queued" || len(t.Deliveries) != 0 || t.ConvCapacitySince != since {
			return
		}
		if err != nil {
			log.Printf("ext: queue capacity notice for %s: %v", id, err)
			sp.noteCapacityNoticeFailureLocked(t, expired)
			t.convCapacityNoticeRetryAt = sp.now().Add(convCapacityRetry)
			sp.wakeRouterLoop()
			return
		}
		if expired {
			sp.cancelCapacityWaitLocked(t, "capacity-timeout")
		} else if sp.updateDeliveryLocked([]*Trigger{t}, nil, func(cur *Trigger) { cur.ConvCapacityNotified = true }) {
			sp.wakeRouterLoop()
		}
	}(t.ID, t.Thread, t.ConvCapacitySince)
	return true
}

func (sp *Super) notifyCapacityFailureLocked(t *Trigger) {
	if t == nil || !t.ConvCapacityNotified || t.ConvTerminalFailures >= convNoticeMaxFailures || sp.s == nil || sp.extHost() == nil || sp.now().Before(t.convCapacityRetryAt) {
		return
	}
	t.convCapacityRetryAt = sp.now().Add(convCapacityRetry)
	go func(thread, id string) {
		if err := sp.extHost().sendLarkNoAnswer(thread, id); err != nil {
			log.Printf("ext: queue failure notice for %s: %v", id, err)
			sp.mu.Lock()
			if sp.st.trigger(id) == t {
				sp.noteCapacityNoticeFailureLocked(t, true)
			}
			sp.mu.Unlock()
			return
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if sp.st.trigger(id) == t && t.ConvCapacityNotified {
			sp.updateDeliveryLocked([]*Trigger{t}, nil, func(cur *Trigger) { cur.ConvCapacityNotified = false })
		}
	}(t.Thread, t.ID)
}

func (sp *Super) cancelCapacityWaitLocked(t *Trigger, reason string) {
	if sp.updateDeliveryLocked([]*Trigger{t}, nil, func(cur *Trigger) {
		cur.Status, cur.CancelReason = "ignored", reason
		cur.ConvChannel, cur.Targets = nil, nil
	}) {
		sp.changed()
	}
}

func (sp *Super) noteCapacityNoticeFailureLocked(t *Trigger, terminal bool) {
	sp.updateDeliveryLocked([]*Trigger{t}, nil, func(cur *Trigger) {
		if terminal {
			cur.ConvTerminalFailures++
		} else {
			cur.ConvNoticeFailures++
		}
	})
}
