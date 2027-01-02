package duomu

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	convProgressInterval     = 10 * time.Minute
	larkxConvProgressFirst   = 40 * time.Second
	larkxConvProgressRefresh = 60 * time.Second
	larkProgressActionWait   = 15 * time.Second
)

type convProgressNotice struct {
	worker    string
	convID    string
	thread    string
	trigger   string
	text      string
	larkx     bool
	editRef   string
	editMsgID string
}

type convProgressAttempt struct {
	notice   convProgressNotice
	previous time.Time
}

func (w *Worker) clearConvProgressState() {
	w.ConvStartedAt = time.Time{}
	w.ConvProgressAt = time.Time{}
	w.ConvProgressRef = ""
	w.ConvProgressMsgID = ""
	w.BackgroundLog = 0
}

// sendConvProgress reports active external-conversation turns through the
// ordinary anchored outbox (and for larkx, sends one lightweight placeholder
// after 40s then refreshes it in place at most once per minute). It never
// reads the terminal or lets the agent send its own intermediate narration.
func (sp *Super) sendConvProgress() {
	ext := sp.extHost()
	if sp == nil || ext == nil || ext.isStopped() || sp.lifetime().Err() != nil {
		return
	}
	now := sp.now()
	sp.mu.Lock()
	attempts := make([]convProgressAttempt, 0)
	for name, w := range sp.st.Workers {
		if w == nil || w.Conv == "" || w.ConvTrigger == "" {
			continue
		}
		notice, previous, ok := sp.prepareConvProgressLocked(name, now)
		if !ok {
			continue
		}
		notice.worker = name
		w.ConvProgressAt = now
		attempts = append(attempts, convProgressAttempt{notice: notice, previous: previous})
	}
	if len(attempts) == 0 {
		sp.mu.Unlock()
		return
	}
	sp.changed()
	// Persist all attempts before enqueueing. A hub restart may skip a notice,
	// but cannot send the same interval twice.
	if err := sp.flushLocked(); err != nil {
		for _, attempt := range attempts {
			sp.st.Workers[attempt.notice.worker].ConvProgressAt = attempt.previous
		}
		sp.changed()
		sp.mu.Unlock()
		log.Printf("save %d conversation progress attempts: %v", len(attempts), err)
		return
	}
	sp.mu.Unlock()
	for _, attempt := range attempts {
		n := attempt.notice
		switch {
		case n.larkx && n.editMsgID != "":
			go ext.editLarkProgress(n.convID, n.trigger, n.editRef, n.editMsgID, n.text)
		case n.larkx:
			out, reused, err := ext.sendOutAutoProgress(n.thread, n.text, n.trigger)
			if err != nil {
				log.Printf("worker %s: queue larkx progress placeholder: %v", n.worker, err)
				continue
			}
			if out != nil {
				sp.recordConvProgressOutbox(n.worker, n.convID, n.trigger, out.Ref)
				if reused && out.State == extproto.DeliverySent && out.MessageID != "" && !out.ProgressRecalled {
					go ext.editLarkProgress(n.convID, n.trigger, out.Ref, out.MessageID, n.text)
				}
			}
		default:
			if _, err := ext.sendOutMessage(n.thread, n.text, extproto.KindProgress, runInfo{}, n.trigger, nil, nil); err != nil {
				log.Printf("worker %s: queue conversation progress: %v", n.worker, err)
			}
		}
	}
}

func convProgressDue(started, last, now time.Time) bool {
	due := started.Add(convProgressInterval)
	if last.After(started) {
		due = last.Add(convProgressInterval)
	}
	return !now.Before(due)
}

func larkxConvProgressDue(started, last time.Time, hasPlaceholder bool, now time.Time) bool {
	if !hasPlaceholder {
		due := started.Add(larkxConvProgressFirst)
		if last.After(started) {
			due = last.Add(larkxConvProgressRefresh)
		}
		return !now.Before(due)
	}
	due := started.Add(larkxConvProgressRefresh)
	if last.After(started) {
		due = last.Add(larkxConvProgressRefresh)
	}
	return !now.Before(due)
}

func larkxConvProgressText(w *Worker, elapsed time.Duration) string {
	dur := elapsedText(elapsed)
	switch {
	case w.compacting:
		return fmt.Sprintf("处理中（已进行 %s）：正在整理上下文，完成后将直接回复。", dur)
	case w.Status == "blocked":
		return fmt.Sprintf("处理中（已进行 %s）：正在等待例行操作确认，完成后将直接回复。", dur)
	default:
		return fmt.Sprintf("处理中（已进行 %s）…", dur)
	}
}

func (sp *Super) prepareConvProgressLocked(name string, now time.Time) (convProgressNotice, time.Time, bool) {
	w := sp.st.Workers[name]
	if w == nil || w.Ended || w.Stopped || w.stopping || w.BotAgentRetiring || w.Conv == "" || w.ConvTrigger == "" || isDocWorker(w) {
		return convProgressNotice{}, time.Time{}, false
	}
	// Human-blocked, settled and automatic-retry waits are not executing.
	if !w.ResumeAt.IsZero() || w.BusySince.IsZero() && w.Background == nil {
		return convProgressNotice{}, time.Time{}, false
	}
	ext, convID, ok := channelOf(w.Thread)
	if !ok {
		return convProgressNotice{}, time.Time{}, false
	}
	isLarkx := ext == larkxID
	hasPlaceholder := w.ConvProgressRef != "" || w.ConvProgressMsgID != ""
	dueCheck := func(started time.Time) bool {
		if isLarkx {
			return larkxConvProgressDue(started, w.ConvProgressAt, hasPlaceholder, now)
		}
		return convProgressDue(started, w.ConvProgressAt, now)
	}
	started := w.ConvStartedAt
	// New turns carry their start in memory: avoid scanning the trigger ledger
	// and SQLite on every tick before a notice is due.
	if !started.IsZero() && !dueCheck(started) {
		return convProgressNotice{}, time.Time{}, false
	}
	t, err := sp.deliveryTriggerLocked(w.ConvTrigger)
	if err != nil {
		log.Printf("worker %s: read conversation progress trigger: %v", name, err)
		return convProgressNotice{}, time.Time{}, false
	}
	if t == nil || t.effectiveExtThread() != w.Thread || t.Status != "delivered" {
		return convProgressNotice{}, time.Time{}, false
	}
	if t.DraftToMain && sp.draftSilences(t) {
		return convProgressNotice{}, time.Time{}, false
	}
	if isLarkx && (t.Source == watchSource || t.WatchRuleID != "") {
		return convProgressNotice{}, time.Time{}, false
	}
	if started.IsZero() {
		// Backfill workers saved before ConvStartedAt existed, then keep the
		// original start stable across status changes and automatic retries.
		if attempt, ok := t.Deliveries[w.Name]; ok {
			started = attempt.At
		}
		if started.IsZero() && t.Receipt != nil && t.Receipt.Started != nil {
			started = *t.Receipt.Started
		}
		if started.IsZero() {
			started = w.TurnAt
		}
		if !started.IsZero() {
			w.ConvStartedAt = started
			sp.changed()
		}
	}
	if started.IsZero() || !dueCheck(started) {
		return convProgressNotice{}, time.Time{}, false
	}
	if isLarkx {
		editRef, editMsgID := w.ConvProgressRef, w.ConvProgressMsgID
		var existing *OutboxItem
		if ext := sp.extHost(); ext != nil {
			if editRef != "" {
				existing = ext.store.out(editRef)
			}
			if existing == nil {
				existing = ext.store.autoProgressOut(convID, w.ConvTrigger)
			}
		}
		if existing != nil {
			if w.ConvProgressRef != existing.Ref {
				w.ConvProgressRef = existing.Ref
				editRef = existing.Ref
				sp.changed()
			}
			if existing.State == extproto.DeliverySent && existing.MessageID != "" && w.ConvProgressMsgID != existing.MessageID {
				w.ConvProgressMsgID = existing.MessageID
				editMsgID = existing.MessageID
				sp.changed()
			}
			if existing.ProgressRecalled {
				return convProgressNotice{}, time.Time{}, false
			}
			if !hasPlaceholder {
				hasPlaceholder = true
				if !larkxConvProgressDue(started, w.ConvProgressAt, true, now) {
					return convProgressNotice{}, time.Time{}, false
				}
			}
			if existing.State != extproto.DeliverySent || existing.MessageID == "" {
				// Placeholder was already persisted for this (conv, trigger) but
				// has no confirmed message ID yet (pending, failed, expired, or
				// uncertain): never send a duplicate message.
				return convProgressNotice{}, time.Time{}, false
			}
			editMsgID = existing.MessageID
		} else if hasPlaceholder && editMsgID == "" {
			// Worker tracks a placeholder ref whose outbox row is missing or
			// unconfirmed: never send a duplicate message.
			return convProgressNotice{}, time.Time{}, false
		}
		return convProgressNotice{
			convID:    convID,
			thread:    w.Thread,
			trigger:   w.ConvTrigger,
			text:      larkxConvProgressText(w, now.Sub(started)),
			larkx:     true,
			editRef:   editRef,
			editMsgID: editMsgID,
		}, w.ConvProgressAt, true
	}
	current := "继续处理本轮请求并核对工具结果"
	if subject := clip(oneLine(larkThreadText(t)), 48); subject != "" {
		current = fmt.Sprintf("继续处理「%s」并核对工具结果", subject)
	}
	completed := "请求接收与前序执行，详细结果会随最终答复汇总"
	switch {
	case w.compacting:
		current = "整理本轮上下文，随后继续处理请求"
	case w.Status == "blocked":
		current = "等待例行操作确认，随后继续处理请求"
	}
	text := fmt.Sprintf("进度：本轮已进行 %d 分钟。已完成：%s。当前：%s。",
		int(now.Sub(started)/time.Minute), completed, current)
	return convProgressNotice{convID: convID, thread: w.Thread, trigger: w.ConvTrigger, text: text}, w.ConvProgressAt, true
}

func (sp *Super) isConvProgressTurnActive(convID, trigger string) bool {
	if sp == nil || convID == "" || trigger == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.stopping || w.ConvTrigger != trigger {
			continue
		}
		if _, wConv, ok := channelOf(w.Thread); ok && wConv == convID {
			return true
		}
	}
	return false
}

// noteConvProgressSent records the Feishu message ID for an active larkx
// placeholder. If the turn already settled before the send completed, it
// returns stale=true so the caller can immediately recall the late placeholder.
func (sp *Super) noteConvProgressSent(convID, trigger, ref, msgID string) bool {
	if sp == nil || convID == "" || trigger == "" || msgID == "" {
		return false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.st.Workers {
		if w == nil || w.Ended || w.Stopped || w.stopping || w.ConvTrigger != trigger {
			continue
		}
		if _, wConv, ok := channelOf(w.Thread); !ok || wConv != convID {
			continue
		}
		if w.ConvProgressRef != "" && w.ConvProgressRef != ref {
			continue
		}
		w.ConvProgressRef = ref
		w.ConvProgressMsgID = msgID
		sp.changed()
		if err := sp.flushLocked(); err != nil {
			log.Printf("worker %s: save progress placeholder message id: %v", w.Name, err)
		}
		return false
	}
	return true
}

func (sp *Super) recordConvProgressOutbox(workerName, convID, trigger, ref string) {
	if sp == nil || ref == "" {
		return
	}
	var recallMsgID string
	sp.mu.Lock()
	if cur := sp.st.Workers[workerName]; cur != nil && !cur.Ended && !cur.Stopped && cur.ConvTrigger == trigger {
		ext := sp.extHost()
		if cur.ConvProgressRef == "" {
			cur.ConvProgressRef = ref
			if ext != nil {
				if stored := ext.store.out(ref); stored != nil && stored.State == extproto.DeliverySent && stored.MessageID != "" {
					cur.ConvProgressMsgID = stored.MessageID
				}
			}
			sp.changed()
			if err := sp.flushLocked(); err != nil {
				log.Printf("worker %s: save progress placeholder ref: %v", workerName, err)
			}
		}
	} else if ext := sp.extHost(); ext != nil {
		if stored := ext.store.out(ref); stored != nil && stored.State == extproto.DeliverySent && stored.MessageID != "" {
			recallMsgID = stored.MessageID
		}
	}
	sp.mu.Unlock()
	if ext := sp.extHost(); recallMsgID != "" && ext != nil && !ext.isStopped() && sp.lifetime().Err() == nil {
		ext.store.enqueueProgressRecall(convID, recallMsgID, ref, trigger, sp.now())
		go ext.recallLarkProgress(convID, ref, recallMsgID)
	}
}

func (sp *Super) cleanupConvProgressAsync(convID, triggerID, ref, msgID string) {
	ext := sp.extHost()
	if sp == nil || ext == nil || ext.isStopped() || sp.lifetime().Err() != nil || !strings.HasPrefix(convID, larkxID+":") {
		return
	}
	if msgID == "" && ref == "" && triggerID == "" {
		return
	}
	// Persist durable recall intent synchronously so a crash or connector
	// disconnect before the async RPC runs still recovers on reconnect.
	now := sp.now()
	id := msgID
	if id == "" && ref != "" {
		if stored := ext.store.out(ref); stored != nil && stored.State == extproto.DeliverySent && !stored.ProgressRecalled {
			id = stored.MessageID
		}
	}
	if id != "" {
		ext.store.enqueueProgressRecall(convID, id, ref, triggerID, now)
	} else if triggerID != "" {
		for _, p := range ext.store.sentAutoProgressOuts(convID, triggerID) {
			ext.store.enqueueProgressRecall(p.Conv, p.MessageID, p.Ref, p.Trigger, now)
		}
	}
	go func(ext *extHost) {
		if ext.isStopped() || sp.lifetime().Err() != nil {
			return
		}
		if id != "" {
			ext.recallLarkProgress(convID, ref, id)
			return
		}
		if triggerID != "" {
			ext.recallLarkProgressForTrigger(convID, triggerID)
		}
	}(ext)
}
