package duomu

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
)

// An agent that has stopped may still have work going: Antigravity sets a
// timer and ends its turn, Claude and Codex leave shells running. herdr can
// call that done or idle while the agent's footer still shows work.

var bgFooter = regexp.MustCompile(`(?i)·\s*[1-9]\d*\s+` +
	`(?:background\s+(?:tasks?|shells?|jobs?|agents?)|sub-?agents?|local\s+agents?|shells?)(?:\(s\))?(?:\s*·|$)` +
	`|·\s*[1-9]\d*\s+task\(s\)\s*·\s*/tasks$` +
	`|^[1-9]\d*\s+background\s+terminals?\s+running\b` +
	`|^◯\s+\S.*\s{2,}\d+[hms]\b`)

// bgRunningLine matches Antigravity's live task row, e.g.
// "● [20:15:03] go test ./... running". The same shape also appears in older
// transcript lines, so callers only treat the bottom couple of lines as live.
var bgRunningLine = regexp.MustCompile(`^●\s+\[\d{2}:\d{2}:\d{2}\]\s+.*\brunning$`)

// backgroundFooterScanLines bounds how far up a wrapped footer can sit.
const backgroundFooterScanLines = 8

func hasBackground(screen string) bool {
	return backgroundFooter(screen) != ""
}

// backgroundFooter returns the active work shown at the bottom of a screen.
func backgroundFooter(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	var recent []string
	for i := len(lines) - 1; i >= 0 && len(recent) < backgroundFooterScanLines; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			recent = append(recent, l)
		}
	}
	var footer string
	for i, l := range recent {
		// A running task row counts only in the live bottom region; higher up
		// it is just transcript history.
		if !bgFooter.MatchString(l) && !(i < 2 && bgRunningLine.MatchString(l)) {
			continue
		}
		if footer != "" {
			l += "\n" + footer
		}
		footer = l
	}
	return footer
}

var paneActivities = struct {
	sync.Mutex
	m map[string]paneActivityEntry
}{m: map[string]paneActivityEntry{}}

type paneActivityEntry struct {
	activity string
	kind     string
	settled  bool
	at       time.Time
	busy     bool
}

// paneActivity reads the live footer off the state stream's critical path.
func (s *Server) paneActivity(pane, kind, status string) string {
	settled := status == "done" || status == "idle"
	if !settled && !canCompact(kind, status) {
		return ""
	}
	paneActivities.Lock()
	defer paneActivities.Unlock()
	e := paneActivities.m[pane]
	if !e.busy && (e.kind != kind || e.settled != settled || time.Since(e.at) > 3*time.Second) {
		e.busy = true
		paneActivities.m[pane] = e
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			activity := ""
			if r, err := s.herdr.Read(ctx, pane, "detection", "text", 0); err == nil {
				switch {
				case screenCompacting(kind, r.Text):
					activity = compacting
				case settled && screenWorking(kind, r.Text):
					activity = "working"
				case hasBackground(r.Text):
					activity = "waiting"
				}
			}
			paneActivities.Lock()
			paneActivities.m[pane] = paneActivityEntry{activity: activity, kind: kind, settled: settled, at: time.Now()}
			if len(paneActivities.m) > 500 {
				for k, v := range paneActivities.m {
					if time.Since(v.at) > 10*time.Minute {
						delete(paneActivities.m, k)
					}
				}
			}
			paneActivities.Unlock()
		}()
	}
	if e.kind == kind && e.settled == settled && (e.activity == compacting || settled) {
		return e.activity
	}
	return ""
}
