package duomu

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sseHeartbeatInterval = 10 * time.Second
	sseHeartbeatHeader   = "X-Duomu-Heartbeat"
)

type AgentView struct {
	PaneID          string     `json:"pane_id"`
	WorkspaceID     string     `json:"workspace_id"`
	WorkspaceLabel  string     `json:"workspace_label"`
	WorkspaceNumber *int       `json:"workspace_number,omitempty"`
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	QuietAsk        bool       `json:"quiet_ask,omitempty"`
	AskMuted        bool       `json:"ask_muted,omitempty"`
	AskSig          string     `json:"ask_sig,omitempty"`
	Cwd             string     `json:"cwd"`
	ProjectPath     string     `json:"project_path,omitempty"`
	WorkDir         string     `json:"work_dir,omitempty"` // the checkout its transcript last worked in
	Title           string     `json:"title"`
	Topic           string     `json:"topic,omitempty"`   // the session's own title
	Session         string     `json:"session,omitempty"` // id to resume it by
	Gen             string     `json:"gen,omitempty"`     // foreground process group (pane_guard.go)
	IsAgent         bool       `json:"is_agent"`
	IsRouter        bool       `json:"is_router"`
	WorkerShell     bool       `json:"worker_shell,omitempty"` // a running worker's shell pane while its agent starts (ended leftovers stay visible)
	Machine         string              `json:"machine"`
	Run             *[2]string          `json:"run,omitempty"` // model, effort: its latest reply's, else what Duomu started it with
	PendingSwitch   *pendingModelSwitch `json:"pending_switch,omitempty"`
	SwitchFailure   *modelSwitchFailure `json:"switch_failure,omitempty"`
	Context         *ctxUsage           `json:"context,omitempty"`
	DoneSince       time.Time  `json:"done_since,omitzero"` // when the current unread "done" round finished
	HumanAt         time.Time  `json:"human_at,omitzero"`   // the human's last message in it, else its start
	StartedAt       time.Time  `json:"started_at,omitzero"` // stable start time (e.g. worker creation)
	Archived        bool       `json:"archived,omitempty"`  // its agent's own archive has it (archived.go)
	Scheduled       bool       `json:"scheduled,omitempty"` // has an active scheduled task / automation
	Pinned          bool       `json:"pinned,omitempty"`    // pinned in its agent's own sidebar
	Fresh           bool       `json:"fresh,omitempty"`     // user-created new session with nothing sent in it yet (seen.go)

	Git *sessionGit `json:"git,omitempty"`
}

type PaneState struct {
	OK       bool                  `json:"ok"`
	Error    string                `json:"error,omitempty"`
	Agents   []AgentView           `json:"agents"`
	Shells   []AgentView           `json:"shells"`
	Machines []Machine             `json:"machines"`
	Upgrade  *FleetUpgradeSnapshot `json:"upgrade,omitempty"`

	// titleVersions pairs session metadata with its successful refresh. It is
	// local watch metadata, not part of the state API.
	titleVersions map[string]uint64
}

func (s *Server) state(ctx context.Context) PaneState {
	ctx, cancel := context.WithTimeout(withCachedLists(ctx), 5*time.Second)
	defer cancel()
	now := s.restartNow()
	upgradeSnap := s.upgradeSnapshot()
	machines := s.stateMachines(now)
	ws, err := s.herdr.Workspaces(ctx)
	if err != nil {
		return PaneState{Error: err.Error(), Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, Upgrade: upgradeSnap}
	}
	panes, answered, sampledAt, sampleVer, passEpoch, err := s.herdr.panesSnapshotTimed(ctx)
	if err != nil {
		return PaneState{Error: err.Error(), Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, Upgrade: upgradeSnap}
	}
	agents, agentVer, _ := s.herdr.AgentsSnapshot(ctx)

	labels := map[string]string{}
	order := map[string]int{}
	for _, w := range ws {
		labels[w.ID] = w.Label
		order[w.ID] = w.Number
	}
	names := map[string]string{}
	agentsByPane := map[string]Agent{}
	var routerPane string
	var router, machine, routerDir string
	if s.sup != nil {
		router = s.sup.routerAgent()
		machine = s.sup.routerOn()
		routerDir = s.sup.routerCwd(machine)
	}
	for _, a := range agents {
		agentsByPane[a.PaneID] = a
		names[a.PaneID] = deref(a.Name)
		if s.sup != nil {
			if s.herdr.isRouterAgent(a, router, machine, routerDir) {
				routerPane = a.PaneID
			}
		} else if names[a.PaneID] == routerName {
			routerPane = a.PaneID
		}
	}

	st := PaneState{OK: true, Agents: []AgentView{}, Shells: []AgentView{}, Machines: machines, Upgrade: upgradeSnap}
	topics := map[string]map[string]paneSession{}
	st.titleVersions = map[string]uint64{}
	titleFetched := map[string]time.Time{}
	topics[""], st.titleVersions[""], titleFetched[""] = s.titlesForVersionAt("", ctx)
	for _, m := range machines {
		if !m.Local && m.Online {
			topics[m.ID], st.titleVersions[m.ID], titleFetched[m.ID] = s.titlesForVersionAt(m.ID, ctx)
		}
	}
	s.seen.attachDB(s.supDB())
	projectPathsByMachine := map[string]projectPaths{}
	gitByMachine := map[string]sessionGitDirs{}
	machinesByID := map[string]Machine{}
	for _, m := range machines {
		projectPathsByMachine[m.ID] = cachedProjectPaths(m.ID)
		gitByMachine[m.ID] = cachedSessionGit(m.ID)
		machinesByID[m.ID] = m
	}
	for _, p := range panes {
		cwd := p.workingDir()
		v := AgentView{
			PaneID: p.ID, WorkspaceID: p.WorkspaceID, WorkspaceLabel: labels[p.WorkspaceID],
			Kind: deref(p.Agent), Status: p.AgentStatus, Cwd: cwd, Title: deref(p.Title),
			Name: names[p.ID], IsAgent: p.Agent != nil, IsRouter: p.ID == routerPane && p.Agent != nil,
		}
		if num, ok := order[p.WorkspaceID]; ok {
			n := num
			v.WorkspaceNumber = &n
		}
		var local string
		local, v.Machine = split(p.ID)
		v.ProjectPath = projectPathsByMachine[v.Machine][cwd]
		v.Git = gitByMachine[v.Machine][cwd]
		var activityAt, activityFetchedAt time.Time
		var activityPending bool
		if v.IsAgent {
			ps := topics[v.Machine][local]
			if ps.WorkDir != "" {
				// The checkout it works in decides the branch; its repository,
				// shared by every worktree, decides the project.
				v.WorkDir, v.ProjectPath = ps.WorkDir, ps.WorkRepo
				v.Git = gitByMachine[v.Machine][ps.WorkDir] // nil until that checkout is read
			}
			v.Topic, v.Session, v.Context, v.HumanAt, v.Archived, v.Scheduled, v.Pinned = ps.Title, ps.Session, ps.Context, ps.HumanAt, ps.Archived, ps.Scheduled, ps.Pinned
			m := machinesByID[v.Machine]
			// The node may have attached since Machines() was sampled.
			activityPending = v.Machine != "" && (titleFetched[v.Machine].Before(m.Since) ||
				sampleVer[v.Machine].Epoch > m.epoch || agentVer[v.Machine].Epoch > m.epoch)
			if !activityPending {
				activityAt = ps.ActivityAt
				activityFetchedAt = titleFetched[v.Machine]
			}
			v.Gen = ps.Gen
			// Read local PendingSwitch BEFORE RunWithSwitch (reverse of writer
			// order: RememberRunSwitch -> clearPendingSwitch) so state() can
			// never publish a torn frame with old Run and nil PendingSwitch.
			if v.Machine == "" {
				v.PendingSwitch, v.SwitchFailure = s.pendingSwitchState(local)
			} else {
				v.PendingSwitch = ps.PendingSwitch
				// The cached node metadata can outlive the failure notification.
				if ps.SwitchFailure.activeAt(time.Now()) {
					v.SwitchFailure = ps.SwitchFailure
				}
			}
			v.Run = ps.Run // started or switched on that machine's own node
			runAt := [2]time.Time{ps.RunModelAt, ps.RunEffortAt}
			if run, swAt, ok := s.herdr.RunWithSwitch(p.ID); ok {
				if v.Machine == "" {
					merged := *run
					v.Run = &merged
					runAt = swAt
				} else {
					var merged [2]string
					var mergedAt [2]time.Time
					for i := 0; i < 2; i++ {
						if ps.Run != nil && !runAt[i].IsZero() && !swAt[i].After(runAt[i]) {
							// Remote node executed a newer explicit in-session switch
							// for this field on a hub-launched pane.
							merged[i] = ps.Run[i]
							mergedAt[i] = runAt[i]
						} else if i == 1 && v.Kind == "claude" && ps.Run != nil && ps.Run[1] != "" && swAt[1].IsZero() {
							// An older node without run_effort_at can still report a Claude effort switch.
							merged[1] = ps.Run[1]
						} else {
							merged[i] = run[i]
							mergedAt[i] = swAt[i]
						}
					}
					v.Run = &merged
					runAt = mergedAt
				}
			}
			if ps.Ran != nil {
				// Merge model and effort independently with per-field switch
				// timestamps so a Claude effort-only switch never overwrites a
				// transcript-reported model with the stale launch model.
				var out [2]string
				modelSwitchWins := !runAt[0].IsZero() && v.Run != nil && v.Run[0] != "" && (ps.RanAt.IsZero() || !ps.RanAt.After(runAt[0]))
				if modelSwitchWins {
					out[0] = v.Run[0]
				} else if ps.Ran[0] != "" {
					out[0] = ps.Ran[0]
				} else if v.Run != nil {
					out[0] = v.Run[0]
				}
				ranEffortAt := ps.RanEffortAt
				if ranEffortAt.IsZero() && ps.Ran[1] != "" {
					ranEffortAt = ps.RanAt
				}
				effortSwitchWins := !runAt[1].IsZero() && v.Run != nil && (ranEffortAt.IsZero() || !ranEffortAt.After(runAt[1]))
				if effortSwitchWins {
					out[1] = v.Run[1]
					if out[1] == "" && v.Kind != "codex" {
						out[1] = ps.Ran[1]
					}
				} else if ps.Ran[1] != "" {
					out[1] = ps.Ran[1]
				} else if v.Run != nil {
					out[1] = v.Run[1]
				}
				v.Run = &out
			}
		}
		if v.IsRouter || s.isWorkbenchRouterDir(cwd) || v.Machine == machine && s.herdr.samePath(machine, cwd, routerDir) {
			// A native title can be generated from the last prompt, including a
			// browser-private question. The shared state uses the existing label.
			v.Title, v.Topic = "Duomu", ""
		}
		if v.Name == "" {
			v.Name = v.WorkspaceLabel
		}
		if v.IsAgent {
			ag, hasAgent := agentsByPane[p.ID]
			round := seenRound{
				Session:           v.Session,
				CompletionSeq:     ag.CompletionSeq,
				HasAgent:          hasAgent,
				AgentVer:          agentVer[v.Machine],
				ActivityAt:        activityAt,
				ActivityPending:   activityPending,
				ActivityFetchedAt: activityFetchedAt,
			}
			if round.Session == "" && ag.Session != nil && !strings.ContainsAny(ag.Session.Value, "/") {
				round.Session = ag.Session.Value
			}
			v.Status, v.DoneSince = s.seen.observeAt(p.ID, v.Status, round, sampleVer[v.Machine])
			if activity := s.paneActivity(p.ID, v.Kind, v.Status); activity != "" {
				v.Status = activity
				v.DoneSince = time.Time{}
			}
			v.Fresh = !v.IsRouter && s.seen.fresh(p.ID, v.Status, v.Context != nil)
			st.Agents = append(st.Agents, v)
		} else {
			v.Status = "shell"
			st.Shells = append(st.Shells, v)
		}
	}
	less := func(list []AgentView) func(i, j int) bool {
		return func(i, j int) bool {
			if list[i].Machine != list[j].Machine {
				return list[i].Machine < list[j].Machine
			}
			if order[list[i].WorkspaceID] != order[list[j].WorkspaceID] {
				return order[list[i].WorkspaceID] < order[list[j].WorkspaceID]
			}
			return list[i].PaneID < list[j].PaneID
		}
	}
	alive := map[string]bool{}
	for _, p := range panes { // shells too: an agent may not show as one yet
		alive[p.ID] = true
	}
	online := map[string]bool{"": true}
	for _, m := range machines {
		online[m.ID] = m.Local || m.Online
	}
	fresh := s.seen.finishSyncSampled(alive, answered, sampledAt, sampleVer, passEpoch, online)
	if sp := s.sup; sp != nil {
		// Inspect live terminal approval fingerprints for currently muted
		// blocked panes outside sp.mu so ordinary external sessions (which have
		// no Entry.Ask) and workers whose screen changed before workerSettled
		// both detect new approvals immediately and fail open if unreadable.
		var mutedBlockedPanes []string
		if s.herdr != nil {
			sp.mu.Lock()
			if len(sp.st.MutedAsks) > 0 {
				for _, a := range st.Agents {
					if a.Status == "blocked" {
						if _, muted := sp.st.MutedAsks[a.PaneID]; muted {
							mutedBlockedPanes = append(mutedBlockedPanes, a.PaneID)
						}
					}
				}
			}
			sp.mu.Unlock()
		}
		var liveSigs map[string]string
		var liveChecked map[string]bool
		if len(mutedBlockedPanes) > 0 {
			liveSigs = s.probeLiveApprovalSigs(ctx, mutedBlockedPanes, stateAskProbeBudget)
			liveChecked = make(map[string]bool, len(mutedBlockedPanes))
			for _, pane := range mutedBlockedPanes {
				liveChecked[pane] = true
			}
		}

		sp.mu.Lock()
		workersByPane := make(map[string]*Worker, len(sp.st.Workers))
		workersByWS := make(map[string]*Worker, len(sp.st.Workers))
		for _, w := range sp.st.Workers {
			if w == nil || w.Ended {
				continue
			}
			if w.PaneID != "" {
				workersByPane[w.PaneID] = w
			}
			if w.WorkspaceID != "" {
				workersByWS[w.WorkspaceID] = w
			}
		}
		blockedSigs := make(map[string]string)
		for i, a := range st.Agents {
			w := workersByPane[a.PaneID]
			if w != nil {
				if st.Agents[i].StartedAt.IsZero() && !w.CreatedAt.IsZero() {
					st.Agents[i].StartedAt = w.CreatedAt
				}
				if a.Status == "blocked" {
					st.Agents[i].QuietAsk = sp.workerAskQuietLocked(w)
				}
			}
			if a.Status == "blocked" {
				var sig string
				if liveChecked[a.PaneID] {
					sig = liveSigs[a.PaneID]
				} else {
					sig = sp.currentAskSigLocked(a.PaneID)
				}
				blockedSigs[a.PaneID] = sig
				st.Agents[i].AskSig = sig
				if !st.Agents[i].QuietAsk {
					st.Agents[i].AskMuted = sp.isAskMutedLocked(a.PaneID, sig)
				}
			}
		}
		for i := range st.Shells {
			if isWorkerShellLocked(st.Shells[i], sp.st.Workers, workersByPane, workersByWS) {
				st.Shells[i].WorkerShell = true
			}
		}
		sp.pruneMutedAsksLocked(blockedSigs, fresh)
		sp.mu.Unlock()
	}
	for i := range st.Agents {
		if st.Agents[i].StartedAt.IsZero() {
			st.Agents[i].StartedAt = s.seen.firstSeen(st.Agents[i].PaneID)
		}
	}
	s.herdr.pruneRuns(alive, func(m string) bool { return fresh[m] })
	sort.SliceStable(st.Agents, less(st.Agents))
	sort.SliceStable(st.Shells, less(st.Shells))
	return st
}

// isWorkerShellLocked: a running worker's pane is a plain shell while its agent
// starts, before workspace.create has even returned its IDs. An ended worker's
// leftover shell stays visible: finishLaunchCleanup closes it, and one it could
// not prove idle needs a human to look at it rather than being hidden.
func isWorkerShellLocked(sh AgentView, workers, byPane, byWS map[string]*Worker) bool {
	if sh.PaneID != "" && byPane[sh.PaneID] != nil {
		return true
	}
	if sh.WorkspaceID != "" && byWS[sh.WorkspaceID] != nil {
		return true
	}
	w := workers[sh.WorkspaceLabel]
	return sh.WorkspaceLabel != "" && w != nil && w.launching && !w.Ended && w.Machine == sh.Machine
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.state(r.Context()))
}

// streamState pushes the herdr session state and the super-agent view over one
// SSE connection. Browsers allow ~6 HTTP/1.1 connections per origin, so every
// stream a tab opens counts.
func (s *Server) streamState(w http.ResponseWriter, r *http.Request) {
	setDualHeader(w.Header(), sseHeartbeatHeader, strconv.Itoa(int(sseHeartbeatInterval/time.Second)))
	sse, ok := newSSE(w)
	if !ok {
		return
	}
	restartCh, alreadyRestarting, restartReason, restartGrace := s.restartNotify()
	if alreadyRestarting {
		_ = sse.sendRestarting(restartReason, restartGrace)
		return
	}
	var ch chan struct{}
	if s.sup != nil {
		c, done := s.sup.subscribe()
		defer done()
		ch = c
	}
	ctx, cancel := context.WithCancel(r.Context())
	wantSummary := r.URL.Query().Get("workers") == "summary"
	allWorkers := r.URL.Query().Get("workers") == "all"
	omitEntries := r.URL.Query().Get("entries") == "0"
	patches := r.URL.Query().Get("patch") == "1"
	var superPatcher, statePatcher ssePatcher
	var lastState, lastSuper, lastLifecycle, lastTasks, lastActivityLogs, lastBookmarks, lastTimers, lastInbox []byte
	listsChanged, stopLists := s.herdr.listsUpdates()
	defer stopLists()
	tick := time.NewTicker(1 * time.Second)
	defer tick.Stop()
	beat := time.NewTicker(sseHeartbeatInterval)
	defer beat.Stop()

	stateReq := make(chan struct{}, 1)
	stateRes := make(chan PaneState, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stateReq:
				st := s.state(ctx)
				select {
				case stateRes <- st:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()

	requestState := func() {
		select {
		case stateReq <- struct{}{}:
		default:
		}
	}
	superKey := superFrameKey{
		omitEntries: omitEntries,
		wantSummary: wantSummary,
		allWorkers:  allWorkers,
	}
	sendSuper := func() error {
		if s.sup == nil {
			return nil
		}
		data, err := s.sharedSuperJSON(ctx, superKey)
		if err != nil {
			return err
		}
		if patches {
			err = sse.sendPatched("super", data, &superPatcher)
		} else {
			_, err = sse.sendChangedRaw("super", data, &lastSuper)
		}
		if err != nil {
			return err
		}
		if _, err := sse.sendChangedJSON("tasks-version", s.tasksDigest(), &lastTasks); err != nil {
			return err
		}
		if _, err := sse.sendChangedJSON("activity-logs", s.activityLogsVersion.Load(), &lastActivityLogs); err != nil {
			return err
		}
		if _, err := sse.sendChangedJSON("bookmarks-version", s.bookmarksVer(), &lastBookmarks); err != nil {
			return err
		}
		if _, err := sse.sendChangedJSON("timers-version", s.timersDigest(), &lastTimers); err != nil {
			return err
		}
		if _, err := sse.sendChangedJSON("inbox-version", s.inboxVersion(), &lastInbox); err != nil {
			return err
		}
		return nil
	}
	sendState := func(st PaneState) error {
		if patches {
			if data, err := json.Marshal(st); err == nil {
				return sse.sendPatched("state", data, &statePatcher)
			}
		}
		_, err := sse.sendChangedJSON("state", st, &lastState)
		return err
	}
	sendLifecycle := func() error {
		_, err := sse.sendChangedJSON("session-lifecycle", s.lifecycleVersion.Load(), &lastLifecycle)
		return err
	}

	// Duomu's chat/decisions first: it is quick, and a message or dismiss
	// should show before the slower look across every computer's sessions.
	if err := sendSuper(); err != nil {
		return
	}
	if err := sendLifecycle(); err != nil {
		return
	}
	requestState()
	for {
		select {
		case <-ctx.Done():
			return
		case <-restartCh:
			reason, remGrace := s.restartInfo()
			_ = sse.sendRestarting(reason, remGrace)
			return
		case <-beat.C:
			// A named event rather than an SSE comment so the browser's
			// EventSource actually observes the heartbeat on an idle stream.
			if err := sse.ping(); err != nil {
				return
			}
		case <-ch:
			if err := sendSuper(); err != nil {
				return
			}
		case st := <-stateRes:
			if err := sendLifecycle(); err != nil {
				return
			}
			if err := sendState(st); err != nil {
				return
			}
		case <-listsChanged:
			if err := sendSuper(); err != nil {
				return
			}
			if err := sendLifecycle(); err != nil {
				return
			}
			requestState()
		case <-tick.C:
			if err := sendSuper(); err != nil {
				return
			}
			if err := sendLifecycle(); err != nil {
				return
			}
			requestState()
		}
	}
}

// tasksDigest combines the in-memory tasksVersion/goalsVersion counters with a
// 500ms shared stat digest of memory/tasks, memory/tasks/done, and the goal
// files (okr.md, okr-done.md) so SSE clients observe both API mutations (<500ms)
// and direct disk edits (~1s) without re-reading file bodies on every tick.
// Tasks and goals digests are separated by "|" so unrelated task changes do not
// trigger goal re-reads and vice versa.
func (s *Server) tasksDigest() string {
	s.tasksDigestMu.Lock()
	defer s.tasksDigestMu.Unlock()
	ver := s.tasksVersion.Load()
	gver := s.goalsVersion.Load()
	now := time.Now()
	if s.tasksDigestVal != "" && s.tasksDigestVer == ver && s.tasksDigestGoalsVer == gver && now.Sub(s.tasksDigestAt) < 500*time.Millisecond {
		return s.tasksDigestVal
	}
	h := fnv.New64a()
	memDir := s.sup.memDir()
	base := filepath.Join(memDir, "tasks")
	var buf [8]byte
	openNames := map[string]struct{}{}
	doneNames := map[string]struct{}{}
	for _, sub := range []string{"", "done"} {
		dir := base
		if sub != "" {
			dir = filepath.Join(base, sub)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if info.Mode().IsRegular() {
				if sub == "" {
					openNames[e.Name()] = struct{}{}
				} else {
					doneNames[e.Name()] = struct{}{}
				}
			}
			_, _ = h.Write([]byte(sub))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(e.Name()))
			_, _ = h.Write([]byte{0})
			binary.LittleEndian.PutUint64(buf[:], uint64(info.Size()))
			_, _ = h.Write(buf[:])
			binary.LittleEndian.PutUint64(buf[:], uint64(info.ModTime().UnixNano()))
			_, _ = h.Write(buf[:])
		}
	}
	gh := fnv.New64a()
	for _, name := range []string{goalsFile, goalsDoneFile} {
		info, err := os.Lstat(filepath.Join(memDir, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		_, _ = gh.Write([]byte(name))
		_, _ = gh.Write([]byte{0})
		binary.LittleEndian.PutUint64(buf[:], uint64(info.Size()))
		_, _ = gh.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(info.ModTime().UnixNano()))
		_, _ = gh.Write(buf[:])
	}
	s.sup.markArchivedFromDir(openNames, doneNames, now)
	val := fmt.Sprintf("%d:%016x|%d:%016x", ver, h.Sum64(), gver, gh.Sum64())
	s.tasksDigestVer = ver
	s.tasksDigestGoalsVer = gver
	s.tasksDigestAt = now
	s.tasksDigestVal = val
	return val
}

const (
	sharedSuperFrameTTL     = 800 * time.Millisecond
	sharedSuperBuildTimeout = 5 * time.Second
)

type superFrameKey struct {
	omitEntries bool
	wantSummary bool
	allWorkers  bool
}

type superFrameGen struct {
	snapshotSeq uint64
	listsVer    uint64
	wbOn        bool
}

type superFrameFlight struct {
	gen  superFrameGen
	done chan struct{}
	data []byte
	err  error
}

type superFrameEntry struct {
	gen      superFrameGen
	data     []byte
	builtAt  time.Time
	inflight *superFrameFlight
}

func (s *Server) sharedSuperJSON(ctx context.Context, key superFrameKey) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !key.omitEntries {
		s.sup.refreshRouterView()
	}
	gen := superFrameGen{
		snapshotSeq: s.sup.snapshotSeq.Load(),
		listsVer:    s.herdr.listsVersion(),
		wbOn:        s.workbenchOn(),
	}
	now := time.Now()
	retried := false

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.superFrameMu.Lock()
		ensureMap(&s.superFrames)
		entry := s.superFrames[key]
		if entry == nil {
			entry = &superFrameEntry{}
			s.superFrames[key] = entry
		}
		if entry.data != nil && entry.gen == gen && now.Sub(entry.builtAt) < sharedSuperFrameTTL {
			data := entry.data
			s.superFrameMu.Unlock()
			return data, nil
		}
		if entry.inflight != nil && entry.inflight.gen == gen {
			flight := entry.inflight
			s.superFrameMu.Unlock()
			select {
			case <-flight.done:
				if flight.err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if !retried {
						retried = true
						continue
					}
					return nil, flight.err
				}
				return flight.data, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		flight := &superFrameFlight{gen: gen, done: make(chan struct{})}
		entry.inflight = flight
		s.superFrameMu.Unlock()

		// Build on a server-level bounded context so one SSE client canceling
		// never degrades or poisons shared state for concurrent live clients.
		go func() {
			baseCtx, buildCancel := context.WithTimeout(context.Background(), sharedSuperBuildTimeout)
			defer buildCancel()
			var degraded atomic.Bool
			buildCtx := withSnapshotDegradedTracker(baseCtx, &degraded)
			if sup := s.currentSuper(); sup != nil {
				defer context.AfterFunc(sup.lifetime(), buildCancel)()
			}

			var payload any
			if key.omitEntries {
				compact := s.superCompactStateCtx(buildCtx, key.allWorkers)
				if key.wantSummary {
					compact = s.summarizeCompact(compact)
				}
				payload = compact
			} else {
				view := s.superStateSnapshotCtx(buildCtx, false, key.allWorkers, nil)
				var summarized []workerSummary
				if key.wantSummary {
					s.enrichEndedWorkerIndex(view.EndedWorkerIndex)
					summarized = s.workerSummaries(view.Workers)
				}
				payload = view.wireView(key.wantSummary, summarized)
			}
			data, err := json.Marshal(payload)
			if err != nil {
				data = nil
			}
			buildErr := err
			if buildErr == nil {
				buildErr = buildCtx.Err()
			}
			s.superFrameBuilt.Add(1)
			flight.data = data
			flight.err = buildErr

			builtAt := time.Now()
			s.superFrameMu.Lock()
			if buildErr == nil && !degraded.Load() && data != nil &&
				gen.snapshotSeq >= entry.gen.snapshotSeq && gen.listsVer >= entry.gen.listsVer {
				entry.gen = gen
				entry.data = data
				entry.builtAt = builtAt
			}
			if entry.inflight == flight {
				entry.inflight = nil
			}
			close(flight.done)
			s.superFrameMu.Unlock()
		}()

		select {
		case <-flight.done:
			if flight.err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, flight.err
			}
			return flight.data, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// timersDigest returns a compact hash of the visible timer list so SSE clients
// refresh open timer views when CLI, another tab, or a tick mutates any timer
// even when the main super snapshot payload did not change.
func (s *Server) timersDigest() string {
	if s.sup == nil {
		return "0"
	}
	seq := s.sup.snapshotSeq.Load()
	now := time.Now()
	s.timersDigestMu.Lock()
	if s.timersDigestVal != "" && s.timersDigestSeq == seq && now.Sub(s.timersDigestAt) < sharedSuperFrameTTL {
		val := s.timersDigestVal
		s.timersDigestMu.Unlock()
		return val
	}
	s.timersDigestMu.Unlock()

	sp := s.sup
	sp.mu.Lock()
	ts := sortedTimers(sp.st.Timers)
	h := fnv.New64a()
	var buf [8]byte
	writeStr := func(v string) {
		_, _ = h.Write([]byte(v))
		_, _ = h.Write([]byte{0})
	}
	writeTime := func(tm time.Time) {
		var ns uint64
		if !tm.IsZero() {
			ns = uint64(tm.UnixNano())
		}
		binary.LittleEndian.PutUint64(buf[:], ns)
		_, _ = h.Write(buf[:])
	}
	for _, t := range ts {
		writeStr(t.ID)
		writeStr(t.Spec)
		writeStr(t.Title)
		writeStr(t.Text)
		writeStr(t.Thread)
		writeStr(t.Target)
		writeStr(t.Owner)
		writeStr(t.Timezone)
		var flags byte
		if t.Enabled {
			flags |= 1
		}
		if t.Paused {
			flags |= 2
		}
		_, _ = h.Write([]byte{flags})
		writeTime(t.NextRun)
		if t.PausedAt != nil {
			writeTime(*t.PausedAt)
		} else {
			writeTime(time.Time{})
		}
		if t.LastRun != nil {
			writeTime(*t.LastRun)
		} else {
			writeTime(time.Time{})
		}
	}
	sp.mu.Unlock()
	val := fmt.Sprintf("%d:%016x", len(ts), h.Sum64())
	s.timersDigestMu.Lock()
	s.timersDigestSeq = seq
	s.timersDigestAt = now
	s.timersDigestVal = val
	s.timersDigestMu.Unlock()
	return val
}
