package duomu

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	backgroundFooterGrace = 5 * time.Second // the input hint can cover the footer after a turn
	backgroundStall       = 20 * time.Minute

	backgroundLogUnknown = -1 // Worker.BackgroundLog when its log could not be measured
)

// workerWaiting rechecks a pending completion. Read the live footer here so
// a stale UI cache can't let a just-finished turn through.
func (sp *Super) workerWaiting(ctx context.Context, w *Worker) bool {
	sp.mu.Lock()
	name, createdAt, pending, pane := w.Name, w.CreatedAt, w.Background != nil, w.PaneID
	request, kind, session, cwd := w.ConvTrigger, canonicalKind(w.Kind), w.Session, w.Cwd
	sp.mu.Unlock()
	if !pending {
		return false
	}
	// Measured before the screen is read: whatever is logged by now was said
	// while any work the screen still shows was running.
	var logSize int64 = backgroundLogUnknown
	if request != "" {
		logCtx, cancel := context.WithTimeout(ctx, time.Second)
		if size, ok := sp.s.sessionLogSize(logCtx, pane, kind, session, cwd); ok {
			logSize = size
		}
		cancel()
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	r, err := sp.s.herdr.Read(readCtx, pane, "detection", "text", 0)
	if err != nil {
		// Keep waiting: a transiently degraded node must never settle an
		// active turn, which would publish its interim line as the answer and
		// strand the real final reply. The next tick retries the read.
		return true
	}
	// A wait only follows a finished turn, so the agent is settled: a footer
	// that still counts a shell nothing runs under is no work to wait for.
	footer := sp.s.workerBackgroundLeft(ctx, pane, backgroundFooter(r.Text), "idle")
	now := sp.now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if _, ok := sp.workerMatchesGenerationLocked(name, w, createdAt); !ok || w.Ended || w.Background == nil {
		return true
	}
	m := *w.Background
	if footer == "" {
		if m.clearAt.IsZero() {
			m.clearAt = now
			w.Background = &m
		}
		return now.Sub(m.clearAt) < backgroundFooterGrace
	}
	if request != "" && w.ConvTrigger == request && w.BackgroundLog != logSize {
		w.BackgroundLog = logSize
		sp.dirty = true
	}
	sp.markWorkerPostReportWorkLocked(name)
	m.clearAt, m.Open = time.Time{}, false
	m.StopAt = time.Time{} // active background progress invalidates the earlier turn-stop anchor
	if h := progressHash(r.Text); h != m.Hash {
		m.Hash, m.Since = h, now
	} else if !m.Stalled && now.Sub(m.Since) > backgroundStall {
		m.Stalled = true
		msg := fmt.Sprintf(
			"worker %s has been waiting for background work with no visible progress for %d minutes. Its terminal shows:\n%s", w.Name, int(backgroundStall.Minutes()), footer)
		if w.Conv != "" {
			// The extension thread is subscribed by this worker itself;
			// ingesting there loops the event back to it. Surface on the main
			// thread like other dedicated-agent failures.
			log.Print(msg)
			sp.addEntryLocked("event", mainThread, msg, w.Name, "error")
			if sp.ownerFeishuRequestLocked(w) != nil {
				sp.ingestLocked("worker", mainThread, w.Name, msg, "", "", w.Name)
			}
		} else {
			sp.ingestLocked("worker", w.Thread, w.Name, msg, "", "", w.Name)
		}
	}
	if m != *w.Background {
		w.Background = &m
		sp.dirty = true
	}
	return true
}

// clearDraftTurnLocked commits the worker transition before another request can
// enter the pane. A restart must not see the old draft attached to a new turn.
func (sp *Super) clearDraftTurnLocked(w *Worker, next Worker) bool {
	next.DraftTrigger = ""
	if w.DraftTrigger != "" {
		if err := sp.saveDeliveryStateLocked(nil, nil, &next); err != nil {
			log.Printf("worker %s: clear draft turn: %v", w.Name, err)
			return false
		}
	}
	*w = next
	return true
}

// releaseDraftTurnLocked detaches a draft turn that can no longer produce a
// result (settled, timed out, or completed externally). It clears
// DraftTrigger and releases the background wait unless a conversation turn
// still owns the pane, whose own settlement path clears the wait.
func (sp *Super) releaseDraftTurnLocked(w *Worker, triggerID string) {
	if sp.st.Workers[w.Name] != w || w.DraftTrigger != triggerID {
		return
	}
	next := *w
	if next.ConvTrigger == "" {
		next.Background = nil
	}
	if sp.clearDraftTurnLocked(w, next) {
		sp.changed()
	}
}

func (sp *Super) finishDraftTurn(ctx context.Context, w *Worker, triggerID string, interrupted bool) {
	sp.mu.Lock()
	t, err := sp.deliveryTriggerLocked(triggerID)
	snapshot := *w
	sp.mu.Unlock()
	if err != nil {
		log.Printf("worker %s: read draft trigger %s: %v", w.Name, triggerID, err)
		return
	}
	if t == nil {
		return
	}
	h := sp.extHost()
	d, err := h.lookupDraft(t.Ref)
	if err != nil {
		log.Printf("worker %s: read draft %s: %v", w.Name, t.Ref, err)
		return
	}
	if snapshot.Ended && (d == nil || !d.persisted) {
		return // inbox UI drafts keep their existing polling timeout after pane loss
	}
	if d == nil || d.Status != "pending" {
		sp.mu.Lock()
		sp.releaseDraftTurnLocked(w, triggerID)
		sp.mu.Unlock()
		return
	}
	if d.staged != nil || !interrupted && sp.workerWaiting(ctx, w) {
		return
	}
	var text, failure string
	if interrupted {
		failure = "AI 起草已中断"
	} else {
		reply := sp.convLastReplyDetails(ctx, &snapshot, "")
		text, _ = reply.finalAnswer()
		msg := ""
		if !reply.past { // the screen belongs to the turn that followed
			msg = sp.workerAgentError(ctx, &snapshot, text)
		}
		if msg != "" {
			sp.markWorkerRuntimeError(w)
			failure = "agent 出错：" + clip(msg, 200)
		} else if reply.turn == turnOpen {
			sp.mu.Lock()
			sp.awaitOpenTurnLocked(w, &snapshot)
			sp.mu.Unlock()
			return
		} else if strings.TrimSpace(text) == "" {
			failure = "没取到 agent 生成的草稿"
		}
	}
	completed, err := h.settleDraft(t.Ref, text, failure)
	if err != nil {
		log.Printf("worker %s: settle draft %s: %v", w.Name, t.Ref, err)
		return
	}
	if completed && failure == "" {
		sp.clearWorkerRecovery(w)
	}
	sp.mu.Lock()
	sp.releaseDraftTurnLocked(w, triggerID)
	sp.mu.Unlock()
}
