package duomu

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var errColdRouterUnreachable = errors.New("目标电脑未响应，请检查设备连接")

// launchColdSwitchRouter works only after the current generation's workspace
// has been ruled out by three independently answered lists.
func (sp *Super) launchColdSwitchRouter(ctx context.Context, hubID string, intent *routerSwitchIntent) error {
	target := intent.Target
	var alias *LauncherAlias
	if target.Alias != "" {
		var err error
		alias, err = sp.s.aliasOn(ctx, target.Machine, target.Alias, kinds[target.Kind])
		if err != nil {
			if !errors.Is(err, errAliasMissing) {
				return err
			}
			sp.mu.Lock()
			defer sp.mu.Unlock()
			if current := sp.routerFallback.Intent; current == nil || current.Gen != intent.Gen {
				return err
			}
			if saveErr := sp.routerFallbackAliasMissingLocked(ctx, target); saveErr != nil {
				return errors.Join(err, saveErr)
			}
			return err
		}
	}
	readBefore, err := sp.prepareColdRouterFiles(ctx, target.Machine)
	if err != nil {
		sp.routerKept(readBefore)
		return err
	}
	published := false
	defer func() {
		if !published {
			sp.routerKept(readBefore)
		}
	}()

	model := aliasModel(alias, target.Model)
	if err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		ask := sp.st.Settings.AskPermissions
		rt.Intent.LaunchStartedAt = sp.now()
		rt.Intent.LaunchAskPermissions, rt.Intent.LaunchModel = &ask, model
	}); err != nil {
		return err
	}
	cwd := sp.routerCwd(target.Machine)
	if cwd == "" {
		return fmt.Errorf("无法确认主会话的启动目录")
	}
	args := routerTargetArgs(target, *intent.LaunchAskPermissions)
	launchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	routerEnv, routerTokenID, err := sp.routerProcessEnvForMachine(target.Machine)
	if err != nil {
		return err
	}
	var persistErr error
	anchorPersisted := false
	launchCtx = withWorkspaceCreatedCallback(launchCtx, func(paneID, wsID string) {
		persistErr = sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
			rt.Intent.NewPane, rt.Intent.NewWorkspace, rt.Intent.NewCwd, rt.Intent.NewCallerID = paneID, wsID, cwd, routerTokenID
			rt.Intent.LaunchStartedAt = sp.now()
			sp.advanceRouterLaunchGenLocked()
		})
		anchorPersisted = persistErr == nil
		if !anchorPersisted {
			cancel()
		}
	})
	defer func() {
		if !published && !anchorPersisted && routerTokenID != "" {
			sp.mu.Lock()
			sp.revokeRouterCallerTokenByIDLocked(routerTokenID)
			sp.mu.Unlock()
		}
	}()
	pane, ws, err := sp.s.startAgentWithEnv(launchCtx, target.Machine, kinds[target.Kind], routerName, cwd,
		routerGenLabel(hubID, intent.Gen), alias, args, routerEnv)
	if persistErr != nil {
		return persistErr
	}
	name := routerName
	if nameTaken(err) && pane != "" {
		name, err = sp.assignSpareRouterName(launchCtx, target.Machine, pane, kinds[target.Kind], alias, args, nil)
	}
	var he *HerdrError
	if err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready") {
		return err
	}
	if err := sp.publishColdRouter(ctx, hubID, intent, ws, pane, name, model); err != nil {
		return err
	}
	published = true
	return nil
}

func (sp *Super) syncColdRouterMachine(ctx context.Context, machine string) error {
	sp.rsync.run.Lock()
	defer sp.rsync.run.Unlock()
	return sp.syncRouterWith(ctx, machine)
}

func (sp *Super) prepareColdRouterFiles(ctx context.Context, machine string) (routerRead, error) {
	if machine != "" {
		sp.rsync.run.Lock()
		defer sp.rsync.run.Unlock()
		if err := sp.syncRouterWith(ctx, machine); err != nil {
			return routerRead{}, fmt.Errorf("同步主会话目录：%w", err)
		}
	}
	if err := sp.writeRouterFilesFor(&machine); err != nil {
		return routerRead{}, err
	}
	prev := sp.routerReadsFresh()
	if machine != "" {
		if err := sp.syncRouterWith(ctx, machine); err != nil {
			return prev, fmt.Errorf("同步主会话启动文件：%w", err)
		}
	}
	return prev, nil
}

func (sp *Super) publishColdRouter(ctx context.Context, hubID string, intent *routerSwitchIntent, ws, pane, name, model string) error {
	if pane == "" || ws == "" || !validRouterName(name) {
		return fmt.Errorf("无法确认新主会话的名称和窗格")
	}
	target := intent.Target
	var attachment uint64
	if intent.Recovery && target.Machine != "" {
		attachment = sp.herdrMachineEpoch(target.Machine)
	}
	livePane, err := sp.s.herdr.Pane(ctx, pane)
	if err != nil {
		return err
	}
	wss, answered, err := sp.s.herdr.WorkspacesListed(ctx, target.Machine)
	if err != nil {
		return err
	}
	var owned bool
	for _, item := range wss {
		if item.ID == ws && item.Label == routerGenLabel(hubID, intent.Gen) {
			owned = true
			break
		}
	}
	if !answered[target.Machine] {
		return errColdRouterUnreachable
	}
	if !owned || livePane.ID != pane || livePane.WorkspaceID != ws ||
		deref(livePane.Agent) != kinds[target.Kind] ||
		!sp.routerWorkspaceCwdMatches(target.Machine, deref(livePane.Cwd), sp.routerCwd(target.Machine)) {
		return fmt.Errorf("新主会话的窗格已变更")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if intent.Recovery && target.Machine != "" && (attachment == 0 || sp.herdrMachineEpoch(target.Machine) != attachment) {
		return errColdRouterUnreachable
	}
	next := sp.routerFallback
	if next.HubInstanceID != hubID || next.Intent == nil || next.Intent.Gen != intent.Gen || next.Intent.State != coldSwitchLaunching {
		return fmt.Errorf("主会话切换状态已变更")
	}
	published := *next.Intent
	now := sp.now()
	published.State, published.NewPane, published.NewWorkspace, published.UpdatedAt = coldSwitchAwaitingReceipt, pane, ws, now
	next.Intent = &published
	next.Active, next.Current, next.CurrentSlotID = intent.TargetActive, target, intent.TargetSlotID
	next.SameAliasSessionHealthy = false
	var notice *Entry
	if !published.Published {
		published.Published = true
		switch {
		case intent.SameAlias:
			next.Phase = fallbackRotated
			next.LastSameAliasAt = now
			if intent.TargetActive {
				// The rotation keeps the same backup and primary cooldown.
				next.Phase = fallbackActive
				due := next.Cooldowns[next.Primary.key()].CooldownEnd
				if !due.IsZero() && !due.After(now) && !due.After(next.PrimaryReadyNotifiedAt) {
					next.Phase = fallbackReady
				}
			}
		case intent.TargetActive:
			next.Phase = fallbackActive
			next.ActivatedAt = now
		default:
			next.Phase = ""
			next.ActivatedAt = time.Time{}
			next.HopsThisOutage = 0
			next.PrimaryReadyNotifiedAt, next.ReadyDismissedAt = time.Time{}, time.Time{}
			next.clearSameAlias()
		}
		notice = sp.coldRouterPublishedNoticeLocked(published, next, now)
	}
	announce, inQuiet := notice != nil && !intent.SameAlias, !intent.TargetActive
	if announce && intent.TargetActive && next.ResumeNotice != "" {
		announce, inQuiet = next.ResumeNotice == resumeNoticeDue, true
		next.ResumeNotice = resumeNoticeSent
	}
	recordedName := name
	if name == routerName {
		recordedName = ""
	}
	ask := sp.st.Settings.AskPermissions
	if intent.LaunchAskPermissions != nil {
		ask = *intent.LaunchAskPermissions
	}
	launch := routerLaunch{
		Machine: target.Machine, Alias: target.Alias, Name: recordedName, StrictAlias: target.Alias != "",
		Options: &routerLaunchOptions{Args: target.Args, AskPermissions: ask},
	}
	run := [2]string{target.Model, target.Effort}
	progress := routerProgress{turn: sp.routerTurn, fresh: true, clearPrivate: true, fallback: &next, launch: &launch, run: &run}
	if published.NewCallerID != "" {
		tokens, err := sp.routerCallerLaunchRecordsLocked(published.NewCallerID, pane, ws)
		if err != nil {
			return err
		}
		launch.CallerID = published.NewCallerID
		progress.callerTokens = &tokens
	}
	if err := sp.queueRouterHandoffProgressLocked(pane, progress, notice); err != nil {
		return err
	}
	sp.s.herdr.Remember(pane, name)
	sp.s.herdr.RememberRun(pane, model, target.Effort)
	sp.resetRouterPaneLocked(intent.OldPane)
	sp.routerLaunchOKLocked()
	if announce {
		sp.notifyRouterTransitionLocked(notice, inQuiet)
	}
	return nil
}

// routerRestoredNoticeLocked is nil unless Duomu goes back by itself, after a
// check that found the primary well.
func (sp *Super) routerRestoredNoticeLocked(primary routerTargetRef, cooldown routerCooldownEntry, now time.Time) *Entry {
	if !sp.st.Settings.RouterFailover.AutoRestore || cooldown.LastProbeResult != probeHealthy {
		return nil
	}
	return &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: now, Tone: "info",
		Text: "主通道已恢复并切回：" + routerFallbackLabel(primary)}
}

func (sp *Super) coldRouterPublishedNoticeLocked(intent routerSwitchIntent, runtime routerFallbackRuntime, now time.Time) *Entry {
	if !intent.TargetActive && !intent.SameAlias {
		return sp.routerRestoredNoticeLocked(runtime.Primary, runtime.Cooldowns[runtime.Primary.key()], now)
	}
	var text, ref string
	if intent.SameAlias {
		text = "已在同通道换新会话接续"
		if intent.OldHistoryID != "" {
			ref = "h:" + intent.OldHistoryID
		}
	} else {
		text = "已切至备用通道（" + routerFallbackLabel(intent.Target) + "）"
		for i, slot := range sp.st.Settings.RouterFailover.Chain {
			if slot.ID == intent.TargetSlotID {
				text = fmt.Sprintf("已切至备用 #%d（%s）", i+1, routerFallbackLabel(intent.Target))
				break
			}
		}
		if c := runtime.Cooldowns[runtime.Primary.key()]; c.CooldownEnd.After(now) {
			text = fmt.Sprintf("主通道 %s 冷却至 %s，%s", routerFallbackLabel(runtime.Primary), formatQuotaNoticeTime(c.CooldownEnd), text)
		}
	}
	return &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: now, Tone: "info", Text: text, Ref: ref}
}
