package duomu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"
)

func (sp *Super) showWorker(ctx context.Context, w Worker, lastActive time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "worker %s (%s)\nstatus: %s  thread: %s  pane: %s  cwd: %s\ncreated: %s by %s\n", w.Name, w.Kind, workerDisplayStatus(&w), w.Thread, w.PaneID, w.Cwd, w.CreatedAt.Format("01-02 15:04"), displayRouterActor(w.CreatedBy))
	if w.WorktreeManaged {
		fmt.Fprintf(&b, "worktree: %s (branch %s, repo %s)\n", w.WorktreePath, w.WorktreeBranch, w.WorktreeRepo)
	}
	if w.LarkRequestTrigger != "" {
		fmt.Fprintf(&b, "original Feishu request: #%s\n", w.LarkRequestTrigger)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	page := sp.workerShowTranscript(ctx, w)
	if lastActive = latestWorkerActivity(lastActive, page.UpdatedAt); !lastActive.IsZero() {
		ago := max(0, time.Since(lastActive)).Truncate(time.Second)
		fmt.Fprintf(&b, "last active: %s (%s ago)\n", lastActive.Local().Format("01-02 15:04"), ago)
	}
	if progress := workerPlanProgress(page.Plan); progress != "" {
		fmt.Fprintf(&b, "progress: %s\n", progress)
	}
	fmt.Fprintf(&b, "\ntask:\n%s\n", w.Task)
	if w.LastReport != "" {
		fmt.Fprintf(&b, "\nlast report (%s):\n%s\n", w.ReportAt.Format("01-02 15:04"), w.LastReport)
	}
	if w.Note != "" {
		fmt.Fprintf(&b, "\nnote: %s\n", w.Note)
	}
	if w.PaneID != "" {
		pane, _ := split(w.PaneID)
		fmt.Fprintf(&b, "\nterminal: herdr pane read %s --source recent-unwrapped --lines 80 (on the worker’s computer)\n", pane)
	}
	return b.String()
}

func latestWorkerActivity(times ...time.Time) time.Time {
	var latest time.Time
	for _, at := range times {
		if at.After(latest) {
			latest = at
		}
	}
	return latest
}

type transcriptActivity struct {
	UpdatedAt time.Time  `json:"updated_at,omitzero"`
	Plan      []planStep `json:"plan"`
}

func (sp *Super) workerShowTranscript(ctx context.Context, w Worker) transcriptActivity {
	kind := kinds[w.Kind]
	if sp.s == nil || kind == "" {
		return transcriptActivity{}
	}
	pane, machine := split(w.PaneID)
	machine = cmp.Or(machine, w.Machine)
	if w.Session == "" && kind == "codex" && !w.Ended && !w.Stopped && pane != "" {
		w.Session = sp.s.codexSessions(ctx, machine, []string{pane})[pane].forWorker(w.Name)
	}
	if w.Session == "" {
		return transcriptActivity{}
	}
	if machine != "" {
		client, err := sp.s.herdr.Client(machine)
		if err != nil {
			return transcriptActivity{} // disconnected computer
		}
		q := url.Values{"kind": {kind}, "session": {w.Session}, "cwd": {w.Cwd}, "activity": {"1"}}
		var page transcriptActivity
		if err := nodeJSON(ctx, client, "GET", "/api/transcript?"+q.Encode(), nil, &page); err != nil {
			log.Printf("show %s transcript: %v", w.Name, err)
			return transcriptActivity{}
		}
		return page
	}

	path, format := sp.s.findTranscript(kind, "id", w.Session, "", w.Cwd)
	if path == "" {
		return transcriptActivity{}
	}
	tr := newTranscript(path, format)
	tr.setTurnCwd(w.Cwd)
	if err := tr.load(ctx, nil, true); err != nil {
		log.Printf("show %s transcript: %v", w.Name, err)
		tr.plan = nil
	}
	return tr.activity()
}

func (t *transcript) activity() transcriptActivity {
	info, err := os.Stat(t.path)
	if err == nil {
		return transcriptActivity{Plan: t.plan, UpdatedAt: info.ModTime()}
	}
	if !errors.Is(err, os.ErrNotExist) {
		log.Printf("transcript mtime: %v", err)
	}
	return transcriptActivity{Plan: t.plan}
}

func workerPlanProgress(plan []planStep) string {
	if len(plan) == 0 {
		return ""
	}
	done := 0
	var current string
	for _, step := range plan {
		switch step.Status {
		case "completed":
			done++
		case "in_progress":
			if current == "" {
				current = clip(oneLine(step.Text), 90)
			}
		}
	}
	out := fmt.Sprintf("%d/%d steps complete", done, len(plan))
	if current != "" {
		out += " · " + current
	}
	return out
}
