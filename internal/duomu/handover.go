package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
)

// Duomu's own session grows with every event it handles. Before it fills up,
// Duomu hands over: it writes what matters into memory/, then the hub
// starts it again in a fresh session that begins by reading it. The
// old session stays readable from the handover line in chat.

// What a session reads up front from memory/. upFrontBudget covers the files
// Duomu writes (instructions.md, notes/index.md, open tasks) and is the number
// every prompt and the memory page judge against (10 KB fits ~3K tokens of
// 3-byte UTF-8 Chinese); messages.md is written by the hub and shown separately.
const upFrontBudget = 10 << 10

type handover struct {
	at         time.Time
	kind       string
	session    string
	machine    string // where the router runs, "" for the hub
	worked     bool
	target     *routerSelection
	completion uint64
}

func (sp *Super) handingOver() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.handover != nil
}

// rotateAtLocked is the usage (percent) that triggers a handover; 0 = never.
func (sp *Super) rotateAtLocked() int {
	switch pct := sp.st.Settings.RotatePct; {
	case pct < 0:
		return 0
	case pct == 0:
		return 60
	default:
		return pct
	}
}

func (sp *Super) checkHandover(ctx context.Context, live map[string]liveAgent, answered map[string]bool, queued bool) {
	a, alive := live[routerName]
	sp.mu.Lock()
	pending := sp.routerSwitch != nil
	sp.expireAgentSwitchLocked(time.Now())
	// The handover prompt instructs an existing pane to write memory directly.
	if sp.checkRouterWritable() != nil {
		sp.mu.Unlock()
		return
	}
	h, target := sp.handover, sp.routerSwitch
	if sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe || (target == nil && sp.routerFallback.Intent != nil) {
		sp.mu.Unlock()
		return
	}
	if pending && target == nil {
		sp.mu.Unlock()
		return
	}
	if target != nil && h == nil && target.sourceClosed {
		if !answered[target.Machine] {
			sp.mu.Unlock()
			return
		}
		next := *target
		next.pane, next.skipHandover = "", true
		h = &handover{at: time.Now(), machine: target.source.Machine, target: &next}
		sp.handover = h
		sp.changed()
		sp.mu.Unlock()
		sp.finishHandover(ctx, h)
		return
	}
	if target != nil && h == nil && (target.awaitSource || (!answered[target.source.Machine] && target.source.Machine != target.Machine)) {
		machine := target.source.Machine
		if !answered[machine] && sp.routerSourceOfflineLocked(machine) {
			if !answered[target.Machine] {
				sp.cancelAgentSwitchLocked("目标电脑未响应，请检查设备连接后重试。")
				sp.mu.Unlock()
				return
			}
			next := *target
			next.pane, next.sourceOffline, next.skipHandover = "", true, true
			h = &handover{at: time.Now(), machine: machine, target: &next}
			sp.handover = h
			sp.changed()
			sp.mu.Unlock()
			sp.finishHandover(ctx, h)
			return
		}
		if !answered[machine] || sp.routerCwd(machine) == "" {
			sp.mu.Unlock()
			return
		}
		// The source came back. Bind the handover to the session now visible.
		target.awaitSource = false
		target.pane, target.session = a.Pane, a.Session
		target.skipHandover = alive && sp.skipRouterHandoverLocked(a)
	}
	// A stopped source can still sync.
	if target != nil && !alive && answered[target.source.Machine] {
		next := *target
		next.pane, next.skipHandover = "", true
		h = &handover{at: time.Now(), machine: target.source.Machine, target: &next}
		sp.handover = h
		sp.changed()
		sp.mu.Unlock()
		sp.finishHandover(ctx, h)
		return
	}
	if !alive || sp.dream != nil {
		if target == nil || answered[sp.routerOnLocked()] {
			sp.routerUsage = ctxUsage{}
		}
		sp.mu.Unlock()
		return
	}
	if target != nil && target.pane == a.Pane && target.session == "" && a.Session != "" {
		target.session = a.Session
	}
	if target != nil && (a.Pane != target.pane || a.Session != target.session || !sp.routerSwitchSourceLocked(*target)) {
		sp.cancelAgentSwitchLocked("原会话或启动设置已变更，请重试。")
		sp.mu.Unlock()
		return
	}
	machine := sp.routerOnLocked()
	at := sp.rotateAtLocked()
	paused := sp.st.Settings.Paused
	if target != nil && h == nil && sp.skipRouterHandoverLocked(a) {
		target.skipHandover = true
	}
	if target != nil && h == nil && target.skipHandover {
		next := *target
		h = &handover{at: time.Now(), kind: a.Kind, session: a.Session, machine: target.source.Machine, target: &next}
		sp.handover = h
		sp.changed()
		sp.mu.Unlock()
		sp.finishHandover(ctx, h)
		return
	}
	launched, unsettled := sp.routerLaunchAt, sp.hasActiveRouterTurnLocked()
	typing := !sp.webTypingUntilLocked(sp.now()).IsZero()
	sp.mu.Unlock()

	kind := a.Kind
	if kind == "antigravity" {
		kind = "agy"
	}
	var u ctxUsage
	if a.Session != "" || kind == "agy" || kind == "codex" {
		u = sp.routerContext(ctx, machine, kind, a.Session, a.Pane)
	}

	sp.mu.Lock()
	sp.routerUsage = u
	sp.mu.Unlock()

	idle := a.Status == "idle" || a.Status == "done"
	if h != nil {
		sp.mu.Lock()
		if a.Status == "working" || (h.target != nil && a.CompletionSeq > h.completion) {
			h.worked = true
		}
		worked := h.worked
		sp.mu.Unlock()
		wait := time.Since(h.at)
		autoExpired := h.target == nil && ((!worked && idle && wait > 90*time.Second) || wait > 5*time.Minute)
		if (worked && idle && wait > 5*time.Second) || autoExpired {
			sp.finishHandover(ctx, h)
		}
		return
	}
	// Only between conversations: nothing queued, the last batch answered,
	// not actively typing a follow-up, and not right after a (re)start.
	if paused || !idle || ((queued || typing) && target == nil) || unsettled || a.Session == "" {
		return
	}
	if target == nil && (at <= 0 || u.Pct() < at || time.Since(launched) < 5*time.Minute) {
		return
	}
	why := "context-full"
	if target != nil {
		why = "settings-changed"
		if target.restart {
			why = "restart-requested"
		}
	}
	prompt := handoverText(why, u.Pct(), sp.legacyMemory())
	// Reserve the handover before prompting, in case a restart is requested
	// while this tick is reading the session's context.
	sp.mu.Lock()
	if sp.routerSwitch != target || sp.st.Settings.Paused || sp.hasActiveRouterTurnLocked() || sp.routerRestarting || sp.routerBusySendingLocked() {
		sp.mu.Unlock()
		return
	}
	if target != nil && !sp.routerSwitchSourceLocked(*target) {
		sp.cancelAgentSwitchLocked("启动设置已变更，请重试。")
		sp.mu.Unlock()
		return
	}
	sp.handover = &handover{at: time.Now(), kind: kind, session: a.Session, machine: machine, target: target, completion: a.CompletionSeq}
	sp.changed()
	sp.mu.Unlock()
	if err := sp.writeRouterFiles(); err != nil {
		log.Printf("router files: %v", err)
	}
	if err := sp.s.herdr.Prompt(ctx, a.Pane, prompt); err != nil {
		log.Printf("handover prompt: %v", err)
		sp.mu.Lock()
		if target != nil {
			sp.cancelAgentSwitchLocked("无法把交接请求送到原会话，请查看终端后重试。")
		} else {
			sp.handover = nil
			sp.changed()
		}
		sp.mu.Unlock()
		return
	}
	sp.mu.Lock()
	msg := fmt.Sprintf("Duomu 的上下文用了 %d%%，正在把要记住的事写进记忆，马上换一个新会话", u.Pct())
	if target != nil && target.restart {
		msg = "Duomu 正在写入记忆，交接后重启"
	} else if target != nil {
		msg = "Duomu 正在写入记忆，交接后切换到 " + agentNames[kinds[target.Kind]]
		if target.Alias != "" {
			msg += " · " + target.Alias
		}
	}
	sp.addEntryLocked("event", mainThread, msg, "", "info")
	sp.mu.Unlock()
}

func (sp *Super) finishHandover(ctx context.Context, h *handover) {
	e := &Ended{
		Kind: h.kind, Machine: h.machine, Cwd: sp.routerCwd(h.machine), Name: routerName, Session: h.session, Ended: time.Now(),
		Title: "Duomu · 交接前的会话（" + h.at.Format("01-02 15:04") + "）",
	}
	if h.target != nil {
		if err := sp.moveRouter(ctx, *h.target); err != nil {
			if errors.Is(err, errRouterSourceReconnected) || errors.Is(err, errRouterSwitchRetry) {
				sp.mu.Lock()
				if sp.handover == h {
					sp.handover = nil
					sp.changed()
				}
				sp.mu.Unlock()
				return // the next tick can hand over or finish the move
			}
			sp.mu.Lock()
			sp.cancelAgentSwitchLocked(err.Error())
			sp.mu.Unlock()
			return
		}
		log.Printf("handover memory audit: %s", sp.memoryBudgetAudit())
	} else if err := sp.RestartRouter(ctx); err != nil {
		log.Printf("handover restart: %v", err)
		sp.mu.Lock()
		sp.handover = nil
		sp.addEntryLocked("event", mainThread, "无法在交接后重启 Duomu："+err.Error(), routerName, "error")
		sp.mu.Unlock()
		return
	}
	if e.Session != "" {
		sp.s.rememberRouter(e)
	}
	sp.mu.Lock()
	sp.handover = nil
	sp.routerUsage = ctxUsage{}
	text := "Duomu 换了一个新会话，记忆已交接"
	if h.target != nil {
		if h.target.sourceOffline {
			text = "原电脑离线或未响应，已跳过原电脑的记忆交接与同步，正在用已保存的记忆启动 Duomu。"
		} else if h.target.skipHandover {
			text = "Duomu 正在换新会话，已同步原有记忆"
		}
	}
	ref := ""
	if e.ID != "" {
		text += "，点此翻看之前的对话"
		ref = "h:" + e.ID
	}
	sp.addEntryLocked("event", mainThread, text, ref, "info")
	sp.mu.Unlock()
}

var (
	errRouterSourceReconnected = errors.New("Router source reconnected")
	errRouterSwitchRetry       = errors.New("Router switch retry after source close")
)

// moveRouter pulls the old session's memory before closing its pane. The
// regular launch path syncs that memory to the selected computer.
func (sp *Super) moveRouter(ctx context.Context, target routerSelection) error {
	machine := target.source.Machine
	if err := sp.s.validateRouterSelection(ctx, target); err != nil {
		return err
	}
	if machine != "" {
		// Hold the mirror lock until the old pane is closed and the new
		// location is recorded, so a trailing sync cannot race the move.
		sp.rsync.run.Lock()
		defer sp.rsync.run.Unlock()
		if !target.sourceOffline && !target.sourceClosed {
			if err := sp.syncRouterWith(ctx, machine); err != nil {
				return fmt.Errorf("无法同步原会话的记忆：%w", err)
			}
		}
	}
	if target.restorePrimary || !target.useSavedSettings {
		sp.mu.Lock()
		if !sp.routerSwitchSourceLocked(target) {
			sp.mu.Unlock()
			return errors.New("启动设置已变更，请重试")
		}
		if sp.routerFallback.PendingTail != nil {
			var err error
			if target.restorePrimary {
				next := sp.routerFallback.clone()
				next.clearSameAlias()
				err = sp.planRouterColdSwitchLocked(next, next.Primary, false, time.Time{}, target.pane, target.session)
			} else {
				err = sp.planRouterPrimarySettingsLocked(sp.routerSelectionSettingsLocked(target), target.pane, target.session)
			}
			if err == nil {
				sp.routerSwitch = nil
			}
			sp.mu.Unlock()
			return err
		}
		sp.mu.Unlock()
	}
	closedPane := target.pane
	if target.pane != "" {
		sp.mu.Lock()
		unchanged := sp.routerSwitchSourceLocked(target)
		sp.mu.Unlock()
		if !unchanged {
			return errors.New("启动设置已变更，请重试")
		}
		if err := sp.closeRunningRouterPane(ctx, target.pane); err != nil {
			return fmt.Errorf("无法关闭原会话：%w", err)
		}
		target.pane, target.session, target.sourceClosed = "", "", true
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if target.sourceClosed && sp.routerSwitch != nil {
		sp.routerSwitch.pane, sp.routerSwitch.session, sp.routerSwitch.skipHandover, sp.routerSwitch.sourceClosed = "", "", true, true
	}
	if !sp.routerSwitchSourceLocked(target) {
		return errors.New("启动设置已变更，请重试")
	}
	if target.sourceOffline && !sp.routerSourceOfflineLocked(machine) {
		return errRouterSourceReconnected
	}
	if err := sp.clearRouterRejectedLocked(); err != nil {
		if target.sourceClosed {
			log.Printf("moveRouter retry backoff cleanup: %v", err)
			return errRouterSwitchRetry
		}
		return err
	}
	settings, problem := sp.st.Settings, sp.routerProblem
	if err := sp.selectAgentLocked(target); err != nil {
		return err
	}
	if target.sourceOffline {
		if err := sp.retireRouterLocked(machine); err != nil {
			sp.st.Settings, sp.routerProblem = settings, problem
			return err
		}
	} else if target.sourceClosed {
		sp.revokeAllRouterCallerTokensLocked()
	}
	sp.resetRouterPaneLocked(closedPane)
	sp.routerSwitch = nil
	sp.routerLaunchAt = time.Time{}
	sp.ensureRouterLocked(true, target.sourceOffline)
	return nil
}
