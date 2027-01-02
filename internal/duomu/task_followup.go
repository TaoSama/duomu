package duomu

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	taskFollowupSource = "task-followup"
	taskFirstReview    = 15 * time.Minute
	taskMiddleReview   = 30 * time.Minute
	taskSteadyReview   = time.Hour
	taskFirstLongCheck = 30 * time.Minute
	taskLongReview     = time.Hour
	taskOfflineReview  = 15 * time.Minute
	taskOfflineRecheck = 2 * time.Hour
	taskReviewRetry    = 15 * time.Minute
)

var (
	errTaskConflict = errors.New("task follow-up changed; refresh it first")
	errTaskMissing  = errors.New("no open task follow-up")
	errTaskInvalid  = errors.New("invalid task follow-up")
)

// TaskFollowup holds the schedule independently of the Router's session and
// the task's Markdown. Path is the stable name of that open task file.
type TaskFollowup struct {
	Path             string    `json:"path"`
	Topic            string    `json:"topic,omitempty"`
	CreatedAt        time.Time `json:"created_at,omitzero"`
	Worker           string    `json:"worker,omitempty"`
	WorkerCreated    time.Time `json:"worker_created,omitempty"`
	Long             bool      `json:"long,omitempty"`
	Waiting          bool      `json:"waiting,omitempty"`
	Decision         string    `json:"decision,omitempty"`
	DecisionDeferred bool      `json:"decision_deferred,omitempty"` // view-only: linked decision is pinned & muted
	LastDecision     string    `json:"last_decision,omitempty"`
	PastDecisions    []string  `json:"past_decisions,omitempty"`
	Owner            string    `json:"owner,omitempty"`
	Status           string    `json:"status,omitempty"`
	Detail           string    `json:"detail,omitempty"`
	LastProgressAt   time.Time `json:"last_progress_at,omitempty"`
	Evidence         string    `json:"evidence,omitempty"`
	NextAt           time.Time `json:"next_at,omitzero"`
	Manual           bool      `json:"manual,omitempty"`
	ClosedAt         time.Time `json:"closed_at,omitempty"`
	ArchivedAt       time.Time `json:"archived_at,omitzero"`
	Version          uint64    `json:"version"`
	OfflineAt        time.Time `json:"offline_at,omitempty"`
	Missed           int       `json:"missed_reviews,omitempty"`
	ReviewStep       int       `json:"review_step,omitempty"`
	Review           string    `json:"review,omitempty"`
	ReviewKind       string    `json:"review_kind,omitempty"`
	ReviewAt         time.Time `json:"review_at,omitempty"`
	ReviewRetried    bool      `json:"review_retried,omitempty"`

	Outcome        string          `json:"outcome,omitempty"`
	Projects       []taskProject   `json:"projects,omitempty"`
	Worktrees      []TaskWorktree  `json:"worktrees,omitempty"`
	DeliveryCursor *deliveryCursor `json:"delivery_cursor,omitempty"`

	DecisionDismissed bool `json:"decision_dismissed,omitempty"` // view-only: the human dismissed last_decision
}

type TaskUpdate struct {
	Outcome  string    `json:"outcome,omitempty"`
	Action   string    `json:"action"`
	Path     string    `json:"path"`
	Worker   string    `json:"worker,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Decision string    `json:"decision,omitempty"`
	Long     bool      `json:"long,omitempty"`
	Activity bool      `json:"activity,omitempty"`
	Force    bool      `json:"force,omitempty"`
	At       time.Time `json:"at,omitzero"`
	Version  uint64    `json:"version,omitempty"`

	projects       []taskProject
	projectVersion uint64
	deliveryWorker *deliveryWorker
	deliveryCursor *deliveryCursor
}

func validTaskPath(path string) bool {
	return filepath.ToSlash(filepath.Dir(path)) == "tasks" &&
		path == "tasks/"+filepath.Base(path) && strings.HasSuffix(path, ".md") &&
		filepath.Base(path) != ".md" && !strings.ContainsAny(path, "\\\r\n\x00")
}

func taskInvalid(reason string) error { return fmt.Errorf("%w: %s", errTaskInvalid, reason) }

func (sp *Super) taskWorkerLocked(task *TaskFollowup) *Worker {
	if w := sp.st.Workers[task.Worker]; w != nil && w.CreatedAt.Equal(task.WorkerCreated) {
		return w
	}
	return nil
}

// API callers see a snapshot. A settled or expired message stops providing
// a link while the business decision remains in the follow-up record.
func (sp *Super) taskViewLocked(task *TaskFollowup, now time.Time) TaskFollowup {
	view := *task
	view.DeliveryCursor = nil
	view.Owner = task.Worker
	view.Status = "active"
	view.PastDecisions = nil
	view.Decision = ""
	view.DecisionDeferred = false
	view.LastDecision = ""
	view.DecisionDismissed = false
	switch {
	case !task.ClosedAt.IsZero():
		view.Status = "closed"
	case task.Waiting:
		view.Owner, view.Status = "", "waiting"
		if task.Decision != "" && sp.st.isDeferred(task.Decision) {
			view.Decision, view.DecisionDeferred, view.NextAt = task.Decision, true, time.Time{}
			break
		}
		if sp.taskDecisionLocked(task.Decision, now) == nil {
			view.LastDecision, view.DecisionDismissed = task.Decision, sp.st.Dismissed[task.Decision]
			if !task.OfflineAt.IsZero() {
				view.Status, view.NextAt = "offline", task.OfflineAt
			} else if task.Review != "" {
				view.Status = "review"
			}
		} else {
			view.Decision = task.Decision
			today := dailyTaskTime(now)
			if view.NextAt.Before(today) {
				view.NextAt = today
			}
			morning := dailyTaskTime(view.NextAt)
			if sp.remindedSinceLocked(today) && !morning.After(today) {
				view.NextAt = today.AddDate(0, 0, 1)
			} else if morning.After(view.NextAt) {
				view.NextAt = morning
			}
		}
	case !task.OfflineAt.IsZero():
		view.Owner, view.Status, view.NextAt = "", "offline", task.OfflineAt
	case task.Missed >= 2:
		view.Owner, view.Status = "", "stalled"
	case task.Review != "":
		view.Owner, view.Status = "", "review"
	}
	if task.Review != "" && view.Decision == "" {
		view.NextAt = time.Time{}
	}
	if !view.NextAt.IsZero() {
		view.NextAt = view.NextAt.In(time.Local)
	}
	return view
}

func (sp *Super) taskFollowups() map[string]TaskFollowup {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := time.Now()
	result := make(map[string]TaskFollowup, len(sp.st.TaskFollowups))
	for path, task := range sp.st.TaskFollowups {
		if task.ClosedAt.IsZero() {
			result[path] = sp.taskViewLocked(task, now)
		}
	}
	return result
}

func (sp *Super) updateTask(update TaskUpdate) (*TaskFollowup, error) {
	return sp.updateTaskAt(update, time.Now())
}

func (sp *Super) updateTaskAt(update TaskUpdate, now time.Time) (*TaskFollowup, error) {
	view, reclaimDue, err := sp.updateTaskAtLocked(update, now)
	if err == nil && reclaimDue {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		sp.reclaimDueWorktrees(ctx, nil, now)
		cancel()
	}
	return view, err
}

func (sp *Super) updateTaskAtLocked(update TaskUpdate, now time.Time) (*TaskFollowup, bool, error) {
	if !validTaskPath(update.Path) {
		return nil, false, taskInvalid("expected tasks/<name>.md")
	}
	if update.Outcome != "" && (update.Action != "close" || update.Outcome != taskOutcomeDone && update.Outcome != "abandoned") {
		return nil, false, taskInvalid("outcome must be done or abandoned on close")
	}
	if !update.At.IsZero() && !update.At.After(now) {
		return nil, false, taskInvalid("time must be in the future")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()

	if strings.EqualFold(update.Path, taskIndexPath) && sp.hasGeneratedTaskIndex(update.Path) {
		return nil, false, taskInvalid("tasks/index.md is generated by the hub")
	}
	current := sp.st.TaskFollowups[update.Path]
	if current == nil {
		if update.Action != "start" {
			return nil, false, errTaskMissing
		}
		current = &TaskFollowup{Path: update.Path}
	} else if !current.ClosedAt.IsZero() {
		if update.Action == "start" {
			return nil, false, fmt.Errorf("%w: this task is closed; choose a new slug", errTaskConflict)
		}
		return nil, false, errTaskMissing
	}
	if (update.Version != 0 || update.Action == "remind") && current.Version != update.Version {
		return nil, false, errTaskConflict
	}
	next := *current
	if next.Topic == "" {
		next.Topic = cleanTopic(sp.taskTopicLocked(current))
	}
	if len(current.Worktrees) > 0 {
		next.Worktrees = append([]TaskWorktree(nil), current.Worktrees...)
	}
	var boundWorker *Worker
	if update.Worker != "" {
		worker := sp.st.Workers[update.Worker]
		if worker == nil || worker.Ended {
			return nil, false, taskInvalid("worker is not active")
		}
		boundWorker = worker
		if next.Topic == "" {
			next.Topic = cleanTopic(worker.Topic)
		}
		identity := workerDeliveryIdentity(worker)
		if identity != nil && worker.Project != nil {
			next.Projects = mergeTaskProjects(next.Projects, []taskProject{*worker.Project})
		}
		if worker.WorktreeManaged && worker.WorktreePath != "" {
			if sp.isWorktreeReclaimingLocked(worker.Machine, worker.WorktreePath) {
				return nil, false, errTaskConflict
			}
			next.Worktrees = mergeTaskWorktrees(next.Worktrees, TaskWorktree{
				Machine: worker.Machine,
				Repo:    worker.WorktreeRepo,
				Path:    worker.WorktreePath,
				Branch:  worker.WorktreeBranch,
				Managed: true,
			})
		}
		if !worker.CreatedAt.Equal(next.WorkerCreated) || next.Worker != worker.Name {
			next.DeliveryCursor = nil
			// The tick may fill in the first session between the capture
			// snapshot and this write. That binding still starts at byte zero.
			before := update.deliveryWorker
			starting := worker.Session == "" || worker.Session == worker.FirstSession &&
				before != nil && before.Session == "" && before.CreatedAt.Equal(worker.CreatedAt)
			if identity != nil && starting {
				next.DeliveryCursor = &deliveryCursor{FromStart: true}
				if update.deliveryCursor != nil && update.deliveryCursor.FromStart && before != nil && before.CreatedAt.Equal(worker.CreatedAt) {
					next.DeliveryCursor.Head = update.deliveryCursor.Head
				}
			}
			next.Worker, next.WorkerCreated = worker.Name, worker.CreatedAt
			next.OfflineAt, next.Missed = time.Time{}, 0
		}
		if update.deliveryCursor != nil && (next.DeliveryCursor == nil || !next.DeliveryCursor.FromStart) &&
			sameDeliveryWorker(identity, update.deliveryWorker) {
			next.DeliveryCursor = update.deliveryCursor
		}
	}

	detail := clip(oneLine(update.Detail), 180)
	var decision *Entry
	switch update.Action {
	case "start":
		if current.Version != 0 {
			return nil, false, errTaskConflict
		}
		next.CreatedAt = now
		next.Long, next.NextAt = update.Long, now.Add(taskFirstReview)
		if next.Long {
			next.NextAt = now.Add(taskFirstLongCheck)
		}
		if !update.At.IsZero() {
			next.NextAt = update.At
		}
	case "progress", "review":
		changed, err := sp.applyTaskReviewLocked(&next, current, update, detail, now)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			view := sp.taskViewLocked(current, now)
			return &view, false, nil
		}
	case "wait":
		entry, err := sp.bindTaskDecisionLocked(&next, current, update, now)
		if err != nil {
			return nil, false, err
		}
		decision = entry
		if next.Topic == "" && isMainThread(decision.Thread) {
			next.Topic = cleanTopic(decision.Topic)
		}
	case "resolve":
		if !next.Waiting || detail == "" {
			return nil, false, taskInvalid("resolving needs a waiting task and the confirmed outcome")
		}
		next.Waiting, next.Missed, next.Manual = false, 0, false
		next.clearReview()
		next.schedule(now, update.At, &next)
	case "close":
		if detail == "" {
			return nil, false, taskInvalid("closing needs a result or a reason")
		}
		if w := sp.taskWorkerLocked(current); w != nil && !w.Ended && w.Status != "gone" && !update.Force {
			return nil, false, taskInvalid(fmt.Sprintf("worker %q is still active; run duomu stop %s first or use --force to close anyway", w.Name, w.Name))
		}
		next.Waiting, next.Manual = false, false
		next.Outcome = update.Outcome
		if current.Version == update.projectVersion {
			next.Projects = mergeTaskProjects(next.Projects, update.projects)
		}
		next.ClosedAt, next.NextAt, next.OfflineAt = now, time.Time{}, time.Time{}
		if next.Outcome == taskOutcomeDone && taskArchivedOnDisk(sp.memDir(), next.Path) {
			next.ArchivedAt = now
		}
		next.clearReview()
	case "remind":
		if update.At.IsZero() {
			return nil, false, taskInvalid("a new time is required")
		}
		next.NextAt, next.Manual = update.At, true
		if !next.OfflineAt.IsZero() && !next.Waiting {
			next.OfflineAt = update.At
		}
		next.clearReview()
	default:
		return nil, false, taskInvalid("unknown action")
	}
	if detail != "" {
		next.Detail = detail
	}
	next.Version++
	var autoChanges *autoPickChanges
	var autoTrigger *Trigger
	var autoThread *Thread
	invalidateAutoPick := update.Action == "resolve" || update.Action == "close"
	invalidationDetail := detail
	if update.Action == "wait" && current.Decision != "" && current.Decision != next.Decision {
		invalidateAutoPick = true
		invalidationDetail = "rebound to decision " + next.Decision
	}
	if invalidateAutoPick {
		autoChanges, autoTrigger, autoThread = sp.autoPickTaskInvalidationLocked(current.Decision, update.Action, invalidationDetail, now)
	}
	if err := sp.saveTaskLocked(&next, autoTrigger, autoThread, decision, autoChanges); err != nil {
		return nil, false, err
	}
	if autoTrigger != nil {
		sp.wakeRouterLoop()
	}
	reclaimDue := false
	if boundWorker != nil {
		sp.bindTaskWorktreeLocked(&next, boundWorker)
	}
	if update.Action == "close" {
		reclaimDue = sp.onTaskClosedLocked(&next, now)
	}
	if next.Waiting || current.Waiting {
		sp.remindLookAt = time.Time{}
	}
	sp.refreshTaskIndexLocked(now)
	view := sp.taskViewLocked(&next, now)
	return &view, reclaimDue, nil
}

// A closed task leaves the panel as soon as the operation commits. The
// Router moves its Markdown into done/ separately, including on a remote host.
func (sp *Super) taskPanel() ([]*memFile, map[string]TaskFollowup) {
	files := sp.taskMemFiles()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	open := files[:0]
	followup := map[string]TaskFollowup{}
	if sp.st == nil {
		return files, followup
	}
	now := time.Now()
	for _, file := range files {
		if task := sp.st.TaskFollowups[file.Name]; task != nil {
			if !task.ClosedAt.IsZero() {
				continue
			}
			followup[file.Name] = sp.taskViewLocked(task, now)
		}
		open = append(open, file)
	}
	return open, followup
}
