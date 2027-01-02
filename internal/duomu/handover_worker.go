package duomu

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

// switchHandoverWorker stops the old Duomu-managed worker through Super and
// spawns a replacement worker under the same name and thread, preserving the
// report/subscription loop. The new worker gets the bounded brief as its task
// and never resumes the native conversation.
func (s *Server) switchHandoverWorker(ctx context.Context, src *agentSwitchSource, req agentSwitchRequest, targetMachine, targetCwd, prompt string, brief handoverBrief) (int, map[string]any, *handoverError) {
	sp := s.currentSuper()
	if sp == nil || src.worker == nil {
		return 500, nil, handoverErr(500, "super_unavailable", "worker 调度不可用")
	}
	name := src.worker.Name

	sp.mu.Lock()
	old := sp.st.Workers[name]
	thread, topic, by, larkTrigger := mainThread, "", "", ""
	var subscriptions []string
	if old != nil {
		thread = old.Thread
		topic, by, larkTrigger = old.Topic, old.CreatedBy, old.LarkRequestTrigger
		for _, th := range sp.st.Threads {
			if slices.Contains(th.Subscribers, name) {
				subscriptions = append(subscriptions, th.ID)
			}
		}
	}
	slices.Sort(subscriptions)
	sp.mu.Unlock()

	if old != nil && !old.Stopped {
		if err := s.stopWorkerWithReason(ctx, name, true, time.Time{}, workerStopReasonHandover); err != nil {
			switch {
			case errors.Is(err, errUnknownWorker):
				// Already gone: fall through to a fresh spawn.
			case errors.Is(err, errWorkerStopping):
				return 409, nil, handoverErr(409, handoverCodeInProgress, "这个 worker 正在停止，请稍候再交接")
			default:
				return 502, nil, handoverErr(502, "worker_stop_failed", "停止旧 worker 失败："+err.Error())
			}
		}
	}

	var aliasPtr *string
	if req.Alias != "" {
		a := req.Alias
		aliasPtr = &a
	}
	nw, started, err := sp.Spawn(SpawnSpec{
		Kind: req.TargetKind, Cwd: targetCwd, Task: prompt, Thread: thread, Name: name,
		By: by, Machine: targetMachine, Model: req.Model, Effort: req.Effort,
		Alias: aliasPtr, SubscribeThreads: subscriptions, Topic: topic, LarkRequestTrigger: larkTrigger,
	})
	if err != nil {
		status := spawnErrorStatus(err)
		return status, nil, handoverErr(status, handoverCodeWorkerSpawnFailed,
			"新 worker 启动失败："+err.Error())
	}

	status, startErr := sp.waitWorkerStart(nw, started, workerStartResultWait)
	sp.mu.Lock()
	snap := cloneWorker(nw)
	sp.mu.Unlock()
	if startErr != nil {
		// A pane may already be published even though the first start failed;
		// surface 202 + pane_id so the browser navigates instead of retrying
		// and spawning a duplicate worker.
		if snap.PaneID != "" {
			return http.StatusAccepted, map[string]any{
				"ok":           true,
				"status":       http.StatusAccepted,
				"worker":       snap.Name,
				"worker_state": "start_failed",
				"pane_id":      snap.PaneID,
				"machine":      targetMachine,
				"source_kind":  req.SourceKind,
				"warning":      "新 worker 已创建，但启动未确认完成：" + startErr.Error(),
				"brief":        handoverBriefMeta(brief),
			}, nil
		}
		return http.StatusBadGateway, map[string]any{
			"error":       "新 worker 启动失败：" + startErr.Error(),
			"code":        "worker_start_failed",
			"error_code":  "worker_start_failed",
			"worker":      snap.Name,
			"machine":     targetMachine,
			"source_kind": req.SourceKind,
			"brief":       handoverBriefMeta(brief),
		}, nil
	}
	body := map[string]any{
		"ok":           true,
		"status":       http.StatusAccepted,
		"worker":       snap.Name,
		"worker_state": status,
		"pane_id":      snap.PaneID,
		"workspace_id": snap.WorkspaceID,
		"machine":      targetMachine,
		"thread":       snap.Thread,
		"cwd":          snap.Cwd,
		"source_kind":  req.SourceKind,
		"brief":        handoverBriefMeta(brief),
	}
	if snap.PaneID == "" {
		body["warning"] = "新 worker 正在启动，窗格出现后可直接跳转"
	}
	setHandoverContextWarning(body, brief)
	return http.StatusAccepted, body, nil
}
