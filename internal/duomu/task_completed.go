package duomu

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type completedTask struct {
	Path     string        `json:"path"`
	Title    string        `json:"title"`
	At       time.Time     `json:"at"`
	Projects []taskProject `json:"projects,omitempty"`
}

func (s *Server) superCompletedTasks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	from, errFrom := time.Parse(time.RFC3339, query.Get("from"))
	to, errTo := time.Parse(time.RFC3339, query.Get("to"))
	if errFrom != nil || errTo != nil || !from.Before(to) || to.Sub(from) > 28*time.Hour {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "provide one local day's from and to as RFC3339 timestamps"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"tasks": s.sup.completedTasks(from, to)})
}

func (sp *Super) completedTasks(from, to time.Time) []completedTask {
	return sp.completedTaskRows(from, to, true)
}

func (sp *Super) completedTaskRows(from, to time.Time, includeTitles bool) []completedTask {
	sp.mu.Lock()
	var closures []TaskFollowup
	for _, task := range sp.st.TaskFollowups {
		if task.Outcome == taskOutcomeDone && !task.ClosedAt.Before(from) && task.ClosedAt.Before(to) {
			closures = append(closures, *task)
		}
	}
	sp.mu.Unlock()
	tasks := make([]completedTask, 0, len(closures))
	var newlyArchived []string
	dir := sp.memDir()
	for _, task := range closures {
		openDisk := filepath.Join(dir, task.Path)
		openInfo, openErr := os.Lstat(openDisk)
		openExists := openErr == nil && openInfo.Mode().IsRegular()
		archivePath := taskArchivePath(task.Path)
		archiveDisk := filepath.Join(dir, archivePath)
		archiveInfo, archiveErr := os.Lstat(archiveDisk)
		archiveExists := archiveErr == nil && archiveInfo.Mode().IsRegular()
		var path, disk string
		switch {
		case archiveExists && os.IsNotExist(openErr):
			path, disk = archivePath, archiveDisk
			if task.ArchivedAt.IsZero() {
				newlyArchived = append(newlyArchived, task.Path)
			}
		case task.ArchivedAt.IsZero() && openExists && os.IsNotExist(archiveErr):
			// Include immediately once ClosedAt commits, before the Router moves the file into done/.
			path, disk = task.Path, openDisk
		default:
			continue
		}
		if !includeTitles {
			tasks = append(tasks, completedTask{Path: path, At: task.ClosedAt})
			continue
		}
		body, err := os.ReadFile(disk)
		if err != nil {
			continue
		}
		tasks = append(tasks, completedTask{Path: path, Title: completedTaskTitle(path, string(body)), At: task.ClosedAt, Projects: task.Projects})
	}
	if len(newlyArchived) > 0 {
		if err := sp.markTasksArchived(newlyArchived, time.Now()); err != nil {
			log.Printf("persist archived task state: %v", err)
		}
	}
	slices.SortFunc(tasks, func(a, b completedTask) int {
		if byTime := b.At.Compare(a.At); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.Path, b.Path)
	})
	return tasks
}

func taskArchivedOnDisk(memDir, path string) bool {
	if _, err := os.Lstat(filepath.Join(memDir, path)); !os.IsNotExist(err) {
		return false
	}
	info, err := os.Lstat(filepath.Join(memDir, taskArchivePath(path)))
	return err == nil && info.Mode().IsRegular()
}

func taskArchivePath(path string) string { return "tasks/done/" + filepath.Base(path) }

var completedTaskRef = regexp.MustCompile(`[（(][^（）()]*#?\bt[0-9]+\b[^（）()]*[）)]|#t[0-9]+\b`)
var completedTaskMarkup = strings.NewReplacer("`", "", "**", "")

func completedTaskTitle(path, text string) string {
	slug := strings.TrimSuffix(filepath.Base(path), ".md")
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "# "); ok && title != "" {
			if rest, found := strings.CutPrefix(title, slug); found {
				title = strings.TrimLeft(rest, " ·:：—-|")
			}
			title = strings.Join(strings.Fields(completedTaskMarkup.Replace(completedTaskRef.ReplaceAllString(title, ""))), " ")
			if title != "" {
				return title
			}
			break
		}
	}
	return slug
}
