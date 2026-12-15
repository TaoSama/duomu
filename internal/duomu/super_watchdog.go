package duomu

import (
	"context"
	"crypto/sha1"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
)

// watchdog is the external control loop: it restarts the router when work is
// waiting and flags workers that look stuck (screen unchanged while working).
func (sp *Super) watchdog(ctx context.Context, live map[string]liveAgent, routerAlive bool) {
	type watchTarget struct {
		w         *Worker
		name      string
		thread    string
		task      string
		createdAt time.Time
	}
	sp.mu.Lock()
	stall := time.Duration(sp.st.Settings.StallMinutes) * time.Minute
	var watch []watchTarget
	for _, w := range sp.st.Workers {
		if !w.Ended && w.Status == "working" {
			watch = append(watch, watchTarget{w: w, name: w.Name, thread: w.Thread, task: w.Task, createdAt: w.CreatedAt})
		}
	}
	sp.mu.Unlock()
	for _, t := range watch {
		a, ok := live[t.name]
		if !ok {
			continue
		}
		if a.Status == compacting {
			sp.mu.Lock()
			if _, ok := sp.workerMatchesGenerationLocked(t.name, t.w, t.createdAt); ok {
				delete(sp.lastScreen, t.name)
			}
			sp.mu.Unlock()
			continue
		}
		res, err := sp.s.herdr.Read(ctx, a.Pane, "detection", "text", 0)
		if err != nil {
			continue
		}
		// A live worker stuck in the CLI's own retry loop on deterministic
		// hard-quota exhaustion can never recover: confirm across two reads
		// before aborting so transient tool output never triggers a false kill.
		if msg, hit := detectWorkerHardQuotaScreen(res.Text, t.task); hit {
			if sp.confirmAuthWall(t.name, a.Pane, workerHardQuotaRule, time.Now()) {
				sp.failWorkerHardQuota(ctx, t.w, msg)
			}
			continue
		}
		sp.clearAuthWallPending(t.name)
		h := progressHash(res.Text)
		now := time.Now()
		notify := false
		sp.mu.Lock()
		if _, ok := sp.workerMatchesGenerationLocked(t.name, t.w, t.createdAt); ok && !t.w.Ended && t.w.Status == "working" {
			sp.observeWorkerPostReportScreenLocked(t.name, res.Text, h, now)
			m := sp.lastScreen[t.name]
			if m.hash != h {
				sp.lastScreen[t.name] = screenMark{hash: h, since: now}
			} else if !m.flag && stall > 0 && time.Since(m.since) > stall {
				m.flag = true
				sp.lastScreen[t.name] = m
				notify = true
			}
		}
		sp.mu.Unlock()
		if notify {
			sp.Ingest("system", t.thread, "watchdog",
				fmt.Sprintf("watchdog: worker %s has shown no visible progress for %d min while 'working'. Inspect with `collie show %s`; send guidance, stop it, or tell the human.", t.name, int(stall.Minutes()), t.name), "", "", t.name)
		}
	}
	sp.watchRouter(ctx, live, stall)
}

const routerStalledProblem = "Collie 再次卡住，可以查看终端或点「换 Agent 重试」。"

// watchRouter catches Collie itself hanging mid-turn (a stream that never
// ends, a tool that never returns): nothing but the timer moves on its screen.
// A private turn gets a bare interrupt. For other turns, the first interrupt
// asks Collie to carry on and a second stall tells the human.
func (sp *Super) watchRouter(ctx context.Context, live map[string]liveAgent, stall time.Duration) {
	a, ok := live[routerName]
	if !ok || stall <= 0 || a.Status != "working" {
		sp.mu.Lock()
		sp.routerScreen = screenMark{}
		if ok && (a.Status == "done" || a.Status == "idle") {
			sp.routerNudged = false
			if sp.routerProblem == routerStalledProblem {
				sp.routerProblem = ""
				sp.changed()
			}
		}
		sp.mu.Unlock()
		return
	}
	res, err := sp.s.herdr.Read(ctx, a.Pane, "detection", "text", 0)
	if err != nil {
		return
	}
	h := progressHash(res.Text)
	sp.mu.Lock()
	m := sp.routerScreen
	if m.hash != h {
		sp.routerScreen = screenMark{hash: h, since: time.Now()}
		sp.mu.Unlock()
		return
	}
	if m.flag || time.Since(m.since) < stall {
		sp.mu.Unlock()
		return
	}
	m.flag = true
	sp.routerScreen = m
	mins := int(time.Since(m.since).Minutes())
	if sp.privateAskPane == a.Pane {
		sp.mu.Unlock()
		// Keep the private transcript boundary intact and let the next queued
		// message go through once herdr sees the Router idle again.
		interrupted := "已自动打断"
		tone := "info"
		if err := sp.s.herdr.SendKeys(ctx, a.Pane, "esc"); err != nil {
			log.Printf("interrupt private Router turn: %T", err)
			interrupted, tone = "未能自动打断", "error"
		}
		sp.mu.Lock()
		sp.addEntryLocked("event", mainThread, fmt.Sprintf("Collie 卡住了 %d 分钟没有动静，%s", mins, interrupted), "", tone)
		sp.mu.Unlock()
		return
	}
	if sp.routerBusySendingLocked() || sp.routerRestarting || sp.routerSwitch != nil || (sp.hasActiveRouterTurnLocked() && sp.routerTurn.Failed) {
		sp.mu.Unlock()
		return
	}
	if sp.routerNudged {
		sp.routerProblem = routerStalledProblem
		sp.addEntryLocked("event", mainThread, fmt.Sprintf("Collie 又卡住了（%d 分钟没有动静，自动打断过一次没好）。可以查看终端或点「换 Agent 重试」。", mins), routerName, "error")
		sp.mu.Unlock()
		return
	}
	sp.routerNudged, sp.routerSending = true, true
	sp.addEntryLocked("event", mainThread, fmt.Sprintf("Collie 卡住了 %d 分钟没有动静，已自动打断让它继续", mins), "", "info")
	sp.mu.Unlock()
	go func() {
		defer func() {
			sp.mu.Lock()
			sp.routerSending = false
			sp.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := sp.s.herdr.SendKeys(ctx, a.Pane, "esc"); err != nil {
			log.Printf("interrupt Router: %v", err)
			return
		}
		time.Sleep(2 * time.Second)
		if sp.s.privateWorkbenchPane(a.Pane) {
			return // a new private turn may have started after the interrupt
		}
		if err := sp.s.herdr.Prompt(ctx, a.Pane, fmt.Sprintf("%s: nothing on your screen changed for %d min, so Collie interrupted it. Carry on with what you were doing; the events you had are still yours to handle. A command that hangs is a job for a worker: hand it over.", routerRetryMark, mins)); err != nil {
			log.Printf("router nudge: %v", err)
			return
		}
		sp.mu.Lock()
		if turn := sp.routerTurn; turn != nil && !turn.emptyTerminalRegion() && turn.Pane == a.Pane {
			next := *turn
			next.LastAt = time.Now()
			sp.saveRouterProgressLocked(&next, sp.routerFresh)
		}
		sp.mu.Unlock()
	}()
}

// progressHash fingerprints a pane's screen for the watchdog, leaving out what
// moves on its own while an agent waits: the spinner line ("✻ Thinking… (3m
// 21s · esc to interrupt)", "Working (12s • esc to interrupt)") and numbers.
func progressHash(screen string) string {
	var b strings.Builder
	for _, l := range strings.Split(screen, "\n") {
		if strings.Contains(strings.ToLower(l), "esc to interrupt") || strings.Contains(strings.ToLower(l), "esc to cancel") {
			continue
		}
		b.WriteString(strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return -1
			}
			return r
		}, l))
		b.WriteByte('\n')
	}
	return fmt.Sprintf("%x", sha1.Sum([]byte(b.String())))
}
