package duomu

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// ---------------------------------------------------------------- recall

// Show renders any object by id with links to related ids (chain of recall).
func (sp *Super) Show(ctx context.Context, id string, before int64) (string, bool) {
	sp.mu.Lock()
	if t := sp.lookupTriggerLocked(id); t != nil {
		defer sp.mu.Unlock()
		return sp.renderTriggerShowLocked(t), true
	}
	if out, ok := sp.showThreadLocked(id, before); ok {
		sp.mu.Unlock()
		return out, true
	}
	if w := sp.st.Workers[id]; w != nil {
		worker := *w
		lastActive := latestWorkerActivity(w.CreatedAt, w.ReportAt)
		sp.mu.Unlock()
		return sp.showWorker(ctx, worker, lastActive), true
	}
	sp.mu.Unlock()
	return "", false
}

func (sp *Super) lookupTriggerLocked(id string) *Trigger {
	t := sp.st.trigger(id)
	if t == nil && sp.db != nil {
		var err error
		if t, err = triggerByID(sp.db, id); err != nil {
			log.Printf("show %s: %v", id, err)
		}
	}
	return t
}

func (sp *Super) renderTriggerShowLocked(t *Trigger) string {
	var b strings.Builder
	if isLarkSource(t.effectiveExtSource()) {
		th := t.effectiveExtThread()
		fmt.Fprintf(&b, "trigger %s · 飞书请求资料（每行缩进）\nthread: %s\n", t.ID, th)
		writeInboxHref(&b, th)
		b.WriteString(indent(larkPromptData(t.Text), "  ") + "\n")
		return b.String()
	}
	fmt.Fprintf(&b, "trigger %s\nsource: %s  thread: %s  from: %s  at: %s  status: %s  action: %s\n", t.ID, t.Source, t.Thread, t.From, t.At.Format(time.RFC3339), sp.triggerStatusLocked(t), t.Action)
	if t.Ref != "" {
		fmt.Fprintf(&b, "ref: %s\n", t.Ref)
	}
	if t.LarkRequestTrigger != "" {
		fmt.Fprintf(&b, "original Feishu request: #%s\n", t.LarkRequestTrigger)
	}
	writeInboxHref(&b, t.Thread)
	if t.PromptNote != "" {
		fmt.Fprintf(&b, "\n%s\n", t.PromptNote)
	}
	fmt.Fprintf(&b, "\n%s\n", t.Text)
	return b.String()
}

func (sp *Super) List() string {
	return sp.listWithOptions(true)
}

func (sp *Super) listWithOptions(includeWatchTimers bool) string {
	var machines []Machine
	if sp.s != nil && sp.s.herdr != nil {
		machines = sp.s.herdr.Machines()
	}
	capMap := sp.machineCapacitySnapshot(machines)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var b strings.Builder
	b.WriteString("machines (pass the name to `duomu spawn -machine`):\n")
	for _, m := range machines {
		state := "online"
		if !m.Local && !m.Online {
			state = "offline"
		}
		id := m.ID
		if m.Local {
			id = "hub"
		}
		ci := capMap[m.ID]
		extra := ""
		if ci.Limit > 0 {
			extra += fmt.Sprintf("  workers=%d/%d", ci.Running, ci.Limit)
		} else if ci.Running > 0 {
			extra += fmt.Sprintf("  workers=%d", ci.Running)
		}
		if ci.SampleValid && ci.Sample.TotalBytes > 0 {
			used := ci.Sample.TotalBytes - ci.Sample.AvailableBytes
			extra += fmt.Sprintf("  mem=%s/%s(%.0f%% free)", formatBytesIEC(used), formatBytesIEC(ci.Sample.TotalBytes), memAvailPct(ci.Sample))
			if ci.Sample.HasLoad {
				if ci.Cores > 0 {
					extra += fmt.Sprintf("  load=%.2f/%d", ci.Sample.Load1, ci.Cores)
				} else {
					extra += fmt.Sprintf("  load=%.2f", ci.Sample.Load1)
				}
			}
			extra += "  guard=" + ci.GuardLevel
		}
		fmt.Fprintf(&b, "  %-14s %-8s %s  home=%s%s\n", id, state, m.Name, m.Home, extra)
	}
	b.WriteString("workers:\n")
	names := make([]string, 0, len(sp.st.Workers))
	for n := range sp.st.Workers {
		names = append(names, n)
	}
	sort.Strings(names)
	any := false
	now := time.Now()
	for _, n := range names {
		w := sp.st.Workers[n]
		if w.Ended && now.Sub(w.retentionStart()) > 24*time.Hour {
			continue
		}
		any = true
		fmt.Fprintf(&b, "  %-14s %-8s %-8s thread=%s  %s\n", w.Name, w.Kind, workerDisplayStatus(w), w.Thread, clip(firstLine(w.Task), 70))
	}
	if !any {
		b.WriteString("  (none)\n")
	}
	b.WriteString("threads:\n")
	ths := make([]*Thread, 0, len(sp.st.Threads))
	for _, th := range sp.st.Threads {
		ths = append(ths, th)
	}
	sort.Slice(ths, func(i, j int) bool { return ths[i].LastAt.After(ths[j].LastAt) })
	for i, th := range ths {
		if i >= 12 {
			break
		}
		fmt.Fprintf(&b, "  %-28s last=%s subscribers=%s\n", th.ID, th.LastAt.Format("01-02 15:04"), strings.Join(th.Subscribers, ","))
	}
	b.WriteString("timers:\n")
	for _, t := range sp.st.Timers {
		if t.Enabled && t.DecisionID == "" {
			if !includeWatchTimers && isWatchTimer(t) {
				continue
			}
			if t.Paused {
				fmt.Fprintf(&b, "  %s %q paused → %s\n", t.ID, t.Spec, clip(t.Text, 60))
			} else {
				fmt.Fprintf(&b, "  %s %q next=%s → %s\n", t.ID, t.Spec, t.NextRun.Format("01-02 15:04"), clip(t.Text, 60))
			}
		}
	}
	return b.String()
}
