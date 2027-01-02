package duomu

import (
	"slices"
	"strings"
	"time"
)

const bypassDialogGrace = 28 * time.Second

// A quiet ask remains private even if it was answered during the window.
func (e *Entry) quietAsk() bool {
	return e.Ask != nil && !e.Ask.GraceUntil.IsZero()
}

func (sp *Super) workerBypassesLocked(w *Worker) bool {
	return !sp.st.Settings.AskPermissions && !w.AskPermissions && !w.Restricted && w.CwdFallback == ""
}

// larkBotDMWorkerLocked reports whether w serves a lark-bot direct chat,
// which receives interactive decision cards in Feishu instead of Router fallback.
func (sp *Super) larkBotDMWorkerLocked(w *Worker) bool {
	if w == nil || sp.s == nil || sp.extHost() == nil {
		return false
	}
	ext, id, ok := channelOf(w.Thread)
	if !ok || ext != larkBotID {
		return false
	}
	c, exists := sp.extHost().store.conv(id)
	return exists && c.Kind == "dm"
}

func (sp *Super) workerCanDeferAskLocked(w *Worker) bool {
	return sp.workerBypassesLocked(w) && !sp.larkBotDMWorkerLocked(w)
}

// Only recognized trust and routine continuation prompts get Router priority.
func routineWorkerDialog(a *Approval) bool {
	if a == nil || a.foldedScreen != "" {
		return false
	}
	labels := choiceLabels(*a)
	if trustDialogDir(*a) != "" && slices.ContainsFunc(labels, isTrustChoice) {
		return true
	}
	if len(labels) != 2 {
		return false
	}
	switch strings.ToLower(oneLine(a.Question)) {
	case "continue?", "do you want to continue?", "continue execution?", "do you want to proceed?":
		return slices.Contains(labels, "Continue") || slices.Contains(labels, "Yes") || slices.Contains(labels, "Yes, proceed")
	}
	return false
}

func (sp *Super) surfaceWorkerAskLocked(w *Worker, e *Entry, now time.Time) {
	if !e.quietAsk() || e.Ask.Done != nil || now.Before(e.Ask.GraceUntil) && sp.workerCanDeferAskLocked(w) {
		return
	}
	e.Ask.GraceUntil = time.Time{}
	if w != nil && w.Status == "blocked" {
		w.BusySince = time.Time{}
		w.busyPhase = busyPhaseHumanPaused
	}
	sp.queueNotifyLocked(e)
	sp.changed()
}

// The browser can observe a blocked pane before the worker loop reads its menu.
func (sp *Super) workerAskQuietLocked(w *Worker) bool {
	if e := sp.lastAskLocked(w.PaneID); e != nil && e.Ask.Done == nil {
		return e.quietAsk()
	}
	return sp.workerCanDeferAskLocked(w)
}
