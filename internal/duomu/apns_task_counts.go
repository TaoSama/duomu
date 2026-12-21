package duomu

import (
	"strings"
	"time"
	"unicode"
)

// apnsTaskCounts projects the same open and completed task rows as the
// companion dashboard, using the Hub's local day for background pushes.
func (sp *Super) apnsTaskCounts(now time.Time) (open, completed int) {
	files := sp.readTaskMemFiles(false)
	sp.mu.Lock()
	for _, file := range files {
		task := sp.st.TaskFollowups[file.Name]
		if isAPNSTaskPath(file.Name) && (task == nil || task.ClosedAt.IsZero()) {
			open++
		}
	}
	sp.mu.Unlock()

	year, month, day := now.Date()
	from := time.Date(year, month, day, 0, 0, 0, 0, now.Location())
	for _, task := range sp.completedTaskRows(from, from.AddDate(0, 0, 1), false) {
		path := task.Path
		if name, archived := strings.CutPrefix(path, "tasks/done/"); archived {
			path = "tasks/" + name
		}
		if isAPNSTaskPath(path) {
			completed++
		}
	}
	return open, completed
}

func isAPNSTaskPath(path string) bool {
	return validTaskPath(path) && strings.IndexFunc(path, unicode.IsControl) == -1
}
