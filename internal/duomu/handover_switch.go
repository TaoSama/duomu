package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// Unified "switch Agent" handover: from a managed herdr pane, an external
// session or a history record, extract a bounded brief, stop the source after
// the required interrupt confirmation, and start a fresh agent on the chosen
// computer/directory with no native resume arguments.

const (
	handoverCodeInterruptRequired = "interrupt_required"
	handoverCodeInvalidRequest    = "invalid_request"
	handoverCodeInternal          = "internal"
	handoverCodeSourceNotFound    = "source_not_found"
	handoverCodeSourceUnreachable = "source_unreachable"
	handoverCodeNotAgent          = "not_an_agent"
	handoverCodeUnsafeSource      = "unsafe_source"
	handoverCodeSourceChanged     = "source_changed"
	handoverCodeProcessWontExit   = "process_wont_exit"
	handoverCodeSessionLive       = "session_live"
	handoverCodeSessionCheck      = "session_check_failed"
	handoverCodeInProgress        = "handover_in_progress"
	handoverCodeTargetInvalid     = "target_invalid"
	handoverCodeTargetOffline     = "target_offline"
	handoverCodeNodeUpgrade       = "node_upgrade_required"
	handoverCodeNodeBadResponse   = "node_bad_response"
	handoverCodeWorkerSpawnFailed = "worker_spawn_failed"
	handoverCodeRequestCanceled   = "request_canceled"

	// handoverCommitTimeout bounds the stop-source -> launch-target commit
	// phase once detached from the caller's HTTP request context so a tab
	// close or proxy timeout cannot leave the source stopped without starting
	// the replacement agent.
	handoverCommitTimeout = 180 * time.Second
)

// agentSwitchRequest is POST /api/handover/switch.
type agentSwitchRequest struct {
	// Selection, when present, is what the human kept in the preview.
	Selection          *handoverSelection `json:"selection,omitempty"`
	SourceKind         string             `json:"source_kind"` // pane | external | history
	SourceID           string             `json:"source_id"`   // pane/external id, optionally id@machine; history token
	SourceMachine      string             `json:"source_machine"`
	TargetKind         string             `json:"target_kind"`    // claude | codex | antigravity
	TargetMachine      string             `json:"target_machine"` // explicit target; "" = hub machine (frontend always sends)
	Alias              string             `json:"alias"`
	Model              string             `json:"model"`
	Effort             string             `json:"effort"`
	Note               string             `json:"note"`
	InterruptConfirmed bool               `json:"interrupt_confirmed"`
}

// handoverStatusRunning mirrors the picker's busy set: any turn or launch
// phase that interrupting would disturb. Idle/done/unknown are not running.
func handoverStatusRunning(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "working", compacting, "blocked", "waiting", "starting":
		return true
	}
	return false
}

// handoverError carries the stable error_code the UI branches on.
type handoverError struct {
	status int
	code   string
	msg    string
	fields map[string]any
}

func (e *handoverError) Error() string { return e.msg }

func handoverErr(status int, code, msg string) *handoverError {
	return &handoverError{status: status, code: code, msg: msg}
}

func interruptRequiredHandoverError(src *agentSwitchSource, srcKind string) *handoverError {
	return &handoverError{
		status: http.StatusConflict, code: handoverCodeInterruptRequired,
		msg:    "原会话正在运行，确认后会中断当前这轮并切换到新 Agent",
		fields: map[string]any{"running": true, "source_state": src.status, "source_kind": srcKind},
	}
}

func writeHandoverError(w http.ResponseWriter, err error) {
	var he *handoverError
	if errors.As(err, &he) {
		// Emit both wire names: shared.api maps data.code to err.code and the
		// handover state machine also reads error_code directly.
		body := map[string]any{"error": he.msg, "code": he.code, "error_code": he.code}
		for k, v := range he.fields {
			body[k] = v
		}
		writeJSON(w, he.status, body)
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": handoverCodeInternal, "error_code": handoverCodeInternal})
}

func (s *Server) handoverSwitch(w http.ResponseWriter, r *http.Request) {
	var req agentSwitchRequest
	if !decode(w, r, &req) {
		return
	}
	status, body, err := s.switchAgentHandover(r.Context(), req)
	if err != nil {
		writeHandoverError(w, err)
		return
	}
	writeJSON(w, status, body)
}

// agentSwitchSource is the resolved, authoritative source record.
type agentSwitchSource struct {
	kind      string // canonical claude | codex | agy
	machine   string
	localID   string
	fullID    string
	session   string
	cwd       string
	status    string
	running   bool
	worker    *Worker
	agent     *agentDetail
	external  *External
	ended     *Ended
	isHistory bool
}

// lockToken normalizes concurrent entries for the same conversation across
// history, external and pane surfaces. Anonymous sources use their full id;
// native sessions share the existing takeover/resume lock.
func (src *agentSwitchSource) lockToken() string {
	if session := strings.TrimSpace(src.session); session != "" {
		return session
	}
	return "handover:" + src.fullID
}

// switchAgentHandover is the side-effecting orchestration. The 409
// interrupt_required response happens before any mutation.
func (s *Server) switchAgentHandover(ctx context.Context, req agentSwitchRequest) (int, map[string]any, *handoverError) {
	srcKind := strings.TrimSpace(req.SourceKind)
	if !validHandoverSourceKind(srcKind) {
		return 400, nil, handoverErr(400, handoverCodeInvalidRequest, "source_kind 必须是 pane、external 或 history")
	}
	sourceID := strings.TrimSpace(req.SourceID)
	if sourceID == "" {
		return 400, nil, handoverErr(400, handoverCodeInvalidRequest, "缺少来源会话 ID")
	}
	targetKind := strings.TrimSpace(req.TargetKind)
	kind, ok := kinds[targetKind]
	if !ok || targetKind == "shell" {
		return 400, nil, handoverErr(400, handoverCodeTargetInvalid, "请选择目标 Agent")
	}
	if !modelNameRe.MatchString(req.Model) || !modelNameRe.MatchString(req.Effort) {
		return 400, nil, handoverErr(400, handoverCodeTargetInvalid, "model 或 effort 参数无效")
	}
	if req.Alias != "" && !aliasNameRe.MatchString(req.Alias) {
		return 400, nil, handoverErr(400, handoverCodeTargetInvalid, "alias 参数无效")
	}
	if len([]rune(req.Note)) > handoverNoteMaxRunes {
		return 400, nil, handoverErr(400, handoverCodeInvalidRequest, "补充说明过长")
	}

	src, herr := s.resolveSwitchSource(ctx, srcKind, sourceID, strings.TrimSpace(req.SourceMachine))
	if herr != nil {
		return 0, nil, herr
	}
	if src.worker != nil {
		if herr = checkWorkerHandoverSafe(src.worker); herr != nil {
			return 0, nil, herr
		}
	}
	if src.running && !req.InterruptConfirmed {
		return 409, nil, interruptRequiredHandoverError(src, srcKind)
	}

	// target_machine is explicit: "" means the hub's own machine. The UI
	// always sends it (defaulting the picker to the source machine).
	targetMachine := strings.TrimSpace(req.TargetMachine)
	if _, err := s.herdr.machine(targetMachine); err != nil {
		return 0, nil, handoverErr(http.StatusServiceUnavailable, handoverCodeTargetOffline, "目标电脑不在线，请检查设备连接")
	}
	if err := s.agentMissing(targetMachine, kind); err != nil {
		return 400, nil, handoverErr(400, handoverCodeTargetInvalid, err.Error())
	}
	if req.Alias != "" {
		if _, err := s.aliasOn(ctx, targetMachine, req.Alias, kind); err != nil {
			return 400, nil, handoverErr(400, handoverCodeTargetInvalid, err.Error())
		}
	}
	release, ok := s.sessionLaunches.tryAcquire(src.machine, src.kind, src.lockToken())
	if !ok {
		return 409, nil, handoverErr(409, handoverCodeInProgress, "这个会话的交接正在进行，请稍候")
	}
	defer release()

	// Authoritative re-check under the lock: the source may have become busy
	// or swapped identity while waiting for target validation/lock. Both the
	// first and the confirmed retry go through this same gate.
	src, herr = s.revalidateSwitchSource(ctx, req, src)
	if herr != nil {
		return 0, nil, herr
	}
	if src.running && !req.InterruptConfirmed {
		return 409, nil, interruptRequiredHandoverError(src, srcKind)
	}
	// The revalidated source may carry a more accurate cwd (restored holder).
	targetCwd, herr := s.checkHandoverCwd(targetMachine, src.cwd)
	if herr != nil {
		return 0, nil, herr
	}

	brief := s.extractHandoverBrief(ctx, src, req.Note)
	if req.Selection != nil {
		if brief, herr = req.Selection.apply(src, brief); herr != nil {
			return 0, nil, herr
		}
	}
	prompt, _ := renderHandoverPrompt(brief)

	if ctx.Err() != nil {
		return 0, nil, handoverErr(499, handoverCodeRequestCanceled, "交接请求已取消")
	}
	opCtx, cancelOp := context.WithTimeout(context.WithoutCancel(ctx), handoverCommitTimeout)
	defer cancelOp()

	// Managed Duomu workers go through Super stop + spawn so the thread,
	// report and subscription loops keep working; never a standalone pane.
	if src.worker != nil {
		status, payload, herr := s.switchHandoverWorker(opCtx, src, req, targetMachine, targetCwd, prompt, brief)
		s.recordDisconnectedHandover(ctx, src, targetKind, targetMachine, status, payload, herr)
		return status, payload, herr
	}

	if herr = s.stopHandoverSource(opCtx, src); herr != nil {
		s.recordDisconnectedHandover(ctx, src, targetKind, targetMachine, herr.status, nil, herr)
		return 0, nil, herr
	}

	launchReq := agentLaunchRequest{
		Kind:       targetKind,
		Cwd:        targetCwd,
		Prompt:     prompt,
		Model:      req.Model,
		Effort:     req.Effort,
		Alias:      req.Alias,
		RequireCwd: true,
	}
	var status int
	var payload map[string]any
	if targetMachine == "" {
		status, payload = s.runAgentLaunch(opCtx, launchReq, targetCwd, "", false)
	} else {
		status, payload, herr = s.launchHandoverRemote(opCtx, targetMachine, launchReq)
		if herr != nil {
			s.recordDisconnectedHandover(ctx, src, targetKind, targetMachine, herr.status, nil, herr)
			return 0, nil, herr
		}
	}
	ensureMap(&payload)
	// A pane already created before a launch/prompt error is a partial
	// success: the browser only navigates on 2xx, so surface 202 + pane_id
	// rather than 502 that invites a duplicate launch.
	if status >= 400 {
		if pid, _ := payload["pane_id"].(string); pid != "" {
			status = http.StatusAccepted
			if warning, _ := payload["warning"].(string); warning == "" {
				warning = "新 Agent 已创建，但启动或首个任务未确认完成，请在页面处理"
				if detail, _ := payload["error"].(string); detail != "" {
					warning += "：" + detail
				}
				payload["warning"] = warning
			}
			delete(payload, "error")
			delete(payload, "error_code")
		}
	}
	payload["machine"] = targetMachine
	payload["source_kind"] = srcKind
	payload["source_id"] = sourceID
	payload["brief"] = handoverBriefMeta(brief)
	setHandoverContextWarning(payload, brief)
	s.recordDisconnectedHandover(ctx, src, targetKind, targetMachine, status, payload, nil)
	return status, payload, nil
}

// recordDisconnectedHandover persists an inspectable outcome when the caller's
// HTTP request disconnected during the commit phase so the user can see the
// created pane or failure in activity logs instead of an invisible transition.
func (s *Server) recordDisconnectedHandover(reqCtx context.Context, src *agentSwitchSource, targetKind, targetMachine string, status int, payload map[string]any, herr *handoverError) {
	curSup := s.currentSuper()
	if reqCtx == nil || reqCtx.Err() == nil {
		return
	}
	paneID, _ := payload["pane_id"].(string)
	detail := map[string]string{
		"source":      src.fullID,
		"source_kind": src.kind,
		"target_kind": targetKind,
	}
	if paneID != "" {
		detail["pane_id"] = paneID
	}
	var category, severity, summary string
	if herr != nil || status >= 400 {
		errMsg := ""
		if herr != nil {
			errMsg = herr.msg
		} else if e, _ := payload["error"].(string); e != "" {
			errMsg = e
		} else {
			errMsg = fmt.Sprintf("HTTP %d", status)
		}
		detail["error"] = errMsg
		category, severity = "alert", "warn"
		summary = fmt.Sprintf("连接断开后交接切换未完成（%s → %s）：%s", src.kind, targetKind, errMsg)
		log.Printf("handover: disconnected commit failed (%s -> %s on %s): %s", src.fullID, targetKind, orStr(targetMachine, "hub"), errMsg)
	} else {
		category, severity = "auto", "ok"
		if paneID != "" {
			summary = fmt.Sprintf("连接断开后服务端已完成交接切换（%s → %s，新窗格 %s）", src.kind, targetKind, paneID)
		} else {
			summary = fmt.Sprintf("连接断开后服务端已完成交接切换（%s → %s）", src.kind, targetKind)
		}
		log.Printf("handover: disconnected commit succeeded (%s -> %s on %s, pane=%s)", src.fullID, targetKind, orStr(targetMachine, "hub"), paneID)
	}
	if curSup != nil && s.currentSuper().db != nil {
		if err := curSup.recordActivityLog(ActivityLogInput{
			Category: category,
			Kind:     "handover_switch",
			Severity: severity,
			Machine:  orStr(targetMachine, "hub"),
			Session:  orStr(paneID, src.fullID),
			Summary:  summary,
			Detail:   detail,
			Surfaced: "仅留痕",
		}); err != nil {
			log.Printf("handover: record disconnected activity log: %v", err)
		}
	}
}

func handoverBriefMeta(b handoverBrief) map[string]any {
	return map[string]any{
		"goal":           clipRunes(b.Goal, 200),
		"turns":          len(b.Turns),
		"chars":          b.Chars,
		"truncated":      b.Truncated,
		"found":          b.Found,
		"context_failed": b.ContextFailed,
	}
}

func setHandoverContextWarning(payload map[string]any, brief handoverBrief) {
	if !brief.ContextFailed {
		return
	}
	if warning, _ := payload["warning"].(string); warning == "" {
		payload["warning"] = "未能读取原会话的公开转录；请在新会话中先核对现状"
	}
}

// checkHandoverCwd validates the inherited directory on the target computer
// BEFORE the source is stopped.
func (s *Server) checkHandoverCwd(machine, cwd string) (string, *handoverError) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "", handoverErr(409, "source_cwd_missing", "找不到来源会话的工作目录，无法在同一目录继续")
	}
	if machine == "" {
		dir, err := launchDir(s.home, cwd)
		if err != nil {
			return "", handoverErr(400, handoverCodeTargetInvalid, "目标目录不可用："+err.Error())
		}
		return dir, nil
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return "", handoverErr(503, handoverCodeTargetOffline, "目标电脑不在线，请检查设备连接")
	}
	dir, err := s.resolveDirOn(m, cwd)
	if err != nil {
		return "", handoverErr(400, handoverCodeTargetInvalid, "目标电脑上的目录不可用："+err.Error())
	}
	return dir, nil
}

// stopHandoverSource performs the source-side interruption/close after the
// confirmation gate passed.
func (s *Server) stopHandoverSource(ctx context.Context, src *agentSwitchSource) *handoverError {
	switch {
	case src.isHistory:
		return nil // read-only record, nothing to stop
	case src.external != nil:
		if src.machine == "" {
			if err := s.stopExternalForHandover(ctx, src.external); err != nil {
				var he *handoverError
				if errors.As(err, &he) {
					return he
				}
				return handoverErr(502, "external_stop_failed", err.Error())
			}
			return nil
		}
		return s.stopRemoteExternal(ctx, src.machine, src.localID)
	default:
		if err := s.herdr.ClosePane(ctx, src.fullID); err != nil {
			if notFound(err) {
				return nil // already gone: idempotent
			}
			return handoverErr(502, "pane_close_failed", "关闭原会话失败："+err.Error())
		}
		return nil
	}
}

// extractHandoverBrief gathers the goal and recent context from the
// authoritative source records. Failures here never block the handover: the
// note and title still give the new agent something to start from.
func (s *Server) extractHandoverBrief(ctx context.Context, src *agentSwitchSource, note string) handoverBrief {
	var goal string
	var msgs []*Message
	var err error
	remote := src.machine != ""
	switch {
	case remote && strings.TrimSpace(src.session) != "":
		goal, msgs, err = s.fetchRemoteHandoverMessages(ctx, src.machine, src.kind, src.session, src.cwd)
	case remote:
		// Without a native session id, never infer a remote transcript from the
		// hub's local filesystem; only this remote pane's own screen is authoritative.
		goal, msgs, err = s.terminalHandoverMessages(ctx, src)
	default:
		goal, msgs, err = s.localHandoverMessages(ctx, src)
	}
	if err != nil {
		// Never block the handover, but mark that the source did not return
		// context instead of presenting an empty brief as complete success.
		brief := buildHandoverBrief("", nil, note)
		brief.ContextFailed = true
		return brief
	}
	brief := buildHandoverBrief(goal, msgs, note)
	if src.ended != nil && brief.Goal == "" {
		brief.Goal = clipRunes(src.ended.Title, handoverGoalMaxRunes)
	}
	return brief
}

// localHandoverMessages reads the local transcript for a pane/external/history
// source and returns the top goal plus the bounded public tail.
func (s *Server) localHandoverMessages(ctx context.Context, src *agentSwitchSource) (string, []*Message, error) {
	var path, format string
	ordinary := src.cwd != "" && !s.isWorkbenchRouterDir(src.cwd)
	switch {
	case src.external != nil && src.external.path != "":
		path, format = src.external.path, src.external.format
	case src.ended != nil:
		path, format = s.findTranscript(src.kind, "id", src.session, "", src.cwd)
		if src.machine == "" {
			if role := s.endedTranscriptRole(src.kind, src.session, ""); role == endedTranscriptRouter {
				ordinary = false
			}
		}
	default:
		detail := src.agent
		if detail == nil {
			var info struct {
				Agent agentDetail `json:"agent"`
			}
			if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": src.fullID}, &info); err != nil {
				return "", nil, err
			}
			detail = &info.Agent
		}
		tr := s.transcriptFor(src.fullID, src.fullID, *detail, map[string]*transcript{})
		if tr == nil || tr.path == "" {
			return s.terminalHandoverMessages(ctx, src)
		}
		path, format = tr.path, tr.format
		ordinary = tr.ordinary
	}
	if path == "" {
		return "", nil, errors.New("transcript not found")
	}
	goal := firstHandoverGoal(path, format)
	tr := newTranscript(transcriptPath(path, format), format)
	tr.ordinary = ordinary
	tr.setTurnCwd(src.cwd)
	if err := tr.load(ctx, nil, true); err != nil {
		return goal, nil, err
	}
	page, _ := tr.publicPage()
	return goal, page.Messages, nil
}

// terminalHandoverMessages is the bounded fallback for a live pane whose agent
// has not published a native session id yet. Never guess another transcript by
// cwd: a managed worker's Super task is the authoritative first goal, and the
// pane's own recent screen supplies clearly-labelled, untrusted recent context.
func (s *Server) terminalHandoverMessages(ctx context.Context, src *agentSwitchSource) (string, []*Message, error) {
	res, err := s.herdr.Read(ctx, src.fullID, "recent_unwrapped", "text", 400)
	if err != nil {
		return "", nil, err
	}
	text := compactHandoverText(res.Text)
	if text == "" {
		return "", nil, errors.New("empty terminal transcript")
	}
	goal := ""
	if src.worker != nil {
		goal = clipRunes(src.worker.Task, handoverGoalMaxRunes)
	}
	msgs := []*Message{{Kind: "assistant", Text: "原会话终端近期画面（角色未展开，仅作背景）：\n" + text}}
	return goal, msgs, nil
}
