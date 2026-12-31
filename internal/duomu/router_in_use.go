package duomu

import (
	"context"
	"log"
	"regexp"
	"time"
)

const (
	// routerInUseMax is how long a main session at work holds off a switch once
	// every channel has run out. The switch then leaves its pane open.
	routerInUseMax   = 2 * time.Hour
	routerInUseEvery = 15 * time.Second // between looks at a session that is at work
)

// routerInUse is since when each look found the main session at work.
type routerInUse struct{ since, checked time.Time }

// claudeQuotaWaitChoiceRe matches Claude's own menu at a usage limit.
var claudeQuotaWaitChoiceRe = regexp.MustCompile(`(?i)\bwait\b.*\b(?:limit|quota)\b.*\bresets?\b`)

// routerInUse reports whether an automatic switch has to wait for the main
// session. While backups still work it waits as long as it takes.
func (sp *Super) routerInUse(ctx context.Context) bool {
	sp.mu.Lock()
	now := sp.now()
	seen := sp.routerInUseSeen
	agent, _ := sp.cachedRouterLiveLocked(time.Now())
	busy := !sp.webTypingUntilLocked(now).IsZero()
	sp.mu.Unlock()
	if !busy {
		busy = !seen.since.IsZero() && now.Sub(seen.checked) < routerInUseEvery || sp.routerPaneAtWork(ctx, agent.Pane, agent.Status)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !busy {
		sp.routerInUseSeen = routerInUse{}
		return false
	}
	if seen.since.IsZero() || now.Sub(seen.checked) > routerInUseMax {
		seen.since = now
	}
	if now.Sub(seen.checked) >= routerInUseEvery {
		seen.checked = now
	}
	sp.routerInUseSeen = seen
	return sp.routerFallback.Phase != fallbackExhausted || now.Sub(seen.since) < routerInUseMax
}

// routerPaneAtWork reports whether closing pane would cut work short: a turn, a
// command in the background or a dialog. A menu about the quota is no work. A
// screen that cannot be read counts as work.
func (sp *Super) routerPaneAtWork(ctx context.Context, pane, status string) bool {
	if pane == "" {
		return false
	}
	if status == "working" || status == compacting {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sp.s.herdr.ReadFresh(ctx, pane, "detection", "text", 0)
	if err != nil {
		if !notFound(err) {
			log.Printf("read main session %s before a switch: %v", pane, err)
		}
		return !notFound(err)
	}
	if hasBackground(res.Text) {
		return true
	}
	dialog, visible := visibleApproval(res.Text)
	if !visible {
		return status == "blocked"
	}
	if _, quota := agyQuotaExhaustedDialog(dialog); quota {
		return false
	}
	for _, choice := range dialog.Choices {
		if claudeQuotaWaitChoiceRe.MatchString(choice.Label) {
			return false
		}
	}
	return true
}

// keepOldColdRouter leaves the replaced main session running in its own pane.
func (sp *Super) keepOldColdRouter(intent *routerSwitchIntent, ws Workspace) (bool, error) {
	sp.mu.Lock()
	err := sp.recordPreservedRouterWorkspaceLocked(ws)
	sp.mu.Unlock()
	if err != nil {
		return false, err
	}
	advanced, err := sp.advanceColdFromOld(intent)
	if advanced {
		sp.mu.Lock()
		sp.addEntryLocked("event", mainThread, "原会话还有活在做，没有关闭，可在终端查看", "", "info")
		sp.mu.Unlock()
	}
	return advanced, err
}
