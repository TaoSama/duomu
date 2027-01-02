package duomu

import (
	"cmp"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	leaderCapabilityEnv = "DUOMU_LEADER_CAPABILITY"
	leaderReviewWindow  = 240 * time.Minute
)

type leaderRequest struct {
	spawnBody
	Request string `json:"request_id"`
	Text    string `json:"text"`
	To      string `json:"to"`
	Worker  string `json:"worker"`
}

func (sp *Super) leaderActorLocked(r *http.Request) (leaderRun, bool) {
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(auth) > 160 {
		return leaderRun{}, false
	}
	id, token, ok := strings.Cut(auth, ".")
	actor, found := sp.leaders.runs[id]
	pane, _ := split(actor.Pane)
	root := sp.leaders.runs[actor.RootID]
	return actor, ok && found && token != "" && pane != "" && pane == getDualHeader(r.Header, "X-Duomu-Leader-Pane") &&
		subtle.ConstantTimeCompare([]byte(actor.CapabilityHash), []byte(hashToken(token))) == 1 &&
		time.Now().Before(root.Deadline.Add(24*time.Hour)) && !leaderRevoked(actor) && !leaderRevoked(root)
}

// isLeaderCapabilityLocked reports whether r carries a valid active leader
// capability token, even when sent to a non-leader endpoint without
// X-Collie-Leader-Pane.
func (sp *Super) isLeaderCapabilityLocked(r *http.Request) bool {
	if _, ok := sp.leaderActorLocked(r); ok {
		return true
	}
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(auth) > 160 {
		return false
	}
	id, token, ok := strings.Cut(auth, ".")
	if !ok || token == "" {
		return false
	}
	actor, found := sp.leaders.runs[id]
	if !found {
		return false
	}
	root := sp.leaders.runs[actor.RootID]
	return subtle.ConstantTimeCompare([]byte(actor.CapabilityHash), []byte(hashToken(token))) == 1 &&
		time.Now().Before(root.Deadline.Add(24*time.Hour)) && !leaderRevoked(actor) && !leaderRevoked(root)
}

func leaderRevoked(run leaderRun) bool {
	switch run.State {
	case "", "stopping", "stopped", "failed", "cleanup":
		return true
	}
	return false
}

func (sp *Super) leaderChildLocked(parent, name string) (leaderRun, bool) {
	for _, child := range sp.leaders.runs {
		if child.Parent == parent && (name == child.ID || name == child.Name || name == child.Label) && child.State != "stopped" && child.State != "stopping" {
			return child, true
		}
	}
	return leaderRun{}, false
}

func (sp *Super) leaderHasChildrenLocked(parent string) bool {
	for _, child := range sp.leaders.runs {
		if child.Parent == parent && child.State != "stopped" {
			return true
		}
	}
	return false
}

func (sp *Super) leaderSizeLocked(root string) int {
	n := 0
	for _, run := range sp.leaders.runs {
		if run.Parent == root && !leaderTerminal(run.State) {
			n++
		}
	}
	return n
}

func leaderCanDispatch(actor leaderRun, enabled bool) bool {
	return enabled && actor.Role == "leader" && actor.Primitive != "/ultracode" &&
		(actor.State == "running" || actor.State == "uncertain" || actor.State == "activating") && time.Now().Before(actor.Deadline)
}

func (s *Server) leaderCLI(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	switch action {
	case "spawn", "send", "stop", "list", "report":
	default:
		http.NotFound(w, r)
		return
	}
	var body leaderRequest
	if !decode(w, r, &body) {
		return
	}
	if len(body.Request) > 80 || len(body.Text) > leaderInputLimit || len(body.Task) > leaderInputLimit || body.Thread != "" || body.Resume != "" || body.Subscribe != nil || (body.Re != nil && *body.Re != "") || (body.Worker != "" && action != "stop") {
		leaderHTTPError(w, http.StatusUnprocessableEntity, "此操作超出当前任务的范围")
		return
	}
	if body.Request == "" {
		body.Request = randomToken()
	}
	payload, err := json.Marshal(body)
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	actor, ok := sp.leaderActorLocked(r)
	if !ok {
		sp.mu.Unlock()
		leaderHTTPError(w, http.StatusUnauthorized, "会话凭据已失效")
		return
	}
	op := leaderOp{Actor: actor.ID, Request: "cli:" + body.Request, Action: action, Digest: hashToken(string(payload))}
	if action != "list" && sp.replayLeaderOpLocked(w, op) {
		sp.mu.Unlock()
		return
	}
	if action != "report" && (actor.Role != "leader" || actor.Primitive == "/ultracode") {
		sp.mu.Unlock()
		leaderHTTPError(w, http.StatusForbidden, "当前会话只可回报自己的进度")
		return
	}
	if action == "spawn" {
		sp.mu.Unlock()
		s.spawnLeaderChild(w, r, actor, op, body)
		return
	}
	defer func() {
		syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
		sp.mu.Unlock()
		if syncTaskIndex {
			sp.triggerRouterSync()
		}
	}()
	switch action {
	case "list":
		writeJSON(w, http.StatusOK, map[string]any{"children": sp.leaderChildrenLocked(actor.ID)})
		return
	case "report":
		if !leaderTextOK(body.Text) {
			leaderHTTPError(w, http.StatusUnprocessableEntity, "请写下要回报的进度")
			return
		}
		if err := sp.leaderReportLocked(actor, op, body.Text); err != nil {
			queuedWriteError(w, err)
			return
		}
	default:
		name := body.To
		if action == "stop" && name == "" {
			name = body.Worker
		}
		target, ok := sp.leaderChildLocked(actor.ID, name)
		if !ok || name == "" {
			leaderHTTPError(w, http.StatusNotFound, "找不到当前任务下的子会话")
			return
		}
		op.Target, op.Receipt = target.ID, target.ID
		if action == "stop" {
			target.State, op.State = "stopping", "confirmed"
			if err := sp.saveLeaderLocked(&target, &op); err != nil {
				queuedWriteError(w, err)
				return
			}
		} else {
			if !leaderCanDispatch(actor, sp.leaders.settings.Enabled) {
				leaderHTTPError(w, http.StatusConflict, "当前任务的派工已暂停")
				return
			}
			if !leaderTextOK(body.Text) {
				leaderHTTPError(w, http.StatusUnprocessableEntity, "请输入要发送的内容")
				return
			}
			op.State, op.Text = "prepared", body.Text
			if err := sp.saveLeaderLocked(nil, &op); err != nil {
				queuedWriteError(w, err)
				return
			}
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": body.Request, "target": op.Target})
}

func (sp *Super) replayLeaderOpLocked(w http.ResponseWriter, op leaderOp) bool {
	var data string
	err := sp.db.QueryRow(`SELECT data FROM leader_ops WHERE actor_instance=? AND request_id=?`, op.Actor, op.Request).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	var prior leaderOp
	if err == nil {
		err = json.Unmarshal([]byte(data), &prior)
	}
	switch {
	case err != nil:
		queuedWriteError(w, err)
	case prior.Digest != op.Digest || prior.Action != op.Action:
		leaderHTTPError(w, http.StatusConflict, "此请求编号已被使用")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": prior.State, "target": prior.Target})
	}
	return true
}

func (s *Server) spawnLeaderChild(w http.ResponseWriter, r *http.Request, actor leaderRun, op leaderOp, body leaderRequest) {
	if body.Parent != actor.ID && body.Parent != actor.Name {
		leaderHTTPError(w, http.StatusForbidden, "请指定当前 Leader")
		return
	}
	if !leaderCanDispatch(actor, true) {
		leaderHTTPError(w, http.StatusConflict, "当前任务的派工已暂停")
		return
	}
	run, err := s.resolveLeaderChild(r, actor, body)
	if err != nil {
		leaderHTTPError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	defer func() {
		syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
		sp.mu.Unlock()
		if syncTaskIndex {
			sp.triggerRouterSync()
		}
	}()
	current, ok := sp.leaderActorLocked(r)
	if !ok || !leaderCanDispatch(current, sp.leaders.settings.Enabled) {
		leaderHTTPError(w, http.StatusConflict, "当前任务的派工已暂停")
		return
	}
	if sp.replayLeaderOpLocked(w, op) {
		return
	}
	limit := cmp.Or(current.MaxChildren, leaderDefaultMaxChildren)
	if sp.leaderSizeLocked(current.ID) >= limit {
		leaderHTTPError(w, http.StatusTooManyRequests, fmt.Sprintf("此任务已达到 %d 个在途会话", limit))
		return
	}
	if run.Label != "" {
		for _, child := range sp.leaders.runs {
			if child.Parent == current.ID && child.Label == run.Label {
				leaderHTTPError(w, http.StatusConflict, "此任务已使用过这个子会话名称")
				return
			}
		}
	}
	op.Target, op.State = run.ID, "confirmed"
	if err := sp.saveLeaderLocked(&run, &op); err != nil {
		queuedWriteError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "child": run.ID, "name": run.Name, "label": run.Label})
}

func (s *Server) resolveLeaderChild(r *http.Request, parent leaderRun, b leaderRequest) (leaderRun, error) {
	task := strings.TrimSpace(b.Task)
	if !leaderTextOK(task) {
		return leaderRun{}, fmt.Errorf("请输入子任务")
	}
	machine, kind, alias, cwd, model, effort := parent.Machine, parent.Kind, parent.Alias, parent.Cwd, parent.Model, parent.Effort
	if b.Machine != nil {
		machine = s.machineByName(*b.Machine)
	}
	if b.Kind != "" {
		kind = kinds[b.Kind]
		if kind != parent.Kind {
			alias, model, effort = "", "", ""
		}
	}
	if kind == "" || !modelNameRe.MatchString(b.Model) || !modelNameRe.MatchString(b.Effort) {
		return leaderRun{}, fmt.Errorf("请核对执行引擎、模型和档位")
	}
	if b.Alias != nil {
		alias = *b.Alias
	}
	if b.Model != "" {
		model = b.Model
	}
	if b.Effort != "" {
		effort = b.Effort
	}
	if b.Cwd != "" || machine != parent.Machine {
		cwd = b.Cwd
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return leaderRun{}, err
	}
	if alias != "" {
		if _, err := s.aliasOn(r.Context(), machine, alias, kind); err != nil {
			return leaderRun{}, err
		}
	}
	if err := s.agentMissing(machine, kind); err != nil {
		return leaderRun{}, err
	}
	cwd, err = s.leaderDir(m, cwd)
	if err != nil {
		return leaderRun{}, err
	}
	if b.Name != "" && !nameRe.MatchString(b.Name) {
		return leaderRun{}, fmt.Errorf("子会话名须由小写字母、数字、连字符或下划线组成")
	}
	id := randomToken()[:24]
	return leaderRun{ID: id, Name: "leader-" + id, Label: b.Name, Parent: parent.ID, RootID: parent.ID, Role: "subworker",
		Title: clip(firstLine(task), 300), Native: task, Kind: kind, Alias: alias, Cwd: cwd, Machine: machine, MachineName: m.Name,
		Model: model, Effort: effort, Ask: parent.Ask, State: "creating", Created: time.Now(), Deadline: parent.Deadline}, nil
}

func leaderHTTPError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
