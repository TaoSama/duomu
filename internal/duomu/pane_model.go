package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// switchPause: an agent takes a moment to finish one slash command before
// the next one submitted reads as a command again.
const switchPause = 1500 * time.Millisecond

const modelSwitchFailureTTL = 45 * time.Second

var (
	pendingSwitchPollInterval = 500 * time.Millisecond
	pendingSwitchMaxRetries   = 8
	codexModelConfirmWait     = 3 * time.Second
	codexModelPollInterval    = 100 * time.Millisecond
)

var (
	codexModelUnavailRe  = regexp.MustCompile(`(?i)\bModel\s+['"` + "`" + `][^'"` + "`" + `]+['"` + "`" + `]\s+is unavailable\b`)
	codexModelUnknownRe  = regexp.MustCompile(`(?i)\bUnknown model\b`)
	codexEffortUnsupRe   = regexp.MustCompile(`(?i)\bReasoning effort\s+['"` + "`" + `][^'"` + "`" + `]+['"` + "`" + `]\s+is not supported for model\b`)
	codexUnexpectedArgRe = regexp.MustCompile(`(?i)\bUnexpected argument\s+['"` + "`" + `][^'"` + "`" + `]+['"` + "`" + `]`)
	codexNotAvailTUIRe   = regexp.MustCompile(`(?i)\bNot available in TUI yet\b`)
	codexSlugSepRe       = regexp.MustCompile(`[\s_]+`)
)

func isCodexEffortToken(tok string) bool {
	return tok == "none" || tok == "default" || slices.Contains(effortOrder, tok)
}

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

type modelSwitchFailure struct {
	Generation uint64    `json:"generation"`
	Reason     string    `json:"reason"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (f *modelSwitchFailure) activeAt(now time.Time) bool {
	return f != nil && now.Before(f.ExpiresAt)
}

type pendingSwitchStore struct {
	mu       sync.Mutex
	nextGen  uint64
	by       map[string]*pendingSwitchEntry
	applying map[string]chan struct{}
	failures map[string]modelSwitchFailure
}

func clonePaneTarget(t *paneTarget) *paneTarget {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func (s *Server) pendingSwitch(id string) *pendingModelSwitch {
	pending, _ := s.pendingSwitchState(id)
	return pending
}

func (s *Server) pendingSwitchState(id string) (*pendingModelSwitch, *modelSwitchFailure) {
	st := &s.pendingSwitches
	st.mu.Lock()
	defer st.mu.Unlock()
	e := st.by[id]
	if e == nil {
		if failure, ok := st.failures[id]; ok {
			if failure.activeAt(time.Now()) {
				return nil, &failure
			}
			delete(st.failures, id)
		}
		return nil, nil
	}
	cp := e.sw
	cp.Expect = clonePaneTarget(e.sw.Expect)
	return &cp, nil
}

func (s *Server) setPendingSwitch(id string, sw pendingModelSwitch) (pendingModelSwitch, chan struct{}) {
	st := &s.pendingSwitches
	st.mu.Lock()
	if st.by == nil {
		st.by = make(map[string]*pendingSwitchEntry)
	}
	delete(st.failures, id)
	st.nextGen++
	gen := st.nextGen
	sw.Expect = clonePaneTarget(sw.Expect)
	sw.UpdatedAt = time.Now()
	e := st.by[id]
	var startStop chan struct{}
	if e == nil {
		startStop = make(chan struct{})
		e = &pendingSwitchEntry{
			sw:       sw,
			gen:      gen,
			stop:     startStop,
			watching: true,
		}
		st.by[id] = e
	} else {
		e.sw = sw
		e.gen = gen
		if !e.watching {
			startStop = make(chan struct{})
			e.stop = startStop
			e.watching = true
		}
	}
	snap := e.sw
	st.mu.Unlock()
	s.notifyPendingSwitchChanged()
	return snap, startStop
}

func (s *Server) claimApplyingSwitch(ctx context.Context, id string) (chan struct{}, bool) {
	st := &s.pendingSwitches
	for {
		st.mu.Lock()
		if inFlight := st.applying[id]; inFlight != nil {
			st.mu.Unlock()
			select {
			case <-inFlight:
				continue
			case <-ctx.Done():
				return nil, false
			}
		}
		done := make(chan struct{})
		if st.applying == nil {
			st.applying = make(map[string]chan struct{})
		}
		st.applying[id] = done
		st.mu.Unlock()
		return done, true
	}
}

func (s *Server) finishApplyingSwitch(id string, done chan struct{}) {
	st := &s.pendingSwitches
	st.mu.Lock()
	if st.applying[id] == done {
		delete(st.applying, id)
	}
	st.mu.Unlock()
	close(done)
}

func (s *Server) clearPendingSwitch(id string) bool {
	st := &s.pendingSwitches
	st.mu.Lock()
	e := st.by[id]
	if e == nil {
		_, hadFailure := st.failures[id]
		delete(st.failures, id)
		st.mu.Unlock()
		if hadFailure {
			s.notifyPendingSwitchChanged()
		}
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
	return s.finishPendingSwitch(id, gen, nil)
}

func (s *Server) finishPendingSwitch(id string, gen uint64, failure error) bool {
	st := &s.pendingSwitches
	st.mu.Lock()
	e := st.by[id]
	if e == nil || e.gen != gen {
		st.mu.Unlock()
		return false
	}
	delete(st.by, id)
	if failure != nil && e.sw.Kind == "claude" {
		if st.failures == nil {
			st.failures = make(map[string]modelSwitchFailure)
		}
		reason := "请查看会话终端"
		var he *HerdrError
		if errors.As(failure, &he) {
			reason = he.Message
		}
		st.failures[id] = modelSwitchFailure{
			Generation: gen,
			Reason:     reason,
			ExpiresAt:  time.Now().Add(modelSwitchFailureTTL),
		}
	}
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
	now := time.Now()
	for id, failure := range st.failures {
		if !alive[id] || !failure.activeAt(now) {
			delete(st.failures, id)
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
		return "", err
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
		r, err := s.herdr.Read(ctx, id, "detection", "text", 0)
		if err != nil {
			if notFound(err) {
				return "gone", err
			}
			return "busy", err
		}
		if screenAsks(r.Text) {
			return "blocked", nil
		}
		if screenWorking(kind, r.Text) || screenCompacting(kind, r.Text) || hasBackground(r.Text) {
			return "busy", nil
		}
		return "ready", nil
	}
	return "busy", nil
}

func codexModelError(code, message string) error {
	return &HerdrError{Code: code, Message: message}
}

func isDeferredModelSwitchError(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && (he.Code == "agent_blocked" || he.Code == "agent_busy")
}

func isTerminalModelSwitchError(err error) bool {
	var he *HerdrError
	if !errors.As(err, &he) {
		return false
	}
	switch he.Code {
	case "codex_model_rejected", "codex_model_unconfirmed", "claude_effort":
		return true
	}
	return false
}

func codexScreenAbove(plain string) []string {
	_, above := screenInputBox(plain, "codex")
	out := make([]string, 0, len(above))
	for _, line := range above {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// newScreenTail returns lines appended to nowLines after the longest suffix of
// beforeLines matching a prefix of nowLines (handles both normal appends and
// rolling 120-line scrollback buffers).
func newScreenTail(beforeLines, nowLines []string) []string {
	if len(nowLines) == 0 || slices.Equal(beforeLines, nowLines) {
		return nil
	}
	if len(beforeLines) == 0 {
		return nowLines
	}
	maxOverlap := min(len(beforeLines), len(nowLines))
	for m := maxOverlap; m >= 1; m-- {
		if slices.Equal(beforeLines[len(beforeLines)-m:], nowLines[:m]) {
			return nowLines[m:]
		}
	}
	return nowLines
}

func codexParagraphs(lines []string) []string {
	var paras []string
	var cur string
	flush := func() {
		if cur != "" {
			paras = append(paras, cur)
			cur = ""
		}
	}
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			flush()
			continue
		}
		isBullet := false
		for _, pfx := range []string{"•", "◦", "⎿", "ℹ", "›", "❯"} {
			if rest, ok := strings.CutPrefix(t, pfx); ok {
				isBullet = true
				t = strings.TrimSpace(rest)
				break
			}
		}
		if isBullet {
			flush()
			cur = t
		} else if cur == "" {
			cur = t
		} else {
			cur += " " + t
		}
	}
	flush()
	return paras
}

func codexModelPickerOpen(plain string) bool {
	return strings.Contains(plain, "Select Model and Effort") ||
		strings.Contains(plain, "Press enter to select reasoning effort") ||
		(strings.Contains(plain, "Select Model") && strings.Contains(plain, "Pick a quick auto mode"))
}

func codexModelRejection(added []string) string {
	for _, p := range codexParagraphs(added) {
		if codexModelUnavailRe.MatchString(p) ||
			codexModelUnknownRe.MatchString(p) ||
			codexEffortUnsupRe.MatchString(p) ||
			codexUnexpectedArgRe.MatchString(p) ||
			codexNotAvailTUIRe.MatchString(p) {
			return p
		}
	}
	return ""
}

func normalizeCodexModelToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return codexSlugSepRe.ReplaceAllString(s, "-")
}

func codexModelMatches(got, want string) bool {
	return got != "" && want != "" && normalizeCodexModelToken(got) == normalizeCodexModelToken(want)
}

func parseCodexModelReceiptLine(p string) (model, effort string, ok bool) {
	low := strings.ToLower(p)
	idx := strings.Index(low, "model changed to ")
	if idx < 0 {
		return "", "", false
	}
	rest := strings.TrimSpace(p[idx+len("model changed to "):])
	if end := strings.Index(strings.ToLower(rest), " for this conversation"); end >= 0 {
		rest = strings.TrimSpace(rest[:end])
	}
	rest = strings.TrimRight(rest, ".!。 ")
	if rest == "" {
		return "", "", false
	}
	// Handle trailing parenthesized effort: "gpt-5.4 (high)"
	if open := strings.LastIndex(rest, "("); open > 0 && strings.HasSuffix(rest, ")") {
		inside := strings.ToLower(strings.TrimSpace(rest[open+1 : len(rest)-1]))
		if isCodexEffortToken(inside) {
			return strings.TrimSpace(rest[:open]), inside, true
		}
	}
	// Handle trailing token effort: "gpt-5.4 high" or "gpt-5.4 · high"
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		last := strings.ToLower(strings.Trim(fields[len(fields)-1], ".,·"))
		if isCodexEffortToken(last) {
			m := strings.TrimRight(strings.Join(fields[:len(fields)-1], " "), " ·,")
			if m != "" {
				return m, last, true
			}
		}
	}
	return rest, "", true
}

func codexModelConfirmed(added []string) (model, effort string, ok bool) {
	paras := codexParagraphs(added)
	for i := len(paras) - 1; i >= 0; i-- {
		if m, e, found := parseCodexModelReceiptLine(paras[i]); found {
			return m, e, true
		}
	}
	return "", "", false
}

func (h *Herdr) closeCodexModelPicker(ctx context.Context, pane string) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claudeEffortCloseWait)
	defer cancel()
	_ = h.SendKeys(closeCtx, pane, "esc")
}

// switchCodexModel submits /model to Codex and waits for an explicit terminal
// receipt ("Model changed to ...") so submission is never mistaken for
// application when Codex drops or rejects the switch.
func (h *Herdr) switchCodexModel(ctx context.Context, pane, model, effort string) (string, string, error) {
	cmd := "/model " + model
	if effort != "" {
		cmd += " --reasoning=" + effort
	}
	before, err := h.Read(ctx, pane, "recent", "text", promptReadLines)
	if err != nil {
		return "", "", err
	}
	beforePlain := plainClaudeEffort(before.Text)
	if screenAsks(beforePlain) {
		return "", "", &HerdrError{Code: "agent_blocked", Message: "agent is showing a question"}
	}
	beforeAbove := codexScreenAbove(beforePlain)
	beforePicker := codexModelPickerOpen(beforePlain)

	if err := h.submit(ctx, pane, pane, cmd); err != nil {
		return "", "", fmt.Errorf("%s: %w", cmd, err)
	}

	confirmCtx, cancelConfirm := context.WithTimeout(ctx, codexModelConfirmWait)
	defer cancelConfirm()

	start := time.Now()
	enterRetried := false
	modelOnlyConfirmed := false
	unconfirmedErr := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if modelOnlyConfirmed && effort != "" {
			return codexModelError("codex_model_unconfirmed", "Codex 回执仅确认模型为 "+model+"，未确认思考强度 "+effort)
		}
		return codexModelError("codex_model_unconfirmed", "未读到 Codex 的模型切换生效回执，请查看会话终端")
	}
	for {
		now, err := h.Read(confirmCtx, pane, "recent", "text", promptReadLines)
		if err != nil {
			if isPaneChanged(err) || notFound(err) {
				return "", "", err
			}
			if confirmCtx.Err() != nil {
				return "", "", unconfirmedErr()
			}
		} else {
			nowPlain := plainClaudeEffort(now.Text)
			if !beforePicker && codexModelPickerOpen(nowPlain) {
				h.closeCodexModelPicker(ctx, pane)
				return "", "", codexModelError("codex_model_rejected", "Codex 打开了模型选择器，未能直接应用切换")
			}
			added := newScreenTail(beforeAbove, codexScreenAbove(nowPlain))
			if reason := codexModelRejection(added); reason != "" {
				return "", "", codexModelError("codex_model_rejected", "Codex 拒绝了模型切换："+reason)
			}
			if gotModel, gotEffort, ok := codexModelConfirmed(added); ok {
				if !codexModelMatches(gotModel, model) {
					return "", "", codexModelError("codex_model_rejected", "Codex 回执显示模型为 "+gotModel+"，请求的是 "+model)
				}
				if effort != "" {
					if gotEffort == "" {
						// Explicit effort was requested, but receipt only confirmed the
						// model; wait for an effort receipt instead of claiming success.
						modelOnlyConfirmed = true
					} else if !strings.EqualFold(gotEffort, effort) {
						return "", "", codexModelError("codex_model_rejected", "Codex 回执显示思考强度为 "+gotEffort+"，请求的是 "+effort)
					} else {
						return model, effort, nil
					}
				} else {
					actualEffort := ""
					if gotEffort != "" && gotEffort != "default" {
						actualEffort = gotEffort
					}
					return model, actualEffort, nil
				}
			}
			if !enterRetried && time.Since(start) >= codexModelConfirmWait/2 &&
				screenHasUnsentPrompt(nowPlain, cmd, "codex") && !screenAsks(nowPlain) {
				enterRetried = true
				if err := h.SendKeys(confirmCtx, pane, "enter"); err != nil {
					if isPaneChanged(err) || notFound(err) {
						return "", "", err
					}
					if confirmCtx.Err() != nil {
						return "", "", unconfirmedErr()
					}
				}
			}
		}
		if confirmCtx.Err() != nil {
			return "", "", unconfirmedErr()
		}
		if err := sleepCtx(confirmCtx, codexModelPollInterval); err != nil {
			return "", "", unconfirmedErr()
		}
	}
}

func (s *Server) executeModelSwitch(ctx context.Context, id, kind string, from, to [2]string) (map[string]any, error) {
	if kind == "claude" {
		if to[0] != from[0] || !slices.Contains(allEfforts, to[1]) {
			return nil, claudeEffortError("Claude 会话仅支持切换思考强度")
		}
		if _, busy := s.effortSwitches.LoadOrStore(id, struct{}{}); busy {
			return nil, &HerdrError{Code: "agent_busy", Message: "这个会话正在切换思考强度"}
		}
		defer s.effortSwitches.Delete(id)
		actual, err := s.herdr.switchClaudeEffort(ctx, id, to[1])
		if err != nil {
			return nil, err
		}
		s.herdr.RememberEffortSwitch(id, actual)
		forgetLocalTitles()
		return map[string]any{"ok": true, "effort": actual}, nil
	}
	cmds := switchCommands(kind, from, to)
	if len(cmds) == 0 {
		return nil, errors.New("nothing to change")
	}
	if kind == "codex" {
		actualModel, actualEffort, err := s.herdr.switchCodexModel(ctx, id, to[0], to[1])
		if err != nil {
			return nil, err
		}
		s.herdr.RememberRunSwitch(id, actualModel, actualEffort)
		forgetLocalTitles()
		return map[string]any{"ok": true, "sent": cmds, "model": actualModel, "effort": actualEffort}, nil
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
	s.herdr.RememberRunSwitch(id, to[0], to[1])
	forgetLocalTitles()
	return map[string]any{"ok": true, "sent": cmds}, nil
}

func (s *Server) watchPendingSwitch(id string, stopCh chan struct{}) {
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
		if e == nil || !e.watching || e.stop != stopCh {
			st.mu.Unlock()
			return
		}
		gen := e.gen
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

		// Re-check entry and atomically claim the per-pane applying barrier so
		// watcher and submit-time flush never execute concurrently on the same pane.
		var sw pendingModelSwitch
		var done chan struct{}
		for {
			st.mu.Lock()
			e = st.by[id]
			if e == nil || !e.watching || e.stop != stopCh {
				st.mu.Unlock()
				return
			}
			if e.gen != gen {
				st.mu.Unlock()
				done = nil
				break
			}
			if inFlight := st.applying[id]; inFlight != nil {
				st.mu.Unlock()
				select {
				case <-stopCh:
					return
				case <-inFlight:
					continue
				}
			}
			sw = e.sw
			sw.Expect = clonePaneTarget(e.sw.Expect)
			done = make(chan struct{})
			if st.applying == nil {
				st.applying = make(map[string]chan struct{})
			}
			st.applying[id] = done
			st.mu.Unlock()
			break
		}
		if done == nil {
			continue
		}

		shouldReturn := func() bool {
			defer s.finishApplyingSwitch(id, done)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			if sw.Expect != nil {
				if err := s.checkPane(ctx, id, *sw.Expect, false); err != nil {
					if isPaneChanged(err) || notFound(err) {
						return s.clearPendingSwitchIfGen(id, gen)
					}
					return false
				}
			}
			readiness, err := s.paneSwitchReadiness(ctx, id, sw.Kind)
			if err != nil {
				if readiness == "gone" {
					return s.clearPendingSwitchIfGen(id, gen)
				}
				return false
			}
			if readiness != "ready" {
				return false
			}

			// Re-verify the entry was not cancelled or superseded while checking readiness.
			// Only exit when cancelled or replaced by a new watcher (stopCh changed);
			// an in-place overwrite shares stopCh and increments gen, so loop to pick it up.
			st.mu.Lock()
			cur := st.by[id]
			exitWatcher := cur == nil || !cur.watching || cur.stop != stopCh
			superseded := !exitWatcher && cur.gen != gen
			st.mu.Unlock()
			if exitWatcher {
				return true
			}
			if superseded {
				return false
			}

			applyCtx := s.withPaneTarget(ctx, id, sw.Expect)
			_, err = s.executeModelSwitch(applyCtx, id, sw.Kind, sw.From, [2]string{sw.Model, sw.Effort})
			if err == nil {
				return s.clearPendingSwitchIfGen(id, gen)
			}
			if isPaneChanged(err) || notFound(err) {
				return s.clearPendingSwitchIfGen(id, gen)
			}
			if isTerminalModelSwitchError(err) {
				log.Printf("pending model switch for %s failed: %v", id, err)
				return s.finishPendingSwitch(id, gen, err)
			}
			if isDeferredModelSwitchError(err) {
				return false
			}
			retries++
			if retries >= pendingSwitchMaxRetries {
				return s.finishPendingSwitch(id, gen, err)
			}
			return false
		}()
		if shouldReturn {
			return
		}
	}
}

// flushPendingSwitchBeforeSubmit executes a queued switch at a turn boundary
// right before a new human prompt is sent, if the pane is idle and the session
// identity matches. If a watcher is already applying a switch on this pane, it
// waits for the in-flight switch to finish before letting submitPane send.
func (s *Server) flushPendingSwitchBeforeSubmit(ctx context.Context, id string, expect *paneTarget) {
	st := &s.pendingSwitches
	for {
		st.mu.Lock()
		if inFlight := st.applying[id]; inFlight != nil {
			st.mu.Unlock()
			select {
			case <-inFlight:
				continue
			case <-ctx.Done():
				return
			}
		}
		e := st.by[id]
		if e == nil {
			st.mu.Unlock()
			return
		}
		gen := e.gen
		sw := e.sw
		sw.Expect = clonePaneTarget(e.sw.Expect)
		done := make(chan struct{})
		if st.applying == nil {
			st.applying = make(map[string]chan struct{})
		}
		st.applying[id] = done
		st.mu.Unlock()

		func() {
			defer s.finishApplyingSwitch(id, done)

			if sw.Expect != nil && expect != nil && sw.Expect.changedFrom(paneLook{paneTarget: *expect}) != "" {
				s.clearPendingSwitchIfGen(id, gen)
				return
			}
			readiness, err := s.paneSwitchReadiness(ctx, id, sw.Kind)
			if err != nil {
				if readiness == "gone" {
					s.clearPendingSwitchIfGen(id, gen)
				}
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
			} else if isPaneChanged(err) || notFound(err) {
				s.clearPendingSwitchIfGen(id, gen)
			} else if isTerminalModelSwitchError(err) {
				log.Printf("flush pending model switch for %s: %v", id, err)
				s.finishPendingSwitch(id, gen, err)
			} else {
				log.Printf("flush pending model switch for %s: %v", id, err)
			}
		}()
		return
	}
}

const (
	paneModelRoute        = "POST /api/panes/{id}/model"
	paneModelPendingRoute = "DELETE /api/panes/{id}/model/pending"
)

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
	if (kind == "codex" && body.Model != "") || (kind == "claude" && body.Effort != "" && body.Model == body.From[0]) {
		_, machine := split(id)
		info := s.modelsOn(r.Context(), machine, kind)
		effort, strict := body.Effort, true
		preserveExisting := false
		if kind == "codex" && effort == "" && body.Model != body.From[0] {
			levels := findModel(info.Models, body.Model).Efforts
			if body.From[1] != "" {
				if len(levels) > 0 && !slices.Contains(levels, body.From[1]) {
					effort, strict = body.From[1], false
				} else {
					preserveExisting = true
				}
			} else if info.DefaultEffort == "" || slices.Contains(levels, info.DefaultEffort) {
				preserveExisting = true
			}
		}
		if !preserveExisting {
			effort, err := resolveModelEffort(info, body.Model, effort, strict)
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
			body.Effort = effort
		}
	}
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
		if err != nil {
			fail(w, err)
			return
		}
		switch readiness {
		case "blocked":
			writeJSON(w, 409, map[string]any{"error": "请先处理会话里的待确认事项"})
			return
		case "busy":
			snap, startStop := s.setPendingSwitch(id, pendingModelSwitch{
				Kind:   kind,
				Model:  body.Model,
				Effort: body.Effort,
				From:   body.From,
				Expect: body.Expect,
			})
			if startStop != nil {
				go s.watchPendingSwitch(id, startStop)
			}
			writeJSON(w, 200, map[string]any{"ok": true, "queued": true, "pending_switch": snap})
			return
		}
		// Pane is already idle/ready: clear any stale queued switch and apply immediately.
		s.clearPendingSwitch(id)
	} else {
		s.clearPendingSwitch(id)
	}

	done, ok := s.claimApplyingSwitch(ctx, id)
	if !ok {
		fail(w, ctx.Err())
		return
	}
	defer s.finishApplyingSwitch(id, done)

	resp, err := s.executeModelSwitch(ctx, id, kind, body.From, to)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, resp)
}
