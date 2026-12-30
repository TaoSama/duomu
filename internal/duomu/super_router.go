package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

func (sp *Super) routerDir() string { return filepath.Join(sp.dir, "router") }

func (sp *Super) ensureRouter(ctx context.Context) {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureRouterLocked(false, false)
}

func (sp *Super) ensureRouterLocked(explicit, sourceOffline bool) {
	if !explicit && sp.routerStartupCancelled {
		return
	}
	if sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.Intent != nil ||
		sp.routerSwitch != nil || sp.routerRestarting || sp.routerLaunching || time.Since(sp.routerLaunchAt) < 45*time.Second ||
		sp.closingRetiredRouters[sp.routerMachineLocked()] != nil {
		return
	}
	if err := sp.ensureRouterHubIDLocked(); err != nil {
		log.Printf("Router instance id: %v", err)
		return
	}
	if explicit {
		sp.clearRouterStartupCancelledLocked()
	}
	sp.advanceRouterLaunchGenLocked()
	sp.routerLaunching, sp.routerLaunchAt = true, time.Now()
	target := sp.effectiveRouterSettingsLocked()
	kind, model, effort := target.Kind, target.Model, target.Effort
	machine, aliasName := target.Machine, target.Alias
	askPermissions := sp.st.Settings.AskPermissions
	args := routerTargetArgs(target, askPermissions)
	strictFallback := sp.routerFallback.Active || sp.routerFallback.Phase == "same_alias_active"
	label := routerGenLabel(sp.routerFallback.HubInstanceID, sp.routerFallback.SwitchGen)
	auditHandover := sp.handover != nil && sp.handover.target == nil
	prevRun, prevLaunch := sp.routerRunLocked(), sp.routerLaunchLocked()
	sp.setRouterRun([2]string{model, effort})
	strictAlias := aliasName != "" && (explicit || strictFallback || (prevLaunch.StrictAlias && prevLaunch.Machine == machine && prevLaunch.Alias == aliasName))
	options := &routerLaunchOptions{Args: target.Args, AskPermissions: askPermissions}
	sp.saveRouterLaunchLocked(routerLaunch{Machine: machine, Alias: aliasName, Name: prevLaunch.Name, CallerID: prevLaunch.CallerID, StrictAlias: strictAlias, Options: options})
	// keep: no new Router started; the record goes back to the running one's.
	keep := func(name string) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		sp.routerLaunchOKLocked()
		if prevRun != nil {
			sp.setRouterRun(*prevRun)
		}
		prevLaunch.Name = name
		sp.saveRouterLaunchLocked(prevLaunch)
	}

	go func() {
		defer func() { sp.mu.Lock(); sp.routerLaunching = false; sp.mu.Unlock() }()
		lctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if sourceOffline {
			lctx = context.WithValue(lctx, skipListMachine{}, prevLaunch.Machine)
		}
		// Another computer's paths go into ROUTER.md: learn them before writing it.
		err := sp.syncRouter(lctx)
		if auditHandover {
			if err != nil {
				log.Printf("handover memory audit uses the hub copy: %v", err)
			}
			log.Printf("handover memory audit: %s", sp.memoryBudgetAudit())
		}
		var readBefore routerRead // what routerReadsFresh replaced, if it ran
		fresh := false
		writeFailed := false
		if err == nil {
			if err = sp.writeRouterFiles(); err != nil {
				log.Printf("router files: %v", err)
				writeFailed = true
			} else {
				readBefore, fresh = sp.routerReadsFresh(), true
				err = sp.syncRouter(lctx)
			}
		}
		// The tick that sent us here may have listed agents while the Router's
		// computer was still reconnecting (a hub restart, a node update): a
		// sync went through, so it answers now. Is the Router there after all?
		if err == nil {
			if live, ok := sp.liveAgents(lctx); ok {
				if a, alive := live[routerName]; alive {
					log.Printf("router: %s is running after all; keeping it", a.Pane)
					keep(prevLaunch.Name)
					sp.routerKept(readBefore) // fresh: err is nil only after it ran
					return
				}
			}
		}
		var name string // the herdr name the new Router got, if it started
		var routerTokenID, pane, ws string
		kept := false
		if err == nil {
			sp.closeStaleRouterWorkspaces(lctx)
			var alias *LauncherAlias
			if strictAlias {
				alias, err = sp.s.aliasOn(lctx, machine, aliasName, kinds[kind])
				if err != nil && strictFallback {
					log.Printf("Router fallback alias: %v", err)
					sp.routerKept(readBefore)
					sp.mu.Lock()
					switchErr := sp.routerFallbackAliasMissingLocked(lctx, target)
					sp.mu.Unlock()
					if switchErr != nil {
						log.Printf("Router fallback after alias failure: %v", switchErr)
					}
					return
				}
			} else {
				alias = sp.launchAlias(lctx, machine, aliasName, kinds[kind], routerName)
				sp.noteAliasFallback(machine, aliasName, alias)
			}
			if err == nil {
				resolved, actualRun, resolveErr := sp.s.resolveLaunchEffort(lctx, machine, kinds[kind], alias, args, false)
				if resolveErr != nil {
					err = resolveErr
				} else {
					var routerEnv map[string]string
					routerEnv, routerTokenID, err = sp.routerProcessEnvForMachine(machine)
					if err == nil {
						pane, ws, err = sp.s.startPreparedAgent(lctx, machine, kinds[kind], routerName, sp.routerCwd(machine), label, alias, resolved, routerEnv)
					}
				}
				switch {
				case nameTaken(err) && pane != "":
					name, kept, err = sp.settleNameTaken(lctx, machine, pane, ws, kinds[kind], alias, resolved)
				case pane != "":
					name = routerName
				}
				var he *HerdrError
				if !kept && pane != "" && (err == nil || errors.As(err, &he) && he.Code == "agent_not_ready") {
					sp.s.herdr.RememberRun(pane, actualRun[0], actualRun[1])
				}
			}
		} else if !writeFailed {
			err = fmt.Errorf("没能把 Duomu 的目录同步到 %s：%w", machine, err)
		}
		if kept {
			if routerTokenID != "" {
				sp.mu.Lock()
				sp.revokeRouterCallerTokenByIDLocked(routerTokenID)
				sp.mu.Unlock()
			}
			keep("") // the Router that had the name all along carries on
			sp.routerKept(readBefore)
			return
		}
		var he *HerdrError
		failed := err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready")
		if failed && fresh {
			sp.routerKept(readBefore) // no new session read it
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if name != "" {
			sp.setRouterNameLocked(name)
		}
		if failed {
			if routerTokenID != "" {
				sp.revokeRouterCallerTokenByIDLocked(routerTokenID)
			}
			if explicit {
				sp.routerFailTold = true
				sp.routerProblem = routerLaunchProblem
				e := sp.addEntryLocked("event", mainThread, "Duomu 启动失败："+err.Error(), routerName, "error")
				sp.setRouterLaunchAlert(machine, "Duomu 启动失败："+err.Error(), e.ID, sp.now())
			} else if msg := sp.routerLaunchFailedLocked(machine, err); msg != "" {
				e := sp.addEntryLocked("event", mainThread, msg, routerName, "error")
				sp.setRouterLaunchAlert(machine, msg, e.ID, sp.now())
			}
			return
		}
		launch := sp.routerLaunchLocked()
		launch.StrictAlias = false
		if err := sp.commitRouterCallerLaunchLocked(&launch, routerTokenID, pane, ws); err != nil {
			log.Printf("publish Router credentials: %v", err)
			sp.revokeRouterCallerTokenByIDLocked(routerTokenID)
			return
		}
		sp.routerLaunchOKLocked()
		sp.resetRouterPaneLocked("")
		turn := sp.routerTurn
		if turn.emptyTerminalRegion() {
			turn = nil
		}
		sp.saveRouterProgressLocked(turn, true)
		sp.addEntryLocked("event", mainThread, "Duomu 已唤醒（"+kind+"）", routerName, "info")
	}()
}

func (sp *Super) advanceRouterLaunchGenLocked() {
	sp.routerLaunchGen++
	sp.clearRouterConfirmedLoginLocked("")
}

func (sp *Super) clearRouterConfirmedLoginLocked(pane string) {
	if pane != "" && sp.routerConfirmedLoginPane != pane {
		if sp.lastRouterLive != nil && sp.lastRouterLive.agent.Pane == pane {
			sp.routerLoginRevokeSeq++
		}
		return
	}
	sp.routerLoginRevokeSeq++
	sp.routerConfirmedLoginPane = ""
	sp.routerConfirmedLoginWorkspace = ""
	sp.routerConfirmedLoginSession = ""
	sp.routerConfirmedLoginGen = 0
}

func (sp *Super) noteRouterLoginPaneLocked(pane, wsID, session string) {
	if pane == "" {
		return
	}
	sp.routerConfirmedLoginPane = pane
	sp.routerConfirmedLoginWorkspace = wsID
	sp.routerConfirmedLoginSession = strings.TrimSpace(session)
	sp.routerConfirmedLoginGen = sp.routerLaunchGen
}

func (sp *Super) clearRouterStartupCancelledLocked() {
	sp.routerStartupCancelled = false
	sp.routerCancelledPane = ""
	sp.advanceRouterLaunchGenLocked()
}

func (sp *Super) RestartRouter(ctx context.Context) error {
	sp.mu.Lock()
	recovering := sp.routerStartupCancelled || sp.routerRecoveryRetryableLocked()
	if (!recovering && sp.routerFallbackBlocksLaunchLocked()) ||
		sp.routerSwitch != nil || sp.routerRestarting || sp.routerLaunching || sp.routerBusySendingLocked() || sp.dream != nil ||
		sp.closingRetiredRouters[sp.routerMachineLocked()] != nil {
		sp.mu.Unlock()
		return errors.New("Duomu 正在交接或重启，请稍后再试")
	}
	needsFallbackReset := recovering && (sp.routerFallback.PendingTail != nil || sp.routerFallback.CascadeProbe || sp.routerFallback.Intent != nil || sp.routerFallback.Phase == fallbackExhausted)
	targetMachine := sp.routerMachineLocked()
	if needsFallbackReset {
		targetMachine = sp.st.Settings.RouterMachine
	}
	hasHerdr := sp.s != nil && sp.s.herdr != nil
	sp.routerRestarting = true
	sp.mu.Unlock()
	pane := ""
	var closeErr error
	if hasHerdr {
		res := sp.liveAgentsDetailed(ctx)
		if recovering && (!res.ok || !res.answered[targetMachine]) {
			sp.mu.Lock()
			sp.routerRestarting = false
			sp.mu.Unlock()
			return &cancelStartupError{status: 503, code: "machine_unreachable", msg: "目标电脑未响应，请检查设备连接"}
		}
		if res.ok {
			if a, ok := res.byName[routerName]; ok {
				pane = a.Pane
				closeErr = sp.closeRunningRouterPane(ctx, pane)
			}
		}
	}
	sp.mu.Lock()
	sp.routerRestarting = false
	if closeErr == nil {
		if needsFallbackReset {
			if sp.routerFallback.PendingTail != nil {
				if err := sp.planRouterPrimaryRecoveryLocked(sp.st.Settings, "", ""); err != nil {
					sp.mu.Unlock()
					return err
				}
			} else {
				next := sp.routerFallback.cleared()
				if err := sp.commitRouterFallbackLocked(next); err != nil {
					sp.mu.Unlock()
					return err
				}
			}
		}
		sp.clearRouterStartupCancelledLocked()
		sp.revokeAllRouterCallerTokensLocked()
		sp.routerProblem = ""
		sp.resetRouterPaneLocked(pane)
		sp.routerLaunchAt = time.Time{}
		sp.changed()
		if sp.s != nil && sp.s.herdr != nil {
			if sp.routerFallback.Intent != nil {
				sp.wakeRouterLoop()
			} else {
				sp.ensureRouterLocked(recovering, false)
			}
		}
	}
	sp.mu.Unlock()
	return closeErr
}

type cancelStartupError struct {
	status int
	code   string
	msg    string
}

func (e *cancelStartupError) Error() string { return e.msg }

func routerKindDisplay(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "claude", "claude-code":
		return "Claude"
	case "codex":
		return "Codex"
	case "gemini":
		return "Gemini"
	case "agy", "antigravity":
		return "Antigravity"
	default:
		if k := strings.TrimSpace(kind); k != "" {
			return k
		}
		return "Duomu"
	}
}

type cancelRouterLaunch struct {
	gen                  uint64
	machine, name, hubID string
}

func (sp *Super) cancelRouterLaunchLocked() cancelRouterLaunch {
	return cancelRouterLaunch{
		gen: sp.routerLaunchGen, machine: sp.routerOnLocked(),
		name: sp.routerAgentLocked(), hubID: sp.routerFallback.HubInstanceID,
	}
}

func (sp *Super) cancelRouterIdentityCurrentLocked(launch cancelRouterLaunch, observed liveAgent) bool {
	if sp.cancelRouterLaunchLocked() != launch {
		return false
	}
	current, ok := sp.cachedRouterLiveLocked(time.Now())
	return !ok || (sameRouterLoginAgent(current, observed) && current.Status != "working")
}

func cancelRouterSessionChanged() *cancelStartupError {
	return &cancelStartupError{status: 409, code: "session_changed", msg: "会话已变化，请刷新后再试"}
}

func cancelRouterLoginSubmitted() *cancelStartupError {
	return &cancelStartupError{status: 409, code: "login_choice_submitted", msg: "登录选项已提交，请等待终端刷新"}
}

// CancelRouterStartup closes a Router pane currently stuck on a login prompt
// and pauses background auto-relaunch until the user explicitly resumes.
func (sp *Super) CancelRouterStartup(ctx context.Context, expectPane string) (retErr error) {
	expectPane = strings.TrimSpace(expectPane)
	if expectPane == "" {
		return &cancelStartupError{status: 400, code: "missing_pane_id", msg: "缺少会话窗格标识，请刷新后再试"}
	}
	sp.mu.Lock()
	if sp.s == nil || sp.s.herdr == nil {
		sp.mu.Unlock()
		return &cancelStartupError{status: 503, code: "terminal_unavailable", msg: "暂时无法连接终端服务，请稍后再试"}
	}
	if sp.routerRestarting || sp.routerLaunching || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil || sp.routerBusySendingLocked() {
		sp.clearRouterConfirmedLoginLocked(expectPane)
		sp.mu.Unlock()
		return &cancelStartupError{status: 409, code: "router_busy", msg: "Duomu 正在启动、交接或处理消息，请稍后再试"}
	}
	// Hold exclusive Router operation lock before inspecting live state and
	// closing the workspace. Startup settings also check this reservation.
	sp.routerRestarting = true
	launch := sp.cancelRouterLaunchLocked()
	revokeSeq := sp.routerLoginRevokeSeq
	sp.mu.Unlock()

	defer func() {
		sp.mu.Lock()
		if e, ok := retErr.(*cancelStartupError); ok && e.status == 409 {
			sp.clearRouterConfirmedLoginLocked(expectPane)
		}
		sp.routerRestarting = false
		sp.mu.Unlock()
	}()

	redraw, release, err := sp.s.dialogs.claim(expectPane, "")
	if err != nil {
		return &cancelStartupError{status: 409, code: "dialog_submitting", msg: "正在提交终端选项，请稍后再试"}
	}
	defer release("")

	expectMachine := machineOf(expectPane)
	res := sp.liveAgentsDetailed(ctx)
	if !res.ok || !res.answered[launch.machine] {
		return &cancelStartupError{status: 503, code: "machine_unreachable", msg: "无法确认目标电脑上的会话状态，请检查设备连接"}
	}
	a, alive := res.byName[routerName]
	if !alive {
		if expectMachine != launch.machine && !res.answered[expectMachine] {
			return &cancelStartupError{status: 503, code: "machine_unreachable", msg: "无法确认目标电脑上的会话状态，请检查设备连接"}
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if sp.routerLaunching || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil || sp.routerBusySendingLocked() {
			return &cancelStartupError{status: 409, code: "router_busy", msg: "Duomu 正在启动、交接或处理消息，请稍后再试"}
		}
		if sp.routerStartupCancelled {
			if sp.routerCancelledPane == expectPane {
				return nil
			}
			return cancelRouterSessionChanged()
		}
		if sp.cancelRouterLaunchLocked() != launch || sp.routerConfirmedLoginPane != expectPane ||
			sp.routerConfirmedLoginGen != launch.gen || len(redraw) != 0 {
			return cancelRouterSessionChanged()
		}
		sp.routerStartupCancelled = true
		sp.routerCancelledPane = expectPane
		sp.clearRouterConfirmedLoginLocked(expectPane)
		sp.revokeAllRouterCallerTokensLocked()
		sp.routerSwitch = nil
		sp.routerProblem = ""
		sp.addEntryLocked("event", mainThread, fmt.Sprintf("已取消 %s 启动", routerKindDisplay(sp.effectiveRouterSettingsLocked().Kind)), routerName, "")
		sp.changed()
		return nil
	}
	if a.Pane != expectPane {
		return cancelRouterSessionChanged()
	}
	if a.Status == "working" {
		return &cancelStartupError{status: 409, code: "not_login_prompt", msg: "Duomu 当前不在登录认证页，请使用重启或切换 Agent"}
	}
	routerKind := a.Kind
	rr, err := sp.s.herdr.ReadFresh(ctx, a.Pane, "detection", "text", 0)
	if err != nil {
		return &cancelStartupError{status: 503, code: "screen_unreadable", msg: "无法读取终端屏幕，请稍后再试"}
	}
	ap, visible := visibleApprovalForKind(rr.Text, routerKind)
	if !visible || !isLoginApprovalForKind(ap, routerKind) {
		return &cancelStartupError{status: 409, code: "not_login_prompt", msg: "Duomu 当前不在登录认证页，请使用重启或切换 Agent"}
	}
	if _, submitted := redraw[askSig(ap)]; submitted {
		return cancelRouterLoginSubmitted()
	}
	sp.mu.Lock()
	if !sp.cancelRouterIdentityCurrentLocked(launch, a) {
		sp.mu.Unlock()
		return cancelRouterSessionChanged()
	}
	if sp.routerLoginRevokeSeq == revokeSeq {
		sp.noteRouterLoginPaneLocked(a.Pane, a.WorkspaceID, a.Session)
	}
	sp.mu.Unlock()

	if err := sp.closeStuckLoginRouterPane(ctx, a, launch, redraw); err != nil {
		return err
	}

	sp.mu.Lock()
	if !sp.cancelRouterIdentityCurrentLocked(launch, a) {
		sp.mu.Unlock()
		return cancelRouterSessionChanged()
	}
	sp.routerStartupCancelled = true
	sp.routerCancelledPane = a.Pane
	sp.revokeAllRouterCallerTokensLocked()
	sp.routerSwitch = nil
	sp.routerLaunchAt = time.Time{}
	sp.routerProblem = ""
	sp.resetRouterPaneLocked(a.Pane)
	sp.addEntryLocked("event", mainThread, fmt.Sprintf("已取消 %s 启动", routerKindDisplay(routerKind)), routerName, "")
	sp.changed()
	sp.mu.Unlock()

	sp.s.herdr.listsChanged()
	return nil
}

// followLocked is the soonest one-off timer Duomu set itself ("in 30m",
// "at …"): a follow-up. Routines like a weekday check are not one.
func (sp *Super) followLocked() *followView {
	var f *followView
	for _, t := range sp.st.Timers {
		if t.Enabled && !t.Paused && t.Owner != "you" && (strings.HasPrefix(t.Spec, "in ") || strings.HasPrefix(t.Spec, "at ")) && t.NextRun.After(time.Now()) {
			if f == nil || t.NextRun.Before(f.Next) {
				f = &followView{Next: t.NextRun, NextText: clip(firstLine(t.Text), 80)}
			}
		}
	}
	return f
}

func (sp *Super) writeRouterFiles() error {
	return sp.writeRouterFilesFor(nil)
}

func (sp *Super) writeRouterFilesFor(targetMachine *string) error {
	sp.rsync.write.Lock()
	defer sp.rsync.write.Unlock()
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	dir := sp.routerDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sp.mu.Lock()
	words := sp.st.Settings.ReplyChars
	defaults := sp.st.Settings.WorkerAgentSettings
	mode := "bypass"
	if sp.st.Settings.AskPermissions {
		mode = "ask-before-tool"
	}
	machine := sp.routerOnLocked()
	if targetMachine != nil {
		machine = *targetMachine
	}
	sp.mu.Unlock()
	tdir, tbin := sp.routerTarget(machine)
	if tdir == "" { // that computer's folder is not known yet: the first sync writes these
		return sp.ensureMemory()
	}
	layout := "   " + strings.ReplaceAll(memoryLayout, "\n", "\n   ")
	wbState, kbState := "not enabled", "not enabled"
	wbDoc, kbDoc := "Workbench is not enabled.", "Knowledge base is not enabled."
	if sp.s.workbenchOn() {
		wbDoc = routerWBDoc
		wbState = "enabled (`" + tbin + " help workbench`)"
	}
	if sp.kbRouterEnabled() {
		kbDoc = routerKBSection(true, tbin)
		kbState = "enabled (`" + tbin + " help kb`)"
	}
	features := "Knowledge base: " + kbState + "; workbench: " + wbState + "."
	manual, helpDocs, err := splitRouterHelp(routerDoc)
	if err != nil {
		return err
	}
	repl := strings.NewReplacer("{{LAYOUT}}", layout, "{{BIN}}", tbin, "{{WORDS}}", fmt.Sprint(words), "{{WDEFAULTS}}", workerDefaultsText(defaults), "{{BUDGET}}", fmt.Sprint(upFrontBudget>>10), "{{PERMS}}", mode, "{{KB}}", kbDoc, "{{FEATURES}}", features)
	render := func(text string) string {
		return repl.Replace(strings.ReplaceAll(text, "{{WB}}", wbDoc))
	}
	doc := render(manual)
	if err := writeGeminiRouterFiles(dir, doc); err != nil {
		return err
	}
	for _, name := range []string{"ROUTER.md", "CLAUDE.md", "AGENTS.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(doc), 0o600); err != nil {
			return err
		}
	}
	if err := writeRouterHelpFiles(dir, helpDocs, render); err != nil {
		return err
	}
	sp.rsync.writeGen++
	rs := &sp.rsync
	rs.rereadMu.Lock()
	rs.rereadGen++
	if machine == "" {
		rs.reread, rs.rereadFor, rs.asked = nil, "", []byte(doc)
		sp.routerDocChanged(dir, []byte(doc))
	} else { // Duomu reads its computer's copy: ask once a sync has sent this one
		rs.reread, rs.rereadFor = []byte(doc), machine
	}
	rs.rereadMu.Unlock()
	// Claude Code asks before every shell command; the router's whole job is
	// running the collie CLI and keeping memory/, so allow exactly that.
	perms, _ := json.MarshalIndent(map[string]any{"permissions": map[string]any{
		"allow": collieAllow(tbin, append(memoryRules(tdir),
			// Read-only peeks at a worker's terminal.
			"Bash(herdr agent read:*)", "Bash(herdr agent list:*)", "Bash(herdr agent get:*)", "Bash(herdr pane read:*)")...),
	}}, "", "  ")
	os.MkdirAll(filepath.Join(dir, ".claude"), 0o700)
	if err := os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), perms, 0o600); err != nil {
		return err
	}
	if err := sp.ensureMemory(); err != nil {
		return err
	}
	sp.syncRouterNow()
	return nil
}

const (
	geminiRuleMaxBytes    = 23500
	geminiRuleFrontmatter = "---\ntrigger: always_on\n---\n"
	geminiRuleMarker      = "<!-- duomu-generated: router-part -->\n"
	geminiRuleHeader      = geminiRuleFrontmatter + geminiRuleMarker
)

// isGeminiRouterPart matches only canonical generated split filenames router-part<N>.md (N >= 2).
func isGeminiRouterPart(name string) bool {
	if !strings.HasPrefix(name, "router-part") || !strings.HasSuffix(name, ".md") {
		return false
	}
	num := strings.TrimSuffix(strings.TrimPrefix(name, "router-part"), ".md")
	if num == "" || num[0] == '0' {
		return false
	}
	n, err := strconv.Atoi(num)
	return err == nil && n >= 2
}

func isRemoteGeminiRulePath(rel string) bool {
	if rel == "GEMINI.md" {
		return true
	}
	if rest, ok := strings.CutPrefix(rel, ".agents/rules/"); ok && !strings.Contains(rest, "/") {
		return isGeminiRouterPart(rest)
	}
	return false
}

// inspectGeminiRouterTarget reports whether path already exists, whether it is
// safe for Duomu to overwrite/remove, and its previous bytes when existing.
func inspectGeminiRouterTarget(path string, requireMarker bool) (exists, allowed bool, prev []byte, err error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, true, nil, nil
		}
		return false, false, nil, err
	}
	if !fi.Mode().IsRegular() {
		return true, false, nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return true, false, nil, err
	}
	if requireMarker && !bytes.HasPrefix(data, []byte(geminiRuleHeader)) {
		return true, false, data, nil
	}
	return true, true, data, nil
}

type stagedFileOp struct {
	target    string
	staged    string
	hadPrev   bool
	prevBytes []byte
	prevMod   time.Time
}

type stagedDeleteOp struct {
	target string
	backup string
}

var stagedDeleteSeq atomic.Uint64

func newStagedDeleteOp(target string) stagedDeleteOp {
	seq := stagedDeleteSeq.Add(1)
	backup := filepath.Join(filepath.Dir(target), fmt.Sprintf(".duomu-archive-del-%d-%d", os.Getpid(), seq))
	return stagedDeleteOp{target: target, backup: backup}
}

func cleanupStagedFiles(ops []stagedFileOp) {
	for _, op := range ops {
		if op.staged != "" {
			_ = os.Remove(op.staged)
		}
	}
}

func commitStagedFiles(ops []stagedFileOp, rename func(string, string) error) error {
	return commitStagedAndDeletes(ops, nil, rename)
}

func commitStagedAndDeletes(ops []stagedFileOp, dels []stagedDeleteOp, rename func(string, string) error) error {
	var hidden []stagedDeleteOp
	var committed []stagedFileOp

	rollback := func() error {
		var rbErr error
		for j := len(committed) - 1; j >= 0; j-- {
			done := committed[j]
			if done.hadPrev {
				if rErr := replaceArchiveFile(done.target, done.prevBytes, 0o600); rErr != nil {
					rbErr = errors.Join(rbErr, rErr)
				} else if !done.prevMod.IsZero() {
					_ = os.Chtimes(done.target, done.prevMod, done.prevMod)
				}
			} else if rErr := os.Remove(done.target); rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
				rbErr = errors.Join(rbErr, rErr)
			}
		}
		for j := len(hidden) - 1; j >= 0; j-- {
			h := hidden[j]
			if rErr := os.Rename(h.backup, h.target); rErr != nil {
				rbErr = errors.Join(rbErr, rErr)
			}
		}
		return rbErr
	}

	// Hide obsolete managed files first via same-dir rename: this proves write
	// permission on their parent directory before touching any target file and
	// makes rollback lossless if any subsequent step fails.
	for _, d := range dels {
		if err := rename(d.target, d.backup); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			cleanupStagedFiles(ops)
			return errors.Join(err, rollback())
		}
		hidden = append(hidden, d)
	}

	for i, op := range ops {
		if err := rename(op.staged, op.target); err != nil {
			cleanupStagedFiles(ops[i:])
			return errors.Join(err, rollback())
		}
		committed = append(committed, op)
	}

	for i, h := range hidden {
		if err := os.Remove(h.backup); err != nil && !errors.Is(err, os.ErrNotExist) {
			// Restore remaining hidden backups and roll back committed ops.
			hidden = hidden[i:]
			return errors.Join(err, rollback())
		}
	}
	return nil
}

// writeGeminiRouterFiles keeps every Antigravity rule file under agy CLI's 24 KB
// per-file inline truncation ceiling by spilling overflow sections into
// .agents/rules/router-part<N>.md (trigger: always_on) with ownership markers.
// All changed files and stale-part deletions are validated, staged, and
// committed in one transaction; any failure preserves or rolls back to the
// previous complete rule set.
func writeGeminiRouterFiles(dir, doc string) error {
	rulesDir := filepath.Join(dir, ".agents", "rules")
	partMax := geminiRuleMaxBytes - len(geminiRuleHeader)
	chunks, err := splitMarkdownForRuleLimit(doc, geminiRuleMaxBytes, partMax)
	if err != nil {
		return err
	}

	type plannedFile struct {
		path          string
		data          []byte
		requireMarker bool
	}
	planned := make([]plannedFile, 0, len(chunks))
	keep := make(map[string]struct{}, max(0, len(chunks)-1))
	for i, ch := range chunks[1:] {
		name := fmt.Sprintf("router-part%d.md", i+2)
		body := []byte(geminiRuleHeader + ch)
		if len(body) > geminiRuleMaxBytes {
			return fmt.Errorf("generated %s (%dB) exceeds %dB cap", name, len(body), geminiRuleMaxBytes)
		}
		planned = append(planned, plannedFile{
			path:          filepath.Join(rulesDir, name),
			data:          body,
			requireMarker: true,
		})
		keep[name] = struct{}{}
	}
	if len(chunks[0]) > geminiRuleMaxBytes {
		return fmt.Errorf("generated GEMINI.md (%dB) exceeds %dB cap", len(chunks[0]), geminiRuleMaxBytes)
	}
	planned = append(planned, plannedFile{
		path: filepath.Join(dir, "GEMINI.md"),
		data: []byte(chunks[0]),
	})

	// Preflight all write targets before creating directories or modifying any file.
	type preparedTarget struct {
		plannedFile
		hadPrev   bool
		prevBytes []byte
		prevMod   time.Time
		unchanged bool
	}
	targets := make([]preparedTarget, 0, len(planned))
	for _, pf := range planned {
		exists, allowed, prev, err := inspectGeminiRouterTarget(pf.path, pf.requireMarker)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("cannot write %s: path is occupied by an unmanaged file or directory", pf.path)
		}
		var prevMod time.Time
		if exists {
			if fi, err := os.Stat(pf.path); err == nil {
				prevMod = fi.ModTime()
			}
		}
		targets = append(targets, preparedTarget{
			plannedFile: pf,
			hadPrev:     exists,
			prevBytes:   prev,
			prevMod:     prevMod,
			unchanged:   exists && bytes.Equal(prev, pf.data),
		})
	}

	// Preflight stale managed parts to include their deletion in the same transaction.
	var dels []stagedDeleteOp
	entries, err := os.ReadDir(rulesDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isGeminiRouterPart(e.Name()) {
			continue
		}
		if _, ok := keep[e.Name()]; ok {
			continue
		}
		full := filepath.Join(rulesDir, e.Name())
		exists, managed, _, err := inspectGeminiRouterTarget(full, true)
		if err != nil {
			return err
		}
		if !exists || !managed {
			continue
		}
		dels = append(dels, newStagedDeleteOp(full))
	}

	if len(chunks) > 1 {
		if err := os.MkdirAll(rulesDir, 0o700); err != nil {
			return err
		}
	}

	var ops []stagedFileOp
	for _, t := range targets {
		if t.unchanged {
			continue
		}
		staged, err := stageArchiveFile(t.path, t.data, 0o600)
		if err != nil {
			cleanupStagedFiles(ops)
			return err
		}
		ops = append(ops, stagedFileOp{
			target:    t.path,
			staged:    staged,
			hadPrev:   t.hadPrev,
			prevBytes: t.prevBytes,
			prevMod:   t.prevMod,
		})
	}
	return commitStagedAndDeletes(ops, dels, os.Rename)
}

type markdownFence struct {
	char     byte
	length   int
	openLine string
}

func parseFenceOpen(line string) (markdownFence, bool) {
	s := strings.TrimRight(line, "\r\n")
	indent := 0
	for indent < len(s) && s[indent] == ' ' && indent < 4 {
		indent++
	}
	if indent > 3 || indent >= len(s) {
		return markdownFence{}, false
	}
	ch := s[indent]
	if ch != '`' && ch != '~' {
		return markdownFence{}, false
	}
	n := 0
	for indent+n < len(s) && s[indent+n] == ch {
		n++
	}
	if n < 3 {
		return markdownFence{}, false
	}
	info := s[indent+n:]
	if ch == '`' && strings.ContainsRune(info, '`') {
		return markdownFence{}, false
	}
	open := line
	if !strings.HasSuffix(open, "\n") {
		open += "\n"
	}
	return markdownFence{char: ch, length: n, openLine: open}, true
}

func isFenceClose(line string, f markdownFence) bool {
	s := strings.TrimRight(line, "\r\n")
	indent := 0
	for indent < len(s) && s[indent] == ' ' && indent < 4 {
		indent++
	}
	if indent > 3 || indent >= len(s) {
		return false
	}
	n := 0
	for indent+n < len(s) && s[indent+n] == f.char {
		n++
	}
	if n < f.length {
		return false
	}
	return strings.Trim(s[indent+n:], " \t") == ""
}

func (f markdownFence) closeLine() string {
	return strings.Repeat(string(f.char), f.length) + "\n"
}

type markdownBlock struct {
	text      string
	fence     *markdownFence
	body      string
	closeLine string
	hasClose  bool
}

func splitMarkdownBlocks(text string) []markdownBlock {
	var blocks []markdownBlock
	var plain strings.Builder
	var fence *markdownFence
	var rawFence strings.Builder
	var fenceBody strings.Builder

	flushPlain := func() {
		if plain.Len() > 0 {
			blocks = append(blocks, markdownBlock{text: plain.String()})
			plain.Reset()
		}
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		if fence == nil {
			if f, ok := parseFenceOpen(line); ok {
				flushPlain()
				fc := f
				fence = &fc
				rawFence.Reset()
				fenceBody.Reset()
				rawFence.WriteString(line)
				continue
			}
			plain.WriteString(line)
			continue
		}
		rawFence.WriteString(line)
		if isFenceClose(line, *fence) {
			blocks = append(blocks, markdownBlock{
				text:      rawFence.String(),
				fence:     fence,
				body:      fenceBody.String(),
				closeLine: line,
				hasClose:  true,
			})
			fence = nil
			continue
		}
		fenceBody.WriteString(line)
	}
	flushPlain()
	if fence != nil {
		blocks = append(blocks, markdownBlock{
			text:  rawFence.String(),
			fence: fence,
			body:  fenceBody.String(),
		})
	}
	return blocks
}

func splitOversizedFenceBlock(blk markdownBlock, firstMax, partMax int) ([]string, error) {
	f := *blk.fence
	openLine := f.openLine
	// Always use the shortest equivalent CommonMark closing fence so bloated
	// trailing whitespace or oversized closing markers never exhaust the budget.
	closeLine := f.closeLine()
	// Reserve 1 extra byte for inserting '\n' before the closing fence if a long line is cut mid-line.
	overhead := len(openLine) + len(closeLine) + 1
	firstBodyMax := firstMax - overhead
	partBodyMax := partMax - overhead
	if firstBodyMax < utf8.UTFMax || partBodyMax < utf8.UTFMax {
		return nil, fmt.Errorf("fenced code block markers (%dB) cannot fit within %dB rule file limit", overhead, min(firstMax, partMax))
	}
	bodyPieces := splitTextByBytes(blk.body, firstBodyMax, partBodyMax)
	if len(bodyPieces) == 0 {
		var b strings.Builder
		b.WriteString(openLine)
		if blk.hasClose {
			b.WriteString(closeLine)
		}
		if b.Len() > firstMax {
			return nil, fmt.Errorf("empty fenced code block (%dB) exceeds %dB rule file limit", b.Len(), firstMax)
		}
		return []string{b.String()}, nil
	}
	out := make([]string, 0, len(bodyPieces))
	for i, bp := range bodyPieces {
		var b strings.Builder
		b.WriteString(openLine)
		b.WriteString(bp)
		isLast := i == len(bodyPieces)-1
		if !isLast || blk.hasClose {
			if !strings.HasSuffix(bp, "\n") && bp != "" {
				b.WriteByte('\n')
			}
			b.WriteString(closeLine)
		}
		out = append(out, b.String())
	}
	return out, nil
}

func splitMarkdownForRuleLimit(doc string, firstMax, partMax int) ([]string, error) {
	if len(doc) <= firstMax {
		return []string{doc}, nil
	}
	var chunks []string
	var buf strings.Builder
	curLimit := func() int {
		if len(chunks) == 0 {
			return firstMax
		}
		return partMax
	}
	flush := func() {
		if buf.Len() > 0 {
			chunks = append(chunks, buf.String())
			buf.Reset()
		}
	}
	appendPieces := func(pieces []string) {
		for _, piece := range pieces {
			if buf.Len() > 0 && buf.Len()+len(piece) > curLimit() {
				flush()
			}
			buf.WriteString(piece)
		}
	}
	appendUnit := func(unit string) error {
		if buf.Len() > 0 && buf.Len()+len(unit) > curLimit() {
			flush()
		}
		if len(unit) <= curLimit() {
			buf.WriteString(unit)
			return nil
		}
		for _, blk := range splitMarkdownBlocks(unit) {
			if buf.Len() > 0 && buf.Len()+len(blk.text) > curLimit() {
				if blk.fence != nil && len(blk.text) > partMax {
					overhead := len(blk.fence.openLine) + len(blk.fence.closeLine()) + 1
					if avail := curLimit() - buf.Len(); avail >= overhead+64 {
						pieces, err := splitOversizedFenceBlock(blk, avail, partMax)
						if err != nil {
							return err
						}
						appendPieces(pieces)
						continue
					}
				}
				flush()
			}
			if len(blk.text) <= curLimit() {
				buf.WriteString(blk.text)
				continue
			}
			if blk.fence != nil {
				pieces, err := splitOversizedFenceBlock(blk, curLimit(), partMax)
				if err != nil {
					return err
				}
				appendPieces(pieces)
				continue
			}
			appendPieces(splitTextByBytes(blk.text, curLimit(), partMax))
		}
		return nil
	}
	for _, sec := range splitMarkdownByHeading(doc, "## ") {
		if buf.Len() > 0 && buf.Len()+len(sec) > curLimit() {
			flush()
		}
		if len(sec) <= curLimit() {
			buf.WriteString(sec)
			continue
		}
		for _, sub := range splitMarkdownByHeading(sec, "### ") {
			if err := appendUnit(sub); err != nil {
				return nil, err
			}
		}
	}
	flush()
	return chunks, nil
}

func splitMarkdownByHeading(text, prefix string) []string {
	var parts []string
	var cur strings.Builder
	var fence *markdownFence
	for _, line := range strings.SplitAfter(text, "\n") {
		if fence == nil {
			if f, ok := parseFenceOpen(line); ok {
				fc := f
				fence = &fc
			} else if strings.HasPrefix(line, prefix) && cur.Len() > 0 {
				parts = append(parts, cur.String())
				cur.Reset()
			}
		} else if isFenceClose(line, *fence) {
			fence = nil
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func splitTextByBytes(text string, firstMax, partMax int) []string {
	var parts []string
	var buf strings.Builder
	curLimit := func() int {
		if len(parts) == 0 {
			return firstMax
		}
		return partMax
	}
	flush := func() {
		if buf.Len() > 0 {
			parts = append(parts, buf.String())
			buf.Reset()
		}
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		if buf.Len() > 0 && buf.Len()+len(line) > curLimit() {
			flush()
		}
		for len(line) > curLimit() {
			limit := curLimit()
			cut := limit
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			if cut == 0 {
				_, cut = utf8.DecodeRuneInString(line)
			}
			buf.WriteString(line[:cut])
			flush()
			line = line[cut:]
		}
		buf.WriteString(line)
	}
	flush()
	return parts
}

func workerDefaultsText(st WorkerAgentSettings) string {
	st.aliasOwnsModel()
	machine, cwd := st.WorkerMachine, st.WorkerCwd
	if machine == "" {
		machine = "hub"
	}
	if cwd == "" {
		cwd = "~"
	}
	text := fmt.Sprintf("kind %q, computer %q, cwd %q", st.WorkerKind, machine, cwd)
	if st.WorkerAlias != "" {
		text += fmt.Sprintf(", alias %q (supplies the model)", st.WorkerAlias)
	} else if st.WorkerModel != "" {
		text += fmt.Sprintf(", model %q", st.WorkerModel)
	} else {
		text += ", model chosen by the agent"
	}
	if st.WorkerEffort != "" {
		text += fmt.Sprintf(", effort %q", st.WorkerEffort)
	}
	return text
}

func (sp *Super) closeStaleRouterWorkspaces(ctx context.Context) {
	sp.mu.Lock()
	machine, pane := sp.routerOnLocked(), sp.listedRouterPaneLocked()
	sp.mu.Unlock()
	sp.closeOwnRouterWorkspaces(ctx, machine, pane)
}

// routerArgsLocked combines the effective target's flags with model and effort.
func (sp *Super) routerArgsLocked() []string {
	return routerTargetArgs(sp.effectiveRouterSettingsLocked(), sp.st.Settings.AskPermissions)
}

func routerTargetArgs(target routerTargetRef, askPermissions bool) []string {
	args := append(append([]string{}, target.Args...), modelArgs(target.Kind, target.Model, target.Effort)...)
	return withBypass(args, target.Kind, askPermissions)
}

// The model and effort the router was launched with, kept across hub restarts.
func (sp *Super) setRouterRun(run [2]string) {
	sp.routerRun = &run
	b, _ := json.Marshal(run)
	sp.db.Exec(`INSERT INTO kv(k,v) VALUES('router_run',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b))
}

// routerLaunch records where and with which options the Router last started,
// kept across hub restarts. Older hubs stored the bare machine id.
type routerLaunch struct {
	Machine     string               `json:"machine"`
	CallerID    string               `json:"caller_id,omitempty"`
	Alias       string               `json:"alias,omitempty"`
	Name        string               `json:"name,omitempty"`         // its herdr name when not routerName
	StrictAlias bool                 `json:"strict_alias,omitempty"` // a selected alias waiting for a successful launch
	Options     *routerLaunchOptions `json:"options,omitempty"`      // nil for launch records from older hubs
}

type routerLaunchOptions struct {
	Args           []string `json:"args,omitempty"`
	AskPermissions bool     `json:"ask_permissions,omitempty"`
}

// setRouterOn keeps the Router's herdr name: the running one is still known
// by it until a new launch has named its own.
func (sp *Super) setRouterOn(machine, alias string) {
	launch := sp.routerLaunchLocked()
	launch.Machine, launch.Alias, launch.StrictAlias = machine, alias, false
	sp.saveRouterLaunchLocked(launch)
}

// setRouterLaunchedLocked is where every new record of the launch goes, saved
// or read back, so that no storage notice outlasts the syncs it is about.
func (sp *Super) setRouterLaunchedLocked(l *routerLaunch) {
	sp.routerLaunched = l
	if err := sp.endRouterStorageLocked(l.Machine); err != nil {
		log.Printf("router storage notice: %v", err)
	}
}

func (sp *Super) saveRouterLaunchLocked(l routerLaunch) {
	prev := sp.routerLaunched
	if prev == nil || prev.Machine != l.Machine || prev.Name != l.Name || prev.Alias != l.Alias || prev.CallerID != l.CallerID {
		sp.invalidateRouterLiveLocked()
	}
	sp.setRouterLaunchedLocked(&l)
	if sp.db == nil {
		return
	}
	b, err := json.Marshal(sp.routerLaunched)
	if err == nil {
		_, err = sp.db.Exec(`INSERT INTO kv(k,v) VALUES('router_on',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b))
	}
	if err != nil {
		log.Printf("router_on: %v", err)
	}
}

func (sp *Super) routerLaunchLocked() routerLaunch {
	if sp.routerLaunched == nil {
		var l routerLaunch
		var raw string
		if sp.db != nil {
			if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k='router_on'`).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
				log.Printf("router_on: %v", err)
			}
		}
		if json.Unmarshal([]byte(raw), &l) != nil {
			l.Machine = raw
		}
		sp.setRouterLaunchedLocked(&l)
	}
	return *sp.routerLaunched
}

func (sp *Super) routerOnLocked() string { return sp.routerLaunchLocked().Machine }

// noteAliasFallback: the alias asked for could not be used and the agent
// starts plainly; the record says so, so Duomu shows as waiting for a restart.
func (sp *Super) noteAliasFallback(machine, asked string, used *LauncherAlias) {
	if asked == "" || used != nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.setRouterOn(machine, "")
}

func (sp *Super) routerRunLocked() *[2]string {
	if sp.routerRun == nil {
		var raw string
		var run [2]string
		if sp.db.QueryRow(`SELECT v FROM kv WHERE k='router_run'`).Scan(&raw) == nil && json.Unmarshal([]byte(raw), &run) == nil {
			sp.routerRun = &run
		}
	}
	return sp.routerRun
}
