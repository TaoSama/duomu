package duomu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------- workers

// superWorkerDetail returns one worker's full record. Default snapshots cap
// ended workers, so clients hydrate the omitted ones on demand here. The
// clone happens under sp.mu so concurrent tick mutations cannot race the
// response serialization.
func (s *Server) superWorkerDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sp := s.currentSuper()
	sp.mu.Lock()
	wk, ok := sp.st.Workers[name]
	if !ok {
		sp.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown worker " + name})
		return
	}
	snapshot := cloneWorker(wk)
	sp.mu.Unlock()
	writeJSON(w, 200, map[string]any{"worker": snapshot})
}

// spawnBody is what `duomu spawn` sends.
type spawnBody struct {
	Parent         string  `json:"parent"`
	Kind           string  `json:"kind"`
	Cwd            string  `json:"cwd"`
	Task           string  `json:"task"`
	Thread         string  `json:"thread"`
	Name           string  `json:"name"`
	By             string  `json:"by"`
	Machine        *string `json:"machine"`
	Model          string  `json:"model"`
	Effort         string  `json:"effort"`
	Alias          *string `json:"alias"` // absent: the default; "": none
	Subscribe      *bool   `json:"subscribe"`
	Resume         string  `json:"resume"` // a stopped worker to carry on from
	Re             *string `json:"re"`     // absent on resume: keep the original Feishu request
	Topic          string  `json:"topic"`
	Worktree       bool    `json:"worktree,omitempty"`
	WorktreeBranch string  `json:"worktree_branch,omitempty"`
}

// carryOver fills in what a resumed worker keeps from old, unless asked
// otherwise, and returns the conversation to open.
func (b *spawnBody) carryOver(old *Worker) (session string) {
	// Its own computer, directory, agent and alias: that is where the conversation is.
	b.Kind, b.Cwd = old.Kind, old.Cwd
	m := old.Machine
	b.Machine = &m
	if b.Alias == nil {
		b.Alias = old.Alias
	}
	if b.Name == "" {
		b.Name = old.Name
	}
	if b.Model == "" && b.Effort == "" {
		b.Model, b.Effort = old.Model, old.Effort
	}
	if b.Thread == "" {
		b.Thread = old.Thread
	}
	if b.Re == nil && old.LarkRequestTrigger != "" {
		b.Re = &old.LarkRequestTrigger
	}
	if b.Topic == "" {
		b.Topic = old.Topic
	}
	return old.Session
}

func (s *Server) superSpawn(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body spawnBody
	if !decode(w, r, &body) {
		return
	}
	owned, _ := s.ownerFeishuScope(r)
	if owned.OwnerRequest != "" {
		// Re brings the result back to the message being answered.
		body.By, body.Re, body.Thread, body.Subscribe = owned.Who, &owned.OwnerRequest, mainThread, nil
	}
	if body.Parent != "" {
		leaderHTTPError(w, http.StatusForbidden, "请在当前 Leader 会话内使用 --parent")
		return
	}
	specifiedRequest := body.Re != nil
	session := ""
	if body.Resume != "" {
		if body.Worktree || strings.TrimSpace(body.WorktreeBranch) != "" {
			spawnErr := launchError("configuration", errors.New("--worktree cannot be combined with --resume"))
			writeJSON(w, 400, launchErrorResponse(spawnErr.Error(), spawnErr, ""))
			return
		}
		old, err := curSup.resumeFrom(body.Resume)
		if err != nil {
			writeJSON(w, 400, launchErrorResponse(err.Error(), err, ""))
			return
		}
		if !curSup.ownerMayDispatch(owned, old) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": errOtherFeishuWorker})
			return
		}
		session = body.carryOver(old)
	}
	if strings.TrimSpace(body.Task) == "" {
		spawnErr := launchError("configuration", errors.New("task is required"))
		writeJSON(w, 400, launchErrorResponse(spawnErr.Error(), spawnErr, ""))
		return
	}
	if !modelNameRe.MatchString(body.Model) || !modelNameRe.MatchString(body.Effort) {
		spawnErr := launchError("configuration", errors.New("invalid model or effort"))
		writeJSON(w, 400, launchErrorResponse(spawnErr.Error(), spawnErr, ""))
		return
	}
	if body.Alias != nil && *body.Alias != "" && !aliasNameRe.MatchString(*body.Alias) {
		spawnErr := launchError("configuration", errors.New("invalid alias"))
		writeJSON(w, 400, launchErrorResponse(spawnErr.Error(), spawnErr, ""))
		return
	}
	if body.By == "" {
		body.By = routerName
	} else {
		body.By = normalizeWorkerCreatedBy(body.By)
	}
	if body.Thread == "" {
		body.Thread = mainThread
	}
	if !s.memberTurnMayUse(w, r, body.Thread) {
		return
	}
	// Workers subscribe to their own thread unless it is the shared main chat,
	// which always stays with the router.
	sub := body.Thread != mainThread
	if body.Subscribe != nil {
		sub = *body.Subscribe
	}
	var request string
	if body.Re != nil {
		request = strings.TrimPrefix(strings.TrimSpace(*body.Re), "#")
	}
	if specifiedRequest && strings.TrimSpace(*body.Re) != "" {
		sup := s.currentSuper()
		sup.mu.Lock()
		t, err := sup.deliveryTriggerLocked(request)
		valid := t != nil && isLarkSource(t.Source) && t.Ref != ""
		sup.mu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": "无法核对派发引用"})
			return
		}
		if !valid {
			spawnErr := launchError("configuration", fmt.Errorf("%s is not a Feishu request event", request))
			writeJSON(w, 400, launchErrorResponse(spawnErr.Error(), spawnErr, ""))
			return
		}
		if !s.memberTurnMayUse(w, r, t.effectiveExtThread()) { // its result goes there
			return
		}
	}
	machine := curSup.settings().WorkerMachine
	if session != "" {
		machine = *body.Machine // an id already
	} else if body.Machine != nil {
		machine = s.machineByName(*body.Machine)
	}
	spec := SpawnSpec{Kind: body.Kind, Cwd: body.Cwd, Thread: body.Thread, Name: body.Name, By: body.By,
		Machine: machine, Model: body.Model, Effort: body.Effort, Alias: body.Alias, Subscribe: sub, Resume: session, LarkRequestTrigger: request, Topic: body.Topic,
		ExplicitMachine: body.Machine != nil, Worktree: body.Worktree, WorktreeBranch: body.WorktreeBranch}
	curSup.resolveDefaultDispatchSpec(&spec)
	spec.Task = s.localizeUploads(r.Context(), spec.Machine, body.Task)
	actionScope := s.promiseActionScope(r)
	wk, started, err := curSup.Spawn(spec)
	if err != nil {
		writeJSON(w, spawnErrorStatus(err), launchErrorResponse(err.Error(), err, ""))
		return
	}
	// Most failures (the computer's herdr down, a bad directory) show in the
	// first seconds: say them now, so nobody hears "started" first.
	status, startErr := curSup.waitWorkerStart(wk, started, workerStartResultWait)
	sup := s.currentSuper()
	sup.mu.Lock()
	snap := cloneWorker(wk)
	sup.mu.Unlock()
	if startErr != nil {
		code := http.StatusBadGateway
		var invalid *unsupportedModelEffort
		if errors.As(startErr, &invalid) {
			code = http.StatusBadRequest
		}
		writeJSON(w, code, launchErrorResponse("worker "+snap.Name+" failed to start: "+startErr.Error(), startErr, snap.PaneID))
		return
	}
	curSup.recordPromiseAction(actionScope, promiseActionSpawn)
	res := map[string]any{"worker": snap.Name, "kind": snap.Kind, "status": status, "thread": snap.Thread, "cwd": snap.Cwd,
		"note": "its agent is starting; you will get a [collie] event when it reports, finishes, gets blocked or fails. Tell the human it is on its way, not that it is done"}
	if snap.CwdFallback != "" {
		res["cwd_fallback"] = snap.CwdFallback
	}
	if snap.WorktreeManaged {
		res["worktree_path"] = snap.WorktreePath
		res["worktree_branch"] = snap.WorktreeBranch
		res["worktree_repo"] = snap.WorktreeRepo
	}
	if body.Model != "" && snap.Alias != nil && *snap.Alias != "" {
		res["model_ignored"] = fmt.Sprintf("alias %s starts it with the alias's own model, so --model %s was ignored; spawn with --no-alias to pick a model", *snap.Alias, body.Model)
	}
	if body.Name != "" && snap.Name != cleanWorkerName(body.Name) {
		res["renamed"] = fmt.Sprintf("%q was taken, so this worker is %s: use that name to send to it, stop it or resume it", body.Name, snap.Name)
	}
	curSup.triggerRouterSync()
	writeJSON(w, 202, res)
}

func (s *Server) superSend(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body struct {
		To     string `json:"to"`
		Text   string `json:"text"`
		Thread string `json:"thread"`
		Task   string `json:"task"`
	}
	if !decode(w, r, &body) {
		return
	}
	sp := curSup
	sp.mu.Lock()
	wk := sp.st.Workers[body.To]
	if wk == nil || wk.Ended {
		sp.mu.Unlock()
		writeJSON(w, 404, map[string]any{"error": "no running worker named " + body.To})
		return
	}
	if wk.stopping {
		sp.mu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "worker " + body.To + " is stopping or hibernating; retry or resume once stopped"})
		return
	}
	origWk, origCreatedAt, origMachine := wk, wk.CreatedAt, wk.Machine
	sp.mu.Unlock()
	if owned, ok := s.ownerFeishuScope(r); ok {
		if !sp.ownerMayDispatch(owned, wk) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": errOtherFeishuWorker})
			return
		}
		body.Thread = ""
	}
	body.Text = s.localizeUploads(r.Context(), origMachine, body.Text)
	sp.mu.Lock()
	wk = sp.st.Workers[body.To]
	if wk == nil || wk.Ended {
		sp.mu.Unlock()
		writeJSON(w, 404, map[string]any{"error": "no running worker named " + body.To})
		return
	}
	if _, ok := sp.workerMatchesGenerationLocked(body.To, origWk, origCreatedAt); !ok || wk.Machine != origMachine {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "worker " + body.To + " was replaced while preparing delivery; retry"})
		return
	}
	if wk.stopping {
		sp.mu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "worker " + body.To + " is stopping or hibernating; retry or resume once stopped"})
		return
	}
	taskRef := ""
	if body.Task != "" {
		if !validTaskPath(body.Task) {
			sp.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": "task must be an open tasks/<slug>.md path"})
			return
		}
		task := sp.st.TaskFollowups[body.Task]
		if task == nil || !task.ClosedAt.IsZero() {
			sp.mu.Unlock()
			writeJSON(w, 404, map[string]any{"error": "no open task follow-up " + body.Task})
			return
		}
		taskRef = body.Task
	}
	if body.Thread == "" {
		body.Thread = wk.Thread
	}
	t, th := sp.prepareTriggerLocked("router", body.Thread, routerName, body.Text, "", body.To, taskRef)
	var e *Entry
	if body.Thread == mainThread {
		e = &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Ref: wk.Name, Tone: "send", At: t.At,
			Text: fmt.Sprintf("发给 %s：%s", wk.Name, clip(firstLine(body.Text), 120))}
		trackReceipt(e, t, wk.Name, wk.Machine)
	} else if taskRef != "" {
		// A task-bound nudge on the worker's own thread has no chat row, but
		// still needs the delivery state machine so the task panel can show
		// whether the nudge is queued, in flight or confirmed in session.
		t.Receipt = &deliveryReceipt{Target: wk.Name, Machine: wk.Machine}
	}
	err := sp.commitTriggerLocked(t, th, e, nil)
	if err == nil {
		sp.touchWorkerActivityLocked(wk.Name, t.At)
	}
	sp.mu.Unlock()
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	curSup.triggerRouterSync()
	writeJSON(w, 202, map[string]any{"trigger": t.ID, "note": "queued; delivered when the worker is free"})
}

func (s *Server) superReport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Worker    string `json:"worker"`
		Pane      string `json:"pane"`
		Text      string `json:"text"`
		Re        string `json:"re"`
		Outcome   string `json:"outcome"`
		RequestID string `json:"request_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	req := reportRequest{
		Protocol:  reportV1Protocol,
		RequestID: strings.TrimSpace(body.RequestID),
		Worker:    body.Worker,
		Text:      strings.TrimSpace(body.Text),
		Re:        body.Re,
		Outcome:   strings.TrimSpace(body.Outcome),
	}
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid || bc.Kind != "worker" {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "report authentication required"})
			return
		}
		if req.Worker != "" && req.Worker != bc.WorkerName {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": errReportWorkerMismatch.Error()})
			return
		}
		req.Worker = bc.WorkerName
		req.Principal = "worker:" + bc.InstanceID
	} else {
		master, device := s.identity(r)
		if req.keyed() {
			req.Principal = reportPrincipal(master, device)
			if req.Principal == "" {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "report authentication required"})
				return
			}
		}
		if device != nil && device.Kind == "machine" {
			req.AuthPrincipal = reportPrincipal(false, device)
		}
		if req.Worker == "" {
			req.Pane = body.Pane
			// A worker on another computer reports through that computer's token.
			if req.Pane != "" && device != nil && device.Kind == "machine" {
				req.Pane = join(req.Pane, device.ID)
			}
		}
	}
	receipt, replayed, err := s.currentSuper().submitReport(r.Context(), req)
	if err != nil {
		reportHTTPError(w, err)
		return
	}
	if receipt == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeJSON(w, http.StatusOK, receipt.response(replayed))
}

func (s *Server) superSubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Worker string `json:"worker"`
		Thread string `json:"thread"`
		Off    bool   `json:"off"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !body.Off && !s.memberTurnMayUse(w, r, body.Thread) {
		return
	}
	sp := s.currentSuper()
	owned, _ := s.ownerFeishuScope(r)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !body.Off && (owned.OwnerRequest != "" && isExternalOrDraftThread(body.Thread) || !sp.ownerMayDispatchLocked(owned, sp.st.Workers[body.Worker])) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": errOtherFeishuWorker})
		return
	}
	if sp.st.Workers[body.Worker] == nil || body.Thread == "" {
		writeJSON(w, 400, map[string]any{"error": "worker and thread are required"})
		return
	}
	if body.Thread == mainThread && !body.Off {
		writeJSON(w, 400, map[string]any{"error": "chat:main always routes to the router"})
		return
	}
	th := sp.threadLocked(body.Thread)
	if body.Off {
		sp.removeSubscriberLocked(th, body.Worker)
	} else {
		sp.subscribeWorkerLocked(th, body.Worker)
	}
	sp.changed()
	writeJSON(w, 200, map[string]any{"thread": th.ID, "subscribers": th.Subscribers})
}

func (s *Server) superStop(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Worker    string    `json:"worker"`
		Force     bool      `json:"force"`
		CreatedAt time.Time `json:"created_at"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.stopWorkerGeneration(r.Context(), body.Worker, body.Force, body.CreatedAt); err != nil {
		switch {
		case errors.Is(err, errUnknownWorker):
			writeJSON(w, 404, map[string]any{"error": err.Error()})
		case errors.Is(err, errWorkerStopping), errors.Is(err, errWorkerStopGeneration):
			writeJSON(w, 409, map[string]any{"error": err.Error()})
		case errors.Is(err, errSaveWorkerStop):
			queuedWriteError(w, err)
		default:
			fail(w, err)
		}
		return
	}
	s.currentSuper().triggerRouterSync()
	writeJSON(w, 200, map[string]any{"ok": true})
}

var (
	errUnknownWorker        = errors.New("unknown worker")
	errWorkerStopping       = errors.New("worker stop already in progress")
	errWorkerStopGeneration = errors.New("会话已变更，请刷新后重试")
	errSaveWorkerStop       = errors.New("save worker stop")
)

// stopWorker ends scheduling for a worker and reclaims its idle pane.
func (s *Server) stopWorker(ctx context.Context, name string) error {
	return s.stopWorkerForce(ctx, name, false)
}

// stopWorkerForce is stopWorker with force=true skipping the post-report
// drain window; every other stop guard (drafts, foreground work, identity)
// still applies.
func (s *Server) stopWorkerForce(ctx context.Context, name string, force bool) error {
	return s.stopWorkerGeneration(ctx, name, force, time.Time{})
}

type workerStopReason string

const (
	workerStopReasonManual   workerStopReason = "manual"
	workerStopReasonIdle     workerStopReason = "idle"
	workerStopReasonRetry    workerStopReason = "retry"
	workerStopReasonHandover workerStopReason = "handover"
)

func (s *Server) stopWorkerGeneration(ctx context.Context, name string, force bool, expectedCreatedAt time.Time) error {
	return s.stopWorkerWithReason(ctx, name, force, expectedCreatedAt, workerStopReasonManual)
}

func (s *Server) stopWorkerWithReason(ctx context.Context, name string, force bool, expectedCreatedAt time.Time, reason workerStopReason) error {
	if reason == "" {
		reason = workerStopReasonManual
	}
	notifyStoppedBeforeReply := reason == workerStopReasonManual
	preserveRetryEntries := reason == workerStopReasonRetry || reason == workerStopReasonIdle
	sp := s.currentSuper()
	sp.mu.Lock()
	wk := sp.st.Workers[name]
	if wk == nil {
		sp.mu.Unlock()
		return errUnknownWorker
	}
	if !expectedCreatedAt.IsZero() && !wk.CreatedAt.Equal(expectedCreatedAt) {
		sp.mu.Unlock()
		return errWorkerStopGeneration
	}
	if wk.stopping || (wk.Stopped && (wk.launching || wk.launchCleanupPending())) {
		sp.mu.Unlock()
		return errWorkerStopping
	}
	drain := sp.shouldDrainWorkerLocked(wk, force, time.Now(), defaultStopDrainTimings)
	createdAt := wk.CreatedAt
	drainPane := wk.PaneID
	if drain && drainPane != "" {
		// Wait outside the lock for the worker's closing reply before any Esc
		// interrupt or workspace close. The guarded stop below still runs in
		// full, so drafts and foreground work remain protected.
		sp.mu.Unlock()
		drainCtx, drainCancel := context.WithTimeout(ctx, defaultStopDrainTimings.maxWait+2*time.Second)
		s.waitForPostReportDrain(drainCtx, drainPane, defaultStopDrainTimings)
		drainCancel()
		sp.mu.Lock()
		wk = sp.st.Workers[name]
		if wk == nil {
			sp.mu.Unlock()
			return errUnknownWorker
		}
		// A same-name replacement spawned during the unlocked drain owns this
		// name now: leave its generation untouched and report idempotent success.
		if _, ok := sp.workerMatchesGenerationLocked(name, wk, createdAt); !ok {
			sp.mu.Unlock()
			return nil
		}
		// Only an in-flight stop is a conflict. A worker a concurrent stop
		// already finished (Stopped) is idempotent. A worker that exited on its
		// own while the drain ran (Ended but not yet Stopped) must still fall
		// through to the cleanup below: otherwise its Stopped flag, pane fields,
		// subscriptions and queued triggers would never be persisted.
		if wk.stopping {
			sp.mu.Unlock()
			return errWorkerStopping
		}
		if wk.Stopped {
			sp.mu.Unlock()
			return nil
		}
	}
	var tailText string
	var tailLines int
	if !wk.Stopped {
		if wk.launching && wk.PaneID == "" && wk.WorkspaceID == "" {
			// Nothing has been published yet: cancel launch and let the spawn
			// goroutine close any workspace created concurrently.
			sp.cancelWorkerSpawnLocked(wk)
		} else {
			for wk.PaneID != "" || wk.WorkspaceID != "" || (kinds[wk.Kind] == "codex" && wk.Session != "") {
				// Keep the worker and its pane address intact while the node
				// checks drafts, foreground activity, and session identity.
				wk.stopping = true
				old := *wk
				sp.mu.Unlock()
				// Capture the last screen without holding the global lock: this
				// is a local socket or cross-node RPC that can take seconds. A
				// failed capture never blocks an explicit stop (unlike idle GC).
				if tailText == "" && old.PaneID != "" {
					captured, capturedLines, captureErr := s.captureTerminalTail(ctx, old.PaneID)
					if captureErr != nil {
						log.Printf("stop worker %s: capture terminal tail: %v", name, captureErr)
					} else {
						tailText, tailLines = captured, capturedLines
					}
				}
				stop := s.stopWorkerSessionGuarded
				if reason == workerStopReasonRetry {
					stop = s.stopWorkerSessionForRetry
				}
				session, err := stop(ctx, old, func() bool {
					return sp.workerMatchesGeneration(name, wk, createdAt)
				})
				sp.mu.Lock()
				if _, ok := sp.workerMatchesGenerationLocked(name, wk, createdAt); !ok {
					wk.stopping = false
					sp.mu.Unlock()
					return nil
				}
				if err != nil {
					wk.stopping = false
					sp.mu.Unlock()
					return err
				}
				if wk.Session == "" && session != "" {
					sp.setWorkerSessionLocked(wk, session)
				}
				// A concurrent launch can publish its pane while cleanup is in flight.
				if wk.PaneID == old.PaneID && wk.WorkspaceID == old.WorkspaceID {
					break
				}
			}
			wk.stopping = false
			if wk.launching {
				sp.markWorkerPaneClosedByStopLocked(wk)
			}
		}
		var droppedConvTrigs []string
		if wk.Conv != "" && notifyStoppedBeforeReply && wk.ConvTrigger != "" && sp.isPendingExternalConvReplyLocked(wk, wk.ConvTrigger) {
			droppedConvTrigs = append(droppedConvTrigs, wk.ConvTrigger)
		}
		sp.failWorkerConvTurnLocked(wk, "专属助手已停止，请在 Duomu 查看会话")
		sp.invalidateBypassVerificationLocked(wk.PaneID)
		wk.markEnded(sp.now())
		wk.Stopped, wk.StopReason, wk.Status = true, reason, "gone"
		wk.PaneID, wk.WorkspaceID = "", ""
		if wk.ShellCleanup == shellCleanupPending {
			wk.ShellCleanup = shellCleanupDone
		}
		wk.Background, wk.BotAgentRetiring = nil, false
		prevFailed := wk.LastFailedTrigger
		wk.clearResume()
		if !preserveRetryEntries {
			sp.clearStoppedWorkerRetryEntriesLocked(wk, prevFailed)
		}
		wk.resumeSending = false
		delete(sp.noAgent, name)
		delete(sp.lastScreen, name)
		sp.clearWorkerCompactLocked(name)
		delete(sp.workerReportState, name)
		sp.clearWorkerHardeningStateLocked(name)
		sp.clearRouterSendFailSummaryLocked(name)
		for _, th := range sp.st.Threads {
			sp.removeSubscriberLocked(th, name)
		}
		if sp.workerContentSearchExcludedLocked(wk) {
			sp.markWorkerSearchExcludedLocked(wk)
		}
		for _, t := range sp.st.Triggers {
			if t.Status == "queued" && slices.Contains(t.Targets, name) && t.Deliveries[name].Pane == "" {
				t.cancelWorkerDelivery(name)
				if wk.Conv != "" && notifyStoppedBeforeReply && len(t.Targets) == 0 &&
					sp.isPendingExternalConvReplyLocked(wk, t.ID) && !slices.Contains(droppedConvTrigs, t.ID) {
					droppedConvTrigs = append(droppedConvTrigs, t.ID)
				}
				if t.Source == "timer" && len(t.Targets) == 0 {
					sp.settleTimerRunByTriggerLocked(t.ID, timerRunStatusFailed, timerRunWorkerStoppedSummary, timerRunWorkerStoppedSummary, "", sp.now())
				}
			}
		}
		for _, trigID := range droppedConvTrigs {
			sp.notifyConvErrorLocked(wk, trigID, sp.convStoppedBeforeReplyMsgLocked(wk))
		}
		sp.settleTimerRunForWorkerLocked(name, "", timerRunStatusFailed, timerRunWorkerStoppedSummary, timerRunWorkerStoppedSummary, sp.now())
		sp.addEntryLocked("event", wk.Thread, name+" 已停止", name, "info")
	}
	now := sp.now()
	if tailText != "" {
		if key, ok := terminalTailKey(wk.Machine, wk.Kind, wk.Session); ok {
			if err := s.saveTerminalTail(key, tailText, terminalTailReasonStopped, tailLines, now); err != nil {
				log.Printf("stop worker %s: save terminal tail: %v", name, err)
			}
		}
	}
	reclaimDue := sp.onWorkerEndedLocked(wk, now)
	err := sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: %w", errSaveWorkerStop, err)
	}
	if reclaimDue {
		sp.reclaimDueWorktrees(ctx, nil, now)
	}
	return nil
}

func (s *Server) superShow(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	id := r.PathValue("id")
	scope := s.resolveCallerScope(r, requestPane(r))
	curSup.flush() // a thread's listing reads the DB
	out, status := curSup.ShowForScope(r.Context(), id, idNum(r.URL.Query().Get("before")), scope)
	switch status {
	case http.StatusOK:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, out)
	case http.StatusForbidden:
		http.Error(w, "当前会话无权查看此事件或会话", http.StatusForbidden)
	default:
		http.Error(w, "nothing found for "+id+" (ids look like t12, a thread like chat:main, or a worker name)", http.StatusNotFound)
	}
}

func (s *Server) superList(w http.ResponseWriter, r *http.Request) {
	allowWatches := s.canAccessWatches(r)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, s.currentSuper().listWithOptions(allowWatches))
}

func (s *Server) superTriggers(w http.ResponseWriter, r *http.Request) {
	sp := s.currentSuper()
	sp.flush() // thread counts come from the DB
	sp.mu.Lock()
	ts := make([]*Trigger, 0, len(sp.st.Triggers))
	for _, tr := range sp.st.Triggers {
		// A held self @-mention wake is an internal, sub-second to seconds
		// coordination state; never surface it in the events timeline.
		if tr.Status == triggerStatusHeld || tr.ActivityOnly {
			continue
		}
		ts = append(ts, tr)
	}
	if len(ts) > 120 {
		ts = ts[len(ts)-120:]
	}
	out := make([]*Trigger, 0, len(ts))
	for i := len(ts) - 1; i >= 0; i-- {
		cp := cloneTrigger(ts[i])
		cp.Status = sp.triggerStatusLocked(ts[i])
		cp.Text = clip(cp.Text, 600)
		cp.LarkText = ""
		cp.LarkImages = nil
		cp.LarkFiles = nil
		cp.LarkMediaRefs = nil
		out = append(out, cp)
	}
	ths := make([]Thread, 0, len(sp.st.Threads))
	for _, th := range sp.st.Threads {
		cp := *th
		cp.Subscribers = append([]string(nil), th.Subscribers...)
		cp.Triggers = append([]string(nil), th.Triggers...)
		ths = append(ths, cp)
	}
	sp.mu.Unlock()
	sort.Slice(ths, func(i, j int) bool { return ths[i].LastAt.After(ths[j].LastAt) })
	if len(ths) > 40 {
		ths = ths[:40]
	}
	// Memory keeps only a thread's latest ids; the DB has them all.
	ids := make([]string, len(ths))
	for i, th := range ths {
		ids[i] = th.ID
	}
	counts, err := threadTriggerCounts(sp.db, ids)
	if err != nil {
		log.Printf("count thread triggers: %v", err)
		counts = map[string]int{}
	}
	result := map[string]any{"triggers": out, "threads": ths, "counts": counts}
	if master, device := s.identity(r); s.currentExt() != nil && (master || device != nil && device.Kind == "browser") {
		result["lark_threads"] = s.larkThreadSummaries(ths)
	}
	writeJSON(w, 200, result)
}

// superAnswer: the router answers a dialog a worker is stuck on, by choice
// number, label words or "esc". A surfaced decision also gets an answer event.
func (s *Server) superAnswer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Worker string `json:"worker"`
		Choice string `json:"choice"`
		Lang   string `json:"lang"`
	}
	if !decode(w, r, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	wk := sp.st.Workers[body.Worker]
	var pane string
	if wk != nil && !wk.Ended {
		pane = wk.PaneID
	}
	sp.mu.Unlock()
	if pane == "" {
		writeJSON(w, 404, map[string]any{"error": "no running worker " + body.Worker})
		return
	}
	label, err := sp.answerPane(r.Context(), pane, byCollie, dialogSelection{Choice: body.Choice, reportWorker: wk})
	var none noChoiceError
	switch {
	case errors.Is(err, errDialogNeedsHuman):
		writeDialogNeedsHumanLocalized(w, err, body.Lang)
		return
	case errors.Is(err, errNotAsking):
		writeJSON(w, 409, map[string]any{"error": body.Worker + " isn't showing a dialog now"})
		return
	case errors.As(err, &none):
		var list []string
		for i, c := range none.choices {
			list = append(list, fmt.Sprintf("%d. %s", i+1, c))
		}
		writeJSON(w, 400, map[string]any{"error": "no single choice matches " + strconv.Quote(body.Choice), "choices": list})
		return
	case err != nil:
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "picked": label})
}
