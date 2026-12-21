package duomu

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
)

const compacting = "compacting"

var (
	claudeCompactLine      = regexp.MustCompile(`^[*✻✽✶✳✢·]\s+Compacting (?:conversation|context)(?:…|\.\.\.)?(?:\s+\(.*)?$`)
	codexCompactLine       = regexp.MustCompile(`^[•◦]\s+Compacting context(?:…|\.\.\.)?(?:\s+\(.*)?$`)
	agyCompactLine         = regexp.MustCompile(`^[\x{2800}-\x{28ff}]\s+Compacting conversation(?:…|\.\.\.)?(?:\s+\(.*)?$`)
	agyWorkingSpinner      = regexp.MustCompile(`^[\x{2800}-\x{28ff}]\s+\S`)
	activeEscCancelHint    = regexp.MustCompile(`(?i)[(（][^()（）]*\besc to cancel\b[^()（）]*[)）]`)
	activeEscInterruptHint = regexp.MustCompile(`(?i)[(（][^()（）]*\besc to interrupt\b[^()（）]*[)）]`)
)

func canCompact(kind, status string) bool {
	k := externalKinds[kind]
	return (k == "claude" || k == "codex" || k == "agy") &&
		(status == "working" || status == "idle" || status == "done" || status == "unknown")
}

// screenCompacting only reads the live footer. Quoted status text, slash
// commands, completion notices, and the error from a failed compact don't
// count as a compaction in progress.
func screenCompacting(kind, screen string) bool {
	var re *regexp.Regexp
	switch externalKinds[kind] {
	case "claude":
		re = claudeCompactLine
	case "codex":
		re = codexCompactLine
	case "agy":
		re = agyCompactLine
	default:
		return false
	}
	lines := strings.Split(screen, "\n")
	interruptBelow := false
	for i, seen := len(lines)-1, 0; i >= 0 && seen < 8; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		lower := strings.ToLower(line)
		interrupt := strings.Contains(lower, "esc to interrupt") || strings.Contains(lower, "esc to cancel")
		if re.MatchString(line) && (interrupt || interruptBelow) {
			return true
		}
		interruptBelow = interruptBelow || interrupt
	}
	return false
}

// screenWorking reports whether a pane's active composer chrome shows an
// ongoing turn or queued follow-ups even when herdr reports done/idle.
// Every cue is anchored to the active composer so quoted scrollback cannot match.
func screenWorking(kind, screen string) bool {
	k := externalKinds[kind]
	if k == "" || screen == "" || screenAsks(screen) {
		return false
	}
	if len(screenQueuedRaw(k, screen)) > 0 {
		return true
	}
	lines := strings.Split(screen, "\n")
	top, box, bottom, ok := composerBounds(lines, k)
	if !ok {
		return false
	}
	belowStart := bottom + 1
	if bottom == len(lines) {
		belowStart = box + 1
	}
	agyIdleFooter := false
	for i := belowStart; i < len(lines); i++ {
		low := strings.ToLower(strings.TrimSpace(lines[i]))
		if low == "" {
			continue
		}
		switch k {
		case "agy":
			if strings.Contains(low, "esc to cancel") || strings.HasPrefix(low, agyQueueFooter) {
				return true
			}
			if strings.Contains(low, "? for shortcuts") {
				agyIdleFooter = true
			}
		case "claude":
			if strings.Contains(low, "esc to interrupt") || claudeQueueFooterLine(lines[i]) {
				return true
			}
		case "codex":
			if strings.Contains(low, "esc to interrupt") {
				return true
			}
		}
	}
	if k == "agy" && agyIdleFooter {
		return false
	}
	const limit = 8
	for i, seen := top-1, 0; i >= 0 && seen < limit; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		switch k {
		case "agy":
			if seen == 1 && isAgySendingLine(line) {
				return true
			}
			if agyWorkingSpinner.MatchString(line) && activeEscCancelHint.MatchString(line) {
				return true
			}
		case "claude":
			if liveSpinner.MatchString(line) && activeEscInterruptHint.MatchString(line) {
				return true
			}
		case "codex":
			if (strings.HasPrefix(line, "• ") || strings.HasPrefix(line, "◦ ")) && activeEscInterruptHint.MatchString(line) {
				return true
			}
		}
	}
	return false
}

const maxCompactionReadsPerMachine = 4

// markCompacting reads the screen before routing messages or settling turns,
// catching both compaction and active turns that herdr reports as done/idle.
// Panes already confirmed clean within dialogCheckTTL are skipped, and reads
// are bounded per machine to avoid tunnel fanout bursts.
func (sp *Super) markCompacting(ctx context.Context, live map[string]liveAgent) {
	type candidate struct {
		name      string
		agent     liveAgent
		wasComp   bool
		askGen    uint64
	}
	var candidates []candidate
	h := sp.s.herdr
	sp.mu.Lock()
	for name, a := range live {
		if a.stillStarting() || !canCompact(a.Kind, a.Status) {
			continue
		}
		w := sp.st.Workers[name]
		if name != routerName && (w == nil || (w.Ended && (w.Stopped || w.Status != "gone" || w.PaneID != a.Pane))) {
			continue
		}
		wasComp := w != nil && w.compacting
		candidates = append(candidates, candidate{name: name, agent: a, wasComp: wasComp})
	}
	sp.mu.Unlock()

	filtered := candidates[:0]
	for _, c := range candidates {
		if !c.wasComp {
			if (c.agent.Status == "idle" || c.agent.Status == "done" || c.agent.Status == "unknown") &&
				h.hasFreshCleanDialogCheck(c.agent.Pane, c.agent.Status) {
				continue
			}
			if h.hasFreshCleanCompactCheck(c.agent.Pane, c.agent.Status) {
				continue
			}
		}
		c.askGen = h.askGeneration(c.agent.Pane)
		filtered = append(filtered, c)
	}
	if len(filtered) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	type override struct {
		name   string
		status string
	}
	sems := make(map[string]chan struct{})
	for _, c := range filtered {
		m := machineOf(c.agent.Pane)
		if _, ok := sems[m]; !ok {
			sems[m] = make(chan struct{}, maxCompactionReadsPerMachine)
		}
	}
	var reads sync.WaitGroup
	detected := make(chan override, len(filtered))
	for _, c := range filtered {
		sem := sems[machineOf(c.agent.Pane)]
		reads.Go(func() {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			screen, err := h.Read(ctx, c.agent.Pane, "detection", "text", 0)
			if err != nil {
				return
			}
			switch {
			case screenCompacting(c.agent.Kind, screen.Text):
				h.clearCompactCheck(c.agent.Pane)
				detected <- override{c.name, compacting}
			case (c.agent.Status == "done" || c.agent.Status == "idle" || c.agent.Status == "unknown") && screenWorking(c.agent.Kind, screen.Text):
				h.clearCompactCheck(c.agent.Pane)
				detected <- override{c.name, "working"}
			default:
				h.recordCleanCompactCheck(c.agent.Pane, c.agent.Status, c.askGen)
			}
		})
	}
	reads.Wait()
	close(detected)
	for o := range detected {
		a := live[o.name]
		a.Status = o.status
		live[o.name] = a
	}
}
