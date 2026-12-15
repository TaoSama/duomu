package duomu

import (
	"fmt"
	"log"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const convProgressInterval = 10 * time.Minute

type convProgressNotice struct {
	worker  string
	thread  string
	trigger string
	text    string
}

type convProgressAttempt struct {
	notice   convProgressNotice
	previous time.Time
}

// sendConvProgress reports active external-conversation turns through the
// ordinary anchored outbox. It never reads the terminal or lets the agent send
// its own intermediate narration.
func (sp *Super) sendConvProgress() {
	if sp == nil || sp.s == nil || sp.s.ext == nil {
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
		if _, err := sp.s.ext.sendOutMessage(n.thread, n.text, extproto.KindProgress, runInfo{}, n.trigger, nil, nil); err != nil {
			log.Printf("worker %s: queue conversation progress: %v", n.worker, err)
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

func (sp *Super) prepareConvProgressLocked(name string, now time.Time) (convProgressNotice, time.Time, bool) {
	w := sp.st.Workers[name]
	if w == nil || w.Ended || w.Stopped || w.stopping || w.BotAgentRetiring || w.Conv == "" || w.ConvTrigger == "" || isDocWorker(w) {
		return convProgressNotice{}, time.Time{}, false
	}
	// Human-blocked, settled and automatic-retry waits are not executing.
	if !w.ResumeAt.IsZero() || w.BusySince.IsZero() && w.Background == nil {
		return convProgressNotice{}, time.Time{}, false
	}
	started := w.ConvStartedAt
	// New turns carry their start in memory: avoid scanning the trigger ledger
	// and SQLite on every tick before a notice is due.
	if !started.IsZero() && !convProgressDue(started, w.ConvProgressAt, now) {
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
	if started.IsZero() || !convProgressDue(started, w.ConvProgressAt, now) {
		return convProgressNotice{}, time.Time{}, false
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
	return convProgressNotice{thread: w.Thread, trigger: w.ConvTrigger, text: text}, w.ConvProgressAt, true
}
