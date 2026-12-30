package duomu

import (
	"cmp"
	"context"
	"net/http"
	"path/filepath"
	"strings"
)

// resolveSwitchSource locates the authoritative source record.
func (s *Server) resolveSwitchSource(ctx context.Context, srcKind, id, explicitMachine string) (*agentSwitchSource, *handoverError) {
	switch srcKind {
	case "history":
		return s.resolveHistorySource(id, explicitMachine)
	case "external":
		return s.resolveExternalSwitchSource(ctx, id, explicitMachine)
	default:
		return s.resolvePaneSwitchSource(ctx, id, explicitMachine)
	}
}

func (s *Server) resolvePaneSwitchSource(ctx context.Context, id, explicitMachine string) (*agentSwitchSource, *handoverError) {
	local, suffixMachine := split(id)
	machine := explicitMachine
	if machine == "" {
		machine = suffixMachine
	}
	fullID := join(local, machine)
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": fullID}, &info); err != nil {
		if notFound(err) {
			return nil, handoverErr(404, handoverCodeSourceNotFound, "这个会话已经结束或不存在")
		}
		return nil, handoverErr(503, handoverCodeSourceUnreachable, "暂时无法读取这个窗格："+err.Error())
	}
	if info.Agent.Agent == nil {
		return nil, handoverErr(409, handoverCodeNotAgent, "这是普通终端，没有 Agent 会话上下文，不能交接切换")
	}
	if info.Agent.Name == routerName {
		// The Router is supervised and has its own memory-handover switch
		// state machine; a generic pane close would make Super respawn it
		// while the new agent starts in the same directory.
		return nil, handoverErr(409, handoverCodeUnsafeSource, "Duomu Router 请用主会话的「切换 Agent」入口，它有独立的记忆交接流程")
	}
	rawKind := deref(info.Agent.Agent)
	kind, ok := kinds[rawKind]
	if !ok {
		return nil, handoverErr(400, "unsupported_agent", "不支持的 Agent 类型："+rawKind)
	}
	src := &agentSwitchSource{
		kind: kind, machine: machine, localID: local, fullID: fullID,
		cwd: deref(info.Agent.Cwd), status: info.Agent.Status,
		running: handoverStatusRunning(info.Agent.Status), agent: &info.Agent,
	}
	if info.Agent.Session != nil {
		src.session = info.Agent.Session.Value
	}
	s.attachPaneWorker(src)
	return src, nil
}

func (s *Server) resolveExternalSwitchSource(ctx context.Context, id, explicitMachine string) (*agentSwitchSource, *handoverError) {
	local, suffixMachine := split(id)
	machine := explicitMachine
	if machine == "" {
		machine = suffixMachine
	}
	fullID := join(local, machine)
	var e *External
	if machine == "" {
		e = s.externalByID(fullID)
	} else {
		m, err := s.herdr.machine(machine)
		if err != nil {
			return nil, handoverErr(503, handoverCodeTargetOffline, "来源电脑不在线，请检查设备连接")
		}
		list, err := s.fetchRemoteExternalChecked(ctx, *m)
		if err != nil {
			return nil, handoverErr(503, handoverCodeSourceUnreachable, "暂时无法读取来源电脑上的外部会话："+err.Error())
		}
		for _, got := range list {
			if got.ID == fullID {
				e = got
				break
			}
		}
	}
	if e == nil {
		return nil, handoverErr(404, handoverCodeSourceNotFound, "这个外部会话已经结束或不存在")
	}
	kind := kinds[e.Kind]
	if kind == "" {
		return nil, handoverErr(400, "unsupported_agent", "不支持的外部 Agent 类型："+e.Kind)
	}
	return externalSwitchSource(e, machine, fullID), nil
}

func (s *Server) resolveHistorySource(id, explicitMachine string) (*agentSwitchSource, *handoverError) {
	history.Lock()
	s.loadHistory()
	var e *Ended
	for _, x := range history.list {
		if x.ID == id {
			cp := *x
			e = &cp
			break
		}
	}
	history.Unlock()
	if e == nil {
		return nil, handoverErr(404, handoverCodeSourceNotFound, "找不到这条历史会话记录")
	}
	machine := explicitMachine
	if machine == "" {
		machine = e.Machine
	}
	kind := kinds[e.Kind]
	if kind == "" {
		return nil, handoverErr(400, "unsupported_agent", "不支持的历史 Agent 类型："+e.Kind)
	}
	return &agentSwitchSource{
		kind: kind, machine: machine, localID: e.ID, fullID: e.ID,
		session: e.Session, cwd: e.Cwd, status: "ended", running: false,
		ended: e, isHistory: true,
	}, nil
}

// checkWorkerHandoverSafe rejects worker shapes that have no safe in-place
// migration: still launching/stopping, managed worktrees (stop may reclaim
// the directory the new agent needs), and extension/bot special workers.
func checkWorkerHandoverSafe(w *Worker) *handoverError {
	switch {
	case w.launching || w.stopping || w.launchCleanupPending():
		return handoverErr(409, handoverCodeUnsafeSource, "这个 worker 正在启动或停止，请稍候再交接")
	case w.WorktreeManaged:
		return handoverErr(409, handoverCodeUnsafeSource, "受管 worktree 的 worker 暂不支持直接交接切换，请先在原目录处理")
	case w.Conv != "":
		return handoverErr(409, handoverCodeUnsafeSource, "扩展会话 worker 的交接需要保留扩展链路，请使用扩展内的继续入口")
	case w.BotAgentLaunch != "":
		return handoverErr(409, handoverCodeUnsafeSource, "Bot Agent worker 暂不支持交接切换")
	}
	return nil
}

func (s *Server) attachPaneWorker(src *agentSwitchSource) {
	sup := s.currentSuper()
	if sup == nil {
		return
	}
	sup.mu.Lock()
	for _, w := range sup.st.Workers {
		if w.PaneID == src.fullID || w.PaneID == src.localID {
			src.worker = cloneWorker(w)
			break
		}
	}
	sup.mu.Unlock()
	if src.worker != nil {
		src.running = src.running || (!src.worker.Ended && handoverStatusRunning(src.worker.Status))
	}
}

// revalidateSwitchSource re-resolves the source AFTER the conversation lock
// is held, so a source that became busy while the request was in flight is
// caught before any stop/spawn side effect. A history record whose native
// session was restored by a live external process or pane is upgraded to that
// holder so the safe interrupt/anti-double-open path is used.
func (s *Server) revalidateSwitchSource(ctx context.Context, req agentSwitchRequest, original *agentSwitchSource) (*agentSwitchSource, *handoverError) {
	fresh, herr := s.resolveSwitchSource(ctx, req.SourceKind, req.SourceID, strings.TrimSpace(req.SourceMachine))
	if herr != nil {
		return nil, herr
	}
	if req.SourceKind == "history" {
		holder, herr := s.findRestoredSessionHolder(ctx, original)
		if herr != nil {
			return nil, herr
		}
		if holder != nil {
			fresh = holder
		}
	}
	if !sameHandoverIdentity(original, fresh) {
		return nil, handoverErr(http.StatusConflict, handoverCodeSourceChanged, "原会话、会话 ID 或工作目录已变化，请刷新后重试")
	}
	if fresh.worker != nil {
		if herr := checkWorkerHandoverSafe(fresh.worker); herr != nil {
			return nil, herr
		}
	}
	return fresh, nil
}

// sameHandoverIdentity guards against a source record being swapped between
// the pre-lock read and the locked revalidation. The native session id is the
// stable identity. A history token can intentionally resolve to its live holder,
// whose entry id differs; direct pane/external entries must retain their id.
func sameHandoverIdentity(a, b *agentSwitchSource) bool {
	if a.kind != b.kind || a.machine != b.machine {
		return false
	}
	if !a.isHistory && !b.isHistory && a.fullID != b.fullID {
		return false
	}
	if strings.TrimSpace(a.session) != "" && strings.TrimSpace(b.session) != "" {
		// An exact native session match is authoritative. Its process cwd may
		// legitimately differ from the launcher or history record after a cd.
		return a.session == b.session
	}
	if strings.TrimSpace(a.cwd) != "" && strings.TrimSpace(b.cwd) != "" &&
		filepath.Clean(a.cwd) != filepath.Clean(b.cwd) {
		return false
	}
	return true
}

// findRestoredSessionHolder looks for a live process or herdr agent already
// holding the history record's native session on its machine. Failure to answer
// is not proof that no holder exists: the caller must stop before side effects.
func (s *Server) findRestoredSessionHolder(ctx context.Context, h *agentSwitchSource) (*agentSwitchSource, *handoverError) {
	if strings.TrimSpace(h.session) == "" {
		return nil, nil
	}
	var external []*External
	if h.machine == "" {
		external = s.externalSessions()
	} else {
		m, err := s.herdr.machine(h.machine)
		if err != nil {
			return nil, handoverErr(http.StatusServiceUnavailable, handoverCodeSessionCheck, "无法确认来源电脑上的会话是否已恢复："+err.Error())
		}
		external, err = s.fetchRemoteExternalChecked(ctx, *m)
		if err != nil {
			return nil, handoverErr(http.StatusServiceUnavailable, handoverCodeSessionCheck, "无法确认来源电脑上的外部会话状态："+err.Error())
		}
	}
	for _, e := range external {
		if !e.Live && !e.CanStop && !handoverStatusRunning(e.Status) {
			continue
		}
		if e.Kind == h.kind && e.Session == h.session {
			return externalSwitchSource(e, h.machine, e.ID), nil
		}
	}
	agents, answered, err := s.herdr.AgentsListed(ctx, h.machine)
	if err != nil {
		return nil, handoverErr(http.StatusServiceUnavailable, handoverCodeSessionCheck, "无法确认来源电脑上的会话是否已恢复："+err.Error())
	}
	if !answered[h.machine] {
		return nil, handoverErr(http.StatusServiceUnavailable, handoverCodeSessionCheck, "来源电脑本轮没有回答，无法确认会话是否已恢复")
	}
	for _, a := range agents {
		if machineOf(a.PaneID) != h.machine {
			continue
		}
		if kinds[deref(a.Agent)] != h.kind || workerAgentSession(a) != h.session {
			continue
		}
		if deref(a.Name) == routerName {
			return nil, handoverErr(http.StatusConflict, handoverCodeUnsafeSource, "当前会话是 Duomu Router，请用主会话的「切换 Agent」入口")
		}
		return s.paneHolderSource(a), nil
	}
	return nil, nil
}

func externalSwitchSource(e *External, machine, fullID string) *agentSwitchSource {
	local, m := split(fullID)
	if machine == "" {
		machine = m
	}
	return &agentSwitchSource{
		kind: kinds[e.Kind], machine: machine, localID: local, fullID: fullID,
		session: e.Session, cwd: cmp.Or(e.startDir, e.Cwd), status: e.Status,
		running:  handoverStatusRunning(e.Status) || (e.CanStop && e.SendVia == "headless"),
		external: e,
	}
}

func (s *Server) paneHolderSource(a Agent) *agentSwitchSource {
	local, machine := split(a.PaneID)
	src := &agentSwitchSource{
		kind: kinds[deref(a.Agent)], machine: machine, localID: local, fullID: a.PaneID,
		session: workerAgentSession(a), cwd: deref(a.Cwd), status: a.AgentStatus,
		running: handoverStatusRunning(a.AgentStatus),
	}
	s.attachPaneWorker(src)
	return src
}
