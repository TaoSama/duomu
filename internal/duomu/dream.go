package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Dreaming: while Duomu sleeps (nightly, or on demand) a separate session
// reviews what happened since the last dream (the chat with the human and
// Duomu's own session logs) and tidies memory/. It replaces stale entries
// and records patterns that only show across many sessions. Duomu then wakes
// up in a fresh session.

const (
	dreamName  = "collie-dream"
	dreamLabel = "collie · dream"
	// dreamRetryAfter keeps a dream that failed from being tried again on
	// every tick of the night.
	dreamRetryAfter   = 30 * time.Minute
	dreamStartTimeout = 8 * time.Minute // includes all three prompt backoffs
)

var dreamPromptRetryWait = routerRetryWait

type dreamRun struct {
	at        time.Time
	machine   string // the computer it runs on, "" for the hub
	started   bool   // the dream session is up and has its prompt
	worked    bool
	idleAt    time.Time
	reason    string
	blockedAt time.Time
	told      bool
}

func (sp *Super) dreaming() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.dream != nil
}

func (sp *Super) lastDream() time.Time {
	var raw string
	if sp.db.QueryRow(`SELECT v FROM kv WHERE k='last_dream'`).Scan(&raw) == nil {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (sp *Super) setLastDream(t time.Time) {
	sp.db.Exec(`INSERT INTO kv(k,v) VALUES('last_dream',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, t.Format(time.RFC3339))
}

// dreamAtLocked parses the nightly time ("04:00" by default; "off" disables).
func (sp *Super) dreamAtLocked() (h, m int, ok bool) {
	v := sp.st.Settings.DreamAt
	if v == "" {
		v = "04:00"
	}
	if v == "off" {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(v, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 4, 0, true
	}
	return h, m, true
}

// nextDream is when the nightly dream is due next (zero when off).
func (sp *Super) nextDream(now time.Time) time.Time {
	sp.mu.Lock()
	h, m, ok := sp.dreamAtLocked()
	sp.mu.Unlock()
	if !ok {
		return time.Time{}
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !sp.lastDream().Before(t) || now.After(t.Add(3*time.Hour)) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// somethingHappenedLocked: was there any conversation since t?
func (sp *Super) somethingHappenedLocked(t time.Time) bool {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e.At.Before(t) {
			return false
		}
		if e.Role == "user" || e.Role == "collie" {
			return true
		}
	}
	return false
}

// checkDream runs every tick: drives a dream in progress, or starts the nightly one.
func (sp *Super) checkDream(ctx context.Context, live map[string]liveAgent, answered map[string]bool, queued bool) {
	sp.mu.Lock()
	d := sp.dream
	sp.mu.Unlock()
	if d != nil {
		sp.driveDream(ctx, d, live, answered)
		return
	}
	now := sp.now()
	sp.checkDreamSkillCard(now)
	next := sp.nextDream(now)
	if next.IsZero() || now.Before(next) || now.After(next.Add(3*time.Hour)) {
		return
	}
	a, alive := live[routerName]
	sp.mu.Lock()
	busy := sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe || sp.handover != nil || sp.st.Settings.Paused || now.Sub(sp.dreamFailAt) < dreamRetryAfter || queued || sp.hasActiveRouterTurnLocked() ||
		!answered[sp.routerOnLocked()] || !answered[sp.routerMachineLocked()] ||
		(alive && a.Status != "idle" && a.Status != "done")
	last := sp.lastDream()
	happened := sp.somethingHappenedLocked(last)
	sp.mu.Unlock()
	if busy {
		return
	}
	happened = happened || (sp.s.workbenchOn() && sp.wb.changedSince(last))
	if !happened {
		sp.setLastDream(now) // a quiet day: nothing to dream about
		return
	}
	sp.StartDream(ctx, "nightly")
}

// StartDream puts Duomu to sleep and starts the dream session.
func (sp *Super) StartDream(ctx context.Context, reason string) error {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	sp.mu.Lock()
	if sp.isFallbackExhaustedLocked() {
		sp.mu.Unlock()
		return errors.New("主会话所有可用通道已耗尽，请先切换或恢复通道后再整理记忆")
	}
	if sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe || sp.routerLaunching ||
		sp.dream != nil || sp.handover != nil || sp.routerSwitch != nil || sp.routerRestarting || sp.hasActiveRouterTurnLocked() || sp.routerBusySendingLocked() ||
		sp.closingRetiredRouters[sp.routerMachineLocked()] != nil {
		sp.mu.Unlock()
		return errors.New("Duomu 正在整理记忆")
	}
	target := sp.effectiveRouterSettingsLocked()
	kind := target.Kind
	prev, machine := sp.routerOnLocked(), target.Machine
	oldRouterPane := sp.listedRouterPaneLocked()
	awaitingPane := ""
	if intent := sp.routerFallback.Intent; intent != nil {
		awaitingPane = intent.NewPane
	}
	sp.dream = &dreamRun{at: time.Now(), machine: machine, reason: reason}
	aliasName := target.Alias
	sp.setRouterOn(machine, aliasName)
	args := sp.dreamArgsLocked()
	at := sp.dream.at
	entry := sp.addEntryLocked("event", mainThread, "Duomu 睡一会儿，回顾最近的对话、整理记忆（做梦）", "", "info")
	sp.mu.Unlock()

	retryWait := dreamPromptRetryWait
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), dreamStartTimeout)
		defer cancel()
		fail := func(err error) {
			log.Printf("dream: %v", err)
			sp.mu.Lock()
			sp.dream, sp.dreamFailAt = nil, time.Now()
			sp.addEntryLocked("event", mainThread, "这次没能整理记忆，过一会儿再试", "", "info")
			sp.mu.Unlock()
		}
		var alias *LauncherAlias
		if aliasName != "" {
			var err error
			alias, err = sp.s.aliasOn(bg, machine, aliasName, kinds[kind])
			if err != nil {
				fail(err)
				return
			}
		}
		// Duomu's current session ends here; its log is part of what gets reviewed.
		if live, ok := sp.liveAgents(bg); ok {
			if a, ok := live[routerName]; ok && a.Session != "" {
				k := a.Kind
				if k == "antigravity" {
					k = "agy"
				}
				e := &Ended{Kind: k, Machine: prev, Cwd: sp.routerCwd(prev), Name: routerName, Session: a.Session, Ended: time.Now(),
					Title: "Duomu · 做梦前的会话（" + time.Now().Format("01-02 15:04") + "）"}
				sp.s.rememberRouter(e)
				sp.mu.Lock()
				entry.Ref = "h:" + e.ID
				sp.changed()
				sp.mu.Unlock()
			}
		}
		if awaitingPane != "" && awaitingPane == oldRouterPane {
			if err := sp.closeRunningRouterPane(bg, awaitingPane); err != nil {
				fail(err)
				return
			}
		}
		sp.closeOwnRouterWorkspaces(bg, prev, oldRouterPane, prev, machine)
		sp.closeWorkspaces(bg, dreamLabel, prev)
		sp.closeOldDreams(bg, machine)
		if err := sp.writeRouterFiles(); err != nil {
			log.Printf("router files: %v", err)
		}
		if err := sp.writeDreamInput(bg); err != nil {
			fail(err)
			return
		}
		if err := os.MkdirAll(filepath.Join(sp.routerDir(), "dreams"), 0o700); err != nil {
			fail(err)
			return
		}
		if err := sp.syncRouter(bg); err != nil {
			fail(err)
			return
		}
		_, bin := sp.routerTarget(machine)
		pane, ws, err := sp.s.startAgentAs(bg, machine, kinds[kind], dreamName, sp.routerCwd(machine), dreamLabel, alias, args)
		if err != nil {
			var he *HerdrError
			if !(errors.As(err, &he) && he.Code == "agent_not_ready") {
				if ws != "" { // not left behind holding a shell, or the agent it started
					sp.closeWorkspace(context.WithoutCancel(bg), ws)
				}
				fail(err)
				return
			}
		}
		prompt := sp.renderDreamPrompt(at, bin)
		if err := sp.promptDream(bg, pane, prompt, retryWait); err != nil {
			sp.closeWorkspaces(context.WithoutCancel(bg), dreamLabel, machine)
			fail(err)
			return
		}
		sp.mu.Lock()
		if sp.dream != nil {
			sp.dream.started = true
		}
		sp.mu.Unlock()
	}()
	return nil
}

func (sp *Super) promptDream(ctx context.Context, pane, prompt string, retryWait []time.Duration) error {
	readyDeadline := time.Now().Add(90 * time.Second)
	for retries := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := sp.s.herdr.Prompt(ctx, pane, prompt)
		var he *HerdrError
		if !errors.As(err, &he) {
			return err
		}
		var wait time.Duration
		switch {
		case he.Code == promptRejectedCode && retries < len(retryWait) && classifyStop(he.Message).retryable():
			wait = retryWait[retries]
			retries++
			readyDeadline = readyDeadline.Add(wait)
		case (he.Code == "agent_not_ready" || he.Code == "agent_not_found") && time.Now().Before(readyDeadline):
			wait = 2 * time.Second
		default:
			return err
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return err
		}
	}
}

func (sp *Super) driveDream(ctx context.Context, d *dreamRun, live map[string]liveAgent, answered map[string]bool) {
	sp.mu.Lock()
	started := d.started
	sp.mu.Unlock()
	if !started {
		if time.Since(d.at) > dreamStartTimeout+2*time.Minute { // the launcher goroutine is stuck
			sp.finishDream(ctx, d, false)
		}
		return
	}
	wait := time.Since(d.at)
	if !answered[d.machine] {
		if wait > 25*time.Minute {
			sp.finishDream(ctx, d, false)
		}
		return
	}
	a, alive := live[dreamName]
	if alive && a.Status == "blocked" {
		sp.trustOwnDir(ctx, a.Pane)
		sp.mu.Lock()
		if d.blockedAt.IsZero() {
			d.blockedAt = time.Now()
		} else if !d.told && time.Since(d.blockedAt) > time.Minute {
			d.told = true
			sp.addEntryLocked("event", mainThread, "Duomu 整理记忆时停在一个确认上，点这里看看", dreamName, "blocked")
		}
		sp.mu.Unlock()
	} else {
		sp.mu.Lock()
		d.blockedAt = time.Time{}
		sp.mu.Unlock()
	}
	sp.mu.Lock()
	switch {
	case alive && a.Status == "working":
		d.worked, d.idleAt = true, time.Time{}
	case alive && (a.Status == "idle" || a.Status == "done") && d.idleAt.IsZero():
		d.idleAt = time.Now()
	}
	worked, idleAt := d.worked, d.idleAt
	sp.mu.Unlock()
	switch {
	case worked && !idleAt.IsZero() && time.Since(idleAt) > 6*time.Second:
		sp.finishDream(ctx, d, true)
	case !alive && worked:
		sp.finishDream(ctx, d, true)
	case wait > 25*time.Minute, !worked && !idleAt.IsZero() && time.Since(idleAt) > 2*time.Minute:
		sp.finishDream(ctx, d, false)
	}
}

func (sp *Super) finishDream(ctx context.Context, d *dreamRun, ok bool) {
	sp.closeWorkspaces(ctx, dreamLabel, d.machine)
	summary, candidates, fixes, landed := "", "", "", ""
	journalID := journalName(d.at) + ".md"
	if err := sp.syncRouter(ctx); err != nil {
		log.Printf("dream: %v", err)
		ok = false
	}
	log.Printf("dream memory audit (ok=%t): %s", ok, sp.memoryBudgetAudit())
	if ok {
		journal := filepath.Join(sp.routerDir(), "dreams", journalID)
		summary, candidates, fixes, landed = dreamSummary(journal), dreamLine(journal, dreamSkillsPrefix), dreamLine(journal, dreamFixPrefix), dreamLine(journal, dreamLandedPrefix)
	}
	sp.mu.Lock()
	if ok {
		now := sp.now()
		if err := sp.ingestDreamSkillsLocked(journalID, candidates, fixes, landed, now); err != nil {
			log.Printf("save dream skill candidates: %v", err)
			ok = false
		} else {
			sp.setLastDream(now)
		}
	}
	sp.dream = nil
	sp.routerLaunchAt = time.Time{}
	switch {
	case !ok:
		sp.dreamFailAt = time.Now()
		sp.addEntryLocked("event", mainThread, "这次整理记忆没有完成，Duomu 先醒过来了，过一会儿再试", "", "info")
	case summary != "":
		sp.addEntryLocked("event", mainThread, "Duomu 醒了。整理记忆："+summary, "", "info")
	default:
		sp.addEntryLocked("event", mainThread, "Duomu 醒了，记忆整理好了", "", "info")
	}
	if ok && fixes != "" {
		sp.addEntryReplyLocked("collie", mainThread,
			"整理记忆时发现已有的 skill 有地方不好用："+fixes+"。要不要派人去修？",
			"", "", nil, []string{"派人去修", "先不用"}, false)
	}
	sp.mu.Unlock()
	if d != nil && d.reason == "nightly" {
		sp.maybeRunNightlyDBMaintenance(sp.now())
		sp.maybeRunNightlyUploadsGC(ctx, sp.now())
	}
	sp.ensureRouter(ctx)
}

// dreamSummary is the journal's first line of prose.
// dreamSkillsPrefix starts the journal line naming how-tos ripe for a skill.
const dreamSkillsPrefix = "可做成 skill："

// dreamFixPrefix starts the line naming existing skills that need fixing.
const dreamFixPrefix = "可改进 skill："

// journalName names one dream's journal: one file per run, so the hub reads
// this run's summary, never an earlier one's from the same day.
func journalName(at time.Time) string { return at.Format("2006-01-02-1504") }

// dreamArgsLocked: dreaming runs as Duomu's agent but on the model its
// workers use. Duomu itself is tuned for quick routing; tidying memory is
// judgement work that runs once a day with nobody waiting.
func (sp *Super) dreamArgsLocked() []string {
	st := sp.st.Settings
	target := sp.effectiveRouterSettingsLocked()
	if target.Alias != "" || st.WorkerModel == "" || kinds[st.WorkerKind] != kinds[target.Kind] {
		return sp.routerArgsLocked()
	}
	args := append(slices.Clone(target.Args), modelArgs(target.Kind, st.WorkerModel, st.WorkerEffort)...)
	return withBypass(args, target.Kind, st.AskPermissions)
}

// dreamLine is what the journal's line starting with prefix lists, or "".
func dreamLine(path, prefix string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for i, l := range strings.Split(string(b), "\n") {
		if i > 8 {
			break // it is up top, not in the reasons below
		}
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), ">-* "))
		if s, ok := strings.CutPrefix(l, prefix); ok {
			return strings.TrimRight(strings.TrimSpace(s), "。.")
		}
	}
	return ""
}

func dreamSummary(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), ">-* "))
		if strings.HasPrefix(l, "#") || strings.HasPrefix(l, dreamSkillsPrefix) ||
			strings.HasPrefix(l, dreamFixPrefix) || strings.HasPrefix(l, dreamLandedPrefix) {
			continue
		}
		if l != "" {
			if r := []rune(l); len(r) > 160 {
				l = string(r[:160]) + "…"
			}
			return l
		}
	}
	return ""
}

// closeWorkspaces closes the workspaces labelled label on the given
// computers ("" is the hub): Duomu and its dreams run on router_machine, so
// the hub's own herdr alone is not where they are.
func (sp *Super) closeWorkspaces(ctx context.Context, label string, machines ...string) {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	wss, err := sp.s.herdr.Workspaces(ctx)
	if err != nil {
		log.Printf("close %s workspaces: %v", label, err)
		return
	}
	for _, ws := range wss {
		if ws.Label == label && slices.Contains(machines, machineOf(ws.ID)) {
			sp.closeWorkspace(ctx, ws.ID)
		}
	}
}

// closeOldDreams clears what earlier dreams left on machine: their
// workspaces, and any agent still holding the dream's name there under
// another label, which would make the new dream's agent unnamable.
func (sp *Super) closeOldDreams(ctx context.Context, machine string) {
	sp.closeWorkspaces(ctx, dreamLabel, machine)
	agents, err := sp.s.herdr.Agents(ctx)
	if err != nil {
		log.Printf("dream: list agents: %v", err)
		return
	}
	for _, a := range agents {
		if deref(a.Name) == dreamName && machineOf(a.PaneID) == machine && a.WorkspaceID != "" {
			sp.closeWorkspace(ctx, a.WorkspaceID)
		}
	}
}
