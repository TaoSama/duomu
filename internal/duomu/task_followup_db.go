package duomu

import (
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"time"
)

func (sp *Super) saveTaskLocked(task *TaskFollowup, trigger *Trigger, thread *Thread, decision *Entry, autoChanges ...*autoPickChanges) error {
	if len(autoChanges) > 1 {
		return fmt.Errorf("save task accepts at most one auto-pick change set")
	}
	// Never persist view-only projection fields on task records.
	task.DecisionDeferred = false
	data, err := json.Marshal(task)
	if err != nil {
		return err
	}
	var nextDeferred []string
	if previous := sp.st.TaskFollowups[task.Path]; previous != nil && task.settledDecision(previous.Decision) {
		nextDeferred = sp.st.withoutDeferred(func(id string) bool { return id == previous.Decision })
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO task_followups(path,data) VALUES(?,?)
		ON CONFLICT(path) DO UPDATE SET data=excluded.data`, task.Path, string(data)); err != nil {
		return err
	}
	if err := sp.persistTriggerLocked(tx, trigger, thread); err != nil {
		return err
	}
	if decision != nil {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return err
		}
		if err := writeEntry(tx, decision); err != nil {
			return err
		}
	}
	if len(autoChanges) == 1 {
		if err := autoChanges[0].writeTx(tx); err != nil {
			return err
		}
	}
	if err := writeDeferredTx(tx, nextDeferred); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sp.st.TaskFollowups == nil {
		sp.st.TaskFollowups = map[string]*TaskFollowup{}
	}
	sp.applyDeferredLocked(nextDeferred)
	sp.st.TaskFollowups[task.Path] = task
	if len(autoChanges) == 1 {
		sp.applyAutoPickChangesLocked(autoChanges[0])
	}
	if sp.s != nil {
		sp.s.tasksVersion.Add(1)
	}
	if trigger != nil {
		sp.publishTriggerLocked(trigger, thread)
	} else {
		sp.notifySubscribersLocked()
	}
	return nil
}

// persistTaskProjectsLocked writes newly discovered task project metadata in a
// single transaction without bumping tasksVersion or waking SSE subscribers, so
// read-path enrichment never triggers a secondary pull loop.
func (sp *Super) persistTaskProjectsLocked(updated []*TaskFollowup) error {
	if sp.st == nil || len(updated) == 0 {
		return nil
	}
	if sp.db != nil {
		tx, err := sp.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, task := range updated {
			data, err := json.Marshal(task)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO task_followups(path,data) VALUES(?,?)
				ON CONFLICT(path) DO UPDATE SET data=excluded.data`, task.Path, string(data)); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if sp.st.TaskFollowups == nil {
		sp.st.TaskFollowups = map[string]*TaskFollowup{}
	}
	for _, task := range updated {
		sp.st.TaskFollowups[task.Path] = task
	}
	return nil
}

func (sp *Super) markTasksArchived(paths []string, now time.Time) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.markTasksArchivedLocked(paths, now)
}

func (sp *Super) markTasksArchivedLocked(paths []string, now time.Time) error {
	if sp.st == nil || sp.st.TaskFollowups == nil || len(paths) == 0 {
		return nil
	}
	updated := make([]*TaskFollowup, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if _, dup := seen[path]; dup {
			continue
		}
		seen[path] = struct{}{}
		current := sp.st.TaskFollowups[path]
		if current == nil || current.ClosedAt.IsZero() || current.Outcome != taskOutcomeDone || !current.ArchivedAt.IsZero() {
			continue
		}
		next := *current
		next.ArchivedAt = now
		updated = append(updated, &next)
	}
	if len(updated) == 0 {
		return nil
	}
	if sp.db != nil {
		tx, err := sp.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, task := range updated {
			data, err := json.Marshal(task)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO task_followups(path,data) VALUES(?,?)
				ON CONFLICT(path) DO UPDATE SET data=excluded.data`, task.Path, string(data)); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	for _, task := range updated {
		sp.st.TaskFollowups[task.Path] = task
	}
	return nil
}

// syncArchivedTasksLocked persists ArchivedAt for any closed done task whose
// Markdown file has already moved exclusively into tasks/done/ on disk.
func (sp *Super) syncArchivedTasksLocked(now time.Time) {
	if sp.st == nil || len(sp.st.TaskFollowups) == 0 {
		return
	}
	var paths []string
	dir := sp.memDir()
	for _, task := range sp.st.TaskFollowups {
		if task.ClosedAt.IsZero() || task.Outcome != taskOutcomeDone || !task.ArchivedAt.IsZero() {
			continue
		}
		if taskArchivedOnDisk(dir, task.Path) {
			paths = append(paths, task.Path)
		}
	}
	if len(paths) > 0 {
		if err := sp.markTasksArchivedLocked(paths, now); err != nil {
			log.Printf("persist archived task state: %v", err)
		}
	}
}

// markArchivedFromDir persists ArchivedAt using directory listings already
// collected by callers such as tasksDigest, avoiding redundant filesystem stat calls.
func (sp *Super) markArchivedFromDir(openNames, doneNames map[string]struct{}, now time.Time) {
	if len(doneNames) == 0 {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil || len(sp.st.TaskFollowups) == 0 {
		return
	}
	var paths []string
	for _, task := range sp.st.TaskFollowups {
		if task.ClosedAt.IsZero() || task.Outcome != taskOutcomeDone || !task.ArchivedAt.IsZero() {
			continue
		}
		base := filepath.Base(task.Path)
		if _, inDone := doneNames[base]; !inDone {
			continue
		}
		if _, inOpen := openNames[base]; inOpen {
			continue
		}
		paths = append(paths, task.Path)
	}
	if len(paths) > 0 {
		if err := sp.markTasksArchivedLocked(paths, now); err != nil {
			log.Printf("persist archived task state: %v", err)
		}
	}
}
