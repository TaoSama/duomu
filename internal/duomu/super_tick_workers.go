package duomu

import (
	"fmt"
	"time"
)

type workerTickResult struct {
	w           *Worker
	blocked     bool
	draft       string
	interrupted bool
	exited      bool // it left before the turn it was answering settled
	evidence    []deliveryEvidenceJob
}

// noAgentCheck is a worker whose pane has reported an empty agent past the
// grace window. The pane/screen/transcript cross-check runs outside the Super
// lock in the tick's IO phase, so a transient herdr detector drop cannot fail
// a still-running worker.
type noAgentCheck struct {
	w     *Worker
	pane  string
	since time.Time
}

const (
	// workerMissThreshold is the number of consecutive live-list misses
	// (3 ticks ≈ 4.5s) required before a settled worker is treated as gone.
	workerMissThreshold = 3
	// workerStartGrace protects a worker that has never been observed alive
	// from a live snapshot taken before its launch completed.
	workerStartGrace = 8 * time.Second
)

func (w *Worker) needsSessionConfirmation() bool {
	return kinds[w.Kind] == "codex" && !w.SessionConfirmed
}

func (w *Worker) setSession(session string) {
	confirm := w.needsSessionConfirmation()
	if w.StopSession == "" {
		w.StopSession = session
	}
	// Older Codex workers may have saved a title guess as their first session.
	// An explicit resume has no FirstSession and keeps that distinction.
	if w.Session == "" || (confirm && w.FirstSession != "") {
		w.FirstSession = session
	}
	if confirm {
		w.SessionConfirmed = true
	}
	w.Session = session
}

func (sp *Super) tickWorkersLocked(now time.Time, paused bool, settled map[string]*Worker, live map[string]liveAgent, answered, unconfirmed, away map[string]bool) (fin []workerTickResult, dead, resumes []*Worker, noAgentChecks []noAgentCheck) {
	return sp.tickWorkersWithSamplesLocked(now, paused, settled, live, answered, unconfirmed, away, nil)
}

func (sp *Super) tickWorkersWithSamplesLocked(now time.Time, paused bool, settled map[string]*Worker, live map[string]liveAgent, answered, unconfirmed, away map[string]bool, samples map[string]tickAgentSample) (fin []workerTickResult, dead, resumes []*Worker, noAgentChecks []noAgentCheck) {
	ensureMap(&sp.workerMissed)
	ensureMap(&sp.workerMissingSince)
	ensureMap(&sp.workerMissSample)
	ensureMap(&sp.workerSeenLive)
	for _, w := range sp.st.Workers {
		// A bypass relaunch closes the old workspace and re-launches the agent,
		// which can outlast the gone-debounce window: hold all tick transitions
		// (including absent-pane detection) until the relaunch settles.
		if w.Stopped || w.stopping || w.launching || sp.bypassRelaunching[w.Name] || sp.isPendingStartingRecoveryLocked(w) {
			continue
		}
		if w.Ended {
			// herdr restored its pane (a herdr restart or update): it's back.
			if a, ok := live[w.Name]; ok && a.Status != compacting && w.Status == "gone" && w.PaneID != "" && a.Pane == w.PaneID {
				next := *w
				next.Ended, next.EndedAt, next.Status, next.DiedMidTurn, next.ExitKnown = false, time.Time{}, a.Status, false, false
				next.compacting, next.busyPhase = false, busyPhaseNone
				if a.Status == "working" {
					next.BusySince = now
				} else {
					next.BusySince = time.Time{}
					if a.Status == "blocked" && !sp.workerAskQuietLocked(&next) {
						next.busyPhase = busyPhaseHumanPaused
					}
				}
				next.clearResume()
				next.ShellCleanup = "" // a later exit gets its own leftover cleanup
				// A completion while the pane was gone belongs to the old turn.
				if a.CompletionSeq > 0 {
					next.CompletionSeq = a.CompletionSeq
				}
				switch {
				case a.Status == "done" || a.Status == "idle":
					if !sp.clearDraftTurnLocked(w, next) {
						continue
					}
					sp.failWorkerConvTurnLocked(w, docWorkerExited)
				case w.DraftTrigger == "" || a.Status == "working" || a.Status == "blocked":
					*w = next
				default:
					continue // wait until herdr knows whether the draft turn is still running
				}
				sp.ingestWorkerEventLocked(w.Thread, w.Name, fmt.Sprintf("worker %s is back: herdr restored its pane (status %s).", w.Name, a.Status), w.Name+" 回来了（herdr 恢复了它的窗格）", "info")
				// A restored pane may run a freshly spawned (bare) process under
				// the same pane id: argv verification must start from scratch.
				sp.invalidateBypassVerificationLocked(w.PaneID)
				sp.workerSeenLive[w.Name] = true
				delete(sp.workerMissed, w.Name)
				delete(sp.workerMissingSince, w.Name)
				delete(sp.workerMissSample, w.Name)
				sp.changed()
			}
			continue
		}
		a, alive := live[w.Name]
		if alive && settled[w.Name] != nil && settled[w.Name] != w {
			continue // stale live snapshot from a previous generation of this name
		}
		if !alive && (unconfirmed[w.Name] || away[w.Machine] || (answered != nil && !answered[w.Machine]) || sp.taskWorkerOfflineLocked(w, answered)) {
			continue // its computer didn't answer: it may well be running
		}
		if !alive {
			if w.Status == "unknown" && w.PaneID == "" && now.Sub(w.CreatedAt) < workerLaunchWait {
				continue // a launch interrupted by a hub restart can still be naming its agent
			}
			if w.Status != "starting" && w.Status != "failed" && settled[w.Name] == w {
				// A snapshot taken before the worker was ever seen alive cannot
				// prove its pane is gone: give a fresh launch a short grace.
				// A worker that already produced a completion or a report has
				// independent evidence of having run, so it gets no grace.
				if !sp.workerSeenLive[w.Name] && w.CompletionSeq == 0 && w.ReportAt.IsZero() && now.Sub(w.CreatedAt) < workerStartGrace {
					continue
				}
				// Absorb single-frame herdr/tunnel glitches: require several
				// consecutive independent samples before declaring the worker gone.
				var sample tickAgentSample
				if samples != nil {
					var ok bool
					sample, ok = samples[w.Machine]
					if !ok || (sample.ver.zero() && sample.sampledAt.IsZero()) {
						continue
					}
				}
				if prev, ok := sp.workerMissSample[w.Name]; ok && prev.sameOrOlder(sample) {
					continue
				}
				if sp.workerMissingSince[w.Name].IsZero() {
					sp.workerMissingSince[w.Name] = now
				}
				sp.workerMissSample[w.Name] = sample
				// Never transition a worker to "gone" on a cached watch snapshot
				// alone: cap at workerMissThreshold-1 so the next tick performs
				// a live agent.list confirmation RPC first.
				if sample.cached && sp.workerMissed[w.Name]+1 >= workerMissThreshold {
					sp.workerMissed[w.Name] = workerMissThreshold - 1
					continue
				}
				sp.workerMissed[w.Name]++
				if sp.workerMissed[w.Name] < workerMissThreshold {
					continue
				}
				missingSince := sp.workerMissingSince[w.Name]
				delete(sp.workerMissed, w.Name)
				delete(sp.workerMissingSince, w.Name)
				delete(sp.workerMissSample, w.Name)
				sp.invalidateBypassVerificationLocked(w.PaneID)
				w.DiedMidTurn = w.midTurn()
				w.markEnded(missingSince)
				w.Status = "gone"
				w.Background = nil
				sp.clearRouterSendFailSummaryLocked(w.Name)
				sp.onWorkerEndedLocked(w, now)
				if w.DraftTrigger != "" {
					fin = append(fin, workerTickResult{w: w, draft: w.DraftTrigger, interrupted: true})
				}
				if w.ConvTrigger != "" && isDocWorker(w) {
					dead = append(dead, w)
					continue
				}
				if w.ConvTrigger != "" {
					fin = append(fin, workerTickResult{w: w, exited: true})
				}
				sp.ingestWorkerEventLocked(w.Thread, w.Name, fmt.Sprintf("worker %s exited (its herdr pane is gone).", w.Name), w.Name+" 已退出", "info")
			}
			continue
		}
		// The pane answered this tick: clear the absence debounce and remember
		// that this generation has been observed alive.
		sp.workerSeenLive[w.Name] = true
		if sp.workerMissed[w.Name] > 0 {
			w.ExitKnown = false // it had not exited after all
		}
		delete(sp.workerMissed, w.Name)
		delete(sp.workerMissingSince, w.Name)
		delete(sp.workerMissSample, w.Name)
		// No agent in the pane for a while: it failed to start (a broken
		// install, a bad flag) or quit. Messages for it would wait forever.
		if a.stillStarting() {
			delete(sp.noAgent, w.Name)
			continue
		}
		if a.Kind == "" {
			if settled[w.Name] != w {
				continue
			}
			since, seen := sp.noAgent[w.Name]
			if !seen {
				sp.noAgent[w.Name], since = now, now
			}
			if now.Sub(since) > 30*time.Second && now.Sub(w.CreatedAt) > 45*time.Second {
				// Defer the failure decision to the tick's IO phase so the
				// pane/screen/transcript cross-check can rescue a live worker.
				noAgentChecks = append(noAgentChecks, noAgentCheck{w: w, pane: a.Pane, since: since})
			}
			continue
		}
		delete(sp.noAgent, w.Name)
		if a.Status == compacting {
			wasCompacting := w.compacting
			changed := !wasCompacting
			w.compacting = true
			if !wasCompacting {
				humanPaused := w.busyPhase == busyPhaseHumanPaused || (w.Status == "blocked" && !sp.workerAskQuietLocked(w))
				ongoingRound := !humanPaused && (w.busyPhase == busyPhaseQuietResume || w.Status == "working" || w.Status == "starting" || (w.Status == "blocked" && sp.workerAskQuietLocked(w)))
				if humanPaused || (w.BusySince.IsZero() && !ongoingRound) {
					w.BusySince = now
					changed = true
				}
				if !(w.busyPhase == busyPhaseQuietResume && now.Sub(sp.lastAnswer[a.Pane]) < dialogRedraw) {
					w.busyPhase = busyPhaseNone
				}
			}
			if changed {
				sp.changed()
			}
			continue
		}
		if sp.workerCompactBlocksTickLocked(w, a.Pane, now) {
			continue
		}
		wasCompacting := w.compacting
		if wasCompacting {
			w.compacting = false
			sp.changed()
		}
		if a.Session != "" && (a.Session != w.Session || w.needsSessionConfirmation()) {
			sp.setWorkerSessionLocked(w, a.Session)
			sp.dirty = true
		}
		prev, prevComp := w.Status, w.CompletionSeq
		if a.CompletionSeq > 0 && a.CompletionSeq != w.CompletionSeq {
			w.CompletionSeq = a.CompletionSeq
			sp.dirty = true
		}
		if a.Status == "blocked" {
			if now.Sub(sp.lastAnswer[a.Pane]) < dialogRedraw {
				continue // give a just-answered dialog a moment to redraw
			}
			sp.markWorkerPostReportWorkLocked(w.Name)
			// Start may already have recorded "blocked". The next dialog can
			// also replace this one without changing herdr's status.
			fin = append(fin, workerTickResult{w: w, blocked: true})
			if wasCompacting && prev == "blocked" && !sp.workerAskQuietLocked(w) {
				w.BusySince = time.Time{}
				w.busyPhase = busyPhaseHumanPaused
			}
		}
		if a.Status != "blocked" || w.PaneID != a.Pane {
			w.dialogReadFailures = 0
			w.dialogGoneChecks = 0
		}
		if a.Status == "working" {
			w.workingSeenAt = now
		}
		if a.Status != prev || w.PaneID != a.Pane {
			wasHumanBlocked := prev == "blocked" && (w.busyPhase == busyPhaseHumanPaused || !sp.workerAskQuietLocked(w))
			if prev == "blocked" || a.Status != "blocked" {
				sp.settleAskLocked(w.PaneID, "", "") // answered in its terminal, or it moved on
			}
			w.Status = a.Status
			w.PaneID = a.Pane
			sp.touchWorkerActivityLocked(w.Name, now)
			sp.changed()
			switch a.Status {
			case "blocked":
				w.Background = nil
				if !sp.workerAskQuietLocked(w) {
					w.BusySince = time.Time{}
					w.busyPhase = busyPhaseHumanPaused
				} else {
					w.busyPhase = busyPhaseNone
				}
			case "working":
				w.Background = nil
				if wasCompacting {
					if w.BusySince.IsZero() && w.busyPhase == busyPhaseHumanPaused {
						w.BusySince = now
					}
				} else if wasHumanBlocked || w.busyPhase == busyPhaseHumanPaused {
					w.BusySince = now
				} else {
					keepLegacy := prev == "starting" || w.busyPhase == busyPhaseQuietResume || prev == "blocked"
					if w.BusySince.IsZero() && !keepLegacy {
						w.BusySince = now
					}
				}
				w.busyPhase = busyPhaseNone
				w.TurnAt = now
				if w.RetryBrief == "" {
					w.ResumeAt, w.ResumeProbe = time.Time{}, "" // it got going again
				}
				w.RuntimeError = false
				if prev != "starting" {
					w.LastTurnOutcome = ""
				}
			default:
				if !(a.Status == "idle" && w.busyPhase == busyPhaseQuietResume && now.Sub(sp.lastAnswer[a.Pane]) < dialogRedraw) {
					w.BusySince = time.Time{}
					w.busyPhase = busyPhaseNone
				}
			}
		} else if a.Status != "blocked" {
			if last := sp.lastAskLocked(w.PaneID); last != nil && last.Ask.Done == nil {
				sp.settleAskLocked(w.PaneID, "", "")
			}
		}
		if a.Status == "done" || a.Status == "idle" {
			quietResume := a.Status == "idle" && w.busyPhase == busyPhaseQuietResume && now.Sub(sp.lastAnswer[a.Pane]) < dialogRedraw
			if (!w.BusySince.IsZero() || w.busyPhase != busyPhaseNone) && !quietResume {
				w.BusySince = time.Time{}
				w.busyPhase = busyPhaseNone
				sp.changed()
			}
			draft := w.DraftTrigger
			docTurn := w.ConvTrigger != "" && isDocWorker(w)
			ext, _, extOK := channelOf(w.Thread)
			larkxConvTurn := w.ConvTrigger != "" && !docTurn && extOK && ext == larkxID
			completed := prev == "working" || (a.Status == "done" && prev != "blocked" &&
				(prev != "done" || (prevComp > 0 && a.CompletionSeq > prevComp)))
			interrupted := prev == "blocked" && a.CompletionSeq <= prevComp
			// Fast turns can reach idle between ticks. The completion sequence
			// still advances when herdr observed them.
			agy := externalKinds[a.Kind] == "agy"
			fastTurn := prevComp > 0 || !w.TurnAt.IsZero() || (w.Resumed > 0 && w.ResumeAt.IsZero())
			if (docTurn || ((agy || fastTurn) && prev != "blocked")) && a.CompletionSeq > prevComp {
				completed = true
			}
			if completed {
				if jobs := sp.deliveryEvidenceJobsLocked(w); len(jobs) > 0 {
					fin = append(fin, workerTickResult{evidence: jobs})
				}
			}
			switch {
			case draft != "" && (completed || prev == "blocked" || a.CompletionSeq > prevComp || w.Background != nil):
				if completed && w.Background == nil && w.RetryBrief == "" {
					// Park until background work clears. The draft trigger
					// stays attached so the agent's interim "waiting" line
					// can never be captured as the draft; finishDraftTurn
					// re-checks the wait on every tick until it settles.
					w.Background = newWorkerBackgroundWait(w, now)
					sp.dirty = true
				}
				if w.Background == nil {
					if !sp.clearDraftTurnLocked(w, *w) {
						w.Status, w.CompletionSeq = prev, prevComp
						continue
					}
				}
				fin = append(fin, workerTickResult{w: w, draft: draft, interrupted: interrupted})
			case docTurn && interrupted:
				sp.failWorkerDocTurnLocked(w, "专属助手处理已中断，请在 Duomu 查看会话")
			case draft == "" && w.Background != nil:
				if prevComp > 0 && a.CompletionSeq > prevComp {
					w.Background = newWorkerBackgroundWait(w, now)
				}
				fin = append(fin, workerTickResult{w: w})
			case draft == "" && larkxConvTurn && interrupted && w.ResumeAt.IsZero() && !quietResume:
				sp.failWorkerConvTurnLocked(w, "专属助手处理已中断，请在 Duomu 查看会话")
			case draft == "" && completed && w.RetryBrief == "" && !(agy && w.RuntimeError):
				// herdr can report completion before the agent paints its
				// footer, and an extension agent deliberately ends its turn
				// while a timer or background command is still running.
				w.Background = newWorkerBackgroundWait(w, now)
				sp.dirty = true
			}
		}
		if !paused && sp.resumeDueLocked(w, a.Status, now) {
			w.resumeSending = true
			resumes = append(resumes, w)
		}
	}
	return fin, dead, resumes, noAgentChecks
}

const workerStopTrustWindow = 2 * time.Minute

func newWorkerBackgroundWait(w *Worker, now time.Time) *workerBackgroundWait {
	var stopAt time.Time
	if !w.workingSeenAt.IsZero() && !now.Before(w.workingSeenAt) && now.Sub(w.workingSeenAt) <= workerStopTrustWindow {
		stopAt = now
	}
	w.workingSeenAt = time.Time{}
	return &workerBackgroundWait{Since: now, StopAt: stopAt, clearAt: now}
}
