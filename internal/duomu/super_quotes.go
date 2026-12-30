package duomu

import "strings"

// ingestWorkerEventLocked queues a worker trigger and records the hidden
// timeline event row it stands for, linking the trigger back to that row.
// Without the link, --re cannot tell that a trigger represents an invisible
// chatter/error/exit row once the worker also has a visible spawn row.
func (sp *Super) ingestWorkerEventLocked(thread, name, text, entryText, tone string) *Trigger {
	t := sp.ingestLocked("worker", thread, name, text, "", "", name)
	e := sp.addEntryLocked("event", thread, entryText, name, tone)
	if t != nil && e != nil {
		t.Entry = e.ID
		sp.markNotifyStashLocked(t, e)
	}
	return t
}

// isHiddenWorkerEventLocked mirrors the frontend workerChatter filter: event
// rows for a worker carrying chatter tones are hidden unless they are reports.
// Error-tone rows stay visible on the timeline and are not hidden here.
func isHiddenWorkerEventLocked(e *Entry) bool {
	if e == nil || e.Role != "event" {
		return false
	}
	name := strings.TrimSpace(e.Ref)
	if name == "" || name == routerName {
		return false
	}
	switch e.Tone {
	case "done", "info", "blocked":
	default:
		return false
	}
	return !strings.HasPrefix(e.Text, name+" 回报：")
}

// workerEventDereferenceable reports whether a trigger-linked event entry may
// be walked back to the spawning human message. It is broader than the
// timeline-hidden check: Router references internal lifecycle triggers (error,
// exit, quota, chatter) whose rows can be visible or hidden, but never report
// or spawn rows, which already carry their own meaning.
func workerEventDereferenceable(e *Entry, name string) bool {
	if e == nil || e.Role != "event" || e.Removed {
		return false
	}
	if strings.TrimSpace(e.Ref) != name {
		return false
	}
	if e.Tone == "spawn" || strings.HasPrefix(e.Text, name+" 回报：") {
		return false
	}
	return true
}

// workerTriggerSemanticallyHidden reports whether a worker trigger's text is
// one of the chatter/error/exit notices Router receives as an internal
// lifecycle event. Visible reports, spawn-related launch failures, and alias
// warnings stay visible.
func workerTriggerSemanticallyHidden(t *Trigger, name string) bool {
	if t == nil || t.Source != "worker" || name == "" {
		return false
	}
	raw := strings.TrimSpace(t.Text)
	if raw == "" {
		return false
	}
	if strings.HasPrefix(raw, "report from "+name+":") {
		return false
	}
	prefixes := []string{
		"worker " + name + " is back:",
		"worker " + name + " exited",
		"worker " + name + ":",
		"worker " + name + " hit a usage limit:",
		"worker " + name + " stopped on an error from its agent",
		"worker " + name + " stopped on a hard quota-exhausted 429",
		"worker " + name + " is BLOCKED on a dialog",
		"worker " + name + " has been waiting for background work",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(raw, p) {
			return true
		}
	}
	return false
}

// hiddenWorkerEventNameLocked reports the worker name when id names a worker
// lifecycle event that --re should walk back to its spawning human message.
// It accepts either a hidden timeline entry ID or a worker trigger anchored on
// such a row; linked entries are resolved through entryLocked so a row that
// has slid out of the in-memory window (still in SQLite) still resolves, with a
// semantic fallback when it cannot be loaded. Visible report/spawn rows and
// non-worker ids return "".
func (sp *Super) hiddenWorkerEventNameLocked(id string) string {
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return ""
	}
	// Entry ID path: only rows the timeline actually hides.
	if e, _ := sp.entryLocked(id); e != nil && isHiddenWorkerEventLocked(e) {
		return strings.TrimSpace(e.Ref)
	}
	t := sp.st.trigger(id)
	if t == nil || t.Source != "worker" {
		return ""
	}
	name := strings.TrimSpace(t.Ref)
	if name == "" {
		name = strings.TrimSpace(t.From)
	}
	if name == "" {
		return ""
	}
	if t.Entry != "" {
		// The linked row (memory or SQLite via entryLocked) decides. Error and
		// other lifecycle tones are dereferenceable here even though the
		// timeline may show them.
		if e, _ := sp.entryLocked(t.Entry); e != nil {
			if workerEventDereferenceable(e, name) {
				return name
			}
			return ""
		}
		// The row aged out of every store: fall through to the trigger's own shape.
	}
	if workerTriggerSemanticallyHidden(t, name) {
		return name
	}
	return ""
}

// humanOriginQuoteLocked walks a hidden worker event back to the human message
// that spawned the worker: the worker's latest spawn entry anchors the chain,
// and the nearest preceding user entry in the same thread is the originating
// message. The reverse scan matters when a worker name is reused: a forward
// scan would attribute the new generation to an older task's human message.
// Workers without a human origin (timers, webhooks, system turns) yield nil.
func (sp *Super) humanOriginQuoteLocked(name string) *Quote {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	spawnIdx := -1
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e != nil && !e.Removed && e.Role == "event" && e.Ref == name && e.Tone == "spawn" {
			spawnIdx = i
			break
		}
	}
	if spawnIdx < 0 {
		return nil
	}
	thread := sp.st.Entries[spawnIdx].Thread
	for i := spawnIdx - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil || e.Thread != thread || e.Removed {
			continue
		}
		if e.Role == "user" {
			return &Quote{Entry: e.ID, Who: "你", Text: clip(humanText(e.Text), 600)}
		}
	}
	return nil
}

// derefReplyQuoteLocked resolves a --re target. When it points at a hidden
// worker event (by entry ID or worker trigger), the quote walks back to the
// human message that spawned the worker instead of quoting an invisible row.
func (sp *Super) derefReplyQuoteLocked(id string) (*Quote, string) {
	name := sp.hiddenWorkerEventNameLocked(id)
	if name == "" {
		return sp.quoteLocked(id), ""
	}
	if q := sp.humanOriginQuoteLocked(name); q != nil {
		return q, ""
	}
	// No human origin (timer/webhook worker): fall back to the worker task.
	if w := sp.st.Workers[name]; w != nil {
		return &Quote{Worker: w.Name, Who: w.Name, Text: clip(w.Task, 600)}, ""
	}
	return nil, ""
}

// entryLaterThan reports whether a was sent after b, breaking equal-timestamp
// ties by monotonic entry ID sequence.
func entryLaterThan(a, b *Entry) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	return idNum(a.ID) > idNum(b.ID)
}

// turnReplyTargetLocked attributes an unquoted main-thread reply to the latest
// human chat entry (by send time, not slice order, so late-confirmed earlier
// messages appended by lateRouterProgressLocked cannot shadow newer ones)
// delivered in the active Router turn. Turns without any human message (timers,
// worker reports, proactive updates) return "".
func (sp *Super) turnReplyTargetLocked(thread, reID string, e *Entry, sources []string) string {
	if thread != mainThread || strings.TrimSpace(reID) != "" || e == nil || e.Re != nil || e.InboxReminder != nil {
		return ""
	}
	turn := sp.routerTurn
	if turn == nil || sp.privateAskPane == turn.Pane {
		return ""
	}
	if len(sources) != 0 && sources[0] != "" && turn.Pane != "" &&
		sources[0] != turn.Pane && sources[0] != turn.HandoffPane {
		return ""
	}
	var best *Entry
	for _, tid := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(tid)
		if err != nil || !publicColdTailTrigger(t) {
			continue
		}
		originID := coldTailOriginEntry(t)
		if originID == "" {
			continue
		}
		src, _ := sp.entryLocked(originID)
		if src == nil || src.Removed || src.Role != "user" || src.Thread != mainThread {
			continue
		}
		if best == nil || entryLaterThan(src, best) {
			best = src
		}
	}
	if best != nil {
		return best.ID
	}
	return ""
}
