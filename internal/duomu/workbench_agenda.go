package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	wbAgendaMaxRunsPerTimer = 24
	wbAgendaMaxPlanRows     = 200
)

type wbAgendaRow struct {
	Key    string    `json:"key,omitempty"`
	Title  string    `json:"title"`
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Source string    `json:"source"`
	Href   string    `json:"href"`
	Link   string    `json:"link,omitempty"`
}

type wbAgendaDay struct{ from, to time.Time }

func (d wbAgendaDay) includes(at time.Time) bool {
	return !at.IsZero() && !at.Before(d.from) && at.Before(d.to)
}

func (s *Server) wbAgenda(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	query := r.URL.Query()
	from, fromErr := time.Parse(time.RFC3339, query.Get("from"))
	to, toErr := time.Parse(time.RFC3339, query.Get("to"))
	mode := query.Get("mode")
	if fromErr != nil || toErr != nil || !from.Before(to) || to.Sub(from) > 28*time.Hour ||
		(mode != "history" && mode != "plan") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide a history or plan mode and one local day as RFC3339 bounds"})
		return
	}
	day := wbAgendaDay{from, to}
	var rows []wbAgendaRow
	if mode == "plan" {
		rows = curSup.wbAgendaPlan(day, time.Now())
	} else {
		var err error
		rows, err = curSup.wbAgendaHistory(r.Context(), day)
		if err != nil {
			log.Printf("read workbench history: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法读取日期记录"})
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

func (sp *Super) wbAgendaPlan(day wbAgendaDay, now time.Time) []wbAgendaRow {
	sp.mu.Lock()
	timers := make([]Timer, 0, len(sp.st.Timers))
	for _, timer := range sp.st.Timers {
		if timer.DecisionID == "" && !timer.Paused {
			timers = append(timers, *timer)
		}
	}
	type followup struct {
		path string
		at   time.Time
	}
	var followups []followup
	for _, task := range sp.st.TaskFollowups {
		if !task.ClosedAt.IsZero() || !validTaskPath(task.Path) {
			continue
		}
		view := sp.taskViewLocked(task, now)
		if day.includes(view.NextAt) {
			followups = append(followups, followup{task.Path, view.NextAt})
		}
	}
	sp.mu.Unlock()

	slices.SortFunc(followups, func(a, b followup) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return strings.Compare(a.path, b.path)
	})
	var rows []wbAgendaRow
	if len(followups) > 0 {
		root := sp.wbAgendaTaskRoot()
		defer closeWBAgendaTaskRoot(root)
		for _, task := range followups[:min(len(followups), wbAgendaMaxPlanRows)] {
			body, _ := wbAgendaTaskFile(root, task.path)
			rows = append(rows, wbAgendaRow{Title: completedTaskTitle(task.path, body), At: task.at,
				Kind: "event", Source: "任务跟进", Href: wbTaskMemoryLink(task.path)})
		}
	}

	// Give each timer its first slot before filling the budget with repeat runs.
	var repeats []wbAgendaRow
	for _, timer := range timers {
		if len(rows) == wbAgendaMaxPlanRows {
			break
		}
		// Timers without a persisted timezone fall back to the hub's current timezone.
		timer.NextRun = timer.NextRun.In(time.Local)
		for i, at := range day.timerRuns(timer) {
			row := wbAgendaRow{Title: timer.displayTitle(), At: at, Kind: "event", Source: "定时", Href: "#/auto", Link: "auto:timers"}
			if i == 0 {
				rows = append(rows, row)
			} else if len(repeats) < wbAgendaMaxPlanRows {
				repeats = append(repeats, row)
			}
		}
	}
	slices.SortStableFunc(repeats, func(a, b wbAgendaRow) int { return a.At.Compare(b.At) })
	return append(rows, repeats[:min(len(repeats), wbAgendaMaxPlanRows-len(rows))]...)
}

// The persisted next run is the earliest possible occurrence and anchors
// interval timers. Calendar timers follow their saved timezone (or the
// location of NextRun, which wbAgendaPlan normalizes to time.Local), even when
// the viewer uses a different time zone for the day boundaries.
func (d wbAgendaDay) timerRuns(timer Timer) []time.Time {
	next := timer.NextRun
	if !timer.Enabled || timer.Paused || next.IsZero() || !next.Before(d.to) {
		return nil
	}
	fields := strings.Fields(timer.Spec)
	if len(fields) < 2 {
		return nil
	}
	var runs []time.Time
	switch fields[0] {
	case "every":
		interval, err := time.ParseDuration(fields[1])
		if err != nil || interval < time.Minute {
			return nil
		}
		if next.Before(d.from) {
			delta := d.from.Sub(next)
			if next.Add(delta).Before(d.from) {
				return nil
			}
			next = next.Add(delta - delta%interval)
			if next.Before(d.from) {
				next = next.Add(interval)
			}
		}
		for ; next.Before(d.to) && len(runs) < wbAgendaMaxRunsPerTimer; next = next.Add(interval) {
			runs = append(runs, next)
		}
	case "daily", "weekdays", "weekly":
		days, clocks, err := clockSpecFields(fields, false)
		if err != nil {
			return nil
		}
		loc := timer.location(time.Local)
		start := next.In(loc)
		if start.Before(d.from) {
			start = d.from.In(loc)
		}
		day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
		end := d.to.In(loc)
		for !day.After(end) && len(runs) < wbAgendaMaxRunsPerTimer {
			if days[day.Weekday()] {
				for _, c := range clocks {
					cand := time.Date(day.Year(), day.Month(), day.Day(), c.Hour(), c.Minute(), 0, 0, loc)
					if cand.Before(next) {
						continue
					}
					if d.includes(cand) {
						runs = append(runs, cand)
						if len(runs) >= wbAgendaMaxRunsPerTimer {
							break
						}
					}
				}
			}
			day = day.AddDate(0, 0, 1)
		}
	case "in", "at":
		if d.includes(next) {
			runs = append(runs, next)
		}
	}
	return runs
}

func wbTaskMemoryLink(path string) string {
	return "#/auto/memory?file=" + url.QueryEscape(path)
}

func (sp *Super) wbAgendaHistory(ctx context.Context, day wbAgendaDay) ([]wbAgendaRow, error) {
	entries, err := sp.wbAgendaDecisionEntries(ctx, day)
	if err != nil {
		return nil, err
	}
	sp.mu.Lock()
	var rows []wbAgendaRow
	var closures []TaskFollowup
	for _, task := range sp.st.TaskFollowups {
		if task.Outcome != "abandoned" && day.includes(task.ClosedAt) && validTaskPath(task.Path) {
			closures = append(closures, *task)
		}
	}
	for _, run := range sp.leaders.runs {
		if run.Parent == "" && run.State == "completed" && day.includes(run.FinishedAt) {
			href := mainChatHash
			if run.Card != "" {
				href = routerEntryHash(run.Card)
			}
			rows = append(rows, wbAgendaRow{Title: run.Title, At: run.FinishedAt, Kind: "done", Source: "Leader · 已完成", Href: href})
		}
	}
	working := make(map[string]*Entry, len(sp.st.Entries))
	for _, entry := range sp.st.Entries {
		working[entry.ID] = entry
		if day.includes(entry.At) || entry.Ask != nil && entry.Ask.Done != nil && day.includes(entry.Ask.Done.At) {
			entries[entry.ID] = entry
		}
	}
	resolved := map[string]wbAgendaRow{}
	for _, entry := range entries {
		if entry.Removed || entry.quietAsk() {
			continue
		}
		switch {
		case entry.Ask != nil && entry.Ask.Done != nil:
			addWBAgendaDecision(resolved, day, entry, entry.Ask.Done.At, "会话确认 · 已处理")
		case entry.Role == "user" && (entry.Thread == "" || entry.Thread == mainThread) && entry.Re != nil && entry.Re.Entry != "":
			original := working[entry.Re.Entry]
			if original == nil {
				original, _ = sp.entryLocked(entry.Re.Entry)
			}
			if original != nil && original.Ask == nil {
				addWBAgendaDecision(resolved, day, original, entry.At, "Duomu · 已回复")
			}
		}
	}
	sp.mu.Unlock()

	for _, row := range resolved {
		rows = append(rows, row)
	}
	if len(closures) == 0 {
		return rows, nil
	}
	root := sp.wbAgendaTaskRoot()
	defer closeWBAgendaTaskRoot(root)
	var newlyArchived []string
	for _, task := range closures {
		path := taskArchivePath(task.Path)
		body, found := wbAgendaTaskFile(root, path)
		if found {
			if task.ArchivedAt.IsZero() && root != nil {
				if _, err := root.Lstat(task.Path); os.IsNotExist(err) {
					newlyArchived = append(newlyArchived, task.Path)
				}
			}
		} else {
			path = task.Path
			body, _ = wbAgendaTaskFile(root, path)
		}
		rows = append(rows, wbAgendaRow{Title: completedTaskTitle(task.Path, body),
			At: task.ClosedAt, Kind: "done", Source: "任务 · 已结案", Href: wbTaskMemoryLink(path)})
	}
	if len(newlyArchived) > 0 {
		if err := sp.markTasksArchived(newlyArchived, time.Now()); err != nil {
			log.Printf("persist archived task state: %v", err)
		}
	}
	return rows, nil
}

func (sp *Super) wbAgendaTaskRoot() *os.Root {
	root, err := os.OpenRoot(sp.memDir())
	if err != nil && !os.IsNotExist(err) {
		log.Printf("open task memory for agenda: %v", err)
	}
	return root
}

func closeWBAgendaTaskRoot(root *os.Root) {
	if root != nil {
		if err := root.Close(); err != nil {
			log.Printf("close task memory for agenda: %v", err)
		}
	}
}

func wbAgendaTaskFile(root *os.Root, path string) (string, bool) {
	if root == nil {
		return "", false
	}
	info, err := root.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("stat agenda task file: %v", err)
		}
		return "", false
	}
	if !info.Mode().IsRegular() {
		return "", false
	}
	body, err := readClosedTaskText(root, closedTaskFile{memFile: memFile{Name: path, Size: info.Size()}})
	if err != nil {
		log.Printf("read agenda task title: %v", err)
		return "", false
	}
	return body, true
}

func addWBAgendaDecision(rows map[string]wbAgendaRow, day wbAgendaDay, entry *Entry, at time.Time, source string) {
	if entry.Removed || !isDecision(entry) || !day.includes(at) {
		return
	}
	previous, found := rows[entry.ID]
	if !found || at.Before(previous.At) {
		rows[entry.ID] = wbAgendaRow{Key: "decision:" + entry.ID, Title: entry.Text, At: at,
			Kind: "done", Source: source, Href: "#/d/" + url.PathEscape(entry.ID)}
	}
}

// SQLite can round a fractional timestamp up to the end second.
// The exact half-open range is applied by addWBAgendaDecision.
const wbAgendaDecisionQuery = `SELECT data FROM entries
		WHERE (at >= ? AND at < ? AND data->>'role' = 'user' AND data->>'$.re.entry' IS NOT NULL)
		   OR (unixepoch(data->>'$.ask.done.at') >= ? AND unixepoch(data->>'$.ask.done.at') <= ?)`

func (sp *Super) wbAgendaDecisionEntries(ctx context.Context, day wbAgendaDay) (map[string]*Entry, error) {
	entries := map[string]*Entry{}
	if sp.db == nil {
		return entries, nil
	}
	rows, err := sp.db.QueryContext(ctx, wbAgendaDecisionQuery,
		day.from.Unix(), day.to.Unix(), day.from.Unix(), day.to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var entry Entry
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return nil, fmt.Errorf("decode agenda entry: %w", err)
		}
		entries[entry.ID] = &entry
	}
	return entries, rows.Err()
}
