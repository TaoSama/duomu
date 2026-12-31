package duomu

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	taskIndexPath         = "tasks/index.md"
	routerTaskIndexPath   = "memory/" + taskIndexPath
	taskIndexHeader       = "# Open tasks (generated from Duomu's task registry)\n"
	legacyTaskIndexHeader = "# Open tasks (generated from Collie's task registry)\n"
)

func generatedTaskIndex(body []byte) bool {
	return bytes.HasPrefix(body, []byte(taskIndexHeader)) || bytes.HasPrefix(body, []byte(legacyTaskIndexHeader))
}

func isGeneratedTaskIndex(path, text string) bool {
	return strings.EqualFold(filepath.ToSlash(path), taskIndexPath) &&
		(strings.HasPrefix(text, taskIndexHeader) || strings.HasPrefix(text, legacyTaskIndexHeader))
}

func (sp *Super) hasGeneratedTaskIndex(path string) bool {
	body, err := os.ReadFile(filepath.Join(sp.memDir(), path))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("read task index: %v", err)
	}
	return generatedTaskIndex(body)
}

func (sp *Super) refreshTaskIndex() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.refreshTaskIndexLocked(time.Now())
}

// Check periodically as reminders, decision expiry, and Markdown moves can
// change the index independently of a task command.
func (sp *Super) refreshTaskIndexDueLocked(now time.Time) {
	if now.Sub(sp.taskIndexAt) >= time.Minute {
		sp.refreshTaskIndexLocked(now)
	}
}

func (sp *Super) refreshTaskIndexLocked(now time.Time) {
	if sp.checkRouterWritable() != nil {
		return
	}
	sp.taskIndexAt = now
	// Preserve tasks registered with this slug before the generated index.
	for path, task := range sp.st.TaskFollowups {
		if strings.EqualFold(path, taskIndexPath) && task.ClosedAt.IsZero() {
			return
		}
	}
	path := filepath.Join(sp.memDir(), taskIndexPath)
	if err := writeGeneratedTaskIndex(path, []byte(sp.taskIndexLocked(now)), ""); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("write task index: %v", err)
	}
}

func (sp *Super) refreshTaskIndexForDecisionLocked(id string, now time.Time) bool {
	if id == "" {
		return false
	}
	task := sp.taskForDecisionLocked(id)
	if task == nil || !task.ClosedAt.IsZero() {
		return false
	}
	sp.refreshTaskIndexLocked(now)
	sp.taskIndexSyncNeeded = true
	return true
}

func (sp *Super) takeTaskIndexSyncNeededLocked() bool {
	if !sp.taskIndexSyncNeeded {
		return false
	}
	sp.taskIndexSyncNeeded = false
	return true
}

// Create the index without replacing a task the Router or human just wrote.
func taskIndexNameConflict(files map[string]routerFile) bool {
	for path := range files {
		if path != routerTaskIndexPath && strings.EqualFold(path, routerTaskIndexPath) {
			return true
		}
	}
	return false
}

func writeGeneratedTaskIndex(path string, body []byte, replace string) error {
	old, err := os.ReadFile(path)
	if err == nil {
		if bytes.Equal(old, body) || !generatedTaskIndex(old) && (replace == "" || hashOf(routerFile{Data: old}, true) != replace) {
			return nil
		}
		return replaceArchiveFile(path, body, 0o600)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(path) && strings.EqualFold(entry.Name(), filepath.Base(path)) {
			return nil
		}
	}
	err = writeAtomicFile(path, body, 0o600, func(staged, dest string) error {
		linkErr := os.Link(staged, dest)
		if errors.Is(linkErr, fs.ErrExist) {
			return nil
		}
		return linkErr
	})
	return err
}

func (sp *Super) taskIndexLocked(now time.Time) string {
	var b strings.Builder
	b.WriteString(taskIndexHeader + "\n")
	paths := make([]string, 0, len(sp.st.TaskFollowups))
	for path, task := range sp.st.TaskFollowups {
		if task.ClosedAt.IsZero() {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	for _, path := range paths {
		task := sp.st.TaskFollowups[path]
		view := sp.taskViewLocked(task, now)
		fmt.Fprintf(&b, "- %q · %s", path, view.Status)
		if view.Worker != "" {
			fmt.Fprintf(&b, " · worker %s", view.Worker)
		}
		if view.Decision != "" {
			fmt.Fprintf(&b, " · decision #%s", view.Decision)
		}
		if view.DecisionDeferred {
			b.WriteString(" · decision deferred (muted)")
		}
		if view.DecisionDismissed {
			b.WriteString(" · decision dismissed")
		}
		if !view.NextAt.IsZero() {
			fmt.Fprintf(&b, " · next check %s", view.NextAt.Format(time.RFC3339))
		}
		if view.Detail != "" {
			fmt.Fprintf(&b, " · %s", clip(oneLine(view.Detail), 120))
		}
		b.WriteByte('\n')
	}
	if b.Len() == len(taskIndexHeader)+1 {
		b.WriteString("(no open tasks)\n")
	}
	return b.String()
}
