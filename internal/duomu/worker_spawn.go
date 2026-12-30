package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const workerLaunchWait = 2 * time.Minute

var workerNameRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func cleanWorkerName(name string) string {
	return strings.Trim(workerNameRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

// Spawn starts a worker session asynchronously (start() returns at once; the
// outcome arrives later as a trigger — the async ReAct pattern).
// model and effort are launch choices for this worker; "" falls back to the
// default worker settings when kind is the default kind, else the agent's own.
// resumeFrom is what `spawn --resume` carries over from a stopped worker:
// where it ran and the conversation to open again.
func (sp *Super) resumeFrom(name string) (*Worker, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	w := sp.st.Workers[name]
	switch {
	case w == nil:
		return nil, launchError("configuration", fmt.Errorf("no worker named %s", name))
	case !w.Ended || w.stopping || w.launching || w.launchCleanupPending() || w.BotAgentRetiring:
		return nil, launchError("configuration", fmt.Errorf("%s is still running: `send` it instead", name))
	case w.OwnerSession:
		return nil, launchError("configuration", fmt.Errorf("%s answers the owner in its own Feishu conversation; spawn a fresh worker", name))
	case w.Session == "":
		return nil, launchError("configuration", fmt.Errorf("%s left no conversation to resume; spawn a fresh worker", name))
	}
	c := *w
	return &c, nil
}

// SpawnSpec is what a worker starts with; "" takes the settings' default.
type SpawnSpec struct {
	Kind, Cwd, Task, Thread, Name, By, Machine, Model, Effort string
	// Alias launches it through one of the computer's shell aliases: nil for
	// the default worker alias (which goes with the default kind), "" for none.
	Alias              *string
	Subscribe          bool
	SubscribeThreads   []string
	Resume             string
	LarkRequestTrigger string
	Conv               string // extension conversation whose first request is already queued
	OwnerSession       bool
	FollowedFallback   bool
	FallbackGen        uint64
	ExplicitMachine    bool
	StrictAlias        bool
	BotAgentLaunch     string
	Topic              string
	SummaryTitle       string
	Worktree                 bool
	WorktreeBranch           string
	DispatchManualChannel    bool
	DispatchAttempt          uint64
	DispatchTriedChannels    []string
	DispatchAutoSwitchReason string
	DispatchAutoSwitchTarget string
}

func (sp *Super) Spawn(spec SpawnSpec) (*Worker, <-chan error, error) {
	sp.mu.Lock()
	explicitChan := spec.Conv != "" || spec.Resume != "" || spec.BotAgentLaunch != "" ||
		spec.Kind != "" || spec.Alias != nil || spec.Model != "" || spec.ExplicitMachine ||
		spec.Machine != sp.st.Settings.WorkerMachine
	sp.mu.Unlock()
	if !spec.DispatchManualChannel && explicitChan && !spec.FollowedFallback {
		spec.DispatchManualChannel = true
	}
	sp.resolveDefaultDispatchSpec(&spec)
	kind, cwd, task, thread, name, by, machine, model, effort := spec.Kind, spec.Cwd, spec.Task, spec.Thread, spec.Name, normalizeWorkerCreatedBy(spec.By), spec.Machine, spec.Model, spec.Effort
	resume := spec.Resume
	subscribeThreads := slices.Clone(spec.SubscribeThreads)
	if spec.Subscribe && !slices.Contains(subscribeThreads, thread) {
		subscribeThreads = append(subscribeThreads, thread)
	}
	m, err := sp.s.herdr.machine(machine)
	if err != nil {
		if spec.Conv != "" {
			return nil, nil, err
		}
		return nil, nil, launchError("retry", fmt.Errorf("machine %q is not connected", machine))
	}
	wantWorktree := spec.Worktree || strings.TrimSpace(spec.WorktreeBranch) != ""
	if wantWorktree {
		if resume != "" {
			return nil, nil, launchError("configuration", errors.New("--worktree cannot be combined with --resume"))
		}
		if spec.BotAgentLaunch != "" && (!spec.FollowedFallback || cwd != "") {
			return nil, nil, launchError("configuration", errors.New("--worktree is not supported for bot-agent launches"))
		}
	}
	if err := sp.checkMachineResourcesForSpawn(m); err != nil {
		return nil, nil, err
	}
	cachedCores := sp.cachedAllMachineCores()
	if err := sp.checkMachineCapacity(*m, cachedCores); err != nil {
		return nil, nil, err
	}
	if kind == "" {
		kind = sp.settings().WorkerKind
	}
	if _, ok := kinds[kind]; !ok {
		return nil, nil, launchError("configuration", fmt.Errorf("unknown kind %q (claude, codex, antigravity)", kind))
	}
	var wtReserveKey string
	releaseWTReserve := func() {
		if wtReserveKey == "" {
			return
		}
		sp.mu.Lock()
		sp.releaseWorktreeDirLocked(wtReserveKey)
		wtReserveKey = ""
		sp.mu.Unlock()
	}
	if resume != "" && cwd != "" {
		sp.mu.Lock()
		if err := sp.checkResumeWorktreeAvailableLocked(m.ID, cwd); err != nil {
			sp.mu.Unlock()
			return nil, nil, err
		}
		var rerr error
		wtReserveKey, rerr = sp.reserveWorktreeDirLocked(m.ID, cwd)
		sp.mu.Unlock()
		if rerr != nil {
			return nil, nil, rerr
		}
		defer releaseWTReserve()
	}
	releaseSession := func() {}
	if resume != "" {
		var ok bool
		releaseSession, ok = sp.s.sessionLaunches.tryAcquire(m.ID, kind, resume)
		if !ok {
			return nil, nil, launchError("configuration", fmt.Errorf("session %s is already being resumed on %s", resume, machineDisplayLabel(*m)))
		}
		if live, reason, checkErr := sp.s.checkSessionLive(context.Background(), m.ID, kind, resume); checkErr != nil {
			releaseSession()
			return nil, nil, launchError("retry", fmt.Errorf("cannot verify whether session %s is idle: %w", resume, checkErr))
		} else if live {
			releaseSession()
			return nil, nil, launchError("configuration", fmt.Errorf("cannot resume %s: %s", resume, reason))
		}
	}
	var dir string
	if spec.BotAgentLaunch != "" && (!spec.FollowedFallback || cwd != "") {
		if m.Local {
			dir, err = launchDir(m.Home, cwd)
		} else {
			dir, err = sp.s.remoteDir(m, cwd)
		}
		if err != nil {
			releaseSession()
			if _, offline := sp.s.herdr.machine(machine); offline != nil {
				return nil, nil, offline
			}
			if failure := classifyLaunch(err, "", ""); failure.Category == "retry" {
				return nil, nil, failure
			}
		}
		if err != nil || dir != expandIn(m.Home, cwd) {
			releaseSession()
			return nil, nil, launchError("configuration", fmt.Errorf("无法在 %s 上使用指定的工作目录 %q", m.Name, cwd))
		}
	} else {
		if cwd == "" {
			if st := sp.settings(); m.ID == st.WorkerMachine || (m.Local && st.WorkerMachine == "") {
				cwd = st.WorkerCwd
			}
		}
		dir, err = sp.s.ensureWorkerDirOn(m, cwd)
		if err != nil {
			releaseSession()
			if _, offline := sp.s.herdr.machine(machine); offline != nil {
				err = offline
			}
			return nil, nil, classifyLaunch(err, "", "")
		}
	}
	var createdWT *worktreeCreateResult
	var wtCreating bool
	endWTCreate := func() {
		if !wtCreating {
			return
		}
		sp.mu.Lock()
		sp.endWorktreeCreateLocked(m.ID)
		wtCreating = false
		sp.mu.Unlock()
	}
	committed := false
	rollbackWT := func() {
		if createdWT == nil {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rbCancel()
		res, err := sp.s.reclaimManagedWorktreeOn(rbCtx, m.ID, worktreeReclaimRequest{
			Repo:       createdWT.Repo,
			Path:       createdWT.Path,
			Branch:     createdWT.Branch,
			BaseRef:    createdWT.BaseRef,
			GitDir:     createdWT.GitDir,
			WorktreeID: createdWT.WorktreeID,
			Managed:    true,
		})
		if err != nil {
			log.Printf("worktree: rollback %s (branch %s): %v", createdWT.Path, createdWT.Branch, err)
		} else if !res.Reclaimed {
			log.Printf("worktree: rollback kept %s (branch %s, gate=%s): %s", createdWT.Path, createdWT.Branch, res.Gate, res.Reason)
		}
	}
	defer func() {
		if !committed {
			releaseSession()
			releaseWTReserve()
			rollbackWT()
			endWTCreate()
		}
	}()
	if wantWorktree {
		// Validate basic launch constraints before creating a worktree on disk,
		// and hold a per-machine creation reservation until registration commits
		// so concurrent unregistered prune cannot delete a freshly-created checkout.
		sp.mu.Lock()
		var preErr error
		if name != "" {
			cleaned := cleanWorkerName(name)
			if !nameRe.MatchString(cleaned) || cleaned == routerName {
				preErr = launchError("configuration", fmt.Errorf("invalid worker name %q", cleaned))
			} else if existing := sp.st.Workers[cleaned]; existing != nil && !existing.Ended && spec.Conv == "" {
				preErr = launchError("configuration", fmt.Errorf("worker %s is still running", cleaned))
			}
		}
		if preErr == nil {
			sp.beginWorktreeCreateLocked(m.ID)
			wtCreating = true
		}
		afterHook := sp.worktreeAfterCreateHook
		sp.mu.Unlock()
		if preErr != nil {
			return nil, nil, preErr
		}
		slug := name
		if slug == "" {
			slug = kind
			if slug == "antigravity" {
				slug = "agy"
			}
		}
		wtCtx, wtCancel := context.WithTimeout(context.Background(), 20*time.Second)
		wtRes, wtErr := sp.s.createManagedWorktreeOn(wtCtx, m, dir, slug, spec.WorktreeBranch)
		wtCancel()
		if wtErr != nil {
			if _, offline := sp.s.herdr.machine(machine); offline != nil {
				wtErr = offline
			}
			return nil, nil, classifyLaunch(wtErr, "", "")
		}
		dir = wtRes.Cwd
		createdWT = &wtRes
		if afterHook != nil {
			afterHook(wtRes)
		}
	}
	if wtReserveKey == "" && dir != "" {
		reserveTarget := dir
		if createdWT != nil {
			reserveTarget = createdWT.Path
		}
		sp.mu.Lock()
		var rerr error
		wtReserveKey, rerr = sp.reserveWorktreeDirLocked(m.ID, reserveTarget)
		sp.mu.Unlock()
		if rerr != nil {
			return nil, nil, rerr
		}
		defer releaseWTReserve()
	}
	var project *taskProject
	if spec.Conv == "" {
		project = sp.s.workerTaskProject(m.ID, dir)
	}
	liveNames := sp.spawnLiveTakenNames(m)
	sp.mu.Lock()
	takenLocked := func(n string) bool { return sp.nameTakenLocked(n, liveNames) }
	if resume != "" {
		for _, other := range sp.st.Workers {
			if other.Session != resume || other.Machine != m.ID || kinds[other.Kind] != kinds[kind] {
				continue
			}
			if !other.Ended || other.stopping || other.launching || other.launchCleanupPending() || other.BotAgentRetiring {
				sp.mu.Unlock()
				releaseSession()
				return nil, nil, launchError("configuration", fmt.Errorf("%s still owns this conversation", other.Name))
			}
		}
	}
	if err := sp.checkMachineCapacityLocked(*m, cachedCores); err != nil {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, err
	}
	// Say so now, while the router can still pick another computer or kind.
	have := m.Agents
	if m.Local {
		have = localAgents(sp.s.home, false)
	}
	if have != nil && !slices.Contains(have, kinds[kind]) {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, launchError("unavailable", fmt.Errorf("%s has no %s installed (it has: %s)", m.Name, kind, strings.Join(append(have, "none")[:max(len(have), 1)], ", ")))
	}
	if thread == "" {
		thread = mainThread
	}
	if name == "" {
		base := kind
		if base == "antigravity" {
			base = "agy"
		}
		for i := 1; ; i++ {
			if n := fmt.Sprintf("%s-%d", base, i); !takenLocked(n) {
				name = n
				break
			}
		}
	}
	name = cleanWorkerName(name)
	if !nameRe.MatchString(name) || name == routerName {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, launchError("configuration", fmt.Errorf("invalid worker name %q", name))
	}
	if w := sp.st.Workers[name]; w != nil && !w.Ended && spec.Conv == "" {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, launchError("configuration", fmt.Errorf("worker %s is still running: `duomu send %s …` to give it more, or spawn under another name such as %s", name, name, spareName(name, takenLocked)))
	}
	if takenLocked(name) {
		n := spareName(name, takenLocked)
		log.Printf("spawn: %q is taken in herdr; the worker is %q", name, n)
		name = n
	}
	if sp.isWorktreeReclaimingLocked(m.ID, dir) {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, launchError("retry", fmt.Errorf("worktree %q is currently being reclaimed; retry shortly", dir))
	}
	// Every spawn is a new dispatch generation, including a resume of the same
	// native session. A new instance keeps the old generation's pending reports stale.
	instanceID, err := uuid.NewRandom()
	if err != nil {
		sp.mu.Unlock()
		releaseSession()
		return nil, nil, launchError("retry", fmt.Errorf("create worker instance: %w", err))
	}
	now := time.Now()
	w := &Worker{Name: name, Kind: kind, Model: model, Effort: effort, Machine: m.ID, Cwd: dir, Project: project, Task: task, Thread: thread, CreatedBy: by, CreatedAt: now, InstanceID: instanceID.String(), OutboxLockProtocol: true, BusySince: now, Status: "starting", Session: resume, StopSession: resume, Topic: cleanTopic(spec.Topic), launching: true}
	if createdWT != nil {
		w.WorktreeRepo = createdWT.Repo
		w.WorktreePath = createdWT.Path
		w.WorktreeBranch = createdWT.Branch
		w.WorktreeManaged = true
	} else if resume != "" {
		if err := sp.rebindResumedWorktreeLocked(w); err != nil {
			sp.mu.Unlock()
			releaseSession()
			return nil, nil, err
		}
	}
	w.BotAgentLaunch = spec.BotAgentLaunch
	w.LarkRequestTrigger = spec.LarkRequestTrigger
	w.Conv, w.OwnerSession = spec.Conv, spec.OwnerSession
	w.FollowedFallback = spec.FollowedFallback
	w.FallbackGen = spec.FallbackGen
	w.DispatchManualChannel = spec.DispatchManualChannel
	w.DispatchAttempt = spec.DispatchAttempt
	w.DispatchTriedChannels = slices.Clone(spec.DispatchTriedChannels)
	w.DispatchAutoSwitchReason = spec.DispatchAutoSwitchReason
	w.DispatchAutoSwitchTarget = spec.DispatchAutoSwitchTarget
	w.SummaryTitle = spec.SummaryTitle
	w.AskPermissions = sp.st.Settings.AskPermissions
	if workerInherentlySearchExcluded(w) ||
		slices.ContainsFunc(subscribeThreads, isExternalOrDraftThread) ||
		(resume != "" && sp.sessionSearchExcludedLocked(m.ID, kind, resume)) {
		w.SearchExcluded = true
	}
	where := ""
	if !m.Local {
		where = " @ " + m.Name
	}
	verb := "派出"
	if resume != "" {
		verb = "续上"
	}
	label := fmt.Sprintf("%s %s（%s%s）：%s", verb, name, kind, where, clip(firstLine(task), 120))
	bin := sp.machineBin(m)
	var initial *Trigger
	if thread == mainThread && spec.Conv == "" {
		e := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: thread, Text: label, At: w.CreatedAt, Ref: name, Tone: "spawn", Topic: w.Topic}
		t, th := sp.prepareTriggerLocked("system", thread, routerName, workerBrief(bin, w), "", name, name)
		if slices.Contains(subscribeThreads, thread) {
			addSubscriberLocked(th, name)
		}
		trackReceipt(e, t, name, m.ID)
		t.Receipt.State = "launching"
		w.DispatchTrigger = t.ID
		if err := sp.commitTriggerLocked(t, th, e, w); err != nil {
			sp.mu.Unlock()
			releaseSession()
			return nil, nil, fmt.Errorf("save dispatch: %w", err)
		}
		initial = t
	} else {
		// The worker can report as soon as its process starts, so registration
		// must be durable before launch even when this thread has no dispatch receipt.
		if err := sp.persistWorkerRegistrationLocked(w); err != nil {
			sp.mu.Unlock()
			releaseSession()
			return nil, nil, fmt.Errorf("save dispatch: %w", err)
		}
		sp.addEntryLocked("event", thread, label, name, "spawn").Topic = w.Topic
	}
	for _, subscribedThread := range subscribeThreads {
		if subscribedThread == "" {
			continue
		}
		th := sp.threadLocked(subscribedThread)
		addSubscriberLocked(th, name)
	}
	// A same-name re-dispatch replaces the previous generation: drop its bypass
	// stamp before the new worker (with an empty pane) overwrites the map entry.
	if old := sp.st.Workers[name]; old != nil {
		if sp.workerContentSearchExcludedLocked(old) {
			sp.markWorkerSearchExcludedLocked(old)
		}
		sp.invalidateBypassVerificationLocked(old.PaneID)
	}
	sp.st.Workers[name] = w
	sp.touchWorkerActivityLocked(name, w.CreatedAt)
	if w.Topic != "" && isMainThread(thread) {
		sp.ensureTopicColorLocked(w.Topic, workerRunning(w))
	}
	if createdWT != nil {
		sp.registerManagedWorktreeLocked(&ManagedWorktree{
			Machine:       m.ID,
			Repo:          createdWT.Repo,
			Path:          createdWT.Path,
			Branch:        createdWT.Branch,
			BaseRef:       createdWT.BaseRef,
			GitDir:        createdWT.GitDir,
			WorktreeID:    createdWT.WorktreeID,
			Managed:       true,
			Worker:        name,
			WorkerCreated: w.CreatedAt,
			CreatedAt:     w.CreatedAt,
		})
	}
	committed = true
	if wtReserveKey != "" {
		sp.releaseWorktreeDirLocked(wtReserveKey)
		wtReserveKey = ""
	}
	if wtCreating {
		sp.endWorktreeCreateLocked(m.ID)
		wtCreating = false
	}

	// The default alias, model and effort go with the default kind. The
	// default model only with the default alias: settings take it from that
	// alias, and another one (or none) brings (or leaves) its own.
	def, aliasName := kinds[kind] == kinds[sp.st.Settings.WorkerKind], ""
	if def {
		aliasName = sp.st.Settings.WorkerAlias
	}
	if spec.Alias != nil {
		aliasName = *spec.Alias
	}
	if spec.BotAgentLaunch == "" && def && aliasName == sp.st.Settings.WorkerAlias {
		if model == "" {
			model = sp.st.Settings.WorkerModel
		}
		if effort == "" {
			effort = sp.st.Settings.WorkerEffort
		}
	}
	runModel := model
	if aliasName != "" {
		runModel = "" // the alias's own (aliasArgs drops --model); a plain fallback keeps it
	}
	w.Run, w.Alias = &[2]string{runModel, effort}, &aliasName
	ask := w.AskPermissions
	createdAt := w.CreatedAt
	delete(sp.lastScreen, name)
	sp.clearWorkerCompactLocked(name)
	delete(sp.workerReportState, name)
	// Same-name re-dispatch must not inherit the previous generation's
	// liveness debounce, bypass verification or relaunch counters.
	sp.clearWorkerHardeningStateLocked(name)
	spawnCtx, spawnCancel := context.WithTimeout(context.Background(), workerLaunchWait)
	sp.registerWorkerSpawnLocked(w, spawnCancel)
	sp.mu.Unlock()
	wargs := withBypass(modelArgs(kind, model, effort), kind, ask)

	// started answers whoever is still waiting on the spawn (superSpawn waits
	// a few seconds): a failure it hears it can say at once, as the spawn's
	// own error, instead of as an event after it already said "started". It is
	// buffered so the single terminal signal is never dropped when the waiter
	// has not reached its receive yet.
	started := make(chan error, 1)
	tell := func(err error) bool {
		select {
		case started <- err:
			return true
		default:
			return false
		}
	}
	go func() {
		defer func() {
			releaseSession()
			spawnCancel()
			sp.mu.Lock()
			sp.clearWorkerSpawnLocked(w)
			sp.mu.Unlock()
		}()
		var createdPane, createdWS string
		ctx := withWorkspaceCreatedCallback(spawnCtx, func(pID, wID string) {
			if pID != "" {
				createdPane = pID
			}
			if wID != "" {
				createdWS = wID
			}
			sp.mu.Lock()
			cur, sameGen := sp.workerMatchesGenerationLocked(name, w, createdAt)
			bound := false
			if sameGen && !cur.Stopped && !cur.Ended {
				if pID != "" && cur.PaneID == "" {
					cur.PaneID = pID
					bound = true
				}
				if wID != "" && cur.WorkspaceID == "" {
					cur.WorkspaceID = wID
					bound = true
				}
				if bound {
					sp.markWorkerPanePublishedLocked(cur)
					sp.changed()
				}
			}
			hasDB := sp.db != nil
			sp.mu.Unlock()
			if bound && hasDB {
				sp.flush()
			}
		})
		// codex's resume is a subcommand: it goes first, the flags after it.
		args := append(resumeArgs(kinds[kind], resume), wargs...)
		if kinds[kind] == "claude" {
			// Reporting back is part of the job; don't make it a permission prompt.
			args = append(args, "--allowedTools", strings.Join(collieAllow(bin), ","))
		}
		var alias *LauncherAlias
		var pane, ws string
		var err error
		attemptedCreate := false
		if (spec.BotAgentLaunch != "" || spec.StrictAlias) && aliasName != "" {
			alias, err = sp.s.aliasOn(ctx, m.ID, aliasName, kinds[kind])
			if err != nil {
				err = launchError("unavailable", err)
			}
		} else {
			alias = sp.launchAlias(ctx, m.ID, aliasName, kinds[kind], name)
		}
		var actualRun [2]string
		if err == nil {
			args, actualRun, err = sp.s.resolveLaunchEffort(ctx, m.ID, kinds[kind], alias, args, spec.Effort != "")
			if err != nil {
				err = launchError("configuration", err)
			}
		}
		var env map[string]string
		if err == nil {
			env, err = sp.workerProcessEnv(w, m.Local)
			if err == nil {
				attemptedCreate = true
				pane, ws, err = sp.s.startPreparedAgent(ctx, m.ID, kinds[kind], name, dir, name, alias, args, env)
			}
		}
		if pane == "" {
			pane = createdPane
		}
		if ws == "" {
			ws = createdWS
		}
		var he *HerdrError
		blocked := err != nil && errors.As(err, &he) && he.Code == "agent_not_ready"
		if pane != "" && (err == nil || blocked) && sp.workerMatchesGeneration(name, w, createdAt) {
			sp.s.herdr.RememberRun(pane, actualRun[0], actualRun[1])
			go sp.s.raiseWorkerPaneOOMScoreAdj(context.Background(), pane, name)
		}
		var failure *workerLaunchError
		var shellCleanup string
		announce := true
		if err != nil && !blocked {
			taken := nameTaken(err)
			announce = !taken && !(spec.Conv != "" && he != nil && he.Code == "machine_offline")
			if taken {
				// First try to rebind a still-alive original pane or clear dead
				// stale bindings; only when the name truly belongs to another
				// live agent do we ask for a spare name.
				if rp, rw, resolved, rerr := sp.reconcileNameTakenLaunchWithEnv(ctx, m.ID, kind, name, dir, alias, args, env, resume, pane, ws, he); resolved {
					pane, ws, err = rp, rw, rerr
					blocked = false
					if rerr != nil {
						var rhe *HerdrError
						blocked = errors.As(rerr, &rhe) && rhe.Code == "agent_not_ready"
					}
					taken = false
					announce = true
					// A re-bound or retried pane hosts a fresh agent process:
					// give it the same model memory and OOM protection as a
					// first launch.
					if pane != "" && (err == nil || blocked) && sp.workerMatchesGeneration(name, w, createdAt) {
						sp.s.herdr.RememberRun(pane, actualRun[0], actualRun[1])
						go sp.s.raiseWorkerPaneOOMScoreAdj(context.Background(), pane, name)
					}
				}
			}
			// A successful re-bind/retry cleared the error: skip launch-failure
			// cleanup and classification entirely. A worker parked on a dialog
			// (agent_not_ready) is blocked, not failed.
			if err != nil && !blocked {
				if taken {
					err = fmt.Errorf("%w (spawn again under another name such as %s)", err, sp.suggestTakenName(m.ID, name, takenLocked))
				}
				tail := ""
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				switch {
				case !announce && ws != "":
					pane, ws = sp.cleanupFailedLaunchPane(cleanupCtx, name, kind, resume, pane, ws, w, createdAt)
					if pane != "" {
						// The guarded close already kept this pane in use.
						shellCleanup = shellCleanupDone
					}
				case pane != "":
					tail = sp.paneTail(cleanupCtx, pane)
				}
				failure = classifyLaunch(err, pane, tail)
				if announce && failure.Category == "retry" {
					if ws != "" {
						var deferCleanup bool
						pane, ws, deferCleanup = sp.cleanupRetryFailedLaunchPane(cleanupCtx, name, kind, resume, pane, ws, w, createdAt)
						if deferCleanup {
							shellCleanup = shellCleanupPending
						} else {
							shellCleanup = shellCleanupDone
						}
					} else if attemptedCreate && pane == "" {
						shellCleanup = shellCleanupPending
					}
				}
				cancel()
			}
		}
		sp.mu.Lock()
		_, sameGen := sp.workerMatchesGenerationLocked(name, w, createdAt)
		if !sameGen || w.Stopped || w.Ended {
			closedByStop := sp.workerPaneClosedByStopLocked(w)
			published := sp.workerPanePublishedLocked(w)
			if closedByStop || published {
				// Published panes are closed only through stopWorkerSessionGuarded
				// (checking drafts, foreground activity, and session identity).
				w.launching = false
				sp.mu.Unlock()
				tell(errors.New("worker was stopped during launch"))
				return
			}
			stopped := *w
			stopped.WorkspaceID = ws
			if sameGen && w.Stopped {
				w.PaneID = ""
				w.WorkspaceID = ws
				sp.changed()
			}
			cur := sp.st.Workers[name]
			ownsWS := !sameGen && cur != nil && ws != "" && cur.WorkspaceID == ws
			sp.mu.Unlock()
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			var cleanupErr error
			if ws != "" && !ownsWS {
				cleanupErr = sp.s.herdr.closeUnpublishedWorkerPane(cleanupCtx, stopped)
			}
			cancel()
			sp.mu.Lock()
			w.launching = false
			_, stillSame := sp.workerMatchesGenerationLocked(name, w, createdAt)
			if cleanupErr != nil {
				log.Printf("clean up stopped launch %s: %v", name, cleanupErr)
			} else if stillSame && w.Stopped {
				w.WorkspaceID = ""
				sp.changed()
			}
			sp.mu.Unlock()
			tell(errors.New("worker was stopped during launch"))
			return
		}
		w.launching = false
		w.PaneID, w.WorkspaceID = pane, ws
		if failure != nil {
			w.ShellCleanup = shellCleanup
			msg := sp.recordLaunchFailureLocked(w, failure, announce)
			if initial != nil {
				sp.failReceiptsLocked([]*Trigger{initial}, failure.Title, pane)
			}
			sp.mu.Unlock()
			log.Printf("worker %s failed to start: %s", name, failure.Title)
			if !tell(failure) {
				sp.Ingest("worker", thread, name, msg, "", "", name)
			}
			return
		}
		w.Run = &[2]string{runModel, actualRun[1]}
		w.Status = "idle"
		w.BusySince = time.Time{}
		if blocked {
			w.Status = "blocked"
			if !sp.workerAskQuietLocked(w) {
				w.busyPhase = busyPhaseHumanPaused
			}
		}
		if initial != nil {
			if !sp.updateDeliveryStateLocked([]*Trigger{initial}, nil, w, nil, func(t *Trigger) {
				receipt := *t.Receipt
				receipt.State = ""
				t.Receipt = &receipt
			}) {
				// The ordinary state flush will retry the write.
				initial.Receipt.State = ""
			}
		}
		// The task brief waits if the worker is stuck on a startup dialog.
		if initial == nil && spec.Conv == "" {
			sp.ingestLocked("system", thread, routerName, workerBrief(bin, w), "", name, name)
		}
		sp.changed()
		sp.mu.Unlock()
		tell(nil)
	}()
	return w, started, nil
}

func isBlockedReport(text string) bool {
	s := strings.TrimSpace(text)
	if len(s) < len("BLOCKED:") || !strings.EqualFold(s[:len("BLOCKED")], "BLOCKED") {
		return false
	}
	rest := strings.TrimLeft(s[len("BLOCKED"):], " \t")
	return strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：")
}

func isErrorReport(text string) bool {
	s := strings.TrimSpace(text)
	for _, prefix := range []string{"ERROR", "FAILED"} {
		if len(s) >= len(prefix)+1 && strings.EqualFold(s[:len(prefix)], prefix) {
			rest := strings.TrimLeft(s[len(prefix):], " \t")
			if strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, "：") {
				return true
			}
		}
	}
	return false
}

func resolveReportOutcome(explicit, text string) string {
	switch strings.ToLower(strings.TrimSpace(explicit)) {
	case "ok":
		return "ok"
	case "blocked":
		return "blocked"
	case "error", "failed":
		return "error"
	}
	if isBlockedReport(text) {
		return "blocked"
	}
	if isErrorReport(text) {
		return "error"
	}
	return "ok"
}

func (sp *Super) Report(ctx context.Context, name, text string) error {
	return sp.report(ctx, name, text, "")
}

func (sp *Super) report(ctx context.Context, name, text, ref string) error {
	_, _, err := sp.submitReport(ctx, reportRequest{Worker: name, Text: text, Re: ref})
	return err
}

func (sp *Super) submitReport(ctx context.Context, req reportRequest) (*reportReceipt, bool, error) {
	sp.mu.Lock()
	if err := sp.bindReportInstanceLocked(&req); err != nil {
		sp.mu.Unlock()
		return nil, false, err
	}
	if receipt, replayed, err := sp.replayReportLocked(req); err != nil || replayed {
		sp.mu.Unlock()
		return receipt, replayed, err
	}
	if req.Protocol == reportV2Protocol {
		idAt, err := reportIDTime(req.RequestID)
		if err != nil {
			sp.mu.Unlock()
			return nil, false, err
		}
		if sp.now().Sub(idAt) > reportRetryWindow {
			sp.mu.Unlock()
			return nil, false, errReportExpired
		}
	}
	name := req.Worker
	if name == "" && req.Pane != "" {
		name = sp.workerByPaneLocked(req.Pane)
	}
	if name == "" {
		sp.mu.Unlock()
		return nil, false, errReportWorkerIdentity
	}
	w := sp.st.Workers[name]
	threadMissing := w != nil && sp.st.Threads[w.Thread] == nil
	if err := validateReportWorkerLocked(req, w, threadMissing); err != nil {
		sp.mu.Unlock()
		return nil, false, err
	}
	if w == nil {
		sp.mu.Unlock()
		return nil, false, fmt.Errorf("%w %s", errUnknownWorker, name)
	}
	var run *runInfo
	if w.LarkRequestTrigger != "" {
		snapshot := *w
		sp.mu.Unlock()
		info := sp.workerRunInfo(ctx, &snapshot)
		sp.mu.Lock()
		// The lookup above may have let another request commit while the Lark
		// conversation was loaded. A replay must win over a generation change.
		if receipt, replayed, err := sp.replayReportLocked(req); err != nil || replayed {
			sp.mu.Unlock()
			return receipt, replayed, err
		}
		current := sp.st.Workers[name]
		currentThreadMissing := current != nil && sp.st.Threads[current.Thread] == nil
		if err := validateReportWorkerLocked(req, current, currentThreadMissing); err != nil {
			sp.mu.Unlock()
			return nil, false, err
		}
		if sp.st.Workers[name] != w || w.LarkRequestTrigger != snapshot.LarkRequestTrigger {
			sp.mu.Unlock()
			return nil, false, fmt.Errorf("worker %s changed while recording its report", name)
		}
		run = &info
	}
	defer sp.mu.Unlock()
	updated := *w
	updated.LastReport, updated.ReportAt = req.Text, time.Now()
	outcome := resolveReportOutcome(req.Outcome, req.Text)
	if outcome == "ok" {
		updated.LastTurnOutcome = ""
	} else {
		updated.LastTurnOutcome = outcome
	}
	updated.clearResume()
	t, th := sp.prepareTriggerLocked("worker", w.Thread, name, fmt.Sprintf("report from %s:\n%s", name, req.Text), "", "", name)
	t.LarkRequestTrigger, t.LarkReplyRun = w.LarkRequestTrigger, run
	tone := "done"
	if isBlockedReport(req.Text) {
		tone = "blocked"
	}
	e := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: w.Thread, Text: name + " 回报：" + clip(req.Text, 160), At: updated.ReportAt, Ref: name, Tone: tone}
	if req.Protocol == reportV2Protocol {
		e.ReportSource = sp.reportSourceLocked(w)
	}
	t.Entry = e.ID
	sp.markNotifyStashLocked(t, e)
	var receipt *reportReceipt
	if req.keyed() {
		receipt = &reportReceipt{Protocol: req.Protocol, Principal: req.Principal, RequestID: req.RequestID, InstanceID: req.InstanceID, Digest: req.digest(),
			WorkerName: name, WorkerGeneration: workerGeneration(w), TriggerID: t.ID, EntryID: e.ID, AcceptedAt: updated.ReportAt}
	}
	if err := sp.commitWorkerReportLocked(t, th, e, &updated, receipt); err != nil {
		return nil, false, err
	}
	*w = updated
	sp.trackWorkerReportLocked(w, updated.ReportAt)
	sp.touchWorkerActivityLocked(name, updated.ReportAt)
	ref := req.Re
	if ref == "" {
		ref = w.LarkRequestTrigger
	}
	if w.PaneID != "" {
		sp.confirmReferencedReceiptLocked(ref, name, w.PaneID, e.At)
	}
	reportStatus, reportErr := timerRunStatusOK, ""
	if isBlockedReport(req.Text) {
		reportStatus, reportErr = timerRunStatusFailed, req.Text
	}
	sp.settleTimerRunForWorkerLocked(name, req.Re, reportStatus, req.Text, reportErr, updated.ReportAt)
	return receipt, false, nil
}
