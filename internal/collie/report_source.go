package collie

import (
	"strings"
	"time"
)

// reportSource is the worker generation and display snapshot captured by a
// report. Session remains server-side; receiptEntriesLocked removes it from
// browser responses while the durable entry retains it for diagnostics.
type reportSource struct {
	Title     string    `json:"title"`
	Agent     string    `json:"agent"`
	Machine   string    `json:"machine"`
	Worker    string    `json:"worker"`
	CreatedAt time.Time `json:"created_at"`
	PaneID    string    `json:"pane_id,omitempty"`
	Session   string    `json:"session,omitempty"`
}

func workerTaskTitle(w *Worker) string {
	if title := strings.TrimSpace(w.SummaryTitle); title != "" {
		return capRunes(title, larkTaskTitleCap)
	}
	if title := strings.TrimSpace(w.Topic); title != "" {
		return capRunes(title, larkTaskTitleCap)
	}
	for _, line := range strings.Split(w.Task, "\n") {
		if title := strings.TrimSpace(line); title != "" {
			return capRunes(title, larkTaskTitleCap)
		}
	}
	return w.Name
}

func reportSourceTitle(w *Worker) string {
	if title := strings.TrimSpace(w.SummaryTitle); title != "" {
		return capRunes(title, larkTaskTitleCap)
	}
	if w.PaneID != "" && w.Session != "" {
		// A pane may be reused. Attribute only the title of this worker's session.
		session := cachedPaneSession(w.PaneID)
		if title := strings.TrimSpace(session.Title); title != "" && session.Session == w.Session {
			return capRunes(title, larkTaskTitleCap)
		}
	}
	if title := strings.TrimSpace(firstLine(w.Task)); title != "" {
		return capRunes(title, larkTaskTitleCap)
	}
	return capRunes(strings.TrimSpace(w.Topic), larkTaskTitleCap)
}

func (sp *Super) reportSourceLocked(w *Worker) *reportSource {
	machine := "hub"
	if m, err := sp.s.herdr.machine(w.Machine); err == nil {
		machine = machineDisplayLabel(*m)
	} else if w.Machine != "" {
		machine = w.Machine
	}
	return &reportSource{
		Title: reportSourceTitle(w), Agent: agentLabel(w.Kind), Machine: machine,
		Worker: w.Name, CreatedAt: w.CreatedAt, PaneID: w.PaneID, Session: w.Session,
	}
}
