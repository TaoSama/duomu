package duomu

import (
	"math"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	recallDay           = 24 * time.Hour
	recallDayWindow     = 3.0 // days of uncertainty for recent calendar dates
	recallWeekCenter    = 10  // approximate middle of last week, in days
	recallWeekWindow    = 9.0
	recallWindowGrowth  = 0.20           // uncertainty grows with distance into the past
	recallClose         = 0.50           // one window from the requested date
	recallTimeGap       = 0.35           // require a clearly better fit to break a topic tie
	recallRecentScale   = 14.0           // half weight after two weeks for vague references
	recallTaskAge       = 30 * recallDay // require an extra independent match per month
	recallMaxAgePenalty = 2              // cap at four matches, explicit names are exempt
	recallRepeatWindow  = 10 * time.Minute
)

var (
	recallTimeWords  = regexp.MustCompile(`昨天|昨日|今天|前天|上周|上星期|上次|之前|\b(?:[0-9]{4}-)?[0-9]{1,2}-[0-9]{1,2}\b`)
	recallDocDate    = regexp.MustCompile(`\b[0-9]{4}-[0-9]{2}-[0-9]{2}\b`)
	recallDocTrigger = regexp.MustCompile(`\bt[0-9]+\b`)
)

// Look up task and message timestamps only after closing the FTS cursor.
// Never infer a date by doing arithmetic on a message number.
func (sp *Super) recallDocumentTime(rel, body string, mtime int64, now time.Time) time.Time {
	archived := strings.HasPrefix(rel, "tasks/done/")
	if archived {
		sp.mu.Lock()
		task := sp.st.TaskFollowups["tasks/"+path.Base(rel)]
		var closed time.Time
		if task != nil {
			closed = task.ClosedAt
		}
		sp.mu.Unlock()
		if !closed.IsZero() {
			return closed
		}
	}
	var latest time.Time
	for _, stamp := range recallDocDate.FindAllString(body, -1) {
		d, err := time.ParseInLocation(time.DateOnly, stamp, now.Location())
		if err == nil && !d.After(now) && d.After(latest) {
			latest = d
		}
	}
	if !latest.IsZero() {
		return latest
	}
	if ref := recallDocTrigger.FindString(body); ref != "" {
		sp.mu.Lock()
		if tr := sp.triggerLocked(ref); tr != nil {
			latest = tr.At
		}
		sp.mu.Unlock()
		if !latest.IsZero() {
			return latest
		}
	}
	if mtime > 0 {
		return time.UnixMilli(mtime)
	}
	return time.Time{}
}

// Only compare already qualified documents. A wrong date must not veto a
// unique topic. Vague references can order results but cannot resolve a tie.
func recallTimeFit(when string, at, now time.Time) (float64, bool) {
	if at.IsZero() || when == "" {
		return 0, false
	}
	age := math.Abs(now.Sub(at).Hours() / 24)
	window := recallDayWindow
	target := now
	switch when {
	case "之前", "上次":
		return 1 / (1 + age/recallRecentScale), false
	case "昨天", "昨日":
		target = now.AddDate(0, 0, -1)
	case "前天":
		target = now.AddDate(0, 0, -2)
	case "今天":
	case "上周", "上星期":
		target = now.AddDate(0, 0, -recallWeekCenter)
		window = recallWeekWindow
	default:
		layout := "2006-1-2"
		short := strings.Count(when, "-") == 1
		if short {
			when = now.Format("2006-") + when
		}
		d, err := time.ParseInLocation(layout, when, now.Location())
		if err != nil {
			return 0, false
		}
		if short && d.After(now) {
			d = d.AddDate(-1, 0, 0)
		}
		target = d
	}
	window = max(window, math.Abs(now.Sub(target).Hours()/24)*recallWindowGrowth)
	delta := target.Sub(at).Hours() / 24 / window
	return 1 / (1 + delta*delta), true
}
