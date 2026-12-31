package duomu

import (
	"context"
	"log"
	"time"
)

// handleNoAgentTimeout runs the pane/screen/transcript liveness cross-check
// outside the Super lock before failing a worker whose pane has reported an
// empty agent past the grace window. It returns true when the worker was
// confirmed dead and transitioned to "failed", so the caller can run the
// usual workerDead follow-up.
func (sp *Super) handleNoAgentTimeout(ctx context.Context, check noAgentCheck, now time.Time) bool {
	w := check.w
	if sp == nil || w == nil {
		return false
	}
	sp.mu.Lock()
	if cur := sp.st.Workers[w.Name]; cur != w || w.Stopped || w.Ended {
		sp.mu.Unlock()
		return false
	}
	paneID := firstNonEmpty(check.pane, w.PaneID)
	kind, sess, cwd := w.Kind, w.Session, w.Cwd
	sp.mu.Unlock()

	if alive, why := sp.s.checkPaneLiveness(ctx, paneID, kind, sess, cwd, "", check.since); alive {
		sp.mu.Lock()
		if cur := sp.st.Workers[w.Name]; cur == w && !w.Stopped && !w.Ended {
			// Restart the grace window: the worker is still there, so a later
			// regression gets a fresh 30s observation period.
			sp.noAgent[w.Name] = now
			if w.PaneID == "" && paneID != "" {
				w.PaneID = paneID
			}
			log.Printf("worker %s: herdr reports no agent in %s, but liveness cross-check passed (%s); keeping alive", w.Name, paneID, why)
		}
		sp.mu.Unlock()
		return false
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if cur := sp.st.Workers[w.Name]; cur != w || w.Stopped || w.Ended {
		return false
	}
	delete(sp.noAgent, w.Name)
	// The pane is confirmed dead: its argv verification must not survive. The
	// remaining hardening maps are reaped when the failed worker is GC'd.
	sp.invalidateBypassVerificationLocked(paneID)
	w.DiedMidTurn = w.midTurn()
	w.markEnded(now)
	w.Status, w.PaneID = "failed", paneID
	w.Background = nil
	sp.onWorkerEndedLocked(w, now)
	var unsent []*Trigger
	for _, t := range sp.st.Triggers {
		if t.Status == "queued" && len(t.Deliveries) == 0 && len(t.Targets) == 1 && t.Targets[0] == w.Name {
			if t.Receipt != nil {
				unsent = append(unsent, t)
			} else {
				t.Status = "ignored"
			}
		}
	}
	sp.unavailableReceiptsLocked(unsent, "会话启动失败", paneID)
	sp.changed()
	return true
}
