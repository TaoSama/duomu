package duomu

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	dreamRunningSnapshotBudget = 16 << 10
	dreamRunningSnapshotCutoff = "... (further entries left out for length; a missing entry does not mean it has ended.)"
)

// formatDreamRunningSnapshot strips the CLI spawn hint from the Hub's list
// output and caps the snapshot section at maxBytes on a line boundary.
func formatDreamRunningSnapshot(raw string, maxBytes int) string {
	if strings.HasPrefix(raw, "machines (") {
		if i := strings.Index(raw, ":\n"); i > 0 {
			raw = "machines:\n" + raw[i+2:]
		}
	}
	raw = strings.TrimRight(raw, "\n")
	if maxBytes <= 0 || len(raw) <= maxBytes {
		return raw
	}
	lines := strings.Split(raw, "\n")
	keep := 0
	used := 0
	for k, line := range lines {
		if k > 0 {
			used++
		}
		used += len(line)
		if used+1+len(dreamRunningSnapshotCutoff) > maxBytes {
			break
		}
		keep = k + 1
	}
	for keep > 0 && !strings.HasPrefix(lines[keep-1], "  ") {
		keep--
	}
	if keep == 0 {
		return dreamRunningSnapshotCutoff
	}
	return strings.Join(lines[:keep], "\n") + "\n" + dreamRunningSnapshotCutoff
}

// writeDreamInput condenses what happened since the last dream into dream/input.md.
func (sp *Super) writeDreamInput(ctx context.Context) error {
	since := sp.lastDream()
	var b strings.Builder
	fmt.Fprintf(&b, "# What happened since the last dream (%s)\n\n", func() string {
		if since.IsZero() {
			return "never"
		}
		return since.Format("2006-01-02 15:04")
	}())

	b.WriteString("## Running sessions and timers (Hub snapshot)\n\n")
	b.WriteString(formatDreamRunningSnapshot(sp.listWithOptions(true), dreamRunningSnapshotBudget))
	b.WriteString("\n\n")

	b.WriteString("## Chat with the human and Duomu's event log\n\n")
	sp.mu.Lock()
	var lines []string
	for _, e := range sp.st.Entries {
		if e.At.Before(since) || e.Tone == dreamSkillCard {
			continue
		}
		who := map[string]string{"user": "human", "collie": "Duomu"}[e.Role]
		if who == "" {
			who = "event"
		}
		lines = append(lines, fmt.Sprintf("- %s %s: %s", e.At.Format("01-02 15:04"), who, clip(oneLine(e.Text), 600)))
	}
	sp.mu.Unlock()
	if len(lines) > 500 {
		lines = lines[len(lines)-500:]
	}
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteString("\n\n## Duomu's own sessions (its reasoning and the commands it ran)\n")

	history.Lock()
	sp.s.loadHistory()
	var sess []*Ended
	for _, h := range history.list {
		if h.isRouter() && h.Ended.After(since) {
			sess = append(sess, h)
		}
	}
	history.Unlock()
	sort.Slice(sess, func(i, j int) bool { return sess[i].Ended.Before(sess[j].Ended) })
	const budget = 240 << 10
	var parts []string
	for _, h := range sess {
		var msgs []*Message
		if h.Machine != "" {
			page := sp.remoteMessages(ctx, h)
			msgs = withoutWBAskTurns(page.Messages, page.Earlier > 0)
		} else if path, format := sp.s.findTranscript(h.Kind, "id", h.Session, "", ""); path != "" {
			tr := newTranscript(transcriptPath(path, format), format)
			if err := tr.load(ctx, nil, false); err != nil {
				log.Printf("duomu: read ended session: %v", err)
			}
			msgs = tr.publicMessages()
		}
		if len(msgs) == 0 {
			continue
		}
		var p strings.Builder
		fmt.Fprintf(&p, "\n### %s (ended %s)\n\n", h.Title, h.Ended.Format("01-02 15:04"))
		for _, m := range msgs {
			switch m.Kind {
			case "user":
				fmt.Fprintf(&p, "IN: %s\n\n", clip(m.Text, 1500))
			case "assistant":
				fmt.Fprintf(&p, "DUOMU: %s\n\n", clip(m.Text, 1500))
			case "tool":
				fmt.Fprintf(&p, "TOOL %s: %s → %s\n\n", m.Name, clip(oneLine(m.Input), 300), clip(oneLine(m.Output), 300))
			}
		}
		parts = append(parts, p.String())
	}
	// Newest sessions matter most: drop the oldest when over budget.
	total := 0
	keep := 0
	for i := len(parts) - 1; i >= 0; i-- {
		if total+len(parts[i]) > budget && keep > 0 {
			break
		}
		total += len(parts[i])
		keep++
	}
	if keep < len(parts) {
		fmt.Fprintf(&b, "\n(%d older sessions left out for length.)\n", len(parts)-keep)
	}
	for _, p := range parts[len(parts)-keep:] {
		if len(p) > budget {
			p = "…(start cut)…\n" + p[len(p)-budget:]
		}
		b.WriteString(p)
	}
	if len(parts) == 0 {
		b.WriteString("\n(no session logs found)\n")
	}
	titles, err := sp.openDreamSkillTitlesForInput()
	if err != nil {
		return err
	}
	if len(titles) > 0 {
		b.WriteString("\n\n## Open skill candidates\n\n- ")
		b.WriteString(strings.Join(titles, "\n- "))
		b.WriteByte('\n')
	}
	dir := filepath.Join(sp.routerDir(), "dream")
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "input.md"), []byte(b.String()), 0o600)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (sp *Super) renderDreamPrompt(at time.Time, bin string) string {
	return dreamText(journalName(at), bin, sp.legacyMemory(), sp.s.workbenchOn())
}
