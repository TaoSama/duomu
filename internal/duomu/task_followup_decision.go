package duomu

import (
	"slices"
	"time"
)

// A terminal dialog is finished when Herdr has recorded that it went
// away. Chat options and check acknowledgements require a business outcome.
func (task *TaskFollowup) resumeAfterDialog(entry *Entry, now time.Time) bool {
	if entry == nil || entry.Ask == nil || entry.Ask.Done == nil {
		return false
	}
	task.Waiting, task.Manual, task.Missed = false, false, 0
	task.clearReview()
	task.NextAt = now.Add(task.interval())
	return true
}

func dailyTaskTime(after time.Time) time.Time {
	return dailyReminderTime(after.In(time.Local))
}

func taskDecisionTime(entry *Entry) time.Time {
	eligible := entry.At.Add(remindAge)
	if morning := dailyTaskTime(eligible); morning.After(eligible) {
		return morning
	}
	return eligible
}

func (sp *Super) taskForDecisionLocked(id string) *TaskFollowup {
	for _, task := range sp.st.TaskFollowups {
		if task.Decision == id || slices.Contains(task.PastDecisions, id) {
			return task
		}
	}
	return nil
}

func (task *TaskFollowup) settledDecision(id string) bool {
	return task != nil && (!task.Waiting || task.Decision != id || !task.ClosedAt.IsZero())
}

func (sp *Super) taskDecisionLocked(id string, now time.Time) *Entry {
	if id == "" {
		return nil
	}
	entry, index := sp.entryLocked(id)
	if entry == nil {
		return nil
	}
	if entry.Ask != nil {
		worker := sp.st.Workers[entry.Ref]
		if !entry.quietAsk() && entry.Ask.Done == nil && worker != nil && !worker.Ended &&
			worker.Status == "blocked" && worker.PaneID == entry.Ask.Pane {
			if since := sp.unanswered[worker.Machine]; since.IsZero() || now.Sub(since) < awayGrace {
				return entry
			}
		}
		return nil
	}
	if !askEntry(entry) && entry.Tone != dreamSkillCard && entry.Tone != "leader-decision" {
		return nil
	}
	if sp.isDeferredOpenLocked(entry) {
		return entry
	}
	if index >= 0 && sp.waitsLocked(index, now) ||
		index < 0 && sp.heldLocked(id) && sp.heldWaitsLocked(entry, now, sp.quotesLocked()) {
		return entry
	}
	return nil
}

func (sp *Super) bindTaskDecisionLocked(next, current *TaskFollowup, update TaskUpdate, now time.Time) (*Entry, error) {
	decision := sp.taskDecisionLocked(update.Decision, now)
	if decision == nil {
		return nil, taskInvalid("decision must be a live option, review or dialog")
	}
	if task := sp.taskForDecisionLocked(decision.ID); task != nil && task.Path != update.Path {
		return nil, taskInvalid("decision already belongs to another task")
	}
	if slices.Contains(next.PastDecisions, decision.ID) || !next.Waiting && next.Decision == decision.ID && decision.Ask == nil {
		return nil, taskInvalid("decision already settled for this task")
	}
	if next.Decision != decision.ID && next.Decision != "" {
		if next.Waiting && sp.taskDecisionLocked(next.Decision, now) != nil {
			return nil, taskInvalid("settle the original question before replacing it")
		}
		next.PastDecisions = append(slices.Clone(next.PastDecisions), next.Decision)
	}
	next.Waiting, next.Decision, next.Missed = true, decision.ID, 0
	next.clearReview()
	if !current.Waiting || !current.Manual || !current.NextAt.After(now) {
		next.NextAt, next.Manual = taskDecisionTime(decision), false
		if !update.At.IsZero() {
			next.NextAt, next.Manual = update.At, true
		}
	}
	return decision, nil
}
