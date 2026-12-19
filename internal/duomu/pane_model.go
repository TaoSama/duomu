package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

// switchPause: an agent takes a moment to finish one slash command before
// the next one submitted reads as a command again.
const switchPause = 1500 * time.Millisecond

var (
	pendingSwitchPollInterval = 500 * time.Millisecond
	pendingSwitchMaxRetries   = 8
)

type pendingModelSwitch struct {
	Kind      string      `json:"kind"`
	Model     string      `json:"model"`
	Effort    string      `json:"effort"`
	From      [2]string   `json:"from,omitempty"`
	Expect    *paneTarget `json:"-"`
	UpdatedAt time.Time   `json:"updated_at,omitzero"`
}

type pendingSwitchEntry struct {
	sw       pendingModelSwitch
	gen      uint64
	stop     chan struct{}
	watching bool
}

type pendingSwitchStore struct {
	mu sync.Mutex
	by map[string]*pendingSwitchEntry
}

func clonePaneTarget(t *paneTarget) *paneTarget {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func (s *Server) pendingSwitch(id string) *pendingModelSwitch {
	st := &s.pendingSwitches
	st.mu.Lock()
	defer st.mu.Unlock()
	e := st.by[id]
	if e == nil {
		return nil
	}
	cp := e.sw
	cp.Expect = clonePaneTarget(e.sw.Expect)
	return &cp
}

func (s *Server) setPendingSwitch(id string, sw pendingModelSwitch) (pendingModelSwitch, bool) {
	st := &s.pendingSwitches
	st.mu.Lock()
	if st.by == nil {
		st.by = make(map[string]*pendingSwitchEntry)
	}
	sw.Expect = clonePaneTarget(sw.Expect)
	sw.UpdatedAt = time.Now()
	e := st.by[id]
	startWatcher := false
	if e == nil {
		e = &pendingSwitchEntry{
			sw:       sw,
			gen:      1,
			stop:     make(chan struct{}),
			watching: true,
		}
		st.by[id] = e
		startWatcher = true
	} else {
		e.sw = sw
		e.gen++
		if !e.watching {
			e.stop = make(chan struct{})
			e.watching = true
			startWatcher = true
		}
	}
	snap := e.sw
	st.mu.Unlock()
	s.notifyPendingSwitchChanged()
	return snap, startWatcher
}

func (s *Server) clearPendingSwitch(id string) bool {
	st := &s.pendingSwitches
	st.mu.Lock()
	e := st.by[id]
	if e == nil {
		st.mu.Unlock()
		return false
	}
	delete(st.by, id)
	if e.watching {
		e.watching = false
		close(e.stop)
	}
	st.mu.Unlock()
	s.notifyPendingSwitchChanged()
	return true
}

func (s *Server) clearPendingSwitchIfGen(id string, gen uint64) bool {
	st := &s.pendingSwitches
	st.mu.Lock()
	e := st.by[id]
	if e == nil || e.gen != gen {
		st.mu.Unlock()
		return false
	}
	delete(st.by, id)
	if e.watching {
		e.watching = false
		close(e.stop)
	}
	st.mu.Unlock()
	s.notifyPendingSwitchChanged()
	return true
}

func (s *Server) prunePendingSwitches(alive map[string]bool) {
	st := &s.pendingSwitches
	st.mu.Lock()
	changed := false
	for id, e := range st.by {
		if !alive[id] {
			delete(st.by, id)
			if e.watching {
				e.watching = false
				close(e.stop)
			}
			changed = true
		}
	}
	st.mu.Unlock()
	if changed {
		s.notifyPendingSwitchChanged()
	}
}

func (s *Server) notifyPendingSwitchChanged() {
	forgetLocalTitles()
	if s.herdr != nil {
		s.herdr.listsChanged()
	}
}

// switchCommands: what to submit to a running agent to go from one model
// and effort to another for the rest of the session. Codex takes both in one
// /model (0.164 on). Claude effort uses a separate session-only picker.
func switchCommands(kind string, from, to [2]string) []string {
	var c []string
	switch kinds[kind] {
	case "codex":
		if to != from && to[0] != "" {
			cmd := "/model " + to[0]
			if to[1] != "" {
				cmd += " --reasoning=" + to[1]
			}
			c = append(c, cmd)
		}
	}
	return c
}

// paneSwitchReadiness classifies whether a pane is ready to receive an
// in-session model/effort switch, busy mid-turn, blocked on a confirmation
// dialog, or gone.
func (s *Server) paneSwitchReadiness(ctx context.Context, id, kind string) (string, error) {
	var found struct {
		Agent Agent `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": id}, &found); err != nil {
		if notFound(err) {
			return "gone", err
		}
		return "busy", err
	}
	status := found.Agent.AgentStatus
	if status == "blocked" {
		return "blocked", nil
	}
	if status == "working" || status == "starting" || status == "compacting" {
		return "busy", nil
	}
	if status == "unknown" && kind == "claude" {
		return "busy", nil
	}
	if status == "idle" || status == "done" || status == "unknown" {
		if r, err := s.herdr.Read(ctx, id, "detection", "text", 0); err == nil {
			if screenAsks(r.Text) {
				return "blocked", nil
			}
			if screenWorking(kind, r.Text) || screenCompacting(kind, r.Text) || hasBackground(r.Text) {
				return "busy", nil
			}
		}
		return "ready", nil
	}
	return "busy", nil
}

func (s *Server) executeModelSwitch(ctx context.Context, id, kind string, from, to [2]string) (map[string]any, error) {
	if kind == "claude" {
		if to[0] != from[0] || !slices.Contains(allEfforts, to[1]) {
			return nil, claudeEffortError("Claude 会话仅支持切换思考强度")
		}
		if _, busy := s.effortSwitches.LoadOrStore(id, struct{}{}); busy {
			return nil, claudeEffortError("这个会话正在切换思考强度")
		}
		defer s.effortSwitches.Delete(id)
		actual, err := s.herdr.switchClaudeEffort(ctx, id, to[1])
		if err != nil {
			return nil, err
		}
		model := ""
		if run, ok := s.herdr.Run(id); ok {
			model = run[0]
		}
		s.herdr.RememberRun(id, model, actual)
		forgetLocalTitles()
		return map[string]any{"ok": true, "effort": actual}, nil
	}
	cmds := switchCommands(kind, from, to)
	if len(cmds) == 0 {
		return nil, errors.New("nothing to change")
	}
	for i, c := range cmds {
		if i > 0 {
			if err := sleepCtx(ctx, switchPause); err != nil {
				return nil, err
			}
		}
		if err := s.herdr.Prompt(ctx, id, c); err != nil {
			return nil, fmt.Errorf("%s: %w", c, err)
		}
	}
	s.herdr.RememberRun(id, to[0], to[1])
	forgetLocalTitles()
	return map[string]any{"ok": true, "sent": cmds}, nil
}

func (s *Server) watchPendingSwitch(id string) {
	var updates <-chan struct{}
	var stopUpdates func()
	if s.herdr != nil {
		updates, stopUpdates = s.herdr.listsUpdates()
		defer stopUpdates()
	}
	ticker := time.NewTicker(pendingSwitchPollInterval)
	defer ticker.Stop()

	var lastGen uint64
	retries := 0
	for {
		st := &s.pendingSwitches
		st.mu.Lock()
		e := st.by[id]
		if e == nil || !e.watching {
			st.mu.Unlock()
			return
		}
		gen := e.gen
		sw := e.sw
		sw.Expect = clonePaneTarget(e.sw.Expect)
		stopCh := e.stop
		st.mu.Unlock()

		if gen != lastGen {
			lastGen = gen
			retries = 0
		}

		select {
		case <-stopCh:
			return
		case <-updates:
		case <-ticker.C:
		}

		// Re-check entry after wakeup before issuing any RPC.
		st.mu.Lock()
		e = st.by[id]
		if e == nil || !e.watching {
			st.mu.Unlock()
			return
		}
		if e.gen != gen {
			st.mu.Unlock()
			continue
		}
		st.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if sw.Expect != nil {
			if err := s.checkPane(ctx, id, *sw.Expect, false); err != nil {
				cancel()
				if isPaneChanged(err) || notFound(err) {
					s.clearPendingSwitchIfGen(id, gen)
					return
				}
				continue
			}
		}
		readiness, err := s.paneSwitchReadiness(ctx, id, sw.Kind)
		if err != nil && readiness == "gone" {
			cancel()
			s.clearPendingSwitchIfGen(id, gen)
			return
		}
		if readiness != "ready" {
			cancel()
			continue
		}

		applyCtx := s.withPaneTarget(ctx, id, sw.Expect)
		_, err = s.executeModelSwitch(applyCtx, id, sw.Kind, sw.From, [2]string{sw.Model, sw.Effort})
		cancel()
		if err == nil {
			if s.clearPendingSwitchIfGen(id, gen) {
				return
			}
			continue
		}
		if isPaneChanged(err) || notFound(err) {
			s.clearPendingSwitchIfGen(id, gen)
			return
		}
		var he *HerdrError
		if errors.As(err, &he) && (he.Code == "agent_blocked" || he.Code == "agent_busy") {
			continue
		}
		retries++
		if retries >= pendingSwitchMaxRetries {
			s.clearPendingSwitchIfGen(id, gen)
			return
		}
	}
}

// flushPendingSwitchBeforeSubmit executes a queued switch at a turn boundary
// right before a new human prompt is sent, if the pane is idle and the session
// identity matches.
func (s *Server) flushPendingSwitchBeforeSubmit(ctx context.Context, id string, expect *paneTarget) {
	st := &s.pendingSwitches
	st.mu.Lock()
	e := st.by[id]
	if e == nil {
		st.mu.Unlock()
		return
	}
	gen := e.gen
	sw := e.sw
	sw.Expect = clonePaneTarget(e.sw.Expect)
	st.mu.Unlock()

	if sw.Expect != nil && expect != nil && sw.Expect.changedFrom(paneLook{paneTarget: *expect}) != "" {
		s.clearPendingSwitchIfGen(id, gen)
		return
	}
	readiness, err := s.paneSwitchReadiness(ctx, id, sw.Kind)
	if err != nil && readiness == "gone" {
		s.clearPendingSwitchIfGen(id, gen)
		return
	}
	if readiness != "ready" {
		return
	}
	target := sw.Expect
	if target == nil {
		target = expect
	}
	applyCtx := s.withPaneTarget(ctx, id, target)
	if _, err := s.executeModelSwitch(applyCtx, id, sw.Kind, sw.From, [2]string{sw.Model, sw.Effort}); err == nil {
		s.clearPendingSwitchIfGen(id, gen)
	} else {
		if isPaneChanged(err) || notFound(err) {
			s.clearPendingSwitchIfGen(id, gen)
		}
	}
}

// cancelPendingModel cancels any queued model/effort switch for a pane.
func (s *Server) cancelPendingModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cancelled := s.clearPendingSwitch(id)
	writeJSON(w, 200, map[string]any{"ok": true, "cancelled": cancelled})
}

// switchModel submits the commands as prompts (or queues them until the turn
// boundary when queue=true and the agent is busy) and records the run, so the
// session shows the model it now uses.
func (s *Server) switchModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind   string      `json:"kind"`
		Model  string      `json:"model"`
		Effort string      `json:"effort"`
		From   [2]string   `json:"from"` // what the session used before
		Expect *paneTarget `json:"expect"`
		Queue  bool        `json:"queue,omitempty"`
		Cancel bool        `json:"cancel,omitempty"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := r.PathValue("id")
	if body.Cancel {
		cancelled := s.clearPendingSwitch(id)
		writeJSON(w, 200, map[string]any{"ok": true, "cancelled": cancelled})
		return
	}
	for _, v := range [...]string{body.Model, body.Effort, body.From[0], body.From[1]} {
		if !modelNameRe.MatchString(v) {
			writeJSON(w, 400, map[string]any{"error": "bad model or effort"})
			return
		}
	}
	kind := kinds[body.Kind]
	to := [2]string{body.Model, body.Effort}
	if kind == "claude" {
		if body.Model != body.From[0] || !slices.Contains(allEfforts, body.Effort) {
			writeJSON(w, 400, map[string]any{"error": "Claude 会话仅支持切换思考强度"})
			return
		}
	} else if len(switchCommands(kind, body.From, to)) == 0 {
		writeJSON(w, 400, map[string]any{"error": "nothing to change"})
		return
	}

	ctx := s.withPaneTarget(r.Context(), id, body.Expect)
	if body.Queue {
		if body.Expect != nil {
			if err := s.checkPane(ctx, id, *body.Expect, false); err != nil {
				fail(w, err)
				return
			}
		}
		readiness, err := s.paneSwitchReadiness(ctx, id, kind)
		if err != nil && readiness == "gone" {
			fail(w, err)
			return
		}
		switch readiness {
		case "blocked":
			writeJSON(w, 409, map[string]any{"error": "请先处理会话里的待确认事项"})
			return
		case "busy":
			snap, startWatcher := s.setPendingSwitch(id, pendingModelSwitch{
				Kind:   kind,
				Model:  body.Model,
				Effort: body.Effort,
				From:   body.From,
				Expect: body.Expect,
			})
			if startWatcher {
				go s.watchPendingSwitch(id)
			}
			writeJSON(w, 200, map[string]any{"ok": true, "queued": true, "pending_switch": snap})
			return
		}
		// Pane is already idle/ready: clear any stale queued switch and apply immediately.
		s.clearPendingSwitch(id)
	} else {
		s.clearPendingSwitch(id)
	}

	resp, err := s.executeModelSwitch(ctx, id, kind, body.From, to)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, resp)
}
