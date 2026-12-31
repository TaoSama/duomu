package duomu

import (
	"context"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// routerInUseMax is how long a main session at work holds off a switch once
// every channel has run out. The switch then leaves its pane open.
const routerInUseMax = 2 * time.Hour

// routerInUse is since when each look found the main session at work.
type routerInUse struct{ since, checked time.Time }

type paneWork int

const (
	paneFree       paneWork = iota // idle, or at a menu about the quota or a login
	paneBackground                 // only a command runs in the background, perhaps a server that never ends
	paneBusy                       // a turn, a compaction, or a dialog that waits for an answer
)

// claudeQuotaWaitChoiceRe matches Claude's own menu at a usage limit.
var claudeQuotaWaitChoiceRe = regexp.MustCompile(`(?i)\bwait\b.*\b(?:limit|quota)\b.*\bresets?\b`)

// codexQuotaDialogRe matches Codex's menus at and close to a usage limit.
var codexQuotaDialogRe = regexp.MustCompile(`^(?:Usage limit reached\b.*\bRequest increase\?|You['’]ve reached your workspace credit limit\b.*\bNotify owner\?|Approaching rate limits(?: .*)?)$`)

// routerInUse reports whether an automatic switch has to wait for the main
// session. A background command holds off only the return to the primary, while
// a backup works: a session without a channel cannot use its result, and the
// switch leaves the pane open.
func (sp *Super) routerInUse(ctx context.Context) bool {
	sp.mu.Lock()
	now := sp.now()
	agent, _ := sp.cachedRouterLiveLocked(time.Now())
	busy := !sp.webTypingUntilLocked(now).IsZero()
	exhausted := sp.routerFallback.Phase == fallbackExhausted
	sp.mu.Unlock()
	if !busy {
		work := sp.routerPaneWork(ctx, agent.Pane, agent.Kind, agent.Status)
		busy = work == paneBusy || work == paneBackground && !exhausted
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !busy {
		sp.routerInUseSeen = routerInUse{}
		return false
	}
	seen := sp.routerInUseSeen
	if seen.since.IsZero() || now.Sub(seen.checked) > routerInUseMax {
		seen.since = now
	}
	seen.checked = now
	sp.routerInUseSeen = seen
	return !exhausted || now.Sub(seen.since) < routerInUseMax
}

// routerPaneWork is what closing pane would cut short. A screen that cannot be
// read counts as busy.
func (sp *Super) routerPaneWork(ctx context.Context, pane, kind, status string) paneWork {
	if pane == "" {
		return paneFree
	}
	if status == "working" || status == compacting {
		return paneBusy
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sp.s.herdr.ReadFresh(ctx, pane, "detection", "text", 0)
	if notFound(err) {
		return paneFree
	}
	if err != nil {
		log.Printf("read main session %s before a switch: %v", pane, err)
		return paneBusy
	}
	dialog, visible := visibleApproval(res.Text)
	switch {
	case visible && !channelDialog(dialog, kind), !visible && status == "blocked":
		return paneBusy
	case hasBackground(res.Text):
		return paneBackground
	}
	return paneFree
}

// channelDialog reports whether a dialog of kind's CLI only says that the channel
// is out of quota or logged out: the moment to switch. Any other dialog, such
// as a question an agent asks about its quota, waits for an answer.
func channelDialog(dialog Approval, kind string) bool {
	if mark := classifyApproval(dialog); mark != nil {
		return isLoginApprovalMark(mark)
	}
	lines := trimBlank(strings.Split(dialog.Question, "\n"))
	if len(lines) == 0 {
		return false
	}
	switch normalizeAuthKind(kind) {
	case "antigravity":
		_, quota := agyQuotaExhaustedDialog(dialog)
		return quota
	case "claude":
		return strings.TrimSpace(lines[len(lines)-1]) == "What do you want to do?" &&
			slices.ContainsFunc(dialog.Choices, func(c Choice) bool { return claudeQuotaWaitChoiceRe.MatchString(c.Label) })
	case "codex":
		for i := range lines {
			if codexQuotaDialogRe.MatchString(oneLine(strings.Join(lines[i:], "\n"))) {
				return true
			}
		}
	}
	return false
}

// keepOldColdRouter leaves the replaced main session running in its own pane.
// The record keeps later launches from taking it for the current one.
func (sp *Super) keepOldColdRouter(intent *routerSwitchIntent, ws Workspace, pane, session string) (bool, error) {
	err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		rt.PreservedWorkspaces, rt.KeptPanes = maps.Clone(rt.PreservedWorkspaces), maps.Clone(rt.KeptPanes)
		ensureMap(&rt.PreservedWorkspaces)
		ensureMap(&rt.KeptPanes)
		rt.KeptSessions = maps.Clone(rt.KeptSessions)
		ensureMap(&rt.KeptSessions)
		rt.KeptSessions[pane] = keptSession{Session: session, Hub: hubMachineID()}
		rt.PreservedWorkspaces[ws.ID], rt.KeptPanes[pane] = ws.Label, ws.ID
		rt.Intent.State = coldSwitchLaunching
	})
	if err != nil {
		return false, err
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.invalidateRouterLiveLocked()
	sp.addEntryLocked("event", mainThread, "原会话还有活在做或有字没发出，没有关闭，可在终端查看", "", "info")
	return true, nil
}
