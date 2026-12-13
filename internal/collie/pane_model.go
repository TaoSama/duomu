package collie

import (
	"fmt"
	"net/http"
	"slices"
	"time"
)

// switchPause: an agent takes a moment to finish one slash command before
// the next one submitted reads as a command again.
const switchPause = 1500 * time.Millisecond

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

// switchModel submits the commands as prompts (herdr's, which wait for the
// paste to settle and refuse a busy agent) and records the run, so the
// session shows the model it now uses.
func (s *Server) switchModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind   string      `json:"kind"`
		Model  string      `json:"model"`
		Effort string      `json:"effort"`
		From   [2]string   `json:"from"` // what the session used before
		Expect *paneTarget `json:"expect"`
	}
	if !decode(w, r, &body) {
		return
	}
	for _, v := range [...]string{body.Model, body.Effort, body.From[0], body.From[1]} {
		if !modelNameRe.MatchString(v) {
			writeJSON(w, 400, map[string]any{"error": "bad model or effort"})
			return
		}
	}
	id := r.PathValue("id")
	ctx := s.withPaneTarget(r.Context(), id, body.Expect)
	if kinds[body.Kind] == "claude" {
		if body.Model != body.From[0] || !slices.Contains(allEfforts, body.Effort) {
			writeJSON(w, 400, map[string]any{"error": "Claude 会话仅支持切换思考强度"})
			return
		}
		if _, busy := s.effortSwitches.LoadOrStore(id, struct{}{}); busy {
			fail(w, claudeEffortError("这个会话正在切换思考强度"))
			return
		}
		defer s.effortSwitches.Delete(id)
		actual, err := s.herdr.switchClaudeEffort(ctx, id, body.Effort)
		if err != nil {
			fail(w, err)
			return
		}
		model := ""
		if run, ok := s.herdr.Run(id); ok {
			model = run[0]
		}
		s.herdr.RememberRun(id, model, actual)
		forgetLocalTitles()
		writeJSON(w, 200, map[string]any{"ok": true, "effort": actual})
		return
	}
	to := [2]string{body.Model, body.Effort}
	cmds := switchCommands(body.Kind, body.From, to)
	if len(cmds) == 0 {
		writeJSON(w, 400, map[string]any{"error": "nothing to change"})
		return
	}
	for i, c := range cmds {
		if i > 0 {
			if err := sleepCtx(ctx, switchPause); err != nil {
				fail(w, err)
				return
			}
		}
		if err := s.herdr.Prompt(ctx, id, c); err != nil {
			fail(w, fmt.Errorf("%s: %w", c, err))
			return
		}
	}
	s.herdr.RememberRun(id, to[0], to[1])
	writeJSON(w, 200, map[string]any{"ok": true, "sent": cmds})
}
