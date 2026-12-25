package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"
)

func (s *Server) leaderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/leader/{action}", s.leaderCLI)
	mux.Handle("POST /api/super/leader-mode", s.auth(http.HandlerFunc(s.saveLeaderSetting)))
	mux.Handle("GET /api/super/leaders/{id}", s.auth(http.HandlerFunc(s.leaderSnapshot)))
	mux.Handle("POST /api/super/leaders/{id}/stop", s.auth(http.HandlerFunc(s.stopLeader)))
}

func (s *Server) humanLeaderAction(w http.ResponseWriter, r *http.Request) bool {
	master, d := s.identity(r)
	if master || d != nil && d.Kind == "browser" {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "请在 Duomu 页面操作"})
	return false
}

func (s *Server) saveLeaderSetting(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var b struct {
		Enabled     bool            `json:"experimental_leader_mode"`
		MaxChildren json.RawMessage `json:"experimental_leader_max_children"`
		Version     int64           `json:"version"`
	}
	if !decode(w, r, &b) {
		return
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if b.Version != sp.leaders.settings.Version {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Leader 模式设置已更新，请重试", "leader_mode": sp.leaders.settings})
		return
	}
	next := leaderSettings{Enabled: b.Enabled, Version: b.Version + 1, MaxChildren: sp.leaders.settings.MaxChildren}
	if b.MaxChildren != nil {
		// Decode into a fresh zero value so null fails the same range check as 0.
		var limit int
		if json.Unmarshal(b.MaxChildren, &limit) != nil || limit < leaderMinChildren || limit > leaderMaxChildren {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": fmt.Sprintf("单任务并发上限须为 %d 至 %d 的整数", leaderMinChildren, leaderMaxChildren)})
			return
		}
		next.MaxChildren = limit
	}
	next.MaxChildren = cmp.Or(next.MaxChildren, leaderDefaultMaxChildren)
	data, err := json.Marshal(next)
	if err == nil {
		_, err = sp.db.Exec(`INSERT INTO kv VALUES ('experimental_leader_mode',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(data))
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	sp.leaders.settings = next
	sp.notifySubscribersLocked()
	writeJSON(w, http.StatusOK, next)
}

func (s *Server) leaderSay(w http.ResponseWriter, r *http.Request, text, machine, re, topic, clientID, primitive, body string) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	sp := s.sup
	sp.mu.Lock()
	config, st := sp.leaders.settings, sp.st.Settings
	sp.mu.Unlock()
	var run leaderRun
	var resolveErr error
	if config.Enabled {
		run, resolveErr = s.resolveLeader(r.Context(), st, primitive, body, machine, text)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if clientID != "" {
		var prior, priorTopic string
		if err := sp.db.QueryRow(`SELECT id, COALESCE(data->>'topic', '') FROM entries WHERE data->>'client_id'=? AND thread=? AND data->>'role'='user' ORDER BY n LIMIT 1`, clientID, mainThread).Scan(&prior, &priorTopic); err == nil {
			resp := map[string]string{"entry": prior}
			if priorTopic != "" {
				resp["topic"] = priorTopic
			}
			writeJSON(w, http.StatusOK, resp)
			return
		} else if err != sql.ErrNoRows {
			queuedWriteError(w, err)
			return
		}
	}
	now := time.Now()
	mineTopic := sp.sayTopicLocked(topic, re, text)
	mine := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: text, At: now, Re: sp.sayQuoteLocked(re), ClientID: clientID, Topic: mineTopic}
	card := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, At: now, Topic: mineTopic}
	var err error
	switch {
	case !sp.leaders.settings.Enabled:
		card.Text, card.Tone, card.Ref = "实验性「Leader 模式」未开启。", "leader-off", mine.ID
		err = sp.saveLeaderLocked(nil, nil, mine, card)
	case config.Version != sp.leaders.settings.Version:
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Leader 模式设置已更新，请重试"})
		return
	case resolveErr != nil:
		card.Text = resolveErr.Error()
		err = sp.saveLeaderLocked(nil, nil, mine, card)
	default:
		run.ID = randomToken()[:24]
		run.RootID, run.Role, run.Deadline = run.ID, "leader", now.Add(leaderReviewWindow)
		run.MaxChildren = config.MaxChildren
		run.Name, run.Card, run.State, run.Created = "leader-"+run.ID, card.ID, "creating", now
		card.Ref, card.Tone = run.ID, "leader"
		card.Text = run.Title
		err = sp.saveLeaderLocked(&run, &leaderOp{Actor: run.ID, Request: "launch", Action: "launch", State: "prepared"}, mine, card)
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	resp := map[string]string{"entry": mine.ID}
	if mine.Topic != "" {
		resp["topic"] = mine.Topic
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) stopLeader(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	sp := s.sup
	sp.mu.Lock()
	run, ok := sp.leaders.runs[r.PathValue("id")]
	if !ok {
		sp.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	syncTaskIndex := false
	if run.State != "stopped" && run.State != "stopping" {
		run.State = "stopping"
		if err := sp.saveLeaderLocked(&run, &leaderOp{Actor: run.ID, Request: "stop", Action: "stop", State: "prepared"}); err != nil {
			sp.mu.Unlock()
			queuedWriteError(w, err)
			return
		}
		syncTaskIndex = sp.takeTaskIndexSyncNeededLocked()
	}
	state := run.State
	sp.mu.Unlock()
	if syncTaskIndex {
		sp.triggerRouterSync()
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"state": state})
}

func (s *Server) leaderSnapshot(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	id := r.PathValue("id")
	root, ok := sp.leaders.runs[id]
	if !ok || root.Parent != "" {
		http.NotFound(w, r)
		return
	}
	view := leaderRunView(root)
	view.Children = sp.leaderChildCountsLocked()[id]
	writeJSON(w, http.StatusOK, map[string]any{"run": view, "children": sp.leaderChildrenLocked(id)})
}

type leaderView struct {
	Children    leaderChildCounts `json:"child_counts,omitzero"`
	Progress    leaderProgress    `json:"progress,omitzero"`
	Parent      string            `json:"parent,omitempty"`
	Label       string            `json:"label,omitempty"`
	Decision    string            `json:"decision,omitempty"`
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Primitive   string            `json:"primitive"`
	Alias       string            `json:"alias,omitempty"`
	MachineName string            `json:"machine_name"`
	Pane        string            `json:"pane,omitempty"`
	State       string            `json:"state"`
	Note        string            `json:"note,omitempty"`
	Evidence    string            `json:"evidence,omitempty"`
	Card        string            `json:"card,omitempty"`
	Created     time.Time         `json:"created,omitzero"`
	FinishedAt  time.Time         `json:"finished_at,omitzero"`
}

const leaderRecentTerminalLimit = 20

type leaderChildCounts struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
}

func leaderTerminal(state string) bool {
	switch state {
	case "completed", "stopped", "failed":
		return true
	}
	return false
}

func (sp *Super) leaderChildCountsLocked() map[string]leaderChildCounts {
	ptr := reflect.ValueOf(sp.leaders.runs).Pointer()
	n := len(sp.leaders.runs)
	if sp.leaders.countsValid && sp.leaders.countsRev == sp.leaders.rev &&
		sp.leaders.countsMapPtr == ptr && sp.leaders.countsRunLen == n {
		return sp.leaders.countsCache
	}
	counts := make(map[string]leaderChildCounts)
	for _, child := range sp.leaders.runs {
		if child.Parent == "" {
			continue
		}
		count := counts[child.Parent]
		count.Total++
		if child.State == "completed" || child.State == "stopped" && strings.HasPrefix(child.Report, "DONE:") {
			count.Completed++
		}
		counts[child.Parent] = count
	}
	sp.leaders.countsValid = true
	sp.leaders.countsRev = sp.leaders.rev
	sp.leaders.countsMapPtr = ptr
	sp.leaders.countsRunLen = n
	sp.leaders.countsCache = counts
	return counts
}

func (sp *Super) pinAutoFingerprintLocked() uint64 {
	if sp.st == nil || len(sp.st.PinAuto) == 0 {
		return 0
	}
	var fp uint64
	for k, on := range sp.st.PinAuto {
		if !on {
			continue
		}
		var h uint64 = 14695981039346656037
		for i := 0; i < len(k); i++ {
			h ^= uint64(k[i])
			h *= 1099511628211
		}
		fp ^= h
	}
	return fp
}

func leaderRunView(run leaderRun) leaderView {
	evidence := cmp.Or(run.Report, run.Evidence)
	if run.State == "stopping" || run.State == "failed" || run.State == "stopped" {
		evidence = cmp.Or(run.Evidence, run.Report)
	}
	decision := ""
	if run.State == "waiting_human" {
		decision = run.Decision
	}
	return leaderView{
		Parent: run.Parent, Label: run.Label, Decision: decision, Progress: run.Progress,
		ID: run.ID, Title: clip(run.Title, 300), Primitive: run.Primitive, Alias: run.Alias, MachineName: run.MachineName,
		Pane: run.Pane, State: run.State, Note: run.Note, Evidence: clip(evidence, 800), Card: run.Card,
		Created: run.Created, FinishedAt: run.FinishedAt,
	}
}

func sortLeaderRuns(runs []leaderRun) {
	sort.Slice(runs, func(i, j int) bool {
		iAt, jAt := runs[i].Created, runs[j].Created
		if !runs[i].FinishedAt.IsZero() {
			iAt = runs[i].FinishedAt
		}
		if !runs[j].FinishedAt.IsZero() {
			jAt = runs[j].FinishedAt
		}
		return iAt.After(jAt) || iAt.Equal(jAt) && runs[i].ID < runs[j].ID
	})
}

func (sp *Super) leaderChildrenLocked(id string) []leaderView {
	var children []leaderRun
	for _, child := range sp.leaders.runs {
		if child.Parent == id {
			children = append(children, child)
		}
	}
	sortLeaderRuns(children)
	views := make([]leaderView, 0, len(children))
	for _, child := range children {
		views = append(views, leaderRunView(child))
	}
	return views
}

func (sp *Super) leaderViewsLocked() []leaderView {
	ptr := reflect.ValueOf(sp.leaders.runs).Pointer()
	n := len(sp.leaders.runs)
	pinFP := sp.pinAutoFingerprintLocked()
	if sp.leaders.viewsValid && sp.leaders.viewsRev == sp.leaders.rev &&
		sp.leaders.viewsMapPtr == ptr && sp.leaders.viewsRunLen == n &&
		sp.leaders.viewsPinAuto == pinFP {
		return sp.leaders.viewsCache
	}
	runs := make([]leaderRun, 0, n)
	for _, run := range sp.leaders.runs {
		runs = append(runs, run)
	}
	sortLeaderRuns(runs)
	counts := sp.leaderChildCountsLocked()
	var views []leaderView
	terminal := 0
	for _, run := range runs {
		if leaderTerminal(run.State) {
			if terminal == leaderRecentTerminalLimit {
				// Auto-pinned runs stay in the snapshot even after they age out
				// of the recent terminal window; their cards still reconcile.
				if run.Card == "" || !sp.st.PinAuto[run.Card] {
					continue
				}
			} else {
				terminal++
			}
		}
		view := leaderRunView(run)
		view.Children = counts[run.ID]
		views = append(views, view)
	}
	sp.leaders.viewsValid = true
	sp.leaders.viewsRev = sp.leaders.rev
	sp.leaders.viewsMapPtr = ptr
	sp.leaders.viewsRunLen = n
	sp.leaders.viewsPinAuto = pinFP
	sp.leaders.viewsCache = views
	return views
}

func leaderLaunchError(err error) string {
	return fmt.Sprintf("会话启动失败：%s", clip(strings.TrimSpace(err.Error()), 200))
}
