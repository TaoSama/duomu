package duomu

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// paneTarget is who a write to a pane is meant for. A pane is only a
// container: the shell, an agent started in it, a /clear or /resume inside
// that agent and a relaunched agent all share its id, and herdr's agent label
// and terminal id can stay the same across all of them.
//
//   - Kind is the agent herdr reports ("" for a shell).
//   - Gen is the pane's foreground process group: the shell starts every job
//     in a new group, so it changes with every launch, exit and herdr restore,
//     whether or not the program reports a session. It is an agent's
//     identity only: in a shell every command changes it.
//   - Session is the conversation, the same id /api/titles shows; it changes
//     with /clear and /resume inside one process.
//
// A writer states what it saw; Session and Gen are compared only when given.
type paneTarget struct {
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
	Gen     string `json:"gen,omitempty"`
}

// paneLook is what a pane holds right now.
type paneLook struct {
	paneTarget
	sessionUnknown bool // this server can't resolve the session the page was shown
	bareShell      bool // the shell itself is in the foreground, at its prompt
}

const (
	paneChangedCode    = "pane_changed"
	paneChangedShell   = "shell"
	paneChangedKind    = "kind"
	paneChangedProcess = "process"
	paneChangedSession = "session"
	paneChangedGone    = "gone"
)

// paneChangedError refuses a write whose target is no longer in the pane.
// It unwraps to a HerdrError so delivery code treats it as a refusal that
// typed nothing.
type paneChangedError struct {
	Reason  string
	Current paneTarget
}

func (e *paneChangedError) Error() string {
	switch e.Reason {
	case paneChangedShell:
		return "这个窗格里的 Agent 已经退出，现在是 shell，没有发送"
	case paneChangedKind:
		return "这个窗格里已经换成了另一个程序，没有发送"
	case paneChangedProcess:
		return "这个窗格里的程序已重新启动，没有发送"
	case paneChangedSession:
		return "这个窗格里已经换成了另一个会话，没有发送"
	default:
		return "这个窗格已经不在了"
	}
}

func (e *paneChangedError) Unwrap() error {
	return &HerdrError{Code: paneChangedCode, Message: e.Error()}
}

func isPaneChanged(err error) bool {
	var pc *paneChangedError
	return errors.As(err, &pc)
}

func writePaneChanged(w http.ResponseWriter, e *paneChangedError) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": e.Error(), "code": paneChangedCode, "reason": e.Reason, "current": e.Current,
	})
}

// changedFrom says how live differs from what the writer saw, "" when it is
// the same target. A shell is only checked for being one: every command run
// in it changes the foreground group.
func (want paneTarget) changedFrom(live paneLook) string {
	switch {
	case want.Kind == "" && live.Kind == "":
		return ""
	case live.Kind == "" && (live.bareShell || live.Gen == ""):
		return paneChangedShell
	case live.Kind != want.Kind:
		return paneChangedKind
	case want.Gen != "" && live.Gen != "" && live.Gen != want.Gen:
		return paneChangedProcess
	case want.Session != "" && !live.sessionUnknown && live.Session != want.Session:
		return paneChangedSession
	}
	return ""
}

// paneGen reads the foreground process group, and whether that group is the
// pane's shell itself: then no agent runs there, whatever herdr's label says
// (a crashed agent can leave it behind). A herdr that can't say reports
// nothing; a failed read is an error, never "nothing".
func (h *Herdr) paneGen(ctx context.Context, pane string) (gen string, bareShell bool, err error) {
	pi, err := h.PaneProcessInfo(ctx, pane)
	var he *HerdrError
	if errors.As(err, &he) && (he.Code == "unknown_method" || he.Code == "invalid_request") {
		return "", false, nil // a herdr without pane.process_info
	}
	if err != nil {
		if notFound(err) {
			return "", false, &paneChangedError{Reason: paneChangedGone}
		}
		return "", false, err
	}
	if pi.ForegroundGroup == nil || *pi.ForegroundGroup <= 0 {
		return "", false, nil
	}
	group := *pi.ForegroundGroup
	if pi.ShellPID > 0 && group == pi.ShellPID {
		for _, p := range pi.ForegroundProcesses {
			switch p.PID {
			case 0:
			case pi.ShellPID:
				name := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(filepath.Base(p.Name)), "-"), ".exe")
				// login and tmux count as shells for titles, but a pane
				// running them is not sitting at a prompt.
				bareShell = shellNamesSet[name] && name != "login" && name != "tmux"
			default:
				// Without job control a child shares the shell's group:
				// the shell is waiting on it, not sitting at a prompt.
				return strconv.Itoa(group), false, nil
			}
		}
	}
	return strconv.Itoa(group), bareShell, nil
}

// lookPane reads who is in a pane now, from the same sources the page's
// views use. The session is resolved only when asked for: terminal keys
// name none, and resolving it can mean reading process tables.
func (s *Server) lookPane(ctx context.Context, pane string, withSession bool) (paneLook, error) {
	var info struct{ Agent Agent }
	err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info)
	if err != nil && !notFound(err) {
		return paneLook{}, err
	}
	if err != nil {
		if _, err := s.herdr.Pane(ctx, pane); err != nil {
			if notFound(err) {
				return paneLook{}, &paneChangedError{Reason: paneChangedGone}
			}
			return paneLook{}, err
		}
		info.Agent = Agent{}
	}
	var look paneLook
	if look.Gen, look.bareShell, err = s.herdr.paneGen(ctx, pane); err != nil {
		return paneLook{}, err
	}
	if kind := deref(info.Agent.Agent); kind != "" && !look.bareShell {
		look.Kind = kind
		local, machine := split(pane)
		switch {
		case !withSession:
		case machine == "":
			look.Session = s.paneSessionOf(ctx, local, info.Agent)
		default:
			// The executing node computes this; a hub on an older node's
			// behalf only has herdr's own value.
			look.Session = workerAgentSession(info.Agent)
			look.sessionUnknown = look.Session == ""
		}
	}
	return look, nil
}

// checkPane refuses when want is no longer in the pane. exitOK lets an
// agent that has exited to its idle shell through: closing that pane ends
// nothing but the shell. A program running there instead is refused (it is
// not a shell at its prompt, so changedFrom reports another program).
func (s *Server) checkPane(ctx context.Context, pane string, want paneTarget, exitOK bool) error {
	look, err := s.lookPane(ctx, pane, want.Session != "")
	if err != nil {
		return err
	}
	reason := want.changedFrom(look)
	// changedFrom says "shell" only for a shell at its prompt, or when an
	// older herdr can't say: that closes as it always has.
	if reason == paneChangedShell && exitOK {
		return nil
	}
	if reason != "" {
		return &paneChangedError{Reason: reason, Current: look.paneTarget}
	}
	return nil
}

type paneGuardKey struct{}

type paneGuard struct {
	pane  string
	check func(context.Context) error
}

// withPaneTarget makes every write this request makes to pane, Prompt's
// later Enters and resends included, check want first under the pane's
// write lock.
func (s *Server) withPaneTarget(ctx context.Context, pane string, want *paneTarget) context.Context {
	return s.guardPane(ctx, pane, want, false)
}

// withCloseTarget is withPaneTarget for closing the pane.
func (s *Server) withCloseTarget(ctx context.Context, pane string, want *paneTarget) context.Context {
	return s.guardPane(ctx, pane, want, true)
}

func (s *Server) guardPane(ctx context.Context, pane string, want *paneTarget, exitOK bool) context.Context {
	if want == nil {
		return ctx
	}
	w := *want
	return context.WithValue(ctx, paneGuardKey{}, &paneGuard{pane: pane, check: func(ctx context.Context) error {
		return s.checkPane(ctx, pane, w, exitOK)
	}})
}

// paneRWLock is a FIFO reader/writer lock whose acquisition respects context
// cancellation so writes with a deadline (such as Codex's /model confirmation
// Enter retry) cannot block past ctx.Done() behind another caller's slow write.
type paneRWLock struct {
	mu      sync.Mutex
	readers int
	writer  bool
	waiters []*paneLockWaiter
}

type paneLockWaiter struct {
	exclusive bool
	granted   bool
	ready     chan struct{}
}

func (l *paneRWLock) rLock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	if !l.writer && len(l.waiters) == 0 {
		l.readers++
		l.mu.Unlock()
		return nil
	}
	w := &paneLockWaiter{exclusive: false, ready: make(chan struct{})}
	l.waiters = append(l.waiters, w)
	l.mu.Unlock()

	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			l.rUnlock()
			return err
		}
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		if w.granted {
			l.mu.Unlock()
			l.rUnlock()
			return ctx.Err()
		}
		l.removeWaiterLocked(w)
		l.wakeLocked()
		l.mu.Unlock()
		return ctx.Err()
	}
}

func (l *paneRWLock) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	if !l.writer && l.readers == 0 && len(l.waiters) == 0 {
		l.writer = true
		l.mu.Unlock()
		return nil
	}
	w := &paneLockWaiter{exclusive: true, ready: make(chan struct{})}
	l.waiters = append(l.waiters, w)
	l.mu.Unlock()

	select {
	case <-w.ready:
		if err := ctx.Err(); err != nil {
			l.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		if w.granted {
			l.mu.Unlock()
			l.unlock()
			return ctx.Err()
		}
		l.removeWaiterLocked(w)
		l.wakeLocked()
		l.mu.Unlock()
		return ctx.Err()
	}
}

func (l *paneRWLock) rUnlock() {
	l.mu.Lock()
	l.readers--
	if l.readers == 0 {
		l.wakeLocked()
	}
	l.mu.Unlock()
}

func (l *paneRWLock) unlock() {
	l.mu.Lock()
	l.writer = false
	l.wakeLocked()
	l.mu.Unlock()
}

func (l *paneRWLock) removeWaiterLocked(target *paneLockWaiter) {
	for i, w := range l.waiters {
		if w == target {
			copy(l.waiters[i:], l.waiters[i+1:])
			l.waiters[len(l.waiters)-1] = nil
			l.waiters = l.waiters[:len(l.waiters)-1]
			return
		}
	}
}

func (l *paneRWLock) wakeLocked() {
	if l.writer || len(l.waiters) == 0 {
		return
	}
	if l.waiters[0].exclusive {
		if l.readers > 0 {
			return
		}
		w := l.waiters[0]
		copy(l.waiters, l.waiters[1:])
		l.waiters[len(l.waiters)-1] = nil
		l.waiters = l.waiters[:len(l.waiters)-1]
		l.writer = true
		w.granted = true
		close(w.ready)
		return
	}
	n := 0
	for n < len(l.waiters) && !l.waiters[n].exclusive {
		w := l.waiters[n]
		l.readers++
		w.granted = true
		close(w.ready)
		l.waiters[n] = nil
		n++
	}
	copy(l.waiters, l.waiters[n:])
	for i := len(l.waiters) - n; i < len(l.waiters); i++ {
		l.waiters[i] = nil
	}
	l.waiters = l.waiters[:len(l.waiters)-n]
}

func (h *Herdr) paneWriteLock(pane string) *paneRWLock {
	mu, _ := h.writeLocks.LoadOrStore(pane, &paneRWLock{})
	return mu.(*paneRWLock)
}

// writePane is the one way Collie writes to a pane. A checked write holds
// the pane's lock alone across its target check and its write, so no other
// writer (a page, the Router, a close) can switch the pane between them;
// unchecked writes share the lock and run as they always have. The lock is
// held for one herdr call, never across Prompt's read-back, and waiting for
// the lock stops promptly if ctx is cancelled.
func (h *Herdr) writePane(ctx context.Context, pane string, write func() error) error {
	if pane == "" {
		return write()
	}
	mu := h.paneWriteLock(pane)
	if !guardsPane(ctx, pane) {
		if err := mu.rLock(ctx); err != nil {
			return err
		}
		defer mu.rUnlock()
		if err := h.refuseBareShell(ctx, pane); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return write()
	}
	if err := mu.lock(ctx); err != nil {
		return err
	}
	defer mu.unlock()
	if err := ctx.Value(paneGuardKey{}).(*paneGuard).check(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return write()
}

// guardsPane reports whether ctx already checks writes to pane.
func guardsPane(ctx context.Context, pane string) bool {
	g, _ := ctx.Value(paneGuardKey{}).(*paneGuard)
	return g != nil && g.pane == pane
}

type agentFloorKey struct{}

// forAgent marks every write ctx makes to pane as meant for an agent: each
// one, a delivery's later Enters included, first refuses a bare shell.
// herdr's agent.prompt needs an agent label, but a label left by a crashed
// agent would have the whole message run as shell commands.
func forAgent(ctx context.Context, pane string) context.Context {
	if pane == "" || guardsPane(ctx, pane) {
		return ctx // a checked write looks at more than this
	}
	return context.WithValue(ctx, agentFloorKey{}, pane)
}

func (h *Herdr) refuseBareShell(ctx context.Context, pane string) error {
	if p, _ := ctx.Value(agentFloorKey{}).(string); p != pane {
		return nil
	}
	gen, bare, err := h.paneGen(ctx, pane)
	if bare {
		return &paneChangedError{Reason: paneChangedShell, Current: paneTarget{Gen: gen}}
	}
	return err
}
