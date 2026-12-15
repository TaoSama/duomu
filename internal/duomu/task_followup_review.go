package duomu

import "time"

func (task *TaskFollowup) interval() time.Duration {
	if task.Long {
		return taskLongReview
	}
	switch task.ReviewStep {
	case 0, 1:
		return taskFirstReview
	case 2, 3:
		return taskMiddleReview
	default:
		return taskSteadyReview
	}
}

func (task *TaskFollowup) schedule(now, at time.Time, previous *TaskFollowup) {
	if previous.Manual && previous.NextAt.After(now) {
		return
	}
	if at.IsZero() {
		at = now.Add(task.interval())
	}
	task.NextAt, task.Manual = at, false
}

func (task *TaskFollowup) clearReview() {
	task.Review, task.ReviewKind, task.ReviewAt, task.ReviewRetried = "", "", time.Time{}, false
}

// applyTaskReviewLocked reports whether the update needs to be committed.
func (sp *Super) applyTaskReviewLocked(next, current *TaskFollowup, update TaskUpdate, detail string, now time.Time) (bool, error) {
	workerChanged := next.Worker != current.Worker || !next.WorkerCreated.Equal(current.WorkerCreated)
	restart := !next.Long && (update.Activity || workerChanged)
	if update.Action == "progress" {
		if detail == "" {
			return false, taskInvalid("verified progress needs a detail")
		}
		if current.Evidence == detail && !workerChanged {
			return false, nil
		}
		next.LastProgressAt, next.Missed, next.Evidence, next.ReviewStep = now, 0, detail, 0
	} else if update.Activity || restart {
		next.Missed, next.ReviewStep = 0, 0
	} else if current.ReviewKind == "due" {
		next.Missed++
		if !next.Long {
			next.ReviewStep++
		}
	}
	next.clearReview()
	if (!next.Waiting || sp.taskDecisionLocked(next.Decision, now) == nil) &&
		(update.Action == "progress" || restart || current.Review != "" || !update.At.IsZero() || !current.NextAt.After(now)) {
		next.schedule(now, update.At, current)
	}
	if !next.OfflineAt.IsZero() && current.Review != "" &&
		(!current.Manual || !current.OfflineAt.After(now)) {
		next.OfflineAt = now.Add(taskOfflineRecheck)
		if next.Long {
			next.OfflineAt = now.Add(taskLongReview)
		}
		if !update.At.IsZero() {
			next.OfflineAt = update.At
		}
	}
	return true, nil
}
